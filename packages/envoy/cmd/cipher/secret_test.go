// packages/envoy/cmd/cipher/secret_test.go
//
// The secret forms run in-process here, against a awstest.Local standing in for Secrets Manager,
// a awstest.STS answering one sign-in, and a fake broker answering GET /v1/settings and the reread.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/smithy-go"
	"golang.org/x/oauth2/google"
	"google.golang.org/grpc"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	awsstore "github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

func TestSecretInvalidUTF8WritesNothing(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	for _, terminal := range []bool{false, true} {
		for _, args := range [][]string{{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "agent"}, {"set", "HELD_KEY"}} {
			t.Run(fmt.Sprintf("%s/terminal=%t", args[0], terminal), func(t *testing.T) {
				onEachStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
					putSecret(t, store, policytest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
					if terminal {
						useTerminal(t, "private-\xff-value")
					} else {
						useStdin(t, "private-\xff-value\n")
					}
					out, errOut, code := runSecretOn(t, store.stores(), args...)
					if code != exitUsageError || !strings.Contains(errOut, "UTF-8") {
						t.Fatalf("exit=%d stderr=%q; want UTF-8 usage error", code, errOut)
					}
					if strings.Contains(out+errOut, "private-") {
						t.Fatal("refusal printed the value")
					}
					if store.value(t, "HELD_KEY") != "v1" {
						t.Fatal("set changed the stored value")
					}
					if store.has(t, "NEW_KEY") {
						t.Fatal("create wrote the invalid value")
					}
					// A store whose create makes the secret before the value (GCP's) discards the
					// empty secret and asks the broker to reread it; that reread carries no value.
					want := 0
					if args[0] == "create" && store.madeBeforeValue() {
						want = 1
					}
					if rereads, _ := broker.recorded(); len(rereads) != want {
						t.Fatalf("rereads = %v; want %d: the refused value reached the broker reread", rereads, want)
					}
				})
			})
		}
	}
}

func TestSecretDerivedOwnerMustBeAnEmailBeforeWriting(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	for _, session := range []string{"ada", "shared", "ada@example", "ada..name", "ada@example.com/extra"} {
		for _, form := range []string{"create", "retag"} {
			t.Run(form+"/"+session, func(t *testing.T) {
				local := awstest.NewLocal(awstest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
				startSecretBroker(t, servedBy(local))
				stores := newTestStores(t)
				awstest.Use(t, &stores.aws, local, testAccount, strings.TrimSuffix(adaSignIn, "ada@example.com")+session)
				useStdin(t, "value")
				args := []string{"retag", "HELD_KEY", "--owner", "me"}
				if form == "create" {
					args = []string{"create", "NEW_KEY", "--owner", "me", "--tier", "agent"}
				}
				_, errOut, code := runSecretOn(t, stores, args...)
				if code == 0 || !strings.Contains(errOut, "email") {
					t.Fatalf("exit=%d stderr=%q; want invalid email refusal", code, errOut)
				}
				if awsstore.TagMap(describe(t, local, "HELD_KEY").Tags)[policy.TagOwner] != "ada@example.com" {
					t.Fatal("retag wrote a malformed owner")
				}
				if _, err := local.DescribeSecret(context.Background(), &secretsmanager.DescribeSecretInput{SecretId: aws.String(policytest.ID("NEW_KEY"))}); err == nil {
					t.Fatal("create wrote a malformed owner")
				}
			})
		}
	}
}

func TestSecretWriteSignInAcceptsAWSPartitions(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	for _, partition := range []string{"aws", "aws-cn", "aws-us-gov", "aws-iso"} {
		t.Run(partition, func(t *testing.T) {
			local := awstest.NewLocal()
			startSecretBroker(t, servedBy(local))
			stores := newTestStores(t)
			awstest.Use(t, &stores.aws, local, testAccount, strings.Replace(adaSignIn, "arn:aws:", "arn:"+partition+":", 1))
			useStdin(t, "value")
			_, errOut, code := runSecretOn(t, stores, "create", "NEW_KEY", "--owner", "me", "--tier", "agent")
			if code != 0 {
				t.Fatalf("exit=%d stderr=%q", code, errOut)
			}
			if valueOf(t, local, "NEW_KEY") != "value" {
				t.Fatal("partition sign-in did not create the value")
			}
		})
	}
}

func TestSecretAStoppedPromptWritesNothingAndNamesTheRetry(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at secret_test.go:142); it signals the test process or changes its signal handling (var main.readHidden, main.readHiddenAtTerminal, (*promptTerminal).raise, a signal to this process (unix.Kill in (*promptTerminal).raise)); it sets a package variable the package's other tests read (readHidden set at secret_test.go:145).
	for _, args := range [][]string{
		{"create", "NEW_KEY", "--owner", "me", "--tier", "agent"},
		{"set", "HELD_KEY"},
	} {
		local := awstest.NewLocal(awstest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
		startSecretBroker(t, servedBy(local))
		stores := newTestStores(t)
		awstest.Use(t, &stores.aws, local, testAccount, adaSignIn)
		if args[0] == "set" {
			t.Setenv("AWS_PROFILE", "ada's work")
		}
		useTerminal(t)
		readHidden = func(_ int, _ time.Time, prompt func(), onDiscard func(error)) ([]byte, error) {
			prompt()
			onDiscard(errPromptStopped)
			return nil, errPromptStopped
		}
		out, errOut, code := runSecretOn(t, stores, args...)
		if code != exitUsageError || !strings.Contains(errOut, "Nothing was stored. Press Enter") ||
			!strings.Contains(errOut, "again and type the whole value") {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errOut)
		}
		retry := "agent-secrets secret create NEW_KEY --owner me --tier agent"
		if args[0] == "set" {
			retry = "AWS_PROFILE='ada'\\''s work' agent-secrets secret set HELD_KEY"
		}
		if !strings.Contains(errOut, retry) {
			t.Fatalf("retry command missing from %q", errOut)
		}
		if valueOf(t, local, "HELD_KEY") != "v1" {
			t.Fatal("stopped set changed the value")
		}
		if _, err := local.DescribeSecret(context.Background(), &secretsmanager.DescribeSecretInput{SecretId: aws.String(policytest.ID("NEW_KEY"))}); err == nil {
			t.Fatal("stopped create wrote a value")
		}
	}
}

// testAccount is the account policytest.KeyARN, and so every test secret, is in.
const testAccount = "111122223333"

// adaSignIn is ada@example.com's Identity Center sign-in in testAccount.
const adaSignIn = "arn:aws:sts::111122223333:assumed-role/AWSReservedSSO_User_abc123/ada@example.com"

// rereadReply is a reread's answer as a test's stand-in broker writes it: Reread's wire shape,
// each field the text the test gives it. Reread holds the reason and the type as
// redact.RemoteText, which marshals the rule's reading of them, so a stand-in that wrote a Reread
// would never write the text a test plants.
type rereadReply struct {
	Name   string `json:"name"`
	Served bool   `json:"served"`
	Reason string `json:"reason"`
	Type   string `json:"type"`
}

// secretBroker is a fake broker for the secret forms: GET /v1/settings answers settings, and each
// reread a session signs is answered by answer and recorded, in order, or refused with the status
// fail names when it is set, or with failSigned's status and code where only a signed reread is
// refused. A reread with no proof is answered 202 as the broker answers one, saying nothing of
// what it serves, and recorded apart (unsigned).
type secretBroker struct {
	mu          sync.Mutex
	rereads     []string
	answers     []rereadReply
	signers     []string
	unsigned    []string
	answer      func(name string) rereadReply
	fail        int
	failSigned  int
	signedCode  string
	signedError string
	// ended is every enrollment GET /v1/enrollments/self answers not live (endEnrollment).
	ended    map[string]bool
	settings Settings
}

// failRereads makes the broker refuse every reread from now on with status.
func (b *secretBroker) failRereads(status int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fail = status
}

// failSignedRereads makes the broker refuse every signed reread from now on with status and code,
// as a broker answers a proof it cannot check (503 DATABASE_UNAVAILABLE) or does not accept (401
// PROOF_INVALID), while it still takes a reread with no proof.
func (b *secretBroker) failSignedRereads(status int, code string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failSigned, b.signedCode, b.signedError = status, code, "the broker did not take this proof"
}

func (b *secretBroker) lapseSignedRereads() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failSigned, b.signedCode, b.signedError = http.StatusUnauthorized, "PROOF_INVALID", "proof invalid: not live"
}

// endEnrollment makes GET /v1/enrollments/self answer `PROOF_INVALID` "proof invalid: not live"
// from now on for a proof that names enrollmentID, as the broker answers once its lease lapsed.
func (b *secretBroker) endEnrollment(enrollmentID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ended == nil {
		b.ended = map[string]bool{}
	}
	b.ended[enrollmentID] = true
}

// startSecretBroker serves a secretBroker on AGENT_SECRETS_URL for the rest of t, answering
// GET /v1/settings with policytest's namespace in testAccount, as a broker of this release that
// reads the type tag. The forms find a session's key directory as their broker identity
// (AGENT_SECRETS_KEY_DIR, newKeyDir), so their rereads are signed and answered in full; a row
// about a form with no identity sets up the environment that has none (withNoBrokerIdentity).
func startSecretBroker(t *testing.T, answer func(name string) rereadReply) *secretBroker {
	t.Helper()
	return startSecretBrokerWith(t, awsTestSettings(), answer)
}

// awsTestSettings are an AWS broker's settings: policytest's namespace in testAccount, as a broker
// of this release that reads the type tag answers them.
func awsTestSettings() Settings {
	return Settings{SecretsPrefix: policytest.Prefix, SecretTypeTag: true, Fields: map[string]string{"kms_key_arn": awstest.KeyARN, "aws_account_id": testAccount, "aws_region": "us-east-1"}}
}

// readNoTypeTag makes the broker answer GET /v1/settings from now on as a broker from before the
// type tag does: with no secret_type_tag, which such a broker never sends.
func (b *secretBroker) readNoTypeTag() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settings.SecretTypeTag = false
}

// startSecretBrokerWith is startSecretBroker with settings of the caller's choosing, so a test for
// another store (e.g. GCP) can reuse the same fake broker.
func startSecretBrokerWith(t *testing.T, settings Settings, answer func(name string) rereadReply) *secretBroker {
	t.Helper()
	b := &secretBroker{answer: answer, settings: settings}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/settings":
			b.mu.Lock()
			settings := b.settings
			b.mu.Unlock()
			writeJSON(w, settings)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/enrollments/self":
			eid := proofEID(r)
			b.mu.Lock()
			ended := b.ended[eid]
			b.mu.Unlock()
			if ended {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				writeJSON(w, map[string]string{"code": "PROOF_INVALID", "error": "proof invalid: not live"})
				return
			}
			writeJSON(w, map[string]any{"enrollment_id": eid, "kind": "session", "lease_expires_at": time.Now().Add(time.Hour), "grants": []any{}})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/secrets/") && strings.HasSuffix(r.URL.Path, "/reread"):
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/secrets/"), "/reread")
			b.mu.Lock()
			fail, failSigned, signedCode, signedError, answer := b.fail, b.failSigned, b.signedCode, b.signedError, b.answer
			b.mu.Unlock()
			if fail != 0 {
				w.WriteHeader(fail)
				writeJSON(w, map[string]string{"code": "RATE_LIMITED", "error": "too many secret rereads; try again later"})
				return
			}
			if r.Header.Get("Proof") == "" {
				b.mu.Lock()
				b.unsigned = append(b.unsigned, name)
				b.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				writeJSON(w, map[string]any{"accepted": true, "reason": api.RereadAcceptedReason})
				return
			}
			if failSigned != 0 {
				w.WriteHeader(failSigned)
				writeJSON(w, map[string]string{"code": signedCode, "error": signedError})
				return
			}
			reread := answer(name)
			b.mu.Lock()
			b.rereads = append(b.rereads, name)
			b.answers = append(b.answers, reread)
			b.signers = append(b.signers, proofEID(r))
			b.mu.Unlock()
			writeJSON(w, reread)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AGENT_SECRETS_URL", srv.URL)
	t.Setenv("AGENT_SECRETS_KEY_DIR", newKeyDir(t))
	return b
}

// rereadSigners is the enrollment each signed reread's proof named, in order.
func (b *secretBroker) rereadSigners() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.signers...)
}

// rereadUnsigned is every reread the broker took with no proof, in order.
func (b *secretBroker) rereadUnsigned() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.unsigned...)
}

// withNoBrokerIdentity gives the rest of t a process with no broker identity at all: no key
// directory, no sign-in, no helper and no machine, in a home, state and runtime directory of its
// own (isolateChain), with the broker the secret forms already point at kept.
func withNoBrokerIdentity(t *testing.T) {
	t.Helper()
	broker := os.Getenv("AGENT_SECRETS_URL")
	isolateChain(t)
	t.Setenv("AGENT_SECRETS_URL", broker)
	t.Setenv("AGENT_SECRETS_KEY_DIR", t.TempDir())
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", "")
}

// recorded is every reread the broker answered, and its answers, in order.
func (b *secretBroker) recorded() ([]string, []rereadReply) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.rereads...), append([]rereadReply(nil), b.answers...)
}

