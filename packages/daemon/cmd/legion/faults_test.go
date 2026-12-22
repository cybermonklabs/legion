package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestLegionFaultsPrintsEveryFaultSince(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/legion/v1/operator/faults" || r.URL.Query().Get("since") != "25h0m0s" {
			http.Error(w, "wrong fault selection", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fault-operator" {
			http.Error(w, "not the operator", http.StatusForbidden)
			return
		}
		reports := make([]map[string]any, 110)
		for i := range reports {
			reports[i] = map[string]any{
				"issue": fmt.Sprintf("ACME-%d", i+1), "kind": "workspace-no-reader", "dedupe": fmt.Sprintf("decline:%d", i+1),
				"openedAt": "2026-01-01T00:00:00Z", "evidence": map[string]string{"kind": "workspace-no-reader", "reason": "No reader for the pod."},
			}
		}
		if err := json.NewEncoder(w).Encode(reports); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	port := strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port)
	tokenFile := writePrivate(t, t.TempDir(), "operator-token", "fault-operator\n")
	args := []string{"faults", "--port", port, "--operator-token-file", tokenFile, "--since", "25h"}
	code, output, stderr := legionRun(t, append(args, "--json")...)
	if code != 0 || stderr != "" {
		t.Fatalf("legion faults --json: exit %d, stderr %q", code, stderr)
	}
	var rows []struct{ Issue string }
	if err := json.Unmarshal([]byte(output), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 110 || rows[0].Issue != "ACME-1" || rows[109].Issue != "ACME-110" {
		t.Fatalf("faults did not print all 110 records: %v", rows)
	}
	code, output, stderr = legionRun(t, args...)
	if code != 0 || stderr != "" || !strings.Contains(output, "ACME-110") || strings.Count(output, "No reader for the pod.") != 110 {
		t.Fatalf("legion faults: exit %d, stderr %q, output %q", code, stderr, output)
	}
}

func TestStateListsTheHundredNewestFaults(t *testing.T) {
	st := testpg.CloneStore(t, "legion_faults_cli")
	records := record.NewStore()
	now := time.Unix(36000, 0).UTC()
	const token = "fault-history-test-operator"
	server := httptest.NewServer(api.NewServer("127.0.0.1", 0, api.Options{
		Project: "acme", DispatchProject: slotsProject, Pool: st.Pool(), StateTransactions: st.Pool(),
		State: slotsStateSource{store: st, now: now}, Record: records, OperatorToken: token,
		Now: func() time.Time { return now },
	}).Handler)
	t.Cleanup(server.Close)
	port := strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port)
	tokenFile := writePrivate(t, t.TempDir(), "operator-token", token+"\n")
	run := func(command string, flags ...string) string {
		t.Helper()
		code, out, stderr := legionRun(t, append([]string{command, "--port", port, "--operator-token-file", tokenFile, "--json"}, flags...)...)
		if code != 0 || stderr != "" {
			t.Fatalf("legion %s: exit %d, stderr %q", command, code, stderr)
		}
		return out
	}
	projectFaults := func() []api.OperatorFaultView {
		t.Helper()
		var got struct{ OperatorFaults []api.OperatorFaultView }
		if err := json.Unmarshal([]byte(run("state")), &got); err != nil {
			t.Fatal(err)
		}
		return got.OperatorFaults
	}
	if empty := projectFaults(); empty == nil || len(empty) != 0 {
		t.Fatalf("state must serve an empty fault list, got %v", empty)
	}
	seed := func(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error {
		if inserted, err := records.RecordOperatorFault(ctx, tx, record.OperatorFault{
			Issue: issue, Kind: "worker-stalled", Dedupe: issue, OpenedAt: at,
			Evidence: record.ControllerNotice{Kind: "worker-stalled", Reason: "Read the failed recovery."},
		}, false); !inserted || err != nil {
			return fmt.Errorf("record %s: inserted %t, error %v", issue, inserted, err)
		}
		return nil
	}
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for i := range 111 {
			if err := seed(ctx, tx, fmt.Sprintf("ACME-%d", 200+i), now.Add(time.Duration(i-120)*time.Minute)); err != nil {
				return err
			}
		}
		return seed(ctx, tx, "OTHER-9", now)
	}); err != nil {
		t.Fatal(err)
	}
	newest := projectFaults()
	if len(newest) != 100 || newest[0].Issue != "ACME-310" || newest[99].Issue != "ACME-211" {
		t.Fatalf("state did not list the 100 newest faults for ACME: %v", newest)
	}
	code, text, stderr := legionRun(t, "state", "--port", port, "--operator-token-file", tokenFile)
	if code != 0 || stderr != "" || !strings.Contains(text, "operator notices pending: 111\n") {
		t.Fatalf("legion state should count all 111 notices for ACME, not just the 100 listed faults or the other project's fault: exit %d, stdout %q, stderr %q", code, text, stderr)
	}
	var evidence struct{ Reason string }
	if err := json.Unmarshal(newest[0].Evidence, &evidence); err != nil || evidence.Reason != "Read the failed recovery." {
		t.Fatalf("state fault evidence %s, error %v", newest[0].Evidence, err)
	}
	var history []api.OperatorFaultView
	if err := json.Unmarshal([]byte(run("faults", "--since", "119m")), &history); err != nil {
		t.Fatal(err)
	}
	if len(history) != 110 || history[0].Issue != "ACME-310" || history[109].Issue != "ACME-201" {
		t.Fatalf("history should contain 110 faults since the cutoff from ACME, got %v", history)
	}
	request := httptest.NewRequest(http.MethodGet, "/legion/v1/operator/faults", nil)
	refused := httptest.NewRecorder()
	server.Config.Handler.ServeHTTP(refused, request)
	if refused.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated fault history request got %d", refused.Code)
	}
}
