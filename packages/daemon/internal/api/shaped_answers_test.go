package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func shapedServer(t *testing.T, state State, claims []supervise.Claim, logs *bytes.Buffer) http.Handler {
	t.Helper()
	options := stateOptions(state, claims)
	options.Log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	return NewServer("127.0.0.1", 8437, options).Handler
}

func stateStating(t *testing.T, handler http.Handler, remote string, contract int) []byte {
	t.Helper()
	recorder := asked(t, handler, remote, "/legion/v1/state", contract)
	if recorder.Code != http.StatusOK {
		t.Fatalf("state = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	return recorder.Body.Bytes()
}

const undeclaredValue = "a_word_no_row_declares"

type valueStripCase struct {
	state           func(t *testing.T) State
	low, high       int
	carries         func(t *testing.T, body []byte) bool
	stays           func(t *testing.T, whole, below []byte)
	undeclaredState State
	undeclaredIssue Issue
}

func valueStripCases() map[string]valueStripCase {
	answeredAt := time.Date(2026, 9, 22, 8, 45, 0, 0, time.UTC)
	return map[string]valueStripCase{
		droppedCapabilitySource: {
			state: populatedState, low: ServingFloor, high: cachesSourceContract,
			carries: func(t *testing.T, body []byte) bool {
				return slices.ContainsFunc(capabilityRowsServed(t, body), func(row map[string]any) bool {
					return row["source"] == cachesSource
				})
			},
			stays: func(t *testing.T, whole, below []byte) {
				want := capabilityRowsServed(t, withoutCachesSources(t, whole))
				if served := capabilityRowsServed(t, below); !reflect.DeepEqual(served, want) {
					t.Errorf("a caller at %d is served the capability rows %v, want %v: the strip takes the word that caller refuses and nothing else",
						ServingFloor, served, want)
				}
			},
			undeclaredState: State{Capabilities: []CapabilityState{{
				Name: string(capabilities.RepositoryCacheRoom), Status: capabilities.StatusOpen,
				Detail: "a cache ran out of room", Source: undeclaredValue,
			}}},
		},
		droppedStepStatus: {
			state: populatedState, low: ServingFloor, high: entryNumber(gateBasisContract),
			carries: func(t *testing.T, body []byte) bool {
				for _, statuses := range stepStatusesServed(t, body) {
					if slices.ContainsFunc(statuses, onBasisStatus) {
						return true
					}
				}
				return false
			},
			stays: func(t *testing.T, whole, below []byte) {
				served := stepStatusesServed(t, below)
				for key, statuses := range stepStatusesServed(t, whole) {
					var want []string
					if !slices.ContainsFunc(statuses, onBasisStatus) {
						want = statuses
					}
					if !reflect.DeepEqual(served[key], want) {
						t.Errorf("a caller at %d is served %s's gated steps as %v, want %v: an issue a step of which stands on a basis is served none, and every other issue its own",
							ServingFloor, key, served[key], want)
					}
				}
			},
			undeclaredIssue: Issue{Key: "LEGION-214", GatedSteps: []GatedStepView{
				{Step: record.DesignStepSpec, Status: GatedStepStatus(undeclaredValue)},
			}},
		},
		droppedPhase: {
			state: stateCarryingEveryDeclaredValue, low: ServingFloor, high: entryNumber(gateBasisContract),
			carries: func(t *testing.T, body []byte) bool {
				for _, word := range phaseWordsServed(t, body) {
					if word == string(phase.AwaitingChildren) {
						return true
					}
				}
				return false
			},
			stays: func(t *testing.T, whole, below []byte) {
				served := phaseWordsServed(t, below)
				for place, word := range phaseWordsServed(t, whole) {
					got, carried := served[place]
					switch {
					case word == string(phase.Step) && got != string(phase.Implementing):
						t.Errorf("a caller at %d is served %s as %q, want implementing: the band of deploymentRolesContract serves step as implementing below it",
							ServingFloor, place, got)
					case word == string(phase.Step):
					case word == string(phase.AwaitingChildren) || word == string(phase.Verifying):
						if strings.HasSuffix(place, " phase") {
							want := phase.Admitted
							if word == string(phase.Verifying) {
								want = phase.Merging
							}
							if got != string(want) {
								t.Errorf("the issue phase at %s is served as %q, want %q for %s", place, got, want, word)
							}
						} else if carried {
							t.Errorf("the phase at %s is served as %q, want the key left off for %s", place, got, word)
						}
					case got != word:
						t.Errorf("the phase at %s is served as %q, want the unchanged %q", place, got, word)
					}
				}
			},
			undeclaredIssue: Issue{Key: "LEGION-215", Phase: phase.Phase(undeclaredValue), HeldFrom: undeclaredValue,
				Architect: &ClaimView{Session: "ses_architect_215", PendingTask: &PendingTaskView{Phase: phase.Phase(undeclaredValue), QueuedAt: answeredAt}}},
		},
		droppedHoldReason: {
			state: heldIssues, low: ServingFloor, high: OwnerPlanContract,
			carries: func(t *testing.T, body []byte) bool {
				for _, hold := range holdsServed(t, body) {
					if hold[0] == string(record.HoldTaskStopped) || hold[0] == string(record.HoldForChildren) {
						return true
					}
				}
				return false
			},
			stays: func(t *testing.T, whole, below []byte) {
				served := holdsServed(t, below)
				for key, hold := range holdsServed(t, whole) {
					want := hold
					if hold[0] == string(record.HoldTaskStopped) || hold[0] == string(record.HoldForChildren) {
						want[0] = ""
					}
					if hold[1] == string(phase.Step) {
						want[1] = string(phase.Implementing)
					}
					if served[key] != want {
						t.Errorf("a caller at %d is served %s held %q, want %q: the strip takes the reason that caller refuses and nothing else",
							ServingFloor, key, served[key], want)
					}
				}
			},
			undeclaredIssue: Issue{Key: "SHAPES-3", Phase: "held", HoldReason: undeclaredValue, HeldFrom: "testing"},
		},
		droppedHeldWord: {
			state: heldWordAndWaitIssues, low: ServingFloor, high: OwnerPlanContract,
			carries: func(t *testing.T, body []byte) bool {
				for _, row := range heldRowsServed(t, body) {
					if arrivalsAt("admission.held.*.reason").heldBack(row["reason"].(string), ServingFloor) {
						return true
					}
				}
				return false
			},
			stays: func(t *testing.T, whole, below []byte) {
				served := heldRowsServed(t, below)
				for key, row := range heldRowsServed(t, whole) {
					want := row
					switch {
					case row["reason"] == string(record.HeldAwaitingChildren):
						want = map[string]any{"issue": key, "reason": string(record.HeldChildrenFirst), "heldBy": row["heldBy"]}
					case arrivalsAt("admission.held.*.reason").heldBack(row["reason"].(string), ServingFloor):
						want = map[string]any{"issue": key, "reason": string(record.HeldUnclassified)}
					}
					if !reflect.DeepEqual(served[key], want) {
						t.Errorf("a caller at %d is served %s's held row as %v, want %v: the strip rewrites the word that caller refuses and nothing else",
							ServingFloor, key, served[key], want)
					}
				}
			},
			undeclaredState: State{Admission: Admission{Held: []HeldIssue{{Issue: "SHAPES-4", Reason: record.HeldReason(undeclaredValue)}}}},
		},
		droppedFailureCause: {
			state: stateCarryingEveryDeclaredValue, low: ServingFloor, high: entryNumber(cyberPolicyContract),
			carries: func(t *testing.T, body []byte) bool {
				for _, cause := range failureCausesServed(t, body) {
					if cause == string(supervise.CauseCyberPolicy) {
						return true
					}
				}
				return false
			},
			stays: func(t *testing.T, whole, below []byte) {
				served := failureCausesServed(t, below)
				for at, cause := range failureCausesServed(t, whole) {
					want := cause
					switch cause {
					case string(supervise.CauseCyberPolicy):
						want = string(supervise.CauseProviderError)
					case string(supervise.CauseAssignedHeadMoved):
						want = string(supervise.CauseLaunchRefused)
					}
					if served[at] != want {
						t.Errorf("a caller at %d is served %s as %q, want %q: the strip rewrites the word that caller refuses and nothing else",
							ServingFloor, at, served[at], want)
					}
				}
			},
			undeclaredIssue: Issue{Key: "SHAPES-5", Architect: &ClaimView{
				Session: "ses_architect_shapes_5", State: "failed", PendingCause: undeclaredValue,
				Failure: &ClaimFailureView{Cause: undeclaredValue, Detail: "a cause no row declares"},
			}},
		},
		droppedGiveUpReason: {
			state: stateCarryingEveryDeclaredValue, low: ServingFloor, high: entryNumber(goneReviewGiveUpsContract),
			carries: func(t *testing.T, body []byte) bool {
				return slices.Contains(slices.Collect(maps.Values(giveUpReasonsServed(t, body))), string(record.GiveUpGone))
			},
			stays: func(t *testing.T, _, below []byte) {
				if served := giveUpReasonsServed(t, below); len(served) != 0 {
					t.Errorf("a caller at %d is served the open give-ups %v, want none: that caller knows no intakeGiveUps",
						ServingFloor, served)
				}
			},
			undeclaredState: State{IntakeGiveUps: IntakeGiveUpsView{Newest: []IntakeGiveUpView{
				{ID: 7, Consumer: "legion-go-SHAPES-github", Reason: record.IntakeGiveUpReason(undeclaredValue)},
			}}},
		},
		droppedControllerRuntime: {
			state: actorControllerState, low: ServingFloor, high: entryNumber(actorRuntimeContract),
			carries: func(t *testing.T, body []byte) bool {
				runtime, _ := controllerRuntimeServed(t, body)
				return runtime == actorControllerState(t).ControllerLocator.Runtime
			},
			stays: func(t *testing.T, _, below []byte) {
				if runtime, carried := controllerRuntimeServed(t, below); carried {
					t.Errorf("a caller at %d is served a controller locator of the runtime %q, want none: no older runtime stands for an actor's",
						ServingFloor, runtime)
				}
			},
			undeclaredState: State{ControllerLocator: &ControllerLocator{Runtime: undeclaredValue, External: true, SessionID: "ses_controller_shapes"}},
		},
		droppedClaimWord: {
			state: func(*testing.T) State { return claimWordsEveryState() }, low: ServingFloor, high: entryNumber(claimWordsContract),
			carries: func(t *testing.T, body []byte) bool {
				return slices.ContainsFunc(slices.Collect(maps.Values(claimStatesServed(t, body))), func(state string) bool {
					return state == string(ClaimStarting) || state == string(ClaimRunning) || state == string(ClaimFailedToStart)
				})
			},
			stays: func(t *testing.T, whole, below []byte) {
				stored := map[string]string{}
				for key, issue := range claimWordsEveryState().Issues {
					stored[key+" architect"] = string(issue.Architect.stored)
					for role, worker := range issue.Workers {
						stored[key+" "+string(role)] = string(worker.Claim.stored)
					}
				}
				served := claimStatesServed(t, below)
				for at := range claimStatesServed(t, whole) {
					if served[at] != stored[at] {
						t.Errorf("a caller at %d is served %s as %q, want %q, the state it is stored in: that caller refuses the whole body for a claim word",
							ServingFloor, at, served[at], stored[at])
					}
				}
			},
			undeclaredIssue: Issue{Key: "SHAPES-6", Architect: &ClaimView{Session: "ses_architect_shapes_6", State: undeclaredValue}},
		},
		droppedExhaustedClaim: {
			state: func(*testing.T) State { return exhaustedState() },
			low:   entryNumber(claimsExhaustedContract) - 1, high: entryNumber(claimsExhaustedContract),
			carries: func(t *testing.T, body []byte) bool {
				return slices.Contains(slices.Collect(maps.Values(exhaustedClaimsServed(t, body))), string(ClaimExhausted))
			},
			stays: func(t *testing.T, whole, below []byte) {
				served := exhaustedClaimsServed(t, below)
				for at, state := range exhaustedClaimsServed(t, whole) {
					want := state
					if state == string(ClaimExhausted) {
						want = string(ClaimFailedToStart)
					}
					if served[at] != want {
						t.Errorf("a caller at %d is served %s as %q, want %q: the strip rewrites the state that caller refuses and nothing else",
							entryNumber(claimsExhaustedContract)-1, at, served[at], want)
					}
				}
			},
			undeclaredIssue: Issue{Key: "SHAPES-7", Workers: map[claim.Role]PhaseView{
				claim.RoleImplementer: {Claim: ClaimView{Session: "ses_implementer_shapes_7", State: undeclaredValue}},
			}},
		},
		droppedExhaustedReleaseEnd: {
			state: func(*testing.T) State { return exhaustedState() },
			low:   entryNumber(claimsExhaustedContract) - 1, high: entryNumber(claimsExhaustedContract),
			carries: func(t *testing.T, body []byte) bool {
				return slices.Contains(slices.Collect(maps.Values(releasedEndsServed(t, body))), string(supervise.StateExhausted))
			},
			stays: func(t *testing.T, whole, below []byte) {
				served := releasedEndsServed(t, below)
				for token, ended := range releasedEndsServed(t, whole) {
					want := ended
					if ended == string(supervise.StateExhausted) {
						want = string(supervise.StateFailed)
					}
					if served[token] != want {
						t.Errorf("a caller at %d is served the end of %s as %q, want %q: the strip rewrites the word that caller refuses and nothing else",
							entryNumber(claimsExhaustedContract)-1, token, served[token], want)
					}
				}
			},
			undeclaredState: State{ProjectRelease: &ProjectReleaseResponse{Result: ProjectReleaseResult{Claims: []ReleasedClaim{
				{Token: "legion-shapes-shapes-8-implementer", Role: claim.RoleImplementer, Ended: undeclaredValue},
			}}}},
		},
	}
}

func failureCausesServed(t *testing.T, body []byte) map[string]string {
	t.Helper()
	type view struct {
		Failure *struct {
			Cause string `json:"cause"`
		} `json:"failure"`
		PendingCause string `json:"pendingCause"`
	}
	var state struct {
		Issues map[string]struct {
			Architect *view `json:"architect"`
			Workers   map[string]struct {
				Claim view `json:"claim"`
			} `json:"workers"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	causes := map[string]string{}
	add := func(at string, v view) {
		if v.Failure != nil {
			causes[at+" failure.cause"] = v.Failure.Cause
		}
		if v.PendingCause != "" {
			causes[at+" pendingCause"] = v.PendingCause
		}
	}
	for key, issue := range state.Issues {
		if issue.Architect != nil {
			add(key+" architect", *issue.Architect)
		}
		for role, worker := range issue.Workers {
			add(key+" "+role, worker.Claim)
		}
	}
	return causes
}

func claimStatesServed(t *testing.T, body []byte) map[string]string {
	t.Helper()
	type view struct {
		State string `json:"state"`
	}
	var state struct {
		Issues map[string]struct {
			Architect *view `json:"architect"`
			Workers   map[string]struct {
				Claim view `json:"claim"`
			} `json:"workers"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	served := map[string]string{}
	for key, issue := range state.Issues {
		if issue.Architect != nil {
			served[key+" architect"] = issue.Architect.State
		}
		for role, worker := range issue.Workers {
			served[key+" "+role] = worker.Claim.State
		}
	}
	return served
}

func giveUpReasonsServed(t *testing.T, body []byte) map[string]string {
	t.Helper()
	var state struct {
		IntakeGiveUps *struct {
			Newest []struct {
				ID     int64  `json:"id"`
				Reason string `json:"reason"`
			} `json:"newest"`
		} `json:"intakeGiveUps"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	reasons := map[string]string{}
	if state.IntakeGiveUps == nil {
		return reasons
	}
	for _, given := range state.IntakeGiveUps.Newest {
		reasons[strconv.FormatInt(given.ID, 10)] = given.Reason
	}
	return reasons
}

func onBasisStatus(status string) bool {
	return status == string(GatedStepOpenOnBasis) || status == string(GatedStepPendingOnBasis)
}

func stepStatusesServed(t *testing.T, body []byte) map[string][]string {
	t.Helper()
	var state struct {
		Issues map[string]struct {
			GatedSteps []struct {
				Status string `json:"status"`
			} `json:"gatedSteps"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	served := map[string][]string{}
	for key, issue := range state.Issues {
		for _, step := range issue.GatedSteps {
			served[key] = append(served[key], step.Status)
		}
	}
	return served
}

func phaseWordsServed(t *testing.T, body []byte) map[string]string {
	t.Helper()
	type task struct {
		PendingTask *struct {
			Phase string `json:"phase"`
		} `json:"pendingTask"`
	}
	var state struct {
		Issues map[string]struct {
			Phase     string `json:"phase"`
			HeldFrom  string `json:"heldFrom"`
			Architect *task  `json:"architect"`
			Workers   map[string]struct {
				Claim task `json:"claim"`
			} `json:"workers"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	served := map[string]string{}
	carry := func(place, word string) {
		if word != "" {
			served[place] = word
		}
	}
	for key, issue := range state.Issues {
		carry(key+" phase", issue.Phase)
		carry(key+" heldFrom", issue.HeldFrom)
		if issue.Architect != nil && issue.Architect.PendingTask != nil {
			carry(key+" architect.pendingTask.phase", issue.Architect.PendingTask.Phase)
		}
		for role, worker := range issue.Workers {
			if worker.Claim.PendingTask != nil {
				carry(key+" workers."+role+".pendingTask.phase", worker.Claim.PendingTask.Phase)
			}
		}
	}
	return served
}

func eachValueStrip(t *testing.T, read func(t *testing.T, row valueStrip, tc valueStripCase)) {
	t.Helper()
	cases := valueStripCases()
	rows := map[string]bool{}
	for _, row := range valueStrips() {
		tc, cased := cases[row.dropped]
		if !cased {
			t.Errorf("the value strip that drops %q has no case here: a strip is added with the bodies it is read on", row.dropped)
			continue
		}
		rows[row.dropped] = true
		t.Run(row.dropped, func(t *testing.T) { read(t, row, tc) })
	}
	for dropped := range cases {
		if !rows[dropped] {
			t.Errorf("the case for %q reads no row of valueStrips: the row it was written for is gone or drops something else", dropped)
		}
	}
}

func TestEveryValueStripFollowsThePodsLowestContract(t *testing.T) {
	t.Parallel()
	eachValueStrip(t, func(t *testing.T, _ valueStrip, tc valueStripCase) {
		logs := &bytes.Buffer{}
		handler := shapedServer(t, tc.state(t), nil, logs)
		whole := stateStating(t, handler, "192.0.2.1:41000", DaemonAPIVersion())
		if !tc.carries(t, whole) {
			t.Fatalf("the body served at %d carries no value this strip takes; this proves nothing: %s", DaemonAPIVersion(), whole)
		}

		at := stateStating(t, handler, "192.0.2.1:41000", tc.high)
		if !tc.carries(t, at) {
			t.Errorf("a caller at %d is served no value this strip takes, want it: the value arrived at or below %d; %s",
				tc.high, tc.high, at)
		}

		below := stateStating(t, handler, "192.0.2.1:41000", tc.low)

		if tc.carries(t, below) {
			t.Errorf("a caller at %d is served a value this strip takes, want none: the value arrived above %d and that caller refuses the whole body for it; %s",
				tc.low, tc.low, below)
		}
		tc.stays(t, whole, below)

		if logs.Len() != 0 {
			t.Errorf("the callers logged %s, want no line: every contract they state is one this daemon describes", logs)
		}
	})
}

func TestEveryValueStripHoldsBackAValueNoRowDeclares(t *testing.T) {
	t.Parallel()
	for _, field := range EnumeratedFields() {
		for _, value := range field.Values {
			if value.Value == undeclaredValue {
				t.Fatalf("the declared table names %q, at `%s` of the %s answer since %d; this proves nothing of a value no row declares",
					undeclaredValue, field.KeyPath, field.Answer, value.Since)
			}
		}
	}
	eachValueStrip(t, func(t *testing.T, row valueStrip, tc valueStripCase) {
		if row.state != nil {
			wantUndeclaredValueHeldBack(t, row.state, tc.undeclaredState)
		}
		if row.issue != nil {
			wantUndeclaredValueHeldBack(t, row.issue, tc.undeclaredIssue)
		}
	})
}

func wantUndeclaredValueHeldBack[T any](t *testing.T, take func(T, int) (T, bool), body T) {
	t.Helper()
	word := []byte(strconv.Quote(undeclaredValue))
	marshalled := func(body T) []byte {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal the body %+v: %v", body, err)
		}
		return encoded
	}
	whole := marshalled(body)
	if !bytes.Contains(whole, word) {
		t.Fatalf("the case's body %s carries no %s; this proves nothing", whole, word)
	}

	below, took := take(body, DaemonAPIVersion()-1)
	if served := marshalled(below); !took || bytes.Contains(served, word) {
		t.Errorf("at %d the strip reports %v and serves %s, want it to report true and serve no %s: a value no row declares arrives at %d, above that caller",
			DaemonAPIVersion()-1, took, served, word, DaemonAPIVersion())
	}
	at, took := take(body, DaemonAPIVersion())
	if served := marshalled(at); took || !bytes.Equal(served, whole) {
		t.Errorf("at %d the strip reports %v and serves %s, want it to report false and serve the body as it was, %s: a caller at this daemon's own contract admits the value",
			DaemonAPIVersion(), took, served, whole)
	}
}

func capabilityRowsServed(t *testing.T, body []byte) []map[string]any {
	t.Helper()
	var state struct {
		Capabilities []map[string]any `json:"capabilities"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	return state.Capabilities
}

func bodyWithoutContract(t *testing.T, body []byte) string {
	t.Helper()
	var served map[string]json.RawMessage
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	if _, marked := served["contract"]; !marked {
		t.Fatalf("the state %s carries no contract mark: this comparison proves nothing", body)
	}
	delete(served, "contract")
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestTheEdgesOfTheContractACallerIsServed(t *testing.T) {
	t.Parallel()
	logs := &bytes.Buffer{}
	full := shapedServer(t, populatedState(t), podClaims(DaemonAPIVersion()), logs)
	whole := stateStating(t, full, statePodAddr+":41000", 0)
	logs.Reset()

	t.Run("below the floor", func(t *testing.T) {
		const caller = "192.0.2.1:41000"
		below := ServingFloor - 1
		logs := &bytes.Buffer{}
		handler := shapedServer(t, populatedState(t), podClaims(DaemonAPIVersion()), logs)

		body := stateStating(t, handler, caller, below)

		logged := logs.String()
		if !strings.Contains(logged, fmt.Sprintf(`"pluginContract":%d`, below)) || !strings.Contains(logged, `"caller":"`+caller+`"`) {
			t.Errorf("logs %s do not name the contract the caller stated and its address", logged)
		}
		if lines := strings.Count(strings.TrimSpace(logged), "\n") + 1; lines != 1 {
			t.Errorf("logs %s carry %d lines, want the one line this edge writes", logged, lines)
		}

		issues := issuesOf(t, body)
		for _, key := range slices.Sorted(maps.Keys(issues)) {
			route := "GET /legion/v1/issues/" + key + "/record"
			record := recordOf(t, handler, caller, key, below)
			if string(record) != string(issues[key]) {
				t.Errorf("%s served a caller at %d a record other than the issue its state holds: %s,\nwant %s", route, below, record, issues[key])
			}
		}
		if got, want := bodyWithoutContract(t, body), bodyWithoutContract(t, stateStating(t, handler, caller, ServingFloor)); got != want {
			t.Errorf("a caller at %d was served %s,\nwant the body the floor is served, but for its contract mark, %s", below, got, want)
		}
	})

	t.Run("above this daemon's own", func(t *testing.T) {
		logs := &bytes.Buffer{}
		handler := shapedServer(t, populatedState(t), podClaims(DaemonAPIVersion()), logs)

		body := stateStating(t, handler, "192.0.2.1:41000", DaemonAPIVersion()+1)

		if string(body) != string(whole) {
			t.Errorf("a caller above this contract was served %s, want the body this contract writes %s", body, whole)
		}
		logged := logs.String()
		if !strings.Contains(logged, fmt.Sprintf(`"pluginContract":%d`, DaemonAPIVersion()+1)) ||
			!strings.Contains(logged, `"caller":"192.0.2.1:41000"`) {
			t.Errorf("logs %s do not name the contract and the caller's address", logged)
		}
		if lines := strings.Count(strings.TrimSpace(logged), "\n") + 1; lines != 1 {
			t.Errorf("logs %s carry %d lines, want the one line this edge writes", logged, lines)
		}
	})

	t.Run("a contract no change ever shipped under", func(t *testing.T) {
		logs := &bytes.Buffer{}
		handler := shapedServer(t, populatedState(t), podClaims(DaemonAPIVersion()), logs)
		supported := SupportedContracts()
		for _, tc := range []struct{ stated, nearest int }{{stated: supported[0] + 1, nearest: supported[0]}, {stated: supported[1] + 1, nearest: supported[1]}} {
			t.Run(strconv.Itoa(tc.stated), func(t *testing.T) {
				if slices.Contains(SupportedContracts(), tc.stated) {
					t.Fatalf("SupportedContracts records %d; this case proves nothing", tc.stated)
				}
				body := stateStating(t, handler, "192.0.2.1:41000", tc.stated)
				nearest := stateStating(t, handler, "192.0.2.1:41000", tc.nearest)
				if string(body) != string(nearest) {
					t.Errorf("a caller stating %d was served %s, want the nearest recorded contract %d's body %s",
						tc.stated, body, tc.nearest, nearest)
				}
			})
		}
		if logs.Len() != 0 {
			t.Errorf("a caller between the floor and this contract logged %s, want no line", logs)
		}
	})

	t.Run("a caller that states no contract from a pod whose claims store one below the floor", func(t *testing.T) {
		logs := &bytes.Buffer{}
		handler := shapedServer(t, populatedState(t), podClaims(ServingFloor-1), logs)

		if body := stateStating(t, handler, statePodAddr+":41000", 0); withoutLowestContract(t, body) != withoutLowestContract(t, whole) {
			t.Errorf("state = %s, want the body this contract writes %s", body, whole)
		}
		if logs.Len() != 0 {
			t.Errorf("logs = %s, want no line: a caller that states no contract is served this daemon's own body", logs)
		}
	})
}

func TestShapeAnswerShapesEveryAnswer(t *testing.T) {
	t.Parallel()
	state := populatedState(t)
	for _, answer := range Answers() {
		if answerRetired(answer) {
			continue
		}
		t.Run(string(answer.ID), func(t *testing.T) {
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Fatalf("shapeAnswer has no row for %s: %v", answer.ID, recovered)
				}
			}()
			switch answer.ID {
			case AnswerState:
				body, _ := shapeAnswer(AnswerState, state, ServingFloor, ServingFloor)
				shaped, isState := body.(State)
				if !isState {
					t.Fatalf("the state answer was shaped to %T, want a State", body)
				}
				if !shaped.Settings.reviewRoundCapShown {
					t.Error("the state served at the floor carries no `review_round_cap` stand-in")
				}
				if !shaped.Settings.blockerMergeEndsWaitShown {
					t.Error("the state served at the floor carries no `blocker_merge_ends_wait` stand-in")
				}
			case AnswerIssueRecord:
				recorded := state.Issues[recordGoldenIssue]
				recorded.PullRequest = pullRequestFieldsState().Issues["LEGION-208"].PullRequest
				body, _ := shapeAnswer(AnswerIssueRecord, recorded, ServingFloor, ServingFloor)
				shaped, isIssue := body.(Issue)
				if !isIssue {
					t.Fatalf("the record answer was shaped to %T, want an Issue", body)
				}
				shown := false
				for _, worker := range shaped.Workers {
					shown = shown || worker.roundsShown
				}
				if !shown {
					t.Error("the record served at the floor carries no worker's `rounds` stand-in: the record's row shapes the issue as the state's row shapes it (shapeIssue)")
				}
			case AnswerRefusal:
				failure := Failure{Code: "GRANT_NOT_FOUND", Error: "no grant for this command"}
				if shaped, _ := shapeAnswer(AnswerRefusal, failure, ServingFloor, ServingFloor); shaped != any(failure) {
					t.Errorf("a plain refusal was shaped to %v, want the body it was given", shaped)
				}
				refused := PauseFailure{Failure: Failure{Code: projectPaused, Error: "the project is paused"}, Pause: &PauseView{ID: 7}}
				if shaped, _ := shapeAnswer(AnswerRefusal, refused, ServingFloor, ServingFloor); !reflect.DeepEqual(shaped, any(refused)) {
					t.Errorf("a PauseFailure was shaped to %+v at the floor, want it whole: every contract from the floor reads its pause", shaped)
				}
			case AnswerPlanRegister:
				needs, added := []string{}, []string{"a"}
				taken := PlanRegisterResponse{Plan: RegisteredPlan{Version: 2, Added: &added, Tasks: []RegisteredTask{
					{ID: "a", Steps: []string{"implementer"}, Needs: &needs, Running: []RunningStep{{Kind: "step", Place: 1, Role: "implementer"}}}}}}
				below, _ := shapeAnswer(AnswerPlanRegister, taken, entryNumber(runningStepContract)-1, entryNumber(runningStepContract)-1)
				if shaped, isTaken := below.(PlanRegisterResponse); !isTaken || shaped.Plan.Tasks[0].Running != nil || shaped.Plan.Tasks[0].Needs != nil || shaped.Plan.Added != nil {
					t.Errorf("register_plan's answer served below the running-step entry = %+v, want its task without `running` or `needs`, and no `added`", below)
				}
				if taken.Plan.Tasks[0].Running == nil || taken.Plan.Tasks[0].Needs == nil || taken.Plan.Added == nil {
					t.Error("the shaping wrote the task of the body the route built: the tasks are copied before one is written")
				}
				at, _ := shapeAnswer(AnswerPlanRegister, taken, entryNumber(runningStepContract), entryNumber(runningStepContract))
				if shaped, isTaken := at.(PlanRegisterResponse); !isTaken || shaped.Plan.Tasks[0].Running == nil || shaped.Plan.Tasks[0].Needs != nil || shaped.Plan.Added != nil {
					t.Errorf("register_plan's answer served at the running-step entry = %+v, want its task with `running` and without `needs`, and no `added`", at)
				}
				several, _ := shapeAnswer(AnswerPlanRegister, taken, entryNumber(severalTasksContract), entryNumber(severalTasksContract))
				if !reflect.DeepEqual(several, any(taken)) {
					t.Errorf("register_plan's answer served at the several-tasks entry = %+v, want the body the route built, `needs` and `added` with it", several)
				}
			case AnswerRegister:
				registration := claim.RegisterResponse{ClaimToken: "legion-legion-legion-208-architect", PromptAgents: []string{"oracle"}, Replaces: "ses_before"}
				older := claim.RegisterResponse{ClaimToken: registration.ClaimToken, PromptAgents: registration.PromptAgents}
				if shaped, _ := shapeAnswer(AnswerRegister, registration, ServingFloor, ServingFloor); !reflect.DeepEqual(shaped, any(older)) {
					t.Errorf("a registration was shaped to %+v at the floor, want it without `replaces`, which replacesContract added", shaped)
				}
				if shaped, _ := shapeAnswer(AnswerRegister, registration, entryNumber(replacesContract), entryNumber(replacesContract)); !reflect.DeepEqual(shaped, any(registration)) {
					t.Errorf("a registration was shaped to %+v at the replaces entry's number, want the body it was given", shaped)
				}
			case AnswerRegisterController:
				registration := ControllerRegisterResponse{ClaimToken: "legion-legion-controller", Replaces: "ses_before"}
				if shaped, _ := shapeAnswer(AnswerRegisterController, registration, ServingFloor, ServingFloor); !reflect.DeepEqual(shaped, any(ControllerRegisterResponse{ClaimToken: registration.ClaimToken})) {
					t.Errorf("a controller's registration was shaped to %+v at the floor, want it without `replaces`, which replacesContract added", shaped)
				}
				if shaped, _ := shapeAnswer(AnswerRegisterController, registration, entryNumber(replacesContract), entryNumber(replacesContract)); !reflect.DeepEqual(shaped, any(registration)) {
					t.Errorf("a controller's registration was shaped to %+v at the replaces entry's number, want the body it was given", shaped)
				}
			case AnswerAgentAction:
				action := AgentActionResponse{State: "failed", PhaseNotRestarted: "LEGION-209's start waits for its slot"}
				below := entryNumber(claimStartContract) - 1
				if shaped, _ := shapeAnswer(AnswerAgentAction, action, below, below); shaped != any(AgentActionResponse{State: action.State}) {
					t.Errorf("an agent action's answer was shaped to %+v below the claim start entry, want it without `phaseNotRestarted`, which claimStartContract added", shaped)
				}
				if shaped, _ := shapeAnswer(AnswerAgentAction, action, entryNumber(claimStartContract), entryNumber(claimStartContract)); shaped != any(action) {
					t.Errorf("an agent action's answer was shaped to %+v at the claim start entry's number, want the body it was given", shaped)
				}
			case AnswerOwed:
				owed := OwedResponse{Owes: true, Work: "the testing phase of LEGION-208", Wait: waitContractView()}
				below := entryNumber(stepRunWaitsContract) - 1
				if shaped, _ := shapeAnswer(AnswerOwed, owed, below, below); !reflect.DeepEqual(shaped, any(OwedResponse{Owes: owed.Owes, Work: owed.Work})) {
					t.Errorf("the owed answer was shaped to %+v below the step-run waits entry, want it without `wait`, which stepRunWaitsContract added", shaped)
				}
				if shaped, _ := shapeAnswer(AnswerOwed, owed, entryNumber(stepRunWaitsContract), entryNumber(stepRunWaitsContract)); !reflect.DeepEqual(shaped, any(owed)) {
					t.Errorf("the owed answer was shaped to %+v at the step-run waits entry's number, want the body it was given", shaped)
				}
				identified := owedWorkIDContractBody()
				beforeID := entryNumber(owedWorkIdContract) - 1
				withoutID := identified
				withoutID.WorkID = ""
				if shaped, _ := shapeAnswer(AnswerOwed, identified, beforeID, beforeID); !reflect.DeepEqual(shaped, any(withoutID)) {
					t.Errorf("the owed answer was shaped to %+v below the owed-work-id entry, want it without `workId`, which owedWorkIdContract added, and with `wait`", shaped)
				}
				if shaped, _ := shapeAnswer(AnswerOwed, identified, entryNumber(owedWorkIdContract), entryNumber(owedWorkIdContract)); !reflect.DeepEqual(shaped, any(identified)) {
					t.Errorf("the owed answer was shaped to %+v at the owed-work-id entry's number, want the body it was given", shaped)
				}
			default:
				body := map[string]string{"shape": "unmoved"}
				if shaped, _ := shapeAnswer(answer.ID, body, ServingFloor, ServingFloor); !reflectEqualBody(shaped, body) {
					t.Errorf("the %s answer was shaped to %v, want the body it was given", answer.ID, shaped)
				}
			}
		})
	}
}

func reflectEqualBody(shaped any, body map[string]string) bool {
	given, ok := shaped.(map[string]string)
	return ok && len(given) == len(body) && given["shape"] == body["shape"]
}

func TestTheHeaderRefusesNoCallerAndMovesNoStaleRefusal(t *testing.T) {
	t.Parallel()
	h, logs := newStaleHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	session := "ses_implementer"
	current := h.registerContract(boot, session, DaemonAPIVersion(), true)
	recorded := DaemonAPIVersion() - 1
	h.makeStale(t, token, session, current.Secret, recorded)
	stated := http.Header{pluginContractHeader: []string{strconv.Itoa(ServingFloor)}}

	wantRefusal(t,
		h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: token, SessionID: session, Secret: current.Secret, Generation: current.Generation,
		}, stated),
		http.StatusConflict, claim.StalePluginContract(recorded, DaemonAPIVersion()).Message)
	refused(t, h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
		SessionID: session, Secret: current.Secret, Tree: "LEGION-208", Issue: "LEGION-208",
	}, stated), http.StatusConflict, "STALE_PLUGIN_CONTRACT")

	logged := logs.String()
	if !strings.Contains(logged, fmt.Sprintf(`"pluginContract":%d`, recorded)) {
		t.Errorf("logs %s do not name the contract the claim's registration recorded", logged)
	}
	if strings.Contains(logged, fmt.Sprintf(`"pluginContract":%d`, ServingFloor)) {
		t.Errorf("logs %s name the header's contract, which decides the shape and nothing else", logged)
	}
}

func TestTheExemptionsFromTheStaleRefusalStandWithAHeader(t *testing.T) {
	t.Parallel()
	recorded := DaemonAPIVersion() - 1
	stated := http.Header{pluginContractHeader: []string{strconv.Itoa(ServingFloor)}}

	for _, tc := range []struct {
		name    string
		harness func(t *testing.T) *harness
		seed    func(t *testing.T, h *harness, token claim.Token)
	}{
		{
			name: "a claim whose launch installs no plugin",
			harness: func(t *testing.T) *harness {
				return newNoInstallHarness(t, func(c supervise.Claim) bool { return c.Role == claim.RoleImplementer })
			},
		},
		{
			name:    "a claim whose update round is open",
			harness: newHarness,
			seed: func(t *testing.T, h *harness, token claim.Token) {
				staleWith(t, h, token, func(c *supervise.Claim) { c.UpdateRound = "round-1" })
			},
		},
		{
			name:    "a claim stored working",
			harness: newHarness,
			seed: func(t *testing.T, h *harness, token claim.Token) {
				staleWith(t, h, token, func(c *supervise.Claim) { c.State = supervise.StateWorking })
			},
		},
		{
			name:    "a daemon that can relaunch nothing",
			harness: newHarnessUnrelaunchable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.harness(t)
			relaunchable := tc.name != "a daemon that can relaunch nothing"
			token, boot := h.launch("LEGION-208", claim.RoleImplementer)
			session := "ses_implementer"
			current := h.registerContract(boot, session, DaemonAPIVersion(), relaunchable)
			h.makeStale(t, token, session, current.Secret, recorded)
			if tc.seed != nil {
				tc.seed(t, h, token)
			}

			ready := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
				ClaimToken: token, SessionID: session, Secret: current.Secret, Generation: current.Generation,
			}, stated)
			grants := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
				SessionID: session, Secret: current.Secret, Tree: "LEGION-208", Issue: "LEGION-208",
			}, stated)

			if ready.Code != http.StatusNoContent {
				t.Errorf("ready from an exempt claim = %d, want 204; body %s", ready.Code, ready.Body)
			}
			if grants.Code != http.StatusOK {
				t.Errorf("grants for an exempt claim = %d, want 200; body %s", grants.Code, grants.Body)
			}
		})
	}
}

func staleWith(t *testing.T, h *harness, token claim.Token, with func(*supervise.Claim)) {
	t.Helper()
	c := h.stored(token)
	with(&c)
	if _, err := h.store.PutClaim(t.Context(), c); err != nil {
		t.Fatalf("seed the stale window of %s: %v", token, err)
	}
	h.supervisor.restart(t, token)
}
