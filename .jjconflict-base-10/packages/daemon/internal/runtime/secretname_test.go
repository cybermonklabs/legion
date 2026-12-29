package runtime

import "testing"

func TestIsSecretLikeName(t *testing.T) {
	for name, want := range map[string]bool{
		"ANTHROPIC_API_KEY":          true,
		"GH_TOKEN":                   true,
		"LEGION_GRANT":               true,
		"db_password":                true,
		"CLIENT_SECRET_FILE":         true,
		"GITHUB_PAT":                 true,
		"AWS_CREDENTIALS":            true,
		"MY_PRIVATE_KEY_PATH":        true,
		"X_PASSWD":                   true,
		"NATS_NKEY_SEED":             true,
		"NATS_NKEY_SEED_FILE":        true,
		"nats_nkey_seed":             true,
		"NATS_DAEMON_NKEY_SEED":      true,
		"NATS_DAEMON_NKEY_SEED_FILE": true,
		"SEEDLING":                   false,
		"X_SEEDS":                    false,
		"TOKENIZER":                  false,
		"X_PATH":                     false,
		"X_KEYBOARD":                 false,
		"PATH":                       false,
		"HOME":                       false,
		"XDG_CONFIG_HOME":            false,
		"LEGION_BOOT_TOKEN_FILE":     true,
	} {
		if got := IsSecretLikeName(name); got != want {
			t.Errorf("IsSecretLikeName(%q) = %v, want %v", name, got, want)
		}
	}
}
