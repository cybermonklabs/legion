// How the GCP writer names the credential it signed in with (Identity), through the sources
// gcptest arms: the source and the account each source can name, or that the principal is
// unknown, learned with no userinfo call. The agent-secrets CLI's tests (cmd/cipher
// secret_gcp_test.go) check only that a form prints these words, in its using line and in the
// refusal of a store; these check the words themselves. signin_sources_test.go checks the words of
// the sources Google's own loaders read.

package gcp_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"golang.org/x/oauth2/google"
	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
)

// TestIdentityNamesThePrincipalOfEachSource: Identity names the account each source's credential
// acts as where the source can name one - the metadata server's email, a service account key
// file's client_email, a gcloud login's account; the metadata server's identity generically where
// its email read does not answer; and the principal as unknown for a person's own credentials
// file, which holds no email. No sign-in makes a userinfo call to learn it, each signs in and makes
// a store call, and a create the store refuses PermissionDenied says so and reads as access
// denied.
func TestIdentityNamesThePrincipalOfEachSource(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseIdentity's, gcptest.UseNoGcloud's, gcptest.UseNoADC's and gcptest.UseGcloud's t.Setenv).
	const (
		dev   = "dev-box@acme.iam.gserviceaccount.com"
		robot = "robot@acme.iam.gserviceaccount.com"
		ada   = "ada@example.com"
	)
	for _, row := range []struct {
		name, identity string
		use            func(t *testing.T, o *gcp.Options)
	}{
		{"the metadata server names the account", "the metadata server: " + dev, func(t *testing.T, o *gcp.Options) {
			gcptest.UseIdentity(t, o, "", dev)
			gcptest.UseNoGcloud(t, o)
		}},
		{"the metadata server's email read does not answer", "the metadata server: this machine's or this pod's identity", func(t *testing.T, o *gcp.Options) {
			gcptest.UseIdentity(t, o, "", dev)
			gcptest.UseNoGcloud(t, o)
			o.MetadataPrincipal = func(context.Context) string { return "" }
		}},
		{"a service account key file names its client_email", "the credentials file GOOGLE_APPLICATION_CREDENTIALS names: " + robot, func(t *testing.T, o *gcp.Options) {
			gcptest.UseIdentity(t, o, "service_account", robot)
		}},
		{"a person's own credentials file names no one", "the well-known credentials file (application_default_credentials.json in the directory CLOUDSDK_CONFIG names): principal unknown", func(t *testing.T, o *gcp.Options) {
			gcptest.UseIdentity(t, o, "authorized_user", ada)
		}},
		{"a gcloud login names its account", "the active gcloud account (gcloud configuration default): " + ada, func(t *testing.T, o *gcp.Options) {
			gcptest.UseNoADC(t, o)
			gcptest.UseGcloud(t, o, ada)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			fake.RefuseMethods = map[string]codes.Code{"CreateSecret": codes.PermissionDenied}
			opts := gcptest.Failing(t)
			gcptest.UseFake(t, &opts, fake)
			row.use(t, &opts)
			var userinfoCalls int
			opts.Userinfo = func(context.Context, *google.Credentials) (string, error) {
				userinfoCalls++
				return "", errors.New("the test answers no userinfo")
			}
			w, err := gcptest.OpenWriter(t, opts)
			if err != nil {
				t.Fatalf("OpenWriter: %v", err)
			}
			if got := w.Identity(); got != row.identity {
				t.Fatalf("Identity() = %q, want %q", got, row.identity)
			}
			create := w.PrepareCreate(gcptest.SettingsPrefix+"new-test", map[string]string{policy.TagOwner: policy.OwnerShared, policy.TagTier: policy.TierAgent})
			_, err = create.Begin(context.Background())
			if err == nil || !strings.Contains(err.Error(), "PermissionDenied") || !w.AccessDenied(err) {
				t.Fatalf("Begin = %v; want the store's PermissionDenied, read as access denied", err)
			}
			if _, calls := fake.CalledUnder(); calls == 0 {
				t.Fatal("no store call was made, so the credential never signed in")
			}
			if userinfoCalls != 0 {
				t.Fatalf("the sign-in and the refusal made %d userinfo calls, want none", userinfoCalls)
			}
		})
	}
}