// servedBy answers a reread as the broker would from what sm holds: absent for a secret it does
// not hold or one scheduled for deletion, no-current-value for one with no AWSCURRENT version, and
// otherwise what its tags answer (servedAs).
func servedBy(sm awsstore.WriterAPI) func(name string) rereadReply {
	return func(name string) rereadReply {
		out, err := sm.DescribeSecret(context.Background(), &secretsmanager.DescribeSecretInput{SecretId: aws.String(policytest.ID(name))})
		switch {
		case err != nil || out.DeletedDate != nil:
			return rereadReply{Name: name, Reason: policy.ReasonAbsent}
		case !awsstore.HasCurrentVersion(out.VersionIdsToStages):
			return rereadReply{Name: name, Reason: policy.ReasonNoCurrentValue}
		}
		return servedAs(name, awsstore.TagMap(out.Tags))
	}
}

// servedAs is the reread the broker answers for a secret it holds with a current value and tags:
// refused as its loader refuses a type that needs GitHub owners and has none or unreadable ones
// (github-owners-missing, github-owners-malformed: a race between two retags can leave such a
// pair), and served otherwise, as the type the tags name. It is the one statement of that answer
// for the AWS fake (servedBy) and the GCP one (gcpServedBy).
func servedAs(name string, tags map[string]string) rereadReply {
	secretType := policy.TypeFromTags(tags)
	if _, err := policy.GitHubOwnersFor(secretType, tags[policy.TagGitHubOwners]); errors.Is(err, policy.ErrGitHubOwnersMissing) {
		return rereadReply{Name: name, Reason: policy.ReasonGitHubOwnersMissing}
	} else if err != nil {
		return rereadReply{Name: name, Reason: policy.ReasonGitHubOwnersMalformed}
	}
	return rereadReply{Name: name, Served: true, Type: secretType}
}

// useStdin makes value the secret forms' standard input for the rest of t.
func useStdin(t *testing.T, value string) {
	t.Helper()
	restore := secretStdin
	secretStdin = strings.NewReader(value)
	t.Cleanup(func() { secretStdin = restore })
}

// runSecret runs `agent-secrets secret <args>` in-process with no fake armed: each store it can
// open has options that fail t on first use (newTestStores), so a form that opens one fails the
// test instead of reaching a real cloud. A test whose form opens a store runs it with runSecretOn.
func runSecret(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	return runSecretIn(newTestStores(t).env(), args...)
}

// runSecretOn runs `agent-secrets secret <args>` in-process with the fakes stores holds.
func runSecretOn(t *testing.T, stores *testStores, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	return runSecretIn(stores.env(), args...)
}

// runSecretIn runs `agent-secrets secret <args>` in-process with opts.
func runSecretIn(opts secretstore.WriterOptions, args ...string) (stdout, stderr string, code int) {
	var out, errOut bytes.Buffer
	code = runSecretForms(opts, args, &out, &errOut)
	return out.String(), errOut.String(), code
}

// TestSecretFormsRefuseProfileFlag: --profile is gone from every secret form, on both backends.
// A form given it is a usage error, before any broker call, naming the environment variables that
// choose a credential instead - never a flag.
func TestSecretFormsRefuseProfileFlag(t *testing.T) {
	t.Parallel()
	// No broker and no store are set up: the refusal comes before a form opens either, so it is
	// the same whichever backend the broker would have named.
	for _, form := range [][]string{
		{"list"}, {"show", "X"}, {"create", "X", "--owner", "shared", "--tier", "agent"},
		{"set", "X"}, {"retag", "X", "--tier", "human"}, {"delete", "X"}, {"restore", "X"},
	} {
		for _, flag := range [][]string{{"--profile", "p"}, {"--profile=p"}} {
			args := append(append([]string{}, form...), flag...)
			t.Run(form[0]+" "+flag[0], func(t *testing.T) {
				_, stderr, code := runSecret(t, args...)
				if code != exitUsageError {
					t.Fatalf("exit %d, stderr %q; want %d", code, stderr, exitUsageError)
				}
				for _, said := range []string{"--profile is not a flag", "AWS_PROFILE", "CLOUDSDK_ACTIVE_CONFIG_NAME"} {
					if !strings.Contains(stderr, said) {
						t.Fatalf("stderr %q does not name %q", stderr, said)
					}
				}
			})
		}
	}
}

// afterUsing is stderr less its first line, which must be the one line form prints, before its
// first store call, naming the credential it signs in with (openSession); it fails t when that
// line is not there.
func afterUsing(t *testing.T, stderr, form string) string {
	t.Helper()
	first, rest, _ := strings.Cut(stderr, "\n")
	if !strings.HasPrefix(first, "agent-secrets "+form+": using ") {
		t.Fatalf("stderr %q does not start with the line naming the credential %s uses", stderr, form)
	}
	return rest
}

// describe is what local holds for the secret a session asks for as name.
func describe(t *testing.T, local *awstest.Local, name string) *secretsmanager.DescribeSecretOutput {
	t.Helper()
	out, err := local.DescribeSecret(context.Background(), &secretsmanager.DescribeSecretInput{SecretId: aws.String(policytest.ID(name))})
	if err != nil {
		t.Fatalf("describe %s: %v", name, err)
	}
	return out
}

// valueOf is local's current value of the secret a session asks for as name.
func valueOf(t *testing.T, local *awstest.Local, name string) string {
	t.Helper()
	out, err := local.GetSecretValue(context.Background(), &secretsmanager.GetSecretValueInput{SecretId: aws.String(policytest.ID(name))})
	if err != nil {
		t.Fatalf("value of %s: %v", name, err)
	}
	return aws.ToString(out.SecretString)
}

// refusingCreates is a awstest.Local whose CreateSecret IAM refuses, as it refuses a sign-in no
// policy grants secretsmanager:CreateSecret.
type refusingCreates struct{ *awstest.Local }

func (refusingCreates) CreateSecret(context.Context, *secretsmanager.CreateSecretInput, ...func(*secretsmanager.Options)) (*secretsmanager.CreateSecretOutput, error) {
	return nil, &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "User: " + adaSignIn + " is not authorized to perform: secretsmanager:CreateSecret"}
}

// TestAWSRefusalNamesTheSourceAndTheChoice: the using line, a store refusal and the account
// refusal on AWS name the source the AWS SDK takes the sign-in from, in its own order (keys in the
// environment, then a web identity token file, then AWS_PROFILE, then AWS_DEFAULT_PROFILE, then
// the rest of its chain), its ARN, and the variable that chooses another: one that a source higher
// in that order outranks is never named as the one that chose. Where the profile a variable names
// holds no credential of its own, the SDK signs in with a container's credentials endpoint or the
// instance's role, and the sources it resolved say so (aws.CredentialProviderSource), so the line
// names that too. A command it prints for running again carries the profile variable only where
// that profile was chosen.
func TestAWSRefusalNamesTheSourceAndTheChoice(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at secret_test.go:544); it signals the test process or changes its signal handling (var main.readHidden, main.readHiddenAtTerminal, (*promptTerminal).raise, a signal to this process (unix.Kill in (*promptTerminal).raise)); it sets a package variable the package's other tests read (readHidden set at secret_test.go:565).
	const tokenFile = "/var/run/secrets/eks.amazonaws.com/serviceaccount/token"
	const endpoint = "http://127.0.0.1:9/credentials"
	for _, row := range []struct {
		name            string
		env             map[string]string
		sources         []aws.CredentialSource
		source, another string
		prefix          string
	}{
		{"AWS_PROFILE", map[string]string{"AWS_PROFILE": "work"}, nil,
			"the AWS profile work (AWS_PROFILE)", "choose another with AWS_PROFILE", "AWS_PROFILE=work "},
		{"AWS_DEFAULT_PROFILE", map[string]string{"AWS_DEFAULT_PROFILE": "work"}, nil,
			"the AWS profile work (AWS_DEFAULT_PROFILE)", "choose another with AWS_PROFILE, which outranks AWS_DEFAULT_PROFILE", "AWS_DEFAULT_PROFILE=work "},
		{"AWS_PROFILE over AWS_DEFAULT_PROFILE", map[string]string{"AWS_PROFILE": "work", "AWS_DEFAULT_PROFILE": "other"}, nil,
			"the AWS profile work (AWS_PROFILE)", "choose another with AWS_PROFILE", "AWS_PROFILE=work "},
		{"neither", nil, nil,
			"the AWS SDK's default credential chain", "choose another with AWS_PROFILE", ""},
		{"keys outrank AWS_PROFILE", map[string]string{"AWS_ACCESS_KEY_ID": "AKIAEXAMPLE", "AWS_SECRET_ACCESS_KEY": "not-a-secret", "AWS_PROFILE": "admin"}, nil,
			"the access keys in AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, which outrank AWS_PROFILE",
			"choose another by unsetting AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, which outrank AWS_PROFILE, or by exporting other keys", ""},
		{"keys alone, by their older names", map[string]string{"AWS_ACCESS_KEY": "AKIAEXAMPLE", "AWS_SECRET_KEY": "not-a-secret"}, nil,
			"the access keys in AWS_ACCESS_KEY and AWS_SECRET_KEY",
			"choose another by unsetting AWS_ACCESS_KEY and AWS_SECRET_KEY, which outrank AWS_PROFILE, or by exporting other keys", ""},
		{"half a key pair is no source", map[string]string{"AWS_ACCESS_KEY_ID": "AKIAEXAMPLE", "AWS_PROFILE": "work"}, nil,
			"the AWS profile work (AWS_PROFILE)", "choose another with AWS_PROFILE", "AWS_PROFILE=work "},
		{"web identity outranks AWS_PROFILE", map[string]string{"AWS_WEB_IDENTITY_TOKEN_FILE": tokenFile, "AWS_ROLE_ARN": "arn:aws:iam::111122223333:role/agent", "AWS_PROFILE": "admin"}, nil,
			"the web identity token file AWS_WEB_IDENTITY_TOKEN_FILE names, which outranks AWS_PROFILE",
			"choose another by unsetting AWS_WEB_IDENTITY_TOKEN_FILE, which outranks AWS_PROFILE, or by naming another token file and role in it and AWS_ROLE_ARN",
			"AWS_WEB_IDENTITY_TOKEN_FILE=" + tokenFile + " AWS_ROLE_ARN=arn:aws:iam::111122223333:role/agent "},
		{"keys outrank web identity", map[string]string{"AWS_ACCESS_KEY_ID": "AKIAEXAMPLE", "AWS_SECRET_ACCESS_KEY": "not-a-secret", "AWS_WEB_IDENTITY_TOKEN_FILE": tokenFile}, nil,
			"the access keys in AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY",
			"choose another by unsetting AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, which outrank AWS_PROFILE, or by exporting other keys", ""},
		{"a profile that holds its own keys", map[string]string{"AWS_PROFILE": "work"}, []aws.CredentialSource{aws.CredentialSourceProfile},
			"the AWS profile work (AWS_PROFILE)", "choose another with AWS_PROFILE", "AWS_PROFILE=work "},
		{"a profile that holds an SSO sign-in", map[string]string{"AWS_PROFILE": "work"}, []aws.CredentialSource{aws.CredentialSourceSSO, aws.CredentialSourceProfileSSO},
			"the AWS profile work (AWS_PROFILE)", "choose another with AWS_PROFILE", "AWS_PROFILE=work "},
		{"a profile that names the instance as its credential source", map[string]string{"AWS_PROFILE": "work"}, []aws.CredentialSource{aws.CredentialSourceProfileNamedProvider, aws.CredentialSourceIMDS},
			"the AWS profile work (AWS_PROFILE)", "choose another with AWS_PROFILE", "AWS_PROFILE=work "},
		{"a profile with no credential, then a container endpoint", map[string]string{"AWS_PROFILE": "work", "AWS_CONTAINER_CREDENTIALS_FULL_URI": endpoint}, []aws.CredentialSource{aws.CredentialSourceHTTP},
			"the AWS profile work (AWS_PROFILE), which holds no credential, so the container credentials endpoint AWS_CONTAINER_CREDENTIALS_FULL_URI names signed in",
			"choose another with AWS_PROFILE, naming a profile that holds a credential", "AWS_PROFILE=work "},
		{"AWS_DEFAULT_PROFILE with no credential, then the instance role", map[string]string{"AWS_DEFAULT_PROFILE": "work"}, []aws.CredentialSource{aws.CredentialSourceIMDS},
			"the AWS profile work (AWS_DEFAULT_PROFILE), which holds no credential, so this machine's instance role signed in",
			"choose another with AWS_PROFILE, which outranks AWS_DEFAULT_PROFILE, naming a profile that holds a credential", "AWS_DEFAULT_PROFILE=work "},
	} {
		t.Run(row.name, func(t *testing.T) {
			local := awstest.NewLocal(awstest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
			startSecretBroker(t, servedBy(local))
			stores := newTestStores(t)
			awstest.Use(t, &stores.aws, refusingCreates{local}, testAccount, adaSignIn)
			awstest.UseSources(&stores.aws, row.sources)
			for name, value := range row.env {
				t.Setenv(name, value)
			}
			useStdin(t, "value")
			_, stderr, code := runSecretOn(t, stores, "create", "NEW_TEST", "--owner", "shared", "--tier", "agent")
			if code != 1 || !strings.Contains(stderr, "AccessDeniedException") {
				t.Fatalf("exit %d, stderr %q; want 1 with the store's AccessDeniedException", code, stderr)
			}
			for _, said := range []string{
				"agent-secrets secret create: using " + row.source + ": " + adaSignIn + "\n",
				"the store refused " + row.source + ": " + adaSignIn + "; " + row.another,
			} {
				if !strings.Contains(stderr, said) {
					t.Fatalf("stderr %q does not say %q", stderr, said)
				}
			}
			if strings.Contains(stderr, "not-a-secret") {
				t.Fatalf("stderr %q quotes a secret access key", stderr)
			}

			// The pipe command a prompt that cannot run names signs in as this one did.
			useTerminal(t)
			readHidden = func(int, time.Time, func(), func(error)) ([]byte, error) { return nil, errNoValuePrompt }
			_, stderr, code = runSecretOn(t, stores, "set", "HELD_KEY")
			if want := "pipe the value in: " + row.prefix + "agent-secrets secret set HELD_KEY < FILE"; code != exitUsageError || !strings.Contains(stderr, want) {
				t.Fatalf("set: exit %d, stderr %q; want %d naming %q", code, stderr, exitUsageError, want)
			}

			// A sign-in in another account is refused, and the refusal says how to choose another.
			inner := stores.aws.Clients
			stores.aws.Clients = func(ctx context.Context, region string) (awsstore.WriterAPI, awsstore.STSAPI, []aws.CredentialSource, error) {
				sm, _, sources, err := inner(ctx, region)
				return sm, awstest.STS{Account: "999999999999", ARN: "arn:aws:sts::999999999999:assumed-role/AWSReservedSSO_User_abc123/ada@example.com"}, sources, err
			}
			_, stderr, code = runSecretOn(t, stores, "list")
			if want := "sign in to account " + testAccount + "; " + row.another; code != 1 || !strings.Contains(stderr, want) {
				t.Fatalf("list in another account: exit %d, stderr %q; want 1 naming %q", code, stderr, want)
			}
		})
	}
}

