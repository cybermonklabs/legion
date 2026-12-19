package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
)

// TestAStoreWriteWhoseAnswerIsLostSaysTheOutcomeIsUnknown: set, delete and restore each say the
// outcome is open, name the next step, ask the broker to reread, and print no success line. Each
// store applies the write before losing its answer, so the store must hold the write's result.
//
//nolint:paralleltest // awstest.Use, gcptest.UseIdentity and startSecretBrokerWith call t.Setenv; useStdin replaces secretStdin, and runSecretOn can call runChild, which changes runningChildren and signal handling.
func TestAStoreWriteWhoseAnswerIsLostSaysTheOutcomeIsUnknown(t *testing.T) {
	type stored struct {
		value   string
		deleted bool
	}
	for _, c := range []struct {
		form, lose, success, next string
		deleted                   bool
		stdin                     string
		want                      stored
	}{
		{form: "set", lose: "put", success: "set a new value of API_KEY", stdin: "v2", want: stored{value: "v2"},
			next: "Run this set again to be sure the value is stored: `agent-secrets secret show API_KEY` does not read values"},
		{form: "delete", lose: "delete", success: "deleted API_KEY in", want: stored{value: "v1", deleted: true},
			next: "Read whether it is deleted now with `agent-secrets secret show API_KEY`"},
		{form: "restore", lose: "restore", success: "restored API_KEY in", deleted: true, want: stored{value: "v1"},
			next: "Read whether it is deleted now with `agent-secrets secret show API_KEY`"},
	} {
		t.Run("aws: "+c.form, func(t *testing.T) {
			local := awstest.NewLocal(awstest.Secret("API_KEY", "ada@example.com", policy.TierAgent, "v1"))
			if c.deleted {
				if _, err := local.DeleteSecret(context.Background(), &secretsmanager.DeleteSecretInput{SecretId: aws.String(policytest.ID("API_KEY"))}); err != nil {
					t.Fatal(err)
				}
			}
			broker := startSecretBroker(t, servedBy(local))
			stores := newTestStores(t)
			awstest.Use(t, &stores.aws, &raceOnTag{WriterAPI: local, loseAnswer: c.lose}, testAccount, adaSignIn)
			if c.stdin != "" {
				useStdin(t, c.stdin)
			}
			stdout, stderr, code := runSecretOn(t, stores, c.form, "API_KEY")
			assertOpenOutcome(t, c.form, stdout, stderr, code, c.success, c.next, "; looked in AWS Secrets Manager account "+testAccount+" in us-east-1. ")
			out := describe(t, local, "API_KEY")
			got := stored{deleted: out.DeletedDate != nil, value: c.want.value}
			if !got.deleted {
				// A deleted secret refuses value reads; its value is not this row's question.
				got.value = valueOf(t, local, "API_KEY")
			}
			if got != c.want {
				t.Fatalf("store after %s = %+v; want %+v: the fake applied the write", c.form, got, c.want)
			}
			if rereads, _ := broker.recorded(); len(rereads) != 1 || rereads[0] != "API_KEY" {
				t.Fatalf("rereads after %s = %v; want one of API_KEY, since the write may have changed the secret", c.form, rereads)
			}
		})
		t.Run("gcp: "+c.form, func(t *testing.T) {
			id := testGCPPrefix + "api-key"
			held := gcptest.Stored{
				Annotations: ownerTier("ada@example.com", policy.TierAgent),
				State:       secretmanagerpb.SecretVersion_ENABLED, Value: []byte("v1"),
			}
			if c.deleted {
				held.Expires = time.Now().Add(24 * time.Hour)
			}
			fake := gcptest.NewFake(map[string]gcptest.Stored{id: held})
			stores := newTestStores(t)
			gcptest.UseFake(t, &stores.gcp, fake)
			gcptest.UseIdentity(t, &stores.gcp, "authorized_user", "ada@example.com")
			settings := gcpTestSettings()
			broker := startSecretBrokerWith(t, settings, gcpServedBy(fake, settings))
			method := map[string]string{"put": "AddSecretVersion", "delete": "UpdateSecret", "restore": "UpdateSecret"}[c.lose]
			fake.AnswerAfter = map[string]codes.Code{method: codes.Unavailable}
			if c.stdin != "" {
				useStdin(t, c.stdin)
			}
			stdout, stderr, code := runSecretOn(t, stores, c.form, "API_KEY")
			assertOpenOutcome(t, c.form, stdout, stderr, code, c.success, c.next, "; looked in GCP Secret Manager project "+testGCPProject+". ")
			fake.Mu.Lock()
			entry := fake.Secrets[id]
			got := stored{value: string(entry.Value()), deleted: entry.Secret.GetExpireTime() != nil}
			fake.Mu.Unlock()
			if got != c.want {
				t.Fatalf("store after %s = %+v; want %+v: the fake applied the write", c.form, got, c.want)
			}
			if rereads, _ := broker.recorded(); len(rereads) != 1 || rereads[0] != "API_KEY" {
				t.Fatalf("rereads after %s = %v; want one of API_KEY, since the write may have changed the secret", c.form, rereads)
			}
		})
		t.Run("onepassword: "+c.form, func(t *testing.T) {
			store := newOnePasswordTypeStore(t)
			broker := startSecretBrokerWith(t, onePasswordSettings(), store.servedBy(t))
			store.put(t, "API_KEY", ownerTier("ada@example.com", policy.TierAgent), "v1")
			if c.stdin != "" {
				useStdin(t, c.stdin)
			}
			if c.form == "restore" {
				// 1Password has no call that restores an archived item, so the form is refused
				// before any write (secretstore.ErrNoRestore) and no answer can be lost: this row
				// holds the store to that definite refusal instead, with no open outcome and no
				// reread, since nothing was written.
				if _, stderr, code := runSecretOn(t, store.stores(), "delete", "API_KEY"); code != 0 {
					t.Fatalf("delete before the restore: exit %d stderr %q; want 0", code, stderr)
				}
				deleted, _ := broker.recorded()
				stdout, stderr, code := runSecretOn(t, store.stores(), "restore", "API_KEY")
				if code != 1 || !strings.Contains(stderr, "no call that restores an archived item") {
					t.Fatalf("restore on 1Password: exit %d stderr %q; want 1 and the vault's refusal", code, stderr)
				}
				if strings.Contains(stderr, openOutcome) || strings.Contains(stdout, "restored API_KEY in") {
					t.Fatalf("restore on 1Password: stdout %q stderr %q; a refusal before any write is no open outcome", stdout, stderr)
				}
				if rereads, _ := broker.recorded(); len(rereads) != len(deleted) {
					t.Fatalf("rereads after the refused restore = %v; want the %d of the delete, since the restore wrote nothing", rereads, len(deleted))
				}
				if item, held := store.item(t, "API_KEY"); !held || item.State != onepassword.StateArchived {
					t.Fatalf("the vault's item after the refused restore = %+v, held %v; want it still in the Archive", item, held)
				}
				return
			}
			var fired func() bool
			if c.form == "set" {
				fired = store.loseValueWriteAnswer()
			} else {
				fired = store.loseDeleteAnswer()
			}
			stdout, stderr, code := runSecretOn(t, store.stores(), c.form, "API_KEY")
			if !fired() {
				t.Fatalf("%s: the rig's loss of the write's answer never fired, so this case would judge a write whose answer came: stderr %q", c.form, stderr)
			}
			assertOpenOutcome(t, c.form, stdout, stderr, code, c.success, c.next, "; looked in "+store.storeName()+". ")
			item, held := store.item(t, "API_KEY")
			got := stored{value: item.Credential, deleted: !held || item.State != onepassword.StateActive}
			if got != c.want {
				t.Fatalf("vault after %s = %+v; want %+v: the vault applied the write", c.form, got, c.want)
			}
			if rereads, _ := broker.recorded(); len(rereads) != 1 || rereads[0] != "API_KEY" {
				t.Fatalf("rereads after %s = %v; want one of API_KEY, since the write may have changed the secret", c.form, rereads)
			}
		})
	}
}

