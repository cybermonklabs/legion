package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const outageTraceMessage = "cipher renewal trace"

func outageBrokerCommand() cmdtest.Command {
	c := brokerWithTestTimeUnitCommand()
	c.Name = "cipherd-outage-renew-trace"
	c.Flags = []string{"-tags", "cipher_test_time_unit,cipher_renew_trace"}
	return c
}

func outageAgentSecretsCommand() cmdtest.Command {
	c := agentSecretsCommand()
	c.Name = "agent-secrets-outage-renew-trace"
	c.Flags = []string{"-tags", "cipher_test_time_unit,cipher_renew_trace"}
	return c
}

// The test-goroutine defer runs even through Fatal/Goexit, before cmdtest's kill
// cleanups and before its database closes. No diagnostic changes the test verdict.
// The exact rows are copied before their original guards, never read again here.
type outageTrace struct {
	brokers             []*brokerProcess
	renewer             *cmdtest.Process
	db                  *pgx.Conn
	id                  string
	cadence             []leaseWrite
	restart             *leaseWrite
	seen, renewedBefore int
}

func (o *outageTrace) probeOffsets(t *testing.T, phase string) {
	if o.db == nil {
		t.Logf("renew-trace DB offset %s unknown: no connection", phase)
		return
	}
	left, err := testwait.Left(t, testwait.CleanupShare)
	if err != nil {
		t.Logf("renew-trace DB offset %s unknown: teardown allowance exhausted", phase)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), min(testwait.CleanupShare, left))
	defer cancel()
	for n := range 3 {
		t0 := time.Now()
		var p time.Time
		err := o.db.QueryRow(ctx, `select clock_timestamp()`).Scan(&p)
		t1 := time.Now()
		if err != nil {
			t.Logf("renew-trace DB offset %s probe=%d unknown: probe unavailable", phase, n)
			return
		}
		t.Logf("renew-trace DB offset %s probe=%d t0_ns=%s p_ns=%s t1_ns=%s p_minus_t1_ns=%s p_minus_t0_ns=%s width_ns=%s: bracket assumes stable database-minus-host offset; not an exact offset",
			phase, n, outageNS(t0.UnixNano()), outageNS(p.UnixNano()), outageNS(t1.UnixNano()),
			outageNS(p.Sub(t1).Nanoseconds()), outageNS(p.Sub(t0).Nanoseconds()), outageNS(t1.Sub(t0).Nanoseconds()))
	}
}

func outageSignal(p *cmdtest.Process) {
	if p == nil {
		return
	}
	select {
	case <-p.Exited:
		return
	default:
		_ = p.Cmd.Process.Signal(syscall.SIGTERM)
	}
}

func outageDrain(t *testing.T, p *cmdtest.Process, bound time.Duration) bool {
	if p == nil {
		return false
	}
	select {
	case <-p.Exited:
		return true
	default:
	}
	// Keep room for the original cleanups. Left returns an error, never Fatal.
	left, err := testwait.Left(t, testwait.CleanupShare)
	if err != nil {
		bound = 0
	} else {
		bound = min(bound, left)
	}
	_, drained := testwait.Within(p.Exited, max(0, bound))
	return drained
}

func (o *outageTrace) drain(t *testing.T) {
	outageSignal(o.renewer)
	clientDrained := outageDrain(t, o.renewer, testwait.CleanupShare)
	for _, p := range o.brokers {
		outageSignal(p.Process)
	}
	var brokers []*outageTraceLog
	for n, p := range o.brokers {
		drained := outageDrain(t, p.Process, stopGrace)
		log := captureOutageTrace(t, fmt.Sprintf("broker-%d", n+1), "broker", p.Log(), drained)
		if len(recordsWith(p.Log(), "broker: shutdown", nil)) != 0 {
			log.issues = append(log.issues, "HTTP shutdown did not report a clean drain")
		}
		brokers = append(brokers, log)
	}
	client := &outageTraceLog{name: "client", side: "client", issues: []string{"process was not started"}}
	if o.renewer != nil {
		client = captureOutageTrace(t, "client", "client", o.renewer.Output.String(), clientDrained)
	}
	// A probe is outside renewal spans only once all observed children exited.
	allDrained := clientDrained || o.renewer == nil
	for _, log := range brokers {
		allDrained = allDrained && log.drained
	}
	if allDrained {
		o.probeOffsets(t, "teardown")
	} else {
		t.Log("renew-trace teardown offsets unknown: observed child output was not drained")
	}
	o.report(t.Logf, client, brokers)
}

