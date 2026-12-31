package config

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"syscall"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/logincreds"
	"github.com/aws/aws-sdk-go-v2/credentials/ssocreds"
	"github.com/jackc/pgservicefile"

	"github.com/sjawhar/envoy/pgdsn"
	"github.com/sjawhar/legion/daemon/internal/alertline"
)

type KeyFile struct {
	Setting string
	Path    string
}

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
	if cfg.DispatchURL != "" && value(alertline.SNSTopicVariable) != "" {
		candidates = append(candidates, snsCredentialFiles(value)...)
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

func snsCredentialFiles(value func(string) string) []KeyFile {
	home := value("HOME")
	if goruntime.GOOS == "windows" {
		home = value("USERPROFILE")
	}
	if home == "" {
		if account, err := user.Current(); err == nil {
			home = account.HomeDir
		}
	}
	credentials := firstKeyFile(
		KeyFile{"AWS_SHARED_CREDENTIALS_FILE", value("AWS_SHARED_CREDENTIALS_FILE")},
		KeyFile{"the daemon user's ~/.aws/credentials", filepath.Join(home, ".aws", "credentials")})
	settings := firstKeyFile(
		KeyFile{"AWS_CONFIG_FILE", value("AWS_CONFIG_FILE")},
		KeyFile{"the daemon user's ~/.aws/config", filepath.Join(home, ".aws", "config")})
	return []KeyFile{credentials, settings, snsTokenFile(home, credentials.Path, settings.Path, value)}
}

func snsTokenFile(home, credentials, settings string, value func(string) string) KeyFile {
	// The SNS route uses the SDK's default credential chain without a programmatic profile option.
	accessKey := cmp.Or(value("AWS_ACCESS_KEY_ID"), value("AWS_ACCESS_KEY"))
	secretKey := cmp.Or(value("AWS_SECRET_ACCESS_KEY"), value("AWS_SECRET_KEY"))
	if accessKey != "" && secretKey != "" {
		return KeyFile{}
	}
	if token := value("AWS_WEB_IDENTITY_TOKEN_FILE"); token != "" {
		if value("AWS_ROLE_ARN") == "" {
			return KeyFile{}
		}
		return KeyFile{"AWS_WEB_IDENTITY_TOKEN_FILE", token}
	}

	regularFile := func(path string) []string {
		if readAsRegularFile(path) {
			return []string{path}
		}
		return []string{}
	}
	name := cmp.Or(value("AWS_PROFILE"), value("AWS_DEFAULT_PROFILE"))
	profile, err := awsconfig.LoadSharedConfigProfile(context.Background(), cmp.Or(name, "default"), func(opts *awsconfig.LoadSharedConfigOptions) {
		opts.CredentialsFiles = regularFile(credentials)
		opts.ConfigFiles = regularFile(settings)
	})
	if err != nil {
		if _, missing := err.(awsconfig.SharedConfigProfileNotExistError); name != "" || !missing {
			return KeyFile{}
		}
	}
	for profile.Source != nil {
		profile = *profile.Source
	}

	switch {
	case profile.Credentials.HasKeys():
		return KeyFile{}
	case profile.CredentialSource != "" && profile.CredentialSource != "EcsContainer":
		return KeyFile{}
	case profile.CredentialSource == "EcsContainer":
		return snsContainerTokenFile(value)
	case profile.WebIdentityTokenFile != "":
		return KeyFile{"the AWS profile's web_identity_token_file", profile.WebIdentityTokenFile}
	case profile.SSOSession != nil:
		return snsSSOTokenFile(home, profile.SSOSession.Name)
	case profile.SSOStartURL != "":
		return snsSSOTokenFile(home, profile.SSOStartURL)
	case profile.LoginSession != "":
		dir := cmp.Or(value("AWS_LOGIN_CACHE_DIRECTORY"), filepath.Join(home, ".aws", "login", "cache"))
		path, _ := logincreds.StandardCachedTokenFilepath(profile.LoginSession, dir)
		return KeyFile{"the AWS profile's login token", path}
	case profile.CredentialProcess != "":
		return KeyFile{}
	default:
		return snsContainerTokenFile(value)
	}
}

func snsContainerTokenFile(value func(string) string) KeyFile {
	if value("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI") == "" && value("AWS_CONTAINER_CREDENTIALS_FULL_URI") == "" {
		return KeyFile{}
	}
	return KeyFile{"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", value("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE")}
}

func snsSSOTokenFile(home, key string) KeyFile {
	path, err := ssocreds.StandardCachedTokenFilepath(key)
	if err != nil || home == "" {
		return KeyFile{}
	}
	return KeyFile{"the AWS profile's single sign-on token", filepath.Join(home, ".aws", "sso", "cache", filepath.Base(path))}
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
