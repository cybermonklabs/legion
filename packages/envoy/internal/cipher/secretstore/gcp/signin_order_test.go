// The order of the GCP writer's credential sources, through the sources gcptest arms: which one
// signs every Secret Manager call (fake.CalledUnder), whether gcloud runs beside it
// (GcloudStub.Commands), and the refusal where none is present or the one present cannot be
// loaded. The agent-secrets CLI's tests (cmd/cipher secret_gcp_test.go) check only what the CLI
// adds to these: its exit codes, the lines it prints and the broker's rereads; these open the
// writer as the CLI does and check what it does.

package gcp_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
)

// retag writes tags into the tags the secret id holds, as a form's retag does: it reads them
// (CurrentTags), then writes them against that read (SetTags).
func retag(ctx context.Context, w secretstore.Writer, id string, tags map[string]string) error {
	held, err := w.CurrentTags(ctx, id)
	if err != nil {
		return err
	}
	return w.SetTags(ctx, id, held, tags, secretstore.TagCheck{})
}

// TestAMachineIdentitySignsEveryWriteAndNamesItself: a machine's own credentials file
// GOOGLE_APPLICATION_CREDENTIALS names - a service account key file, or a workload identity
// federation file - signs every call of a create, a set, a retag, a delete and a restore, beside a
// gcloud login gcloud never runs for; the metadata server comes after the active gcloud account,
// so where gcloud holds a login every call runs under that login. Identity names the source and
// the account. Where the store's IAM then refuses every call PermissionDenied, a retag's error says
// so, the writer reads it as access denied, and the tier stays as it was.
func TestAMachineIdentitySignsEveryWriteAndNamesItself(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseGcloud's and gcptest.UseIdentity's t.Setenv).
	const machine = "robot@acme-deployment.iam.gserviceaccount.com"
	for _, row := range []struct {
		name, kind, bearer, identity string
		gcloudRuns                   bool
	}{
		{"a service account key file", "service_account", "Bearer fake", "the credentials file GOOGLE_APPLICATION_CREDENTIALS names: " + machine, false},
		{"a workload identity federation file", "external_account", "Bearer fake", "the credentials file GOOGLE_APPLICATION_CREDENTIALS names: " + machine, false},
		{"the metadata server, after the active gcloud account", "", "Bearer " + gcptest.StubTokenPrefix + "ada@example.com", "the active gcloud account (gcloud configuration default): ada@example.com", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			fake := gcptest.NewFakeSecretManager()
			opts := gcptest.Failing(t)
			gcptest.UseFake(t, &opts, fake)
			gcloud := gcptest.UseGcloud(t, &opts, "ada@example.com")
			gcptest.UseIdentity(t, &opts, row.kind, machine)
			w, err := gcptest.OpenWriter(t, opts)
			if err != nil {
				t.Fatalf("OpenWriter: %v", err)
			}
			if got := w.Identity(); got != row.identity {
				t.Fatalf("Identity() = %q, want %q", got, row.identity)
			}
			id := gcptest.SettingsPrefix + "scratch-test"
			gcptest.Create(t, w, id, "first", map[string]string{policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierAgent})
			if err := w.Set(ctx, id, "second"); err != nil {
				t.Fatalf("Set: %v", err)
			}
			if err := retag(ctx, w, id, map[string]string{policy.TagTier: policy.TierHuman}); err != nil {
				t.Fatalf("retag: %v", err)
			}
			if _, err := w.Delete(ctx, id); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			if err := w.Restore(ctx, id); err != nil {
				t.Fatalf("Restore: %v", err)
			}
			fake.Mu.Lock()
			tier, expire, versions := fake.Secrets[id].Secret.GetAnnotations()[policy.TagTier], fake.Secrets[id].Secret.GetExpireTime(), len(fake.Secrets[id].Versions)
			fake.Mu.Unlock()
			if tier != policy.TierHuman || expire != nil || versions != 2 {
				t.Fatalf("after the writes: tier %q, expire_time %v, %d versions; want human, none, 2", tier, expire, versions)
			}
			if got, calls := fake.CalledUnder(); got != row.bearer || calls == 0 {
				t.Fatalf("Secret Manager calls ran under %q (%d calls), want only %s", got, calls, row.bearer)
			}
			if commands := gcloud.Commands(t); !row.gcloudRuns && len(commands) != 0 {
				t.Fatalf("gcloud ran %q, want nothing", commands)
			}

			fake.Mu.Lock()
			fake.Refuse = row.bearer
			fake.Mu.Unlock()
			err = retag(ctx, w, id, map[string]string{policy.TagTier: policy.TierAgent})
			if err == nil || !strings.Contains(err.Error(), "PermissionDenied") || !w.AccessDenied(err) {
				t.Fatalf("a refused retag = %v (AccessDenied %t); want the store's PermissionDenied, read as access denied", err, err != nil && w.AccessDenied(err))
			}
			fake.Mu.Lock()
			tier = fake.Secrets[id].Secret.GetAnnotations()[policy.TagTier]
			fake.Mu.Unlock()
			if tier != policy.TierHuman {
				t.Fatalf("tier = %q after a refused retag, want human", tier)
			}
		})
	}
}

