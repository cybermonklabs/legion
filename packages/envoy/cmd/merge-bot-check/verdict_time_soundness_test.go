package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func checkerLabelDecisions(r verdictTimeRecord, bounded bool) map[labelDecisionKey]labelDecisionAnswer {
	day, err := time.Parse(time.DateOnly, r.Day)
	if err != nil {
		panic(err)
	}
	pulls := make(map[int]*dayPull, len(r.PullRequests))
	for i := range r.PullRequests {
		p := &r.PullRequests[i]
		pulls[p.Number] = p
	}
	return r.labelDecisions(day, day.AddDate(0, 0, 1), pulls, bounded)
}

func TestVerdictTimeSoundness(t *testing.T) {
	cases := uint64(100_000)
	if raw := os.Getenv("VERDICT_TIME_SIMULATIONS"); raw != "" {
		var err error
		cases, err = strconv.ParseUint(raw, 10, 64)
		if err != nil || cases < 100_000 {
			t.Fatal("VERDICT_TIME_SIMULATIONS must be an integer of at least 100000")
		}
	}
	var tested, met, missed, compared, precisionLoss uint64
	for seed := uint64(0); seed < cases; seed++ {
		database := time.Duration(int64(seed%997)-498) * time.Millisecond
		process := time.Duration(int64(seed*997%4001)-2000) * time.Millisecond
		githubMin, githubMax := max(-2*time.Second, process-3*time.Second), min(2*time.Second, process+3*time.Second)
		github := githubMin + time.Duration(seed*761%uint64((githubMax-githubMin)/time.Millisecond+1))*time.Millisecond
		options := verdictSimOptions{GitHubOffset: database + github, ProcessOffset: database + process, DatabaseOffset: database}
		sim := simulateVerdictTime(seed, options)
		answers := checkerLabelDecisions(sim.Record, true)
		for key, truth := range sim.Truth {
			if !truth.InDay {
				continue
			}
			tested++
			answer, seen := answers[labelDecisionKey{key.Number, key.DecidedAt.UTC()}]
			if !seen {
				t.Fatalf("seed %d: did not judge %v", seed, key)
			}
			switch answer.verdict {
			case labelMet:
				met++
				if truth.Status != verdictSimMet {
					t.Fatalf("seed %d: %v was declared met, simulator observed %+v", seed, key, truth)
				}
			case labelMissed:
				missed++
				if truth.Status != verdictSimMissed {
					t.Fatalf("seed %d: %v was declared missed, simulator observed %+v", seed, key, truth)
				}
			}
		}
		if seed < 1_000 && smallVerdictTimeReferenceCase(sim.Record) {
			checked, loss := compareLabelReference(t, fmt.Sprint(seed), sim.Record, answers)
			compared += uint64(checked)
			precisionLoss += uint64(loss)
		}
	}
	if tested == 0 || met == 0 || missed == 0 || compared == 0 {
		t.Fatalf("insufficient population: %d decisions, %d met, %d missed, %d independent comparisons", tested, met, missed, compared)
	}
	if precisionLoss != 0 {
		t.Fatalf("%d of %d independent comparisons lost a definite result", precisionLoss, compared)
	}
	t.Logf("%d generated days, %d decisions, %d met, %d missed, %d independent comparisons, %d precision losses", cases, tested, met, missed, compared, precisionLoss)
}

