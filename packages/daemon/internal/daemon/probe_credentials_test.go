package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

// echoed is a word a service chose in its answer, which no field of a fault may carry.
const echoed = "madeUpEchoedWord0123"

func TestFaultOfReadsTypedFactsAndNoText(t *testing.T) {
	t.Parallel()
	session := "session\n" + echoed
	for _, tc := range []struct {
		name string
		err  error
		want ProbeFault
		line string
	}{
		{"a broker refusal with a registered code", stepped(StepTrade, fmt.Errorf("trade: %w", &cipherclient.RefusedError{Status: 400, Code: "invalid_grant", Description: echoed})),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepTrade, Kind: KindRefused, Code: "invalid_grant"},
			"legion probe-credentials: refused service=secrets-broker step=trade kind=refused code=invalid_grant\n"},
		{"a broker refusal with a code of its own", stepped(StepTrade, &cipherclient.RefusedError{Status: 400, Code: echoed}),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepTrade, Kind: KindRefused, CodeWithheld: true},
			"legion probe-credentials: refused service=secrets-broker step=trade kind=refused code=(not-printed)\n"},
		{"a broker refusal in a re-trade for Dispatch", stepped(StepWhoami, fmt.Errorf("whoami: %w", &cipherclient.RefusedError{Status: 403})),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepWhoami, Kind: KindRefused},
			"legion probe-credentials: refused service=secrets-broker step=whoami kind=refused\n"},
		{"a broker outage", stepped(StepTrade, &cipherclient.UnavailableError{Status: 503, OAuthError: "temporarily_unavailable", Code: echoed}),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepTrade, Kind: KindOutage, Code: "temporarily_unavailable"},
			"legion probe-credentials: refused service=secrets-broker step=trade kind=outage code=temporarily_unavailable\n"},
		{"a broker answer of an unexpected status", stepped(StepTrade, &cipherclient.AnswerError{}),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepTrade, Kind: KindUnexpectedStatus},
			"legion probe-credentials: refused service=secrets-broker step=trade kind=unexpected-status\n"},
		{"a broker token answer with a wrong member", stepped(StepTrade, &cipherclient.AnswerError{Member: "token_type"}),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepTrade, Kind: KindWrongMember, Member: MemberTokenType},
			"legion probe-credentials: refused service=secrets-broker step=trade kind=wrong-member member=token_type\n"},
		{"a broker token answer with a member the probe does not name", stepped(StepTrade, &cipherclient.AnswerError{Member: echoed}),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepTrade, Kind: KindWrongMember},
			"legion probe-credentials: refused service=secrets-broker step=trade kind=wrong-member\n"},
		{"a refused connection to Dispatch", stepped(StepWhoami, &requestFailure{service: ServiceDispatch, kind: KindUnanswered, err: &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}}),
			ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindUnanswered, Network: NetworkConnectionRefused},
			"legion probe-credentials: refused service=dispatch step=whoami kind=unanswered network=connection-refused\n"},
		{"a reset after Dispatch's answer started", stepped(StepWhoami, &requestFailure{service: ServiceDispatch, kind: KindAnswerInterrupted, err: fmt.Errorf("%s: %w", echoed, &net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)})}),
			ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindAnswerInterrupted, Network: NetworkReset},
			"legion probe-credentials: refused service=dispatch step=whoami kind=answer-interrupted network=reset\n"},
		{"an unread listener answer", stepped(StepRoleLookup, &requestFailure{service: ServiceEnvoyListener, kind: KindUnread, err: errors.New(echoed)}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindUnread},
			"legion probe-credentials: refused service=envoy-listener step=role-lookup kind=unread\n"},
		{"a Dispatch refusal with a declared code", stepped(StepProjectRead, &dispatch.Error{Status: 404, Code: dispatch.ProjectNotFound, Message: echoed}),
			ProbeFault{Service: ServiceDispatch, Step: StepProjectRead, Kind: KindRefused, Code: "PROJECT_NOT_FOUND"},
			"legion probe-credentials: refused service=dispatch step=project-read kind=refused code=PROJECT_NOT_FOUND\n"},
		{"a Dispatch refusal with a code of its own", stepped(StepWhoami, &dispatch.Error{Status: 403, Code: echoed, Message: echoed}),
			ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindRefused, CodeWithheld: true},
			"legion probe-credentials: refused service=dispatch step=whoami kind=refused code=(not-printed)\n"},
		{"a Dispatch outage", stepped(StepWhoami, &dispatch.Error{Status: 503, Message: echoed}),
			ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindOutage},
			"legion probe-credentials: refused service=dispatch step=whoami kind=outage\n"},
		{"a stored file in place of Dispatch's answer", stepped(StepWhoami, fmt.Errorf("read %s: %w", echoed, dispatch.ErrStoredFile)),
			ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindStoredFile},
			"legion probe-credentials: refused service=dispatch step=whoami kind=stored-file\n"},
		{"a project read that names another project", stepped(StepProjectRead, dispatch.ErrSettingNamesAnotherProject),
			ProbeFault{Service: ServiceDispatch, Step: StepProjectRead, Kind: KindProjectMismatch},
			"legion probe-credentials: refused service=dispatch step=project-read kind=project-mismatch\n"},
		{"a whoami of another session", stepped(StepWhoami, checkDaemonCaller(dispatch.Caller{Session: &session}, "EXAMPLE")),
			ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindSessionMismatch},
			"legion probe-credentials: refused service=dispatch step=whoami kind=session-mismatch\n"},
		{"a listener refusal", stepped(StepRoleLookup, &notify.RoleLookupRefused{Status: 403, Reason: echoed}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindRefused},
			"legion probe-credentials: refused service=envoy-listener step=role-lookup kind=refused\n"},
		{"a listener 200 that names no holder", stepped(StepRoleLookup, &notify.RoleLookupRefused{Status: 200, Reason: echoed}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindNoHolder},
			"legion probe-credentials: refused service=envoy-listener step=role-lookup kind=no-holder\n"},
		{"a listener 200 that is not JSON", stepped(StepRoleLookup, &notify.RoleLookupRefused{Status: 200, Reason: echoed, Undecoded: &json.SyntaxError{Offset: 3}}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindNotJSON, Offset: 3},
			"legion probe-credentials: refused service=envoy-listener step=role-lookup kind=not-json offset=3\n"},
		{"a listener 404 of another reason", stepped(StepRoleLookup, &notify.RoleLookupRefused{Status: 404, Reason: echoed}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindUnexpectedReason},
			"legion probe-credentials: refused service=envoy-listener step=role-lookup kind=unexpected-reason\n"},
		{"a listener 404 of another shape", stepped(StepRoleLookup, &notify.UnreadableRoleLookup{Status: 404, Err: &fault.Error{Err: errors.New(echoed)}, Undecoded: &json.UnmarshalTypeError{Value: echoed, Type: reflect.TypeFor[map[string]string]()}}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindWrongShape, Wanted: reflect.TypeFor[map[string]string]()},
			"legion probe-credentials: refused service=envoy-listener step=role-lookup kind=wrong-shape wanted=map[string]string\n"},
		{"a listener 404 that names no error", stepped(StepRoleLookup, &notify.UnreadableRoleLookup{Status: 404, Err: &fault.Error{Err: errors.New(echoed)}}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindUnexpectedAnswer},
			"legion probe-credentials: refused service=envoy-listener step=role-lookup kind=unexpected-answer\n"},
		{"a listener outage", stepped(StepRoleLookup, &notify.RoleLookupOutage{Status: 503, Answer: echoed}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindOutage},
			"legion probe-credentials: refused service=envoy-listener step=role-lookup kind=outage\n"},
		{"a holder in a state the listener does not send", stepped(StepRoleLookup, errUnsentHolderState),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindUnexpectedState},
			"legion probe-credentials: refused service=envoy-listener step=role-lookup kind=unexpected-state\n"},
		{"a setting", settingErr(ServiceDispatch, KindUnset, SettingDispatchURL, errors.New(echoed)),
			ProbeFault{Service: ServiceDispatch, Step: StepConfig, Kind: KindUnset, Setting: SettingDispatchURL},
			"legion probe-credentials: refused service=dispatch step=config kind=unset setting=dispatch_url\n"},
		{"a deadline", fmt.Errorf("%s: %w", echoed, context.DeadlineExceeded), ProbeFault{Kind: KindTimedOut},
			"legion probe-credentials: refused service=unknown step=unknown kind=timed-out\n"},
		{"a stop", fmt.Errorf("%s: %w", echoed, context.Canceled), ProbeFault{Kind: KindStopped},
			"legion probe-credentials: refused service=unknown step=unknown kind=stopped\n"},
		{"an error the probe has no fact of", stepped(StepWhoami, errors.New(echoed)), ProbeFault{Service: ServiceDispatch, Step: StepWhoami},
			"legion probe-credentials: refused service=dispatch step=whoami kind=other\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := faultOf(tc.err)
			if got != tc.want {
				t.Errorf("faultOf = %+v, want %+v", got, tc.want)
			}
			var line bytes.Buffer
			if err := got.WriteRefusal(&line); err != nil {
				t.Fatal(err)
			}
			if got := line.String(); got != tc.line {
				t.Errorf("refusal line = %q, want %q", got, tc.line)
			}
		})
	}
}

