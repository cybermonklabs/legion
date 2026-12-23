//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// c was published a task, and its claim holds no task. Every start the seed writes carries a
// task: an architect's carries a fresh tree's first act, and a worker's its phase's resume task. So
// no step begins with a task of the boot still to arrive, and no window a step watches for
// silence holds one.
func (c *versionNewsClaimant) awaitStartTaken() {
	c.r.t.Helper()
	c.r.await("the task the start of "+string(c.token)+" queued, sent and taken", versionNewsWait, func() (bool, string) {
		prompts := len(c.since(time.Time{}))
		pending := c.r.d.claim(c.token).Pending
		if prompts == 0 || pending != nil {
			held := "no task"
			if pending != nil {
				held = "task " + pending.ID
			}
			return false, fmt.Sprintf("%d tasks, its claim holding %s", prompts, held)
		}
		return true, ""
	})
}

func (r *versionNewsLive) standAtTheirEntries() {
	r.t.Helper()
	for _, name := range slices.Sorted(maps.Keys(r.trees)) {
		tree := r.trees[name]
		var stood []string
		for _, member := range tree.members {
			for _, role := range member.roles {
				stood = append(stood, fmt.Sprintf("the %s of %s at entry %d", role, member.key, r.standingEntry(r.claimant(member, role))))
			}
		}
		r.note("tree %s as the daemon's start path left it, each claim given its entry: %s", name, strings.Join(stood, "; "))
	}
}

func (r *versionNewsLive) standingEntry(c *versionNewsClaimant) int64 {
	r.t.Helper()
	entry, given, err := claimEntries(context.Background(), r.st.Pool(), c.issue, c.role, c.token)
	if err != nil {
		r.fail("read the entries of %s: %v", c.name(), err)
	}
	if refusal := entryRefusal(c.name(), entry, given); refusal != "" {
		r.fail("%s", refusal)
	}
	return entry
}

func claimEntries(ctx context.Context, db *store.Pool, issue string, role claim.Role, token claim.Token) (entry, given int64, err error) {
	var runsHold bool
	if err = db.QueryRow(ctx, `select count(*) = 2 from information_schema.columns
		where table_schema = current_schema() and table_name = 'step_starts' and column_name in ('entry', 'role')`).Scan(&runsHold); err != nil {
		return 0, 0, err
	}
	runs := `0`
	if runsHold {
		runs = `coalesce((select max(entry) from step_starts where issue = $1 and role = $2), 0)`
	}
	err = db.QueryRow(ctx, `select greatest(coalesce((select max(entry) from phases where issue = $1 and role = $2), 0), `+runs+`),
		coalesce((select given_entry from claims where token = $3), 0)`, issue, string(role), string(token)).Scan(&entry, &given)
	return entry, given, err
}

func seededPhase(at phase.Phase, roles []claim.Role) phase.Phase {
	if slices.Contains(roles, claim.RoleArchitect) {
		return phase.Admitted
	}
	return at
}

func entryRefusal(name string, entry, given int64) string {
	if entry >= 1 && given == entry {
		return ""
	}
	return fmt.Sprintf("%s stands at entry %d of its role and was given entry %d, where the daemon's start path leaves each claim it starts "+
		"at an entry of 1 or more, given that entry", name, entry, given)
}

