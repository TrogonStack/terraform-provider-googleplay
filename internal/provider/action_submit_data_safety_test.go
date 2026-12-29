package provider

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestSubmitDataSafety(t *testing.T) {
	const answers = "Question ID,Response,Response value\r\nquestion,answer,\"value, quoted\"\r\n"
	for _, test := range []struct {
		name, contents string
		status         int
	}{
		{"valid", answers, 200},
		{"rejected", answers, 400},
		{"header only", "question,response,value", 0},
		{"ragged", "question,response,value\na,b", 0},
		{"empty", "", 0},
		{"plain URL", "https://example.com/delete-account", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			var calls atomic.Int32
			service := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "POST" || r.URL.Path != "/androidpublisher/v3/applications/com.example.app/dataSafety" {
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["safetyLabels"] != answers {
					t.Error("expected an unchanged CSV in safetyLabels")
				}
				w.Header().Set("Content-Type", "application/json")
				if test.status != 0 {
					w.WriteHeader(test.status)
				}
				_, _ = w.Write([]byte("{}"))
			})
			a := New("test")().(provider.ProviderWithActions).Actions(ctx)[0]()
			var setup action.ConfigureResponse
			a.(action.ActionWithConfigure).Configure(ctx, action.ConfigureRequest{ProviderData: service}, &setup)
			var schema action.SchemaResponse
			a.Schema(ctx, action.SchemaRequest{}, &schema)
			if setup.Diagnostics.HasError() || schema.Diagnostics.HasError() {
				t.Fatal("unexpected configuration error")
			}
			config := tfsdk.Config{Schema: schema.Schema, Raw: tftypes.NewValue(schema.Schema.Type().TerraformType(ctx), map[string]tftypes.Value{
				"package_name":  tftypes.NewValue(tftypes.String, "com.example.app"),
				"safety_labels": tftypes.NewValue(tftypes.String, test.contents),
			})}
			var validation action.ValidateConfigResponse
			a.(action.ActionWithValidateConfig).ValidateConfig(ctx, action.ValidateConfigRequest{Config: config}, &validation)
			if validation.Diagnostics.HasError() != (test.status == 0) || calls.Load() != 0 {
				t.Fatalf("unexpected validation: %v", validation.Diagnostics)
			}
			var result action.InvokeResponse
			a.Invoke(ctx, action.InvokeRequest{Config: config}, &result)
			if result.Diagnostics.HasError() != (test.status != 200) {
				t.Fatalf("unexpected result: %v", result.Diagnostics)
			}
			want := int32(1)
			if test.status == 0 {
				want = 0
			}
			if calls.Load() != want {
				t.Errorf("got %d requests, want %d", calls.Load(), want)
			}
		})
	}
}
