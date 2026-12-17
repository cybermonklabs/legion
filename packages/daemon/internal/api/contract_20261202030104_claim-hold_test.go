package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The test rows of the claim-hold entry (contract_20261202030104_claim-hold.go). The populated
// state golden carries LEGION-218's architect suspended by the operator, and no worker held by an
// operator or a controller, so this entry adds one state body carrying both holding sources
// (`operator` and `controller`) on both architect and worker claim views, ensuring every declared
// value and key path is realised in the state and issue-record fixtures.
func init() {
	registerEntryTestRows(entryTestRows{
		entry:  claimHoldContract,
		states: claimHoldStates,
	})
}

// claimHoldStates is one state body whose two issues carry both holding sources (`operator` and
// `controller`) on both `architect.hold` and `workers.*.claim.hold`.
func claimHoldStates(t *testing.T) []State {
	t.Helper()
	archOp := ClaimViewOf(supervise.Claim{Session: "ses_hold_arch_1", State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator})
	workerCtrl := ClaimViewOf(supervise.Claim{Session: "ses_hold_impl_1", State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByController})
	archCtrl := ClaimViewOf(supervise.Claim{Session: "ses_hold_arch_2", State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByController})
	workerOp := ClaimViewOf(supervise.Claim{Session: "ses_hold_impl_2", State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator})
	return []State{{
		Daemon: DaemonInfo{
			Project:       "hold",
			SchemaVersion: 1,
			Boots:         1,
			FirstBootAt:   time.Date(2026, 11, 20, 14, 3, 27, 0, time.UTC),
			StartedAt:     time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC),
		},
		Admission: Admission{Cap: 2},
		Issues: map[string]Issue{
			"HOLD-1": {
				Key: "HOLD-1", Generation: 1, Phase: phase.Implementing, Status: "in_progress", Tree: "HOLD-1",
				Repo: "acme/widgets", DefaultBranch: "main",
				Architect: &archOp,
				Workers:   map[claim.Role]PhaseView{claim.RoleImplementer: {Claim: workerCtrl}},
			},
			"HOLD-2": {
				Key: "HOLD-2", Generation: 1, Phase: phase.Implementing, Status: "in_progress", Tree: "HOLD-2",
				Repo: "acme/widgets", DefaultBranch: "main",
				Architect: &archCtrl,
				Workers:   map[claim.Role]PhaseView{claim.RoleImplementer: {Claim: workerOp}},
			},
		},
		Settings: SettingsOf(minimalSettingsConfig(t)),
	}}
}