func (r *versionNewsLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	number, err := strconv.ParseInt(randomSuffix(t)[:5], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	var told bool
	if err := r.st.Pool().QueryRow(ctx, "select to_regclass('design_news_told') is not null").Scan(&told); err != nil {
		t.Fatalf("read whether the schema holds the told record: %v", err)
	}
	engine := workflow.New(record.NewStore(), engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	names := slices.Sorted(maps.Keys(r.trees))
	var differences []string
	if err := seedTransact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		differences = nil
		for _, name := range names {
			differs, err := r.seedTree(ctx, tx, engine, r.trees[name], told, &number)
			if err != nil {
				return err
			}
			differences = append(differences, differs...)
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the trees through the daemon's start path: %v", err)
	}
	if len(differences) > 0 {
		r.fail("%s", strings.Join(differences, "; "))
	}
	for _, name := range names {
		tree := r.trees[name]
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, tree.root().key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", tree.root().key, err)
		}
		for _, member := range tree.members {
			for _, role := range claim.Roles {
				writePrompt(t, r.cfg, r.token(member.key, role))
			}
		}
		if told && slices.ContainsFunc(tree.members, func(member *versionNewsIssue) bool { return member.phase != phase.Admitted }) {
			r.note("tree %s: each member in a phase with work took %s, in a row written by hand and the same as the row the daemon's start path writes "+
				"for a holder while its tree's gate stands approved at version 1", name, toldVersions(tree))
		}
	}
	if !told {
		r.note("the schema holds no design_news_told table, so no told record is seeded: this daemon keeps none")
	}
}

func (r *versionNewsLive) seedTree(ctx context.Context, tx pgx.Tx, engine *workflow.Engine, tree *versionNewsTree, told bool, number *int64) ([]string, error) {
	issues := make([]record.Issue, len(tree.members))
	for i, member := range tree.members {
		var listed struct {
			Rank    string `json:"rank"`
			LastSeq int64  `json:"last_seq"`
		}
		r.dispatchAgent(http.MethodGet, "/api/v1/issues/"+member.key, nil, http.StatusOK, &listed)
		issue := record.Issue{
			Key: member.key, Repo: r.repo, DefaultBranch: "main", GitHubRepo: r.repo, Tree: tree.root().key, Project: r.cfg.Project,
			Title: "Approved version news " + tree.name, Phase: member.phase, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: listed.Rank, LastDispatchSeq: listed.LastSeq,
		}
		if member.parent != "" {
			parent := member.parent
			issue.Parent = &parent
		}
		issues[i] = issue
		if _, err := seedIssueAt(ctx, tx, r.records, issue, seededPhase(member.phase, member.roles)); err != nil {
			return nil, err
		}
		if member.phase != phase.Admitted {
			*number++
			member.pr = int(*number)
			if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
				State: record.PullRequestOpen, Issue: member.key, Repo: r.repo, Number: member.pr, Branch: "legion/" + member.key,
				HeadSHA: versionNewsHead(member.key), Base: "main", Failing: []string{},
			}); err != nil {
				return nil, err
			}
		}
		if err := r.admit(ctx, tx, member.key); err != nil {
			return nil, err
		}
	}
	root := issues[0]
	var differences []string
	for i, member := range tree.members {
		if told && member.phase != phase.Admitted {
			differs, err := r.seedHolderRow(ctx, tx, engine, tree, root, issues[i])
			if err != nil {
				return nil, err
			}
			if differs != "" {
				differences = append(differences, differs)
			}
		}
		if err := startRoles(ctx, tx, r.records, engine, issues[i], member.roles); err != nil {
			return nil, fmt.Errorf("tree %s: %w", tree.name, err)
		}
	}
	return differences, nil
}

func startRoles(ctx context.Context, tx pgx.Tx, records record.Store, engine *workflow.Engine, issue record.Issue, roles []claim.Role) error {
	ctx = engine.OpenFact(ctx)
	for _, role := range roles {
		switch {
		case role == claim.RoleArchitect:
			admitted := issue
			admitted.Phase = phase.Admitted
			if _, err := seedIssueAt(ctx, tx, records, admitted, phase.Admitted); err != nil {
				return err
			}
			if claim.IsTreeRoot(issue.Key, issue.Tree) {
				if err := engine.StartArchitect(ctx, tx, admitted); err != nil {
					return fmt.Errorf("start the architect of %s: %w", issue.Key, err)
				}
			} else if err := engine.StartFirstPhase(ctx, tx, admitted, nil); err != nil {
				return fmt.Errorf("start the first phase of %s, which starts its own architect: %w", issue.Key, err)
			}
			if _, err := seedIssueAt(ctx, tx, records, issue, issue.Phase); err != nil {
				return err
			}
			if err := recordTaskAt(ctx, tx, records, issue); err != nil {
				return err
			}
		case role == seedLineRole(issue.Phase):
			s, err := engine.PromotedScope(ctx, tx, issue, role)
			if err != nil {
				return fmt.Errorf("read the scope the %s of %s starts on: %w", role, issue.Key, err)
			}
			if _, err := engine.StartPromotedWorker(ctx, tx, s, role, false, nil); err != nil {
				return fmt.Errorf("start the %s of %s: %w", role, issue.Key, err)
			}
		default:
			return fmt.Errorf("the fixture names the %s of %s in %s, which the daemon's start path does not start: it starts a root's "+
				"architect, a child's own architect and a member's phase worker", role, issue.Key, issue.Phase)
		}
	}
	return engine.SettleFact(ctx, tx)
}

