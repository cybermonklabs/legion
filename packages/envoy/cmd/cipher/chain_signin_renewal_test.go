package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/helper"
)

const helperEnrollment = "helper-enrollment"

var helperProof = "eyJhbGciOiJFUzI1NiJ9." + base64.RawURLEncoding.EncodeToString([]byte(`{"eid":"`+helperEnrollment+`"}`)) + ".c2ln"

func liveHelperSession(t *testing.T) string {
	t.Helper()
	sock, _ := liveHelperSessionAsked(t)
	return sock
}

func liveHelperSessionAsked(t *testing.T) (string, <-chan helper.Request) {
	t.Helper()
	return fakeHelperByOp(t, map[string]helper.Response{
		"sign":         {OK: true, Proof: helperProof},
		"sign-request": {OK: true, RequestObject: "helper-request-object"},
	})
}

func signInRig(t *testing.T, binary string) (*chainRig, *chainBroker) {
	t.Helper()
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	broker.answerNotLiveAsProofInvalid()
	r := newChainRig(t, binary, broker)
	broker.pinKey("signin-enrollment", writeSignInFixture(t, r, "ada@example.com"))
	return r, broker
}

func withTheSignInsOwnClient(t *testing.T, r *chainRig) {
	t.Helper()
	r.env["AGENT_SECRETS_SIGNIN_CLIENT_ID"] = "device-client"
	r.env["AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE"] = writeLoginFile(t, "client-secret", "not-a-secret")
}

