package provider

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

var testAccProtoV6ProviderFactories = map[string]func() (tfprotov6.ProviderServer, error){
	"googleplay": providerserver.NewProtocol6WithError(New("test")()),
}

const storeAddress = "googleplay_store_presence.test"

func storeConfig(attributes string) string {
	return fmt.Sprintf(`
resource "googleplay_store_presence" "test" {
  package_name = "com.example.app"
  %s
}
`, attributes)
}

type storeSnapshot struct {
	details  map[string]string
	listings map[string]map[string]string
}

type fakeStore struct {
	mu                 sync.Mutex
	live               storeSnapshot
	edit               *storeSnapshot
	commits, abandoned int
	fail               string
	missingPackage     bool
	patches            []string
}

func newFakeStore(t *testing.T) *fakeStore {
	t.Helper()
	store := &fakeStore{live: storeSnapshot{
		details: map[string]string{"contactWebsite": "https://example.com", "defaultLanguage": "en-US"},
		listings: map[string]map[string]string{
			"en-US": {"language": "en-US", "title": "Original", "fullDescription": "Keep this"},
			"fr-FR": {"language": "fr-FR", "title": "Exemple"},
		},
	}}
	testAPIClient = newTestService(t, store.serve)
	t.Cleanup(func() { testAPIClient = nil })
	return store
}

func (s *fakeStore) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	const root = "/androidpublisher/v3/applications/com.example.app/edits"
	path, ok := strings.CutPrefix(r.URL.Path, root)
	if !ok {
		http.Error(w, "unexpected package", http.StatusBadRequest)
		return
	}
	action := r.Method + " " + path
	if s.fail == action {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": map[string]any{"message": "edit refused", "code": 403}})
		return
	}
	if action == "POST " && s.missingPackage {
		http.NotFound(w, r)
		return
	}
	if action == "POST " && s.edit == nil {
		s.edit = &storeSnapshot{details: maps.Clone(s.live.details), listings: make(map[string]map[string]string)}
		for language, listing := range s.live.listings {
			s.edit.listings[language] = maps.Clone(listing)
		}
		writeJSON(w, http.StatusOK, map[string]string{"id": "draft"})
		return
	}
	if s.edit == nil {
		http.Error(w, "no active edit", http.StatusBadRequest)
		return
	}
	switch action {
	case "GET /draft/details":
		writeJSON(w, http.StatusOK, s.edit.details)
	case "GET /draft/listings":
		listings := make([]map[string]string, 0, len(s.edit.listings))
		for _, listing := range s.edit.listings {
			listings = append(listings, listing)
		}
		writeJSON(w, http.StatusOK, map[string]any{"listings": listings})
	case "PATCH /draft/details", "PATCH /draft/listings/en-US", "PATCH /draft/listings/fr-FR":
		fields := s.edit.details
		if language, ok := strings.CutPrefix(path, "/draft/listings/"); ok {
			fields = s.edit.listings[language]
		}
		var patch map[string]string
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for field, value := range patch {
			s.patches = append(s.patches, path+"/"+field)
			fields[field] = value
		}
		writeJSON(w, http.StatusOK, fields)
	case "POST /draft:commit":
		if r.URL.Query().Get("changesInReviewBehavior") != "ERROR_IF_IN_REVIEW" {
			http.Error(w, "must protect pending reviews", http.StatusBadRequest)
			return
		}
		s.live = *s.edit
		s.edit = nil
		s.commits++
		writeJSON(w, http.StatusOK, map[string]string{"id": "draft"})
	case "DELETE /draft":
		s.edit = nil
		s.abandoned++
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unexpected call: "+action, http.StatusBadRequest)
	}
}

