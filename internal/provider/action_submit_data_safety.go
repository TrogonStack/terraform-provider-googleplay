package provider

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"google.golang.org/api/androidpublisher/v3"
)

var (
	_ provider.ProviderWithActions    = &googlePlayProvider{}
	_ action.ActionWithConfigure      = &submitDataSafetyAction{}
	_ action.ActionWithValidateConfig = &submitDataSafetyAction{}
)

func (p *googlePlayProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{func() action.Action { return &submitDataSafetyAction{} }}
}

type submitDataSafetyAction struct {
	client *androidpublisher.Service
}

type dataSafetyConfig struct {
	PackageName  types.String `tfsdk:"package_name"`
	SafetyLabels types.String `tfsdk:"safety_labels"`
}

func (a *submitDataSafetyAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_submit_data_safety"
}

func (a *submitDataSafetyAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Submit the complete Data safety declaration to Google Play (Terraform 1.14 or later). Export the current CSV in Play Console, review every answer and retain a copy before invocation. Google provides no read endpoint for this declaration. Terraform cannot detect drift or undo a submission. This action does not update the privacy policy URL.",
		Attributes: map[string]schema.Attribute{
			"package_name":  schema.StringAttribute{Required: true, MarkdownDescription: "Package name of the existing app."},
			"safety_labels": schema.StringAttribute{Required: true, MarkdownDescription: "Complete CSV contents from the Play Console Data safety form. The provider checks CSV structure. Google validates the answers."},
		},
	}
}

func (a *submitDataSafetyAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*androidpublisher.Service)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider client", "Expected a Google Play Android Publisher client.")
		return
	}
	a.client = client
}

func (config dataSafetyConfig) validate(diagnostics *diag.Diagnostics) {
	if !config.PackageName.IsUnknown() && !packageNamePattern.MatchString(config.PackageName.ValueString()) {
		diagnostics.AddAttributeError(path.Root("package_name"), "Invalid package name", "Supply an existing app package name.")
	}
	if config.SafetyLabels.IsUnknown() {
		return
	}
	reader := csv.NewReader(strings.NewReader(config.SafetyLabels.ValueString()))
	rows := 0
	for {
		row, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(row) < 3 {
			diagnostics.AddAttributeError(path.Root("safety_labels"), "Invalid Data safety CSV", "Use the complete exported CSV with consistent columns, including question, response and response value.")
			return
		}
		rows++
	}
	if rows < 2 {
		diagnostics.AddAttributeError(path.Root("safety_labels"), "Incomplete Data safety CSV", "Include the header and the answers from Play Console.")
	}
}

func (a *submitDataSafetyAction) ValidateConfig(ctx context.Context, req action.ValidateConfigRequest, resp *action.ValidateConfigResponse) {
	var config dataSafetyConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() {
		config.validate(&resp.Diagnostics)
	}
}

func (a *submitDataSafetyAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config dataSafetyConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	config.validate(&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if a.client == nil || config.PackageName.IsUnknown() || config.SafetyLabels.IsUnknown() {
		resp.Diagnostics.AddError("Data safety submission unavailable", "Configure the provider and supply known package and CSV values.")
		return
	}
	_, err := a.client.Applications.DataSafety(config.PackageName.ValueString(), &androidpublisher.SafetyLabelsUpdateRequest{SafetyLabels: config.SafetyLabels.ValueString()}).Context(ctx).Do()
	if err != nil {
		resp.Diagnostics.AddError("Data safety submission failed", err.Error())
	}
}
