//go:build cgo

package record

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// baseStateWriter is the one runtime statement that writes pull_requests.base or
// pull_requests.state: PutPullRequest's upsert.
const baseStateWriter = "internal/record Postgres.PutPullRequest"

// putPullRequestCallers are the runtime callers of PutPullRequest: the engine's one write path,
// which asks the merge-state read a moved base or a reopen owes (workflow's putPullRequest), and
// the three that write back a row they read with its base and state unchanged.
var putPullRequestCallers = []string{
	"internal/admit Admission.readmit",
	"internal/workflow Engine.checks",
	"internal/workflow Engine.putPullRequest",
	"internal/workflow recordAskEnd",
}

// resTargets is a list of pg_query_go's ResTarget nodes, as its JSON gives them: a column an
// INSERT names, or a SET of an UPDATE or of an ON CONFLICT DO UPDATE.
type resTargets []struct {
	ResTarget struct {
		Name string `json:"name"`
	} `json:"ResTarget"`
}

// names is each target's column.
func (targets resTargets) names() []string {
	names := make([]string, 0, len(targets))
	for _, target := range targets {
		names = append(names, target.ResTarget.Name)
	}
	return names
}

// writtenColumns is each column of pull_requests that text, one runtime statement, writes: the
// columns of an INSERT into it, of its ON CONFLICT DO UPDATE, and of an UPDATE of it. It parses
// through claimwalk.ParseJSON, which calls libpg_query one call at a time with the walk's calls.
func writtenColumns(text string) ([]string, error) {
	parsed, err := claimwalk.ParseJSON(claimwalk.Unread.ReplaceAllString(text, "0"))
	if err != nil {
		return nil, err
	}
	type relation struct {
		Relname string `json:"relname"`
	}
	var tree struct {
		Stmts []struct {
			Stmt struct {
				InsertStmt *struct {
					Relation         relation   `json:"relation"`
					Cols             resTargets `json:"cols"`
					OnConflictClause *struct {
						TargetList resTargets `json:"targetList"`
					} `json:"onConflictClause"`
				} `json:"InsertStmt"`
				UpdateStmt *struct {
					Relation   relation   `json:"relation"`
					TargetList resTargets `json:"targetList"`
				} `json:"UpdateStmt"`
			} `json:"stmt"`
		} `json:"stmts"`
	}
	if err := json.Unmarshal([]byte(parsed), &tree); err != nil {
		return nil, fmt.Errorf("read the parse tree: %w", err)
	}
	var columns []string
	for _, raw := range tree.Stmts {
		if insert := raw.Stmt.InsertStmt; insert != nil && insert.Relation.Relname == "pull_requests" {
			columns = append(columns, insert.Cols.names()...)
			if update := insert.OnConflictClause; update != nil {
				columns = append(columns, update.TargetList.names()...)
			}
		}
		if update := raw.Stmt.UpdateStmt; update != nil && update.Relation.Relname == "pull_requests" {
			columns = append(columns, update.TargetList.names()...)
		}
	}
	return columns, nil
}

// checkBaseStateWriters walks root's module for every runtime statement of pull_requests and every
// call of PutPullRequest (claimwalk.Walk), and answers its violations: a statement other than
// PutPullRequest's upsert that writes pull_requests.base or pull_requests.state, and a caller of
// PutPullRequest that putPullRequestCallers does not list. A shared fact may read the open pull
// requests on a base across trees (treelock.ProjectReadOfBase) because the one write that moves a
// base or reopens a pull request asks a merge-state read of it (workflow's putPullRequest), so a
// new writer of either column, or a caller that bypasses that path, fails here. It also answers
// whether the walk saw the upsert, for the caller's control.
func checkBaseStateWriters(root string) (violations []string, sawUpsert bool, err error) {
	walked, err := claimwalk.Walk(root, "pull_requests", "PutPullRequest")
	var unread *claimwalk.UnreadUses
	if err != nil && !errors.As(err, &unread) {
		return nil, false, err
	}
	for _, statement := range walked.Statements {
		columns, err := writtenColumns(statement.Text)
		if err != nil {
			return nil, false, fmt.Errorf("parse %s: %w", statement.Key(), err)
		}
		writer := statement.Package + " " + statement.Function
		for _, column := range []string{"base", "state"} {
			if !slices.Contains(columns, column) {
				continue
			}
			if writer == baseStateWriter {
				sawUpsert = true
				continue
			}
			violations = append(violations, fmt.Sprintf("a second writer of pull_requests.%s: %s (%s:%d)", column, writer, statement.File, statement.Line))
		}
	}
	for _, call := range walked.Calls {
		if call.Method != "PutPullRequest" {
			continue
		}
		caller := call.Package + " " + strings.SplitN(call.Function, "$", 2)[0]
		if !slices.Contains(putPullRequestCallers, caller) {
			violations = append(violations, fmt.Sprintf("an unlisted caller of PutPullRequest: %s (%s:%d)", caller, call.File, call.Line))
		}
	}
	slices.Sort(violations)
	return slices.Compact(violations), sawUpsert, nil
}

// The only runtime statement that writes pull_requests.base or pull_requests.state is
// PutPullRequest's upsert, and PutPullRequest is called only from the engine's one write path and
// the three callers that write back a row they read unchanged (checkBaseStateWriters). The
// repository's root answers no violation, and each fixture answers exactly its one: a second
// writer of pull_requests.state (testdata/basestate-update) and a fourth caller
// (testdata/basestate-caller). The control, outside checkBaseStateWriters, is that the root's walk
// saw the upsert, else the walk saw nothing.
func TestOnlyTheOneWritePathMovesAPullRequestsBaseOrState(t *testing.T) {
	t.Parallel()
	root, err := testcheckout.Path("../..")
	if err != nil {
		t.Fatal(err)
	}
	violations, sawUpsert, err := checkBaseStateWriters(root)
	if err != nil {
		t.Fatal(err)
	}
	if !sawUpsert {
		t.Fatalf("the walk saw no writer of pull_requests.base: it lists no %s", baseStateWriter)
	}
	if len(violations) != 0 {
		t.Fatalf("the repository's writers of pull_requests' base and state:\n%s", strings.Join(violations, "\n"))
	}
	for _, fixture := range []struct {
		dir, want string
	}{
		{"basestate-update", "a second writer of pull_requests.state: internal/record Postgres.SetPullRequestState"},
		{"basestate-caller", "an unlisted caller of PutPullRequest: internal/workflow Engine.closeFromRead"},
	} {
		violations, _, err := checkBaseStateWriters(filepath.Join("testdata", fixture.dir))
		if err != nil {
			t.Fatalf("%s: %v", fixture.dir, err)
		}
		if len(violations) != 1 || !strings.HasPrefix(violations[0], fixture.want) {
			t.Fatalf("%s answers %q, want exactly one violation, %q", fixture.dir, violations, fixture.want)
		}
	}
}
