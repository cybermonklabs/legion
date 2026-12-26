package config

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"syscall"

	"github.com/jackc/pgservicefile"

	"github.com/sjawhar/envoy/pgdsn"
)

type KeyFile struct {
	Setting string
	Path    string
}

// the machine identity token file the daemon trades at the secrets broker for its own session and
// registers each Oh My Pi pane's session with (AGENT_SECRETS_MACHINE_TOKEN_FILE, which a pane that
// read it could trade as the daemon), the database connection's password file and client key, the
// PostgreSQL service file, the Google credentials file a configured alert route selects, and the
// daemon's own environment through /proc. The pane seed, the Envoy token and the Dispatch token
// dispatch_token_file holds, which a pane that trades no Dispatch session of its own presents, are
// the panes' by design and are no keys of the daemon's.
// (internal/natsauth's DaemonSeedFileKey and ServiceTokenFileKey) or are the secrets broker's
// client, which the loader has no other use for (envoy's cipherclient.MachineTokenFileVar), and
// the keys are the key table's own (keytable.go).
func DaemonKeyFiles(cfg Config, lookup func(string) (string, bool)) []KeyFile {
	value := func(name string) string { value, _ := lookup(name); return value }
	home := value("HOME")
	underHome := func(rest ...string) string {
		if home == "" {
			return ""
		}
		return filepath.Join(append([]string{home}, rest...)...)
	}
	var service KeyFile
	var entry map[string]string
	if name := cmp.Or(pgdsn.Setting(cfg.PostgresDSN, "service"), value("PGSERVICE")); name != "" {
		service = firstKeyFile(
			KeyFile{"postgres_dsn's servicefile", pgdsn.Setting(cfg.PostgresDSN, "servicefile")},
			KeyFile{"PGSERVICEFILE", value("PGSERVICEFILE")},
			KeyFile{"the daemon user's ~/.pg_service.conf", underHome(".pg_service.conf")})
		entry = serviceEntry(service.Path, name)
	}
	password := firstKeyFile(
		KeyFile{"postgres_dsn's passfile", pgdsn.Setting(cfg.PostgresDSN, "passfile")},
		KeyFile{"the PostgreSQL service's passfile", entry["passfile"]},
		KeyFile{"PGPASSFILE", value("PGPASSFILE")},
		KeyFile{"the daemon user's ~/.pgpass", underHome(".pgpass")})
	clientKey := firstKeyFile(
		KeyFile{"postgres_dsn's sslkey", pgdsn.Setting(cfg.PostgresDSN, "sslkey")},
		KeyFile{"the PostgreSQL service's sslkey", entry["sslkey"]},
		KeyFile{"PGSSLKEY", value("PGSSLKEY")},
		KeyFile{"the daemon user's ~/.postgresql/postgresql.key", underHome(".postgresql", "postgresql.key")})
	alertCredential := alertCredentialsFile(cfg, lookup)
	candidates := []KeyFile{
		{"the configuration file", cfg.ConfigFile},
		{"nats_daemon_nkey_seed_file", cfg.NatsDaemonNkeySeedFile},
		{"NATS_DAEMON_NKEY_SEED_FILE", value("NATS_DAEMON_NKEY_SEED_FILE")},
		{"nats_daemon_service_token_file", cfg.NatsDaemonServiceTokenFile},
		{"NATS_DAEMON_SERVICE_TOKEN_FILE", value("NATS_DAEMON_SERVICE_TOKEN_FILE")},
		{"operator_token_file", cfg.OperatorTokenFile},
		{"github_apps.implement.app_operations_token_file", cfg.GitHubApps.Implement.AppOperationsTokenFile},
		{"github_apps.review.app_operations_token_file", cfg.GitHubApps.Review.AppOperationsTokenFile},
		{"AGENT_SECRETS_MACHINE_TOKEN_FILE", value("AGENT_SECRETS_MACHINE_TOKEN_FILE")},
		service,
		password,
		clientKey,
		alertCredential,
		alertCredentialSource(alertCredential.Path),
		{"this daemon's own environment", fmt.Sprintf("/proc/%d/environ", os.Getpid())},
	}
	var keys []KeyFile
	seen := map[string]bool{}
	for _, key := range candidates {
		if key.Path == "" || seen[key.Path] || !readAsRegularFile(key.Path) {
			continue
		}
		seen[key.Path] = true
		keys = append(keys, key)
	}
	return keys
}

