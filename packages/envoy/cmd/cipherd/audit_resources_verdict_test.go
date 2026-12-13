//go:build multiprocess

package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
)

// The reader-resource driver's verdict rules, apart from the runs that feed them. A property is
// FAIL only on an observed violation, UNKNOWN when its observation or its precondition is
// missing, and a scenario is complete only when its drain served or a judged cause explains why
// it did not.

// resourceFamilyProperties is each scenario family and the properties that select it.
// backend-resource-observations, source-xact-within-premise and source-xact-no-xid select no
// family: the fixtures and orphans families judge backend-resource-observations, and each family
// that runs judges the two premise properties on its own rigs.
var resourceFamilyProperties = []struct {
	family     string
	properties []string
}{
	{"fixtures", []string{"container-isolation", "native-piece-bound", "rss-delta", "replay-reference-bytes", "rewind-same-portal", "one-selection-per-row", "continuity-check", "no-source-during-output", "deep-malformed-refused", "archive-v1-immutable", "verifier-process-bound", "ordinary-releases-continue", "native-source-contract", "seed-fault-observed"}},
	{"source-failures", []string{"source-error-no-progress", "uncertain-connection-discarded", "native-cancellation-observed"}},
	{"orphans", []string{"idle-orphan-bounded", "orphan-cleanup", "orphan-no-eligibility-delay"}},
	{"connections", []string{"work-connection-release", "work-pool-no-fallback", "admitted-burst"}},
	{"judged", []string{"judged-large-reference"}},
}

// resourceFamilies answers the families a selection runs. A selection of only the cross-cutting
// properties runs the fixtures, the family that observes all three.
func resourceFamilies(selected map[string]bool) map[string]bool {
	run := map[string]bool{}
	for _, f := range resourceFamilyProperties {
		for _, p := range f.properties {
			if selected[p] {
				run[f.family] = true
			}
		}
	}
	if len(run) == 0 {
		run["fixtures"] = true
	}
	return run
}

// resourceGate judges an assertion only after its precondition was observed. Before that the
// property is UNKNOWN, whatever the assertion says.
func resourceGate(observed bool, unobserved string, ok bool) (auditStatus, string) {
	switch {
	case !observed:
		return auditUnknown, unobserved
	case ok:
		return auditPass, ""
	}
	return auditFail, ""
}

// resourceDrain is what one measured drain did, read whatever properties the run selected.
type resourceDrain struct {
	Complete bool     `json:"complete"`         // every published fixture reached every reader's archive
	Served   bool     `json:"served"`           // every ordinary release succeeded
	OOM      bool     `json:"oom"`              // a measured reader's container was OOM-killed
	Causes   []string `json:"causes,omitempty"` // properties whose observed causal refusal ended the drain
	// FailedRounds is, for each reader, the class of each round it logged failing during the drain
	// (auditFailedRoundClasses), none of the error's text.
	FailedRounds [][]string `json:"failed_round_classes,omitempty"`
}

// explained reports whether the drain reached a judged outcome: it completed and served, or a
// failure the run judges explains why not. An observed OOM ends both the drain and its serving
// and is the rss-delta failure itself. A causal refusal explains an incomplete drain, never a
// lost release or grant-log page.
func (d resourceDrain) explained(selected map[string]bool) bool {
	if d.OOM {
		return selected["rss-delta"]
	}
	if !d.Served {
		return false
	}
	if d.Complete {
		return true
	}
	for _, p := range d.Causes {
		if selected[p] {
			return true
		}
	}
	return false
}

// resourceContinuityRefusal reports whether a source error is the head's refusal of a native row's
// header count, segment or ordinal, not a size, decode or operational error.
func resourceContinuityRefusal(sourceError string) bool {
	return strings.Contains(sourceError, "header") || strings.Contains(sourceError, "ordinal") || strings.Contains(sourceError, "segment")
}

const resourcePieceBoundBytes = 512 << 10

// resourcePieceVerdict judges native-piece-bound. A complete encoded native DataRow over the bound
// fails on sight; a pass needs every piece of a complete export.
func resourcePieceVerdict(rows int, maxRow int64, complete bool) (auditStatus, string) {
	switch {
	case maxRow > resourcePieceBoundBytes:
		return auditFail, "a complete encoded native DataRow is over 524288 bytes"
	case !complete:
		return auditUnknown, "the export did not complete, so not every native piece was read"
	case rows == 0:
		return auditUnknown, "the relay read no native projection DataRow"
	}
	return auditPass, ""
}

const resourceRSSBoundKiB = 64 << 10

// resourceRSS is one measured reader's resident memory across the large export.
type resourceRSS struct {
	ResetOK        bool       // the owned clear_refs write of value 5 succeeded
	Baseline, Peak procStatus // the idle status after that reset; the status after export and held uploads
	OOM            bool       // the reader's container was OOM-killed
	Viable         bool       // every fixture reached the archive and every ordinary request succeeded
	// CapStaged is whether at least one fill of the measured legacy rows' reads staged
	// auditexport.FillFragments fragments, so the delta was measured with the cap's fragments
	// staged (resourceLegacyFills).
	CapStaged bool
}