func TestVerdictTimeSimulatesActorAndUTCEdgeReversals(t *testing.T) {
	check := func(t *testing.T, tamperAt, restoreAt, decideAt time.Duration, tamper, restore verdictSimActor, held bool) (verdictSimOutcome, labelDecisionAnswer) {
		t.Helper()
		history, key := verdictSimulateLabelChangeAndReversal(tamperAt, restoreAt, decideAt, tamper, restore, held)
		truth := history.Truth[key]
		got, ok := checkerLabelDecisions(history.Record, true)[labelDecisionKey{key.Number, key.DecidedAt}]
		if !truth.InDay || !ok {
			t.Fatalf("generated subject %v was not judged: simulator %+v, checker present %v", key, truth, ok)
		}
		if reference, seen := referenceLabelDecisions(history.Record, true)[key]; !seen || reference != verdictSimUnknown && reference != truth.Status {
			t.Errorf("generated subject %v: reference %q (present %t), simulator %+v", key, reference, seen, truth)
		}
		return truth, got
	}

	for _, tc := range []struct {
		name                          string
		tamperAt, restoreAt, decideAt time.Duration
		actor                         verdictSimActor
		held                          bool
	}{
		{"other-app", 11*time.Hour + 30*time.Minute, 11*time.Hour + 30*time.Minute + 5*time.Second, 11*time.Hour + 30*time.Minute + 12*time.Second, verdictSimOtherApp, true},
		{"across-opening-midnight", -2 * time.Second, time.Second, 6 * time.Second, verdictSimPerson, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			truth, got := check(t, tc.tamperAt, tc.restoreAt, tc.decideAt, tc.actor, verdictSimPerson, tc.held)
			if truth.Status != verdictSimUnknown || truth.Reason != "S1" {
				t.Fatalf("generated history did not exercise a reversal before decision: %+v", truth)
			}
			if got.verdict != labelUnresolved {
				t.Errorf("1 false definite result on 1 generated %s history: checker %s, simulator %s (%s)",
					tc.name, verdictPlantAnswerName(got.verdict), truth.Status, truth.Reason)
			}
		})
	}

	actors := []verdictSimActor{verdictSimBot, verdictSimOtherApp, verdictSimPerson, verdictSimUnidentified}
	eventPositions := []time.Duration{-2 * time.Second, 0, time.Second}
	reversalPositions := []time.Duration{-time.Second, 125 * time.Millisecond, time.Second + 125*time.Millisecond}
	for _, edge := range []time.Duration{0, verdictSimDay} {
		t.Run("edge-"+edge.String(), func(t *testing.T) {
			var cases, unresolved, falseMet, falseMissed int
			for _, event := range eventPositions {
				for _, reversal := range reversalPositions {
					if reversal <= event {
						continue
					}
					for _, tamperActor := range actors {
						for _, restoreActor := range actors {
							for _, held := range []bool{false, true} {
								cases++
								truth, got := check(t, edge+event, edge+reversal, edge+reversal+5*time.Second, tamperActor, restoreActor, held)
								if truth.Status == verdictSimUnknown {
									unresolved++
								}
								if got.verdict == labelMet && truth.Status != verdictSimMet {
									falseMet++
								}
								if got.verdict == labelMissed && truth.Status != verdictSimMissed {
									falseMissed++
								}
							}
						}
					}
				}
			}
			if cases != 192 {
				t.Fatalf("generated %d histories at %s, want 192", cases, edge)
			}
			t.Logf("%d histories at %s, %d simulator UNKNOWN, %d false met, %d false missed",
				cases, edge, unresolved, falseMet, falseMissed)
			if falseMet+falseMissed != 0 {
				t.Fail()
			}
		})
	}
}

func smallVerdictTimeReferenceCase(r verdictTimeRecord) bool {
	counts := make(map[int]int)
	for _, row := range r.Decisions {
		counts[row.Number]++
	}
	for _, p := range r.PullRequests {
		if counts[p.Number]+len(p.IssueEvents) > 12 {
			return false
		}
	}
	return true
}

