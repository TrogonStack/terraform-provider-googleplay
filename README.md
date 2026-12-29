# terraform-provider-googleplay

Manage an existing app's contact website and localized store listings through the Google Play Developer API. Use a separate action to submit a reviewed Data safety declaration.

## Provider configuration

```hcl
provider "googleplay" {
  credentials = file("service-account.json")
}
```

| Attribute                      | Environment variable | Description                                                                                  |
| ------------------------------- | --------------------- | ---------------------------------------------------------------------------------------------- |
| `credentials`                   | `GOOGLE_CREDENTIALS`  | The JSON contents of a Google Cloud service account key. Optional, sensitive.                  |
| `impersonate_service_account`   |                       | Email address of a service account to impersonate using the resolved credentials. Optional.    |

When `credentials` is unset in both configuration and the environment, the provider falls back to [Application Default Credentials](https://cloud.google.com/docs/authentication/application-default-credentials), including Workload Identity Federation, so CI can authenticate without a static key.

## Resources

[googleplay_store_presence](docs/resources/store_presence.md) manages the website and existing localized listings in one edit per package. Import by package name. Use a dedicated publisher identity. Google can invalidate an open edit when the same identity starts another edit, including during a Terraform refresh.

## Data safety

[googleplay_submit_data_safety](docs/actions/submit_data_safety.md) requires Terraform 1.14 or later. Export the full CSV from Play Console, review the answers, and keep the previous export for recovery. To change an account deletion link, first confirm the field in the app's export. Google provides no readback through this endpoint. Verify the resulting declaration in Play Console.

Use the [action example](examples/actions/googleplay_submit_data_safety/action.tf) and invoke it explicitly:

```sh
terraform plan -invoke=action.googleplay_submit_data_safety.app
terraform apply -invoke=action.googleplay_submit_data_safety.app
```

The store contact website and the Data safety form do not set the app's privacy policy URL. Manage that URL in Play Console.