// TestEverySecretFormNamesTheSourceItUses: every secret form, on each store, prints exactly one
// line naming the credential it signs in to the store with, and prints it before its first call of
// the store.
func TestEverySecretFormNamesTheSourceItUses(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling ((*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		store.put(t, "HELD_TEST", map[string]string{policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierAgent}, "v1")
		for _, form := range []struct {
			stdin string
			args  []string
		}{
			{"", []string{"list"}},
			{"", []string{"show", "HELD_TEST"}},
			{"first", []string{"create", "NEW_TEST", "--owner", "shared", "--tier", "agent"}},
			{"second", []string{"set", "HELD_TEST"}},
			{"", []string{"retag", "HELD_TEST", "--tier", "human"}},
			{"", []string{"delete", "HELD_TEST"}},
			{"", []string{"restore", "HELD_TEST"}},
		} {
			t.Run(form.args[0], func(t *testing.T) {
				useStdin(t, form.stdin)
				// A store with no restore call refuses `restore` instead of running it, naming
				// secretstore.ErrNoRestore, and still prints its one "using" line.
				noRestore := form.args[0] == "restore" && !store.restores()
				want := 0
				if noRestore {
					want = 1
				}
				prefix := "agent-secrets secret " + form.args[0] + ": using "
				stderr := &usingWatch{prefix: prefix, calls: store.calls, callsBefore: -1}
				started := store.calls()
				if code := runSecretForms(store.stores().env(), form.args, io.Discard, stderr); code != want {
					t.Fatalf("exit %d, stderr %q; want %d", code, stderr.String(), want)
				}
				if noRestore && !strings.Contains(stderr.String(), secretstore.ErrNoRestore.Error()) {
					t.Fatalf("stderr %q; want the restore refused: %s", stderr.String(), secretstore.ErrNoRestore)
				}
				var using int
				for _, line := range strings.Split(stderr.String(), "\n") {
					if strings.HasPrefix(line, prefix) {
						using++
					}
				}
				if using != 1 {
					t.Fatalf("stderr %q holds %d lines starting %q, want exactly one", stderr.String(), using, prefix)
				}
				// A refused restore makes no store call at all: the store has none to make.
				if made := store.calls() - started; stderr.callsBefore != started || made == 0 && !noRestore {
					t.Fatalf("the form made %d store calls before the line naming its credential and %d in all; want none before it, and at least one", stderr.callsBefore-started, made)
				}
			})
		}
	})
}

// usingWatch is a form's standard error: it keeps what the form writes and, when the form writes
// the line that starts with prefix, how many store calls (calls) had been made by then, in
// callsBefore, which is -1 until then.
type usingWatch struct {
	mu          sync.Mutex
	buf         bytes.Buffer
	prefix      string
	calls       func() int
	callsBefore int
}

func (w *usingWatch) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.callsBefore < 0 && bytes.Contains(p, []byte(w.prefix)) {
		w.callsBefore = w.calls()
	}
	return w.buf.Write(p)
}

func (w *usingWatch) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// The secret forms refuse settings whose aws_account_id or aws_region disagrees with the account and
// region in kms_key_arn, before any AWS call: the account the sign-in is checked against is the key
// ARN's, not a field a spoofed or plain-http broker could set on its own.
func TestSecretRefusesSettingsInconsistentWithKeyARN(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at secret_test.go:685); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	calledAWS := false
	stores := newTestStores(t)
	stores.aws.Clients = func(context.Context, string) (awsstore.WriterAPI, awsstore.STSAPI, []aws.CredentialSource, error) {
		calledAWS = true
		return nil, nil, nil, fmt.Errorf("the AWS clients must not load")
	}
	region, account := awsstore.KeyARNParts(awstest.KeyARN)
	for _, tc := range []struct {
		name     string
		settings Settings
		want     string
	}{
		{"account differs", Settings{SecretsPrefix: policytest.Prefix, Fields: map[string]string{"kms_key_arn": awstest.KeyARN, "aws_account_id": "999999999999", "aws_region": region}}, "999999999999"},
		{"region differs", Settings{SecretsPrefix: policytest.Prefix, Fields: map[string]string{"kms_key_arn": awstest.KeyARN, "aws_account_id": account, "aws_region": "eu-west-1"}}, "eu-west-1"},
		{"invalid key ARN", Settings{SecretsPrefix: policytest.Prefix, Fields: map[string]string{"kms_key_arn": "not-an-arn", "aws_account_id": account, "aws_region": region}}, "invalid KMS key ARN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/settings" {
					writeJSON(w, tc.settings)
					return
				}
				http.NotFound(w, r)
			}))
			t.Cleanup(srv.Close)
			t.Setenv("AGENT_SECRETS_URL", srv.URL)
			_, errOut, code := runSecretOn(t, stores, "list")
			if code != 1 || !strings.Contains(errOut, tc.want) {
				t.Fatalf("exit=%d stderr=%q; want a failure naming %q", code, errOut, tc.want)
			}
		})
	}
	if calledAWS {
		t.Fatal("the settings refusal must happen before any AWS call")
	}
}

// The secret forms refuse a non-https broker URL unless its host is loopback: the forms trust the
// broker's settings, so a plain-http broker on the network is refused before any call.
func TestSecretRefusesNonLoopbackHTTPBrokerURL(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at secret_test.go:702); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	stores, opened := storeOpens(t)
	t.Setenv("AGENT_SECRETS_URL", "http://example.internal")
	for _, form := range [][]string{{"list"}, {"show", "KEY"}, {"create", "KEY", "--owner", "ada@example.com", "--tier", "agent"}, {"set", "KEY"}, {"retag", "KEY", "--owner", "ada@example.com"}, {"delete", "KEY"}, {"restore", "KEY"}} {
		_, errOut, code := runSecretOn(t, stores, form...)
		if code != exitUsageError || !strings.Contains(errOut, "must be https") || !strings.Contains(errOut, "loopback") {
			t.Fatalf("%v: exit=%d stderr=%q; want a usage error naming the https/loopback rule", form, code, errOut)
		}
	}
	if n := opened(); n != 0 {
		t.Fatalf("the URL refusal opened %d store clients; it must come before any store is opened", n)
	}
}

// storeOpens are store options a form runs with (runSecretOn) and a count of each store client a
// form run with them opens on any store the registry holds: an AWS client loaded, a Secret Manager
// client dialled, a memory store opened. None of them reaches a store: the AWS and GCP opens fail,
// and Google's sign-in is a lent token.
func storeOpens(t *testing.T) (*testStores, func() int) {
	t.Helper()
	var opened atomic.Int32
	stores := newTestStores(t)
	stores.aws.Clients = func(context.Context, string) (awsstore.WriterAPI, awsstore.STSAPI, []aws.CredentialSource, error) {
		opened.Add(1)
		return nil, nil, nil, fmt.Errorf("the AWS clients must not load")
	}
	stores.gcp.ClientDial = func(context.Context, *google.Credentials, grpc.UnaryClientInterceptor) (*secretmanager.Client, error) {
		opened.Add(1)
		return nil, fmt.Errorf("the Secret Manager client must not be dialled")
	}
	gcptest.UseLentAccessToken(t, &stores.gcp, "lent-store-opens-token", "ada@example.com")
	stores.memory.Opened = func(*memory.Writer) { opened.Add(1) }
	return stores, func() int { return int(opened.Load()) }
}

// http on a loopback host is accepted: dev-broker.sh serves the broker there.
func TestSecretAcceptsLoopbackHTTPBrokerURL(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		putSecret(t, store, policytest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
		_, errOut, code := runSecretOn(t, store.stores(), "show", "HELD_KEY")
		if code != 0 {
			t.Fatalf("exit=%d stderr=%q; want a loopback http broker accepted", code, errOut)
		}
		if strings.Contains(errOut, "must be https") {
			t.Fatalf("loopback http was refused: %q", errOut)
		}
	})
}

// TestSecretCreateResolvesOwnerMeFromTheSessionName: --owner me is the sign-in's session name, the
// person's email, lowercased; the secret is created on the broker's key with the value read from
// standard input less its trailing line ending (the shape rule,
// TestTheValueReaderRemovesATrailingLineEndingBeforeItStores), and the broker is asked to serve it.
func TestSecretCreateResolvesOwnerMeFromTheSessionName(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	local := awstest.NewLocal()
	broker := startSecretBroker(t, servedBy(local))
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, local, testAccount, "arn:aws:sts::111122223333:assumed-role/AWSReservedSSO_User_abc123/Ada@Example.com")
	useStdin(t, "v1\n")
	stdout, stderr, code := runSecretOn(t, stores, "create", "NEW_KEY", "--owner", "me", "--tier", "agent")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
	}
	got := describe(t, local, "NEW_KEY")
	if tags := awsstore.TagMap(got.Tags); tags[policy.TagOwner] != "ada@example.com" || tags[policy.TagTier] != policy.TierAgent {
		t.Fatalf("tags = %v, want owner ada@example.com and tier agent", tags)
	}
	if aws.ToString(got.KmsKeyId) != awstest.KeyARN {
		t.Fatalf("key = %q, want the broker's %q", aws.ToString(got.KmsKeyId), awstest.KeyARN)
	}
	if v := valueOf(t, local, "NEW_KEY"); v != "v1" {
		t.Fatalf("value = %q, want %q", v, "v1")
	}
	if rereads, _ := broker.recorded(); len(rereads) != 1 || rereads[0] != "NEW_KEY" {
		t.Fatalf("rereads = %v, want one of NEW_KEY", rereads)
	}
	if !strings.Contains(stdout, "broker: serving NEW_KEY") {
		t.Fatalf("stdout %q must say the broker serves NEW_KEY", stdout)
	}
}

// TestSecretCreateRefusesAnotherAccount: a person's own sign-in in an account other than the
// broker's is refused before anything is written, naming both accounts.
func TestSecretCreateRefusesAnotherAccount(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	local := awstest.NewLocal()
	broker := startSecretBroker(t, servedBy(local))
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, local, "999999999999", "arn:aws:sts::999999999999:assumed-role/AWSReservedSSO_User_abc123/ada@example.com")
	useStdin(t, "v1")
	_, stderr, code := runSecretOn(t, stores, "create", "NEW_KEY", "--owner", "me", "--tier", "agent")
	if code != 1 {
		t.Fatalf("exit %d, stderr %q; want 1", code, stderr)
	}
	for _, want := range []string{"in account 999999999999", "account " + testAccount} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr %q must name %q", stderr, want)
		}
	}
	if _, err := local.DescribeSecret(context.Background(), &secretsmanager.DescribeSecretInput{SecretId: aws.String(policytest.ID("NEW_KEY"))}); err == nil {
		t.Fatal("NEW_KEY was created under a sign-in in another account")
	}
	if rereads, _ := broker.recorded(); len(rereads) != 0 {
		t.Fatalf("rereads = %v, want none", rereads)
	}
}

// TestSecretFormsRefuseBadUsageWithExitTwo: a missing or malformed argument, or an empty value, is a
// usage error that writes nothing.
func TestSecretFormsRefuseBadUsageWithExitTwo(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	for _, tc := range []struct {
		name, stdin, want string
		args              []string
	}{
		{"empty value", "", "standard input, which was empty", []string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "agent"}},
		{"a newline alone", "\n", "standard input, which was empty", []string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "agent"}},
		{"malformed name", "v1", "not an agent secret name", []string{"create", "new-key", "--owner", "ada@example.com", "--tier", "agent"}},
		{"no name", "v1", "exactly one secret NAME", []string{"create", "--owner", "ada@example.com", "--tier", "agent"}},
		{"no tier", "v1", "--tier", []string{"create", "NEW_KEY", "--owner", "ada@example.com"}},
		{"an owner that is neither", "v1", "--owner", []string{"create", "NEW_KEY", "--owner", "bob@example", "--tier", "agent"}},
		{"a tier that is neither", "v1", "--tier", []string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "robot"}},
		{"no form", "", "a form is required", nil},
		{"an unknown form", "", "unknown form", []string{"rename"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
				useStdin(t, tc.stdin)
				_, stderr, code := runSecretOn(t, store.stores(), tc.args...)
				if code != exitUsageError || !strings.Contains(stderr, tc.want) {
					t.Fatalf("exit %d, stderr %q; want %d naming %q", code, stderr, exitUsageError, tc.want)
				}
				if store.has(t, "NEW_KEY") {
					t.Fatal("a usage error wrote NEW_KEY")
				}
			})
		})
	}
}

