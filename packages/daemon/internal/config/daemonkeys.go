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

// KeyFile is one file the daemon reads a secret of its own from: Setting is the key or the
// variable the operator named it with, as a refusal prints it, and Path the file. Neither is a
// secret, and no caller prints what the file holds.
type KeyFile struct {
	Setting string
	Path    string
}

// DaemonKeyFiles is every file the daemon reads a secret of its own from, which a boot under a
// pane user asks that user whether it can read (the daemon's readTmux): the configuration file
// where the file itself holds the database URL or an App key (ConfigFile), each of the daemon's
// own NATS files that is set, the operator bearer's file, the App operations account token files,
// the machine identity token file the daemon trades at the secrets broker for its own session and
// registers each Oh My Pi pane's session with (AGENT_SECRETS_MACHINE_TOKEN_FILE, which a pane that
// read it could trade as the daemon), the database connection's password file and client key, the
// PostgreSQL service file, the Google credentials file a configured alert route selects, and the
// daemon's own environment through /proc. The pane seed, the Envoy token and the Dispatch token
// dispatch_token_file holds, which a pane that trades no Dispatch session of its own presents, are
// the panes' by design and are no keys of the daemon's.
//
// lookup is the daemon's own environment, the form boot reads it in: the variables that name a
// file or a service here, and HOME, from which the defaults the driver falls back to are made
// (`~/.pgpass`, `~/.postgresql/postgresql.key` and `~/.pg_service.conf`).
//
// Only a path the daemon itself reads as a regular file is answered, and each path once, under
// the first setting that named it. That is what keeps a secret pasted where a path goes — a
// password written into `passfile=` — out of the request the probe writes to the pane user's
// helper, which reads it as that user: it is no file, so nothing is asked about it. A path that
// is not there is left out for the same reason: the
// two home defaults exist on some hosts and not others, and a file nobody has is no key.
//
// The settings are written out here because the packages that own those names import this one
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
	// The service the connection reads settings from, as pgx selects one: the DSN's own service,
	// else PGSERVICE. Its file — the DSN's servicefile, which pgx takes as libpq does not, else
	// PGSERVICEFILE, else the daemon user's ~/.pg_service.conf — may hold the password itself, and
	// its entry may name a password file and a client key (serviceEntry), which pgx reads over the
	// variables and under the DSN's own (pgconn's ParseConfig merges the defaults, the environment,
	// the service and the DSN in that order).
	var service KeyFile
	var entry map[string]string
	if name := cmp.Or(pgdsn.Setting(cfg.PostgresDSN, "service"), value("PGSERVICE")); name != "" {
		service = firstKeyFile(
			KeyFile{"postgres_dsn's servicefile", pgdsn.Setting(cfg.PostgresDSN, "servicefile")},
			KeyFile{"PGSERVICEFILE", value("PGSERVICEFILE")},
			KeyFile{"the daemon user's ~/.pg_service.conf", underHome(".pg_service.conf")})
		entry = serviceEntry(service.Path, name)
	}
	// The password file and the client key, each the first of the places the driver reads it
	// from: the DSN's own setting, which pgdsn.Setting answers as libpq reads it, the selected
	// service's entry, the variable, and the daemon user's default.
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
		{"dispatch.runtime_token_file", cfg.DispatchRuntimeTokenFile},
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

// alertCredentialsFile is the file the alert route's Application Default Credentials selects:
// GOOGLE_APPLICATION_CREDENTIALS first, else the Google auth library's well-known file. The
// library reads neither CLOUDSDK_CONFIG nor XDG_CONFIG_HOME for that default; on Unix it uses
// HOME, falling back to user.Current, then .config/gcloud/application_default_credentials.json.
// Both cloud.google.com/go/auth's DetectDefault and the older x/oauth2/google fallback select
// these paths in this order. With no workflow or no alert topic the daemon makes no Pub/Sub
// client and reads no ADC file. With neither file readable it authenticates through metadata,
// and DaemonKeyFiles' regular-file filter adds nothing. The probe sends only selected paths to
// the helper and tries no metadata request of its own.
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

// alertCredentialSource names the file an external-account ADC uses as its subject token, also
// when reached through an impersonated_service_account's source_credentials. Only those two ADC
// types select these fields. The AWS provider takes precedence over credential_source.file;
// otherwise the file takes precedence over URL and executable sources, as both Google auth
// libraries select it. Paths stay as written: the libraries open a relative path from the
// process's working directory, not from the ADC's directory.
//
// Only the selected ADC is opened, as serviceEntry opens its selected service file
// (openRegularFile). The read is bounded to that opened file's size, so an append cannot keep it
// reading. JSON and read errors add no source file and change no auth
// setting. Only the selected path is returned; neither the document nor a subject token is
// logged or sent to the helper. DaemonKeyFiles applies its regular-file filter to that path too.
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

// serviceEntry is the settings of the service name in the PostgreSQL service file at path, as pgx
// reads them (pgservicefile), or none where this daemon reads no such entry there: a file that is
// not there, that is no regular file, that does not parse or that holds no such service gives a
// connection none of its settings either, since pgx then refuses to connect. The file is opened as
// readAsRegularFile opens one (openRegularFile), so a named pipe at the path holds no boot. Its
// settings are read for the paths they name alone, which DaemonKeyFiles then asks about as it asks
// about any path: a password the entry holds is never handed on.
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

// firstKeyFile is the first of the places a key is read from that names a path at all, and the
// zero KeyFile where none does.
func firstKeyFile(places ...KeyFile) KeyFile {
	for _, place := range places {
		if place.Path != "" {
			return place
		}
	}
	return KeyFile{}
}

// readAsRegularFile reports whether this process reads path as a regular file, which is the one
// test a path passes before the daemon asks another user about it (DaemonKeyFiles). The file is
// opened and closed unread (openRegularFile): a path the daemon cannot open is one it reads no key
// from, whatever stat says of it.
func readAsRegularFile(path string) bool {
	file, _ := openRegularFile(path)
	if file == nil {
		return false
	}
	_ = file.Close()
	return true
}

// openRegularFile is the one way this file opens a path the configuration or the environment
// names, for each of its three reads (readAsRegularFile, serviceEntry, alertCredentialSource): read
// only, and O_NONBLOCK, for the reason readSecretFile carries it, that the open of a named pipe
// nobody writes to would otherwise wait for a writer and hold the boot. It is the open descriptor
// that is examined, as readSecretFile examines the file it read: one path resolution, so the file
// answered for is the file that was opened. It answers that file and its size where the descriptor
// is a regular file, which the caller closes, and nil where the open fails or the descriptor is
// anything else, closing what it opened. It reads nothing of the file and logs nothing of it.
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
