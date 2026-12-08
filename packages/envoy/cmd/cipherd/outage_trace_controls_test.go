//go:build cipher_renew_trace

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestRenewTraceBrokerFlushUsesActualObserverAndConsumer(t *testing.T) {
	// Not parallel: logtest.SetDefault captures the process logger and the hook seals the process trace.
	service := &enroll.Service{Store: storetest.Open(t)}
	const id = "00000000-0000-4000-8000-000000000001"
	if _, err := service.Renew(context.Background(), id, ""); !errors.Is(err, enroll.ErrNotLive) {
		t.Fatalf("actual Renew of absent enrollment = %v, want ErrNotLive", err)
	}
	var output bytes.Buffer
	logtest.SetDefault(t, logging.NewCloudHandler(&output))
	flushRenewalTrace()
	parsed := parseOutageTrace("actual-broker", "broker", output.String())
	if len(parsed.issues) != 0 || !parsed.footer || len(parsed.events) != 2 {
		t.Fatalf("actual observer/flush/consumer: issues=%v footer=%t events=%v", parsed.issues, parsed.footer, parsed.events)
	}
	if _, ok := parsed.event(id, parsed.events[0].ordinal, "entry"); !ok {
		t.Fatal("actual entry was not retained uniquely")
	}
	if _, ok := parsed.event(id, parsed.events[0].ordinal, "end"); !ok {
		t.Fatal("actual early return was not retained uniquely")
	}
	if _, _, ok := outageJoin([]*outageTraceLog{parsed}, id, 1, "exec"); ok {
		t.Fatal("a refused real Renew was falsely joined to an issued lease")
	}
}

// Consumer fixtures test arithmetic and uncertainty decisions, not native clocks or
// lifecycle. Producer and real-loop controls live beside the actual hook code.
const outageControlID = "00000000-0000-4000-8000-000000000002"
const outageControlExpiry int64 = 1790000000000000001

func outageControlLine(side, event, ordinal string, wall, mono int64, extra ...string) map[string]string {
	fields := map[string]string{
		"message": outageTraceMessage, "side": side, "event": event,
		"enrollment_id": outageControlID, "ordinal": ordinal,
		"wall_ns": outageNS(wall), "mono_ns": outageNS(mono),
	}
	for n := 0; n < len(extra); n += 2 {
		fields[extra[n]] = extra[n+1]
	}
	return fields
}

func outageControlOutput(side string, events ...map[string]string) string {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	for _, e := range events {
		if err := encoder.Encode(e); err != nil {
			panic(err)
		}
	}
	footer := map[string]string{"message": outageTraceMessage, "side": side, "event": "footer", "records": fmt.Sprint(len(events)), "capacity": "4096", "dropped": "0"}
	if side == "broker" {
		footer["active"] = "0"
	}
	if err := encoder.Encode(footer); err != nil {
		panic(err)
	}
	return out.String()
}