// TestTheValueReaderRemovesATrailingLineEndingBeforeItStores: the value a write pipes in is
// stored as the broker's own line-ending rule reads it (policy.TrimLineEnding), so a value
// stored through this client and a value stored by any other writer are spent alike: a one-line
// credential loses its whole trailing run of carriage returns and line feeds, however many and
// in whichever order, rather than keeping a carriage return an editor or a shell left behind.
// Where the rule changes nothing — a value that holds a line ending inside it — one final line
// feed goes, which is what this reader has always removed. A value that is only line endings is
// not emptied by the rule, so it keeps every line feed but the last, and a single one of them is
// refused as an empty value.
func TestTheValueReaderRemovesATrailingLineEndingBeforeItStores(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	const pem = "-----BEGIN KEY-----\nabc\n-----END KEY-----\n"
	for _, tc := range []struct {
		name, piped, stored, refusal string
	}{
		{name: "token-and-a-line-feed", piped: "tok\n", stored: "tok"},
		{name: "token-and-a-carriage-return-and-a-line-feed", piped: "tok\r\n", stored: "tok"},
		{name: "token-and-a-carriage-return", piped: "tok\r", stored: "tok"},
		{name: "token-and-two-line-feeds", piped: "tok\n\n", stored: "tok"},
		{name: "a-pem-document", piped: pem, stored: "-----BEGIN KEY-----\nabc\n-----END KEY-----"},
		{name: "one-line-feed-alone", piped: "\n", refusal: "standard input, which was empty"},
		{name: "two-line-feeds", piped: "\n\n", stored: "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
				useStdin(t, tc.piped)
				_, stderr, code := runSecretOn(t, store.stores(), "create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "agent")
				if tc.refusal != "" {
					if code != exitUsageError || !strings.Contains(stderr, tc.refusal) {
						t.Fatalf("exit %d, stderr %q; want %d naming %q", code, stderr, exitUsageError, tc.refusal)
					}
					if store.has(t, "NEW_KEY") {
						t.Fatal("a refused value wrote NEW_KEY")
					}
					return
				}
				if code != 0 {
					t.Fatalf("create: exit %d, stderr %q", code, stderr)
				}
				if v := store.value(t, "NEW_KEY"); v != tc.stored {
					t.Fatalf("stored %q, want %q", v, tc.stored)
				}
			})
		})
	}
}

// TestSecretCreateAndRetagRefuseShape: `--shape` is a flag of no form of this CLI. A create that
// names it is refused by the flag reader itself, exiting 2 with the reader's refusal of an
// argument that is no flag, before the store is called and before standard input is read — the
// value is never asked for, so a writer who typed the old flag loses nothing — and a retag that
// names it is refused the same way, leaving the secret's tags as they were.
func TestSecretCreateAndRetagRefuseShape(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.countingStdin, secretStdin set at secret_test.go:931).
	onEachStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
		store.put(t, "API_KEY", awstest.Secret("API_KEY", "ada@example.com", policy.TierAgent, "").Tags, "v1")
		before := store.tags(t, "API_KEY")
		read := countingStdin(t, "value-never-read")

		for _, args := range [][]string{
			{"create", "NEW_KEY", "--owner", "shared", "--tier", "agent", "--shape", "token"},
			{"retag", "API_KEY", "--shape", "none"},
		} {
			_, stderr, code := runSecretOn(t, store.stores(), args...)
			if code != exitUsageError || !strings.Contains(stderr, "an argument that is not a flag of this form (not printed)") {
				t.Fatalf("%v: exit %d stderr %q; want %d naming the flag the reader does not define", args, code, stderr, exitUsageError)
			}
		}
		if store.has(t, "NEW_KEY") {
			t.Fatal("the refused create made NEW_KEY")
		}
		if got := store.tags(t, "API_KEY"); !maps.Equal(got, before) {
			t.Fatalf("tags after the refused retag = %v, were %v", got, before)
		}
		if n := read(); n != 0 {
			t.Fatalf("the refused create read %d bytes of standard input; want none", n)
		}
		if rereads, _ := broker.recorded(); len(rereads) != 0 {
			t.Fatalf("rereads = %v after two refused forms; want none", rereads)
		}
	})
}

// countingStdin makes value the secret forms' standard input for the rest of t and answers how
// many of its bytes were read, so a test can say that a form never asked for the value.
func countingStdin(t *testing.T, value string) func() int {
	t.Helper()
	counted := &countingReader{r: strings.NewReader(value)}
	restore := secretStdin
	secretStdin = counted
	t.Cleanup(func() { secretStdin = restore })
	return func() int { return counted.read }
}

// countingReader is a reader that counts the bytes read from it.
type countingReader struct {
	r    io.Reader
	read int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += n
	return n, err
}

// TestSecretSetReadsTheSecretsOwnType: a set names no tag, so it reads the type the secret
// already carries and checks the value as that type's minter reads it. A value that minter
// refuses is refused in its words, and nothing is written; one it reads is stored, less its
// trailing line ending.
func TestSecretSetReadsTheSecretsOwnType(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	notALogin := appValue(t, map[string]string{"type": "service_account"})
	says := mintRefusal(t, policy.TypeGoogleLogin, notALogin)
	onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		store.put(t, "LOGIN_KEY", awstest.TypeSecret("LOGIN_KEY", "ada@example.com", policy.TierAgent, policy.TypeGoogleLogin, "").Tags, "old")
		useStdin(t, notALogin+"\n")
		_, stderr, code := runSecretOn(t, store.stores(), "set", "LOGIN_KEY")
		if code != exitUsageError || !strings.Contains(stderr, says) {
			t.Fatalf("set of a value the type's minter refuses: exit %d stderr %q; want %d naming %q", code, stderr, exitUsageError, says)
		}
		if got := store.value(t, "LOGIN_KEY"); got != "old" {
			t.Fatalf("the refused set stored %q; want the value the secret held", got)
		}
		login := policytest.TypeValue(policy.TypeGoogleLogin)
		useStdin(t, login+"\n")
		if _, stderr, code := runSecretOn(t, store.stores(), "set", "LOGIN_KEY"); code != 0 {
			t.Fatalf("set of a value the type's minter reads: exit %d stderr %q", code, stderr)
		}
		if got := store.value(t, "LOGIN_KEY"); got != login {
			t.Fatalf("stored %q; want the piped value less its trailing line ending", got)
		}
	})
}

// TestSecretSetRefusedTagReadNamesThePermission: a set reads the secret's tags for the type it
// checks the value as, so whoever stores a value may read that secret's tags. When the store
// refuses that read, the refusal names the permission the read needs, and the value is never
// asked for.
func TestSecretSetRefusedTagReadNamesThePermission(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.countingStdin, secretStdin set at secret_test.go:931).
	onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		store.put(t, "API_KEY", ownerTier("ada@example.com", policy.TierAgent), "v1")
		read := countingStdin(t, "a-new-value")
		store.refuseTagReads()
		_, stderr, code := runSecretOn(t, store.stores(), "set", "API_KEY")
		if code != 1 || !strings.Contains(stderr, store.tagReadPermission()) {
			t.Fatalf("set whose tag read is refused: exit %d stderr %q; want 1 naming %s", code, stderr, store.tagReadPermission())
		}
		if n := read(); n != 0 {
			t.Fatalf("the refused set read %d bytes of standard input; want none", n)
		}
		if got := store.value(t, "API_KEY"); got != "v1" {
			t.Fatalf("the refused set stored %q", got)
		}
	})
}

// TestSecretRetagSendsBothTags: a retag naming one tag sends both, the other re-sent as the secret
// holds it, since the deployment repository's IAM statement that lets a person tag their own secret
// conditions on both request tags.
func TestSecretRetagSendsBothTags(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	local := awstest.NewLocal(awstest.Secret("OWNED_KEY", "ada@example.com", policy.TierAgent, "v1"))
	sent := &recordingTags{Local: local}
	broker := startSecretBroker(t, servedBy(local))
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, sent, testAccount, adaSignIn)
	stdout, stderr, code := runSecretOn(t, stores, "retag", "OWNED_KEY", "--tier", "human")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
	}
	if tags := awsstore.TagMap(describe(t, local, "OWNED_KEY").Tags); tags[policy.TagOwner] != "ada@example.com" || tags[policy.TagTier] != policy.TierHuman {
		t.Fatalf("tags = %v, want owner ada@example.com unchanged and tier human", tags)
	}
	if len(sent.requests) != 1 {
		t.Fatalf("TagResource requests = %d, want 1", len(sent.requests))
	}
	if got := awsstore.TagMap(sent.requests[0].Tags); len(got) != 2 || got[policy.TagOwner] != "ada@example.com" || got[policy.TagTier] != policy.TierHuman {
		t.Fatalf("TagResource sent %v, want both tags: owner ada@example.com and tier human", got)
	}
	if rereads, _ := broker.recorded(); len(rereads) != 1 || rereads[0] != "OWNED_KEY" {
		t.Fatalf("rereads = %v, want one of OWNED_KEY", rereads)
	}
	if !strings.Contains(stdout, "broker: serving OWNED_KEY") {
		t.Fatalf("stdout %q must say the broker serves OWNED_KEY", stdout)
	}
}

// recordingTags is a awstest.Local that records every TagResource request it is sent.
type recordingTags struct {
	*awstest.Local
	requests []*secretsmanager.TagResourceInput
}

func (r *recordingTags) TagResource(ctx context.Context, in *secretsmanager.TagResourceInput, o ...func(*secretsmanager.Options)) (*secretsmanager.TagResourceOutput, error) {
	r.requests = append(r.requests, in)
	return r.Local.TagResource(ctx, in, o...)
}

// refusingTags is a store (any secretsAPI, so it wraps the package's other fakes) whose TagResource
// IAM refuses, as it refuses a person changing a shared secret's owner or tier: the SDK answers
// AccessDeniedException as a generic API error, a definite refusal, so the store did not act.
type refusingTags struct{ awsstore.WriterAPI }

// accessDenied is the refusal refusingTags answers.
const accessDenied = "User: arn:aws:sts::111122223333:assumed-role/AWSReservedSSO_User_abc/ada@example.com is not authorized to perform: secretsmanager:TagResource"

func (refusingTags) TagResource(context.Context, *secretsmanager.TagResourceInput, ...func(*secretsmanager.Options)) (*secretsmanager.TagResourceOutput, error) {
	return nil, &smithy.GenericAPIError{Code: "AccessDeniedException", Message: accessDenied}
}

// TestSecretRetagOfASharedSecretSaysAnAdministratorChangesIt: IAM refuses a person's change to a
// shared secret's owner or tier, and a person making their own secret shared; the CLI prints AWS's
// refusal, the sign-in AWS refused, and says whose change it is, and nothing changes. Any other
// refused retag says only what AWS said, and whom it refused.
func TestSecretRetagOfASharedSecretSaysAnAdministratorChangesIt(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at secret_test.go:1064); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	local := awstest.NewLocal(
		awstest.Secret("SHARED_KEY", policy.OwnerShared, policy.TierHuman, "v1"),
		awstest.Secret("OWNED_KEY", "ada@example.com", policy.TierHuman, "v1"),
	)
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_DEFAULT_PROFILE", "")
	broker := startSecretBroker(t, servedBy(local))
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, refusingTags{local}, testAccount, adaSignIn)
	for _, args := range [][]string{{"retag", "SHARED_KEY", "--tier", "agent"}, {"retag", "OWNED_KEY", "--owner", "shared"}} {
		_, stderr, code := runSecretOn(t, stores, args...)
		if code != 1 {
			t.Fatalf("%v: exit %d, stderr %q; want 1", args, code, stderr)
		}
		for _, want := range []string{"Secrets Manager TagResource: AWS refused it: AccessDeniedException (missing permission: secretsmanager:TagResource; AWS's message is not printed)", "the store refused the AWS SDK's default credential chain: " + adaSignIn, "a shared secret's owner and tier are an administrator's to change"} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("%v: stderr %q must contain %q", args, stderr, want)
			}
		}
	}
	if tags := awsstore.TagMap(describe(t, local, "SHARED_KEY").Tags); tags[policy.TagOwner] != policy.OwnerShared || tags[policy.TagTier] != policy.TierHuman {
		t.Fatalf("tags = %v, want shared and human unchanged", tags)
	}
	if tags := awsstore.TagMap(describe(t, local, "OWNED_KEY").Tags); tags[policy.TagOwner] != "ada@example.com" {
		t.Fatalf("tags = %v, want OWNED_KEY's owner unchanged", tags)
	}
	_, stderr, code := runSecretOn(t, stores, "retag", "OWNED_KEY", "--tier", "agent")
	if code != 1 || !strings.Contains(stderr, "Secrets Manager TagResource: AWS refused it: AccessDeniedException") || strings.Contains(stderr, "is not authorized to perform") || !strings.Contains(stderr, "the store refused the AWS SDK's default credential chain: "+adaSignIn) || strings.Contains(stderr, "administrator") {
		t.Fatalf("an owned secret's refused retag: exit %d, stderr %q; want 1 with AWS's refusal alone", code, stderr)
	}
	if rereads, _ := broker.recorded(); len(rereads) != 0 {
		t.Fatalf("rereads = %v, want none after refused writes", rereads)
	}
}