func captureOutageTrace(t *testing.T, name, side, output string, drained bool) *outageTraceLog {
	// Preserve producer bytes in go-test JSON, including malformed trace candidates
	// and footers. Derived summaries alone cannot support independent attribution.
	for line := range strings.Lines(output) {
		if strings.Contains(line, outageTraceMessage) {
			t.Logf("renew-trace raw %s: %s", name, strings.TrimSuffix(line, "\n"))
		}
	}
	log := parseOutageTrace(name, side, output)
	log.drained = drained
	if !drained {
		log.issues = append(log.issues, "teardown allowance expired: output and late stages unknown")
	}
	return log
}

type outagePoint struct {
	wall int64
	mono *int64
}

type outageEvent struct {
	id, event, class   string
	ordinal            uint64
	at, issued         outagePoint
	expires, requested *int64
}

type outageTraceLog struct {
	name, side      string
	events          []outageEvent
	issues          []string
	footer, drained bool
}

func outageNS(n int64) string { return strconv.FormatInt(n, 10) }

func outageInteger(fields map[string]any, key string) (int64, bool) {
	s, ok := fields[key].(string)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && outageNS(n) == s
}

func outageNatural(fields map[string]any, key string) (uint64, bool) {
	s, ok := fields[key].(string)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil && strconv.FormatUint(n, 10) == s
}

func outageReadPoint(fields map[string]any, prefix string) (outagePoint, bool) {
	wall, ok := outageInteger(fields, prefix+"wall_ns")
	p := outagePoint{wall: wall}
	if text, exists := fields[prefix+"mono_ns"]; exists && text != "" {
		n, valid := outageInteger(fields, prefix+"mono_ns")
		if !valid {
			return p, false
		}
		p.mono = &n
	}
	return p, ok
}

// logRecord/recordsWith remain the log interface. This extra read rejects duplicate
// JSON keys that encoding/json otherwise silently replaces with their last value.
func outageUniqueFields(line string) bool {
	d := json.NewDecoder(strings.NewReader(line))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		token, err = d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return false
		}
	}
	if _, err := d.Token(); err != nil {
		return false
	}
	return d.Decode(new(any)) == io.EOF
}

func parseOutageTrace(name, side, output string) *outageTraceLog {
	log := &outageTraceLog{name: name, side: side}
	for line := range strings.Lines(output) {
		fields, valid := logRecord(line)
		candidate := strings.Contains(line, outageTraceMessage)
		if !valid || fields["message"] != outageTraceMessage {
			if candidate {
				log.issues = append(log.issues, "malformed trace line")
			}
			continue
		}
		if !strings.HasSuffix(line, "\n") || !outageUniqueFields(line) || fields["side"] != side {
			log.issues = append(log.issues, "truncated, duplicate-field or wrong-side trace line")
			continue
		}
		if log.footer {
			log.issues = append(log.issues, "trace after footer or duplicate footer")
		}
		if fields["event"] == "footer" {
			log.footer = true
			n, nOK := outageNatural(fields, "records")
			capacity, cOK := outageNatural(fields, "capacity")
			dropped, dOK := outageNatural(fields, "dropped")
			if !nOK || !cOK || !dOK || capacity == 0 || n > capacity || n != uint64(len(log.events)) {
				log.issues = append(log.issues, "malformed footer or record count mismatch")
			}
			if dropped != 0 {
				log.issues = append(log.issues, "capacity overflow: "+strconv.FormatUint(dropped, 10)+" dropped events")
			}
			if side == "broker" {
				active, aOK := outageNatural(fields, "active")
				if !aOK || active != 0 {
					log.issues = append(log.issues, "undrained Renew calls: late stages and final loss unknown")
				}
			}
			continue
		}
		e, valid := outageReadEvent(fields, side)
		if !valid {
			log.issues = append(log.issues, "malformed or unknown trace event")
			continue
		}
		log.events = append(log.events, e)
	}
	if !log.footer {
		log.issues = append(log.issues, "missing footer")
	}
	return log
}

