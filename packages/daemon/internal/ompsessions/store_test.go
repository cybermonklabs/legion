package ompsessions

import (
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

var testEndpoint = Endpoint{
	SocketDir: "/var/run/legion/private/generation-1",
	Database:  "legion_sessions",
	User:      "legion-sessions@example-project.iam",
}

func TestInDatabaseIsTrueOfBothDatabaseKinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		store Store
		want  bool
	}{
		{Store{}, false},
		{Store{Kind: StoreVolume}, false},
		{Store{Kind: StorePostgres, DSNSecret: "SESSION_DSN"}, true},
		{Store{Kind: StoreCloudSQLIAM, Database: Database{Instance: "example-project:us-central1:example-instance", Name: "legion_sessions", User: testEndpoint.User}}, true},
	} {
		t.Run(string(tc.store.Kind), func(t *testing.T) {
			if got := tc.store.InDatabase(); got != tc.want {
				t.Errorf("InDatabase() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestValidInstanceIsTheConnectorsRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"example-project:us-central1:example-instance", true},
		{"example.com:example-project:us-central1:example-instance", true},
		{"example-instance", false},
		{"example-project:us-central1", false},
		{"example-project::example-instance", false},
		{":us-central1:example-instance", false},
		{"a:b:c:d:e", false},
		{" example-project:us-central1:example-instance", false},
		{"example-project:us-central1:example-instance ", false},
		{"example-project:us central1:example-instance", false},
		{"\texample-project:us-central1:example-instance", false},
		{"example-project:us-central1:example-instance\t", false},
		{"example-project:us\tcentral1:example-instance", false},
		{"example-project:us-central1:example-instance\n", false},
		{"example-project:us-central1\n:example-instance", false},
		{"", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ValidInstance(tc.name); got != tc.want {
				t.Errorf("ValidInstance(%q) = %t, want %t", tc.name, got, tc.want)
			}
		})
	}
}

const testWriterAudience = "//iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/legion-session-writer/providers/example-cluster"

func TestValidWriterAudienceIsAProvidersFullResourceName(t *testing.T) {
	t.Parallel()
	pool := func(id string) string {
		return "//iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/" + id + "/providers/example-cluster"
	}
	provider := func(id string) string {
		return "//iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/legion-session-writer/providers/" + id
	}
	for _, tc := range []struct {
		audience string
		want     bool
	}{
		{testWriterAudience, true},
		{pool("pool"), true},
		{pool(strings.Repeat("p", 32)), true},
		{provider("0-9a"), true},
		{provider(strings.Repeat("9", 32)), true},
		{"", false},
		{" " + testWriterAudience, false},
		{testWriterAudience + " ", false},
		{testWriterAudience + "\n", false},
		{"\t" + testWriterAudience, false},
		{strings.Replace(testWriterAudience, "/providers/", "/providers /", 1), false},
		{strings.Replace(testWriterAudience, "legion-session-writer", "Legion-Session-Writer", 1), false},
		{strings.Replace(testWriterAudience, "example-cluster", "Example-Cluster", 1), false},
		{strings.Replace(testWriterAudience, "//iam.googleapis.com/", "//IAM.googleapis.com/", 1), false},
		{strings.Replace(testWriterAudience, "workloadIdentityPools", "workloadidentitypools", 1), false},
		{strings.Replace(testWriterAudience, "//iam.googleapis.com/", "//sts.googleapis.com/", 1), false},
		{strings.Replace(testWriterAudience, "//iam.googleapis.com/", "//iam.example.com/", 1), false},
		{strings.Replace(testWriterAudience, "//iam.googleapis.com/", "https://iam.googleapis.com/", 1), false},
		{strings.TrimPrefix(testWriterAudience, "//"), false},
		{strings.TrimPrefix(testWriterAudience, "/"), false},
		{"principal:" + testWriterAudience, false},
		{testWriterAudience + "/", false},
		{testWriterAudience + "/extra", false},
		{strings.Replace(testWriterAudience, "/projects/", "/projects/123/projects/", 1), false},
		{strings.Replace(testWriterAudience, "123456789012", "example-project", 1), false},
		{strings.Replace(testWriterAudience, "123456789012", "12345678901a", 1), false},
		{strings.Replace(testWriterAudience, "123456789012", "", 1), false},
		{strings.Replace(testWriterAudience, "/locations/global/", "/locations/us-central1/", 1), false},
		{strings.TrimSuffix(testWriterAudience, "/providers/example-cluster"), false},
		{pool("abc"), false},
		{pool(strings.Repeat("p", 33)), false},
		{pool("legion_session_writer"), false},
		{pool("legion.session.writer"), false},
		{pool("gcp-legion"), false},
		{pool(""), false},
		{provider("abc"), false},
		{provider(strings.Repeat("p", 33)), false},
		{provider("example_cluster"), false},
		{provider("gcp-cluster"), false},
		{provider(""), false},
	} {
		t.Run(tc.audience, func(t *testing.T) {
			if got := ValidWriterAudience(tc.audience); got != tc.want {
				t.Errorf("ValidWriterAudience(%q) = %t, want %t", tc.audience, got, tc.want)
			}
		})
	}
}

func TestAgentURLNamesTheSocketsDirectoryAndSurvivesARoundTrip(t *testing.T) {
	t.Parallel()
	raw := testEndpoint.AgentURL()
	if strings.Count(raw, "@") != 1 {
		t.Errorf("AgentURL() = %q, want the login's @ percent-encoded, leaving only the userinfo separator", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	if got := u.User.Username(); got != testEndpoint.User {
		t.Errorf("user = %q, want %q", got, testEndpoint.User)
	}
	if u.Host != "localhost" || u.Path != "/"+testEndpoint.Database {
		t.Errorf("host and path = %q and %q, want localhost and /%s", u.Host, u.Path, testEndpoint.Database)
	}
	if got := u.Query().Get("host"); got != testEndpoint.SocketDir {
		t.Errorf("host = %q, want the socket's directory %q", got, testEndpoint.SocketDir)
	}
	if got := u.Query().Get("port"); got != "5432" {
		t.Errorf("port = %q, want the socket's 5432", got)
	}
	if u.Query().Has("path") {
		t.Errorf("AgentURL() = %q, want no path: Oh My Pi's fifth release sends it to the server, which refuses it", raw)
	}
	if got := u.Query().Get("sslmode"); got != "disable" {
		t.Errorf("sslmode = %q, want disable", got)
	}
}

func TestClientURLNamesTheSocketsDirectoryAndSurvivesARoundTrip(t *testing.T) {
	t.Parallel()
	raw := testEndpoint.ClientURL()
	if strings.Contains(raw, "@") {
		t.Errorf("ClientURL() = %q, want the login's @ percent-encoded", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	if u.Host != "" || u.Path != "/"+testEndpoint.Database {
		t.Errorf("host and path = %q and %q, want no host and /%s", u.Host, u.Path, testEndpoint.Database)
	}
	if got := u.Query().Get("host"); got != testEndpoint.SocketDir {
		t.Errorf("host parameter = %q, want the socket's directory %q", got, testEndpoint.SocketDir)
	}
	if got := u.Query().Get("user"); got != testEndpoint.User {
		t.Errorf("user parameter = %q, want %q", got, testEndpoint.User)
	}
	if got := u.Query().Get("sslmode"); got != "disable" {
		t.Errorf("sslmode = %q, want disable", got)
	}
}

func TestPgxReadsClientURLBackToTheSocketsDirectory(t *testing.T) {
	t.Parallel()
	endpoint := testEndpoint
	endpoint.SocketDir = "/var/run/legion/private dir+1/generation-1"
	config, err := pgconn.ParseConfig(endpoint.ClientURL())
	if err != nil {
		t.Fatalf("pgx cannot read ClientURL() %q: %v", endpoint.ClientURL(), err)
	}
	if config.Host != endpoint.SocketDir || config.Database != endpoint.Database || config.User != endpoint.User {
		t.Errorf("pgx reads ClientURL() %q as host %q, database %q, user %q; want %q, %q, %q", endpoint.ClientURL(),
			config.Host, config.Database, config.User, endpoint.SocketDir, endpoint.Database, endpoint.User)
	}
}

func TestSocketIsLibpqsNameInTheDirectory(t *testing.T) {
	t.Parallel()
	if got, want := testEndpoint.Socket(), testEndpoint.SocketDir+"/.s.PGSQL.5432"; got != want {
		t.Errorf("Socket() = %q, want %q", got, want)
	}
}
