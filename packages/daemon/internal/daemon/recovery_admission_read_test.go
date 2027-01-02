package daemon

import (
	"context"
	"log/slog"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

func TestRepositoryRecoveryRetriesOnlyTheUnconfirmedRootAdmissionRead(t *testing.T) {
	t.Parallel()
	const skewed, eligible = "LEGION-81000", "LEGION-82000"
	w, client, _, _, _ := bootingRepositoryRig(t, &installations{})
	var logs testlog.Buffer
	w.log = slog.New(slog.NewTextHandler(&logs, nil))
	w.taskIssues = &taskIssueQueue{work: w}
	w.recovering = map[string]bool{"zeta/tools": true, "acme/widgets": true}
	client.show(issue(skewed, "zeta/tools", "todo", true, "", 1),
		issue(eligible, "acme/widgets", "todo", true, "", 1))
	w.dispatch = &recoveryAdmissionSnapshots{repositoryDispatch: client, advanced: skewed}

	ctx := t.Context()
	w.recoverRepositories(ctx)
	if row := recordedIssue(t, w, eligible); row == nil || row.LastDispatchSeq != 1 {
		t.Fatalf("repository recovery left eligible root %s at %+v, want it recorded at revision 1\n%s", eligible, row, logs.String())
	}
	if pending := w.recoveringReasons(); len(pending) != 0 {
		t.Errorf("repository recovery left %v, want both repositories settled", pending)
	}
	if row := recordedIssue(t, w, skewed); row != nil {
		t.Fatalf("repository recovery admitted %s from the skewed read: %+v", skewed, row)
	}
	if mirror := copied(t, w.pool, skewed); mirror.status != "todo" || mirror.statusSeq != 1 {
		t.Errorf("repository recovery published status %q at %d for %s, want listed todo at 1", mirror.status, mirror.statusSeq, skewed)
	}

	client.show(issue(skewed, "zeta/tools", "todo", true, "", 2))
	w.taskIssues.retry(ctx)
	if owed := w.issueReconcileOwed; owed.all || len(owed.issues) != 1 || !owed.issues[skewed] {
		t.Fatalf("admission retry queued %+v, want only %s", owed, skewed)
	}
	w.reconcileOwed(ctx)
	if row := recordedIssue(t, w, skewed); row == nil || row.LastDispatchSeq != 2 {
		t.Errorf("issue retry left %s at %+v, want it recorded at revision 2\n%s", skewed, row, logs.String())
	}
	if got := client.listingCount(); got != 1 {
		t.Errorf("recovery and retry read %d project listings, want one recovery listing", got)
	}
}

type recoveryAdmissionSnapshots struct {
	*repositoryDispatch
	advanced string
}

func (d *recoveryAdmissionSnapshots) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	row, err := d.IssueRow(ctx, key)
	if err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	revision := row.LastSeq
	if key == d.advanced {
		revision = 2
	}
	return dispatch.WorkflowSnapshot{
		Issue: key, Project: "LEGION", Revision: revision, Status: row.Status, Open: true, Labeled: row.HandedOver,
	}, nil
}
