// packages/envoy/cmd/cipher/secret_e2e_test.go
//
// The secret forms against the real broker (ciphertest.NewRig: real handlers, real Postgres) on
// three stores: AWS, over the awstest.Local standing in for Secrets Manager as the CLI's AWS; the
// memory store, a file the rig's broker follows and the CLI writes; and 1Password, over
// onepasswordtest's fake client, which the rig's broker reads and the CLI's 1Password writer
// writes, or, under -tags onepasswordlive, the test vault (secret_e2e_onepassword*_test.go). They
// skip without BROKER_TEST_DATABASE_URL, as every rig test does, except on the test vault, where a
// skip would count as a failed live run. Every form runs through runE2E: in-process, or, with
// CIPHER_E2E_AGENT_SECRETS_BIN, as that binary in a child process.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	smtypes "github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"

	"github.com/sjawhar/envoy/internal/buildversion"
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
// store as a writer other than the CLI reaches it. Where the forms run as a child process
// (formsBinaryVariable), only a store the child reaches as the test does is given: the memory
// file, and the 1Password test vault under -tags onepasswordlive. The other stores' fakes live in
// this process, and a child would reach the real cloud or the person's own op instead, so they
// fail t before any form runs.
func e2eRig(t *testing.T, store string, options ...ciphertest.Option) (rig *ciphertest.Rig, held e2eStore, stores *testStores) {
	t.Helper()
	if bin := formsBinary(t); bin != "" && store != "memory" && (store != "onepassword" || !onePasswordE2ELive) {
		t.Fatalf("%s=%s runs the forms as a child process, which cannot reach this test's in-process fake of the %s store and would reach a real store instead; run it on the memory store, or on the 1Password test vault under -tags onepasswordlive", formsBinaryVariable, bin, store)
	}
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
	case "gcp":
		return gcpE2ERig(t, options...)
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

// onE2EStores runs test on every store of the registry, by name: the e2e tests cover each store
// the deleted store-forms-check.sh covered, and each store's case expects what that store does.
func onE2EStores(t *testing.T, test func(t *testing.T, store string)) {
	for _, store := range []string{"aws", "gcp", "memory", "onepassword"} {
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

// formsBinaryVariable names the agent-secrets binary every e2e form runs as a child process, in
// place of the in-process CLI: a binary built from this tree, or a released one.
const formsBinaryVariable = "CIPHER_E2E_AGENT_SECRETS_BIN"

// formsBinary is the file formsBinaryVariable names, or "" where it is unset. A value that is no
// absolute path fails t: the test runs in its package's directory, and the child process looks a
// bare name up on PATH, so a relative value could name one file to hash and another to run. A path
// that is no executable regular file fails t too.
func formsBinary(t *testing.T) string {
	t.Helper()
	path := os.Getenv(formsBinaryVariable)
	if path == "" {
		return ""
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("%s=%s is no absolute path: the test runs in its package's directory and a child process looks a bare name up on PATH, so the file it hashed might not be the file it ran; give the binary's absolute path", formsBinaryVariable, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("%s=%s is no executable file (%v): every e2e form runs that file in place of the in-process CLI", formsBinaryVariable, path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("%s=%s is no executable file (mode %s): every e2e form runs that file in place of the in-process CLI", formsBinaryVariable, path, info.Mode())
	}
	return path
}

// formsLogged holds each test whose forms' binary has been logged (logFormsBinary).
var formsLogged sync.Map

// logFormsBinary logs, once for t, what runs t's forms: version, the agent-secrets --version of
// file, and the sha256 of file, the file executed: formsBinaryVariable's, or the test binary,
// which runs them in-process.
func logFormsBinary(t *testing.T, file string, version func() string) {
	t.Helper()
	if _, done := formsLogged.LoadOrStore(t, true); done {
		return
	}
	t.Cleanup(func() { formsLogged.Delete(t) })
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s to hash it: %v", file, err)
	}
	t.Logf("the forms run %s: %s, sha256 %x", file, version(), sha256.Sum256(content))
}

// runE2E runs `agent-secrets secret <args>` as an e2e form. Where formsBinaryVariable names a
// file, it executes that file as a child process with the same arguments, this process's
// environment and the forms' standard input (secretStdin), and logs, once for t, the file's
// --version and sha256. Otherwise it runs the form in-process with the fakes stores holds
// (runSecretOn), and logs the test binary.
func runE2E(t *testing.T, stores *testStores, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	bin := formsBinary(t)
	if bin == "" {
		self, err := os.Executable()
		if err != nil {
			t.Fatalf("find the test binary: %v", err)
		}
		logFormsBinary(t, self, func() string { return "agent-secrets " + buildversion.String() + " (in-process: the test binary)" })
		return runSecretOn(t, stores, args...)
	}
	logFormsBinary(t, bin, func() string {
		out, err := exec.CommandContext(testwait.Context(t), bin, "--version").Output()
		if err != nil {
			t.Fatalf("%s --version: %v", bin, err)
		}
		return strings.TrimSpace(string(out))
	})
	cmd := exec.CommandContext(testwait.Context(t), bin, append([]string{"secret"}, args...)...)
	cmd.Env = os.Environ()
	cmd.Stdin = secretStdin
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		code = exit.ExitCode()
	default:
		t.Fatalf("run %s secret %s: %v", bin, strings.Join(args, " "), err)
	}
	return out.String(), errOut.String(), code
}

// e2eWrite runs the write form args (runE2E) and fails t unless it exits 0 and prints answer, the
// broker's own answer to the form's signed reread, and no "broker: rereading" line, which a form
// prints when the broker only accepted its reread and said nothing of what it serves. It logs the
// answer line it matched (logBrokerAnswer).
func e2eWrite(t *testing.T, stores *testStores, answer string, args ...string) {
	t.Helper()
	stdout, stderr, code := runE2E(t, stores, args...)
	if code != 0 || !strings.Contains(stdout, answer) || strings.Contains(stdout, "broker: rereading") {
		t.Fatalf("secret %s: exit %d, stdout %q, stderr %q; want 0 with the broker's answer %q to the signed reread, and no broker: rereading line", strings.Join(args, " "), code, stdout, stderr, answer)
	}
	logBrokerAnswer(t, stdout, answer, args...)
}

// logBrokerAnswer logs the line of stdout that holds answer, the broker's answer to the reread of
// the write form args ran, naming the form and its secret, so a run's -v output shows each answer
// a check rests on. A form prints no value or token, so neither line can hold one.
func logBrokerAnswer(t *testing.T, stdout, answer string, args ...string) {
	t.Helper()
	for line := range strings.SplitSeq(stdout, "\n") {
		if strings.Contains(line, answer) {
			t.Logf("secret %s %s, the broker's answer: %s", args[0], args[1], line)
			return
		}
	}
}

// e2eView is what list and show print of a secret with --json, of the fields the e2e tests read.
type e2eView struct {
	Name     string     `json:"name"`
	Owner    string     `json:"owner"`
	Tier     string     `json:"tier"`
	HasValue bool       `json:"has_value"`
	Deleted  *time.Time `json:"deleted"`
}

// e2eList is `secret list --json` (runE2E), each row by its name.
func e2eList(t *testing.T, stores *testStores) map[string]e2eView {
	t.Helper()
	stdout, stderr, code := runE2E(t, stores, "list", "--json")
	if code != 0 {
		t.Fatalf("secret list --json: exit %d, stderr %q", code, stderr)
	}
	var rows []e2eView
	if err := json.Unmarshal([]byte(stdout), &rows); err != nil {
		t.Fatalf("secret list --json printed %q: %v", stdout, err)
	}
	byName := map[string]e2eView{}
	for _, row := range rows {
		byName[row.Name] = row
	}
	return byName
}

// e2eShow is `secret show NAME --json` (runE2E).
func e2eShow(t *testing.T, stores *testStores, name string) e2eView {
	t.Helper()
	stdout, stderr, code := runE2E(t, stores, "show", name, "--json")
	if code != 0 {
		t.Fatalf("secret show %s --json: exit %d, stderr %q", name, code, stderr)
	}
	var view e2eView
	if err := json.Unmarshal([]byte(stdout), &view); err != nil {
		t.Fatalf("secret show %s --json printed %q: %v", name, stdout, err)
	}
	return view
}

// TestSecretE2ECreateIsServedByTheBrokerAtOnce drives a create end to end: the CLI writes to the
// store and the broker serves the secret on its very next read, no reload.
func TestSecretE2ECreateIsServedByTheBrokerAtOnce(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it changes the test process's signal handling (runSecretOn, through runChild and watchSignalsWhileChildRuns); it sets package variables the package's other tests read (secretStdin, through useStdin; runningChildren, through runChild).
	onE2EStores(t, func(t *testing.T, store string) {
		rig, _, stores := e2eRig(t, store)
		t.Setenv("AGENT_SECRETS_URL", rig.URL)
		useRigSession(t, rig)
		useStdin(t, "fresh-v1")
		stdout, stderr, code := runE2E(t, stores, "create", "FRESH_KEY", "--owner", rigOperator, "--tier", "agent")
		if code != 0 || !strings.Contains(stdout, "broker: serving FRESH_KEY") {
			t.Fatalf("create: exit %d, stdout %q, stderr %q; want 0 with stdout confirming the broker serves it", code, stdout, stderr)
		}
		logBrokerAnswer(t, stdout, "broker: serving FRESH_KEY", "create", "FRESH_KEY")
	})
}

// TestSecretE2EDeleteAndRestoreAreServedByTheBrokerAtOnce: the broker stops serving a secret the
// moment the CLI deletes it, and serves it again the moment the CLI restores it, each on the
// CLI's own reread. On a store with no call that restores (1Password), restore is refused, naming
// the 1Password app's Archive, and the retag is of TEST_SECRET, which is still active: a 1Password
// write needs the one active item. A retag the broker would refuse is reported, and exits 1.
func TestSecretE2EDeleteAndRestoreAreServedByTheBrokerAtOnce(t *testing.T) {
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
			stdout, stderr, code := runE2E(t, stores, step.args...)
			if code != step.code || !strings.Contains(stdout, step.stdout) || !strings.Contains(stderr, step.stderr) {
				t.Fatalf("secret %s: exit %d, stdout %q, stderr %q; want %d with stdout %q and stderr %q", strings.Join(step.args, " "), code, stdout, stderr, step.code, step.stdout, step.stderr)
			}
			if step.stdout != "" {
				logBrokerAnswer(t, stdout, step.stdout, step.args...)
				continue
			}
			for line := range strings.SplitSeq(stderr, "\n") {
				if strings.Contains(line, step.stderr) {
					t.Logf("secret %s %s, refused with exit %d: %s", step.args[0], step.args[1], code, line)
				}
			}
		}
		// A secret the store holds with no value is one the broker refuses: the CLI's write stands
		// and the broker's refusal is reported, exit 1.
		held.put(policytest.Secret("NO_VALUE_KEY", rig.Operator, policy.TierAgent, ""))
		stdout, stderr, code := runE2E(t, stores, "retag", "NO_VALUE_KEY", "--tier", "human")
		if code != 1 || !strings.Contains(stdout, "broker: refusing NO_VALUE_KEY from ") || !strings.Contains(stdout, "(reason=no-current-value)") {
			t.Fatalf("retag of a secret with no value: exit %d, stdout %q, stderr %q; want 1 with the broker's refusal", code, stdout, stderr)
		}
		logBrokerAnswer(t, stdout, "broker: refusing NO_VALUE_KEY from ", "retag", "NO_VALUE_KEY")
	})
}