// resourceRSSDelta judges one reader's resident-memory growth across an export. Only an observed
// OOM or growth over 65536 KiB fails. A missing reset, baseline or peak is UNKNOWN; so is growth
// within the bound when the export did not complete and serve. It leaves out rss-delta's
// cap-staged premise (resourceRSSVerdict), which the stop control's fills, ended early on purpose,
// need not meet (exportLargeStop).
func resourceRSSDelta(m resourceRSS) (auditStatus, string) {
	if m.OOM {
		return auditFail, "the reader was OOM-killed"
	}
	if !m.ResetOK || m.Baseline.needs("VmRSS") != nil {
		return auditUnknown, "no owned clear_refs reset, or no idle VmRSS after it"
	}
	if m.Peak.needs("VmHWM") != nil {
		return auditUnknown, "no peak VmHWM after the export"
	}
	switch delta := m.Peak.VmHWM - m.Baseline.VmRSS; {
	case delta < 0:
		return auditUnknown, "the peak VmHWM is below the idle VmRSS after the reset, so the reset did not hold"
	case delta > resourceRSSBoundKiB:
		return auditFail, "peak VmHWM minus idle VmRSS is over 65536 KiB"
	case !m.Viable:
		return auditUnknown, "the export did not complete with every ordinary request served"
	}
	return auditPass, ""
}

// resourceRSSVerdict judges rss-delta: resourceRSSDelta, where growth within the bound is UNKNOWN
// also when no fill of the measured legacy reads staged the cap's FillFragments fragments.
func resourceRSSVerdict(m resourceRSS) (auditStatus, string) {
	if status, why := resourceRSSDelta(m); status != auditPass {
		return status, why
	}
	if !m.CapStaged {
		return auditUnknown, "no fill of the measured legacy reads staged the fill cap's fragments"
	}
	return auditPass, ""
}

// resourceSourceFaultVerdict judges source-error-no-progress for the fault the relay injects into
// a FETCH after a confirmed fragment. A fault never injected, or a run whose first error is another
// one, did not reach the code under test: UNKNOWN.
func resourceSourceFaultVerdict(injected bool, sourceError string, cursorUnchanged, manifest, clean bool) (auditStatus, string) {
	switch {
	case !injected:
		return auditUnknown, "the relay never failed a FETCH after a confirmed fragment"
	case !strings.Contains(sourceError, pgrelay.FaultCode):
		return auditUnknown, "the broker's first error after the fault is not the injected fault"
	case cursorUnchanged && !manifest && clean:
		return auditPass, ""
	}
	return auditFail, ""
}

// resourceOrphanMemory is the resident memory one orphan backend was read to hold: the largest
// RssAnon and RssShmem of its readable status reads, and why each other read failed.
type resourceOrphanMemory struct {
	Reads       int      `json:"reads"`
	RssAnonKiB  int64    `json:"rss_anon_kib"`
	RssShmemKiB int64    `json:"rss_shmem_kib"`
	Unavailable []string `json:"unavailable,omitempty"`
}

func (m *resourceOrphanMemory) add(p procStatus, err error) {
	if err == nil {
		err = p.needs("RssAnon", "RssShmem")
	}
	if err != nil {
		m.Unavailable = append(m.Unavailable, err.Error())
		return
	}
	m.Reads++
	m.RssAnonKiB = max(m.RssAnonKiB, p.RssAnon)
	m.RssShmemKiB = max(m.RssShmemKiB, p.RssShmem)
}

// resourceOrphanCostVerdict judges an orphan's backend-resource-observations: its memory is
// reported only from a read of the live backend at the observed orphan point.
func resourceOrphanCostVerdict(point bool, m resourceOrphanMemory) (auditStatus, string) {
	if !point {
		return auditUnknown, "no orphan reached its declared point"
	}
	if m.Reads == 0 {
		return auditUnknown, "no RssAnon and RssShmem read of the backend while it lived: " + strings.Join(m.Unavailable, "; ")
	}
	return auditPass, ""
}

// resourceHorizonCounts are the 100-ms snapshot-horizon samples of one orphan's life.
type resourceHorizonCounts struct {
	Samples         int   `json:"samples"`
	Present         int   `json:"orphan_present_samples"`
	PresentXID      int   `json:"orphan_xid_samples"`
	Eligible        int   `json:"marker_eligible_samples"`
	EligibleLive    int   `json:"marker_eligible_while_orphan_present"`
	FirstEligibleMS int64 `json:"first_eligible_ms_after_loss"`
	Failed          bool  `json:"sampler_error"`
}

// verdict judges the snapshot horizon. An idle orphan (live) must be read alive while the marker
// is eligible; for a lost-socket orphan every sample that saw it must show the marker eligible.
// A transaction ID on the orphan fails on sight; a failed or empty sampler is UNKNOWN.
func (c resourceHorizonCounts) verdict(live bool) (auditStatus, string) {
	switch {
	case c.PresentXID > 0:
		return auditFail, "the orphan held a transaction ID in a sample"
	case c.Failed || c.Samples == 0:
		return auditUnknown, "the 100-ms horizon sampler failed or took no sample"
	case live && c.Present == 0:
		return auditUnknown, "no sample read the idle orphan alive"
	case live && c.EligibleLive > 0, !live && c.EligibleLive == c.Present && c.Eligible > 0:
		return auditPass, ""
	}
	return auditFail, "the snapshot horizon did not pass the row committed after the loss while the orphan lived"
}

// resourceCleanupBound is the store's existing 5-second detached cleanup context plus one 100-ms
// observation interval: the longest the suite's finish waits, once its stops closed their readers'
// connections, for a witness to decide the end of each source transaction whose ending
// ReadyForQuery the relay never saw (unconfirmedEndRule), before it stops the 100-ms monitor.
const resourceCleanupBound = 5*time.Second + 100*time.Millisecond

