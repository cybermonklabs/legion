// The person a sign-in is, for --owner me (PersonEmail): the email Google's userinfo endpoint
// names for the token the writer signs in with, lowercased, and the refusal of a token it names
// no person for. The agent-secrets CLI's tests (cmd/cipher secret_gcp_test.go) check only what the
// CLI does with these answers: the owner it writes, and the refusal it prints with its exit code;
// these check the writer's own answers.

package gcp_test

import (
	"context"
	"strings"
	"testing"

	"golang.org/x/oauth2/google"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
)

// recordUserinfo makes o's userinfo read note in asked the access token it is asked about, then
// answer as o's did.
func recordUserinfo(o *gcp.Options, asked *string) {
	inner := o.Userinfo
	o.Userinfo = func(ctx context.Context, creds *google.Credentials) (string, error) {
		token, err := creds.TokenSource.Token()
		if err != nil {
			return "", err
		}
		*asked = token.AccessToken
		return inner(ctx, creds)
	}
}

// TestPersonEmailIsTheUserinfoEmailOfTheTokenItSignsInWith: PersonEmail asks Google's userinfo
// endpoint about the token every call signs in with - a person's own credentials file's, beside a
// gcloud login or not; the active gcloud login's; a lent token's, alone or beside a credentials
// file, a person's own credentials file or a gcloud login - and answers the email it names,
// lowercased.
func TestPersonEmailIsTheUserinfoEmailOfTheTokenItSignsInWith(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseIdentity's, gcptest.UseGcloud's, gcptest.UseNoADC's and gcptest.UseLentAccessToken's t.Setenv).
	const machine = "robot@acme-deployment.iam.gserviceaccount.com"
	for _, row := range []struct {
		name, asked, want string
		use               func(t *testing.T, o *gcp.Options)
	}{
		{"a person's own credentials file", "fake", "ada@example.com", func(t *testing.T, o *gcp.Options) {
			gcptest.UseIdentity(t, o, "authorized_user", "ada@example.com")
		}},
		{"a person's own credentials file whose email userinfo spells in capitals", "fake", "ada@example.com", func(t *testing.T, o *gcp.Options) {
			gcptest.UseIdentity(t, o, "authorized_user", "Ada@Example.com")
		}},
		{"a person's own credentials file beside another person's gcloud login", "fake", "ada@example.com", func(t *testing.T, o *gcp.Options) {
			gcptest.UseGcloud(t, o, "grace@example.com")
			gcptest.UseIdentity(t, o, "authorized_user", "ada@example.com")
		}},
		{"the active gcloud login, with no Application Default Credentials", gcptest.StubTokenPrefix + "ada@example.com", "ada@example.com", func(t *testing.T, o *gcp.Options) {
			gcptest.UseNoADC(t, o)
			gcptest.UseGcloud(t, o, "ada@example.com", machine)
		}},
		{"a person's lent token, with no Application Default Credentials and no gcloud", "lent-ada-token", "ada@example.com", func(t *testing.T, o *gcp.Options) {
			gcptest.UseNoADC(t, o)
			gcptest.UseNoGcloud(t, o)
			gcptest.UseLentAccessToken(t, o, "lent-ada-token", "ada@example.com")
		}},
		{"a lent token over a credentials file GOOGLE_APPLICATION_CREDENTIALS names", "lent-ada-token", "ada@example.com", func(t *testing.T, o *gcp.Options) {
			gcptest.UseGcloud(t, o, "grace@example.com")
			gcptest.UseIdentity(t, o, "service_account", machine)
			gcptest.UseLentAccessToken(t, o, "lent-ada-token", "ada@example.com")
		}},
		{"a lent token over a person's own credentials file", "lent-ada-token", "ada@example.com", func(t *testing.T, o *gcp.Options) {
			gcptest.UseGcloud(t, o, "grace@example.com")
			gcptest.UseIdentity(t, o, "authorized_user", "grace@example.com")
			gcptest.UseLentAccessToken(t, o, "lent-ada-token", "ada@example.com")
		}},
		{"a lent token over a gcloud login", "lent-ada-token", "ada@example.com", func(t *testing.T, o *gcp.Options) {
			gcptest.UseGcloud(t, o, "grace@example.com")
			gcptest.UseNoADC(t, o)
			gcptest.UseLentAccessToken(t, o, "lent-ada-token", "ada@example.com")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			opts := gcptest.Failing(t)
			gcptest.UseFake(t, &opts, gcptest.NewFakeSecretManager())
			row.use(t, &opts)
			var asked string
			recordUserinfo(&opts, &asked)
			w, err := gcptest.OpenWriter(t, opts)
			if err != nil {
				t.Fatalf("OpenWriter: %v", err)
			}
			email, err := w.PersonEmail(context.Background())
			if err != nil || email != row.want {
				t.Fatalf("PersonEmail = %q, %v; want %s", email, err, row.want)
			}
			if asked != row.asked {
				t.Fatalf("userinfo was asked about the token %q, want %q", asked, row.asked)
			}
		})
	}
}

// TestPersonEmailRefusesATokenUserinfoNamesNoPersonFor: PersonEmail refuses a lent token minted
// for the cloud-platform scope alone, which userinfo refuses to name, naming
// CLOUDSDK_AUTH_ACCESS_TOKEN; a lent token userinfo names as a service account, beside that
// account's own credentials file, the lent token being the one userinfo is asked about, naming the
// account; and a lent token userinfo names no email for.
func TestPersonEmailRefusesATokenUserinfoNamesNoPersonFor(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseCloudPlatformToken's, gcptest.UseIdentity's and gcptest.UseNoGcloud's t.Setenv, and its own).
	const machine = "robot@acme-deployment.iam.gserviceaccount.com"
	for _, row := range []struct {
		name, asked, says string
		use               func(t *testing.T, o *gcp.Options)
	}{
		{"a lent token without an email scope", gcptest.CloudPlatformToken, "CLOUDSDK_AUTH_ACCESS_TOKEN", gcptest.UseCloudPlatformToken},
		{"a lent token userinfo names as a service account", "lent-service-token", "as the service account " + machine + ", which is no person's email", func(t *testing.T, o *gcp.Options) {
			gcptest.UseNoGcloud(t, o)
			gcptest.UseIdentity(t, o, "service_account", machine)
			t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", "lent-service-token")
			o.Userinfo = gcptest.UserinfoOf(machine)
		}},
		{"a lent token userinfo names no email for", "lent-unknown-token", "names no email", func(t *testing.T, o *gcp.Options) {
			gcptest.UseNoADC(t, o)
			gcptest.UseNoGcloud(t, o)
			t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", "lent-unknown-token")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			opts := gcptest.Failing(t)
			gcptest.UseFake(t, &opts, gcptest.NewFakeSecretManager())
			row.use(t, &opts)
			var asked string
			recordUserinfo(&opts, &asked)
			w, err := gcptest.OpenWriter(t, opts)
			if err != nil {
				t.Fatalf("OpenWriter: %v", err)
			}
			email, err := w.PersonEmail(context.Background())
			if err == nil || email != "" || !strings.Contains(err.Error(), row.says) {
				t.Fatalf("PersonEmail = %q, %v; want a refusal saying %q", email, err, row.says)
			}
			if asked != row.asked {
				t.Fatalf("userinfo was asked about the token %q, want %q", asked, row.asked)
			}
		})
	}
}