func compareLabelReference(t *testing.T, name string, r verdictTimeRecord, answers map[labelDecisionKey]labelDecisionAnswer) (checked, precisionLoss int) {
	record, marshalErr := json.Marshal(r)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	t.Helper()
	reference := referenceLabelDecisions(r, true)
	if len(reference) != len(answers) {
		t.Fatalf("%s: reference judged %d decisions, checker judged %d", name, len(reference), len(answers))
	}
	for key, expected := range reference {
		answer, ok := answers[labelDecisionKey{key.Number, key.DecidedAt.UTC()}]
		if !ok {
			t.Fatalf("%s: reference judged %v but checker omitted it", name, key)
		}
		checked++
		switch answer.verdict {
		case labelMet:
			if expected != verdictSimMet {
				t.Fatalf("%s: %v met in checker and %s in reference\n%s", name, key, expected, record)
			}
		case labelMissed:
			if expected != verdictSimMissed {
				t.Fatalf("%s: %v missed in checker and %s in reference\n%s", name, key, expected, record)
			}
		case labelUnresolved:
			if expected != verdictSimUnknown {
				precisionLoss++
			}
		}
	}
	return checked, precisionLoss
}

func requireVerdictPlantAnswer(t *testing.T, r verdictTimeRecord, number int, at time.Time, want labelVerdict) {
	t.Helper()
	answer, ok := checkerLabelDecisions(r, true)[labelDecisionKey{number, at.UTC()}]
	if !ok {
		t.Fatalf("plant witness did not judge pull request %d at %s", number, at)
	}
	t.Log("plant assertion reached")
	if answer.verdict != want {
		t.Fatalf("plant discrepancy: got %s, want %s", verdictPlantAnswerName(answer.verdict), verdictPlantAnswerName(want))
	}
}

func verdictPlantAnswerName(v labelVerdict) string {
	switch v {
	case labelMet:
		return "met"
	case labelMissed:
		return "missed"
	case labelUnresolved:
		return "unknown"
	default:
		return fmt.Sprintf("invalid %d", v)
	}
}

func TestVerdictTimeHistoricalPlants(t *testing.T) {
	for _, name := range []string{
		"01-first-held-trigger", "02-empty-journal", "03-insert-time", "05-unnamed-trigger",
		"06-insert-after-decision", "07-other-source-day", "08-gap-expiry", "12-pending-row",
		"13-after-read-limit", "14-insert-second", "15-worker-handoff",
		"16-initial-state", "17-clock-skew", "18-manifest-coverage",
	} {
		t.Run(name, func(t *testing.T) {
			for _, arm := range []string{"enabled", "disabled"} {
				t.Run(arm, func(t *testing.T) {
					sim, elapsed, want, truth := verdictPlantWitness(name, arm == "enabled")
					at := time.Date(2026, time.December, 7, 0, 0, 0, 0, time.UTC).Add(elapsed)
					actual := sim.Truth[verdictSimKey{1, at}]
					if !actual.InDay || actual.Status != truth {
						t.Fatalf("plant history at %s: got %+v, want in-day %s", at, actual, truth)
					}
					requireVerdictPlantAnswer(t, sim.Record, 1, at, want)
				})
			}
		})
	}
}