func outageReadEvent(fields map[string]any, side string) (outageEvent, bool) {
	e := outageEvent{}
	e.id, _ = fields["enrollment_id"].(string)
	e.event, _ = fields["event"].(string)
	e.class, _ = fields["class"].(string)
	var ok bool
	e.ordinal, ok = outageNatural(fields, "ordinal")
	if !ok || e.ordinal == 0 || e.id == "" {
		return e, false
	}
	e.at, ok = outageReadPoint(fields, "")
	if !ok {
		return e, false
	}
	if value, exists := fields["expires_ns"]; exists {
		n, valid := outageInteger(fields, "expires_ns")
		if !valid || value == "" {
			return e, false
		}
		e.expires = &n
	}
	if side == "broker" {
		switch e.event {
		case "entry", "end":
		case "exec":
			e.issued, ok = outageReadPoint(fields, "issued_")
			if !ok || e.expires == nil || !outageOneOf(e.class, "ok", "error", "canceled", "deadline") {
				return e, false
			}
		case "commit":
			if !outageOneOf(e.class, "ok", "error", "canceled", "deadline") {
				return e, false
			}
		default:
			return e, false
		}
	} else {
		switch e.event {
		case "attempt":
			ok = outageOneOf(e.class, "call", "token_unread_no_call")
		case "answer":
			ok = outageOneOf(e.class, "ok", "token_unread_no_call", "local_no_call", "canceled_call_unknown", "http_refused", "http_terminal", "http_issuer_unavailable", "unreachable_call_unknown", "answer_cut_off", "answer_or_local_error_unknown") && (e.class != "ok" || e.expires != nil)
		case "now":
		case "sleep":
			n, valid := outageInteger(fields, "requested_ns")
			e.requested = &n
			ok = valid && n >= 0
		case "wake":
			ok = outageOneOf(e.class, "ok", "interrupted")
		default:
			ok = false
		}
		if !ok {
			return e, false
		}
	}
	return e, true
}

func outageOneOf(text string, allowed ...string) bool {
	for _, value := range allowed {
		if value == text {
			return true
		}
	}
	return false
}

func (l *outageTraceLog) event(id string, ordinal uint64, kind string) (outageEvent, bool) {
	var found outageEvent
	n := 0
	if len(l.issues) != 0 {
		return found, false
	}
	for _, e := range l.events {
		if e.id == id && e.ordinal == ordinal && e.event == kind {
			found = e
			n++
		}
	}
	return found, n == 1
}

func outageJoin(logs []*outageTraceLog, id string, expires int64, event string) (*outageTraceLog, outageEvent, bool) {
	var source *outageTraceLog
	var found outageEvent
	n := 0
	for _, l := range logs {
		if len(l.issues) != 0 {
			return nil, found, false // Missing tails can hide another matching key.
		}
		for _, e := range l.events {
			if e.id == id && e.event == event && e.expires != nil && *e.expires == expires && e.class == "ok" {
				if _, unique := l.event(e.id, e.ordinal, e.event); !unique {
					return nil, found, false
				}
				source, found = l, e
				n++
			}
		}
	}
	return source, found, n == 1
}

type outageLogf func(string, ...any)

func outageDifference(log outageLogf, label string, start, end int64) {
	d := end - start
	if (end > start && d < 0) || (end < start && d > 0) {
		log("renew-trace %s unknown: integer subtraction overflow", label)
		return
	}
	log("renew-trace %s=%s ns", label, outageNS(d))
}

func outageInterval(log outageLogf, label string, a, b outagePoint, valid bool) {
	if !valid || a.mono == nil || b.mono == nil || *b.mono < *a.mono {
		log("renew-trace %s unknown: missing, duplicate, partial or non-monotonic stage", label)
		return
	}
	outageDifference(log, label+" (process monotonic)", *a.mono, *b.mono)
}

func (o *outageTrace) report(log outageLogf, client *outageTraceLog, brokers []*outageTraceLog) {
	log("renew-trace diagnostic only: clocks/allocation/mutex bookkeeping can intrude; no observer cost is subtracted from original guards")
	log("renew-trace local spans use process monotonic time; cross-process lumps assume comparable host wall clocks, not exact offsets")
	log("renew-trace expiry truncation is below 1000 ns; RenewAfter integer division rounds toward zero; raw chain only, no weighting identity")
	log("renew-trace unknown components: transport, backend wake-up, prepare and SQL work within Exec; signing/forwarding/authentication/transport in cross-process lumps; machine-wide scheduling; unstored wall-clock offset changes")
	for _, l := range append([]*outageTraceLog{client}, brokers...) {
		log("renew-trace stream=%s footer=%t drained=%t events=%d unknowns=%v", l.name, l.footer, l.drained, len(l.events), l.issues)
	}
	for n, row := range o.cadence {
		o.reportRow(log, fmt.Sprintf("cadence[%d]", o.seen+n), row, client, brokers)
	}
	if len(o.cadence) == 2 {
		outageDifference(log, "original selected expiry gap", o.cadence[0].expires.UnixNano(), o.cadence[1].expires.UnixNano())
		o.reportChain(log, o.cadence[0], o.cadence[1], client, brokers)
	} else {
		log("renew-trace cadence chain unknown: original pair was not selected")
	}
	if o.restart != nil {
		o.reportRow(log, fmt.Sprintf("restart[%d]", o.renewedBefore), *o.restart, client, brokers)
	} else {
		log("renew-trace restart unknown: original row was not selected")
	}
}