// TestSecretE2EWriteWithNoBrokerIdentityIsStillServedAtOnce: a create run where this process has
// no broker identity at all sends its reread with no proof, which the real broker answers 202 at
// once and says nothing more of. The form exits 0, the write standing, and the broker still
// rereads the name after that answer and serves the new secret, with no reload. The line it
// prints about the unchecked view is TestASecretFormWithNoBrokerIdentitySendsItsRereadUnsigned's.
func TestSecretE2EWriteWithNoBrokerIdentityIsStillServedAtOnce(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv, withNoBrokerIdentity); it changes the test process's signal handling (runSecretOn, through runChild and watchSignalsWhileChildRuns); it sets package variables the package's other tests read (secretStdin, through useStdin; runningChildren, through runChild).
	onE2EStores(t, func(t *testing.T, store string) {
		rig, _, stores := e2eRig(t, store)
		t.Setenv("AGENT_SECRETS_URL", rig.URL)
		withNoBrokerIdentity(t)
		useStdin(t, "fresh-v1")
		stdout, stderr, code := runE2E(t, stores, "create", "FRESH_KEY", "--owner", rigOperator, "--tier", "agent")
		if code != 0 || !strings.Contains(stdout, "broker: rereading FRESH_KEY from ") || strings.Contains(stdout, "broker: serving") {
			t.Fatalf("create with no broker identity: exit %d, stdout %q, stderr %q; want 0 and the reread sent with no proof", code, stdout, stderr)
		}
		logBrokerAnswer(t, stdout, "broker: rereading FRESH_KEY from ", "create", "FRESH_KEY")
		if !testwait.HeldBeforeGiveUp(t, func() bool {
			_, served := rig.Policy.Get().Secrets["FRESH_KEY"]
			return served
		}) {
			t.Fatalf("the broker did not serve FRESH_KEY after the create's reread, %s before the test binary's deadline; want the reread a call with no proof asked for run after its answer", waitMargin)
		}
		t.Logf("the broker serves FRESH_KEY after the create's reread, with no reload")
	})
}

