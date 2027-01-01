package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const skippedSaid = "a skipped check ran nothing on this head"

func skippedRun(name string, id int64) record.AttemptRun {
	return record.AttemptRun{Name: name, ID: id, Conclusion: record.RunSkipped, GitHubConclusion: "skipped"}
}

func wordedRun(name string, id int64, word string) record.AttemptRun {
	return record.AttemptRun{Name: name, ID: id, GitHubConclusion: word}
}

type settledOutcome struct {
	phase  phase.Phase
	pass   int
	outbox []string
	told   []string
}

func outcomeOf(t *testing.T, pool *pgxpool.Pool) settledOutcome {
	t.Helper()
	outcome := settledOutcome{phase: issuePhase(t, pool), pass: implementerPass(t, pool), told: roleMessageTokens(t, pool)}
	rows, err := pool.Query(t.Context(), "select kind || ' ' || payload::text from outbox where kind <> 'role_message' order by id")
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("scan an outbox row: %v", err)
		}
		outcome.outbox = append(outcome.outbox, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the outbox: %v", err)
	}
	return outcome
}

const laneHold = `github.event.review.state == 'approved' && !github.event.pull_request.draft && contains(github.event.pull_request.labels.*.name, 'large-pr') && (contains(fromJSON('["OWNER","MEMBER","COLLABORATOR"]'), github.event.review.author_association) || github.event.review.user.type == 'Bot') && 'ci-ok' || 'large-pr-lanes (not run)'`

const laneLead = `github.event.review.state == 'approved' && !github.event.pull_request.draft && contains(github.event.pull_request.labels.*.name, 'large-pr') && (contains(fromJSON('["OWNER","MEMBER","COLLABORATOR"]'), github.event.review.author_association) || github.event.review.user.type == 'Bot') && 'lead' || 'large-pr-lanes lead (not run)'`

const laneLabel = `(github.event.action != 'edited' || github.event.changes.base) && (github.event.pull_request.changed_files >= 100 || github.event.pull_request.additions >= 5000 || github.event.pull_request.deletions >= 5000 || contains(github.event.pull_request.labels.*.name, 'large-pr')) && 'label' || 'large-pr-label (not run)'`

func lanesSkipped(id int64) []record.AttemptRun {
	return []record.AttemptRun{skippedRun(laneLead, id), skippedRun("approval", id+1), skippedRun(laneHold, id+2)}
}