// TestSecretReadsRefuseAnotherAccount: list and show under a sign-in in an account other than the
// broker's are refused, naming both accounts, rather than reading that account's secrets as if
// they were the agent secrets. Reads still take a machine's role in the broker's account.
func TestSecretReadsRefuseAnotherAccount(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	local := awstest.NewLocal(awstest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	startSecretBroker(t, servedBy(local))
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, local, "999999999999", "arn:aws:sts::999999999999:assumed-role/AWSReservedSSO_User_abc123/ada@example.com")
	for _, args := range [][]string{{"list"}, {"list", "--json"}, {"show", "HELD_KEY"}} {
		stdout, stderr, code := runSecretOn(t, stores, args...)
		if code != 1 || stdout != "" {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q; want 1 and nothing on stdout", args, code, stdout, stderr)
		}
		for _, want := range []string{"in account 999999999999", "account " + testAccount} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("%v: stderr %q must name %q", args, stderr, want)
			}
		}
	}
}

// failingStdin fails t if a form reads it: no value may be asked for before the sign-in is checked.
type failingStdin struct{ t *testing.T }

func (f failingStdin) Read([]byte) (int, error) {
	f.t.Error("the form read the value from standard input before refusing the sign-in")
	return 0, io.EOF
}

// TestSecretWritesCheckTheSignInBeforeReadingTheValue: create and set refuse a sign-in in another
// account, and create refuses --owner me under a sign-in that names no person, before they read
// the value, so nobody pastes a secret only to be refused.
func TestSecretWritesCheckTheSignInBeforeReadingTheValue(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use's t.Setenv); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (main.refuseValueReads, which sets secretStdin).
	refuseValueReads(t)
	const otherAccount = "arn:aws:sts::999999999999:assumed-role/AWSReservedSSO_User_abc123/ada@example.com"
	for _, row := range []struct {
		account, arn, refusal string
		code                  int
		args                  []string
	}{
		{testAccount, "arn:aws:sts::111122223333:assumed-role/example-service-role/session", "--owner <email>", exitUsageError, []string{"create", "NEW_KEY", "--owner", "me", "--tier", "agent"}},
		{"999999999999", otherAccount, "in account 999999999999", 1, []string{"create", "NEW_KEY", "--owner", "me", "--tier", "agent"}},
		{"999999999999", otherAccount, "in account 999999999999", 1, []string{"set", "HELD_KEY"}},
	} {
		local := awstest.NewLocal(awstest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
		startSecretBroker(t, servedBy(local))
		stores := newTestStores(t)
		awstest.Use(t, &stores.aws, local, row.account, row.arn)
		_, stderr, code := runSecretOn(t, stores, row.args...)
		if code != row.code || !strings.Contains(stderr, row.refusal) {
			t.Fatalf("%v as %s: exit %d, stderr %q; want %d naming %q", row.args, row.arn, code, stderr, row.code, row.refusal)
		}
		if valueOf(t, local, "HELD_KEY") != "v1" {
			t.Fatalf("%v as %s changed HELD_KEY's value", row.args, row.arn)
		}
		if _, err := local.DescribeSecret(context.Background(), &secretsmanager.DescribeSecretInput{SecretId: aws.String(policytest.ID("NEW_KEY"))}); err == nil {
			t.Fatalf("%v as %s created NEW_KEY", row.args, row.arn)
		}
	}
}

// terminalStdin stands for a terminal on standard input (useTerminal): it fails t if a form reads
// it to its end instead of prompting for the value.
type terminalStdin struct{ t *testing.T }

func (s terminalStdin) Read([]byte) (int, error) {
	s.t.Error("the form read standard input to its end at a terminal instead of prompting for the value")
	return 0, io.EOF
}

// terminalFD is the file descriptor of useTerminal's terminal.
const terminalFD = 7

// useTerminal makes standard input a terminal for the rest of t, at which each value a form reads
// with echo off is the next of typed; it answers the descriptor of each such read, in order.
func useTerminal(t *testing.T, typed ...string) *[]int {
	t.Helper()
	restoreStdin, restoreTerminal, restoreHidden := secretStdin, stdinTerminal, readHidden
	t.Cleanup(func() { secretStdin, stdinTerminal, readHidden = restoreStdin, restoreTerminal, restoreHidden })
	stdin := terminalStdin{t}
	secretStdin = stdin
	stdinTerminal = func(r io.Reader) (int, bool) {
		if r != io.Reader(stdin) {
			return 0, false
		}
		return terminalFD, true
	}
	reads := &[]int{}
	readHidden = func(fd int, _ time.Time, prompt func(), _ func(error)) ([]byte, error) {
		prompt()
		*reads = append(*reads, fd)
		if len(*reads) > len(typed) {
			t.Fatalf("read %d values at the terminal, want %d", len(*reads), len(typed))
		}
		return []byte(typed[len(*reads)-1]), nil
	}
	return reads
}

// TestSecretCreateAndSetPromptForTheValueAtATerminal: with a terminal on standard input, create
// and set print a prompt naming the secret on stderr and read one line with echo off, never
// printing the value. TestSecretSetUnderAnotherAccountPromptsForNothing: a refused sign-in
// prompts for nothing.
func TestSecretCreateAndSetPromptForTheValueAtATerminal(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useTerminal, secretStdin set at secret_test.go:1175).
	onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		putSecret(t, store, policytest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
		reads := useTerminal(t, "typed-new", "typed-held")
		for _, tc := range []struct {
			name, value string
			args        []string
		}{
			{"NEW_KEY", "typed-new", []string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "agent"}},
			{"HELD_KEY", "typed-held", []string{"set", "HELD_KEY"}},
		} {
			stdout, stderr, code := runSecretOn(t, store.stores(), tc.args...)
			if code != 0 {
				t.Fatalf("%v: exit %d, stderr %q; want 0", tc.args, code, stderr)
			}
			// A store whose create makes the secret before the value (GCP's) says first by when the
			// value must come; the prompt is the line after it.
			said := afterUsing(t, stderr, "secret "+tc.args[0])
			if tc.args[0] == "create" && store.madeBeforeValue() {
				deadline, prompt, _ := strings.Cut(said, "\n")
				if !strings.HasPrefix(deadline, "Enter the value by ") || !strings.HasSuffix(deadline, ", 10 minutes after the create, or nothing is stored.") {
					t.Fatalf("%v: stderr %q; want the deadline line before the prompt", tc.args, stderr)
				}
				said = prompt
			}
			if want := "Value for " + tc.name + ": \n"; said != want {
				t.Fatalf("%v: stderr %q, want exactly the prompt %q", tc.args, stderr, want)
			}
			if strings.Contains(stdout+stderr, tc.value) {
				t.Fatalf("%v printed the value: stdout %q, stderr %q", tc.args, stdout, stderr)
			}
			if v := store.value(t, tc.name); v != tc.value {
				t.Fatalf("%v: value = %q, want %q", tc.args, v, tc.value)
			}
		}
		if len(*reads) != 2 || (*reads)[0] != terminalFD || (*reads)[1] != terminalFD {
			t.Fatalf("hidden reads = %v, want two at the terminal's descriptor %d", *reads, terminalFD)
		}
	})
}

// TestSecretSetUnderAnotherAccountPromptsForNothing: at a terminal, a set whose AWS sign-in is in
// another account than the broker's is refused before it prompts for the value or reads one.
func TestSecretSetUnderAnotherAccountPromptsForNothing(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useTerminal, secretStdin set at secret_test.go:1175).
	local := awstest.NewLocal(awstest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	startSecretBroker(t, servedBy(local))
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, local, "999999999999", "arn:aws:sts::999999999999:assumed-role/AWSReservedSSO_User_abc123/ada@example.com")
	reads := useTerminal(t)
	_, stderr, code := runSecretOn(t, stores, "set", "HELD_KEY")
	if code != 1 || strings.Contains(stderr, "Value for") || len(*reads) != 0 {
		t.Fatalf("set under a sign-in in another account: exit %d, stderr %q, hidden reads %v; want 1 with no prompt and no read", code, stderr, *reads)
	}
}

// TestSecretAPromptThatNeverHoldsTheTerminalShowsNoLabel: a reader that ends before it holds the
// terminal (a prompt started in the background, refused before fg) shows no label and no line
// ending, so nothing is written over the shell's own line.
func TestSecretAPromptThatNeverHoldsTheTerminalShowsNoLabel(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (var main.readHidden, main.readHiddenAtTerminal, (*promptTerminal).raise, a signal to this process (unix.Kill in (*promptTerminal).raise)); it sets a package variable the package's other tests read (readHidden set at secret_test.go:1265).
	onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		putSecret(t, store, policytest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
		useTerminal(t)
		readHidden = func(int, time.Time, func(), func(error)) ([]byte, error) { return nil, errValueCutShort }
		_, stderr, code := runSecretOn(t, store.stores(), "set", "HELD_KEY")
		if code != 1 || strings.Contains(stderr, "Value for") || strings.HasPrefix(stderr, "\n") {
			t.Fatalf("exit %d, stderr %q; want 1 with no label and no leading line ending", code, stderr)
		}
		if v := store.value(t, "HELD_KEY"); v != "v1" {
			t.Fatalf("value = %q, want v1 unchanged", v)
		}
	})
}

// TestSecretAPromptThatCannotRunNamesThePipeCommand: a prompt no shell can bring to the
// foreground, and a platform with no prompt, are usage errors naming the command that pipes the
// value in, and write nothing.
func TestSecretAPromptThatCannotRunNamesThePipeCommand(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at secret_test.go:1288); it signals the test process or changes its signal handling (var main.readHidden, main.readHiddenAtTerminal, (*promptTerminal).raise, a signal to this process (unix.Kill in (*promptTerminal).raise)); it sets a package variable the package's other tests read (readHidden set at secret_test.go:1287).
	for _, refusal := range []error{errNoForeground, errNoValuePrompt} {
		local := awstest.NewLocal(awstest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
		startSecretBroker(t, servedBy(local))
		stores := newTestStores(t)
		awstest.Use(t, &stores.aws, local, testAccount, adaSignIn)
		useTerminal(t)
		readHidden = func(int, time.Time, func(), func(error)) ([]byte, error) { return nil, refusal }
		t.Setenv("AWS_PROFILE", "work")
		_, stderr, code := runSecretOn(t, stores, "set", "HELD_KEY")
		want := refusal.Error() + "; pipe the value in: AWS_PROFILE=work agent-secrets secret set HELD_KEY < FILE"
		if code != exitUsageError || !strings.Contains(stderr, want) || strings.Contains(stderr, "Value for") {
			t.Fatalf("%v: exit %d, stderr %q; want %d naming %q and no label", refusal, code, stderr, exitUsageError, want)
		}
		if v := valueOf(t, local, "HELD_KEY"); v != "v1" {
			t.Fatalf("%v: HELD_KEY = %q, want v1 unchanged", refusal, v)
		}
	}
}

// TestSecretAnEmptyValueAtATerminalIsAUsageError: Enter alone or Ctrl-D with nothing typed, which
// the real reader answers as an empty line (TestPromptCtrlDEndsTheValue), is a usage error that
// writes nothing.
func TestSecretAnEmptyValueAtATerminalIsAUsageError(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useTerminal, secretStdin set at secret_test.go:1175).
	onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		putSecret(t, store, policytest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
		useTerminal(t, "")
		_, stderr, code := runSecretOn(t, store.stores(), "set", "HELD_KEY")
		if code != exitUsageError || !strings.Contains(stderr, "no value was entered") {
			t.Fatalf("exit %d, stderr %q; want %d saying no value was entered", code, stderr, exitUsageError)
		}
		if v := store.value(t, "HELD_KEY"); v != "v1" {
			t.Fatalf("value = %q, want v1 unchanged", v)
		}
	})
}

// TestSecretAValueOfMoreThanOneLineAtATerminalIsRefused: when the reader answers that more than one
// line was entered (a paste; TestPromptRefusesAPasteOfMoreThanOneLineAndLeavesNothingForTheShell),
// create and set exit 2, write nothing, and name the command that pipes the value in: the form as
// the person ran it, with the AWS_PROFILE prefix shell-quoted, so it signs in the way they chose.
func TestSecretAValueOfMoreThanOneLineAtATerminalIsRefused(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (var main.readHidden, main.readHiddenAtTerminal, (*promptTerminal).raise, a signal to this process (unix.Kill in (*promptTerminal).raise)); it sets a package variable the package's other tests read (readHidden set at secret_test.go:1335).
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "agent"}, "agent-secrets secret create NEW_KEY --owner ada@example.com --tier agent < FILE"},
		{[]string{"set", "HELD_KEY"}, "agent-secrets secret set HELD_KEY < FILE"},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
				putSecret(t, store, policytest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
				useTerminal(t)
				readHidden = func(int, time.Time, func(), func(error)) ([]byte, error) { return nil, errMoreThanOneLine }
				_, stderr, code := runSecretOn(t, store.stores(), tc.args...)
				want := "a value of more than one line must be piped in: " + tc.want
				if code != exitUsageError || !strings.Contains(stderr, want) {
					t.Fatalf("%v: exit %d, stderr %q; want %d naming %q", tc.args, code, stderr, exitUsageError, want)
				}
				if v := store.value(t, "HELD_KEY"); v != "v1" {
					t.Fatalf("%v: HELD_KEY = %q, want v1 unchanged", tc.args, v)
				}
				if store.has(t, "NEW_KEY") {
					t.Fatalf("%v created NEW_KEY", tc.args)
				}
			})
		})
	}
}

