package daemon

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type rv2Log struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *rv2Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *rv2Log) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.buf.String()
	l.buf.Reset()
	return s
}

func (h *historyRig) rv2Row(query string, args ...any) string {
	rows, err := h.pool.Query(h.t.Context(), query, args...)
	if err != nil {
		return err.Error()
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return err.Error()
		}
		out = append(out, fmt.Sprint(values))
	}
	return strings.Join(out, " ; ")
}

func (h *historyRig) rv2Dump(at string, log *rv2Log) {
	end := h.end()
	fmt.Printf("RESULT K %s | ends=%s phase=%s status=%s/%s stoppedBy=%q stopSeq=%d gen=%d readmitted=%d cursor=%d slotted=%t failing=%q\n", at, end.Ends, end.Phase, end.Status, end.DispatchStatus, end.StoppedBy, end.StopSeq, end.Generation, end.ReadmittedSeq, end.Cursor, end.Slotted, end.Failing)
	fmt.Printf("RESULT K %s | slots %s | reservations %s | outbox %s | owes=%t retry=%t | custody %s\n", at, h.rv2Row(`select issue, index from slots`), h.rv2Row(`select row_to_json(r)::text from admission_slot_reservations r`),
		h.rv2Row(`select id, kind, issue, status from outbox where status <> 'done' order by id`), h.w.owesIssueReconcile(), h.queue.owesRetry(), h.rv2Row(`select row_to_json(r)::text from task_issue_custody r`))
	for _, line := range strings.Split(strings.TrimSpace(log.take()), "\n") {
		fmt.Printf("RESULT K %s | log %s\n", at, line)
	}
}

func TestRV2Between(t *testing.T) {
	t.Parallel()
	for _, caughtUp := range []bool{false, true} {
		fresh := true
		t.Run(fmt.Sprintf("boot catch-up %t", caughtUp), func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			log := &rv2Log{}
			logger := slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))
			build := func() {
				records := record.NewStore()
				engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, logger, workflowtest.Core)
				h.w.engine, h.engine, h.w.log = engine, engine, logger
				h.w.admission = admit.New(records, engine, 2, "LEGION", logger)
				h.w.handlers = admit.Handlers(records, "LEGION", engine, h.w.admission)
				h.queue.lifecycleHandlers = h.w.handlers
			}
			build()
			for _, step := range []rootStep{parkRoot, todoRoot} {
				h.deliver(h.store(step))
				h.admit()
			}
			name := fmt.Sprintf("caughtUp=%t", caughtUp)
			h.rv2Dump(name+" 0 known", log)
			hints := h.storeAll([]rootStep{parkRoot, todoRoot, editRoot})
			if fresh {
				build()
			}
			h.restart()
			fmt.Printf("RESULT K %s 1 held for the boot catch-up: %q\n", name, h.w.admission.CatchUpHeld())
			if caughtUp {
				if err := h.w.catchUpAwaiting(h.t.Context()); err != nil {
					fmt.Printf("RESULT K %s catch-up: %v\n", name, err)
				}
				fmt.Printf("RESULT K %s 1 held after it: %q\n", name, h.w.admission.CatchUpHeld())
			}
			h.rv2Dump(name+" 1 restarted", log)
			for i, hint := range hints {
				h.deliver(hint)
				h.rv2Dump(fmt.Sprintf("%s 2 event %d", name, i), log)
			}
			for i := range 4 {
				h.list(false)
				h.admit()
				h.rv2Dump(fmt.Sprintf("%s 3 round %d", name, i), log)
			}
		})
	}
}