// fields is a line of the probe as its verb and its key=value fields.
func fields(t *testing.T, line string) (string, map[string]string) {
	t.Helper()
	rest, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "legion probe-credentials: ")
	if !ok || strings.Contains(rest, "\n") {
		t.Fatalf("%q is not one line of the probe's refusals", line)
	}
	words := strings.Split(rest, " ")
	found := map[string]string{}
	for _, word := range words[1:] {
		key, value, ok := strings.Cut(word, "=")
		if !ok {
			t.Fatalf("%q in %q is no key=value field", word, line)
		}
		found[key] = value
	}
	return words[0], found
}

func TestProbeFaultWritesEachFieldItHolds(t *testing.T) {
	t.Parallel()
	full := ProbeFault{
		Service: ServiceSecretsBroker, Step: StepTrade, Kind: KindNotJSON, Status: 400, Code: "invalid_grant", Offset: 7,
		Wanted: reflect.TypeFor[struct{ A int }](), Network: NetworkDNS, Member: MemberExpiresIn, Setting: SettingBrokerURL, Retries: 2,
	}
	var line bytes.Buffer
	if err := full.WriteTransient(&line); err != nil {
		t.Fatal(err)
	}
	verb, got := fields(t, line.String())
	want := map[string]string{
		"service": "secrets-broker", "step": "trade", "kind": "not-json", "status": "400",
		"code": "invalid_grant", "offset": "7", "wanted": "struct{Aint}", "network": "dns",
		"member": "expires_in", "setting": "AGENT_SECRETS_URL", "retries": "2",
	}
	if verb != "transient" || !reflect.DeepEqual(got, want) {
		t.Errorf("WriteTransient wrote %s %v, want transient %v", verb, got, want)
	}

	line.Reset()
	withheld := ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindRefused, Status: 403, CodeWithheld: true}
	if err := withheld.WriteRefusal(&line); err != nil {
		t.Fatal(err)
	}
	verb, got = fields(t, line.String())
	want = map[string]string{"service": "dispatch", "step": "whoami", "kind": "refused", "status": "403", "code": "(not-printed)"}
	if verb != "refused" || !reflect.DeepEqual(got, want) {
		t.Errorf("WriteRefusal wrote %s %v, want refused %v", verb, got, want)
	}
}