func TestASignInThisMachineCannotRenewGivesWay(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	rows := []struct {
		name              string
		setup             func(t *testing.T, r *chainRig, broker *chainBroker) (signedBy, source string)
		wantMachineTrades int
		wantSelfReads     int
	}{
		{name: "lapsed, no client, a helper session and a machine identity", setup: func(t *testing.T, r *chainRig, broker *chainBroker) (string, string) {
			broker.endEnrollment("signin-enrollment")
			r.withMetadata()
			r.env["AGENT_SECRETS_HELPER_SOCK"] = liveHelperSession(t)
			return helperEnrollment, "helper"
		}, wantSelfReads: 1},
		{name: "lapsed, another client, a helper session", setup: func(t *testing.T, r *chainRig, broker *chainBroker) (string, string) {
			broker.endEnrollment("signin-enrollment")
			r.env["AGENT_SECRETS_SIGNIN_CLIENT_ID"] = "another-device-client"
			r.env["AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE"] = writeLoginFile(t, "client-secret", "not-a-secret")
			r.env["AGENT_SECRETS_HELPER_SOCK"] = liveHelperSession(t)
			return helperEnrollment, "helper"
		}, wantSelfReads: 1},
		{name: "lapsed, no client, no helper session", setup: func(t *testing.T, r *chainRig, broker *chainBroker) (string, string) {
			broker.endEnrollment("signin-enrollment")
			r.withMetadata()
			return "machine-enrollment-1", "machine"
		}, wantMachineTrades: 1, wantSelfReads: 1},
		{name: "no enrollment yet, no client, a helper session", setup: func(t *testing.T, r *chainRig, broker *chainBroker) (string, string) {
			rewriteSignInFixture(t, r, func(record map[string]any) { delete(record, "enrollment_id") })
			r.env["AGENT_SECRETS_HELPER_SOCK"] = liveHelperSession(t)
			return helperEnrollment, "helper"
		}},
		{name: "live, no client, a helper session", setup: func(t *testing.T, r *chainRig, broker *chainBroker) (string, string) {
			r.env["AGENT_SECRETS_HELPER_SOCK"] = liveHelperSession(t)
			return "signin-enrollment", ""
		}, wantSelfReads: 1},
		{name: "live, the sign-in's own client, a helper session", setup: func(t *testing.T, r *chainRig, broker *chainBroker) (string, string) {
			withTheSignInsOwnClient(t, r)
			r.env["AGENT_SECRETS_HELPER_SOCK"] = liveHelperSession(t)
			return "signin-enrollment", ""
		}},
		{name: "live, one of the two client settings, a helper session", setup: func(t *testing.T, r *chainRig, broker *chainBroker) (string, string) {
			r.env["AGENT_SECRETS_SIGNIN_CLIENT_ID"] = "device-client"
			r.env["AGENT_SECRETS_HELPER_SOCK"] = liveHelperSession(t)
			return "signin-enrollment", ""
		}},
		{name: "live, a client secret file that cannot be read, a helper session", setup: func(t *testing.T, r *chainRig, broker *chainBroker) (string, string) {
			r.env["AGENT_SECRETS_SIGNIN_CLIENT_ID"] = "device-client"
			r.env["AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE"] = filepath.Join(t.TempDir(), "absent-client-secret")
			r.env["AGENT_SECRETS_HELPER_SOCK"] = liveHelperSession(t)
			return "signin-enrollment", ""
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r, broker := signInRig(t, binary)
			signedBy, source := row.setup(t, r, broker)

			stderr := r.mustUse()
			if got := broker.requestsSignedBy(); !slices.Equal(got, []string{signedBy}) {
				t.Fatalf("POST /v1/requests was signed by %q; want %q alone (stderr %q)", got, signedBy, stderr)
			}
			if got := len(machineExchanges(broker)); got != row.wantMachineTrades {
				t.Fatalf("the machine traded its identity %d times; want %d (stderr %q)", got, row.wantMachineTrades, stderr)
			}
			if got := broker.selfReadCount(); got != row.wantSelfReads {
				t.Fatalf("the broker answered %d reads of the sign-in's enrollment; want %d (stderr %q)", got, row.wantSelfReads, stderr)
			}
			ending := ""
			if source != "" {
				ending = "; using the " + source + " source"
			}
			assertPassedOver(t, stderr, ending)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestIdentitySourceNamesTheSourceAfterASignInThisMachineCannotRenew(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	r, broker := signInRig(t, binary)
	broker.endEnrollment("signin-enrollment")
	sock := liveHelperSession(t)
	r.env["AGENT_SECRETS_HELPER_SOCK"] = sock

	code, stdout, stderr := r.run("identity", "--source")
	if want := "helper: " + sock + fmt.Sprintf(" (a helper from before this release; its binary is /proc/%d/exe)\n", os.Getpid()); code != 0 || stdout != want {
		t.Fatalf("identity --source: exit %d, stdout %q, stderr %q; want exit 0 and stdout %q", code, stdout, stderr, want)
	}
	assertPassedOver(t, stderr, "; using the helper source")
	if broker.enrolled() != 0 || len(broker.exchanged()) != 0 {
		t.Fatalf("identity --source made %d enrollments and %d exchanges; it registers nothing", broker.enrolled(), len(broker.exchanged()))
	}
}

func TestBoundDiscoverySkipsAnEndedSignInThatCannotRenew(t *testing.T) {
	t.Parallel()
	r, broker := signInRig(t, chainBinary(t))
	broker.endEnrollment("signin-enrollment")
	sock, _ := fakeHelperByOp(t, map[string]helper.Response{
		"sign":         {OK: true, Proof: helperProof, EnrollmentID: helperEnrollment, SignerBinding: "fixture-helper"},
		"sign-request": {OK: true, RequestObject: "helper-request-object", SignerBinding: "fixture-helper"},
	})
	r.env["AGENT_SECRETS_HELPER_SOCK"] = sock

	binding, stderr := r.requireBindingReport(broker.URL(), "helper", "")
	assertPassedOver(t, stderr, "; using the helper source")
	use := append([]string{"TEST_KEY", "--identity-binding", binding}, useArgs[1:]...)
	if code, stdout, _ := r.run(use...); code != 0 || strings.TrimSpace(stdout) != fmt.Sprint(len(chainValue)) ||
		!slices.Equal(broker.requestsSignedBy(), []string{helperEnrollment}) || broker.selfReadCount() != 1 {
		t.Fatalf("the selected helper did not serve the bound grant: exit %d", code)
	}

	withTheSignInsOwnClient(t, r)
	brokerCalls := broker.callCount()
	for _, enrollment := range []string{"signin-enrollment", ""} {
		if enrollment == "" {
			rewriteSignInFixture(t, r, func(record map[string]any) { delete(record, "enrollment_id") })
		}
		r.requireBindingReport(broker.URL(), "sign-in", enrollment)
		if calls := broker.callCount() - brokerCalls; calls != 0 {
			t.Fatalf("discovery with a configured sign-in client and enrollment %q made %d broker calls, want none", enrollment, calls)
		}
	}
}

func TestAnOlderHelperServesOrdinaryGrantsButCannotBind(t *testing.T) {
	t.Parallel()
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	r := newChainRig(t, chainBinary(t), broker)
	r.env["AGENT_SECRETS_HELPER_SOCK"] = liveHelperSession(t)
	r.mustUse()
	code, stdout, stderr := r.run("identity", "--source", "--binding")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "the helper did not identify its signer") ||
		!slices.Equal(broker.requestsSignedBy(), []string{helperEnrollment}) {
		t.Fatalf("binding should refuse while ordinary use reaches the broker: exit %d", code)
	}
}

func TestAPassedOverSignInIsNamedWhenTheNextSourceFails(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	for _, row := range []struct {
		name, source string
		setup        func(t *testing.T, r *chainRig, broker *chainBroker) (refusal string)
	}{
		{name: "a stopped helper", source: "helper", setup: func(t *testing.T, r *chainRig, _ *chainBroker) string {
			socket := filepath.Join(shortTempDir(t), "absent.sock")
			r.env["AGENT_SECRETS_HELPER_SOCK"] = socket
			return socket
		}},
		{name: "a refused machine exchange", source: "machine", setup: func(_ *testing.T, r *chainRig, broker *chainBroker) string {
			r.withMetadata()
			broker.refuseExchanges()
			return "no entry lists the Google account machine@example.iam.gserviceaccount.com"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, broker := signInRig(t, binary)
			broker.endEnrollment("signin-enrollment")
			want := row.setup(t, r, broker)

			code, stdout, stderr := r.use()
			if code != 1 || stdout != "" || !strings.Contains(stderr, want) {
				t.Fatalf("the use command: exit %d, stdout %q, stderr %q; want exit 1 and stderr naming %q", code, stdout, stderr, want)
			}
			var notices []string
			for _, line := range strings.Split(stderr, "\n") {
				if strings.Contains(line, "ada@example.com") {
					notices = append(notices, line)
				}
			}
			if len(notices) != 1 {
				t.Fatalf("stderr %q; want one line that names the passed-over sign-in's person", stderr)
			}
			notice := notices[0]
			if strings.Count(notice, "ada@example.com") != 1 || !strings.HasPrefix(notice, "agent-secrets: ") ||
				!strings.Contains(notice, "AGENT_SECRETS_SIGNIN_CLIENT_ID") || !slices.Contains(strings.Fields(notice), row.source) {
				t.Fatalf("the notice %q; want it to name the person once, the client setting the sign-in cannot renew without, and the %s source", notice, row.source)
			}
			if strings.Index(stderr, want) < strings.Index(stderr, notice) {
				t.Fatalf("stderr %q; want the notice before the %s source's refusal", stderr, row.source)
			}
			if got := broker.requestsSignedBy(); len(got) != 0 {
				t.Fatalf("POST /v1/requests was signed by %q; want no request", got)
			}
		})
	}
}

func TestASignInIsPassedOverOnlyWhenItsEnrollmentIsNotLive(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	rows := []struct {
		name  string
		setup func(t *testing.T, r *chainRig, broker *chainBroker)
		want  []string
	}{
		{name: "one of the two client settings", setup: func(t *testing.T, r *chainRig, broker *chainBroker) {
			broker.endEnrollment("signin-enrollment")
			r.env["AGENT_SECRETS_SIGNIN_CLIENT_ID"] = "device-client"
		}, want: []string{"AGENT_SECRETS_SIGNIN_CLIENT_ID", "AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE"}},
		{name: "the enrollment read refused otherwise", setup: func(t *testing.T, r *chainRig, broker *chainBroker) {
			broker.pinKey("signin-enrollment", "a-key-the-sign-in-does-not-hold")
		}, want: []string{"AGENT_SECRETS_URL", "ada@example.com", "GET /v1/enrollments/self", "key is not the enrolled key"}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r, broker := signInRig(t, binary)
			sock, asked := liveHelperSessionAsked(t)
			r.env["AGENT_SECRETS_HELPER_SOCK"] = sock
			row.setup(t, r, broker)

			code, stdout, stderr := r.use()
			if ops := drainOps(asked); len(ops) != 0 {
				t.Fatalf("the chain asked the helper %v (stderr %q); want no question, since a sign-in that is not passed over stops the chain before the helper", ops, stderr)
			}
			if code != 1 || stdout != "" {
				t.Fatalf("the use command: exit %d, stdout %q, stderr %q; want exit 1", code, stdout, stderr)
			}
			for _, want := range row.want {
				if !strings.Contains(stderr, want) {
					t.Fatalf("stderr %q; want it to say %q", stderr, want)
				}
			}
			if got := broker.requestsSignedBy(); slices.Contains(got, helperEnrollment) {
				t.Fatalf("POST /v1/requests was signed by %q; the helper must not sign after a broken sign-in", got)
			}
		})
	}
}

func plainRenewSignInRefusal(person string) string {
	return "agent-secrets renew: this is " + person + "'s sign-in. Their own agent-secrets commands keep it renewed by starting agent-secrets renew --sign-in. agent-secrets renew is for agent boxes and pods.\n"
}

func TestRenewRefusesAnEndedSignInAndActsAsNoOtherSession(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	r, broker := signInRig(t, binary)
	broker.endEnrollment("signin-enrollment")
	r.withMetadata()
	r.env["AGENT_SECRETS_HELPER_SOCK"] = liveHelperSession(t)

	c := startCall(t, r.command("renew"))
	want := plainRenewSignInRefusal("ada@example.com")
	if code, stderr := c.end(t), c.stderr.String(); code != 1 || stderr != want {
		t.Fatalf("renew: exit %d, stderr %q; want exit 1 and %q", code, stderr, want)
	}
	if calls := broker.callCount(); calls != 0 {
		t.Fatalf("renew made %d broker calls, including %d enrollments, %d exchanges and %d self reads; want none",
			calls, broker.enrolled(), len(broker.exchanged()), broker.selfReadCount())
	}
}

func TestASecretFormsRereadPassesOverASignInThisMachineCannotRenew(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at chain_signin_renewal_test.go:296); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
	for _, row := range []struct {
		name     string
		signedBy string
		setup    func(t *testing.T, state string)
	}{
		{name: "a helper session", signedBy: helperEnrollment, setup: func(t *testing.T, _ string) {
			t.Setenv("AGENT_SECRETS_HELPER_SOCK", liveHelperSession(t))
		}},
		{name: "a cached machine session", signedBy: "cached-enrollment", setup: func(t *testing.T, state string) {
			writeSessionFiles(t, filepath.Join(state, "agent-secrets", "machine"), "cached-enrollment")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			onEachStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
				withNoBrokerIdentity(t)
				broker.endEnrollment("signin-enrollment")
				writeSignInFixture(t, &chainRig{t: t, home: os.Getenv("HOME"), state: os.Getenv("XDG_STATE_HOME")}, "ada@example.com")
				t.Setenv("AGENT_SECRETS_SIGNIN_CLIENT_ID", "")
				t.Setenv("AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE", "")
				row.setup(t, os.Getenv("XDG_STATE_HOME"))
				useStdin(t, "v1")

				stdout, stderr, code := runSecretOn(t, store.stores(), "create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "agent")
				if code != 0 || !strings.Contains(stdout, "broker: serving NEW_KEY from ") {
					t.Fatalf("create beside a dead sign-in: exit %d, stdout %q, stderr %q; want 0 and the broker serving NEW_KEY", code, stdout, stderr)
				}
				if signers, unsigned := broker.rereadSigners(), broker.rereadUnsigned(); !slices.Equal(signers, []string{row.signedBy}) || len(unsigned) != 0 {
					t.Fatalf("the rereads were signed by %v, and %v went with no proof; want one, signed by %s", signers, unsigned, row.signedBy)
				}
				if strings.Contains(stderr, "; using the ") || strings.Contains(stderr, "; tried the ") {
					t.Fatalf("stderr %q; the reread writes no line about the sign-in it passed over", stderr)
				}
			})
		})
	}
}

