package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func toldBody(settled string) string {
	return toldMarker + settled
}

const toldMarker = "\x00the CI message of: "

func saysTheSettlement(t *testing.T, body, settled string) string {
	t.Helper()
	pairs := func(list string) (names, words []string, after string) {
		for {
			quoted, err := strconv.QuotedPrefix(list)
			if err != nil {
				return names, words, list
			}
			name, _ := strconv.Unquote(quoted)
			rest := strings.TrimPrefix(list[len(quoted):], " ")
			end := strings.IndexAny(rest, ",;")
			if end < 0 {
				end = len(rest)
			}
			names, words = append(names, name), append(words, rest[:end])
			list = strings.TrimPrefix(rest[end:], ", ")
			if !strings.HasPrefix(rest[end:], ", ") {
				return names, words, rest[end:]
			}
		}
	}
	rest := strings.TrimPrefix(settled, "CI settled at ")
	head := rest[:strings.IndexAny(rest+":", ": ")]
	rest = strings.TrimPrefix(strings.TrimPrefix(rest[len(head):], ": "), " reporting no check")
	names, words, rest := pairs(rest)
	wantChecks := make(map[string]string, len(names))
	for i, name := range names {
		wantChecks[name] = words[i]
	}
	var wantStatuses []listedStatus
	if list, found := strings.CutPrefix(rest, "; commit statuses: "); found {
		contexts, states, _ := pairs(list)
		for i, context := range contexts {
			wantStatuses = append(wantStatuses, listedStatus{context: context, state: states[i]})
		}
	}
	switch {
	case !strings.HasPrefix(body, "Pull request sjawhar/legion#42: "):
		return "it is not of pull request 42"
	case !strings.Contains(body, " "+head+listedChecksLead) && !strings.Contains(body, " "+head+listedNoChecks):
		return "it does not name the head " + head + " before its list"
	case strings.Contains(body, skippedRanNothing) != strings.Contains(settled, skippedRanNothing):
		return "it does not say what a skipped check is as the line does"
	case !strings.HasSuffix(body, ciMessageEnd):
		return "it does not end with the message's last sentence"
	}
	checks, checksLeft, statuses, statusesLeft := readListed(t, body)
	gotChecks := make(map[string]string, len(checks))
	for _, check := range checks {
		gotChecks[check.name] = check.word
	}
	if !maps.Equal(gotChecks, wantChecks) || checksLeft != 0 {
		return fmt.Sprintf("it lists the checks %v, %d left out, where the line names %v", gotChecks, checksLeft, wantChecks)
	}
	if !slices.Equal(statuses, wantStatuses) || statusesLeft != 0 {
		return fmt.Sprintf("it lists the statuses %v, %d left out, where the line names %v", statuses, statusesLeft, wantStatuses)
	}
	return ""
}

func roleToken(t *testing.T, role claim.Role) string {
	t.Helper()
	token, err := claim.NewToken("legion", "LEGION-208", role)
	if err != nil {
		t.Fatalf("role token of %s: %v", role, err)
	}
	return string(token)
}

func roleMessagesOf(t *testing.T, pool *pgxpool.Pool, issue string) []record.RoleMessage {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload->>'role', payload->>'body' from outbox where kind = 'role_message' and issue = $1 order by id", issue)
	if err != nil {
		t.Fatalf("read the role messages: %v", err)
	}
	defer rows.Close()
	var got []record.RoleMessage
	for rows.Next() {
		var message record.RoleMessage
		if err := rows.Scan(&message.Role, &message.Body); err != nil {
			t.Fatalf("scan a role message: %v", err)
		}
		got = append(got, message)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the role messages: %v", err)
	}
	return got
}