func TestEachEnumeratedValueHasItsOwnName(t *testing.T) {
	t.Parallel()
	for name, values := range map[string][]string{"service": services[:], "step": steps[:], "kind": kinds[:], "network": networks[:], "member": members[:], "setting": settings[:], "holder state": holderStates[:]} {
		seen := map[string]bool{}
		for i, value := range values {
			if value == "" || strings.ContainsAny(value, " =\n") || seen[value] {
				t.Errorf("%s %d is named %q: each needs a name of its own with no space, = or newline", name, i, value)
			}
			seen[value] = true
		}
	}
}

func TestTheProbeRefusesWithTheLastRetriedFaultAtItsDeadline(t *testing.T) {
	t.Parallel()
	var warnings bytes.Buffer
	run := &probeRun{sent: &presentedCredentials{}, warnings: &warnings}
	ctx := context.WithValue(t.Context(), probeRunKey{}, run)
	transient := reportedTransient(ctx, func(error) bool { return true })
	outage := stepped(StepWhoami, &dispatch.Error{Status: 503, Message: echoed})
	for range 3 {
		run.begin(StepWhoami)
		run.answer(ServiceDispatch, 503)
		if !transient(outage) {
			t.Fatal("the probe's rule answered false where the boot's answered true")
		}
	}
	const wantWarnings = "legion probe-credentials: transient service=dispatch step=whoami kind=outage status=503\n" +
		"legion probe-credentials: transient service=dispatch step=whoami kind=outage status=503\n" +
		"legion probe-credentials: transient service=dispatch step=whoami kind=outage status=503\n"
	if warnings.String() != wantWarnings {
		t.Errorf("the probe wrote %q, want %q", warnings.String(), wantWarnings)
	}
	got := run.final(fmt.Errorf("the probe was abandoned: %w", context.DeadlineExceeded))
	want := ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindOutage, Status: 503, Retries: 2}
	if *got != want {
		t.Errorf("final = %+v, want %+v", *got, want)
	}
	assertProbeRefusal(t, got, "legion probe-credentials: refused service=dispatch step=whoami kind=outage status=503 retries=2\n")
	run.begin(StepProjectRead)
	permanent := run.final(stepped(StepProjectRead, &dispatch.Error{Status: 403}))
	if permanent.Kind != KindRefused || permanent.Step != StepProjectRead || permanent.Retries != 0 {
		t.Errorf("final of a refusal = %+v, want the refusal itself", *permanent)
	}
	assertProbeRefusal(t, permanent, "legion probe-credentials: refused service=dispatch step=project-read kind=refused\n")
	if outside := reportedTransient(t.Context(), func(error) bool { return true }); !outside(outage) {
		t.Error("the boot's rule changed outside the probe")
	}
}