func toldVersions(tree *versionNewsTree) string {
	versions := map[string]int{}
	for _, step := range tree.steps() {
		versions[string(step)] = 1
	}
	encoded, err := json.Marshal(versions)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

type versionNewsTold struct {
	versions    string
	openingOwed bool
	openingSeq  int64
}

func heldTold(ctx context.Context, tx pgx.Tx, issue, audience string) (versionNewsTold, error) {
	var told versionNewsTold
	err := tx.QueryRow(ctx, `select versions::text, opening_owed, opening_seq from design_news_told where issue = $1 and audience = $2`,
		issue, audience).Scan(&told.versions, &told.openingOwed, &told.openingSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return versionNewsTold{versions: "no row"}, nil
	}
	if err != nil {
		return versionNewsTold{}, fmt.Errorf("read the %s row of %s: %w", audience, issue, err)
	}
	return told, nil
}

func toldInSavepoint(ctx context.Context, tx pgx.Tx, what string, read func(pgx.Tx) (versionNewsTold, error)) (versionNewsTold, error) {
	probe, err := tx.Begin(ctx)
	if err != nil {
		return versionNewsTold{}, fmt.Errorf("open the savepoint %s is read in: %w", what, err)
	}
	told, err := read(probe)
	if rollback := probe.Rollback(ctx); rollback != nil && err == nil {
		err = fmt.Errorf("roll back the savepoint %s was read in: %w", what, rollback)
	}
	return told, err
}

func (seeded versionNewsTold) differences(path versionNewsTold) []string {
	var differs []string
	if seeded.versions != path.versions {
		differs = append(differs, fmt.Sprintf("versions %s as seeded and %s from the start path", seeded.versions, path.versions))
	}
	if seeded.openingOwed != path.openingOwed {
		differs = append(differs, fmt.Sprintf("opening_owed %t as seeded and %t from the start path", seeded.openingOwed, path.openingOwed))
	}
	if seeded.openingSeq != path.openingSeq {
		differs = append(differs, fmt.Sprintf("opening_seq %d as seeded and %d from the start path", seeded.openingSeq, path.openingSeq))
	}
	return differs
}

func seedToldRow(ctx context.Context, tx pgx.Tx, issue, audience, versions, what string, path versionNewsTold) ([]string, error) {
	if _, err := tx.Exec(ctx, `insert into design_news_told (issue, audience, versions, opening_owed, told_at)
		values ($1, $2, $3::jsonb, false, now())`, issue, audience, versions); err != nil {
		return nil, fmt.Errorf("seed %s: %w", what, err)
	}
	seeded, err := heldTold(ctx, tx, issue, audience)
	if err != nil {
		return nil, err
	}
	return seeded.differences(path), nil
}

func (r *versionNewsLive) seedHolderRow(ctx context.Context, tx pgx.Tx, engine *workflow.Engine, tree *versionNewsTree, root, member record.Issue) (string, error) {
	path, err := r.toldByStartPath(ctx, tx, engine, tree, root, member)
	if err != nil {
		return "", err
	}
	differs, err := seedToldRow(ctx, tx, member.Key, "holder", toldVersions(tree), "the holder row of "+member.Key, path)
	if err != nil {
		return "", err
	}
	if len(differs) == 0 {
		return "", nil
	}
	return fmt.Sprintf("tree %s, the holder row of %s: %s, where the start path writes the row for a holder while its tree's gate stands "+
		"approved at version 1", tree.name, member.Key, strings.Join(differs, ", ")), nil
}

func (r *versionNewsLive) toldByStartPath(ctx context.Context, tx pgx.Tx, engine *workflow.Engine, tree *versionNewsTree, root, member record.Issue) (versionNewsTold, error) {
	return toldInSavepoint(ctx, tx, "the start path's holder row of "+member.Key, func(probe pgx.Tx) (versionNewsTold, error) {
		approved := 1
		for _, step := range tree.steps() {
			artifact := tree.spec
			if step == record.DesignStepCriteria {
				artifact = tree.verification
			}
			if err := r.records.PutGate(ctx, probe, record.DesignGate{Issue: root.Key, Step: step, ArtifactID: artifact, LatestVersion: 1,
				ApprovedVersion: &approved}); err != nil {
				return versionNewsTold{}, err
			}
		}
		planning := member
		planning.Phase = phase.Planning
		if _, err := seedIssueAt(ctx, probe, r.records, planning, phase.Planning); err != nil {
			return versionNewsTold{}, fmt.Errorf("stand %s at planning for the planner's start: %w", member.Key, err)
		}
		fact := engine.OpenFact(ctx)
		s, err := engine.PromotedScope(fact, probe, planning, claim.RolePlanner)
		if err != nil {
			return versionNewsTold{}, fmt.Errorf("read the scope the planner of %s starts on: %w", member.Key, err)
		}
		if _, err := engine.StartPromotedWorker(fact, probe, s, claim.RolePlanner, false, nil); err != nil {
			return versionNewsTold{}, fmt.Errorf("raise the planner's entry on %s: %w", member.Key, err)
		}
		if err := engine.SettleFact(fact, probe); err != nil {
			return versionNewsTold{}, fmt.Errorf("settle the fact that raised the planner's entry on %s: %w", member.Key, err)
		}
		return heldTold(ctx, probe, member.Key, "holder")
	})
}

func versionNewsHead(key string) string { return versionNewsCommit("the head of " + key) }

func versionNewsBase(key string) string { return versionNewsCommit("the base tip of " + key) }

func versionNewsCommit(of string) string {
	sum := sha256.Sum256([]byte(of))
	return hex.EncodeToString(sum[:20])
}

func reviewerLaunchedFrom(p phase.Phase) bool {
	return p == phase.Testing || p == phase.Reviewing
}

func (r *versionNewsLive) dispatchAs(login, method, path string, body, into any) {
	r.t.Helper()
	r.dispatchCall(method, path, body, 0, into, dispatchUser(login))
}

func (r *versionNewsLive) dispatchAgent(method, path string, body any, want int, into any) {
	r.t.Helper()
	r.dispatchCall(method, path, body, want, into, bearing(r.dispatch.token))
}

func (r *versionNewsLive) dispatchCall(method, path string, body any, want int, into any, identify func(*http.Request)) {
	r.t.Helper()
	status, answer, err := dispatchExchange(r.client, r.dispatch.base, method, path, body, identify)
	if err != nil {
		r.fail("%s", err)
	}
	if refused := dispatchRefused(method, path, want, status, answer); refused != "" {
		r.fail("%s", refused)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			r.fail("decode Dispatch's answer to %s %s (%s): %v", method, path, answer, err)
		}
	}
}

func dispatchExchange(client *http.Client, base, method, path string, body any, identify func(*http.Request)) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	identify(request)
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("Dispatch %s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("read Dispatch's answer to %s %s: %w", method, path, err)
	}
	return response.StatusCode, answer, nil
}

func dispatchUser(login string) func(*http.Request) {
	return func(request *http.Request) { request.Header.Set("X-Dispatch-User", login) }
}

func dispatchRefused(method, path string, want, status int, answer []byte) string {
	if (want != 0 && status == want) || (want == 0 && status/100 == 2) {
		return ""
	}
	return fmt.Sprintf("Dispatch %s %s = %d %s", method, path, status, answer)
}