func assertRoleMessages(t *testing.T, pool *pgxpool.Pool, issue string, want []record.RoleMessage) {
	t.Helper()
	got := roleMessagesOf(t, pool, issue)
	if len(got) != len(want) {
		t.Fatalf("%d role messages %+v, want %d %+v", len(got), got, len(want), want)
	}
	for i, message := range got {
		settled, isCI := strings.CutPrefix(want[i].Body, toldMarker)
		if !isCI && message != want[i] {
			t.Fatalf("role message %d is %+v, want %+v", i+1, message, want[i])
		}
		if isCI && message.Role != want[i].Role {
			t.Fatalf("role message %d goes to %s, want %s", i+1, message.Role, want[i].Role)
		}
		if isCI {
			if why := saysTheSettlement(t, message.Body, settled); why != "" {
				t.Fatalf("role message %d, %q, does not say %q: %s", i+1, message.Body, settled, why)
			}
		}
	}
}

func checksRedNotice(t *testing.T, pool *pgxpool.Pool) (reason string, stays phase.Phase) {
	t.Helper()
	var named string
	if err := pool.QueryRow(context.Background(), "select payload->>'reason', coalesce(payload->>'phase', '') from outbox where kind = 'notice' and payload->>'kind' = 'checks-red'").Scan(&reason, &named); err != nil {
		t.Fatalf("read the architect's checks-red notice: %v", err)
	}
	return reason, phase.Phase(named)
}

func applyRefusingNothing(t *testing.T, pool *pgxpool.Pool, engine *Engine, facts ...intake.Fact) {
	t.Helper()
	apply := applyFacts(t, pool, engine)
	for _, fact := range facts {
		if result := apply(t.Name()+randomSuffix(t), fact); result.Refusal != nil {
			t.Fatalf("apply %T = %+v", fact, result.Refusal)
		}
	}
}

func startTask(t *testing.T, pool *pgxpool.Pool, role claim.Role) string {
	t.Helper()
	var task string
	if err := pool.QueryRow(context.Background(), `select coalesce(max(payload->>'task'), '') from outbox
		where kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $1`, string(role)).Scan(&task); err != nil {
		t.Fatalf("read the %s's start: %v", role, err)
	}
	return task
}

func implementerPass(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	return returnCountsOf(t, pool, "LEGION-208").Pass
}

func returnCountsOf(t *testing.T, pool *pgxpool.Pool, key string) record.ReturnCounts {
	t.Helper()
	var counts record.ReturnCounts
	seedRecord(t, pool, func(tx pgx.Tx) error {
		generation, task, err := countedTask(t.Context(), tx, key)
		if err != nil {
			return err
		}
		counts, err = record.NewStore().ReturnCounts(t.Context(), tx, key, generation, task)
		return err
	})
	return counts
}

func seedReturnCounts(t *testing.T, pool *pgxpool.Pool, key string, counts record.ReturnCounts) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		generation, task, err := countedTask(t.Context(), tx, key)
		if err != nil {
			return err
		}
		return record.NewStore().PutReturnCounts(t.Context(), tx, key, generation, task, counts)
	})
}

func countedTask(ctx context.Context, tx pgx.Tx, key string) (uint64, string, error) {
	records := record.NewStore()
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return 0, "", fmt.Errorf("read %s for its counts of returns: %v", key, err)
	}
	stored, err := records.Plan(ctx, tx, key, issue.Generation)
	if err != nil || stored == nil {
		return issue.Generation, defaultTask, err
	}
	if len(stored.Tasks) != 1 {
		return 0, "", fmt.Errorf("%s's plan holds %d tasks, want one to count the returns of", key, len(stored.Tasks))
	}
	return issue.Generation, stored.Tasks[0].Task, nil
}

func recordedPR(t *testing.T, pool *pgxpool.Pool, issue string) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		pr, err = record.NewStore().PullRequestOnBranch(t.Context(), tx, issue, claim.IssueBranch(issue))
		return err
	})
	if pr == nil {
		t.Fatalf("%s has no pull request recorded", issue)
	}
	return *pr
}