func assertProbeRefusal(t *testing.T, fault *ProbeFault, want string) {
	t.Helper()
	var line bytes.Buffer
	if err := fault.WriteRefusal(&line); err != nil {
		t.Fatal(err)
	}
	if got := line.String(); got != want {
		t.Errorf("refusal line = %q, want %q", got, want)
	}
}

type probeRoundTripFunc func(*http.Request) (*http.Response, error)

func (f probeRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type probeBodyReadFunc func([]byte) (int, error)

func (f probeBodyReadFunc) Read(p []byte) (int, error) { return f(p) }

func TestProbeRequestFaultUsesTheRequestContext(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, line string
		body       bool
		end        func(context.Context) (context.Context, func())
	}{
		{"deadline during body", "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=timed-out status=200\n", true, func(ctx context.Context) (context.Context, func()) {
			ctx, cancel := context.WithTimeout(ctx, time.Second)
			return ctx, func() {
				<-ctx.Done()
				cancel()
			}
		}},
		{"stop during body", "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=stopped status=200\n", true, func(ctx context.Context) (context.Context, func()) {
			ctx, cancel := context.WithCancel(ctx)
			return ctx, func() { cancel() }
		}},
		{"stop during headers", "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=stopped\n", false, func(ctx context.Context) (context.Context, func()) {
			ctx, cancel := context.WithCancel(ctx)
			return ctx, func() { cancel() }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				run := &probeRun{sent: &presentedCredentials{}}
				ctx, end := tc.end(context.WithValue(t.Context(), probeRunKey{}, run))
				base := probeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					read := func([]byte) (int, error) {
						end()
						return 0, io.ErrUnexpectedEOF
					}
					if !tc.body {
						if hook := httptrace.ContextClientTrace(req.Context()).GotFirstResponseByte; hook != nil {
							hook()
						}
						_, err := read(nil)
						return nil, err
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(probeBodyReadFunc(read))}, nil
				})
				request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://listener.example.test", nil)
				if err != nil {
					t.Fatal(err)
				}
				response, err := run.sent.transport(ServiceEnvoyListener, base).RoundTrip(request)
				if err == nil {
					defer response.Body.Close()
					_, err = io.ReadAll(response.Body)
				}
				got := run.fault(stepped(StepRoleLookup, err))
				assertProbeRefusal(t, &got, tc.line)
			})
		})
	}
}