func verdictPlantWitness(name string, enabled bool) (verdictSimulation, time.Duration, labelVerdict, verdictSimStatus) {
	const start = 12 * time.Hour
	h := newVerdictSimHistory(verdictSimOptions{}, 1)
	free := []verdictSimPlan{{verdict: "free"}}
	held := []verdictSimPlan{{verdict: "held"}}
	reject := []verdictSimPlan{{verdict: "held", reply: verdictSimReject}}
	want, truth := labelUnresolved, verdictSimMissed
	var at time.Duration
	switch name {
	case "01-first-held-trigger", "05-unnamed-trigger":
		h.pass(start-time.Minute, 0, 0, 0, 0, false, held)
		h.person(0, start-40*time.Second, "review-needed", true, false, 0, 0, false)
		h.fill(start-30*time.Second, false)
		h.person(0, start+100*time.Millisecond, "review-needed", false, enabled && name == "05-unnamed-trigger", 0, 0, false)
		remove := start + 600*time.Millisecond
		if name == "01-first-held-trigger" && !enabled {
			remove += 8 * time.Second
		}
		h.person(0, remove, verdictSimHeldLabel, false, false, 0, 0, false)
		at = start + 300*time.Millisecond
		h.pass(at, 0, 0, 0, 0, false, []verdictSimPlan{{verdict: "free", reply: verdictSimReject}})
	case "02-empty-journal":
		h.person(0, start-time.Minute, verdictSimHeldLabel, true, false, 0, 0, true)
		h.rank(0, start-time.Second)
		at, want = start, labelMissed
		h.pass(at, 0, 0, 0, 0, false, []verdictSimPlan{{verdict: "free", reply: verdictSimReject, loseInsert: enabled}})
		h.rank(0, start+19*time.Second)
		h.pass(start+20*time.Second, 0, 0, 0, 0, false, held)
	case "03-insert-time":
		if enabled {
			h.options.ProcessOffset = 2 * time.Second
		}
		verdictPlantAnchorAbsent(&h, start-time.Minute)
		h.rank(0, start-time.Second)
		at = start + h.options.ProcessOffset
		h.pass(start, 0, 0, 0, 0, false, reject)
		h.pass(start+500*time.Millisecond, 0, 0, 0, 0, false, free)
		h.pass(start+1200*time.Millisecond, 0, 0, 0, 0, false, held)
	case "06-insert-after-decision":
		if enabled {
			h.options.ProcessOffset, h.options.DatabaseOffset = -time.Second, time.Second
		}
		h.pass(start, 0, 0, 0, 0, false, []verdictSimPlan{{verdict: "held", applyAfter: 200 * time.Millisecond}})
		h.person(0, start+400*time.Millisecond, verdictSimHeldLabel, false, false, 0, 0, false)
		at = start + 1300*time.Millisecond + h.options.ProcessOffset
		h.pass(start+1300*time.Millisecond, 0, 0, 0, 0, false, reject)
		h.rank(0, start+19*time.Second)
		h.pass(start+20*time.Second, 0, 0, 0, 0, false, free)
	case "07-other-source-day":
		verdictPlantAnchorAbsent(&h, start-time.Minute)
		h.rank(0, start-time.Second)
		at, want = start, labelMissed
		h.pass(at, 0, 0, 0, 0, false, reject)
		source := start + 19*time.Second
		if enabled {
			source = -time.Minute
		}
		h.source(0, h.database(source), start+19*time.Second, "dispatch", "rank", "later", 0)
		h.pass(start+20*time.Second, 0, 0, 0, 0, false, free)
	case "08-gap-expiry":
		off := verdictSimMidnight
		if !enabled {
			off |= verdictSimRecordedWrites
		}
		return verdictSimulateGapDeadline(verdictSimOptions{Disable: off}), start + 2*time.Second, labelMet, verdictSimMet
	case "12-pending-row":
		var off verdictSimBehavior
		if !enabled {
			off = verdictSimPendingRows
		}
		return verdictSimulatePendingCloser(verdictSimOptions{Disable: off}), start + time.Second, want, truth
	case "13-after-read-limit":
		limit := 2 * verdictSimDay
		h.rank(0, limit-26*time.Second)
		plan := verdictSimPlan{verdict: "held", applyAfter: 12 * time.Second}
		if enabled {
			plan.reply = verdictSimApplyAfterTimeout
		}
		h.pass(limit-25*time.Second, 0, 0, 0, 0, false, []verdictSimPlan{plan})
		h.source(0, h.database(verdictSimDay-time.Minute), limit-4*time.Second, "dispatch", "rank", "gap", 0)
		at, truth = limit-3*time.Second, verdictSimMet
		h.pass(at, 0, 0, 0, 0, false, []verdictSimPlan{{verdict: "unread", peer: true}})
		h.rank(0, limit+time.Second)
		h.pass(limit+2*time.Second, 0, 0, 0, 0, false, []verdictSimPlan{{verdict: "free", unreadLabels: true}})
	case "14-insert-second":
		var off verdictSimBehavior
		if !enabled {
			off = verdictSimInsertSecondCollision
		}
		h = verdictSimInsertSecondHistory(verdictSimOptions{Disable: off})
		at, truth = 18*time.Hour+6350*time.Millisecond, verdictSimMet
		h.push(0, at+10*time.Second)
		h.pass(at+11*time.Second, 0, 0, 0, 0, false, held)
	case "15-worker-handoff":
		at := 16 * time.Hour
		var off verdictSimBehavior
		if enabled {
			at -= 2 * time.Second
		} else {
			off = verdictSimWorkerHandoff
		}
		return verdictSimulateWorkerHandoff(verdictSimOptions{Disable: off}), at, want, verdictSimMet
	case "16-initial-state", "17-clock-skew", "18-manifest-coverage":
		if enabled || name != "16-initial-state" {
			stamp := start - time.Minute
			if enabled && name == "17-clock-skew" {
				stamp = start - 5*time.Second
			}
			h.schedule(verdictSimMutation{at: stamp, actor: verdictSimOtherApp, label: verdictSimHeldLabel, add: true, missingDelivery: true})
		}
		h.rank(0, start-time.Second)
		at, want, truth = start, labelMet, verdictSimMet
		plans := held
		if name == "16-initial-state" && !enabled {
			plans, want = free, labelUnresolved
		}
		h.pass(at, 0, 0, 0, 0, false, plans)
	default:
		panic(name)
	}
	sim := h.collect(verdictSimLateRead, verdictSimLateRead+time.Second)
	if name == "18-manifest-coverage" && enabled {
		sim.Record.SourceManifest = nil
		want = labelUnresolved
	}
	return sim, at, want, truth
}