// endWitness is what unconfirmedEndRule judged a transaction's end by. Rule is its answer. Kind
// is the witness: command_complete, the closing statement's CommandComplete COMMIT or ROLLBACK,
// at End; live_connection, the relay still carrying the connection; probe_ended or probe_open,
// the deciding probe, sent at Sent and answered at Done; none, no witness. Seconds is from BEGIN
// to the time the witness bounds: End, Done for an end a probe showed, Sent for a transaction a
// probe found open, and the judgment time for a live connection or no witness.
type endWitness struct {
	Rule    string    `json:"rule"`
	Kind    string    `json:"kind"`
	End     time.Time `json:"end,omitzero"`
	Sent    time.Time `json:"probe_sent,omitzero"`
	Done    time.Time `json:"probe_done,omitzero"`
	Seconds float64   `json:"seconds_after_begin"`
}

// unconfirmedEndRule judges, at time at, the end of tx, a source transaction whose ending
// ReadyForQuery the relay never saw, only by an observed end witness, from closed, when the relay
// closed tx's connection (zero while it carries it), probes in the order they were sent, and
// their samples. B is tx's BEGIN and R0 the Ready of its first statement, the reply after which
// the server reported it open. In order:
//
//  1. A COMMIT or ROLLBACK statement whose CommandComplete tag is COMMIT or ROLLBACK is the
//     server's own report that tx ended, at or before that statement's End: "" when End is
//     within ten seconds of B, else "duration".
//  2. Else, on a connection the relay still carries, where the server reported tx open and sent
//     nothing closing it: "duration" when at is more than ten seconds after B, else "running",
//     or "unobserved" when final.
//  3. Else, on the closed connection, which cannot start another transaction, each probe sent
//     after R0 in turn: one sent more than ten seconds after B that found tx's backend with a
//     transaction start shows tx still open, a proven overrun, "open"; the first that found the
//     backend absent, or present with no transaction start, shows tx ended at or before its
//     Done: "" when Done is within ten seconds of B, else "unobserved", the end straddling the
//     bound. With no deciding probe: "running" when not final and either at is within ten
//     seconds of B or no probe sent more than ten seconds after B has answered, else
//     "unobserved".
//
// Each answer carries the witness that decided it.
func unconfirmedEndRule(tx pgrelay.Transaction, closed time.Time, probes []backendProbe, samples []backendSample, at time.Time, final bool) endWitness {
	bound := tx.Begin.Add(10 * time.Second)
	for _, s := range tx.Statements {
		// ROLLBACK TO SAVEPOINT answers ROLLBACK too and ends nothing: the statement must be the
		// COMMIT or ROLLBACK that checkSourcePremise lets a source transaction end with.
		if q := sourceSQL(s.SQL); !s.End.IsZero() && (q == "commit" || q == "rollback") && (s.Tag == "COMMIT" || s.Tag == "ROLLBACK") {
			w := endWitness{Kind: "command_complete", End: s.End, Seconds: s.End.Sub(tx.Begin).Seconds()}
			if s.End.After(bound) {
				w.Rule = "duration"
			}
			return w
		}
	}
	if closed.IsZero() {
		w := endWitness{Rule: "running", Kind: "live_connection", Seconds: at.Sub(tx.Begin).Seconds()}
		if at.After(bound) {
			w.Rule = "duration"
		} else if final {
			w.Rule = "unobserved"
		}
		return w
	}
	// R0: before it, the server had not reported tx open. A transaction without one has no probe.
	var r0 time.Time
	if len(tx.Statements) > 0 {
		r0 = tx.Statements[0].Ready
	}
	// Whether each probe that found tx's backend found it in a transaction, by the probe's Sent.
	inTransaction := map[time.Time]bool{}
	for _, s := range samples {
		if s.PID == tx.PID {
			inTransaction[s.At] = s.XactStart != nil
		}
	}
	answeredPastBound := false
	for _, p := range probes {
		answeredPastBound = answeredPastBound || p.Sent.After(bound)
		if r0.IsZero() || !p.Sent.After(r0) {
			continue
		}
		if open, present := inTransaction[p.Sent]; present && open {
			if p.Sent.After(bound) {
				return endWitness{Rule: "open", Kind: "probe_open", Sent: p.Sent, Done: p.Done, Seconds: p.Sent.Sub(tx.Begin).Seconds()}
			}
			continue
		}
		w := endWitness{Kind: "probe_ended", Sent: p.Sent, Done: p.Done, Seconds: p.Done.Sub(tx.Begin).Seconds()}
		if p.Done.After(bound) {
			w.Rule = "unobserved"
		}
		return w
	}
	w := endWitness{Rule: "unobserved", Kind: "none", Seconds: at.Sub(tx.Begin).Seconds()}
	if !final && (!at.After(bound) || !answeredPastBound) {
		w.Rule = "running"
	}
	return w
}

// judgeUnconfirmedEnd judges v, the "open" violation checkSourcePremise found in a transaction of
// txs whose ending ReadyForQuery the relay never saw, by unconfirmedEndRule at time at, from
// closed, each connection's close by its serial. It answers v with that judgment as its Witness
// and, when the witness puts the end more than ten seconds after BEGIN ("duration" or "open"),
// the rule as its Rule.
func judgeUnconfirmedEnd(v premiseViolation, txs []pgrelay.Transaction, closed map[int]time.Time, probes []backendProbe, samples []backendSample, at time.Time, final bool) premiseViolation {
	// Not found, it has no statement and no probe after its first Ready to witness its end.
	tx := pgrelay.Transaction{Conn: v.Conn, PID: v.PID, Begin: v.Begin}
	for _, t := range txs {
		if t.Conn == v.Conn && t.Begin.Equal(v.Begin) {
			tx = t
			break
		}
	}
	v.Witness = unconfirmedEndRule(tx, closed[v.Conn], probes, samples, at, final)
	if rule := v.Witness.Rule; rule == "duration" || rule == "open" {
		v.Rule, v.Detail = rule, "no confirmed end: its witness puts its end more than ten seconds after BEGIN"
	}
	return v
}