// assertOpenOutcome requires exit 1, an open outcome, the exact text after the store's error, the
// form's next step and the broker's answer, with no success line or judgement of what the store holds.
func assertOpenOutcome(t *testing.T, form, stdout, stderr string, code int, success, next, after string) {
	t.Helper()
	if code != 1 {
		t.Fatalf("%s whose outcome is open: exit %d stderr %q; want 1", form, code, stderr)
	}
	for _, said := range []string{openOutcome, after, next} {
		if !strings.Contains(stderr, said) {
			t.Fatalf("%s whose outcome is open: stderr %q does not say %q", form, stderr, said)
		}
	}
	if strings.Contains(stdout, success) {
		t.Fatalf("%s whose outcome is open: stdout %q says %q, though the outcome is unknown", form, stdout, success)
	}
	if !strings.Contains(stdout, "broker: ") {
		t.Fatalf("%s whose outcome is open: stdout %q prints no broker answer to the reread", form, stdout)
	}
	assertNoClaim(t, form, stdout, stderr)
}

// assertNoClaim rejects a judgement of the store or the broker after an open write: that the
// write stands, that the broker refuses or still serves the secret, or a recovery window.
func assertNoClaim(t *testing.T, form, stdout, stderr string) {
	t.Helper()
	for _, claim := range []string{" stands", "refuses API_KEY after the write", "still serves API_KEY after", "restorable until"} {
		if strings.Contains(stdout, claim) || strings.Contains(stderr, claim) {
			t.Fatalf("%s whose outcome is open: its output claims %q: stdout %q stderr %q", form, claim, stdout, stderr)
		}
	}
}