func (o *outageTrace) reportRow(log outageLogf, label string, row leaseWrite, client *outageTraceLog, brokers []*outageTraceLog) {
	log("renew-trace selected row=%s enrollment_id=%s expires_ns=%s at_ns=%s", label, o.id, outageNS(row.expires.UnixNano()), outageNS(row.at.UnixNano()))
	outageDifference(log, label+" original expires-at (DB wall clock)", row.at.UnixNano(), row.expires.UnixNano())
	l, e, joined := outageJoin(brokers, o.id, row.expires.UnixNano(), "exec")
	if !joined {
		log("renew-trace %s broker association unknown: non-unique or incomplete enrollment/microsecond-expiry join", label)
		return
	}
	entry, hasEntry := l.event(o.id, e.ordinal, "entry")
	commit, hasCommit := l.event(o.id, e.ordinal, "commit")
	_, hasEnd := l.event(o.id, e.ordinal, "end")
	log("renew-trace %s broker=%s ordinal=%d exec_class=%s commit_class=%s Renew_return_path=%t; marker precedes deferred Rollback and handler return; absent stages remain partial", label, l.name, e.ordinal, e.class, commit.class, hasEnd)
	outageInterval(log, label+" broker entry-to-issuance", entry.at, e.issued, hasEntry)
	outageInterval(log, label+" issuance-to-Exec-return", e.issued, e.at, true)
	outageInterval(log, label+" issuance-to-Commit-return (includes earlier observer bookkeeping)", e.issued, commit.at, hasCommit)
	_, answer, hasAnswer := outageJoin([]*outageTraceLog{client}, o.id, row.expires.UnixNano(), "answer")
	if hasCommit && hasAnswer {
		outageDifference(log, label+" Commit-return-to-parsed-answer (cross-clock assumption)", commit.at.wall, answer.at.wall)
	} else {
		log("renew-trace %s Commit-return-to-parsed-answer unknown: successful client answer or Commit return is not uniquely joined", label)
	}
}

func (o *outageTrace) reportChain(log outageLogf, first, second leaseWrite, client *outageTraceLog, brokers []*outageTraceLog) {
	_, answer, joined := outageJoin([]*outageTraceLog{client}, o.id, first.expires.UnixNano(), "answer")
	if !joined {
		log("renew-trace first-client chain unknown: non-unique or incomplete first answer")
		return
	}
	now, hasNow := client.event(o.id, answer.ordinal, "now")
	sleep, hasSleep := client.event(o.id, answer.ordinal, "sleep")
	wake, hasWake := client.event(o.id, answer.ordinal, "wake")
	outageInterval(log, "parsed-answer-to-actual-loop-Now", answer.at, now.at, hasNow)
	outageInterval(log, "actual-loop-Now-to-sleep-entry", now.at, sleep.at, hasNow && hasSleep)
	outageInterval(log, "parsed-answer-to-sleep-entry", answer.at, sleep.at, hasSleep)
	if hasSleep && sleep.requested != nil {
		log("renew-trace requested-sleep=%s ns", outageNS(*sleep.requested))
	}
	outageInterval(log, "actual-sleep (timer creation/select/stop and observer work, not isolated timer lateness)", sleep.at, wake.at, hasSleep && hasWake)
	next, hasNext := client.event(o.id, answer.ordinal+1, "attempt")
	hasNext = hasNext && answer.ordinal+1 != 0
	outageInterval(log, "wake-to-next-attempt-marker (includes local token-file read and loop/observer work)", wake.at, next.at, hasWake && hasNext)
	_, secondAnswer, hasSecondAnswer := outageJoin([]*outageTraceLog{client}, o.id, second.expires.UnixNano(), "answer")
	b, exec, hasBroker := outageJoin(brokers, o.id, second.expires.UnixNano(), "exec")
	if !hasNext || !hasSecondAnswer || secondAnswer.ordinal != next.ordinal || !hasBroker {
		log("renew-trace next-attempt-to-broker-entry unknown: no proven client-to-second-broker association; first-client and second-broker subspans above survive")
		return
	}
	entry, hasEntry := b.event(o.id, exec.ordinal, "entry")
	if hasEntry {
		outageDifference(log, "next-attempt-marker-to-broker-entry (cross-clock assumption)", next.at.wall, entry.at.wall)
	} else {
		log("renew-trace next-attempt-marker-to-broker-entry unknown: missing or duplicate entry")
	}
}