// resourcePremise is one relay's source transactions judged against the live-client premise.
// Ended is each transaction without a confirmed end that its witness showed ended within ten
// seconds of BEGIN, and Unobserved each that no witness decided, both with their Witness.
type resourcePremise struct {
	Checked     map[string]int     `json:"checked"`
	Duration    []premiseViolation `json:"duration_violations"`
	Unobserved  []premiseViolation `json:"unobserved_ends"`
	XID         []premiseViolation `json:"statement_or_xid_violations"`
	Ended       []premiseViolation `json:"witnessed_ends"`
	Running     int                `json:"running_at_check"`
	LostClients int                `json:"lost_client_transactions"`
}

// judgeResourcePremise judges txs, one relay's transactions, at time at, from that relay's
// connections and the 100-ms backend probes and samples. A transaction whose client a relay
// steering lost is the parent-approved orphan exception: its statement and transaction-ID
// evidence is kept and its lifetime is judged elsewhere. A transaction whose ending ReadyForQuery
// the relay never saw is judged only by an observed end witness (unconfirmedEndRule): its closing
// statement's CommandComplete COMMIT or ROLLBACK; else its connection, while the relay carries
// it; else the first probe sent after its first Ready that found its backend gone or out of a
// transaction, or that, sent more than ten seconds after BEGIN, found it still in one. Each is
// recorded with its witness: ended within ten seconds of BEGIN in Ended, past them in Duration,
// undecided in Unobserved. One still running inside its premise is no violation of a check made
// while the run goes on (final false), since a later final check judges it again. A final check
// is the last that can observe it, so there the rule answers an unobserved end instead.
func judgeResourcePremise(txs []pgrelay.Transaction, conns []pgrelay.Connection, samples []backendSample, probes []backendProbe, at time.Time, final bool) resourcePremise {
	checked, violations := checkSourcePremise(txs, samples, nil)
	j := resourcePremise{Checked: checked}
	type txKey struct {
		conn  int
		begin time.Time
	}
	orphan := map[txKey]bool{}
	for _, tx := range txs {
		for _, st := range tx.Statements {
			if st.Steered == pgrelay.ActionLoseSilently || st.Steered == pgrelay.ActionLoseAfter || st.Steered == pgrelay.ActionLoseBefore {
				orphan[txKey{tx.Conn, tx.Begin}] = true
			}
		}
	}
	j.LostClients = len(orphan)
	closed := map[int]time.Time{}
	for _, c := range conns {
		closed[c.Serial] = c.Closed
	}
	for _, v := range violations {
		switch {
		case v.Rule != "duration" && v.Rule != "open":
			j.XID = append(j.XID, v)
		case orphan[txKey{v.Conn, v.Begin}]:
		case v.Rule == "duration":
			j.Duration = append(j.Duration, v)
		default:
			v = judgeUnconfirmedEnd(v, txs, closed, probes, samples, at, final)
			switch v.Witness.Rule {
			case "":
				j.Ended = append(j.Ended, v)
			case "running":
				j.Running++
			case "unobserved":
				j.Unobserved = append(j.Unobserved, v)
			default:
				j.Duration = append(j.Duration, v)
			}
		}
	}
	return j
}

// resourceReaderState is what a serving reader's container is known to be doing.
type resourceReaderState int

const (
	readerRunning     resourceReaderState = iota // its log stream is open, or docker says it runs
	readerExited                                 // its log stream ended and docker says it stopped
	readerExitUnknown                            // its log stream ended and docker could not say
)

// resourceReaderStateOf decides a reader's state from whether the follow of its container's log
// ended (followContainerLog) and, once it has, whether the daemon answered the inspection of its
// state (inspectExit 0) and the State.Running that inspection read, as text.
func resourceReaderStateOf(streamEnded bool, inspectExit int, running string) resourceReaderState {
	switch {
	case !streamEnded:
		return readerRunning
	case inspectExit != 0:
		return readerExitUnknown
	case strings.TrimSpace(running) == "false":
		return readerExited
	case strings.TrimSpace(running) == "true":
		return readerRunning
	}
	return readerExitUnknown
}

// resourcePremiseVerdicts judges one relay's live-client source premise. An observed violation
// fails. Without one, a failed 100-ms sampler is UNKNOWN for both rules, a transaction whose end
// no probe showed is UNKNOWN for the ten-second rule, and no sample at all is UNKNOWN for the
// transaction-ID rule.
func resourcePremiseVerdicts(durationViolations, unobservedEnds, xidViolations, samples int, samplerErr error) (within, noXID auditStatus) {
	within, noXID = auditPass, auditPass
	if durationViolations > 0 {
		within = auditFail
	} else if samplerErr != nil || unobservedEnds > 0 {
		within = auditUnknown
	}
	if xidViolations > 0 {
		noXID = auditFail
	} else if samplerErr != nil || samples == 0 {
		noXID = auditUnknown
	}
	return within, noXID
}

func resourceSet(properties ...string) map[string]bool {
	set := map[string]bool{}
	for _, p := range properties {
		set[p] = true
	}
	return set
}