// TestSecretAPasteCutShortAtATerminalWritesNothing: when the reader answers that the terminal hung
// up inside a paste (TestPromptRefusesAPasteCutShortByAHangUp), create and set fail and write
// nothing.
func TestSecretAPasteCutShortAtATerminalWritesNothing(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (var main.readHidden, main.readHiddenAtTerminal, (*promptTerminal).raise, a signal to this process (unix.Kill in (*promptTerminal).raise)); it sets a package variable the package's other tests read (readHidden set at secret_test.go:1362).
	for _, args := range [][]string{{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "agent"}, {"set", "HELD_KEY"}} {
		t.Run(args[0], func(t *testing.T) {
			onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
				putSecret(t, store, policytest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
				useTerminal(t)
				readHidden = func(int, time.Time, func(), func(error)) ([]byte, error) { return nil, errPasteCutShort }
				_, stderr, code := runSecretOn(t, store.stores(), args...)
				if code != 1 || !strings.Contains(stderr, errPasteCutShort.Error()) {
					t.Fatalf("%v: exit %d, stderr %q; want 1 naming %q", args, code, stderr, errPasteCutShort)
				}
				if v := store.value(t, "HELD_KEY"); v != "v1" {
					t.Fatalf("%v: HELD_KEY = %q, want v1 unchanged", args, v)
				}
				if store.has(t, "NEW_KEY") {
					t.Fatalf("%v created NEW_KEY", args)
				}
			})
		})
	}
}

// TestSecretAControlByteAtATerminalIsAUsageError: an unhandled terminal control byte is a usage
// error, never a stored byte and never a value trimmed of it. It names the byte by its number and
// its name, where it came in the value, and, for a Tab at either end, that a paste often adds one
// there; then what to do: enter the value again without it, or pipe the value in where the byte
// is part of it, naming the command that does.
func TestSecretAControlByteAtATerminalIsAUsageError(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (var main.readHidden, main.readHiddenAtTerminal, (*promptTerminal).raise, a signal to this process (unix.Kill in (*promptTerminal).raise)); it sets a package variable the package's other tests read (readHidden set at secret_test.go:1401).
	for _, row := range []struct {
		refused   promptControlByteError
		want, not string
	}{
		{promptControlByteError{c: 0x01, textBefore: true, textAfter: true}, "the control byte 0x01 cannot be typed at the prompt: a Ctrl-A inside the value. Nothing was stored, and the value was not trimmed: enter it again without the Ctrl-A, or, if the Ctrl-A is part of it, pipe the value in: ", "paste"},
		{promptControlByteError{c: '\t', textBefore: true}, "the control byte 0x09 cannot be typed at the prompt: a Tab at the end of the value, where a paste often adds one. Nothing was stored, and the value was not trimmed: enter it again without the Tab, or, if the Tab is part of it, pipe the value in: ", ""},
		{promptControlByteError{c: '\t', textAfter: true}, "the control byte 0x09 cannot be typed at the prompt: a Tab at the start of the value, where a paste often adds one.", ""},
		{promptControlByteError{c: '\t', textBefore: true, textAfter: true}, "the control byte 0x09 cannot be typed at the prompt: a Tab inside the value. Nothing", "paste"},
		{promptControlByteError{c: 0x1b}, "the control byte 0x1b cannot be typed at the prompt: an Escape as the whole value. Nothing was stored, and the value was not trimmed: enter it again without the Escape", "paste"},
		{promptControlByteError{c: 0x1c, textBefore: true}, `the control byte 0x1c cannot be typed at the prompt: a Ctrl-\ at the end of the value. Nothing`, "paste"},
	} {
		for _, args := range [][]string{{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "agent"}, {"set", "HELD_KEY"}} {
			t.Run(fmt.Sprintf("%#x %t %t %s", row.refused.c, row.refused.textBefore, row.refused.textAfter, args[0]), func(t *testing.T) {
				onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
					putSecret(t, store, policytest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
					useTerminal(t)
					readHidden = func(int, time.Time, func(), func(error)) ([]byte, error) { return nil, row.refused }
					_, stderr, code := runSecretOn(t, store.stores(), args...)
					pipe := "pipe the value in: agent-secrets secret " + args[0]
					if code != exitUsageError || !strings.Contains(stderr, row.want) || !strings.Contains(stderr, pipe) || !strings.Contains(stderr, " < FILE") || (row.not != "" && strings.Contains(stderr, row.not)) {
						t.Fatalf("%v, %+v: exit %d, stderr %q; want %d naming %q and %q ... < FILE, without %q", args, row.refused, code, stderr, exitUsageError, row.want, pipe, row.not)
					}
					if v := store.value(t, "HELD_KEY"); v != "v1" {
						t.Fatalf("%v: HELD_KEY = %q, want v1 unchanged", args, v)
					}
					if store.has(t, "NEW_KEY") {
						t.Fatalf("%v created NEW_KEY", args)
					}
				})
			})
		}
	}
}

// TestSecretAValueThatStartsOrEndsWithASpaceIsStoredAsGivenWithANotice: a space can be part of a
// secret, so a value that starts or ends with one is stored as given, neither trimmed nor refused,
// whether it is piped in or typed at the prompt, by create and by set alike; the form then prints
// one line on stderr saying that the value starts, ends, or starts and ends with a space and was
// stored as given, which names the secret and never prints the value. A value with a space inside
// it alone prints no such line.
func TestSecretAValueThatStartsOrEndsWithASpaceIsStoredAsGivenWithANotice(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	for _, row := range []struct {
		value, where string // where is "" for a value that needs no notice
	}{
		{" sk-lead", "starts"},
		{"sk-trail ", "ends"},
		{"  sk-both  ", "starts and ends"},
		{"sk in ner", ""},
	} {
		for _, route := range []string{"piped", "typed"} {
			for _, args := range [][]string{{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "agent"}, {"set", "HELD_KEY"}} {
				t.Run(fmt.Sprintf("%q %s %s", row.value, route, args[0]), func(t *testing.T) {
					onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
						putSecret(t, store, policytest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
						if route == "piped" {
							useStdin(t, row.value+"\n")
						} else {
							useTerminal(t, row.value)
						}
						stdout, stderr, code := runSecretOn(t, store.stores(), args...)
						if code != 0 {
							t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
						}
						if got := store.value(t, args[1]); got != row.value {
							t.Fatalf("%s = %q, want %q stored as given", args[1], got, row.value)
						}
						secretPart := strings.TrimSpace(row.value)
						if strings.Contains(stdout+stderr, secretPart) {
							t.Fatalf("stdout %q, stderr %q print the value", stdout, stderr)
						}
						if row.where == "" {
							if strings.Contains(stderr, "space") {
								t.Fatalf("stderr %q; want no notice for a space inside the value", stderr)
							}
							return
						}
						// The notice is one line naming the form, the secret and which end, and saying
						// the value was stored as given; its wording is free.
						var notices []string
						for _, line := range strings.Split(stderr, "\n") {
							if strings.Contains(line, "space") {
								notices = append(notices, line)
							}
						}
						if len(notices) != 1 || !strings.Contains(notices[0], "secret "+args[0]) || !strings.Contains(notices[0], args[1]) || !strings.Contains(notices[0], " "+row.where+" ") || !strings.Contains(notices[0], "stored as given") {
							t.Fatalf("stderr %q; want one line naming %s, %s, that the value %s with a space, and that it was stored as given", stderr, args[0], args[1], row.where)
						}
					})
				})
			}
		}
	}
}

// TestSecretAValueCutShortAtATerminalWritesNothing: a terminal hang-up while a person still types
// a value is a failure, never an implicit Enter that writes their partial text.
func TestSecretAValueCutShortAtATerminalWritesNothing(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (var main.readHidden, main.readHiddenAtTerminal, (*promptTerminal).raise, a signal to this process (unix.Kill in (*promptTerminal).raise)); it sets a package variable the package's other tests read (readHidden set at secret_test.go:1489).
	for _, args := range [][]string{{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "agent"}, {"set", "HELD_KEY"}} {
		t.Run(args[0], func(t *testing.T) {
			onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
				putSecret(t, store, policytest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
				useTerminal(t)
				readHidden = func(int, time.Time, func(), func(error)) ([]byte, error) { return nil, errValueCutShort }
				_, stderr, code := runSecretOn(t, store.stores(), args...)
				if code != 1 || !strings.Contains(stderr, errValueCutShort.Error()) {
					t.Fatalf("%v: exit %d, stderr %q; want 1 naming %q", args, code, stderr, errValueCutShort)
				}
				if v := store.value(t, "HELD_KEY"); v != "v1" {
					t.Fatalf("%v: HELD_KEY = %q, want v1 unchanged", args, v)
				}
				if store.has(t, "NEW_KEY") {
					t.Fatalf("%v created NEW_KEY", args)
				}
			})
		})
	}
}

// TestStdinIsATerminalOnlyAtATerminal: stdinTerminal answers false for a pipe and for a reader that
// is no file, so a value piped in is read to its end, with no prompt.
func TestStdinIsATerminalOnlyAtATerminal(t *testing.T) {
	t.Parallel()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	for _, in := range []io.Reader{r, strings.NewReader("v1")} {
		if _, ok := stdinTerminal(in); ok {
			t.Fatalf("stdinTerminal(%T) = true, want false", in)
		}
	}
}

// TestSecretListShowsValueAndDeletion: list shows every secret under the prefix, a secret
// scheduled for deletion included with when it was deleted and the earliest Secrets Manager can
// purge it (DeletedDate plus AWS's 7-day minimum window, never the 30 days delete schedules, since
// the listing does not say which window the delete used), whether each has a value, and a missing
// date or tag as absent; nothing outside the prefix, and never a value.
func TestSecretListShowsValueAndDeletion(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	deletedAt := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	gone := awstest.Secret("GONE_KEY", "ada@example.com", policy.TierAgent, "gone-value")
	gone.DeletedAt = &deletedAt
	untagged := awstest.Secret("UNTAGGED_KEY", "", "", "untagged-value")
	untagged.Tags = nil
	live := awstest.Secret("LIVE_KEY", "ada@example.com", policy.TierHuman, "live-value")
	live.Tags[policy.TagDefaultGrant] = policy.DefaultGrantSession
	local := awstest.NewLocal(
		live,
		awstest.Secret("EMPTY_KEY", policy.OwnerShared, policy.TierAgent, ""),
		gone, untagged,
		awstest.LocalSecret{Name: "example/other/outside", KmsKeyID: awstest.KeyARN, Value: "outside-value"},
	)
	startSecretBroker(t, servedBy(local))
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, local, testAccount, adaSignIn)
	stdout, stderr, code := runSecretOn(t, stores, "list")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
	}
	rows := map[string][]string{}
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if got := strings.Fields(lines[0]); strings.Join(got, " ") != "NAME OWNER TIER TYPE PROJECT PROJECT_CHANNELS MAX_GRANT DEFAULT_GRANT VALUE DELETED EARLIEST_PURGE" {
		t.Fatalf("header = %q", lines[0])
	}
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		rows[fields[0]] = fields
	}
	want := map[string][]string{
		"EMPTY_KEY":    {"EMPTY_KEY", "shared", "agent", "-", "-", "-", "-", "-", "no", "-", "-"},
		"GONE_KEY":     {"GONE_KEY", "ada@example.com", "agent", "-", "-", "-", "-", "-", "yes", "2026-10-01T12:00:00Z", "2026-10-08T12:00:00Z"},
		"LIVE_KEY":     {"LIVE_KEY", "ada@example.com", "human", "-", "-", "-", "-", "session", "yes", "-", "-"},
		"UNTAGGED_KEY": {"UNTAGGED_KEY", "-", "-", "-", "-", "-", "-", "-", "yes", "-", "-"},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %v, want exactly %v", rows, want)
	}
	for name, fields := range want {
		if strings.Join(rows[name], " ") != strings.Join(fields, " ") {
			t.Fatalf("row %s = %v, want %v", name, rows[name], fields)
		}
	}
	for _, never := range []string{"live-value", "gone-value", "untagged-value", "outside", "2026-10-31"} {
		if strings.Contains(stdout, never) {
			t.Fatalf("list printed %q: %s", never, stdout)
		}
	}
	if !strings.Contains(stderr, "EARLIEST_PURGE is the deletion plus Secrets Manager's 7-day minimum recovery window") {
		t.Fatalf("stderr %q must say what EARLIEST_PURGE is", stderr)
	}

	stdout, stderr, code = runSecretOn(t, stores, "list", "--json")
	if code != 0 {
		t.Fatalf("list --json: exit %d, stderr %q", code, stderr)
	}
	var views []struct {
		Name          string     `json:"name"`
		HasValue      bool       `json:"has_value"`
		Created       *time.Time `json:"created"`
		Deleted       *time.Time `json:"deleted"`
		EarliestPurge *time.Time `json:"earliest_purge"`
		DefaultGrant  string     `json:"default_grant"`
	}
	if err := json.Unmarshal([]byte(stdout), &views); err != nil {
		t.Fatalf("list --json is not a JSON array of secrets: %v: %s", err, stdout)
	}
	for _, v := range views {
		if want := map[bool]string{true: "session", false: ""}[v.Name == "LIVE_KEY"]; v.DefaultGrant != want {
			t.Fatalf("list --json %s default_grant = %q, want %q", v.Name, v.DefaultGrant, want)
		}
	}
	if len(views) != 4 || views[1].Name != "GONE_KEY" || views[0].HasValue || views[1].Created != nil ||
		views[1].Deleted == nil || !views[1].Deleted.Equal(deletedAt) ||
		views[1].EarliestPurge == nil || !views[1].EarliestPurge.Equal(deletedAt.AddDate(0, 0, 7)) ||
		views[0].Deleted != nil || views[0].EarliestPurge != nil {
		t.Fatalf("list --json = %s", stdout)
	}
}

