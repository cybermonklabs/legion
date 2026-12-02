package store

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// roleMessageBeforeCIKeys is record.RoleMessage as the release before the keys of a CI message
// has it (#6589's head, 500fd7dd4bdd): its role, its body and a conflict notice's delivery. This
// test reads the delivery as raw JSON, since no row it queues carries one.
type roleMessageBeforeCIKeys struct {
	Role     string          `json:"role"`
	Body     string          `json:"body"`
	Conflict json.RawMessage `json:"conflict,omitempty"`
}

// decodeRoleMessageBeforeCIKeys reads payload as that release's outbox reads a role message
// (record's decodeOutboxJSON): strictly, refusing a member the type does not have
// (DisallowUnknownFields) and trailing JSON.
func decodeRoleMessageBeforeCIKeys(payload string) (roleMessageBeforeCIKeys, error) {
	var message roleMessageBeforeCIKeys
	decoder := json.NewDecoder(bytes.NewReader([]byte(payload)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&message); err != nil {
		return message, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return message, err
	}
	return message, nil
}

// A CI message is a role message that carries, beside its role and its body, the keys
// pull_request, head, check, ci_case, checks and statuses (record.RoleMessage): a settlement's
// message the four of a settlement, the implementer's message of a failed CI job the four of
// that job. A release before these keys decodes a role message strictly and fails at every
// attempt a queued row that carries one. The way back of 20261130205630_fix_beside_steps, which
// a rollback to a release before it runs, the last paragraph of its header (migrations.WayBack),
// run for LEGION as an operator runs it through psql, takes the six keys off each queued role
// message of LEGION: the release before then decodes each, with the role and the body it was
// queued with. A role message of OTHER, whose daemon does not roll back with this run of the
// block, keeps its keys. The control is a kept subtest: the same block without its strip leaves
// role messages the release before refuses, so the decode can see the rows the strip is for.
func TestTheFixBesideStepsWayBackLeavesRoleMessagesTheReleaseBeforeDecodes(t *testing.T) {
	t.Parallel()
	const (
		settlement = `{"role": "legion.sjawhar-legion.LEGION-208.architect", "body": "Pull request #42: CI settled at the head.",` +
			` "pull_request": 42, "head": "1111111111111111111111111111111111111111", "checks": ["build=success", "unit=failure"],` +
			` "statuses": ["ci/lint=success"]}`
		failedJob = `{"role": "legion.sjawhar-legion.LEGION-208.implementer", "body": "Pull request #42: check \"k3\" fails.",` +
			` "pull_request": 42, "head": "1111111111111111111111111111111111111111", "check": "k3", "ci_case": "failure"}`
		plain = `{"role": "legion.sjawhar-legion.LEGION-208.reviewer", "body": "A message of no CI."}`
		other = `{"role": "legion.sjawhar-other.OTHER-301.implementer", "body": "Pull request #7: check \"k3\" fails.",` +
			` "pull_request": 7, "head": "2222222222222222222222222222222222222222", "check": "k3", "ci_case": "failure"}`
	)
	block := wayBackOf(t, migrations.FixBesideSteps, "the release that starts a fix beside the other steps")
	const strip = "'pull_request' - 'head' - 'check' - 'ci_case' - 'checks' - 'statuses'"
	// queuedAndRolledBack is a store migrated to this release with the four role messages queued,
	// after way, the block, ran for LEGION; it answers each queued role message of issue, in order.
	queuedAndRolledBack := func(t *testing.T, way string) func(issue string) []string {
		t.Helper()
		ctx := context.Background()
		store := emptyStore(t)
		if _, err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		for _, row := range []struct{ issue, payload string }{{"LEGION-208", settlement}, {"LEGION-208", failedJob}, {"LEGION-208", plain}, {"OTHER-301", other}} {
			if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('role_message', $1, $2::jsonb, 0, now(), '')`, row.issue, row.payload); err != nil {
				t.Fatalf("queue the role message %s: %v", row.payload, err)
			}
		}
		if _, err := store.Pool().Exec(ctx, strings.ReplaceAll(way, "<PROJECT>", "LEGION"), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run the way back for LEGION: %v", err)
		}
		return func(issue string) []string {
			t.Helper()
			return rowsAsText(t, store, `select payload::text from outbox where kind = 'role_message' and issue = '`+issue+`' order by id`)
		}
	}

	t.Run("the way back leaves role messages the release before decodes", func(t *testing.T) {
		if !strings.Contains(block, strip) {
			t.Fatalf("the way back holds no strip of %s off the queued role messages:\n%s", strip, block)
		}
		queued := queuedAndRolledBack(t, block)
		kept := queued("LEGION-208")
		want := []roleMessageBeforeCIKeys{
			{Role: "legion.sjawhar-legion.LEGION-208.architect", Body: "Pull request #42: CI settled at the head."},
			{Role: "legion.sjawhar-legion.LEGION-208.implementer", Body: `Pull request #42: check "k3" fails.`},
			{Role: "legion.sjawhar-legion.LEGION-208.reviewer", Body: "A message of no CI."},
		}
		if len(kept) != len(want) {
			t.Fatalf("the role messages of LEGION-208 after the way back = %v, want %d", kept, len(want))
		}
		for i, payload := range kept {
			message, err := decodeRoleMessageBeforeCIKeys(payload)
			if err != nil {
				t.Errorf("the release before refuses the role message %s left by the way back: %v", payload, err)
				continue
			}
			if message.Role != want[i].Role || message.Body != want[i].Body || message.Conflict != nil {
				t.Errorf("the role message %d after the way back reads %+v, want %+v", i+1, message, want[i])
			}
		}
		left := queued("OTHER-301")
		if len(left) != 1 || !strings.Contains(left[0], `"ci_case": "failure"`) {
			t.Errorf("OTHER-301's role messages after LEGION's way back = %v, want its one message with its keys", left)
		}
	})

	t.Run("control: without its strip the way back leaves role messages the release before refuses", func(t *testing.T) {
		var lines []string
		for line := range strings.SplitSeq(block, "\n") {
			if !strings.Contains(line, strip) {
				lines = append(lines, line)
			}
		}
		if len(lines) == len(strings.Split(block, "\n")) {
			t.Fatalf("the way back holds no line of the strip %s to take out:\n%s", strip, block)
		}
		refused := 0
		for _, payload := range queuedAndRolledBack(t, strings.Join(lines, "\n"))("LEGION-208") {
			if _, err := decodeRoleMessageBeforeCIKeys(payload); err != nil {
				refused++
			}
		}
		if refused != 2 {
			t.Errorf("role messages of LEGION-208 the release before refuses after the way back without its strip = %d, want the 2 CI messages", refused)
		}
	})
}