func TestAuditResourceGroupsRunOneFamilyEach(t *testing.T) {
	t.Parallel()
	cross := []string{"source-xact-within-premise", "source-xact-no-xid"}
	groups := []struct {
		family     string
		properties []string
	}{
		{"fixtures", append([]string{"container-isolation", "native-piece-bound", "rss-delta", "replay-reference-bytes", "rewind-same-portal", "one-selection-per-row", "continuity-check", "no-source-during-output", "deep-malformed-refused", "backend-resource-observations", "archive-v1-immutable", "verifier-process-bound", "ordinary-releases-continue", "native-source-contract"}, cross...)},
		{"source-failures", append([]string{"source-error-no-progress", "uncertain-connection-discarded", "native-cancellation-observed"}, cross...)},
		{"orphans", append([]string{"idle-orphan-bounded", "orphan-cleanup", "orphan-no-eligibility-delay", "backend-resource-observations"}, cross...)},
		{"connections", append([]string{"work-connection-release", "work-pool-no-fallback", "admitted-burst"}, cross...)},
		{"judged", append([]string{"judged-large-reference"}, cross...)},
	}
	required := map[string]bool{}
	for _, g := range groups {
		run := resourceFamilies(resourceSet(g.properties...))
		if len(run) != 1 || !run[g.family] {
			t.Errorf("the %s head group runs families %v, want only %s", g.family, run, g.family)
		}
		for _, p := range g.properties {
			required[p] = true
		}
	}
	for _, p := range resourceProperties {
		if required[p] != (p != "seed-fault-observed") {
			t.Errorf("head groups require %s: %v; every head property and never seed-fault-observed", p, required[p])
		}
	}
	if run := resourceFamilies(resourceSet("source-xact-no-xid")); len(run) != 1 || !run["fixtures"] {
		t.Errorf("a selection of only a cross-cutting property runs %v, want the fixtures", run)
	}
}

func TestAuditResourceDrainCompletesOnlyWhenServedOrCausallyExplained(t *testing.T) {
	t.Parallel()
	accumulation := resourceSet("rss-delta", "native-piece-bound")
	noScroll := resourceSet("rewind-same-portal")
	for _, c := range []struct {
		name     string
		drain    resourceDrain
		selected map[string]bool
		want     bool
	}{
		{"a complete drain that served", resourceDrain{Complete: true, Served: true}, accumulation, true},
		{"a lost release under the accumulation control", resourceDrain{Complete: true}, accumulation, false},
		{"an unexplained incomplete drain under the accumulation control", resourceDrain{Served: true}, accumulation, false},
		{"the NO SCROLL refusal its control selects", resourceDrain{Served: true, Causes: []string{"rewind-same-portal"}}, noScroll, true},
		{"a refusal of a property the run does not judge", resourceDrain{Served: true, Causes: []string{"rewind-same-portal"}}, accumulation, false},
		{"a refusal beside a lost release", resourceDrain{Causes: []string{"rewind-same-portal"}}, noScroll, false},
		{"an OOM the run judges as rss-delta", resourceDrain{OOM: true}, accumulation, true},
		{"an OOM the run does not judge", resourceDrain{OOM: true, Complete: true, Served: true}, resourceSet("native-piece-bound"), false},
	} {
		if got := c.drain.explained(c.selected); got != c.want {
			t.Errorf("%s: explained=%v, want %v", c.name, got, c.want)
		}
	}
}

func TestAuditResourceRSSFailsOnlyOnObservedGrowthOrOOM(t *testing.T) {
	t.Parallel()
	idle := procStatus{VmRSS: 100 << 10, VmHWM: 100 << 10, Has: map[string]bool{"VmRSS": true, "VmHWM": true}}
	peak := func(kib int64) procStatus { return procStatus{VmHWM: kib, Has: map[string]bool{"VmHWM": true}} }
	noPeak := procStatus{Has: map[string]bool{}}
	for _, c := range []struct {
		name string
		m    resourceRSS
		want auditStatus
	}{
		{"a valid reset with no readable peak", resourceRSS{ResetOK: true, Baseline: idle, Peak: noPeak, Viable: true, CapStaged: true}, auditUnknown},
		{"a refused reset", resourceRSS{Baseline: idle, Peak: peak(120 << 10), Viable: true, CapStaged: true}, auditUnknown},
		{"a baseline without VmRSS", resourceRSS{ResetOK: true, Baseline: procStatus{Has: map[string]bool{}}, Peak: peak(120 << 10), Viable: true, CapStaged: true}, auditUnknown},
		{"an OOM whose peak is unreadable", resourceRSS{ResetOK: true, Baseline: idle, Peak: noPeak, OOM: true}, auditFail},
		{"growth over the bound", resourceRSS{ResetOK: true, Baseline: idle, Peak: peak(100<<10 + 64<<10 + 1), Viable: true, CapStaged: true}, auditFail},
		{"growth over the bound in an export that did not complete", resourceRSS{ResetOK: true, Baseline: idle, Peak: peak(300 << 10)}, auditFail},
		{"growth over the bound with no fill staging the cap's fragments", resourceRSS{ResetOK: true, Baseline: idle, Peak: peak(300 << 10), Viable: true}, auditFail},
		{"growth within the bound in an export that did not complete", resourceRSS{ResetOK: true, Baseline: idle, Peak: peak(110 << 10), CapStaged: true}, auditUnknown},
		{"growth within the bound with no fill staging the cap's fragments", resourceRSS{ResetOK: true, Baseline: idle, Peak: peak(110 << 10), Viable: true}, auditUnknown},
		{"a peak below the reset baseline", resourceRSS{ResetOK: true, Baseline: idle, Peak: peak(90 << 10), Viable: true, CapStaged: true}, auditUnknown},
		{"growth at the bound in a served complete export", resourceRSS{ResetOK: true, Baseline: idle, Peak: peak(100<<10 + 64<<10), Viable: true, CapStaged: true}, auditPass},
	} {
		if got, why := resourceRSSVerdict(c.m); got != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got, why, c.want)
		}
	}
}