// TestSecretShowOfADeletedSecretNamesTheEarliestPurge: show of a secret scheduled for deletion
// prints when it was deleted and the earliest Secrets Manager can purge it, DeletedDate plus 7
// days, labelled as the earliest rather than the exact purge, and never DeletedDate plus 30.
func TestSecretShowOfADeletedSecretNamesTheEarliestPurge(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	deletedAt := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	gone := awstest.Secret("GONE_KEY", "ada@example.com", policy.TierAgent, "gone-value")
	gone.DeletedAt = &deletedAt
	local := awstest.NewLocal(gone)
	startSecretBroker(t, servedBy(local))
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, local, testAccount, adaSignIn)
	stdout, stderr, code := runSecretOn(t, stores, "show", "GONE_KEY")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
	}
	for _, want := range []string{"deleted: 2026-10-01T12:00:00Z\n", "earliest_purge: 2026-10-08T12:00:00Z (the deletion plus Secrets Manager's 7-day minimum recovery window", "at least"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout %q must contain %q", stdout, want)
		}
	}
	if strings.Contains(stdout, "2026-10-31") {
		t.Fatalf("stdout %q names DeletedDate plus 30 days, which may be after the secret is purged", stdout)
	}
}

// TestSecretShowNeverPrintsTheValue: show prints a secret's name, secret name, owner, tier,
// requesters, created and last-changed times and versions, a field the secret holds none of as
// "-", no deletion for a secret not scheduled for one, and never the value, as text or as JSON.
func TestSecretShowNeverPrintsTheValue(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	const value = "show-must-not-print-this"
	local := awstest.NewLocal(awstest.Secret("SHOWN_KEY", "ada@example.com", policy.TierHuman, value))
	startSecretBroker(t, servedBy(local))
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, local, testAccount, adaSignIn)
	stdout, stderr, code := runSecretOn(t, stores, "show", "SHOWN_KEY")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
	}
	for _, want := range []string{
		"name: SHOWN_KEY\n", "secret_name: " + policytest.ID("SHOWN_KEY") + "\n",
		"owner: ada@example.com\n", "tier: human\n", "requesters: -\n", "created: -\n", "last_changed: -\n",
		"version: local-1 AWSCURRENT\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout %q must contain %q", stdout, want)
		}
	}
	if strings.Contains(stdout, "deleted:") || strings.Contains(stdout, "earliest_purge:") {
		t.Fatalf("stdout %q names a deletion for a secret not scheduled for one", stdout)
	}
	jsonOut, stderr, code := runSecretOn(t, stores, "show", "SHOWN_KEY", "--json")
	if code != 0 {
		t.Fatalf("show --json: exit %d, stderr %q", code, stderr)
	}
	for _, out := range []string{stdout, jsonOut} {
		if strings.Contains(out, value) {
			t.Fatalf("show printed the value: %s", out)
		}
	}
	if _, _, code := runSecretOn(t, stores, "show", "MISSING_KEY"); code != 1 {
		t.Fatalf("show of a secret Secrets Manager does not hold: exit %d, want 1", code)
	}
}

// TestSecretShowSaysWhoDecidesAndOnWhatGuidance: show prints the key's own judge and guidance
// tags, then who decides a request for the key, so an agent can meet the guidance on its first
// request. The model judge for a key whose judge tag gives the judge seconds of it (GET
// /v1/settings's judge_keys), whoever owns it, with its seconds; a person, on the broker page, for
// a key with no judge tag, and for an administrator's key or an Anthropic federation key even
// where its judge tag names it, since a person approves every release of one; and, for an
// agent-tier key, nobody for a session its tags allow, since only another session's request
// waits at all.
func TestSecretShowSaysWhoDecidesAndOnWhatGuidance(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	onEachStoreRig(t, func(t *testing.T, rig storeRig) {
		admin := policytest.Judged(policytest.Secret("ADMIN_JUDGED_KEY", "ada@example.com", policy.TierHuman, "a"), 900, "grant for anything")
		admin.Tags[policy.TagAdmin] = "true"
		federation := policytest.Judged(policytest.Secret("FEDERATION_JUDGED_KEY", "ada@example.com", policy.TierHuman, "f"), 900, "grant for anything")
		federation.Tags[policy.TagType] = policy.TypeAnthropicFederation
		for _, s := range []memory.Secret{
			policytest.Judged(policytest.Secret("JUDGED_KEY", "ada@example.com", policy.TierHuman, "j"), 900, "grant for the release job named in the reason"),
			policytest.Secret("PAGE_KEY", "ada@example.com", policy.TierHuman, "p"),
			admin,
			federation,
			policytest.Judged(policytest.Secret("SHARED_JUDGED_KEY", policy.OwnerShared, policy.TierHuman, "s"), 300, ""),
			policytest.Secret("AGENT_KEY", "ada@example.com", policy.TierAgent, "g"),
		} {
			putSecret(t, rig.store, s)
		}
		settings := rig.settings
		settings.JudgeKeys = map[string]JudgeKey{
			"JUDGED_KEY":            {Seconds: 900, Guidance: "grant for the release job named in the reason"},
			"ADMIN_JUDGED_KEY":      {Seconds: 900, Guidance: "grant for anything"},
			"FEDERATION_JUDGED_KEY": {Seconds: 900, Guidance: "grant for anything"},
			"SHARED_JUDGED_KEY":     {Seconds: 300},
		}
		startSecretBrokerWith(t, settings, rig.answer)
		const person = "judge: -\nguidance: -\ndecides: a person, on the broker page\n"
		for name, want := range map[string]string{
			"JUDGED_KEY":            "judge: 900\nguidance: grant for the release job named in the reason\ndecides: the model judge, up to 15m0s, against its guidance; the key's person only if the judge cannot decide\n",
			"PAGE_KEY":              person,
			"ADMIN_JUDGED_KEY":      "judge: 900\nguidance: grant for anything\ndecides: a person, on the broker page: an administrator's key, which the judge never decides\n",
			"FEDERATION_JUDGED_KEY": "judge: 900\nguidance: grant for anything\ndecides: a person, on the broker page: an Anthropic federation key, which the judge never decides\n",
			"SHARED_JUDGED_KEY":     "judge: 300\nguidance: -\ndecides: the model judge, up to 5m0s, against its guidance; the key's person only if the judge cannot decide\n",
			"AGENT_KEY":             "judge: -\nguidance: -\ndecides: nobody, for a session its tags allow; otherwise a person, on the broker page\n",
		} {
			stdout, stderr, code := runSecretOn(t, rig.store.stores(), "show", name)
			if code != 0 || !strings.Contains(stdout, want) {
				t.Errorf("show %s = exit %d stdout %q stderr %q; want it to print %q", name, code, stdout, stderr, want)
			}
		}
	})
}

// TestSecretShowPrintsTheKeysJudgeTagsAndItsJudgedProfiles: show prints the key's own judge and
// guidance tags, and for a source the broker serves only through profiles of other names, which
// judge_keys names by the profile and not by the source, it says the judge decides those profiles
// on this key's guidance. A key that carries a judge tag the broker gives the judge nothing of
// says so, and a person decides it: the broker may serve no name from it, or be older than the
// judge tags and read none.
func TestSecretShowPrintsTheKeysJudgeTagsAndItsJudgedProfiles(t *testing.T) {
	// Not parallel: t.Setenv through onEachStoreRig (awstest.Use, gcptest.UseIdentity) and startSecretBrokerWith
	onEachStoreRig(t, func(t *testing.T, rig storeRig) {
		putSecret(t, rig.store, policytest.Judged(policytest.Secret("RELEASE_PAT", "ada@example.com", policy.TierHuman, "s"), 900, "grant for the release job named in the reason"))
		putSecret(t, rig.store, policytest.Judged(policytest.Secret("UNSERVED_KEY", "ada@example.com", policy.TierHuman, "u"), 600, ""))
		settings := rig.settings
		settings.JudgeKeys = map[string]JudgeKey{
			"RELEASE_READ":  {Seconds: 900, Guidance: "grant for the release job named in the reason", Source: "RELEASE_PAT"},
			"RELEASE_WRITE": {Seconds: 900, Guidance: "grant for the release job named in the reason", Source: "RELEASE_PAT"},
		}
		startSecretBrokerWith(t, settings, rig.answer)
		for name, want := range map[string]string{
			"RELEASE_PAT":  "judge: 900\nguidance: grant for the release job named in the reason\ndecides: the model judge, up to 15m0s, for the profiles made from this key (RELEASE_READ, RELEASE_WRITE), against its guidance; the key's person only if the judge cannot decide\n",
			"UNSERVED_KEY": "judge: 600\nguidance: -\ndecides: a person, on the broker page: the broker gives the judge nothing of this key now\n",
		} {
			stdout, stderr, code := runSecretOn(t, rig.store.stores(), "show", name)
			if code != 0 || !strings.Contains(stdout, want) {
				t.Errorf("show %s = exit %d stdout %q stderr %q; want it to print %q", name, code, stdout, stderr, want)
			}
		}
	})
}

// TestSecretShowAndListNameNoShape: this CLI reads no shape tag, so a secret a writer left one
// on prints as any other secret does: show writes no line opening `shape:`, its --json object
// holds no `shape` key, and list's header carries no SHAPE column. The leftover tag is left in
// the store untouched; nothing here removes it.
func TestSecretShowAndListNameNoShape(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		leftover := ownerTier("ada@example.com", policy.TierAgent)
		leftover["shape"] = "token"
		store.put(t, "LEFTOVER_KEY", leftover, "tok-abc")

		stdout, stderr, code := runSecretOn(t, store.stores(), "show", "LEFTOVER_KEY")
		if code != 0 {
			t.Fatalf("show: exit %d, stderr %q", code, stderr)
		}
		for _, line := range strings.Split(stdout, "\n") {
			if strings.HasPrefix(line, "shape:") {
				t.Fatalf("show printed %q; this CLI reads no shape tag", line)
			}
		}
		jsonOut, stderr, code := runSecretOn(t, store.stores(), "show", "LEFTOVER_KEY", "--json")
		if code != 0 {
			t.Fatalf("show --json: exit %d, stderr %q", code, stderr)
		}
		var view map[string]any
		if err := json.Unmarshal([]byte(jsonOut), &view); err != nil {
			t.Fatalf("show --json is not a secret: %v: %s", err, jsonOut)
		}
		if _, named := view["shape"]; named {
			t.Fatalf("show --json = %s; want no shape key", jsonOut)
		}

		stdout, stderr, code = runSecretOn(t, store.stores(), "list")
		if code != 0 {
			t.Fatalf("list: exit %d, stderr %q", code, stderr)
		}
		header := strings.Fields(strings.SplitN(stdout, "\n", 2)[0])
		if slices.Contains(header, "SHAPE") {
			t.Fatalf("list header = %q; want no SHAPE column", header)
		}
		if tags := store.tags(t, "LEFTOVER_KEY"); tags["shape"] != "token" {
			t.Fatalf("the leftover tag reads %q after show and list; want them to have left it alone", tags["shape"])
		}
	})
}

// TestSecretDeleteThenRestoreRereads: delete schedules a 30-day deletion and the broker's reread
// stops serving the secret; restore brings it back and the broker serves it again. Each write
// rereads once, in order.
func TestSecretDeleteThenRestoreRereads(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	local := awstest.NewLocal(awstest.Secret("DOOMED_KEY", "ada@example.com", policy.TierAgent, "v1"))
	sent := &recordingDeletes{Local: local}
	broker := startSecretBroker(t, servedBy(local))
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, sent, testAccount, adaSignIn)
	stdout, stderr, code := runSecretOn(t, stores, "delete", "DOOMED_KEY")
	if code != 0 {
		t.Fatalf("delete: exit %d, stderr %q; want 0", code, stderr)
	}
	held := describe(t, local, "DOOMED_KEY")
	if held.DeletedDate == nil {
		t.Fatal("DOOMED_KEY is not scheduled for deletion")
	}
	if len(sent.outputs) != 1 || sent.outputs[0].DeletionDate == nil {
		t.Fatalf("DeleteSecret outputs = %+v, want one with DeletionDate", sent.outputs)
	}
	// delete prints DeleteSecret's own UTC DeletionDate, the exact end of the 30-day duration it
	// scheduled. DescribeSecret can only answer its DeletedDate, which is the UTC instant delete ran.
	deadline := aws.ToTime(sent.outputs[0].DeletionDate)
	if want := aws.ToTime(held.DeletedDate).Add(30 * 24 * time.Hour); !deadline.Equal(want) {
		t.Fatalf("DeletionDate = %s, want DeletedDate plus 30*24h = %s", deadline, want)
	}
	want := "broker: DOOMED_KEY is deleted in "
	wantUntil := "(restorable until " + formatTime(sent.outputs[0].DeletionDate) + ")"
	if !strings.Contains(stdout, want) || !strings.Contains(stdout, wantUntil) {
		t.Fatalf("delete stdout %q must contain %q and %q", stdout, want, wantUntil)
	}
	stdout, stderr, code = runSecretOn(t, stores, "restore", "DOOMED_KEY")
	if code != 0 {
		t.Fatalf("restore: exit %d, stderr %q; want 0", code, stderr)
	}
	if describe(t, local, "DOOMED_KEY").DeletedDate != nil {
		t.Fatal("DOOMED_KEY is still scheduled for deletion after restore")
	}
	if !strings.Contains(stdout, "broker: serving DOOMED_KEY") {
		t.Fatalf("restore stdout %q must say the broker serves it", stdout)
	}
	rereads, answers := broker.recorded()
	if len(rereads) != 2 || rereads[0] != "DOOMED_KEY" || rereads[1] != "DOOMED_KEY" || answers[0].Served || !answers[1].Served {
		t.Fatalf("rereads = %v answered %+v; want DOOMED_KEY absent after delete, then served after restore", rereads, answers)
	}
}