func verdictPlantAnchorAbsent(h *verdictSimHistory, at time.Duration) {
	h.schedule(verdictSimMutation{at: at - time.Second, actor: verdictSimOtherApp, label: verdictSimHeldLabel, add: true, missingDelivery: true})
	h.person(0, at, verdictSimHeldLabel, false, false, 0, 0, true)
}

func TestVerdictTimeDispatchFirstPlant(t *testing.T) {
	const start = 12 * time.Hour
	for _, arm := range []string{"enabled", "disabled"} {
		t.Run(arm, func(t *testing.T) {
			h := newVerdictSimHistory(verdictSimOptions{Disable: verdictSimPendingRows}, 1)
			verdictPlantAnchorAbsent(&h, start-time.Minute)
			h.rank(0, start-time.Second)
			h.pass(start, 0, 0, 0, 0, false, []verdictSimPlan{{verdict: "held", reply: verdictSimApplyAfterTimeout, applyAfter: 28 * time.Second}})
			h.rank(0, start+22*time.Second)
			h.pass(start+23*time.Second, 0, 0, 0, 0, false, []verdictSimPlan{{verdict: "free"}})
			early := h.collect(start+60*time.Second, start+21*time.Second)
			late := h.collect(start+60*time.Second, start+61*time.Second)
			at := h.day.Add(start)
			if early.Truth[verdictSimKey{1, at}].Status != verdictSimMissed || len(early.Record.Decisions) != 1 || len(late.Record.Decisions) != 2 {
				t.Fatalf("read snapshots did not straddle the closer: %v and %v", early.Record.Decisions, late.Record.Decisions)
			}
			fixture := readFixture[map[string]any](t, "verdict-time", "pass")
			repo, day := fixture["repo"].(string), fixture["day"].(string)
			const pull = 12
			manifest := verdictSourceManifest{Repo: repo, Day: day, Events: late.Record.SourceManifest}
			for i := range manifest.Events {
				if manifest.Events[i].Number == 1 {
					manifest.Events[i].Number = pull
				}
			}
			early.Record.Decisions[0].Number = pull
			for i := range late.Record.Decisions {
				late.Record.Decisions[i].Number = pull
			}
			var byEnded, dayReads atomic.Int64
			var readGitHub atomic.Bool
			standIn := verdictTimeStandIn(t, fixture, standInShape{}, &byEnded)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repos/acme/widgets/issues/12/events":
					readGitHub.Store(true)
					_ = json.NewEncoder(w).Encode(late.Record.PullRequests[0].IssueEvents)
				case "/api/v2/merge-window/decisions":
					rows := []journalRow{}
					if r.URL.Query().Get("day") == day {
						dayReads.Add(1)
						rows = late.Record.Decisions
						if arm == "enabled" && !readGitHub.Load() {
							rows = early.Record.Decisions
						}
					}
					_ = json.NewEncoder(w).Encode(map[string][]journalRow{"events": rows})
				default:
					standIn.Config.Handler.ServeHTTP(w, r)
				}
			}))
			defer server.Close()
			c := &apiClient{http: server.Client(), clock: requestClock, github: server.URL, dispatch: server.URL}
			var r verdictTimeRecord
			o := options{repo: repo, day: day, sourceManifest: writeTestVerdictManifest(t, manifest),
				verdictTime: verdictTimeTarget{Branch: verdictFixtureTarget(fixture).Branch, MergeBotAppID: verdictSimAppID}}
			if err := collectVerdictTime(t.Context(), c, o, &r); err != nil || len(r.ReadErrors) != 0 || dayReads.Load() != 1 || !readGitHub.Load() {
				t.Fatalf("collector witness failed: %v, read errors %v, %d decision reads, GitHub read %t", err, r.ReadErrors, dayReads.Load(), readGitHub.Load())
			}
			requireVerdictPlantAnswer(t, r, pull, at, labelMissed)
		})
	}
}

