package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	convertedStopClaim   = "legion-legion-legion-1-implementer"
	convertedStopControl = "legion-legion-legion-1-tester"
	convertedStopIssue   = "LEGION-1"
)

// The predecessor's `legion claims stop` of the implementer (retired with its write mark), a start
// of it written before that stop, and a tester no stop reached, which is the control.
var seedAClaimsStopBeforeTheConversion = []string{
	`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, stopped_at,
		last_start_row, retired_at_write_mark) values
		('` + convertedStopClaim + `', 'legion', 'LEGION-1', 'LEGION-1', 'implementer', 1, 'ses_implementer',
			'ses_implementer.jsonl', 'retired', 0, 0, 0, 0, 1, '2026-12-20T10:00:00Z', 900, 100),
		('` + convertedStopControl + `', 'legion', 'LEGION-1', 'LEGION-1', 'tester', 1, 'ses_tester',
			'ses_tester.jsonl', 'queued', 0, 0, 0, 0, 1, null, 0, 0)`,
	`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, write_mark) values
		(1001, 'supervise', 'LEGION-1', '{"op":"start","tree":"LEGION-1","role":"implementer","generation":1}', 0, now(), '', 90)`,
}

type convertedStopRead struct {
	d    *daemon
	st   *store.Store
	rt   *fake.Runtime
	stop int64
}

// convertedStopDaemon boots this build on a store of the release before the lossy migrations that
// holds a `legion claims stop`, so the daemon's own boot converts it, and answers the stop row the
// conversion wrote for the stopped claim (claims.stopped_start_row).
func convertedStopDaemon(t *testing.T) convertedStopRead {
	t.Helper()
	st, dsn := storeBeforeTheLossySuspensionMigrations(t, "legion_converted_stop_read", 0)
	execAllOnStore(t, st, seedAClaimsStopBeforeTheConversion...)
	cfg := testConfig(t)
	cfg.Project, cfg.PostgresDSN = "LEGION", dsn
	rt := fake.NewRuntime()
	d := startDaemon(t, cfg, fakeRuntime(rt, &built{}))
	rows := textRows(t, st.Pool(), `select token || ' ' || state || ' ' || stopped_start_row::text || ' ' || last_start_row::text
		from claims where issue = $1 order by token`, convertedStopIssue)
	if len(rows) != 2 {
		t.Fatalf("UNKNOWN: the converted store holds the claims %q, want the stopped implementer and the tester", rows)
	}
	var token, state string
	var stop, last int64
	if _, err := fmt.Sscan(rows[0], &token, &state, &stop, &last); err != nil || token != convertedStopClaim {
		t.Fatalf("UNKNOWN: read the stopped claim from %q: %v", rows[0], err)
	}
	if stop <= 0 || last > stop {
		t.Fatalf("UNKNOWN: the conversion left %s at stop row %d and last start row %d: no converted stop fences it, so "+
			"this test could see nothing", token, stop, last)
	}
	return convertedStopRead{d: d, st: st, rt: rt, stop: stop}
}

func (r convertedStopRead) get(t *testing.T, path string) map[string]any {
	t.Helper()
	status, body := r.d.request(http.MethodGet, path, nil, true)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d; body %s", path, status, body)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("decode GET %s: %v; body %s", path, err, body)
	}
	return document
}

func operatorClaimIn(t *testing.T, what string, document map[string]any, token string) map[string]any {
	t.Helper()
	claims, _ := document["claims"].([]any)
	for _, held := range claims {
		if view, _ := held.(map[string]any); view["token"] == token {
			return view
		}
	}
	t.Fatalf("UNKNOWN: %s lists no claim %s: %v", what, token, document)
	return nil
}