func TestAuditResourcePieceBoundNeedsTheCompleteExport(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		rows     int
		maxRow   int64
		complete bool
		want     auditStatus
	}{
		{"an oversized piece in an export that did not complete", 3, 128 << 20, false, auditFail},
		{"bounded pieces of an export that did not complete", 3, 300 << 10, false, auditUnknown},
		{"a complete export the relay read no piece of", 0, 0, true, auditUnknown},
		{"bounded pieces of a complete export", 600, 512 << 10, true, auditPass},
	} {
		if got, why := resourcePieceVerdict(c.rows, c.maxRow, c.complete); got != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got, why, c.want)
		}
	}
}

func TestAuditResourceSourceFaultJudgedOnlyAfterTheInjectedFault(t *testing.T) {
	t.Parallel()
	fault := "audit resource source fault (SQLSTATE " + pgrelay.FaultCode + ")"
	for _, c := range []struct {
		name                       string
		injected                   bool
		sourceError                string
		unchanged, manifest, clean bool
		want                       auditStatus
	}{
		{"no injection while the cursor advanced", false, "", false, false, true, auditUnknown},
		{"a substitute operational error", true, "read: connection reset by peer", false, true, true, auditUnknown},
		{"no error after the injection", true, "", false, false, true, auditUnknown},
		{"the injected fault advanced the cursor", true, fault, false, false, true, auditFail},
		{"the injected fault left its backend in the transaction", true, fault, true, false, false, auditFail},
		{"the injected fault left no progress", true, fault, true, false, true, auditPass},
	} {
		if got, why := resourceSourceFaultVerdict(c.injected, c.sourceError, c.unchanged, c.manifest, c.clean); got != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got, why, c.want)
		}
	}
	if got, _ := resourceGate(false, "no orphan point", false); got != auditUnknown {
		t.Errorf("an assertion whose precondition was not observed is %s, want UNKNOWN", got)
	}
}

func TestAuditResourceOrphanCostNeedsAReadWhileLive(t *testing.T) {
	t.Parallel()
	var gone resourceOrphanMemory
	gone.add(procStatus{}, errors.New("the backend's status was not readable"))
	gone.add(procStatus{VmRSS: 9, Has: map[string]bool{"VmRSS": true}}, nil)
	if got, why := resourceOrphanCostVerdict(true, gone); got != auditUnknown {
		t.Errorf("an orphan with no RssAnon and RssShmem read is %s (%s), want UNKNOWN", got, why)
	}
	var live resourceOrphanMemory
	live.add(procStatus{RssAnon: 700, RssShmem: 40, Has: map[string]bool{"RssAnon": true, "RssShmem": true}}, nil)
	live.add(procStatus{}, errors.New("the backend's status was not readable"))
	live.add(procStatus{RssAnon: 500, RssShmem: 90, Has: map[string]bool{"RssAnon": true, "RssShmem": true}}, nil)
	if got, why := resourceOrphanCostVerdict(true, live); got != auditPass || live.RssAnonKiB != 700 || live.RssShmemKiB != 90 {
		t.Errorf("a live orphan read twice is %s (%s) with %+v, want PASS with the larger of each", got, why, live)
	}
	if got, _ := resourceOrphanCostVerdict(false, live); got != auditUnknown {
		t.Errorf("a cost without its observed orphan point is %s, want UNKNOWN", got)
	}
	for _, c := range []struct {
		name   string
		counts resourceHorizonCounts
		live   bool
		want   auditStatus
	}{
		{"a failed sampler", resourceHorizonCounts{Samples: 4, Present: 4, Failed: true}, true, auditUnknown},
		{"no sample of an idle orphan alive", resourceHorizonCounts{Samples: 4, Eligible: 4}, true, auditUnknown},
		{"a transaction ID beside a failed sampler", resourceHorizonCounts{Samples: 2, Present: 2, PresentXID: 1, Failed: true}, true, auditFail},
		{"an idle orphan that held the horizon", resourceHorizonCounts{Samples: 20, Present: 20}, true, auditFail},
		{"an idle orphan beside an eligible marker", resourceHorizonCounts{Samples: 20, Present: 20, Eligible: 18, EligibleLive: 18}, true, auditPass},
		{"a lost-socket orphan gone before any sample", resourceHorizonCounts{Samples: 9, Eligible: 9}, false, auditPass},
	} {
		if got, why := c.counts.verdict(c.live); got != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got, why, c.want)
		}
	}
}

func TestAuditResourcePremiseSamplerLossIsUnknown(t *testing.T) {
	t.Parallel()
	broken := errors.New("conn closed")
	for _, c := range []struct {
		name                               string
		duration, unobserved, xid, samples int
		err                                error
		wantWithin, wantNoXID              auditStatus
	}{
		{"a failed sampler and no violation", 0, 0, 0, 10, broken, auditUnknown, auditUnknown},
		{"a failed sampler beside observed violations", 1, 0, 1, 10, broken, auditFail, auditFail},
		{"no backend sample", 0, 0, 0, 0, nil, auditPass, auditUnknown},
		{"a transaction whose end no probe showed", 0, 1, 0, 10, nil, auditUnknown, auditPass},
		{"an unobserved end beside a duration violation", 1, 1, 0, 10, nil, auditFail, auditPass},
		{"sampled transactions with no violation", 0, 0, 0, 10, nil, auditPass, auditPass},
	} {
		within, noXID := resourcePremiseVerdicts(c.duration, c.unobserved, c.xid, c.samples, c.err)
		if within != c.wantWithin || noXID != c.wantNoXID {
			t.Errorf("%s: within=%s no-xid=%s, want %s and %s", c.name, within, noXID, c.wantWithin, c.wantNoXID)
		}
	}
}

