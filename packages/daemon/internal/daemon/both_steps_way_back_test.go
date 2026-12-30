package daemon

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrationtest"
)

const approvalStepKeyVersion, keptForgottenVersion = 20261230125723, 20261229143831

func (c *bothApprovals) goesBack(past ...int) string {
	c.t.Helper()
	_, err := c.pool.Exec(c.t.Context(), migrationtest.WaysBackAsOne(c.t, append([]int{approvalStepKeyVersion}, past...)...))
	if err == nil {
		return ""
	}
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.Code != "P0001" {
		c.t.Fatalf("the way back = %v, want it to run or to refuse by its own check", err)
	}
	return refusal.Message
}

func (c *bothApprovals) recorded() []string {
	c.t.Helper()
	rows, err := c.pool.Query(c.t.Context(), `select 'approval ' || kept::text from readmitted_approvals kept
		union all select 'record ' || source || ' ' || event_id from processed_events
		union all select 'outbox ' || id || ' ' || payload::text from outbox
		union all select 'version ' || version from schema_version where version >= 20261229143831
		union all select 'key ' || pg_get_constraintdef(oid) from pg_constraint where conrelid = 'readmitted_approvals'::regclass and contype = 'p'
		order by 1`)
	if err != nil {
		c.t.Fatalf("read what the way back must leave: %v", err)
	}
	state, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		c.t.Fatalf("read what the way back must leave: %v", err)
	}
	return state
}

func (c *bothApprovals) cannotGoBack(when string, named ...string) {
	c.t.Helper()
	c.refusesTheWayBack(nil, when, named)
}

func (c *bothApprovals) refusesTheWayBack(past []int, when string, named []string) {
	c.t.Helper()
	before := c.recorded()
	refusal := c.goesBack(past...)
	if refusal == "" {
		c.t.Fatalf("the way back ran %s, want a refusal", when)
	}
	for _, name := range named {
		if !strings.Contains(refusal, name) {
			c.t.Errorf("the refusal %s, %q, does not name %s", when, refusal, name)
		}
	}
	if after := c.recorded(); !slices.Equal(after, before) {
		c.t.Fatalf("the refused way back %s left %q, want %q", when, after, before)
	}
}

func (c *bothApprovals) passes7Days() {
	c.t.Helper()
	if _, err := c.pool.Exec(c.t.Context(), "update processed_events set processed_at = processed_at - interval '7 days 1 minute'"); err != nil {
		c.t.Fatalf("let 7 days pass: %v", err)
	}
}

func theWayBackReadsWhatTheDaemonRecorded(t *testing.T) {
	t.Run("both approvals are told, and 7 days pass", func(t *testing.T) {
		t.Parallel()
		c := newBothApprovals(t, approvedOlder("INFRA-12", criteriaApproval))
		c.cannotGoBack("while both approvals are stored", "INFRA-12", "criteria", "spec")
		c.names(criteriaApproval)
		criteria := record.OutboxKey(c.row.ID)
		c.reads()
		c.cannotGoBack("once the criteria's approval was told", "INFRA-12", "criteria", "spec", criteria)
		c.names(specApproval)
		spec := record.OutboxKey(c.row.ID)
		c.reads()
		c.cannotGoBack("once both approvals were told", "INFRA-12", criteria, spec)
		c.passes7Days()
		if refusal := c.goesBack(); refusal != "" {
			t.Fatalf("the way back after 7 days = %q, want it to run", refusal)
		}
	})
	t.Run("the criteria's message is told and its row still queued after 7 days", func(t *testing.T) {
		t.Parallel()
		c := newBothApprovals(t, approvedOlder("INFRA-12", criteriaApproval))
		c.names(criteriaApproval)
		criteria := record.OutboxKey(c.row.ID)
		c.tellsAndStops()
		c.passes7Days()
		c.cannotGoBack("while the told message's row is queued", "INFRA-12", "criteria", criteria)
	})
	t.Run("the criteria's message ends unread", func(t *testing.T) {
		t.Parallel()
		c := newBothApprovals(t, approvedOlder("INFRA-12", criteriaApproval))
		c.run(c.connect(), c.handler())
		c.names(criteriaApproval)
		c.sends(notify.Published{}, nil)
		c.ends(listenerwire.ReasonRecipientRefused)
		c.cannotGoBack("once the criteria's approval came back beside the spec's", "INFRA-12", "criteria", "spec")
		c.drained(record.DesignStepSpec, record.DesignStepCriteria)
		c.passes7Days()
		c.refusesTheWayBack([]int{keptForgottenVersion}, "past the release before, once both that the run owed were read", []string{"INFRA-12", "criteria and spec"})
		if refusal := c.goesBack(); refusal != "" {
			t.Fatalf("the way back after both were read = %q, want it to run", refusal)
		}
	})
}
