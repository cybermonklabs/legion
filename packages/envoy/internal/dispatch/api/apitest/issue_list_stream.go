//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func SplitCursorDeclare(sql string) (query string, ok bool) {
	declared, ok := strings.CutPrefix(sql, "declare ")
	if !ok {
		return "", false
	}
	_, query, ok = strings.Cut(declared, " cursor for ")
	return query, ok
}

func ServeWith(t *testing.T, handler http.Handler, logged *LogBuffer, w http.ResponseWriter, req *http.Request) (line string, panicked any) {
	t.Helper()
	mark := logged.Len()
	func() {
		defer func() { panicked = recover() }()
		handler.ServeHTTP(w, req)
	}()
	lines := accesslogtest.Lines(logged.String()[mark:])
	if len(lines) != 1 {
		t.Fatalf("request wrote %d access-log lines, want 1:\n%s", len(lines), logged.String()[mark:])
	}
	return lines[0], panicked
}

const issueListLargeScaleEnv = "DISPATCH_ISSUE_LIST_LARGE_SCALE"

func IssueListScales() ([2]int, error) {
	scales := [2]int{7558, 75580}
	raw := os.Getenv(issueListLargeScaleEnv)
	if raw == "" {
		return scales, nil
	}
	large, err := strconv.Atoi(raw)
	if err != nil || large <= scales[0] {
		return scales, fmt.Errorf("%s=%q is not a count of issues above the small scale's %d", issueListLargeScaleEnv, raw, scales[0])
	}
	scales[1] = large
	return scales, nil
}

var ScaleCorpora = struct {
	sync.Mutex
	ByIssues map[int]issuelistseed.Corpus
}{ByIssues: map[int]issuelistseed.Corpus{}}

func ScaleCorpus(n int) storetest.From {
	profile := issuelistseed.Scale(n)
	return storetest.From{Key: fmt.Sprintf("issuelistseed.Scale(%d)", n), Migrate: func(databaseURL string) error {
		ctx := context.Background()
		template, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the template of %s: %w", profile, err)
		}
		defer template.Pool.Close()
		if err := template.Migrate(ctx); err != nil {
			return fmt.Errorf("migrate the template of %s: %w", profile, err)
		}
		if _, err := template.Pool.Exec(ctx, facts.HandWrittenRows); err != nil {
			return fmt.Errorf("give the hand-written rows of %s their facts: %w", profile, err)
		}
		corpus, err := issuelistseed.Seed(ctx, template.Pool, profile)
		if err != nil {
			return err
		}
		if err := storetest.WithoutStatementTimeout(ctx, template.Pool, func(tx pgx.Tx) error { return advanceEveryIssue(ctx, tx, corpus) }); err != nil {
			return fmt.Errorf("advance %s with every issue of %s: %w", ScaleEveryPriority, profile, err)
		}
		if _, err := template.Pool.Exec(ctx, "vacuum (analyze)"); err != nil {
			return fmt.Errorf("vacuum and analyze the template of %s: %w", profile, err)
		}
		ScaleCorpora.Lock()
		defer ScaleCorpora.Unlock()
		ScaleCorpora.ByIssues[n] = corpus
		return nil
	}}
}

const ScaleEveryPriority = "scale-every"

func advanceEveryIssue(ctx context.Context, tx pgx.Tx, corpus issuelistseed.Corpus) error {
	if _, err := tx.Exec(ctx, `
		insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select kind, $1, supertag, visibility, state, attributes, made_at, made_by, source_event
		from priority_nodes where kind = 'priority' and id = $2`, ScaleEveryPriority, corpus.Priorities[0].ID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		insert into priority_members (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed,
		                              last_seq, last_event_at, last_event_at_seq, rank, created_at)
		select $1, key, false, true, project_key, status, closed_at, claimed_by is not null,
		       last_seq, last_event_at, last_event_at_seq, rank, created_at
		from issues`, ScaleEveryPriority)
	return err
}

func PlanSpills(t *testing.T, plan json.RawMessage) (float64, int) {
	t.Helper()
	type node struct {
		TempWrittenBlocks float64 `json:"Temp Written Blocks"`
		SortSpaceType     string  `json:"Sort Space Type"`
		Plans             []node  `json:"Plans"`
	}
	var root node
	if err := json.Unmarshal(plan, &root); err != nil {
		t.Fatalf("decode the plan: %v", err)
	}
	diskSorts := 0
	var walk func(node)
	walk = func(n node) {
		if n.SortSpaceType == "Disk" {
			diskSorts++
		}
		for _, child := range n.Plans {
			walk(child)
		}
	}
	walk(root)
	return root.TempWrittenBlocks, diskSorts
}