func TestRenewTraceConsumerCompletenessAndPrecision(t *testing.T) {
	t.Parallel()
	answer := outageControlLine("client", "answer", "1", outageControlExpiry, 11, "class", "ok", "expires_ns", outageNS(outageControlExpiry))
	whole := outageControlOutput("client", answer)
	good := parseOutageTrace("client", "client", whole)
	if len(good.issues) != 0 {
		t.Fatal(good.issues)
	}
	if _, event, ok := outageJoin([]*outageTraceLog{good}, outageControlID, outageControlExpiry, "answer"); !ok || event.at.wall != outageControlExpiry {
		t.Fatal("decimal-string nanoseconds lost precision above float64's exact range")
	}
	if _, _, ok := outageJoin([]*outageTraceLog{good}, outageControlID, outageControlExpiry-1, "answer"); ok {
		t.Fatal("consumer chose a nearby or float-rounded expiry")
	}
	withoutFooter := whole[:strings.LastIndex(strings.TrimSuffix(whole, "\n"), "\n")+1]
	for name, output := range map[string]string{
		"missing footer":                   withoutFooter,
		"malformed candidate":              "{\"message\":\"cipher renewal trace\",\n" + whole,
		"truncated footer":                 strings.TrimSuffix(whole, "\n"),
		"duplicate footer":                 whole + strings.SplitAfter(whole, "\n")[1],
		"duplicate JSON key":               strings.Replace(whole, `"ordinal":"1"`, `"ordinal":"2","ordinal":"1"`, 1),
		"number instead of decimal string": strings.Replace(whole, `"expires_ns":"`+outageNS(outageControlExpiry)+`"`, `"expires_ns":`+outageNS(outageControlExpiry), 1),
		"overflow":                         strings.Replace(whole, `"dropped":"0"`, `"dropped":"3"`, 1),
		"wrong count":                      strings.Replace(whole, `"records":"1"`, `"records":"2"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			parsed := parseOutageTrace("client", "client", output)
			if len(parsed.issues) == 0 {
				t.Fatal("consumer declared incomplete or malformed output usable")
			}
			if _, _, ok := outageJoin([]*outageTraceLog{parsed}, outageControlID, outageControlExpiry, "answer"); ok {
				t.Fatal("incomplete output was treated as a unique join")
			}
		})
	}
	duplicate := parseOutageTrace("client", "client", outageControlOutput("client", answer, answer))
	if _, _, ok := outageJoin([]*outageTraceLog{duplicate}, outageControlID, outageControlExpiry, "answer"); ok {
		t.Fatal("duplicate enrollment/expiry was treated as unique")
	}
	if _, ok := duplicate.event(outageControlID, 1, "answer"); ok {
		t.Fatal("duplicate ordinal/event was treated as unique")
	}
}

func outageControlBroker() string {
	var events []map[string]string
	for n := range 2 {
		ordinal := fmt.Sprint(n + 1)
		base := int64(100 + n*500)
		expires := outageControlExpiry + int64(n)*500000000
		events = append(events,
			outageControlLine("broker", "entry", ordinal, expires-40, base),
			outageControlLine("broker", "exec", ordinal, expires-10, base+30, "class", "ok", "expires_ns", outageNS(expires), "issued_wall_ns", outageNS(expires-17), "issued_mono_ns", outageNS(base+23)),
			outageControlLine("broker", "commit", ordinal, expires-3, base+37, "class", "ok"),
			outageControlLine("broker", "end", ordinal, expires-2, base+38))
	}
	return outageControlOutput("broker", events...)
}

func TestRenewTracePartialStagesAndUndrainedCallsStayUnknown(t *testing.T) {
	t.Parallel()
	whole := outageControlBroker()
	for name, output := range map[string]string{
		"active call":                strings.Replace(whole, `"active":"0"`, `"active":"1"`, 1),
		"invalid issuance precision": strings.Replace(whole, `"issued_wall_ns":"`+outageNS(outageControlExpiry-17)+`"`, `"issued_wall_ns":"9223372036854775808"`, 1),
	} {
		parsed := parseOutageTrace(name, "broker", output)
		if len(parsed.issues) == 0 {
			t.Fatalf("%s was treated as usable", name)
		}
	}
	// A valid retained Exec is independently measurable without a Commit record.
	var retained []map[string]string
	for line := range strings.Lines(whole) {
		var e map[string]string
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if e["ordinal"] == "1" && (e["event"] == "entry" || e["event"] == "exec") {
			retained = append(retained, e)
		}
	}
	partial := parseOutageTrace("partial", "broker", outageControlOutput("broker", retained...))
	var out strings.Builder
	log := func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) }
	(&outageTrace{id: outageControlID}).reportRow(log, "partial", leaseWrite{expires: time.Unix(0, outageControlExpiry), at: time.Unix(0, outageControlExpiry-1)}, &outageTraceLog{issues: []string{"no answer"}}, []*outageTraceLog{partial})
	if !strings.Contains(out.String(), "issuance-to-Exec-return (process monotonic)=7 ns") || !strings.Contains(out.String(), "issuance-to-Commit-return (includes earlier observer bookkeeping) unknown") || !strings.Contains(out.String(), "Renew_return_path=false") {
		t.Fatalf("partial-stage report invented completion or lost a valid span:\n%s", out.String())
	}
}

func TestRenewTraceUnjoinableFinalClientKeepsIndependentSubspans(t *testing.T) {
	t.Parallel()
	client := parseOutageTrace("client", "client", outageControlOutput("client",
		outageControlLine("client", "attempt", "1", outageControlExpiry-50, 1, "class", "call"),
		outageControlLine("client", "answer", "1", outageControlExpiry+1, 50, "class", "ok", "expires_ns", outageNS(outageControlExpiry)),
		outageControlLine("client", "now", "1", outageControlExpiry+4, 53),
		outageControlLine("client", "sleep", "1", outageControlExpiry+6, 55, "requested_ns", "500000000"),
		outageControlLine("client", "wake", "1", outageControlExpiry+500000006, 500000055, "class", "ok"),
		outageControlLine("client", "attempt", "2", outageControlExpiry+500000009, 500000058, "class", "call"),
		outageControlLine("client", "answer", "2", outageControlExpiry+500000020, 500000069, "class", "canceled_call_unknown")))
	broker := parseOutageTrace("broker", "broker", outageControlBroker())
	if len(client.issues) != 0 || len(broker.issues) != 0 {
		t.Fatalf("control fixtures malformed: %v %v", client.issues, broker.issues)
	}
	rows := []leaseWrite{{expires: time.Unix(0, outageControlExpiry), at: time.Unix(0, outageControlExpiry-1)}, {expires: time.Unix(0, outageControlExpiry+500000000), at: time.Unix(0, outageControlExpiry+499999999)}}
	var out strings.Builder
	(&outageTrace{id: outageControlID, cadence: rows, seen: 7}).report(func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) }, client, []*outageTraceLog{broker})
	for _, want := range []string{
		"selected row=cadence[7]", "selected row=cadence[8]", "expires_ns=" + outageNS(outageControlExpiry),
		"parsed-answer-to-actual-loop-Now (process monotonic)=3 ns",
		"requested-sleep=500000000 ns", "wake-to-next-attempt-marker (includes local token-file read and loop/observer work) (process monotonic)=3 ns",
		"cadence[8] issuance-to-Exec-return (process monotonic)=7 ns",
		"next-attempt-to-broker-entry unknown: no proven client-to-second-broker association",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("report lost %q with unjoinable second response:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "first-client chain unknown") {
		t.Fatal("unjoinable final response discarded the first-client chain")
	}
}
