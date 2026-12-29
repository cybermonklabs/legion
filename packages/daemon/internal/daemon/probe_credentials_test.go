package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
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
	}{
		{"a broker refusal with a registered code", stepped(StepTrade, fmt.Errorf("trade: %w", &cipherclient.RefusedError{Status: 400, Code: "invalid_grant", Description: echoed})),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepTrade, Kind: KindRefused, Code: "invalid_grant"}},
		{"a broker refusal with a code of its own", stepped(StepTrade, &cipherclient.RefusedError{Status: 400, Code: echoed}),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepTrade, Kind: KindRefused, CodeWithheld: true}},
		{"a broker refusal in a re-trade for Dispatch", stepped(StepWhoami, fmt.Errorf("whoami: %w", &cipherclient.RefusedError{Status: 403})),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepWhoami, Kind: KindRefused}},
		{"a broker outage", stepped(StepTrade, &cipherclient.UnavailableError{Status: 503, OAuthError: "temporarily_unavailable", Code: echoed}),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepTrade, Kind: KindOutage, Code: "temporarily_unavailable"}},
		{"a broker answer of an unexpected status", stepped(StepTrade, &cipherclient.AnswerError{}),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepTrade, Kind: KindUnexpectedStatus}},
		{"a broker token answer with a wrong member", stepped(StepTrade, &cipherclient.AnswerError{Member: "token_type"}),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepTrade, Kind: KindWrongMember, Member: MemberTokenType}},
		{"a broker token answer with a member the probe does not name", stepped(StepTrade, &cipherclient.AnswerError{Member: echoed}),
			ProbeFault{Service: ServiceSecretsBroker, Step: StepTrade, Kind: KindWrongMember}},
		{"a refused connection to Dispatch", stepped(StepWhoami, &requestFailure{service: ServiceDispatch, kind: KindUnanswered, err: &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}}),
			ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindUnanswered, Network: NetworkConnectionRefused}},
		{"a reset after Dispatch's answer started", stepped(StepWhoami, &requestFailure{service: ServiceDispatch, kind: KindAnswerInterrupted, err: fmt.Errorf("%s: %w", echoed, &net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)})}),
			ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindAnswerInterrupted, Network: NetworkReset}},
		{"an unread listener answer", stepped(StepRoleLookup, &requestFailure{service: ServiceEnvoyListener, kind: KindUnread, err: errors.New(echoed)}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindUnread}},
		{"a Dispatch refusal with a declared code", stepped(StepProjectRead, &dispatch.Error{Status: 404, Code: dispatch.ProjectNotFound, Message: echoed}),
			ProbeFault{Service: ServiceDispatch, Step: StepProjectRead, Kind: KindRefused, Code: "PROJECT_NOT_FOUND"}},
		{"a Dispatch refusal with a code of its own", stepped(StepWhoami, &dispatch.Error{Status: 403, Code: echoed, Message: echoed}),
			ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindRefused, CodeWithheld: true}},
		{"a Dispatch outage", stepped(StepWhoami, &dispatch.Error{Status: 503, Message: echoed}),
			ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindOutage}},
		{"a stored file in place of Dispatch's answer", stepped(StepWhoami, fmt.Errorf("read %s: %w", echoed, dispatch.ErrStoredFile)),
			ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindStoredFile}},
		{"a project read that names another project", stepped(StepProjectRead, dispatch.ErrSettingNamesAnotherProject),
			ProbeFault{Service: ServiceDispatch, Step: StepProjectRead, Kind: KindProjectMismatch}},
		{"a whoami of another session", stepped(StepWhoami, checkDaemonCaller(dispatch.Caller{Session: &session}, "EXAMPLE")),
			ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindSessionMismatch}},
		{"a listener refusal", stepped(StepRoleLookup, &notify.RoleLookupRefused{Status: 403, Reason: echoed}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindRefused}},
		{"a listener 200 that names no holder", stepped(StepRoleLookup, &notify.RoleLookupRefused{Status: 200, Reason: echoed}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindNoHolder}},
		{"a listener 200 that is not JSON", stepped(StepRoleLookup, &notify.RoleLookupRefused{Status: 200, Reason: echoed, Undecoded: &json.SyntaxError{Offset: 3}}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindNotJSON, Offset: 3}},
		{"a listener 404 of another reason", stepped(StepRoleLookup, &notify.RoleLookupRefused{Status: 404, Reason: echoed}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindUnexpectedReason}},
		{"a listener 404 of another shape", stepped(StepRoleLookup, &notify.UnreadableRoleLookup{Status: 404, Err: &fault.Error{Err: errors.New(echoed)}, Undecoded: &json.UnmarshalTypeError{Value: echoed, Type: reflect.TypeFor[map[string]string]()}}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindWrongShape, Wanted: reflect.TypeFor[map[string]string]()}},
		{"a listener 404 that names no error", stepped(StepRoleLookup, &notify.UnreadableRoleLookup{Status: 404, Err: &fault.Error{Err: errors.New(echoed)}}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindUnexpectedAnswer}},
		{"a listener outage", stepped(StepRoleLookup, &notify.RoleLookupOutage{Status: 503, Answer: echoed}),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindOutage}},
		{"a holder in a state the listener does not send", stepped(StepRoleLookup, errUnsentHolderState),
			ProbeFault{Service: ServiceEnvoyListener, Step: StepRoleLookup, Kind: KindUnexpectedState}},
		{"a setting", settingErr(ServiceDispatch, KindUnset, SettingDispatchURL, errors.New(echoed)),
			ProbeFault{Service: ServiceDispatch, Step: StepConfig, Kind: KindUnset, Setting: SettingDispatchURL}},
		{"a deadline", fmt.Errorf("%s: %w", echoed, context.DeadlineExceeded), ProbeFault{Kind: KindTimedOut}},
		{"a stop", fmt.Errorf("%s: %w", echoed, context.Canceled), ProbeFault{Kind: KindStopped}},
		{"an error the probe has no fact of", stepped(StepWhoami, errors.New(echoed)), ProbeFault{Service: ServiceDispatch, Step: StepWhoami}},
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
			if strings.Contains(line.String(), "madeUp") {
				t.Errorf("the refusal line %q holds a word of the answer", line.String())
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
		run.begin()
		run.answer(ServiceDispatch, 503)
		if !transient(outage) {
			t.Fatal("the probe's rule answered false where the boot's answered true")
		}
	}
	if got := strings.Count(warnings.String(), "\n"); got != 3 || strings.Contains(warnings.String(), echoed) {
		t.Errorf("the probe wrote %q, want three transient lines and no word of the answer", warnings.String())
	}
	got := run.final(fmt.Errorf("the probe was abandoned: %w", context.DeadlineExceeded))
	want := ProbeFault{Service: ServiceDispatch, Step: StepWhoami, Kind: KindOutage, Status: 503, Retries: 2}
	if *got != want {
		t.Errorf("final = %+v, want %+v", *got, want)
	}
	permanent := run.final(stepped(StepProjectRead, &dispatch.Error{Status: 403}))
	if permanent.Kind != KindRefused || permanent.Step != StepProjectRead || permanent.Retries != 0 {
		t.Errorf("final of a refusal = %+v, want the refusal itself", *permanent)
	}
	if outside := reportedTransient(t.Context(), func(error) bool { return true }); !outside(outage) {
		t.Error("the boot's rule changed outside the probe")
	}
}

func TestProbeRunKeepsTheLastAnswerUntilAnotherRequestStarts(t *testing.T) {
	t.Parallel()
	run := &probeRun{}
	run.begin()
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
	run.begin()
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