func TestAuditResourceUnconfirmedEndJudgedOnlyByItsWitness(t *testing.T) {
	t.Parallel()
	begin := time.Unix(1_800_000_000, 0)
	after := func(d time.Duration) time.Time { return begin.Add(d) }
	const pid = 4242
	// R0: the BEGIN's reply, after which the server reported the transaction open.
	ready := after(250 * time.Millisecond)
	tx := func(closing ...pgrelay.Statement) pgrelay.Transaction {
		statements := []pgrelay.Statement{{Conn: 1, PID: pid, SQL: "begin isolation level read committed read only", Start: begin, End: ready, Ready: ready, Tag: "BEGIN", Status: 'T'}}
		return pgrelay.Transaction{Conn: 1, PID: pid, Begin: begin, Statements: append(statements, closing...)}
	}
	// answered is a closing statement the server answered with tag at end, its ReadyForQuery never seen.
	answered := func(tag string, end time.Duration) pgrelay.Statement {
		return pgrelay.Statement{Conn: 1, PID: pid, Ordinal: 1, SQL: strings.ToLower(tag), Start: after(end - 250*time.Millisecond), End: after(end), Tag: tag}
	}
	probe := func(sent, done time.Duration) backendProbe { return backendProbe{Sent: after(sent), Done: after(done)} }
	// A probe's sample of the transaction's backend in it, or out of a transaction, and of another
	// backend, the one sample of a probe that found the transaction's absent.
	inTx := func(p backendProbe) backendSample {
		return backendSample{At: p.Sent, PID: pid, State: "idle in transaction", XactStart: &begin}
	}
	idle := func(p backendProbe) backendSample { return backendSample{At: p.Sent, PID: pid, State: "idle"} }
	other := func(p backendProbe) backendSample { return backendSample{At: p.Sent, PID: pid + 1, State: "idle"} }
	beforeReady := probe(125*time.Millisecond, 375*time.Millisecond)
	done3 := probe(3*time.Second, 3500*time.Millisecond)
	done8 := probe(7500*time.Millisecond, 8*time.Second)
	done9 := probe(8500*time.Millisecond, 9*time.Second)
	sent11 := probe(11*time.Second, 11500*time.Millisecond)
	done12 := probe(11500*time.Millisecond, 12*time.Second)
	live, late := time.Time{}, after(time.Minute)
	for _, c := range []struct {
		name    string
		tx      pgrelay.Transaction
		closed  time.Time
		probes  []backendProbe
		samples []backendSample
		at      time.Time
		// want is the judgment at a check while the run goes on; at the final check only its Rule
		// may differ, to wantFinal.
		want      endWitness
		wantFinal string
	}{
		{"a COMMIT answered 4 s after BEGIN, on a connection still live a minute after it", tx(answered("COMMIT", 4*time.Second)), live, nil, nil, late,
			endWitness{Kind: "command_complete", End: after(4 * time.Second), Seconds: 4}, ""},
		{"a ROLLBACK answered 11 s after BEGIN, its backend then gone", tx(answered("ROLLBACK", 11*time.Second)), after(11250 * time.Millisecond), []backendProbe{done12}, []backendSample{other(done12)}, late,
			endWitness{Rule: "duration", Kind: "command_complete", End: after(11 * time.Second), Seconds: 11}, "duration"},
		{"a live connection 11 s after BEGIN", tx(), live, nil, nil, after(11 * time.Second),
			endWitness{Rule: "duration", Kind: "live_connection", Seconds: 11}, "duration"},
		{"a live connection 5 s after BEGIN", tx(), live, nil, nil, after(5 * time.Second),
			endWitness{Rule: "running", Kind: "live_connection", Seconds: 5}, "unobserved"},
		{"a closed connection whose backend a probe sent after R0 found gone, done 9 s after BEGIN", tx(), after(8 * time.Second), []backendProbe{done3, done9}, []backendSample{inTx(done3), other(done3), other(done9)}, late,
			endWitness{Kind: "probe_ended", Sent: done9.Sent, Done: done9.Done, Seconds: 9}, ""},
		{"a connection closed 8 s after BEGIN whose backend a probe done 12 s after BEGIN found gone", tx(), after(8 * time.Second), []backendProbe{done8, done12}, []backendSample{inTx(done8), other(done8), other(done12)}, late,
			endWitness{Rule: "unobserved", Kind: "probe_ended", Sent: done12.Sent, Done: done12.Done, Seconds: 12}, "unobserved"},
		{"a backend a probe sent 11 s after BEGIN found still in the transaction", tx(), after(8 * time.Second), []backendProbe{done8, sent11}, []backendSample{inTx(done8), inTx(sent11)}, late,
			endWitness{Rule: "open", Kind: "probe_open", Sent: sent11.Sent, Done: sent11.Done, Seconds: 11}, "open"},
		{"a backend absent from a probe sent before R0", tx(), after(4 * time.Second), []backendProbe{beforeReady}, []backendSample{other(beforeReady)}, after(5 * time.Second),
			endWitness{Rule: "running", Kind: "none", Seconds: 5}, "unobserved"},
		{"a backend a probe found present with no transaction start", tx(), after(2500 * time.Millisecond), []backendProbe{done3}, []backendSample{idle(done3)}, late,
			endWitness{Kind: "probe_ended", Sent: done3.Sent, Done: done3.Done, Seconds: 3.5}, ""},
		{"a closed connection with no probe", tx(), after(4 * time.Second), nil, nil, after(5 * time.Second),
			endWitness{Rule: "running", Kind: "none", Seconds: 5}, "unobserved"},
		{"a closed connection past ten seconds before any probe sent after them answered", tx(), after(4 * time.Second), []backendProbe{done9}, []backendSample{inTx(done9)}, after(11 * time.Second),
			endWitness{Rule: "running", Kind: "none", Seconds: 11}, "unobserved"},
	} {
		if got := unconfirmedEndRule(c.tx, c.closed, c.probes, c.samples, c.at, false); got != c.want {
			t.Errorf("%s, at a check while the run goes on: %+v, want %+v", c.name, got, c.want)
		}
		final := c.want
		final.Rule = c.wantFinal
		if got := unconfirmedEndRule(c.tx, c.closed, c.probes, c.samples, c.at, true); got != final {
			t.Errorf("%s, at the final check: %+v, want %+v", c.name, got, final)
		}
	}
}

