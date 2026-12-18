package daemon

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestStallR4DeliveryAgreesWithTheModel(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("R4 delivery replay needs PostgreSQL: set LEGION_TEST_PG_DSN")
	}
	smR4Delivery(t)
}

func TestStallR4ReadsAgreeWithTheModel(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("R4 reads replay needs PostgreSQL: set LEGION_TEST_PG_DSN")
	}
	smR4Reads(t)
}

// R4 uses the same real outbox fixture and five publisher answers as the conflict replay.
// The input assignment and expected successful receipt come from Quint, never the fixture.
func smR4Traces(t *testing.T) []modelreplay.Trace {
	t.Helper()
	q := modelreplay.Quint(t)
	if os.Getenv("MODELS_DEPTH") == "ci" {
		traces := q.Run(t, modelreplay.RunOptions{Main: "tests/models/stall-notice-stalls/stall_notice_stalls_ci_replay.qnt", Module: "stall_notice_stalls_ci_replay", Seed: "0x6565", Traces: 200, Samples: 200, Steps: 18})
		want := map[string]bool{
			"checks-failed": true, "checks-missing": true, "mergeable-null": true,
			"merge-state-unread": true, "merge-evidence-incomplete": true, "behind": true,
			"draft": true, "review-requested": true, "dequeued": true,
			"closed-unmerged": true, "acquisition-unavailable": true,
			"DequeueFallbackReplacement": true, "ClosedTerminalRetry": true,
			"AcquisitionTerminalRetry": true, "HeldTerminalReplay": true,
			"PartialReadThenWhole": true, "MissingCheckHeadSource": true,
			"MissingCheckReopenSource": true, "UnreceivedHeldForward": true,
			"UnreceivedHistoricalForward": true, "AppRecheckKeepsItsBasis": true,
		}
		selectTraces := func(source []modelreplay.Trace, omit string) ([]modelreplay.Trace, error) {
			seen := make(map[string]bool, len(want))
			selected := make([]modelreplay.Trace, 0, len(want))
			for _, trace := range source {
				if len(trace.States) != 19 {
					return nil, fmt.Errorf("UNKNOWN: truncated CI trace %s: got %d states, want 19", trace.Name, len(trace.States))
				}
				var label string
				for name, value := range trace.States[0].Vars {
					if name == "caseName" || strings.HasSuffix(name, "::caseName") {
						label, _ = value.(string)
					}
				}
				if !want[label] {
					return nil, fmt.Errorf("UNKNOWN: uncatalogued CI trace %q", label)
				}
				if label == omit || seen[label] {
					continue
				}
				seen[label] = true
				trace.Name = "ci_" + label
				selected = append(selected, trace)
			}
			for name := range want {
				if !seen[name] {
					return nil, fmt.Errorf("UNKNOWN: no CI history for %s", name)
				}
			}
			return selected, nil
		}
		if len(traces) == 0 || len(traces[0].States) == 0 {
			t.Fatal("UNKNOWN: no CI history to check")
		}
		truncated := append([]modelreplay.Trace(nil), traces...)
		truncated[0].States = truncated[0].States[:len(truncated[0].States)-1]
		if _, err := selectTraces(truncated, ""); err == nil || !strings.Contains(err.Error(), "truncated CI trace") {
			t.Fatalf("truncated-history control did not fail: %v", err)
		}
		if _, err := selectTraces(traces, "checks-failed"); err == nil || !strings.Contains(err.Error(), "no CI history for checks-failed") {
			t.Fatalf("missing-cause control did not fail for its omitted cause: %v", err)
		}
		selected, err := selectTraces(traces, "")
		if err != nil {
			t.Fatal(err)
		}
		return selected
	}
	traces := q.Run(t, modelreplay.RunOptions{Main: "tests/models/stall-notice-stalls/stall_notice_stalls_replay.qnt", Module: "stall_notice_stalls_replay", Seed: "0x6565", Traces: 120, Samples: 120, Steps: 18})
	for _, script := range []struct {
		name  string
		steps int
	}{
		{"DequeueFallbackReplacement", 9},
		{"ClosedTerminalRetry", 8},
		{"AcquisitionTerminalRetry", 11},
		{"HeldTerminalReplay", 9},
		{"PartialReadThenWhole", 10},
		{"MissingCheckHeadSource", 7},
		{"MissingCheckReopenSource", 7},
		{"UnreceivedHeldForward", 8},
		{"UnreceivedHistoricalForward", 7},
		{"AppRecheckKeepsItsBasis", 8},
	} {
		traces = append(traces, q.Run(t, modelreplay.RunOptions{Main: "tests/models/stall-notice-stalls/stall_notice_stalls_replay.qnt", Module: "stall_notice_r4_" + script.name, Seed: "0x6565", Traces: 1, Samples: 1, Steps: script.steps + 1})...)
	}
	return traces
}
func smR4State(t *testing.T, s modelreplay.State) (modelreplay.Record, modelreplay.Record) {
	t.Helper()
	var data, x modelreplay.Record
	for name, v := range s.Vars {
		if strings.HasSuffix(name, "::d") {
			data, _ = v.(modelreplay.Record)
		}
		if strings.HasSuffix(name, "::rec") {
			x, _ = v.(modelreplay.Record)
		}
	}
	if data == nil || x == nil {
		t.Fatalf("UNKNOWN: R4 trace has no state/record: %v", s.Vars)
	}
	return data, x
}
func smR4Delivery(t *testing.T) {
	cases := map[string]smDeliveryCase{}
	seen := map[string]bool{}
	transitions := 0
	for _, trace := range smR4Traces(t) {
		for _, s := range trace.States {
			data, x := smR4State(t, s)
			dec := &smDecoder{}
			c := dec.str(data["cause"])
			for _, v := range dec.elems(data["rows"]) {
				n := v.(modelreplay.Record)
				role := dec.str(n["role"])
				p := dec.str(n["phase"])
				held := dec.bool(x["held"])
				launch := max(1, dec.int(dec.at(x["launches"], role)))
				direct := c == "dequeued" && dec.bool(n["direct"])
				key := fmt.Sprintf("%s/%t/direct=%t/launch=%d", c, held, direct, launch)
				if _, ok := cases[key]; ok {
					continue
				}
				rec := smRecord{phase: dec.str(x["phase"]), prState: dec.str(x["prState"]), head: dec.int(x["head"]), held: held, conflicting: -1, firstHead: -1, ask: smAsk{head: -1}, notice: smNotice{head: -1}, launches: map[string]int{role: launch}}
				kind := "r4"
				if c == "closed-unmerged" {
					kind = "r4-close"
				} else if c == "acquisition-unavailable" {
					kind = "r4-acquisition"
				} else if direct {
					kind = "r4-dequeue"
				} else {
					cause, detail := record.StallCause(c), ""
					switch c {
					case "checks-failed", "checks-missing":
						detail = "unit"
					case "behind", "draft":
						cause, detail = record.StallMergeState, c
					case "dequeued":
						detail = "7"
					}
					rec.r4 = &record.StallNoticeState{Cause: cause, Detail: detail, Head: smSHA(dec.int(n["head"])), Generation: 1, Since: smClock, Body: "R4 " + c, Phase: phase.Phase(p), Owner: mustClaimToken(t, smKey, claim.Role(role)), Delivered: dec.bool(n["delivered"]), SentLaunch: uint64(dec.int(n["sent"]))}
				}
				cases[key] = smDeliveryCase{rec: rec, row: smRow{kind: kind, role: role, head: dec.int(n["head"]), phase: p}, where: trace.Name + "/R4/" + c}
				seen[c] = true
			}
			if len(dec.elems(data["receipts"])) > 0 {
				transitions++
			}
			if dec.err != nil {
				t.Fatal(dec.err)
			}
		}
	}
	for _, c := range []string{"checks-failed", "checks-missing", "mergeable-null", "merge-state-unread", "merge-evidence-incomplete", "behind", "draft", "review-requested", "dequeued", "closed-unmerged", "acquisition-unavailable"} {
		if !seen[c] {
			t.Fatalf("UNKNOWN: model supplied no queued R4 %s row", c)
		}
	}
	if transitions == 0 {
		t.Fatal("UNKNOWN: no model delivery transition")
	}
	for key, c := range cases {
		for _, answer := range smAnswers {
			t.Run(key+"/"+answer, func(t *testing.T) { smDeliverOnce(t, c, answer) })
		}
		for _, failure := range []struct {
			name string
			why  error
		}{
			{"receipt-timeout", confirmedAnswer(notify.ReasonReceiptTimeout, "ses-"+c.row.role)},
			{"holder-refusal", notify.ErrRefusedByHolder{Holder: "ses-" + c.row.role}},
			{"publish-denied", notify.ErrPublishDenied{Message: "permission denied"}},
		} {
			t.Run(key+"/"+failure.name, func(t *testing.T) {
				c.forwardError = failure.why
				smDeliverOnce(t, c, smLive)
			})
		}
	}
	t.Logf("R4 compared %d distinct cause/hold rows against %d publisher answers; %d receipt-bearing model states", len(cases), len(smAnswers)+3, transitions)
	t.Run("historical terminal retry", TestStallR4HistoricalTerminal)
}