func TestProbeRunKeepsTheLastAnswerUntilAnotherRequestStarts(t *testing.T) {
	t.Parallel()
	run := &probeRun{}
	run.begin(StepWhoami)
	run.asked(ServiceDispatch)
	run.answer(ServiceDispatch, 401)
	run.asked(ServiceSecretsBroker)
	run.answer(ServiceSecretsBroker, 200)
	err := stepped(StepWhoami, errors.New("failed before the Dispatch transport"))
	write := func() string {
		t.Helper()
		var out bytes.Buffer
		if err := run.fault(err).WriteRefusal(&out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got, want := write(), "legion probe-credentials: refused service=dispatch step=whoami kind=other status=401\n"; got != want {
		t.Errorf("after an error before the next request, got %q, want %q", got, want)
	}
	run.asked(ServiceDispatch)
	if got, want := write(), "legion probe-credentials: refused service=dispatch step=whoami kind=other\n"; got != want {
		t.Errorf("after a new request started, got %q, want %q", got, want)
	}
	run.answer(ServiceDispatch, 200)
	run.begin(StepWhoami)
	if got, want := write(), "legion probe-credentials: refused service=dispatch step=whoami kind=other\n"; got != want {
		t.Errorf("after a new attempt started, got %q, want %q", got, want)
	}
}

func TestTheReportWithholdsASessionThatOverlapsACredential(t *testing.T) {
	t.Parallel()
	sent := &presentedCredentials{}
	sent.add("Zq81xVb4Lk0pRt7Wm2")
	for value, want := range map[string]bool{
		"legion-daemon-EXAMPLE": false, "Zq81xVb4Lk0pRt7Wm2": true, "daemon-Zq81xVb4-x": true, "daemon-Zq81xVb-x": false, "Zq81": true, "": false,
	} {
		if got := sent.overlaps(value); got != want {
			t.Errorf("overlaps(%q) = %t, want %t", value, got, want)
		}
	}
	var out bytes.Buffer
	report := CredentialProbeReport{DispatchSessionWithheld: true, DispatchStatus: 200, ListenerStatus: 200, ListenerHeld: true, ListenerHolderState: HolderUnresponsive}
	if _, err := report.WriteTo(&out); err != nil {
		t.Fatal(err)
	}
	const want = "probe-credentials: passed service=dispatch credential=broker status=200 session=withheld\n" +
		"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=unresponsive\n"
	if out.String() != want {
		t.Errorf("the report wrote %q, want %q", out.String(), want)
	}
}

func TestCredentialProbePrintedDropsAnUnsafeReplacement(t *testing.T) {
	t.Parallel()
	probe := NewCredentialProbe(nil, 30*time.Second)
	probe.sent.add("credential")
	probe.sent.add("output")
	var out bytes.Buffer
	const line = "credential\nsafe line\n"
	if n, err := io.WriteString(probe.Printed(&out), line); n != len(line) || err != nil {
		t.Fatalf("Printed.Write = %d, %v, want %d, nil", n, err, len(line))
	}
	if got := out.String(); got != "safe line\n" {
		t.Errorf("Printed wrote %q, want only the safe line", got)
	}
}

func TestCredentialProbePrintedWithholdsEachFormOfAHeldCredential(t *testing.T) {
	t.Parallel()
	const credential = "made-up/held+credential&<0123>"
	var lower, upper, escapedLower, escapedUpper strings.Builder
	for _, b := range []byte(credential) {
		fmt.Fprintf(&lower, "%%%02x", b)
		fmt.Fprintf(&upper, "%%%02X", b)
	}
	for _, r := range credential {
		fmt.Fprintf(&escapedLower, `\u%04x`, r)
		fmt.Fprintf(&escapedUpper, `\u%04X`, r)
	}
	inJSON, err := json.Marshal(credential)
	if err != nil {
		t.Fatal(err)
	}
	forms := map[string]string{
		"as it is": credential, "query-escaped": url.QueryEscape(credential), "path-escaped": url.PathEscape(credential),
		"each byte percent-encoded in lower case": lower.String(), "each byte percent-encoded in upper case": upper.String(),
		"each character \\u-escaped in lower case": escapedLower.String(), "each character \\u-escaped in upper case": escapedUpper.String(),
		"Go-quoted": strconv.Quote(credential), "JSON-quoted": string(inJSON), "Go-quoted percent-encoded": strconv.Quote(upper.String()),
		"Go-quoted \\u-escaped": strconv.Quote(escapedLower.String()),
	}
	probe := NewCredentialProbe(nil, 30*time.Second)
	probe.sent.add(credential)
	for name, form := range forms {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			line := "the service answered " + form + " and stopped\n"
			if _, err := probe.Printed(&out).Write([]byte(line)); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), form) || !strings.HasPrefix(out.String(), "the service answered ") || !strings.HasSuffix(out.String(), " and stopped\n") {
				t.Errorf("Printed wrote %q for %q, want the line with the credential withheld", out.String(), line)
			}
		})
	}
	t.Run("a line that holds no credential", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		const line = "the service answered nothing held\n"
		if _, err := probe.Printed(&out).Write([]byte(line)); err != nil || out.String() != line {
			t.Errorf("Printed wrote %q (%v), want %q as it is", out.String(), err, line)
		}
	})
}