func assertPassedOver(t *testing.T, stderr, ending string) int {
	t.Helper()
	var notices []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.Contains(line, "sign-in holds no live enrollment") {
			notices = append(notices, line)
		}
	}
	if ending == "" {
		if len(notices) != 0 {
			t.Fatalf("stderr %q passes over a sign-in it should not", stderr)
		}
		return -1
	}
	if len(notices) != 1 {
		t.Fatalf("stderr %q; want one line that passes over the sign-in", stderr)
	}
	line := notices[0]
	if strings.Count(line, "ada@example.com") != 1 {
		t.Fatalf("the notice %q names the person %d times; want once", line, strings.Count(line, "ada@example.com"))
	}
	for _, want := range []string{"agent-secrets: ", "this machine cannot renew it: "} {
		if !strings.Contains(line, want) {
			t.Fatalf("the notice %q does not say %q", line, want)
		}
	}
	if !strings.HasSuffix(line, ending) {
		t.Fatalf("the notice %q does not end %q", line, ending)
	}
	if strings.Contains(stderr, "registering this session again") {
		t.Fatalf("stderr %q; the sign-in was registered again instead of passed over", stderr)
	}
	return strings.Index(stderr, line)
}

func rewriteSignInFixture(t *testing.T, r *chainRig, edit func(record map[string]any)) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(r.state, "agent-secrets", "signins", "*.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("the rig's sign-in records: %v, %v; want one", paths, err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	edit(record)
	if data, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths[0], data, 0o600); err != nil {
		t.Fatal(err)
	}
}