func TestVerdictTimeEarlierReversalCannotHideAMiss(t *testing.T) {
	const start = 12 * time.Hour
	for _, tc := range []struct {
		name      string
		oldTamper time.Duration
		restore   bool
		want      labelVerdict
		simulator verdictSimStatus
	}{
		{"uncovered preceding change", -2 * time.Second, false, labelMissed, verdictSimMissed},
		{"covered preceding pair", 0, false, labelMissed, verdictSimMissed},
		{"current tamper reversed", -2 * time.Second, true, labelUnresolved, verdictSimUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newVerdictSimHistory(verdictSimOptions{}, 1)
			free := []verdictSimPlan{{verdict: "free", reply: verdictSimReject}}
			h.pass(-time.Minute, 0, 0, 0, 0, false, free)
			h.changeHeldLabel(tc.oldTamper, verdictSimPerson, true)
			h.changeHeldLabel(time.Second, verdictSimPerson, false)
			h.pass(30*time.Second, 0, 0, 0, 0, false, free)
			h.changeHeldLabel(start, verdictSimPerson, true)
			if tc.restore {
				h.changeHeldLabel(start+5*time.Second, verdictSimPerson, false)
			}
			at := start + 12*time.Second
			h.pass(at, 0, 0, 0, 0, false, free)
			h.rank(0, start+20*time.Second)
			h.pass(start+21*time.Second, 0, 0, 0, 0, false, []verdictSimPlan{{verdict: "held"}})
			sim := h.collect(verdictSimLateRead, verdictSimLateRead+time.Second)
			key := verdictSimKey{Number: 1, DecidedAt: h.process(at)}
			if truth := sim.Truth[key]; !truth.InDay || truth.Status != tc.simulator {
				t.Fatalf("generated subject %v: simulator got %+v, want in-day %s", key, truth, tc.simulator)
			}
			if answer, seen := checkerLabelDecisions(sim.Record, true)[labelDecisionKey{key.Number, key.DecidedAt}]; !seen || answer.verdict != tc.want {
				t.Errorf("checker %s (present %t), simulator %s", verdictPlantAnswerName(answer.verdict), seen, tc.simulator)
			}
			if actual := referenceLabelDecisions(sim.Record, true)[key]; actual != tc.simulator {
				t.Errorf("reference %s, simulator %s", actual, tc.simulator)
			}
		})
	}
}