// TestALentTokenWithoutAnEmailScopeSignsEveryWrite: an access token lent in
// CLOUDSDK_AUTH_ACCESS_TOKEN and minted for the cloud-platform scope alone, with no Application
// Default Credentials and no gcloud, signs every call of a set, a retag, a delete then a restore -
// each of which makes one UpdateSecret, so the etag moves from 1 to 3 - and of a create and a
// retag that name each owner by email.
func TestALentTokenWithoutAnEmailScopeSignsEveryWrite(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseCloudPlatformToken's t.Setenv).
	id := gcptest.SettingsPrefix + "scratch-test"
	for _, row := range []struct {
		name  string
		held  bool
		write func(ctx context.Context, t *testing.T, w secretstore.Writer) error
		wrote func(held *gcptest.FakeSecret) bool
	}{
		{"set", true, func(ctx context.Context, _ *testing.T, w secretstore.Writer) error { return w.Set(ctx, id, "second") },
			func(held *gcptest.FakeSecret) bool { return len(held.Versions) == 2 }},
		{"retag", true, func(ctx context.Context, _ *testing.T, w secretstore.Writer) error {
			return retag(ctx, w, id, map[string]string{policy.TagTier: policy.TierHuman})
		}, func(held *gcptest.FakeSecret) bool {
			return held.Secret.GetAnnotations()[policy.TagTier] == policy.TierHuman
		}},
		{"delete then restore", true, func(ctx context.Context, _ *testing.T, w secretstore.Writer) error {
			if _, err := w.Delete(ctx, id); err != nil {
				return err
			}
			return w.Restore(ctx, id)
		}, func(held *gcptest.FakeSecret) bool {
			return held.Secret.GetExpireTime() == nil && held.EtagCounter == 3
		}},
		{"create, then retag to another owner", false, func(ctx context.Context, t *testing.T, w secretstore.Writer) error {
			gcptest.Create(t, w, id, "shh", map[string]string{policy.TagOwner: "someone@example.com", policy.TagTier: policy.TierHuman})
			return retag(ctx, w, id, map[string]string{policy.TagOwner: "grace@example.com"})
		}, func(held *gcptest.FakeSecret) bool {
			return held.Secret.GetAnnotations()[policy.TagOwner] == "grace@example.com"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			if row.held {
				fake = gcptest.NewFake(map[string]gcptest.Stored{id: {Annotations: map[string]string{policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierAgent}}})
			}
			opts := gcptest.Failing(t)
			gcptest.UseFake(t, &opts, fake)
			gcptest.UseCloudPlatformToken(t, &opts)
			w, err := gcptest.OpenWriter(t, opts)
			if err != nil {
				t.Fatalf("OpenWriter: %v", err)
			}
			if err := row.write(context.Background(), t, w); err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
			fake.Mu.Lock()
			wrote := fake.Secrets[id] != nil && row.wrote(fake.Secrets[id])
			fake.Mu.Unlock()
			if !wrote {
				t.Fatalf("%s did not leave the secret as it writes it", row.name)
			}
			if got, calls := fake.CalledUnder(); got != "Bearer "+gcptest.CloudPlatformToken || calls == 0 {
				t.Fatalf("Secret Manager calls ran under %q (%d calls), want only the lent token", got, calls)
			}
		})
	}
}