// stateClaimViewsIn answers every view of the claim token in an issue view of the state answer or
// of the issue record: its entry in the issue's claim map, and the role's worker view.
func stateClaimViewsIn(t *testing.T, what string, issue map[string]any, token, role string) []map[string]any {
	t.Helper()
	var views []map[string]any
	if claims, _ := issue["claims"].(map[string]any); claims != nil {
		if entry, _ := claims[token].(map[string]any); entry != nil {
			if view, _ := entry["claim"].(map[string]any); view != nil {
				views = append(views, view)
			}
		}
	}
	if workers, _ := issue["workers"].(map[string]any); workers != nil {
		if worker, _ := workers[role].(map[string]any); worker != nil {
			if view, _ := worker["claim"].(map[string]any); view != nil {
				views = append(views, view)
			}
		}
	}
	if len(views) == 0 {
		t.Fatalf("UNKNOWN: %s carries no view of %s: %v", what, token, issue)
	}
	return views
}

func wantConvertedStop(t *testing.T, what string, view map[string]any, stop int64) {
	t.Helper()
	served, carried := view["convertedStopRow"]
	if !carried {
		t.Errorf("%s carries no convertedStopRow, so the operator cannot read that a claims stop the conversion carried "+
			"stops it, nor which stop: %v", what, view)
		return
	}
	if number, _ := served.(float64); int64(number) != stop {
		t.Errorf("%s carries convertedStopRow %v, want %d, the stop row the conversion wrote", what, served, stop)
	}
}

func wantNoConvertedStop(t *testing.T, what string, view map[string]any) {
	t.Helper()
	if served, carried := view["convertedStopRow"]; carried {
		t.Errorf("%s carries convertedStopRow %v, want none: no stop reached it", what, served)
	}
}

// A `legion claims stop` the conversion carried (claims.stopped_start_row, which only the conversion
// writes) is what the operator reads on the stopped claim: the operator's claim list, the read of
// that one claim and of its issue, the state answer and the issue record each carry
// `convertedStopRow`, the outbox row of that stop, and none of them carries it on the claim no stop
// reached. The fence is unchanged: the stopped claim stays queued with no launch.
func TestTheOperatorsReadsNameTheClaimsStopTheConversionCarried(t *testing.T) {
	t.Parallel()
	r := convertedStopDaemon(t)

	list := r.get(t, "/legion/v1/operator/claims")
	one := r.get(t, "/legion/v1/operator/claims?token="+url.QueryEscape(convertedStopClaim))
	issue := r.get(t, "/legion/v1/operator/claims?issue="+convertedStopIssue)
	for what, document := range map[string]map[string]any{"the claim list": list, "the claim's read": one, "the issue's claims": issue} {
		view := operatorClaimIn(t, what, document, convertedStopClaim)
		if view["state"] != "queued" {
			t.Errorf("%s reads the stopped claim %v, want it queued", what, view["state"])
		}
		wantConvertedStop(t, what+"'s stopped claim", view, r.stop)
		if what != "the claim's read" {
			wantNoConvertedStop(t, what+"'s control claim", operatorClaimIn(t, what, document, convertedStopControl))
		}
	}

	state := r.get(t, "/legion/v1/state")
	issues, _ := state["issues"].(map[string]any)
	stateIssue, _ := issues[convertedStopIssue].(map[string]any)
	if stateIssue == nil {
		t.Fatalf("UNKNOWN: the state answer carries no issue %s: %v", convertedStopIssue, state["issues"])
	}
	record := r.get(t, "/legion/v1/issues/"+convertedStopIssue+"/record")
	for what, view := range map[string]map[string]any{"the state answer": stateIssue, "the issue record": record} {
		for _, claimView := range stateClaimViewsIn(t, what, view, convertedStopClaim, "implementer") {
			wantConvertedStop(t, what+"'s view of the stopped claim", claimView, r.stop)
		}
		for _, claimView := range stateClaimViewsIn(t, what, view, convertedStopControl, "tester") {
			wantNoConvertedStop(t, what+"'s view of the control claim", claimView)
		}
	}

	for _, call := range r.rt.CallsOf("Spawn") {
		if string(call.Spec.Claim) == convertedStopClaim {
			t.Fatalf("the daemon launched the claim the converted stop fences: %+v", call.Spec)
		}
	}
}
