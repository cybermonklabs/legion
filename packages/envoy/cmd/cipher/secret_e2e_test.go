// packages/envoy/cmd/cipher/secret_e2e_test.go
//
// The secret forms against the real broker (ciphertest.NewRig: real handlers, real Postgres) on
// three stores: AWS, over the awstest.Local standing in for Secrets Manager as the CLI's AWS; the
// memory store, a file the rig's broker follows and the CLI writes; and 1Password, over
// onepasswordtest's fake client, which the rig's broker reads and the CLI's 1Password writer
// writes, or, under -tags onepasswordlive, the test vault (secret_e2e_onepassword*_test.go). They
// skip without BROKER_TEST_DATABASE_URL, as every rig test does, except on the test vault, where a
// skip would count as a failed live run.
package main

import (
	"bytes"
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	smtypes "github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	awsstore "github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/settingsfields"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rigOperator is the person ciphertest's rig enrolls sessions for and whose secrets it holds.
const rigOperator = "ada@example.com"

// awsRig is a ciphertest rig whose broker reads the AWS store over an awstest.Local, its settings
// naming that store on awstest.KeyARN, and the Local, which holds fixtures and is the store the
// CLI's AWS writes here once a test points the CLI's AWS clients at it.
func awsRig(t *testing.T, options ...ciphertest.Option) (*ciphertest.Rig, *awstest.Local) {
	t.Helper()
	local := awstest.NewLocal()
	for _, s := range e2eFixtures() {
		local.Put(awsSecret(s))
	}
	fields := settingsfields.Of(awsstore.SettingsFields{KMSKeyARN: awstest.KeyARN, AWSAccountID: testAccount, AWSRegion: "us-east-1"})
	store := awsstore.Store{Client: local, KMS: local, KeyARN: awstest.KeyARN}
	return ciphertest.NewRig(t, append(options, ciphertest.WithSecretStore(awsstore.Name, store, fields))...), local
}

// e2eFixtures are the rig's two fixtures, which every e2e store holds.
func e2eFixtures() []memory.Secret {
	return []memory.Secret{
		policytest.Secret("TEST_SECRET", rigOperator, policy.TierHuman, "test-secret-v1"),
		policytest.Secret("TEST_AUTO_SECRET", rigOperator, policy.TierAgent, "test-auto-secret-v1"),
	}
}

// e2eStore is an e2e store as a test reaches it beside the CLI: put holds one more secret there
// as a writer other than the CLI; remove deletes the secret a session asks for as name for good,
// through the store's own client, behind the broker; listed is whether the store's own List still
// returns that secret, deleted or not; value is the value the store holds for it, read without
// the CLI; and restores is whether the store has a call that brings a deleted secret back, which
// 1Password has not (storeRig's restores).
type e2eStore struct {
	put      func(s memory.Secret)
	remove   func(name string)
	listed   func(name string) bool
	value    func(name string) string
	restores bool
}

// e2eRig is a ciphertest rig whose broker reads store ("aws", "memory" or "onepassword"), holding
// the rig's two fixtures, with the CLI's writer of that store pointed at the same secrets, and the
// store as a writer other than the CLI reaches it.
func e2eRig(t *testing.T, store string, options ...ciphertest.Option) (rig *ciphertest.Rig, held e2eStore, stores *testStores) {
	t.Helper()
	stores = newTestStores(t)
	switch store {
	case "aws":
		rig, local := awsRig(t, options...)
		stores.aws.Clients = func(context.Context, string) (awsstore.WriterAPI, awsstore.STSAPI, []aws.CredentialSource, error) {
			return local, awstest.STS{Account: testAccount, ARN: "arn:aws:sts::" + testAccount + ":assumed-role/AWSReservedSSO_User_abc/" + rigOperator}, nil, nil
		}
		return rig, e2eStore{
			put:    func(s memory.Secret) { local.Put(awsSecret(s)) },
			remove: func(name string) { local.Delete(policytest.ID(name)) },
			listed: func(name string) bool {
				out, err := local.ListSecrets(context.Background(), &secretsmanager.ListSecretsInput{IncludePlannedDeletion: aws.Bool(true)})
				if err != nil {
					t.Fatalf("list the AWS store: %v", err)
				}
				return slices.ContainsFunc(out.SecretList, func(e smtypes.SecretListEntry) bool { return aws.ToString(e.Name) == policytest.ID(name) })
			},
			value:    func(name string) string { return valueOf(t, local, name) },
			restores: true,
		}, stores
	case "memory":
		path := filepath.Join(t.TempDir(), "secrets.json")
		writeMemoryFile(t, path, e2eFixtures())
		opened, err := memory.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		fields := settingsfields.Of(memory.SettingsFields{File: path})
		rig = ciphertest.NewRig(t, append(options, ciphertest.WithSecretStore(memory.Name, opened, fields))...)
		return rig, e2eStore{
			put: func(s memory.Secret) { writeMemoryFile(t, path, append(readMemoryFile(t, path), s)) },
			remove: func(name string) {
				writeMemoryFile(t, path, slices.DeleteFunc(readMemoryFile(t, path), func(s memory.Secret) bool { return s.Name == policytest.ID(name) }))
			},
			listed: func(name string) bool {
				return slices.ContainsFunc(readMemoryFile(t, path), func(s memory.Secret) bool { return s.Name == policytest.ID(name) })
			},
			value: func(name string) string {
				for _, s := range readMemoryFile(t, path) {
					if s.Name == policytest.ID(name) {
						return s.Value
					}
				}
				t.Fatalf("the memory file holds no %s", name)
				return ""
			},
			restores: true,
		}, stores
	case "onepassword":
		return onePasswordE2ERig(t, options...)
	}
	t.Fatalf("no e2e rig for the store %s", store)
	return nil, e2eStore{}, nil
}

// onePasswordE2EItem is s, a secret under policytest.Prefix, as an item of a vault whose secrets
// sit under prefix: titled prefix and s's slug, its credential s's value and its cipher section's
// fields s's tags.
func onePasswordE2EItem(prefix string, s memory.Secret) onepassword.Item {
	return onepassword.Item{Title: prefix + strings.TrimPrefix(s.Name, policytest.Prefix), Credential: s.Value, Cipher: maps.Clone(s.Tags)}
}

// onePasswordE2ETitle is the title of the item a session asks for as name, in a vault whose
// secrets sit under prefix.
func onePasswordE2ETitle(t *testing.T, prefix, name string) string {
	t.Helper()
	slug, err := policy.NameToSlug(name)
	if err != nil {
		t.Fatal(err)
	}
	return prefix + slug
}

// onE2EStores runs test on the stores the e2e tests cover, aws, memory and onepassword, by name.
func onE2EStores(t *testing.T, test func(t *testing.T, store string)) {
	for _, store := range []string{"aws", "memory", "onepassword"} {
		t.Run(store, func(t *testing.T) { test(t, store) })
	}
}

// useRigSession makes a session the rig holds this process's broker identity for the rest of t:
// its key and enrollment in a key directory (AGENT_SECRETS_KEY_DIR), as a launcher leaves them, so
// the secret forms sign their rereads with it and the rig answers them in full.
func useRigSession(t *testing.T, rig *ciphertest.Rig) {
	t.Helper()
	enrollmentID, key := rig.NewSession(t, rig.Operator)
	t.Setenv("AGENT_SECRETS_KEY_DIR", writeKeyDir(t, key, enrollmentID))
}

// TestSecretCreateIsServedByTheBrokerAtOnce drives a create end to end: the CLI writes to the
// store and the broker serves the secret on its very next read, no reload.
func TestSecretCreateIsServedByTheBrokerAtOnce(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at secret_e2e_test.go:103); it signals the test process or changes its signal handling ((*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (secretStdin set at secret_e2e_test.go:106).
	onE2EStores(t, func(t *testing.T, store string) {
		rig, _, stores := e2eRig(t, store)
		t.Setenv("AGENT_SECRETS_URL", rig.URL)
		useRigSession(t, rig)
		stdin := secretStdin
		secretStdin = strings.NewReader("fresh-v1")
		t.Cleanup(func() { secretStdin = stdin })
		var out, errOut bytes.Buffer
		if code := runSecretForms(stores.env(), []string{"create", "FRESH_KEY", "--owner", rigOperator, "--tier", "agent"}, &out, &errOut); code != 0 {
			t.Fatalf("create: exit %d, stderr %s", code, errOut.String())
		}
		if !strings.Contains(out.String(), "broker: serving FRESH_KEY") {
			t.Fatalf("stdout %q must confirm the broker serves it", out.String())
		}
	})
}

// TestSecretDeleteAndRestoreAreServedByTheBrokerAtOnce: the broker stops serving a secret the
// moment the CLI deletes it, and serves it again the moment the CLI restores it, each on the
// CLI's own reread. On a store with no call that restores (1Password), restore is refused, naming
// the 1Password app's Archive, and the retag is of TEST_SECRET, which is still active: a 1Password
// write needs the one active item. A retag the broker would refuse is reported, and exits 1.
func TestSecretDeleteAndRestoreAreServedByTheBrokerAtOnce(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it changes the test process's signal handling (runSecretOn, through runChild and watchSignalsWhileChildRuns); it sets a package variable the package's other tests read (runningChildren, through runChild).
	onE2EStores(t, func(t *testing.T, store string) {
		rig, held, stores := e2eRig(t, store)
		t.Setenv("AGENT_SECRETS_URL", rig.URL)
		useRigSession(t, rig)
		type step struct {
			args   []string
			code   int
			stdout string
			stderr string
		}
		steps := []step{{args: []string{"delete", "TEST_AUTO_SECRET"}, stdout: "broker: TEST_AUTO_SECRET is deleted in "}}
		retag := []string{"retag", "TEST_AUTO_SECRET", "--tier", "human"}
		if held.restores {
			steps = append(steps, step{args: []string{"restore", "TEST_AUTO_SECRET"}, stdout: "broker: serving TEST_AUTO_SECRET"})
		} else {
			steps = append(steps, step{args: []string{"restore", "TEST_AUTO_SECRET"}, code: 1, stderr: "from the 1Password app's Archive"})
			// TEST_AUTO_SECRET stays deleted, so the retag is of TEST_SECRET, human tier until now.
			retag = []string{"retag", "TEST_SECRET", "--tier", "agent"}
		}
		steps = append(steps, step{args: retag, stdout: "broker: serving " + retag[1]})
		for _, step := range steps {
			stdout, stderr, code := runSecretOn(t, stores, step.args...)
			if code != step.code || !strings.Contains(stdout, step.stdout) || !strings.Contains(stderr, step.stderr) {
				t.Fatalf("secret %s: exit %d, stdout %q, stderr %q; want %d with stdout %q and stderr %q", strings.Join(step.args, " "), code, stdout, stderr, step.code, step.stdout, step.stderr)
			}
		}
		// A secret the store holds with no value is one the broker refuses: the CLI's write stands
		// and the broker's refusal is reported, exit 1.
		held.put(policytest.Secret("NO_VALUE_KEY", rig.Operator, policy.TierAgent, ""))
		stdout, stderr, code := runSecretOn(t, stores, "retag", "NO_VALUE_KEY", "--tier", "human")
		if code != 1 || !strings.Contains(stdout, "broker: refusing NO_VALUE_KEY from ") || !strings.Contains(stdout, "(reason=no-current-value)") {
			t.Fatalf("retag of a secret with no value: exit %d, stdout %q, stderr %q; want 1 with the broker's refusal", code, stdout, stderr)
		}
	})
}

// TestASecretWriteWithNoBrokerIdentityIsStillServedAtOnce: a create run where this process has no
// broker identity at all sends its reread with no proof, which the real broker answers 202 at
// once and says nothing more of. The form exits 0, the write standing, and the broker still
// rereads the name after that answer and serves the new secret, with no reload. The line it
// prints about the unchecked view is TestASecretFormWithNoBrokerIdentitySendsItsRereadUnsigned's.
func TestASecretWriteWithNoBrokerIdentityIsStillServedAtOnce(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at secret_e2e_test.go:160); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	onE2EStores(t, func(t *testing.T, store string) {
		rig, _, stores := e2eRig(t, store)
		t.Setenv("AGENT_SECRETS_URL", rig.URL)
		withNoBrokerIdentity(t)
		useStdin(t, "fresh-v1")
		stdout, stderr, code := runSecretOn(t, stores, "create", "FRESH_KEY", "--owner", rigOperator, "--tier", "agent")
		if code != 0 || !strings.Contains(stdout, "broker: rereading FRESH_KEY from ") || strings.Contains(stdout, "broker: serving") {
			t.Fatalf("create with no broker identity: exit %d, stdout %q, stderr %q; want 0 and the reread sent with no proof", code, stdout, stderr)
		}
		if !testwait.HeldBeforeGiveUp(t, func() bool {
			_, served := rig.Policy.Get().Secrets["FRESH_KEY"]
			return served
		}) {
			t.Fatalf("the broker did not serve FRESH_KEY after the create's reread, %s before the test binary's deadline; want the reread a call with no proof asked for run after its answer", waitMargin)
		}
	})
}