// TestALentTokenOutranksEveryOtherCredential: CLOUDSDK_AUTH_ACCESS_TOKEN is the caller's own
// choice, so it signs every call of a create and a list - beside a credentials file
// GOOGLE_APPLICATION_CREDENTIALS names, a person's own credentials file, or, with neither, a
// gcloud login, with gcloud never run; and alone.
func TestALentTokenOutranksEveryOtherCredential(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseGcloud's, gcptest.UseIdentity's, gcptest.UseNoADC's and gcptest.UseLentAccessToken's t.Setenv).
	const machine = "robot@acme-deployment.iam.gserviceaccount.com"
	for _, row := range []struct {
		name string
		use  func(t *testing.T, o *gcp.Options) *gcptest.GcloudStub
	}{
		{"over credentials GOOGLE_APPLICATION_CREDENTIALS names", func(t *testing.T, o *gcp.Options) *gcptest.GcloudStub {
			gcloud := gcptest.UseGcloud(t, o, "grace@example.com")
			gcptest.UseIdentity(t, o, "service_account", machine)
			return &gcloud
		}},
		{"over a person's own credentials file", func(t *testing.T, o *gcp.Options) *gcptest.GcloudStub {
			gcloud := gcptest.UseGcloud(t, o, "grace@example.com")
			gcptest.UseIdentity(t, o, "authorized_user", "grace@example.com")
			return &gcloud
		}},
		{"over a gcloud login", func(t *testing.T, o *gcp.Options) *gcptest.GcloudStub {
			gcloud := gcptest.UseGcloud(t, o, "grace@example.com")
			gcptest.UseNoADC(t, o)
			return &gcloud
		}},
		{"alone, with no Application Default Credentials and no gcloud", func(t *testing.T, o *gcp.Options) *gcptest.GcloudStub {
			gcptest.UseNoADC(t, o)
			gcptest.UseNoGcloud(t, o)
			return nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			opts := gcptest.Failing(t)
			gcptest.UseFake(t, &opts, fake)
			gcloud := row.use(t, &opts)
			gcptest.UseLentAccessToken(t, &opts, "lent-ada-token", "ada@example.com")
			w, err := gcptest.OpenWriter(t, opts)
			if err != nil {
				t.Fatalf("OpenWriter: %v", err)
			}
			gcptest.Create(t, w, gcptest.SettingsPrefix+"scratch-test", "shh", map[string]string{policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierAgent})
			if _, err := w.List(context.Background(), gcptest.SettingsPrefix, secretstore.ReadOptions{IncludeDeleted: true}); err != nil {
				t.Fatalf("List: %v", err)
			}
			if got, calls := fake.CalledUnder(); got != "Bearer lent-ada-token" || calls == 0 {
				t.Fatalf("Secret Manager calls ran under %q (%d calls), want only the lent token", got, calls)
			}
			if gcloud != nil {
				if commands := gcloud.Commands(t); len(commands) != 0 {
					t.Fatalf("gcloud ran %q, want nothing", commands)
				}
			}
		})
	}
}

// TestWithNoCredentialAtAllTheSignInIsRefused: with no lent token, no credentials file, no
// well-known file, no metadata server, and a gcloud that holds no login or none on PATH, the sign-in
// is refused, naming the sources it tried, before any Secret Manager call.
func TestWithNoCredentialAtAllTheSignInIsRefused(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseNoADC's, gcptest.UseGcloud's and gcptest.UseNoGcloud's t.Setenv).
	for _, row := range []struct {
		name   string
		gcloud func(t *testing.T, o *gcp.Options)
	}{
		{"gcloud holds no login", func(t *testing.T, o *gcp.Options) { gcptest.UseGcloud(t, o) }},
		{"no gcloud on PATH", gcptest.UseNoGcloud},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			opts := gcptest.Failing(t)
			gcptest.UseFake(t, &opts, fake)
			gcptest.UseNoADC(t, &opts)
			row.gcloud(t, &opts)
			_, err := gcptest.OpenWriter(t, opts)
			if err == nil || !strings.Contains(err.Error(), "CLOUDSDK_AUTH_ACCESS_TOKEN") || !strings.Contains(err.Error(), "gcloud") {
				t.Fatalf("OpenWriter = %v; want a refusal naming each source it tried", err)
			}
			if _, calls := fake.CalledUnder(); calls != 0 {
				t.Fatalf("Secret Manager got %d calls, want none", calls)
			}
		})
	}
}

