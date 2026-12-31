package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	legionclaim "github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestProjectRescheduleCheckCommand(t *testing.T) {
	t.Parallel()
	const key = "LEGION-209"
	opened := time.Date(2026, 12, 7, 15, 7, 25, 851290000, time.UTC)
	want := time.Date(2026, 12, 26, 21, 0, 0, 0, time.UTC)
	st := testpg.CloneStore(t, "legion_cmd_check_reschedule")
	records := record.NewStore()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(records, workflow.Config{Project: "LEGION",
		Clock: func() time.Time { return want.Add(-time.Hour) }}, quiet, workflowtest.Core)
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: key, Tree: key, Project: "LEGION",
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Status: "backlog", DispatchStatus: "backlog", Generation: 1}, phase.Done); err != nil {
			return err
		}
		return records.PutProductionCheck(ctx, tx, record.ProductionCheck{Issue: key, Tree: key, Project: "LEGION",
			Repo: "acme/widgets", Number: 42, MergeSHA: strings.Repeat("a", 40), Role: legionclaim.RoleTester,
			OpenedAt: opened, BoundAt: opened.Add(21 * 24 * time.Hour), Looks: 21, Generation: 1, OpenedGeneration: 1})
	}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.NewServer("127.0.0.1", 0, api.Options{
		Pool: st.Pool(), Record: records, Project: "legion", DispatchProject: "LEGION",
		OperatorToken: pauseOperatorToken, Log: quiet, Handlers: []intake.Handler{engine},
	}).Handler)
	t.Cleanup(server.Close)
	tokenFile := writeFile(t, "operator-token", pauseOperatorToken+"\n")
	var out, errOut bytes.Buffer
	code := runCommandBinary(t, t.Context(), buildLegion(t), []string{"project", "reschedule-check", "--issue", key,
		"--opened-at", opened.Format(time.RFC3339Nano), "--looks", "21", "--wake-at", want.Format(time.RFC3339),
		"--operator-token-file", tokenFile, "--port", strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port)}, &out, &errOut)
	if code != 0 || errOut.Len() != 0 || !strings.Contains(out.String(), want.Format(time.RFC3339)) {
		t.Fatalf("legion project reschedule-check = %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	var got time.Time
	if err := st.Pool().QueryRow(t.Context(), "select wake_at from production_checks where issue = $1", key).Scan(&got); err != nil || !got.Equal(want) {
		t.Fatalf("stored wake = %s, want %s: %v", got, want, err)
	}
	t.Log(strings.TrimSpace(out.String()))
}