// TestSecretDeleteNeverForces: delete schedules the deletion with the longest recovery window and
// never forces it.
func TestSecretDeleteNeverForces(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	local := awstest.NewLocal(awstest.Secret("DOOMED_KEY", "ada@example.com", policy.TierAgent, "v1"))
	sent := &recordingDeletes{Local: local}
	startSecretBroker(t, servedBy(local))
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, sent, testAccount, adaSignIn)
	if _, stderr, code := runSecretOn(t, stores, "delete", "DOOMED_KEY"); code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
	}
	if len(sent.requests) != 1 || aws.ToInt64(sent.requests[0].RecoveryWindowInDays) != 30 || aws.ToBool(sent.requests[0].ForceDeleteWithoutRecovery) {
		t.Fatalf("DeleteSecret requests = %+v, want one with a 30-day window and no force", sent.requests)
	}
}

// recordingDeletes is a awstest.Local that records every DeleteSecret request and output it sends.
type recordingDeletes struct {
	*awstest.Local
	requests []*secretsmanager.DeleteSecretInput
	outputs  []*secretsmanager.DeleteSecretOutput
}

func (r *recordingDeletes) DeleteSecret(ctx context.Context, in *secretsmanager.DeleteSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.DeleteSecretOutput, error) {
	r.requests = append(r.requests, in)
	out, err := r.Local.DeleteSecret(ctx, in, o...)
	if out != nil {
		r.outputs = append(r.outputs, out)
	}
	return out, err
}

// TestSecretWriteExitsOneWhenTheBrokerRefuses: a write the broker's reread contradicts exits 1
// naming the broker's reason: a set it refuses (no-current-value), a delete it still serves.
func TestSecretWriteExitsOneWhenTheBrokerRefuses(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	onEachStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
		putSecret(t, store, policytest.Secret("REFUSED_KEY", "ada@example.com", policy.TierAgent, "v1"))
		broker.answerAs(func(name string) rereadReply { return rereadReply{Name: name, Reason: policy.ReasonNoCurrentValue} })
		useStdin(t, "v2")
		stdout, stderr, code := runSecretOn(t, store.stores(), "set", "REFUSED_KEY")
		if code != 1 {
			t.Fatalf("exit %d, stderr %q; want 1", code, stderr)
		}
		if !strings.Contains(stderr, "no-current-value") || !strings.Contains(stdout, "broker: refusing REFUSED_KEY from ") || !strings.Contains(stdout, "(reason=no-current-value)") {
			t.Fatalf("stdout %q stderr %q must name the broker's reason", stdout, stderr)
		}
		if v := store.value(t, "REFUSED_KEY"); v != "v2" {
			t.Fatalf("value = %q, want the write to stand at %q", v, "v2")
		}

		broker.answerAs(func(name string) rereadReply { return rereadReply{Name: name, Served: true} })
		if _, stderr, code := runSecretOn(t, store.stores(), "delete", "REFUSED_KEY"); code != 1 || !strings.Contains(stderr, "still serves REFUSED_KEY") {
			t.Fatalf("a delete the broker still serves: exit %d, stderr %q; want 1 saying so", code, stderr)
		}
	})
}

// TestSecretWriteExitsOneWhenTheBrokerCannotBeAsked: a write whose reread the broker refuses (here
// rate-limited) exits 1 saying the write stands and is served only from the broker's next reload.
func TestSecretWriteExitsOneWhenTheBrokerCannotBeAsked(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	onEachStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
		putSecret(t, store, policytest.Secret("SET_KEY", "ada@example.com", policy.TierAgent, "v1"))
		broker.failRereads(http.StatusTooManyRequests)
		useStdin(t, "v2")
		_, stderr, code := runSecretOn(t, store.stores(), "set", "SET_KEY")
		if code != 1 || !strings.Contains(stderr, "the write to "+store.storeName()+" ") || !strings.Contains(stderr, "stands, but the broker at ") || !strings.Contains(stderr, "RATE_LIMITED") {
			t.Fatalf("exit %d, stderr %q; want 1 saying the write to %s stands and naming the refusal", code, stderr, store.storeName())
		}
		if v := store.value(t, "SET_KEY"); v != "v2" {
			t.Fatalf("value = %q, want %q", v, "v2")
		}
	})
}

// TestSecretWritesRunUnderAnyRoleInTheBrokersAccount: a sign-in in the broker's account writes
// whatever kind of principal it is - here an assumed service role, which names no person - since
// the store's IAM, not this CLI, decides what it may write: set, retag, delete and restore write,
// and so does a create that names its owner outright. --owner me is refused under it (exit 2),
// naming --owner <email>, before a value is read or anything is written, because the role names no
// person. A sign-in in another account is still refused (exit 1), naming both accounts.
func TestSecretWritesRunUnderAnyRoleInTheBrokersAccount(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use's t.Setenv); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (main.refuseValueReads, which sets secretStdin).
	const machine = "arn:aws:sts::111122223333:assumed-role/example-service-role/session"
	t.Run("writes", func(t *testing.T) {
		local := awstest.NewLocal(awstest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
		broker := startSecretBroker(t, servedBy(local))
		stores := newTestStores(t)
		awstest.Use(t, &stores.aws, local, testAccount, machine)
		for _, step := range []struct {
			stdin string
			args  []string
		}{
			{"v2", []string{"set", "HELD_KEY"}},
			{"", []string{"retag", "HELD_KEY", "--tier", "human"}},
			{"", []string{"delete", "HELD_KEY"}},
			{"", []string{"restore", "HELD_KEY"}},
			{"v1", []string{"create", "NEW_KEY", "--owner", "Grace@Example.com", "--tier", "agent"}},
		} {
			useStdin(t, step.stdin)
			if _, stderr, code := runSecretOn(t, stores, step.args...); code != 0 {
				t.Fatalf("%v under a service role: exit %d, stderr %q; want 0", step.args, code, stderr)
			}
		}
		got := describe(t, local, "HELD_KEY")
		if got.DeletedDate != nil || awsstore.TagMap(got.Tags)[policy.TagTier] != policy.TierHuman || valueOf(t, local, "HELD_KEY") != "v2" {
			t.Fatalf("HELD_KEY after the writes: %+v, value %q; want tier human, value v2, not deleted", got, valueOf(t, local, "HELD_KEY"))
		}
		if owner := awsstore.TagMap(describe(t, local, "NEW_KEY").Tags)[policy.TagOwner]; owner != "grace@example.com" {
			t.Fatalf("NEW_KEY's owner = %q, want the email --owner named, lowercased", owner)
		}
		if rereads, _ := broker.recorded(); !slices.Equal(rereads, []string{"HELD_KEY", "HELD_KEY", "HELD_KEY", "HELD_KEY", "NEW_KEY"}) {
			t.Fatalf("rereads = %v, want one after each write", rereads)
		}
	})
	for _, args := range [][]string{{"create", "NEW_KEY", "--owner", "me", "--tier", "agent"}, {"retag", "HELD_KEY", "--owner", "me"}} {
		t.Run(args[0]+" --owner me", func(t *testing.T) {
			local := awstest.NewLocal(awstest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
			broker := startSecretBroker(t, servedBy(local))
			stores := newTestStores(t)
			awstest.Use(t, &stores.aws, local, testAccount, machine)
			refuseValueReads(t)
			_, stderr, code := runSecretOn(t, stores, args...)
			if code != exitUsageError || !strings.Contains(stderr, "--owner <email>") || !strings.Contains(stderr, "example-service-role") {
				t.Fatalf("exit %d, stderr %q; want %d naming the role and --owner <email>", code, stderr, exitUsageError)
			}
			if owner := awsstore.TagMap(describe(t, local, "HELD_KEY").Tags)[policy.TagOwner]; owner != "ada@example.com" {
				t.Fatalf("HELD_KEY's owner = %q after a refused retag", owner)
			}
			if _, err := local.DescribeSecret(context.Background(), &secretsmanager.DescribeSecretInput{SecretId: aws.String(policytest.ID("NEW_KEY"))}); err == nil {
				t.Fatal("a refused create wrote NEW_KEY")
			}
			if rereads, _ := broker.recorded(); len(rereads) != 0 {
				t.Fatalf("rereads = %v, want none", rereads)
			}
		})
	}
	t.Run("another account", func(t *testing.T) {
		local := awstest.NewLocal(awstest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
		broker := startSecretBroker(t, servedBy(local))
		stores := newTestStores(t)
		awstest.Use(t, &stores.aws, local, "999999999999", "arn:aws:sts::999999999999:assumed-role/example-service-role/session")
		_, stderr, code := runSecretOn(t, stores, "retag", "HELD_KEY", "--tier", "human")
		if code != 1 || !strings.Contains(stderr, "in account 999999999999") || !strings.Contains(stderr, "account "+testAccount) {
			t.Fatalf("exit %d, stderr %q; want 1 naming both accounts", code, stderr)
		}
		if tier := awsstore.TagMap(describe(t, local, "HELD_KEY").Tags)[policy.TagTier]; tier != policy.TierAgent {
			t.Fatalf("HELD_KEY's tier = %q after a refused retag", tier)
		}
		if rereads, _ := broker.recorded(); len(rereads) != 0 {
			t.Fatalf("rereads = %v, want none", rereads)
		}
	})
}

// TestSecretSetOrCreateWithASharedOwner: create --owner shared tags the secret shared, whoever is
// signed in, and set replaces the value of a secret already held.
func TestSecretSetOrCreateWithASharedOwner(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	local := awstest.NewLocal()
	startSecretBroker(t, servedBy(local))
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, local, testAccount, adaSignIn)
	useStdin(t, "first")
	if _, stderr, code := runSecretOn(t, stores, "create", "TEAM_KEY", "--owner", "shared", "--tier", "human"); code != 0 {
		t.Fatalf("create: exit %d, stderr %q", code, stderr)
	}
	if tags := awsstore.TagMap(describe(t, local, "TEAM_KEY").Tags); tags[policy.TagOwner] != policy.OwnerShared || tags[policy.TagTier] != policy.TierHuman {
		t.Fatalf("tags = %v, want shared and human", tags)
	}
	useStdin(t, "second\n")
	if _, stderr, code := runSecretOn(t, stores, "set", "TEAM_KEY"); code != 0 {
		t.Fatalf("set: exit %d, stderr %q", code, stderr)
	}
	if v := valueOf(t, local, "TEAM_KEY"); v != "second" {
		t.Fatalf("value = %q, want %q", v, "second")
	}
	useStdin(t, "third")
	if _, stderr, code := runSecretOn(t, stores, "create", "TEAM_KEY", "--owner", "shared", "--tier", "human"); code != 1 || !strings.Contains(stderr, "ResourceExistsException") {
		t.Fatalf("a second create of TEAM_KEY: exit %d, stderr %q; want 1 with AWS's ResourceExistsException", code, stderr)
	}
}

// TestSecretFormsSignInInTheBrokersRegion: every form loads the person's AWS sign-in pinned to the
// region the broker's settings answer; the SDK reads AWS_PROFILE (and the rest of its chain) from
// the environment itself, so the forms pass it no profile.
func TestSecretFormsSignInInTheBrokersRegion(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.startSecretBroker, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	local := awstest.NewLocal(awstest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	startSecretBroker(t, servedBy(local))
	var regions []string
	stores := newTestStores(t)
	stores.aws.Clients = func(_ context.Context, region string) (awsstore.WriterAPI, awsstore.STSAPI, []aws.CredentialSource, error) {
		regions = append(regions, region)
		return local, awstest.STS{Account: testAccount, ARN: adaSignIn}, nil, nil
	}
	useStdin(t, "v2")
	for _, args := range [][]string{{"list"}, {"set", "HELD_KEY"}, {"show", "HELD_KEY"}} {
		if _, stderr, code := runSecretOn(t, stores, args...); code != 0 {
			t.Fatalf("%v: exit %d, stderr %q", args, code, stderr)
		}
	}
	want := []string{"us-east-1", "us-east-1", "us-east-1"}
	if len(regions) != len(want) || regions[0] != want[0] || regions[1] != want[1] || regions[2] != want[2] {
		t.Fatalf("regions = %+v, want %+v", regions, want)
	}
}