func TestAccStorePresence_Lifecycle(t *testing.T) {
	store := newFakeStore(t)
	full := storeConfig(`
  contact_website = "https://example.com"
  listings = {
    "en-US" = { title = "Original", full_description = "Keep this" }
    "fr-FR" = { title = "Exemple" }
  }`)
	partial := storeConfig(`
  contact_website = "https://example.com/new"
  listings = { "en-US" = { title = "New" } }`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: full,
				Check:  resource.TestCheckResourceAttr(storeAddress, "listings.fr-FR.title", "Exemple"),
			},
			{
				ResourceName:                         storeAddress,
				ImportState:                          true,
				ImportStateId:                        "com.example.app",
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "package_name",
			},
			{
				Config: partial,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(storeAddress, plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(storeAddress, "contact_website", "https://example.com/new"),
					resource.TestCheckResourceAttr(storeAddress, "listings.en-US.title", "New"),
					resource.TestCheckNoResourceAttr(storeAddress, "listings.en-US.full_description"),
					resource.TestCheckNoResourceAttr(storeAddress, "listings.fr-FR.title"),
				),
			},
			{
				Config: storeConfig(`contact_website = "https://example.com/new"`),
				Check:  resource.TestCheckNoResourceAttr(storeAddress, "listings.%"),
			},
		},
	})
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.edit != nil || store.commits != 1 || store.abandoned == 0 {
		t.Errorf("want one commit and discarded read edits, got %d commits, %d discarded, open=%v", store.commits, store.abandoned, store.edit != nil)
	}
	if len(store.patches) != 2 || !slices.Contains(store.patches, "/draft/details/contactWebsite") || !slices.Contains(store.patches, "/draft/listings/en-US/title") {
		t.Errorf("unexpected writes: %v", store.patches)
	}
	if store.live.details["contactWebsite"] != "https://example.com/new" || store.live.details["defaultLanguage"] != "en-US" ||
		store.live.listings["en-US"]["title"] != "New" || store.live.listings["en-US"]["fullDescription"] != "Keep this" ||
		store.live.listings["fr-FR"]["title"] != "Exemple" {
		t.Errorf("unexpected store contents after destroy: %+v", store.live)
	}
}

func TestAccStorePresence_Drift(t *testing.T) {
	store := newFakeStore(t)
	config := storeConfig(`contact_website = "https://example.com"`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					store.mu.Lock()
					defer store.mu.Unlock()
					store.live.details["contactWebsite"] = "https://example.com/manual"
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(storeAddress, plancheck.ResourceActionUpdate),
				}},
			},
		},
	})
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.commits != 1 || store.live.details["contactWebsite"] != "https://example.com" {
		t.Errorf("expected one drift repair, got %d commits and %+v", store.commits, store.live.details)
	}
}

func TestAccStorePresence_AbandonsFailedEdit(t *testing.T) {
	for _, action := range []string{"GET /draft/details", "PATCH /draft/listings/en-US", "POST /draft:commit"} {
		t.Run(action, func(t *testing.T) {
			store := newFakeStore(t)
			store.fail = action
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config: storeConfig(`
  contact_website = "https://example.com/new"
  listings = { "en-US" = { title = "New" } }`),
					ExpectError: regexp.MustCompile("edit refused"),
				}},
			})
			store.mu.Lock()
			defer store.mu.Unlock()
			if store.edit != nil || store.commits != 0 || store.abandoned != 1 || store.live.details["contactWebsite"] != "https://example.com" {
				t.Errorf("failed edit must be discarded, got %d commits, %d discarded, open=%v", store.commits, store.abandoned, store.edit != nil)
			}
		})
	}
}

func TestAccStorePresence_MissingPackage(t *testing.T) {
	store := newFakeStore(t)
	config := storeConfig(`contact_website = "https://example.com"`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					store.mu.Lock()
					defer store.mu.Unlock()
					store.missingPackage = true
				},
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

func TestAccStorePresence_MissingListing(t *testing.T) {
	store := newFakeStore(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: storeConfig(`
  contact_website = "https://example.com/new"
  listings = { "de-DE" = { title = "Beispiel" } }`),
			ExpectError: regexp.MustCompile("does not exist"),
		}},
	})
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.commits != 0 || store.abandoned != 1 || store.live.details["contactWebsite"] != "https://example.com" {
		t.Error("a missing locale must not publish the website change")
	}
}

func TestAccStorePresence_Validation(t *testing.T) {
	store := newFakeStore(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: storeConfig(""), ExpectError: regexp.MustCompile("Missing store presence")},
			{Config: storeConfig(`contact_website = "relative/page"`), ExpectError: regexp.MustCompile("Invalid contact website")},
			{Config: storeConfig(`listings = { "en-US" = {} }`), ExpectError: regexp.MustCompile("Empty listing")},
			{Config: storeConfig(`listings = { "en-US" = { title = " " } }`), ExpectError: regexp.MustCompile("Empty listing field")},
		},
	})
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.commits != 0 || store.abandoned != 0 || store.edit != nil {
		t.Error("invalid configuration must not open an edit")
	}
}
