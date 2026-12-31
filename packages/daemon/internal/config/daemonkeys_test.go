package config

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/endpointcreds"

	"github.com/sjawhar/legion/daemon/internal/alertline"
)

const noKeyOfItsOwnFile = `project: DEMO
state_dir: /var/lib/legion
dispatch_url: http://127.0.0.1:8080
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
projects:
  DEMO: {}
gates:
  design: root-issues
github_apps:
  implement:
    app_id: "1"
    private_key_command: /opt/legion/implement-key
  review:
    app_id: "2"
    private_key_command: /opt/legion/review-key
nats_urls: [nats://127.0.0.1:4222]
`

func TestDaemonKeyFilesNamesEachKeyTheDaemonRead(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(filepath.Join(home, ".postgresql"), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	daemonSeed, daemonSeedVariable := write("daemon.nk"), write("daemon-variable.nk")
	serviceToken, serviceTokenVariable := write("service.jwt"), write("service-variable.jwt")
	operator := write("operator-token")
	machineToken := write("machine-token")
	passfile, pgpassfile, ownPgpass := write("dsn pgpass"), write("variable-pgpass"), filepath.Join(home, ".pgpass")
	clientKey, pgsslkey, ownClientKey := write("dsn.key"), write("variable.key"), filepath.Join(home, ".postgresql", "postgresql.key")
	for _, path := range []string{ownPgpass, ownClientKey} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const plantedUserinfo = "hunter2"
	missing := filepath.Join(dir, "nobody-wrote-this")
	servicePass, serviceKey := write("service pgpass"), write("service.key")
	serviceFile, ownServiceFile := filepath.Join(dir, "pg_service.conf"), filepath.Join(home, ".pg_service.conf")
	services := "[legion]\nhost=db.internal.example\npassfile=" + servicePass + "\nsslkey=" + serviceKey + "\n[planted]\npassfile=" + plantedUserinfo + "\n"
	for _, path := range []string{serviceFile, ownServiceFile} {
		if err := os.WriteFile(path, []byte(services), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	google := write("google.json")
	googleHome := filepath.Join(dir, "google-home")
	googleDefault := write(filepath.Join("google-home", ".config", "gcloud", "application_default_credentials.json"))
	googleUnused := write(filepath.Join("unused-gcloud", "application_default_credentials.json"))
	alerts := Config{DispatchURL: "https://dispatch.example.test"}
	const alertTopic = "projects/scratch-project/topics/alerts"
	googleSubject := write("google-subject-token")
	external := fmt.Sprintf(`{"type":"external_account","audience":"//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/test/providers/test","subject_token_type":"urn:ietf:params:oauth:token-type:jwt","token_url":"https://sts.googleapis.com/v1/token","credential_source":{"file":%q}}`, googleSubject)
	impersonated := func(source string) string {
		return `{"type":"impersonated_service_account","service_account_impersonation_url":"https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/test@example.invalid:generateAccessToken","source_credentials":` + source + `}`
	}
	adc := func(name, body string) string {
		t.Helper()
		path := write(name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	externalADC := adc("external.json", external)
	impersonatedADC := adc("impersonated.json", impersonated(external))
	nestedADC := adc("nested-impersonated.json", impersonated(impersonated(external)))
	unusedSourceADC := adc("authorized-user.json", fmt.Sprintf(`{"type":"authorized_user","credential_source":{"file":%q},"source_credentials":%s}`, googleSubject, external))
	awsADC := adc("aws.json", strings.Replace(external, `"credential_source":{`, `"credential_source":{"environment_id":"aws1",`, 1))
	noImpersonationADC := adc("no-impersonation-url.json", `{"type":"impersonated_service_account","source_credentials":`+external+`}`)
	pastedSourceADC := adc("pasted-source.json", strings.Replace(external, googleSubject, plantedUserinfo, 1))

	url := func(query string) string { return "postgres://legion@db.internal.example:5432/legion?" + query }
	loaded := func(body string, environ map[string]string) Config {
		t.Helper()
		path := filepath.Join(t.TempDir(), "legion.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadForValidation(path, func(name string) string { return environ[name] })
		if err != nil {
			t.Fatalf("load the configuration: %v", err)
		}
		return cfg
	}

	for _, tc := range []struct {
		name    string
		cfg     Config
		environ map[string]string
		want    []string
	}{
		{name: "the configuration file holds the database URL and the App keys",
			cfg: loaded(minimalFile, nil), want: []string{"the configuration file"}},
		{name: "the configuration file holds no key of the daemon's own",
			cfg:     loaded(noKeyOfItsOwnFile, map[string]string{"LEGION_POSTGRES_DSN": url("sslmode=disable")}),
			environ: map[string]string{"LEGION_POSTGRES_DSN": url("sslmode=disable")}},
		{name: "every NATS file the daemon reads its own credential from",
			cfg: Config{NatsDaemonNkeySeedFile: daemonSeed, NatsDaemonServiceTokenFile: serviceToken},
			environ: map[string]string{
				"NATS_DAEMON_NKEY_SEED_FILE": daemonSeedVariable, "NATS_DAEMON_SERVICE_TOKEN_FILE": serviceTokenVariable},
			want: []string{"nats_daemon_nkey_seed_file", "NATS_DAEMON_NKEY_SEED_FILE", "nats_daemon_service_token_file", "NATS_DAEMON_SERVICE_TOKEN_FILE"}},
		{name: "the operator bearer's file", cfg: Config{OperatorTokenFile: operator}, want: []string{"operator_token_file"}},
		{name: "the machine identity token file the daemon's environment names",
			environ: map[string]string{"AGENT_SECRETS_MACHINE_IDENTITY": "kubernetes", "AGENT_SECRETS_MACHINE_TOKEN_FILE": machineToken},
			want:    []string{"AGENT_SECRETS_MACHINE_TOKEN_FILE"}},
		{name: "the alert route's Google credentials variable wins over the default",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": google, "HOME": googleHome},
			want: []string{"GOOGLE_APPLICATION_CREDENTIALS"}},
		{name: "the alert route reads its well-known Google credentials file, not gcloud or XDG overrides",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "HOME": googleHome,
				"CLOUDSDK_CONFIG": filepath.Dir(googleUnused), "XDG_CONFIG_HOME": filepath.Dir(googleUnused)},
			want: []string{"the daemon user's Google application default credentials"}},
		{name: "an explicit missing Google credentials file does not fall back to the default",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": missing, "HOME": googleHome}},
		{name: "no alert topic reads no Google credentials file",
			cfg: alerts, environ: map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": google, "HOME": googleHome}},
		{name: "no workflow reads no Google credentials file",
			environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": google, "HOME": googleHome}},
		{name: "metadata identity names no Google credentials file",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "HOME": filepath.Join(dir, "no-google-home"),
				"CLOUDSDK_CONFIG": filepath.Dir(googleUnused), "XDG_CONFIG_HOME": filepath.Dir(googleUnused)}},
		{name: "a credential pasted where a Google credentials path goes is not sent to the probe",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": plantedUserinfo, "HOME": googleHome}},
		{name: "a directory named as Google credentials is not sent to the probe",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": dir, "HOME": googleHome}},
		{name: "the alert route's external-account subject-token file",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": externalADC},
			want: []string{"GOOGLE_APPLICATION_CREDENTIALS", "the Google external account's credential_source.file"}},
		{name: "an impersonated account selects its external-account source's file",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": impersonatedADC},
			want: []string{"GOOGLE_APPLICATION_CREDENTIALS", "the Google external account's credential_source.file"}},
		{name: "nested impersonated accounts select the innermost external-account file",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": nestedADC},
			want: []string{"GOOGLE_APPLICATION_CREDENTIALS", "the Google external account's credential_source.file"}},
		{name: "an authorized user ignores unrelated credential_source and source_credentials fields",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": unusedSourceADC},
			want: []string{"GOOGLE_APPLICATION_CREDENTIALS"}},
		{name: "the AWS provider leaves a credential_source.file unused",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": awsADC},
			want: []string{"GOOGLE_APPLICATION_CREDENTIALS"}},
		{name: "an impersonated account with no URL selects no source credentials",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": noImpersonationADC},
			want: []string{"GOOGLE_APPLICATION_CREDENTIALS"}},
		{name: "an unselected ADC's subject-token file is unused",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": google, "HOME": filepath.Dir(externalADC)},
			want: []string{"GOOGLE_APPLICATION_CREDENTIALS"}},
		{name: "a credential pasted where a subject-token path goes is not sent to the probe",
			cfg: alerts, environ: map[string]string{"LEGION_ALERT_TOPIC": alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": pastedSourceADC},
			want: []string{"GOOGLE_APPLICATION_CREDENTIALS"}},
		{name: "the password file the URL names, over the variable and the default",
			cfg:     Config{PostgresDSN: url("passfile=" + strings.ReplaceAll(passfile, " ", "%20"))},
			environ: map[string]string{"PGPASSFILE": pgpassfile, "HOME": home},
			want:    []string{"postgres_dsn's passfile", "the daemon user's ~/.postgresql/postgresql.key"}},
		{name: "the password file a keyword DSN names",
			cfg:  Config{PostgresDSN: "host=db.internal.example user=legion passfile='" + passfile + "'"},
			want: []string{"postgres_dsn's passfile"}},
		{name: "the password file the last of two passfile keywords names",
			cfg:  Config{PostgresDSN: "host=db.internal.example passfile=" + plantedUserinfo + " passfile='" + passfile + "'"},
			want: []string{"postgres_dsn's passfile"}},
		{name: "the password file the variable names, over the default",
			cfg:     Config{PostgresDSN: url("sslmode=disable")},
			environ: map[string]string{"PGPASSFILE": pgpassfile, "HOME": home},
			want:    []string{"PGPASSFILE", "the daemon user's ~/.postgresql/postgresql.key"}},
		{name: "the daemon user's own password file",
			cfg:     Config{PostgresDSN: url("sslmode=disable")},
			environ: map[string]string{"HOME": home},
			want:    []string{"the daemon user's ~/.pgpass", "the daemon user's ~/.postgresql/postgresql.key"}},
		{name: "the client key the URL names, over the variable",
			cfg:     Config{PostgresDSN: url("sslkey=" + clientKey)},
			environ: map[string]string{"PGSSLKEY": pgsslkey},
			want:    []string{"postgres_dsn's sslkey"}},
		{name: "the client key the variable names",
			cfg:     Config{PostgresDSN: url("sslmode=verify-full")},
			environ: map[string]string{"PGSSLKEY": pgsslkey},
			want:    []string{"PGSSLKEY"}},
		{name: "the service the URL selects, in the file the variable names, and the files its entry names over the variables",
			cfg:     Config{PostgresDSN: url("service=legion")},
			environ: map[string]string{"PGSERVICEFILE": serviceFile, "PGPASSFILE": pgpassfile, "PGSSLKEY": pgsslkey, "HOME": home},
			want:    []string{"PGSERVICEFILE", "the PostgreSQL service's passfile", "the PostgreSQL service's sslkey"}},
		{name: "the service the variable selects, in the daemon user's own service file",
			cfg:     Config{PostgresDSN: url("sslmode=disable")},
			environ: map[string]string{"PGSERVICE": "legion", "HOME": home},
			want:    []string{"the daemon user's ~/.pg_service.conf", "the PostgreSQL service's passfile", "the PostgreSQL service's sslkey"}},
		{name: "the service file a keyword DSN names, over the variable",
			cfg:     Config{PostgresDSN: "host=db.internal.example service=legion servicefile='" + serviceFile + "'"},
			environ: map[string]string{"PGSERVICEFILE": ownServiceFile},
			want:    []string{"postgres_dsn's servicefile", "the PostgreSQL service's passfile", "the PostgreSQL service's sslkey"}},
		{name: "the password file the URL names, over the service's",
			cfg:     Config{PostgresDSN: url("service=legion&passfile=" + strings.ReplaceAll(passfile, " ", "%20"))},
			environ: map[string]string{"PGSERVICEFILE": serviceFile},
			want:    []string{"postgres_dsn's passfile", "PGSERVICEFILE", "the PostgreSQL service's sslkey"}},
		{name: "a service whose entry names a password where its passfile goes",
			cfg:     Config{PostgresDSN: url("service=planted")},
			environ: map[string]string{"PGSERVICEFILE": serviceFile, "HOME": home},
			want:    []string{"PGSERVICEFILE", "the daemon user's ~/.postgresql/postgresql.key"}},
		{name: "a setting that names no file the daemon reads",
			cfg:     Config{PostgresDSN: url("passfile=" + plantedUserinfo), OperatorTokenFile: missing},
			environ: map[string]string{"PGSSLKEY": dir, "HOME": filepath.Join(dir, "nobody-lives-here"), "AGENT_SECRETS_MACHINE_TOKEN_FILE": plantedUserinfo}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := DaemonKeyFiles(tc.cfg, func(name string) (string, bool) {
				value, set := tc.environ[name]
				return value, set
			})
			var settings []string
			for _, key := range keys {
				if strings.HasPrefix(key.Path, "/proc/") {
					continue
				}
				settings = append(settings, key.Setting)
				if key.Path == "" || strings.Contains(key.Path, plantedUserinfo) {
					t.Errorf("the key %s names %q, which is no file this daemon read", key.Setting, key.Path)
				}
				if want := map[string]string{
					"AGENT_SECRETS_MACHINE_TOKEN_FILE":                         tc.environ["AGENT_SECRETS_MACHINE_TOKEN_FILE"],
					"GOOGLE_APPLICATION_CREDENTIALS":                           tc.environ["GOOGLE_APPLICATION_CREDENTIALS"],
					"the daemon user's Google application default credentials": googleDefault,
					"the Google external account's credential_source.file":     googleSubject,
				}[key.Setting]; want != "" && key.Path != want {
					t.Errorf("the key %s names %q, want the file the daemon selected, %q", key.Setting, key.Path, want)
				}
			}
			slices.Sort(settings)
			want := slices.Sorted(slices.Values(tc.want))
			if !slices.Equal(settings, want) {
				t.Errorf("DaemonKeyFiles named %q, want %q", settings, want)
			}
			own := fmt.Sprintf("/proc/%d/environ", os.Getpid())
			if !slices.ContainsFunc(keys, func(key KeyFile) bool { return key.Path == own }) {
				t.Errorf("DaemonKeyFiles named %+v, want %s among them", keys, own)
			}
		})
	}
}

// Not parallel: the SDK snapshots its default paths at package init, so the test replaces them for its temporary home.
func TestDaemonKeyFilesIncludesSNSCredentials(t *testing.T) {
	home := t.TempDir()
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "AWS_") {
			t.Setenv(name, "")
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	write := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	defaultConfig := write(awsconfig.DefaultSharedConfigFilename())
	defaultCredentials := write(awsconfig.DefaultSharedCredentialsFilename())
	originalConfigFiles := awsconfig.DefaultSharedConfigFiles
	originalCredentialsFiles := awsconfig.DefaultSharedCredentialsFiles
	t.Cleanup(func() {
		awsconfig.DefaultSharedConfigFiles = originalConfigFiles
		awsconfig.DefaultSharedCredentialsFiles = originalCredentialsFiles
	})
	awsconfig.DefaultSharedConfigFiles = []string{defaultConfig}
	awsconfig.DefaultSharedCredentialsFiles = []string{defaultCredentials}

	customCredentials := write(filepath.Join(home, "alert-credentials.ini"))
	customConfig := write(filepath.Join(home, "alert-config.ini"))
	webToken := write(filepath.Join(home, "workload-token"))
	containerToken := write(filepath.Join(home, "container-token"))
	const webIdentity = "fixture-publisher-identity"
	const staleIdentity = "fixture-stale-identity"
	staleWebToken := write(filepath.Join(home, "stale-workload-token"))
	for path, token := range map[string]string{webToken: webIdentity, staleWebToken: staleIdentity} {
		if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const topic = "arn:aws:sns:us-west-2:111122223333:alerts"
	const role = "arn:aws:iam::111122223333:role/test-alerts"
	profileConfig := write(filepath.Join(home, "named-profiles.ini"))
	ssoToken := write(filepath.Join(home, ".aws", "sso", "cache", "d12208e38164f558a1d06c99432ab77dbb346c45.json"))
	legacySSOToken := write(filepath.Join(home, ".aws", "sso", "cache", "488d68ea5a9c7c4d10abd8f2af5202acf67f6883.json"))
	loginToken := write(filepath.Join(home, "login-cache", "c00abbe95f62e4f1bbf0bdfb7013cfae8348e597df701fb9bf60fc464fa207d5.json"))
	sharedFiles := []string{defaultConfig, defaultCredentials, customConfig, customCredentials, profileConfig}

	if err := os.WriteFile(profileConfig, fmt.Appendf(nil, `[default]
role_arn = %[1]s
web_identity_token_file = %[3]s

[profile alerts]
role_arn = %[1]s
source_profile = identity

[profile identity]
role_arn = %[1]s
web_identity_token_file = %[2]s

[profile workforce]
sso_session = test-sso
sso_account_id = 111122223333
sso_role_name = Alerts

[sso-session test-sso]
sso_start_url = https://test.awsapps.example/start
sso_region = us-west-2

[profile legacy]
sso_start_url = https://test.awsapps.example/start
sso_region = us-west-2
sso_account_id = 111122223333
sso_role_name = Alerts

[profile interactive]
login_session = test-login
`, role, webToken, staleWebToken), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name           string
		env            map[string]string
		token          string
		identity       string
		accessKey      string
		profileRefusal string
	}{
		{name: "disabled alerts leave AWS files unused"},
		{name: "default profile files", env: map[string]string{alertline.SNSTopicVariable: topic}},
		{name: "the credentials override leaves the default file unused", env: map[string]string{
			alertline.SNSTopicVariable: topic, "AWS_SHARED_CREDENTIALS_FILE": customCredentials,
		}},
		{name: "an explicit web identity leaves the container token unused", env: map[string]string{
			alertline.SNSTopicVariable:               topic,
			"AWS_SHARED_CREDENTIALS_FILE":            customCredentials,
			"AWS_CONFIG_FILE":                        customConfig,
			"AWS_ROLE_ARN":                           role,
			"AWS_WEB_IDENTITY_TOKEN_FILE":            webToken,
			"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI": "/test-role",
			"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": containerToken,
		}, token: webToken, identity: webIdentity},
		{name: "a missing explicit profile leaves the web identity token unused", env: map[string]string{
			alertline.SNSTopicVariable:    topic,
			"AWS_PROFILE":                 "missing-profile",
			"AWS_ROLE_ARN":                role,
			"AWS_WEB_IDENTITY_TOKEN_FILE": webToken,
		}, profileRefusal: "missing-profile"},
		{name: "static keys leave the readable stale token files unused", env: map[string]string{
			alertline.SNSTopicVariable:               topic,
			"AWS_ACCESS_KEY_ID":                      "fixture-access-key",
			"AWS_SECRET_ACCESS_KEY":                  "fixture-secret-key",
			"AWS_ROLE_ARN":                           role,
			"AWS_WEB_IDENTITY_TOKEN_FILE":            staleWebToken,
			"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI": "/test-role",
			"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": containerToken,
		}, accessKey: "fixture-access-key"},
		{name: "a container endpoint selects its token file", env: map[string]string{
			alertline.SNSTopicVariable:               topic,
			"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI": "/test-role",
			"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": containerToken,
		}, token: containerToken},
		{name: "a missing default-profile alias still selects the container token", env: map[string]string{
			alertline.SNSTopicVariable:               topic,
			"AWS_DEFAULT_PROFILE":                    "missing-profile",
			"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI": "/test-role",
			"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": containerToken,
		}, token: containerToken},
		{name: "without a container endpoint its token is unused", env: map[string]string{
			alertline.SNSTopicVariable:               topic,
			"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": containerToken,
		}},
		{name: "the default profile selects its own web identity token", env: map[string]string{
			alertline.SNSTopicVariable: topic, "AWS_CONFIG_FILE": profileConfig,
		}, token: staleWebToken, identity: staleIdentity},
		{name: "a private role profile links to the readable web identity token", env: map[string]string{
			alertline.SNSTopicVariable: topic, "AWS_CONFIG_FILE": profileConfig, "AWS_DEFAULT_PROFILE": "alerts",
		}, token: webToken, identity: webIdentity},
		{name: "a single sign-on profile selects its named session cache", env: map[string]string{
			alertline.SNSTopicVariable: topic, "AWS_CONFIG_FILE": profileConfig, "AWS_PROFILE": "workforce",
		}, token: ssoToken},
		{name: "the legacy single sign-on cache follows the start URL", env: map[string]string{
			alertline.SNSTopicVariable: topic, "AWS_CONFIG_FILE": profileConfig, "AWS_PROFILE": "legacy",
		}, token: legacySSOToken},
		{name: "an AWS login profile uses its configured cache directory", env: map[string]string{
			alertline.SNSTopicVariable: topic, "AWS_CONFIG_FILE": profileConfig, "AWS_PROFILE": "interactive",
			"AWS_LOGIN_CACHE_DIRECTORY": filepath.Dir(loginToken),
		}, token: loginToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := DaemonKeyFiles(Config{DispatchURL: "https://dispatch.example.test"}, func(name string) (string, bool) {
				if name == "HOME" || name == "USERPROFILE" {
					return home, true
				}
				value, ok := tc.env[name]
				return value, ok
			})
			var paths []string
			processEnvironment := fmt.Sprintf("/proc/%d/environ", os.Getpid())
			for _, key := range keys {
				if key.Path != processEnvironment {
					paths = append(paths, key.Path)
				}
			}
			if tc.env[alertline.SNSTopicVariable] == "" {
				if len(paths) != 0 {
					t.Fatalf("files presented to the pane-user probe with SNS disabled = %q, want none", paths)
				}
				return
			}

			for name, value := range tc.env {
				t.Setenv(name, value)
			}
			var identity string
			client := snsCredentialHTTPClient(func(req *http.Request) (*http.Response, error) {
				if err := req.ParseForm(); err != nil {
					return nil, err
				}
				if req.Form.Get("Action") == "AssumeRoleWithWebIdentity" {
					identity = req.Form.Get("WebIdentityToken")
				}
				return nil, fmt.Errorf("fixture stopped the AWS request to %s", req.URL.Host)
			})
			ctx := t.Context()
			options := []func(*awsconfig.LoadOptions) error{
				awsconfig.WithRegion("us-west-2"),
				awsconfig.WithRetryMaxAttempts(1),
				awsconfig.WithHTTPClient(client),
				awsconfig.WithEndpointCredentialOptions(func(o *endpointcreds.Options) { o.HTTPClient = client }),
			}
			sdk, err := awsconfig.LoadDefaultConfig(ctx, options...)
			if tc.profileRefusal != "" {
				var missing awsconfig.SharedConfigProfileNotExistError
				if !errors.As(err, &missing) || missing.Profile != tc.profileRefusal {
					t.Fatalf("SDK load = %v, want refusal of explicit profile %q", err, tc.profileRefusal)
				}
				unusedToken := tc.env["AWS_WEB_IDENTITY_TOKEN_FILE"]
				if slices.Contains(paths, unusedToken) {
					t.Fatalf("files presented to the pane-user probe = %q, SDK refused configuration before reading %q", paths, unusedToken)
				}
				return
			}
			if err != nil {
				t.Fatalf("load the SDK configuration: %v", err)
			}

			var sdkPaths []string
			for _, path := range sharedFiles {
				withSNSFixtureDirectory(t, path, func() {
					_, err := awsconfig.LoadDefaultConfig(ctx, options...)
					if err == nil {
						return
					}
					var loadErr awsconfig.SharedConfigLoadError
					if !errors.As(err, &loadErr) || loadErr.Filename != path {
						t.Fatalf("SDK load with a directory at %q = %v, want success or a shared config load error for that path", path, err)
					}
					sdkPaths = append(sdkPaths, loadErr.Filename)
				})
			}
			if len(sdkPaths) != 2 {
				t.Fatalf("SDK shared files observed = %q, want one config file and one credentials file", sdkPaths)
			}

			if tc.accessKey != "" {
				got, err := sdk.Credentials.Retrieve(ctx)
				if err != nil || got.AccessKeyID != tc.accessKey {
					t.Fatalf("SDK access key = %q, %v, want %q with stale tokens present", got.AccessKeyID, err, tc.accessKey)
				}
			}
			if tc.token != "" {
				if !t.Run("the SDK must read the selected token file", func(t *testing.T) {
					withSNSFixtureDirectory(t, tc.token, func() {
						_, err := sdk.Credentials.Retrieve(t.Context())
						if err == nil || !strings.Contains(err.Error(), " "+tc.token+":") || identity != "" {
							t.Fatalf("SDK credential retrieval = %v, web identity request token = %q, want a local read error for %q", err, identity, tc.token)
						}
					})
				}) {
					return
				}
				if tc.identity != "" {
					_, err := sdk.Credentials.Retrieve(ctx)
					if identity != tc.identity {
						t.Fatalf("SDK web identity request carried %q, want %q: %v", identity, tc.identity, err)
					}
				}
				sdkPaths = append(sdkPaths, tc.token)
			}
			slices.Sort(paths)
			slices.Sort(sdkPaths)
			if !slices.Equal(paths, sdkPaths) {
				t.Fatalf("files presented to the pane-user probe = %q, SDK read %q", paths, sdkPaths)
			}
		})
	}
}

func withSNSFixtureDirectory(t *testing.T, path string, probe func()) {
	t.Helper()
	saved := filepath.Join(t.TempDir(), "fixture")
	if err := os.Rename(path, saved); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
		if err := os.Rename(saved, path); err != nil {
			t.Error(err)
		}
	}()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	probe()
}

type snsCredentialHTTPClient func(*http.Request) (*http.Response, error)

func (c snsCredentialHTTPClient) Do(req *http.Request) (*http.Response, error) {
	return c(req)
}

func TestEachKeySaysWhenItIsRequiredInTheFormTheDocsSiteReads(t *testing.T) {
	form := regexp.MustCompile(`^(yes|no|when [^\n\r\x{2028}\x{2029}]+)$`)
	for _, key := range ConfigReference() {
		if !form.MatchString(key.Required) {
			t.Errorf("%s is required %q, which docs/site/generators/lib/reference.ts refuses", key.Name, key.Required)
		}
		for _, nested := range key.Nested {
			if !form.MatchString(nested.Required) {
				t.Errorf("%s.%s is required %q, which docs/site/generators/lib/reference.ts refuses", nested.Path, nested.Name, nested.Required)
			}
		}
	}
}