// Exact thresholds refine the model's age regions at the actual durable scheduler/read boundary.
func smR4Reads(t *testing.T) {
	covered := map[string]bool{}
	for _, trace := range smR4Traces(t) {
		if len(trace.States) == 0 {
			t.Fatal("UNKNOWN: empty R4 trace")
		}
		data, x := smR4State(t, trace.States[0])
		dec := &smDecoder{}
		cause := dec.str(data["cause"])
		origin := dec.str(data["origin"])
		key := cause
		if cause == "dequeued" {
			key += fmt.Sprintf("/held=%t", dec.bool(x["held"]))
		}
		partial := false
		appAttempts := 0
		if cause == "checks-missing" {
			for _, state := range trace.States {
				data, _ := smR4State(t, state)
				partial = partial || !dec.bool(data["complete"])
				steps := smDecoder{}
				appAttempts = max(appAttempts, steps.int(data["attempts"]))
			}
			if partial {
				key += "/partial"
			}
			if appAttempts > 0 {
				key += "/app"
			}
			if origin == "head" || origin == "reopen" {
				key += "/" + origin
			}
		}
		if cause == "acquisition-unavailable" {
			key += "/" + origin
		}
		if covered[key] {
			continue
		}
		covered[key] = true
		switch cause {
		case "dequeued":
			t.Run(key, func(t *testing.T) { smR4QueueRead(t, dec.bool(x["held"])) })
		case "mergeable-null", "merge-state-unread", "merge-evidence-incomplete":
			t.Run(key, func(t *testing.T) { smR4MergeBoundRead(t, cause) })
		case "closed-unmerged":
			t.Run(key, smR4ObservedClose)
		case "checks-missing":
			if appAttempts > 0 {
				t.Run(key, func(t *testing.T) { smR4AppRecheckRead(t, appAttempts) })
				continue
			}
			if partial {
				t.Run(key, smR4PartialRequiredRead)
				continue
			}
			t.Run(key, func(t *testing.T) {
				gh := &checkStartGitHub{rulesets: `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"unit"}]}}]`, runs: []string{`{"total_count":0,"check_runs":[]}`}, statuses: `[]`}
				runner, pool, due := smR4CheckStartSource(t, gh, origin)
				if workflow.CheckStartDeadline != 883*time.Second {
					t.Fatalf("model boundary 883s, code %s", workflow.CheckStartDeadline)
				}
				runAt(t, runner, due.Add(-time.Millisecond))
				if len(gh.took()) != 0 {
					t.Fatal("read before model boundary")
				}
				runAt(t, runner, due)
				if got := stallDetails(t, runner, pool, record.StallChecksMissing); len(got) != 1 || got[0] != "unit" {
					t.Fatalf("model owes missing unit at 883s, daemon %v", got)
				}
			})
		case "acquisition-unavailable":
			t.Run(key, func(t *testing.T) { smR4AcquisitionRead(t, origin) })
		}
	}
	for _, key := range []string{"checks-missing", "checks-missing/head", "checks-missing/reopen", "checks-missing/partial", "checks-missing/partial/app", "mergeable-null", "merge-state-unread", "merge-evidence-incomplete", "closed-unmerged", "dequeued/held=false", "dequeued/held=true", "acquisition-unavailable/startup", "acquisition-unavailable/handoff"} {
		if !covered[key] {
			t.Fatalf("UNKNOWN: no model read case %s", key)
		}
	}
}
