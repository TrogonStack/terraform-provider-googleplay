package provider

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"google.golang.org/api/androidpublisher/v3"
)

var (
	_ resource.ResourceWithConfigure      = &storePresenceResource{}
	_ resource.ResourceWithImportState    = &storePresenceResource{}
	_ resource.ResourceWithValidateConfig = &storePresenceResource{}
)

type storePresenceResource struct {
	client *androidpublisher.Service
}

type storePresenceModel struct {
	PackageName    types.String            `tfsdk:"package_name"`
	ContactWebsite types.String            `tfsdk:"contact_website"`
	Listings       map[string]storeListing `tfsdk:"listings"`
}

type storeListing struct {
	Title            types.String `tfsdk:"title"`
	ShortDescription types.String `tfsdk:"short_description"`
	FullDescription  types.String `tfsdk:"full_description"`
	Video            types.String `tfsdk:"video"`
}

func newStorePresenceResource() resource.Resource { return &storePresenceResource{} }

func (r *storePresenceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_store_presence"
}

func (r *storePresenceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `Manage the public contact website and localized listing fields of an existing Google Play app.
Supply a website, listings, or both. Omit a field or locale to leave its live value alone.
Destroy only removes the resource from state. To adopt existing values, import by package name.

Use one resource per package. Even a refresh opens a [Google Play edit](https://developers.google.com/android-publisher/edits).
Opening an edit invalidates an existing edit for the same user and app.
Use a dedicated publishing identity and serialize work for that package.
The provider discards read-only edits. Apply commits all changes together and fails if a review is in progress.
A commit can submit changes for review.

The contact website is separate from the privacy policy and Data safety declaration.`,
		Attributes: map[string]schema.Attribute{
			"package_name":    schema.StringAttribute{Required: true, MarkdownDescription: "Android package name of an existing app.", PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"contact_website": schema.StringAttribute{Optional: true, MarkdownDescription: "Public HTTP or HTTPS website for the app."},
			"listings": schema.MapNestedAttribute{
				Optional: true, MarkdownDescription: "Existing store listings keyed by exact BCP 47 language tag, such as `en-US`. Specify at least one nonempty field per language.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"title":             schema.StringAttribute{Optional: true, MarkdownDescription: "Localized app title."},
					"short_description": schema.StringAttribute{Optional: true, MarkdownDescription: "Short app description."},
					"full_description":  schema.StringAttribute{Optional: true, MarkdownDescription: "Full app description."},
					"video":             schema.StringAttribute{Optional: true, MarkdownDescription: "YouTube URL for the promotional video."},
				}},
			},
		},
	}
}

func (r *storePresenceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*androidpublisher.Service)
	if !ok {
		resp.Diagnostics.AddError("Unexpected resource configure type", fmt.Sprintf("Expected *androidpublisher.Service, got %T", req.ProviderData))
		return
	}
	r.client = client
}

var packageNamePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*(\.[a-zA-Z][a-zA-Z0-9_]*)+$`)

func (r *storePresenceResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	validateStorePresence(ctx, req.Config.Get, &resp.Diagnostics)
}

func validateStorePresence(ctx context.Context, get func(context.Context, any) diag.Diagnostics, diagnostics *diag.Diagnostics) {
	var config struct {
		PackageName    types.String `tfsdk:"package_name"`
		ContactWebsite types.String `tfsdk:"contact_website"`
		Listings       types.Map    `tfsdk:"listings"`
	}
	diagnostics.Append(get(ctx, &config)...)
	if diagnostics.HasError() {
		return
	}
	if !config.PackageName.IsUnknown() && !packageNamePattern.MatchString(config.PackageName.ValueString()) {
		diagnostics.AddAttributeError(path.Root("package_name"), "Invalid package name", "Specify an Android application ID such as com.example.app.")
	}
	website := config.ContactWebsite
	if !website.IsNull() && !website.IsUnknown() {
		u, err := url.Parse(website.ValueString())
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
			diagnostics.AddAttributeError(path.Root("contact_website"), "Invalid contact website", "Specify an absolute HTTP or HTTPS URL without credentials.")
		}
	}
	if config.Listings.IsUnknown() {
		return
	}
	if website.IsNull() && len(config.Listings.Elements()) == 0 {
		diagnostics.AddError("Missing store presence", "Specify contact_website or at least one listing.")
	}
	for language, value := range config.Listings.Elements() {
		key := path.Root("listings").AtMapKey(language)
		if strings.TrimSpace(language) == "" || strings.ContainsAny(language, "/?#") {
			diagnostics.AddAttributeError(key, "Invalid listing language", "Use the exact language tag from the Play Console.")
		}
		if value.IsUnknown() {
			continue
		}
		populated := false
		for name, field := range value.(types.Object).Attributes() {
			if field.IsNull() {
				continue
			}
			populated = true
			if !field.IsUnknown() && strings.TrimSpace(field.(types.String).ValueString()) == "" {
				diagnostics.AddAttributeError(key.AtName(name), "Empty listing field", "Specify a nonempty value or omit the field.")
			}
		}
		if !populated {
			diagnostics.AddAttributeError(key, "Empty listing", "Specify at least one field for this language.")
		}
	}
}

func (r *storePresenceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !packageNamePattern.MatchString(req.ID) {
		resp.Diagnostics.AddError("Invalid package name", "Import by Android application ID, for example com.example.app.")
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("package_name"), req, resp)
}

func (r *storePresenceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	r.apply(ctx, req.Plan, &resp.State, &resp.Diagnostics)
}

func (r *storePresenceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	r.apply(ctx, req.Plan, &resp.State, &resp.Diagnostics)
}

func (r *storePresenceResource) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {
	// The app and its public metadata predate Terraform ownership.
}

type storeEdit struct {
	edits       *androidpublisher.EditsService
	packageName string
	id          string
	website     string
	listings    map[string]*androidpublisher.Listing
	committed   bool
}

func (r *storePresenceResource) openEdit(ctx context.Context, packageName string) (*storeEdit, error) {
	edit, err := r.client.Edits.Insert(packageName, &androidpublisher.AppEdit{}).Context(ctx).Do()
	if err != nil {
		return nil, err
	}
	if edit.Id == "" {
		return nil, fmt.Errorf("received an empty Google Play edit ID")
	}
	return &storeEdit{edits: r.client.Edits, packageName: packageName, id: edit.Id}, nil
}

func (e *storeEdit) discard(ctx context.Context, diagnostics *diag.Diagnostics) {
	if e.committed {
		return
	}
	// Cleanup also runs after cancellation of the Terraform request.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err := e.edits.Delete(e.packageName, e.id).Context(cleanup).Do(); err != nil && !isNotFound(err) {
		diagnostics.AddWarning("Unable to discard Google Play edit", err.Error())
	}
}

func (e *storeEdit) load(ctx context.Context, website, listings bool) error {
	if website {
		details, err := e.edits.Details.Get(e.packageName, e.id).Context(ctx).Do()
		if err != nil {
			return fmt.Errorf("get app details: %w", err)
		}
		e.website = details.ContactWebsite
	}
	if listings {
		result, err := e.edits.Listings.List(e.packageName, e.id).Context(ctx).Do()
		if err != nil {
			return fmt.Errorf("list localized store listings: %w", err)
		}
		e.listings = make(map[string]*androidpublisher.Listing, len(result.Listings))
		for _, listing := range result.Listings {
			e.listings[listing.Language] = listing
		}
	}
	return nil
}

func (r *storePresenceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data storePresenceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	edit, err := r.openEdit(ctx, data.PackageName.ValueString())
	if isNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to open Google Play edit", err.Error())
		return
	}
	defer edit.discard(ctx, &resp.Diagnostics)

	// Only import starts with a package name and no selection of managed fields.
	importing := data.ContactWebsite.IsNull() && data.Listings == nil
	if err := edit.load(ctx, importing || !data.ContactWebsite.IsNull(), importing || len(data.Listings) > 0); err != nil {
		resp.Diagnostics.AddError("Unable to read store presence", err.Error())
		return
	}
	refresh := func(prior types.String, current string) types.String {
		if !prior.IsNull() || (importing && current != "") {
			return types.StringValue(current)
		}
		return types.StringNull()
	}
	data.ContactWebsite = refresh(data.ContactWebsite, edit.website)
	if importing && len(edit.listings) > 0 {
		data.Listings = make(map[string]storeListing)
	}
	for language := range data.Listings {
		if edit.listings[language] == nil {
			delete(data.Listings, language)
		}
	}
	for language, listing := range edit.listings {
		prior, managed := data.Listings[language]
		if !importing && !managed {
			continue
		}
		data.Listings[language] = storeListing{
			Title:            refresh(prior.Title, listing.Title),
			ShortDescription: refresh(prior.ShortDescription, listing.ShortDescription),
			FullDescription:  refresh(prior.FullDescription, listing.FullDescription),
			Video:            refresh(prior.Video, listing.Video),
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *storePresenceResource) apply(ctx context.Context, plan tfsdk.Plan, state *tfsdk.State, diagnostics *diag.Diagnostics) {
	// Terraform may only resolve expression values during apply.
	validateStorePresence(ctx, plan.Get, diagnostics)
	if diagnostics.HasError() {
		return
	}
	var data storePresenceModel
	diagnostics.Append(plan.Get(ctx, &data)...)
	if diagnostics.HasError() {
		return
	}
	edit, err := r.openEdit(ctx, data.PackageName.ValueString())
	if err != nil {
		diagnostics.AddError("Unable to open Google Play edit", err.Error())
		return
	}
	defer edit.discard(ctx, diagnostics)
	if err := edit.load(ctx, !data.ContactWebsite.IsNull(), len(data.Listings) > 0); err != nil {
		diagnostics.AddError("Unable to read store presence", err.Error())
		return
	}
	if err := edit.publish(ctx, data); err != nil {
		diagnostics.AddError("Unable to publish store presence", err.Error())
		return
	}
	diagnostics.Append(state.Set(ctx, &data)...)
}

func (e *storeEdit) publish(ctx context.Context, data storePresenceModel) error {
	changed := false
	if !data.ContactWebsite.IsNull() && data.ContactWebsite.ValueString() != e.website {
		details := &androidpublisher.AppDetails{ContactWebsite: data.ContactWebsite.ValueString()}
		if _, err := e.edits.Details.Patch(e.packageName, e.id, details).Context(ctx).Do(); err != nil {
			return fmt.Errorf("patch contact website: %w", err)
		}
		changed = true
	}
	for _, language := range slices.Sorted(maps.Keys(data.Listings)) {
		current := e.listings[language]
		if current == nil {
			return fmt.Errorf("listing %q does not exist, create it in the Play Console first", language)
		}
		patch := data.Listings[language].patch(current)
		if patch.Title == "" && patch.ShortDescription == "" && patch.FullDescription == "" && patch.Video == "" {
			continue
		}
		if _, err := e.edits.Listings.Patch(e.packageName, e.id, language, patch).Context(ctx).Do(); err != nil {
			return fmt.Errorf("patch listing %q: %w", language, err)
		}
		changed = true
	}
	if !changed {
		return nil
	}
	// Google's default cancels an active review when it submits the new edit.
	if _, err := e.edits.Commit(e.packageName, e.id).ChangesInReviewBehavior("ERROR_IF_IN_REVIEW").Context(ctx).Do(); err != nil {
		return fmt.Errorf("commit Google Play edit: %w", err)
	}
	e.committed = true
	return nil
}

func (l storeListing) patch(current *androidpublisher.Listing) *androidpublisher.Listing {
	changed := func(desired types.String, actual string) string {
		if desired.IsNull() || desired.ValueString() == actual {
			return ""
		}
		return desired.ValueString()
	}
	return &androidpublisher.Listing{
		Title:            changed(l.Title, current.Title),
		ShortDescription: changed(l.ShortDescription, current.ShortDescription),
		FullDescription:  changed(l.FullDescription, current.FullDescription),
		Video:            changed(l.Video, current.Video),
	}
}