// TestACredentialsFileIsNeverPassedOverForTheGcloudLogin: GOOGLE_APPLICATION_CREDENTIALS names
// the credentials every call signs in with, and a person's own credentials file comes before the
// active gcloud login, so gcloud never stands in for them though it holds a login: a file
// GOOGLE_APPLICATION_CREDENTIALS names that does not exist is refused before any Secret Manager
// call, and a create runs under a machine's credentials named there, or under a person's own
// credentials file, with gcloud never run.
func TestACredentialsFileIsNeverPassedOverForTheGcloudLogin(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseNoADC's, gcptest.UseGcloud's and gcptest.UseIdentity's t.Setenv, and its own).
	const machine = "robot@acme-deployment.iam.gserviceaccount.com"
	t.Run("a file GOOGLE_APPLICATION_CREDENTIALS names that does not exist", func(t *testing.T) {
		fake := gcptest.NewFakeSecretManager()
		opts := gcptest.Failing(t)
		gcptest.UseCredentialsFileLoading(&opts)
		gcptest.UseFake(t, &opts, fake)
		gcptest.UseNoADC(t, &opts)
		gcloud := gcptest.UseGcloud(t, &opts, "ada@example.com")
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "absent.json"))
		_, err := gcptest.OpenWriter(t, opts)
		if err == nil || !strings.Contains(err.Error(), "the credentials file GOOGLE_APPLICATION_CREDENTIALS names") {
			t.Fatalf("OpenWriter = %v; want the refusal of the file GOOGLE_APPLICATION_CREDENTIALS names", err)
		}
		if _, calls := fake.CalledUnder(); calls != 0 {
			t.Fatalf("Secret Manager got %d calls, want none", calls)
		}
		if commands := gcloud.Commands(t); len(commands) != 0 {
			t.Fatalf("gcloud ran %q, want nothing", commands)
		}
	})
	for _, row := range []struct{ name, kind, email, gcloudLogin string }{
		{"a machine's credentials file GOOGLE_APPLICATION_CREDENTIALS names, beside a gcloud login", "service_account", machine, "ada@example.com"},
		{"a person's own credentials file, beside another person's gcloud login", "authorized_user", "ada@example.com", "grace@example.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			opts := gcptest.Failing(t)
			gcptest.UseFake(t, &opts, fake)
			gcloud := gcptest.UseGcloud(t, &opts, row.gcloudLogin)
			gcptest.UseIdentity(t, &opts, row.kind, row.email)
			w, err := gcptest.OpenWriter(t, opts)
			if err != nil {
				t.Fatalf("OpenWriter: %v", err)
			}
			gcptest.Create(t, w, gcptest.SettingsPrefix+"scratch-test", "shh", map[string]string{policy.TagOwner: policy.OwnerShared, policy.TagTier: policy.TierHuman})
			if got, calls := fake.CalledUnder(); got != "Bearer fake" || calls == 0 {
				t.Fatalf("Secret Manager calls ran under %q (%d calls), want only the credentials file's", got, calls)
			}
			if commands := gcloud.Commands(t); len(commands) != 0 {
				t.Fatalf("gcloud ran %q, want nothing", commands)
			}
		})
	}
}

// TestOpenWriterRefusesAnInvalidKMSKeyNameBeforeAnyCall: settings whose kms_key_name is no Cloud KMS
// key name are refused, naming it as invalid, before any Secret Manager call.
func TestOpenWriterRefusesAnInvalidKMSKeyNameBeforeAnyCall(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseIdentity's t.Setenv).
	fake := gcptest.NewFakeSecretManager()
	opts := gcptest.Failing(t)
	gcptest.UseFake(t, &opts, fake)
	gcptest.UseIdentity(t, &opts, "authorized_user", "ada@example.com")
	settings := gcptest.Settings()
	settings.Fields["kms_key_name"] = "not-a-key-name"
	w, err := gcp.Backend{}.OpenWriter(context.Background(), settings, secretstore.WriterOptions{Run: gcptest.Run, Stores: []secretstore.StoreOptions{opts}})
	if err == nil {
		_ = w.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "invalid KMS key name") {
		t.Fatalf("OpenWriter = %v; want the refusal of an invalid KMS key name", err)
	}
	if _, calls := fake.CalledUnder(); calls != 0 {
		t.Fatalf("Secret Manager got %d calls, want none", calls)
	}
}