func TestAuditResourcePremiseJudgesRunningTransactionsAtTheirCheck(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_800_000_000, 0)
	fill := func(conn int, pid uint32, begin time.Time, steered pgrelay.Action) pgrelay.Transaction {
		statement := func(sql string, status byte) pgrelay.Statement {
			return pgrelay.Statement{Conn: conn, PID: pid, SQL: sql, Start: begin, Ready: begin.Add(time.Millisecond), Status: status, Steered: steered}
		}
		return pgrelay.Transaction{Conn: conn, PID: pid, Begin: begin, Statements: []pgrelay.Statement{
			statement("begin isolation level read committed read only", 'T'),
			statement("select set_config('idle_in_transaction_session_timeout', '30s', true)", 'T'),
			statement("declare audit_projection_v1 scroll cursor without hold for with selected as materialized (select 1)", 'T'),
		}}
	}
	txs := []pgrelay.Transaction{
		fill(1, 11, at.Add(-2*time.Second), ""),
		fill(2, 12, at.Add(-12*time.Second), ""),
		fill(3, 13, at.Add(-8*time.Second), ""),
		fill(4, 14, at.Add(-20*time.Second), pgrelay.ActionLoseSilently),
	}
	conns := []pgrelay.Connection{{Serial: 1, PID: 11}, {Serial: 2, PID: 12}, {Serial: 3, PID: 13, Closed: at.Add(-6 * time.Second)}, {Serial: 4, PID: 14, Closed: at.Add(-19 * time.Second)}}
	// A probe sent after every BEGIN's reply that found the live connections' backends and neither
	// closed one's: connection 3's ended 2.5 s after its BEGIN, and lost-client connection 4's
	// would be an unobserved end but for the orphan exception.
	gone := backendProbe{Sent: at.Add(-5750 * time.Millisecond), Done: at.Add(-5500 * time.Millisecond)}
	samples := []backendSample{{At: gone.Sent, PID: 11}, {At: gone.Sent, PID: 12}}
	probes := []backendProbe{gone}
	j := judgeResourcePremise(txs, conns, samples, probes, at, false)
	ended := endWitness{Kind: "probe_ended", Sent: gone.Sent, Done: gone.Done, Seconds: 2.5}
	overrun := endWitness{Rule: "duration", Kind: "live_connection", Seconds: 12}
	if j.Running != 1 || j.LostClients != 1 || len(j.Ended) != 1 || j.Ended[0].Conn != 3 || j.Ended[0].Witness != ended || len(j.Duration) != 1 || j.Duration[0].Conn != 2 || j.Duration[0].Rule != "duration" || j.Duration[0].Witness != overrun || len(j.Unobserved) != 0 || len(j.XID) != 0 {
		t.Errorf("want connection 1 running, connection 3 ended by the probe that found its backend gone, connection 4 a lost client, and only connection 2 past its premise, open on its live connection; got %+v", j)
	}
	within, _ := resourcePremiseVerdicts(len(j.Duration), len(j.Unobserved), len(j.XID), len(samples), nil)
	if within != auditFail {
		t.Errorf("a transaction open past ten seconds beside a running one is %s, want FAIL", within)
	}
	j = judgeResourcePremise(txs[:1], conns[:1], samples, probes, at, false)
	if within, _ := resourcePremiseVerdicts(len(j.Duration), len(j.Unobserved), len(j.XID), len(samples), nil); within != auditPass || j.Running != 1 {
		t.Errorf("a transaction merely running at a mid-run check is %s with %+v, want PASS", within, j)
	}
	// The final check is the last that can observe it: there a running transaction is unproven.
	j = judgeResourcePremise(txs[:1], conns[:1], samples, probes, at, true)
	unobserved := endWitness{Rule: "unobserved", Kind: "live_connection", Seconds: 2}
	if within, _ := resourcePremiseVerdicts(len(j.Duration), len(j.Unobserved), len(j.XID), len(samples), nil); within != auditUnknown || j.Running != 0 || len(j.Unobserved) != 1 || j.Unobserved[0].Witness != unobserved {
		t.Errorf("a transaction still running at the final check is %s with %+v, want UNKNOWN", within, j)
	}
}

func TestAuditResourceReaderExitNeedsDockerToSayIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		ended       bool
		inspectExit int
		running     string
		want        resourceReaderState
	}{
		{"an open log stream", false, 1, "", readerRunning},
		{"an ended stream docker says stopped", true, 0, "false\n", readerExited},
		{"an ended stream docker says still runs", true, 0, "true\n", readerRunning},
		{"an ended stream docker could not inspect", true, 1, "Error: No such object\n", readerExitUnknown},
		{"an ended stream with an unreadable answer", true, 0, "\n", readerExitUnknown},
	} {
		if got := resourceReaderStateOf(c.ended, c.inspectExit, c.running); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}