// TestSecretE2EFormsAreServedByTheBroker drives every secret form through the real broker rig.
// list and show read the store through the CLI's client: the two fixtures, then each change. Each
// write prints the broker's own answer to its signed reread, serving after create, set and retag
// and deleted after delete, and never a "broker: rereading" line, which an answer the broker only
// accepted prints (e2eWrite). The value create and set wrote is read from the store without the
// CLI (e2eStore.value). restore brings the secret back where the store restores, and is refused,
// naming the 1Password app's Archive, where it does not.
func TestSecretE2EFormsAreServedByTheBroker(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it changes the test process's signal handling (runSecretOn, through runChild and watchSignalsWhileChildRuns); it sets package variables the package's other tests read (secretStdin, through useStdin; runningChildren, through runChild).
	onE2EStores(t, func(t *testing.T, store string) {
		rig, held, stores := e2eRig(t, store)
		t.Setenv("AGENT_SECRETS_URL", rig.URL)
		useRigSession(t, rig)
		listed := e2eList(t, stores)
		for name, tier := range map[string]string{"TEST_SECRET": policy.TierHuman, "TEST_AUTO_SECRET": policy.TierAgent} {
			if row, ok := listed[name]; !ok || row.Owner != rigOperator || row.Tier != tier || !row.HasValue || row.Deleted != nil {
				t.Fatalf("list: %s is %+v (listed %t); want it owned by %s, %s tier, with a value, not deleted", name, row, ok, rigOperator, tier)
			}
		}
		if view := e2eShow(t, stores, "TEST_AUTO_SECRET"); view.Owner != rigOperator || view.Tier != policy.TierAgent || !view.HasValue {
			t.Fatalf("show TEST_AUTO_SECRET: %+v; want it owned by %s, agent tier, with a value", view, rigOperator)
		}

		const name = "FORMS_KEY"
		served := "broker: serving " + name + " from "
		useStdin(t, "forms-v1")
		e2eWrite(t, stores, served, "create", name, "--owner", rigOperator, "--tier", policy.TierAgent)
		if value := held.value(name); value != "forms-v1" {
			t.Fatalf("after create the store holds another value for %s than forms-v1, the value create was given (what it holds is not printed)", name)
		}
		t.Logf("after create the store, read without the CLI, holds the value create was given for %s (the value is not printed)", name)
		if row, ok := e2eList(t, stores)[name]; !ok || row.Tier != policy.TierAgent || !row.HasValue {
			t.Fatalf("list after create: %s is %+v (listed %t); want agent tier with a value", name, row, ok)
		}
		useStdin(t, "forms-v2")
		e2eWrite(t, stores, served, "set", name)
		if value := held.value(name); value != "forms-v2" {
			t.Fatalf("after set the store holds another value for %s than forms-v2, the value set was given (what it holds is not printed)", name)
		}
		t.Logf("after set the store, read without the CLI, holds the value set was given for %s (the value is not printed)", name)
		e2eWrite(t, stores, served, "retag", name, "--tier", policy.TierHuman)
		if view := e2eShow(t, stores, name); view.Tier != policy.TierHuman {
			t.Fatalf("show after retag: %+v; want human tier", view)
		}
		e2eWrite(t, stores, "broker: "+name+" is deleted in ", "delete", name)
		if view := e2eShow(t, stores, name); view.Deleted == nil {
			t.Fatalf("show after delete: %+v; want it deleted", view)
		}
		if held.restores {
			e2eWrite(t, stores, served, "restore", name)
			if view := e2eShow(t, stores, name); view.Deleted != nil {
				t.Fatalf("show after restore: %+v; want it restored", view)
			}
			return
		}
		stdout, stderr, code := runE2E(t, stores, "restore", name)
		if code != 1 || !strings.Contains(stderr, "from the 1Password app's Archive") {
			t.Fatalf("restore on a store that cannot restore: exit %d, stdout %q, stderr %q; want 1 naming the 1Password app's Archive", code, stdout, stderr)
		}
		for line := range strings.SplitSeq(stderr, "\n") {
			if strings.Contains(line, "from the 1Password app's Archive") {
				t.Logf("secret restore %s, refused with exit 1: %s", name, line)
			}
		}
		if view := e2eShow(t, stores, name); view.Deleted == nil {
			t.Fatalf("show after a refused restore: %+v; want it still deleted", view)
		}
	})
}