func alertCredentialsFile(cfg Config, lookup func(string) (string, bool)) KeyFile {
	value := func(name string) string { value, _ := lookup(name); return value }
	if cfg.DispatchURL == "" || value("LEGION_ALERT_TOPIC") == "" {
		return KeyFile{}
	}
	if named := value("GOOGLE_APPLICATION_CREDENTIALS"); named != "" {
		return KeyFile{"GOOGLE_APPLICATION_CREDENTIALS", named}
	}
	const file = "application_default_credentials.json"
	if goruntime.GOOS == "windows" {
		return KeyFile{"the daemon user's Google application default credentials", filepath.Join(value("APPDATA"), "gcloud", file)}
	}
	home := value("HOME")
	if home == "" {
		if account, err := user.Current(); err == nil {
			home = account.HomeDir
		}
	}
	return KeyFile{"the daemon user's Google application default credentials", filepath.Join(home, ".config", "gcloud", file)}
}

func alertCredentialSource(path string) KeyFile {
	if path == "" {
		return KeyFile{}
	}
	file, size := openRegularFile(path)
	if file == nil {
		return KeyFile{}
	}
	defer file.Close()
	data, err := io.ReadAll(io.NewSectionReader(file, 0, size))
	if err != nil {
		return KeyFile{}
	}
	for {
		var credential struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(data, &credential); err != nil {
			return KeyFile{}
		}
		switch credential.Type {
		case "external_account":
			var external struct {
				CredentialSource struct {
					File          string `json:"file"`
					EnvironmentID string `json:"environment_id"`
				} `json:"credential_source"`
			}
			if err := json.Unmarshal(data, &external); err != nil {
				return KeyFile{}
			}
			source := external.CredentialSource
			if len(source.EnvironmentID) > 3 && strings.HasPrefix(source.EnvironmentID, "aws") {
				return KeyFile{}
			}
			return KeyFile{"the Google external account's credential_source.file", source.File}
		case "impersonated_service_account":
			var impersonated struct {
				ServiceAccountImpersonationURL string          `json:"service_account_impersonation_url"`
				SourceCredentials              json.RawMessage `json:"source_credentials"`
			}
			if err := json.Unmarshal(data, &impersonated); err != nil {
				return KeyFile{}
			}
			if impersonated.ServiceAccountImpersonationURL == "" || len(impersonated.SourceCredentials) == 0 {
				return KeyFile{}
			}
			data = impersonated.SourceCredentials
		default:
			return KeyFile{}
		}
	}
}

func serviceEntry(path, name string) map[string]string {
	if path == "" {
		return nil
	}
	file, _ := openRegularFile(path)
	if file == nil {
		return nil
	}
	defer file.Close()
	services, err := pgservicefile.ParseServicefile(file)
	if err != nil {
		return nil
	}
	found, err := services.GetService(name)
	if err != nil {
		return nil
	}
	return found.Settings
}

func firstKeyFile(places ...KeyFile) KeyFile {
	for _, place := range places {
		if place.Path != "" {
			return place
		}
	}
	return KeyFile{}
}

func readAsRegularFile(path string) bool {
	file, _ := openRegularFile(path)
	if file == nil {
		return false
	}
	_ = file.Close()
	return true
}

func openRegularFile(path string) (*os.File, int64) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, 0
	}
	return file, info.Size()
}