// TestAnOpenOutcomeTheBrokerCannotRereadClaimsNothing: a broker that refuses the reread (429)
// leaves the form saying it could not be asked, with no claim of what the store holds, exit 1.
//
//nolint:paralleltest // awstest.Use and startSecretBrokerWith call t.Setenv; useStdin replaces secretStdin, and runSecretOn can call runChild, which changes runningChildren and signal handling.
func TestAnOpenOutcomeTheBrokerCannotRereadClaimsNothing(t *testing.T) {
	local := awstest.NewLocal(awstest.Secret("API_KEY", "ada@example.com", policy.TierAgent, "v1"))
	broker := startSecretBroker(t, servedBy(local))
	broker.failRereads(http.StatusTooManyRequests)
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, &raceOnTag{WriterAPI: local, loseAnswer: "put"}, testAccount, adaSignIn)
	useStdin(t, "v2")
	stdout, stderr, code := runSecretOn(t, stores, "set", "API_KEY")
	if code != 1 || !strings.Contains(stderr, openOutcome) || !strings.Contains(stderr, "could not be asked to reread API_KEY") {
		t.Fatalf("set whose answer was lost, its reread refused: exit %d stderr %q; want 1, the open outcome and the broker not asked", code, stderr)
	}
	if !strings.Contains(stderr, rereadCommand("API_KEY")) {
		t.Fatalf("set whose answer was lost, its reread refused: stderr %q lacks the command that asks for the reread", stderr)
	}
	assertNoClaim(t, "set", stdout, stderr)
}

func TestTheWriteFormsHelpNamesTheOpenOutcome(t *testing.T) {
	t.Parallel()
	stdout, stderr, code := runSecret(t, "--help")
	if code != 0 {
		t.Fatalf("secret --help: exit %d stdout %q stderr %q; want 0", code, stdout, stderr)
	}
	for _, c := range []struct{ form, next string }{
		{"set", "run this set again to be sure the value is stored, since secret show reads no values."},
		{"delete", "read whether it is deleted now with secret show."},
		{"restore", "read whether it is deleted now with secret show."},
	} {
		t.Run("secret "+c.form, func(t *testing.T) {
			var help string
			for _, block := range strings.Split(stderr, "usage: agent-secrets ") {
				if strings.HasPrefix(block, "secret "+c.form+" NAME\n") {
					help = strings.Join(strings.Fields(block), " ")
					break
				}
			}
			want := "When the store's answer leaves open whether the write landed, this form says so, asks the broker to reread the secret, and exits 1; " + c.next
			if !strings.Contains(help, want) {
				t.Errorf("secret %s help %q lacks its open-outcome sentence %q", c.form, help, want)
			}
		})
	}
}