// notFound is a store's words for a secret it does not hold, as show prints them: "not found",
// or AWS's ResourceNotFoundException.
var notFound = regexp.MustCompile(`(?i)not ?found`)

// TestSecretE2EShowOfASecretDeletedBehindTheBrokerIsNotFound: a secret the store holds is shown;
// then it is deleted for good through the store's own client, not the CLI, the store's own List no
// longer returns it, and secret show fails, saying it is not found (notFound).
func TestSecretE2EShowOfASecretDeletedBehindTheBrokerIsNotFound(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it changes the test process's signal handling (runSecretOn, through runChild and watchSignalsWhileChildRuns); it sets a package variable the package's other tests read (runningChildren, through runChild).
	onE2EStores(t, func(t *testing.T, store string) {
		rig, held, stores := e2eRig(t, store)
		t.Setenv("AGENT_SECRETS_URL", rig.URL)
		useRigSession(t, rig)
		if stdout, stderr, code := runE2E(t, stores, "show", "TEST_AUTO_SECRET"); code != 0 {
			t.Fatalf("show before the delete: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
		}
		held.remove("TEST_AUTO_SECRET")
		if held.listed("TEST_AUTO_SECRET") {
			t.Fatal("the store's own List still returns TEST_AUTO_SECRET after it was deleted for good")
		}
		t.Logf("TEST_AUTO_SECRET deleted for good behind the broker; the store's own List no longer returns it")
		stdout, stderr, code := runE2E(t, stores, "show", "TEST_AUTO_SECRET")
		if code != 1 || !notFound.MatchString(stderr) {
			t.Fatalf("show after the delete behind the broker: exit %d, stdout %q, stderr %q; want 1 saying not found", code, stdout, stderr)
		}
		for line := range strings.SplitSeq(stderr, "\n") {
			if notFound.MatchString(line) {
				t.Logf("secret show TEST_AUTO_SECRET after the delete behind the broker, exit 1: %s", line)
			}
		}
	})
}