func TestClaimHoldInFullStateObservedViewAndBelowContract(t *testing.T) {
	t.Run("ClaimViewOf sets hold only when suspended by a holding source", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			state supervise.ClaimState
			by    supervise.SuspendSource
			want  string
		}{
			{"suspended by operator", supervise.StateSuspended, supervise.SuspendedByOperator, "operator"},
			{"suspended by controller", supervise.StateSuspended, supervise.SuspendedByController, "controller"},
			{"suspended by exit", supervise.StateSuspended, supervise.SuspendedByExit, ""},
			{"suspended by daemon", supervise.StateSuspended, supervise.SuspendedByDaemon, ""},
			{"suspended by released", supervise.StateSuspended, supervise.SuspendedByReleased, ""},
			{"suspended by unknown", supervise.StateSuspended, supervise.SuspendedByUnknown, ""},
			{"working with stale source", supervise.StateWorking, supervise.SuspendedByOperator, ""},
			{"idle", supervise.StateIdle, "", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw, err := json.Marshal(ClaimViewOf(supervise.Claim{
					State:       tc.state,
					SuspendedBy: tc.by,
				}))
				if err != nil {
					t.Fatalf("marshal ClaimView: %v", err)
				}
				var decoded map[string]any
				if err := json.Unmarshal(raw, &decoded); err != nil {
					t.Fatalf("unmarshal ClaimView: %v", err)
				}
				got, present := decoded["hold"]
				if tc.want == "" {
					if present {
						t.Fatalf("ClaimView carries hold=%v, want hold omitted", got)
					}
					return
				}
				if !present || got != tc.want {
					t.Fatalf("ClaimView hold = %v (present=%v), want %q", got, present, tc.want)
				}
			})
		}
	})

	t.Run("full state and observed view serve hold at claimHoldContract and omit it below", func(t *testing.T) {
		architect := ClaimViewOf(supervise.Claim{
			Session:     "ses_arch_1",
			State:       supervise.StateSuspended,
			SuspendedBy: supervise.SuspendedByOperator,
		})
		implementer := ClaimViewOf(supervise.Claim{
			Session:     "ses_impl_1",
			State:       supervise.StateSuspended,
			SuspendedBy: supervise.SuspendedByController,
		})
		tester := ClaimViewOf(supervise.Claim{
			Session:     "ses_test_1",
			State:       supervise.StateSuspended,
			SuspendedBy: supervise.SuspendedByExit,
		})
		state := State{
			Daemon:    DaemonInfo{Project: "LEGION", SchemaVersion: 1, Boots: 1},
			Admission: Admission{Cap: 1},
			Settings:  SettingsOf(minimalSettingsConfig(t)),
			Issues: map[string]Issue{
				"LEGION-1": {
					Key:           "LEGION-1",
					Generation:    1,
					Phase:         phase.Implementing,
					Status:        "in_progress",
					Tree:          "LEGION-1",
					Repo:          "acme/widgets",
					DefaultBranch: "main",
					Architect:     &architect,
					Workers: map[claim.Role]PhaseView{
						claim.RoleImplementer: {Claim: implementer},
						claim.RoleTester:      {Claim: tester},
					},
				},
			},
		}

		ask := func(t *testing.T, target string, contract int) map[string]any {
			t.Helper()
			options := stateOptions(state, nil)
			options.State = fakeSource{state: state, observed: state}
			handler := NewServer("127.0.0.1", 8437, options).Handler
			// Every state read presents a credential on main (stateReader); the operator's bearer
			// chooses no shape (asked, state_caller_test.go).
			req := operatorRead(target)
			req.RemoteAddr = "192.0.2.1:41000"
			if contract > 0 {
				req.Header.Set(pluginContractHeader, strconv.Itoa(contract))
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s (contract %d) = %d %s", target, contract, rec.Code, rec.Body)
			}
			var decoded map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
				t.Fatalf("decode GET %s: %v", target, err)
			}
			return decoded
		}

		entry := entryNumber(claimHoldContract)
		for _, target := range []string{"/legion/v1/state", "/legion/v1/state?view=observed"} {
			// At claimHoldContract and with no stated contract: operator and controller holds appear; exit hold is absent.
			for _, contract := range []int{0, entry} {
				body := ask(t, target, contract)
				issue := body["issues"].(map[string]any)["LEGION-1"].(map[string]any)
				arch := issue["architect"].(map[string]any)
				workers := issue["workers"].(map[string]any)
				impl := workers["implementer"].(map[string]any)["claim"].(map[string]any)
				testClaim := workers["tester"].(map[string]any)["claim"].(map[string]any)
				if arch["hold"] != "operator" {
					t.Errorf("%s at contract %d: architect.hold = %v, want \"operator\"", target, contract, arch["hold"])
				}
				if impl["hold"] != "controller" {
					t.Errorf("%s at contract %d: implementer.claim.hold = %v, want \"controller\"", target, contract, impl["hold"])
				}
				if _, has := testClaim["hold"]; has {
					t.Errorf("%s at contract %d: tester.claim.hold = %v, want absent", target, contract, testClaim["hold"])
				}
			}

			// Below claimHoldContract: hold is omitted on every claim view.
			below := ask(t, target, entry-1)
			issue := below["issues"].(map[string]any)["LEGION-1"].(map[string]any)
			arch := issue["architect"].(map[string]any)
			workers := issue["workers"].(map[string]any)
			impl := workers["implementer"].(map[string]any)["claim"].(map[string]any)
			if _, has := arch["hold"]; has {
				t.Errorf("%s below claimHoldContract: architect carries hold=%v, want absent", target, arch["hold"])
			}
			if _, has := impl["hold"]; has {
				t.Errorf("%s below claimHoldContract: implementer.claim carries hold=%v, want absent", target, impl["hold"])
			}
		}
	})
}
