//go:build testhooks

package apitest

func DeliverySettingsGitHub() *FakeGitHubApp {
	return &FakeGitHubApp{
		Installations: map[string]string{"acme/widgets": "read"},
		Workflows: map[string]string{
			"deploy.yml":                      ".github/workflows/deploy.yml",
			".github/workflows/deploy.yml":    ".github/workflows/deploy.yml",
			".github/workflows/PR-CHECKS.yml": ".github/workflows/pr-checks.yml",
			".github/workflows/pr-checks.yml": ".github/workflows/pr-checks.yml",
		},
	}
}
