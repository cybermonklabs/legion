package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const copyRefillLine = "workflow: the first boot on this release refilled the copy of Dispatch's issues from the listing"

func TestTheFirstBootRefillsTheCopyFromAListingOnce(t *testing.T) {
	t.Parallel()
	var listing atomic.Pointer[[]map[string]any]
	cfg := workflowConfigOn(t, workflowNATS(t), func(t *testing.T, project string) string {
		return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case servedBootCall(t, w, r, project):
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(*listing.Load()); err != nil {
					t.Errorf("write Dispatch issues: %v", err)
				}
			default:
				t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
			}
		})
	})
	st, dsn := storeWithholding(t, "legion_copy_refill", dispatchValueSequencesMigration)
	cfg.PostgresDSN = dsn
	pool := st.Pool()
	project := cfg.Project
	first, second, third := project+"-1", project+"-2", project+"-3"
	if _, err := pool.Exec(context.Background(), `insert into dispatch_issues (key, project, status, blockers, dispatch_seq, parent)
		values ($1, $3, 'backlog', '{}', 5, $4), ($2, $3, 'backlog', '{}', 3, null), ('OTHER-1', 'OTHER', 'in_progress', '{}', 9, null)`,
		first, second, project, project+"-OLD"); err != nil {
		t.Fatalf("seed the copy as the release before left it: %v", err)
	}
	listing.Store(&[]map[string]any{listedBacklog(first, project+"-NEW", 5), listedBacklog(third, "", 6)})
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}

	logs := &syncBuffer{}
	d := startDaemonLogging(t, cfg, o, jsonLogger(logs))
	want := map[string]copyRow{
		first:     {status: "backlog", parent: project + "-NEW", eligible: new(true), parentSeq: 5, seq: 5},
		third:     {status: "backlog", eligible: new(true), parentSeq: 6, seq: 6},
		"OTHER-1": {status: "in_progress", parentSeq: 9, seq: 9},
	}
	if got := copyRows(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("the copy after the first boot = %+v, want %+v: %s under the listing's parent, %s gone, %s listed, each with the eligibility its listing reported, and OTHER-1 as seeded with none reported since the upgrade",
			got, want, first, second, third)
	}
	marks := refillMarks(t, pool)
	if len(marks) != 2 || marks[project] == "" || marks["OTHER"] != "" {
		t.Fatalf("the refill marks after the first boot = %q, want %s stamped and OTHER marked and not stamped", marks, project)
	}
	stamped := marks[project]
	lines := loggedMessages(t, logs.String(), copyRefillLine)
	if len(lines) != 1 {
		t.Fatalf("the first boot logged %d refill lines, want 1\nlog:\n%s", len(lines), logs.String())
	}
	line := lines[0]
	if line["level"] != "INFO" || line["project"] != project || line["removed"] != float64(2) || line["written"] != float64(2) ||
		!reflect.DeepEqual(line["removedUnlisted"], []any{second}) {
		t.Fatalf("the refill line = %v, want it at INFO naming %s, 2 rows removed, 2 written, and %s removed and not listed", line, project, second)
	}

	d.stop()
	rebindHeldPorts(t, &cfg)
	listing.Store(&[]map[string]any{listedBacklog(third, "", 6)})
	again := &syncBuffer{}
	startDaemonLogging(t, cfg, o, jsonLogger(again))
	if got := copyRows(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("the copy after the second boot = %+v, want %+v: a boot whose mark is stamped removes nothing", got, want)
	}
	marks = refillMarks(t, pool)
	if len(marks) != 2 || marks[project] != stamped || marks["OTHER"] != "" {
		t.Fatalf("the refill marks after the second boot = %q, want %s stamped at the first boot's %s and OTHER not stamped",
			marks, project, stamped)
	}
	if lines := loggedMessages(t, again.String(), copyRefillLine); len(lines) != 0 {
		t.Fatalf("the second boot logged the refill line %v, want none", lines)
	}
}

