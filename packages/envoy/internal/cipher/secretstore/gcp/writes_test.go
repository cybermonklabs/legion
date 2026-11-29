// What the GCP writer's writes leave that a form then reads - the deletion moment a delete sets,
// with no separate earliest purge - how a refused tag write reads, and the store's kind and place
// a form's lines name. The agent-secrets CLI's tests (cmd/cipher secret_gcp_test.go) check the
// lines its forms print of these; these check the writer's and the backend's own answers.

package gcp_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
)

// TestTheBackendNamesItsKindAndTheProjectItsSecretsAreIn: a form's line names the store as GCP
// Secret Manager, and the place of its secrets as the project the broker's settings name.
func TestTheBackendNamesItsKindAndTheProjectItsSecretsAreIn(t *testing.T) {
	t.Parallel()
	settings := gcptest.Settings()
	settings.Words = func(text string) string { return text }
	if kind, place := (gcp.Backend{}).Kind(), (gcp.Backend{}).Place(settings); kind != "GCP Secret Manager" || place != "project "+gcptest.SettingsProject {
		t.Fatalf("Kind() = %q, Place() = %q; want GCP Secret Manager, project %s", kind, place, gcptest.SettingsProject)
	}
}

// TestADeleteSetsTheDeletionMomentAndNoEarliestPurge: once the writer deletes a secret, Describe
// and List with IncludeDeleted answer it with the moment the delete set as its Deleted, and leave
// EarliestPurge and its words unset: Secret Manager's expire_time is both the deletion and the
// last moment it can be restored.
func TestADeleteSetsTheDeletionMomentAndNoEarliestPurge(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseIdentity's t.Setenv).
	ctx := context.Background()
	opts := gcptest.Failing(t)
	gcptest.UseFake(t, &opts, gcptest.NewFakeSecretManager())
	gcptest.UseIdentity(t, &opts, "authorized_user", "ada@example.com")
	w, err := gcptest.OpenWriter(t, opts)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	id := gcptest.SettingsPrefix + "scratch-test"
	gcptest.Create(t, w, id, "shh", map[string]string{policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierAgent})
	deleted, err := w.Delete(ctx, id)
	if err != nil || deleted.IsZero() {
		t.Fatalf("Delete = %v, %v; want the moment Secret Manager deletes it", deleted, err)
	}
	described, err := w.Describe(ctx, id, secretstore.ReadOptions{IncludeDeleted: true, Versions: true})
	if err != nil {
		t.Fatalf("Describe with IncludeDeleted: %v", err)
	}
	listings, err := w.List(ctx, gcptest.SettingsPrefix, secretstore.ReadOptions{IncludeDeleted: true})
	if err != nil || len(listings) != 1 {
		t.Fatalf("List with IncludeDeleted = %+v, %v; want the deleted secret alone", listings, err)
	}
	for read, ls := range map[string]secretstore.Listing{"Describe": described, "List": listings[0]} {
		if !ls.Deleted.Equal(deleted) || !ls.EarliestPurge.IsZero() || ls.PurgeWindow != "" {
			t.Errorf("%s answered Deleted %v, EarliestPurge %v, PurgeWindow %q; want Deleted %v and no earliest purge", read, ls.Deleted, ls.EarliestPurge, ls.PurgeWindow, deleted)
		}
	}
}

// TestARefusedTagWriteOfASharedSecretIsAccessDeniedAndNotLanded: where IAM refuses an annotations
// UpdateSecret PermissionDenied, with a message that names no permission, the tag write's error
// says PermissionDenied, and the writer reads it as access denied and not as a write that landed,
// which is what a form's line that a shared secret's owner and tier are an administrator's to
// change rests on.
func TestARefusedTagWriteOfASharedSecretIsAccessDeniedAndNotLanded(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseIdentity's t.Setenv).
	ctx := context.Background()
	fake := gcptest.NewFakeSecretManager()
	opts := gcptest.Failing(t)
	gcptest.UseFake(t, &opts, fake)
	gcptest.UseIdentity(t, &opts, "authorized_user", "ada@example.com")
	w, err := gcptest.OpenWriter(t, opts)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	id := gcptest.SettingsPrefix + "scratch-test"
	gcptest.Create(t, w, id, "shh", map[string]string{policy.TagOwner: policy.OwnerShared, policy.TagTier: policy.TierAgent})
	fake.Mu.Lock()
	fake.RefuseAnnotationUpdates = true
	fake.Mu.Unlock()
	held, err := w.CurrentTags(ctx, id)
	if err != nil {
		t.Fatalf("CurrentTags: %v", err)
	}
	err = w.SetTags(ctx, id, held, map[string]string{policy.TagTier: policy.TierHuman}, secretstore.TagCheck{})
	if err == nil || !strings.Contains(err.Error(), "PermissionDenied") {
		t.Fatalf("SetTags = %v; want the store's PermissionDenied", err)
	}
	if !w.AccessDenied(err) || secretstore.Landed(err) {
		t.Fatalf("SetTags = %v: AccessDenied %t, Landed %t; want access denied, not landed", err, w.AccessDenied(err), secretstore.Landed(err))
	}
}
