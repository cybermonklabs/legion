package gcp_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"golang.org/x/oauth2/google"
	"google.golang.org/grpc/codes"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp/gcptest"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseIdentity's, gcptest.UseNoGcloud's, gcptest.UseNoADC's and gcptest.UseGcloud's t.Setenv).
func TestIdentityNamesThePrincipalOfEachSource(t *testing.T) {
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
			w, err := openWriter(t, opts)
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