func TestTheBootFillsTheEligibilityTheUpgradeLeftUnknownWhateverTheListingsAge(t *testing.T) {
	t.Parallel()
	const root = "CAPTURE-7"
	pool := isolatedOutboxPool(t)
	w := bootRuntimeOn(t, pool, func(rw http.ResponseWriter, r *http.Request) {
		if serveFixtureRankOrder(t, rw, r, "CAPTURE", []string{root}) || servedBootCall(t, rw, r, "CAPTURE") {
			return
		}
		var body any
		switch key, ofIssue := strings.CutPrefix(r.URL.Path, "/api/v1/issues/"); {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
			body = []map[string]any{{"key": root, "title": root, "status": "todo", "rank": "A", "labels": []string{"legion"}, "parent": nil,
				"eligible": true, "last_seq": 4, "claim": nil, "resolved_repo": "acme/widgets"}}
		case r.Method == http.MethodGet && ofIssue && strings.HasSuffix(key, "/events"):
			body = []json.RawMessage{}
		default:
			t.Errorf("Dispatch request = %s %s, want none past the boot's listing and order: no event of %s reaches the daemon", r.Method, r.URL.Path, root)
			http.Error(rw, "not served", http.StatusNotFound)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(rw).Encode(body); err != nil {
			t.Errorf("write %s: %v", r.URL.Path, err)
		}
	})
	seedTickIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "CAPTURE",
		Title: root, Tree: root, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "A", HandedOver: true,
		LastDispatchSeq: 5}, withNoDispatchAnswer())
	if _, err := pool.Exec(context.Background(), `insert into dispatch_issues (key, project, dispatch_seq, status, status_seq, labels, labels_seq)
		values ($1, 'CAPTURE', 5, 'todo', 5, '{legion}', 5)`, root); err != nil {
		t.Fatalf("seed the copy of %s as migration 20261225055545 leaves it, its eligibility null and never read: %v", root, err)
	}

	if err := w.reconcile(context.Background()); err != nil {
		t.Fatalf("the boot's reconcile: %v", err)
	}

	if holders := slotHolders(t, pool); !slices.Equal(holders, []string{root}) {
		t.Fatalf("after the boot the slot is held by %v, want %s: the upgrade left its eligibility unknown, which holds it (R48), and the "+
			"boot's listing reports it eligible; a value no reading wrote is filled by any reading, even one older than the record's "+
			"own fence (sequence 4 under 5), so a queued start the upgrade kept is not held until an event of it comes (R20, R53)", holders, root)
	}
}

func listedBacklog(key, parent string, seq int64) map[string]any {
	summary := map[string]any{"key": key, "title": "The copy's " + key, "status": "backlog", "rank": "a0",
		"labels": []string{}, "last_seq": seq, "blocked_by": []string{}, "unmet_blockers": []string{}, "eligible": true}
	if parent != "" {
		summary["parent"] = parent
	}
	return summary
}

type copyRow struct {
	status, parent string
	eligible       *bool
	parentSeq, seq int64
}

func copyRows(t *testing.T, pool *store.Pool) map[string]copyRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select key, status, coalesce(parent, ''), eligible, parent_seq, dispatch_seq
		from dispatch_issues order by key`)
	if err != nil {
		t.Fatalf("read the copy: %v", err)
	}
	defer rows.Close()
	held := map[string]copyRow{}
	for rows.Next() {
		var key string
		var row copyRow
		if err := rows.Scan(&key, &row.status, &row.parent, &row.eligible, &row.parentSeq, &row.seq); err != nil {
			t.Fatalf("scan a row of the copy: %v", err)
		}
		held[key] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the copy: %v", err)
	}
	return held
}

func refillMarks(t *testing.T, pool *store.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select project, coalesce(refilled_at::text, '') from dispatch_issue_refills`)
	if err != nil {
		t.Fatalf("read the refill marks: %v", err)
	}
	defer rows.Close()
	marks := map[string]string{}
	for rows.Next() {
		var project, refilled string
		if err := rows.Scan(&project, &refilled); err != nil {
			t.Fatalf("scan a refill mark: %v", err)
		}
		marks[project] = refilled
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the refill marks: %v", err)
	}
	return marks
}
