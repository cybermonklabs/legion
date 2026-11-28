//go:build e2e

package daemon

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// planTreeReadRetryBound lets Dispatch's version pass record a new plan query version.
// Only QUERY_VERSION_NOT_RECORDED permits another give.
const planTreeReadRetryBound = 30 * time.Second

// TestPlanTreeReadLive proves that register_plan takes a converted issue's plan.md from its tree
// and another issue's legion-plan.md from its document version, with the same task and text.
// The owner uses the real Dispatch CLI. The whole daemon and the real Dispatch server use
// separate PostgreSQL databases. The rig stands in for GitHub, its Apps' tokens, the Envoy
// listener and the role panes. Both issues stay admitted, with their gates closed.
//
// The scratch Dispatch does not need createStaged. At 1f46e50f, pmdoc/schema/blocks.json is
// version 9 and plan_task.parent has creatable_since 9. The single server already creates it.
func TestPlanTreeReadLive(t *testing.T) {
	l := newOwnerStepsLive(t, "scripts/e2e/plan-tree-read.sh", 2)
	first, second := l.issues[0].key, l.issues[1].key
	l.note("Dispatch %s, project %s, issues %s and %s", l.dispatch.base, l.cfg.Project, first, second)
	const version = 1 // Both files are new documents.
	const treeSlug = "plan-md"
	const documentSlug = "legion-plan-md"
	treeRef := dispatch.DocumentRef(first, false, treeSlug)
	var queryID, treeID, treeText string
	l.check("issue-converted", func() {
		path := "/api/v1/issues/" + first + "/tree?view=plan"
		var tree struct {
			Converted bool `json:"converted"`
		}
		if err := l.personRead(path, &tree); err != nil {
			t.Fatal(err)
		}
		l.note("GET %s: converted: %t", path, tree.Converted)
		if !tree.Converted {
			t.Fatalf("%s was not born converted", first)
		}
		// Dispatch does not create an empty plan query at issue creation. The upload creates it.
		l.writePlanTreeFixture("plan.md", treeRef)
		queryID = l.planTreeQueryID()
	})
	l.check("plan-written", func() {
		treeID = l.planTreeDocumentID(treeSlug)
		if queryID != treeID {
			t.Fatalf("%s's plan query names artifact %s, want %s (%s)", first, queryID, treeID, treeRef)
		}
		l.note("%s is artifact %s, the artifact named by the plan query", treeRef, treeID)
	})
	l.check("tree-read", func() {
		generation := l.givePlanTreeFixture(treeRef, treeID, version, "tree")
		client := dispatch.New(l.dispatch.base, dispatch.BearerTransport(l.dispatch.token, nil))
		read, err := client.PlanDocument(t.Context(), treeID, version)
		if err != nil {
			t.Fatalf("read %s version %d as a document: %v", treeRef, version, err)
		}
		var a, child dispatch.DocumentBlock
		for _, block := range read.Blocks {
			switch block.ID {
			case "a":
				a = block
			case "a1":
				child = block
			}
		}
		if read.IssueKey != first || len(read.Blocks) != 2 || a.Type != "plan_task" || a.Text == "" ||
			a.Attributes["steps"] != strings.Join(ownerStepsPlan, " ") || child.Type != "plan_task" ||
			child.Attributes["parent"] != treeRef+"#b-a" || child.Attributes["steps"] != "" {
			t.Fatalf("document read of %s version %d = %+v, want task a and its child block a1 on %s", treeRef, version, read, first)
		}
		l.note("document version %d of %s has block a with body %q and child a1 with parent %s", version, treeRef, a.Text, child.Attributes["parent"])
		treeText = l.checkPlanTreeRows(generation, treeID, version, a.Text)
	})
	l.check("document-read", func() {
		l.on(second)
		ref := dispatch.DocumentRef(second, false, documentSlug)
		l.writePlanTreeFixture("legion-plan.md", ref)
		id := l.planTreeDocumentID(documentSlug)
		generation := l.givePlanTreeFixture(ref, id, version, "document")
		l.checkPlanTreeRows(generation, id, version, treeText)
	})
}

func (l *ownerStepsLive) planTreeQueryID() string {
	l.t.Helper()
	path := "/api/v1/issues/" + l.key
	var issue struct {
		Queries []struct {
			Query      string `json:"query"`
			ArtifactID string `json:"artifact_id"`
		} `json:"queries"`
	}
	if err := l.personRead(path, &issue); err != nil {
		l.t.Fatal(err)
	}
	for _, query := range issue.Queries {
		if query.Query == "plan" && query.ArtifactID != "" {
			l.note("GET %s: plan query names artifact %s", path, query.ArtifactID)
			return query.ArtifactID
		}
	}
	l.t.Fatalf("GET %s: queries = %+v, want a plan row with an artifact id", path, issue.Queries)
	return ""
}

func (l *ownerStepsLive) writePlanTreeFixture(name, ref string) {
	l.t.Helper()
	owner := l.worker(claim.RoleArchitect)
	shell := cliShell{t: l.t, dir: l.reads.cliHome, session: owner.session, base: l.dispatch.base, token: l.dispatch.token}
	markdown := planOf(ownerStepsPlan...) + fmt.Sprintf("\n:::plan_task{#a1 parent=%q}\nKeep this detail with task a.\n:::\n", ref+"#b-a")
	out, code := shell.bun(nil, dispatchCLI(l.reads.root), "artifact", "--issue", l.key, "--name", name, "--content", markdown)
	printed := string(out.stdout) + string(out.stderr)
	if code != 0 || !strings.Contains(printed, ref) {
		l.t.Fatalf("dispatch artifact --issue %s --name %s as session %s exited %d: %s; want exit 0 and %s", l.key, name, owner.session, code, printed, ref)
	}
	l.note("dispatch artifact as the owner's session %s wrote %s, with a1 under a", owner.session, ref)
}

func (l *ownerStepsLive) planTreeDocumentID(slug string) string {
	l.t.Helper()
	var summary struct {
		Documents []struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"documents"`
	}
	if err := l.personRead("/api/v1/issues/"+l.key+"/summary", &summary); err != nil {
		l.t.Fatal(err)
	}
	for _, document := range summary.Documents {
		if document.Slug == slug && document.ID != "" {
			return document.ID
		}
	}
	l.t.Fatalf("%s's documents are %+v, want an artifact id for %s", l.key, summary.Documents, slug)
	return ""
}

// givePlanTreeFixture gives one version before the gate opens and checks the successful read's log.
func (l *ownerStepsLive) givePlanTreeFixture(ref, id string, version int, wantRead string) uint64 {
	t := l.t
	t.Helper()
	issue := l.d.state().Issues[l.key]
	if issue.Phase != phase.Admitted {
		t.Fatalf("%s stands in %s, want admitted before register_plan", l.key, issue.Phase)
	}
	path := os.Getenv(liveDaemonLogEnv)
	log, err := os.Open(path)
	if err != nil {
		t.Fatalf("open daemon evidence log (%s=%q): %v", liveDaemonLogEnv, path, err)
	}
	defer log.Close()
	var body string
	give := func() bool {
		// Refused attempts log a read too. Only the final give's output counts.
		if _, err := log.Seek(0, io.SeekEnd); err != nil {
			t.Fatalf("seek to the end of %s: %v", path, err)
		}
		status, response := l.registerPlan(id, version)
		body = response
		if status == http.StatusOK {
			return true
		}
		if wantRead == "tree" && status == http.StatusConflict {
			var refusal api.PlanRefusal
			decodeInto(t, "register_plan refusal", body, &refusal)
			if refusal.Code == "PLAN_REFUSED" && slices.ContainsFunc(refusal.Reasons, func(reason api.PlanReason) bool {
				return strings.Contains(reason.Reason, "QUERY_VERSION_NOT_RECORDED")
			}) {
				l.note("register_plan %s %s v%d: 409 %s", l.key, id, version, strings.TrimSpace(body))
				return false
			}
		}
		t.Fatalf("register_plan %s %s v%d = %d %s, want 200", l.key, id, version, status, body)
		return false
	}
	if !testwait.Holds(planTreeReadRetryBound, time.Second, give) {
		t.Fatalf("register_plan %s %s v%d still refused after %s: %s", l.key, id, version, planTreeReadRetryBound, body)
	}
	var taken api.PlanRegisterResponse
	decodeInto(t, "register_plan answer", body, &taken)
	if taken.Plan.Version != version || len(taken.Plan.Tasks) != 1 || taken.Plan.Tasks[0].ID != "a" || !slices.Equal(taken.Plan.Tasks[0].Steps, ownerStepsPlan) {
		t.Fatalf("register_plan answered %s, want version %d with task a alone and steps %v", body, version, ownerStepsPlan)
	}
	l.note("register_plan %s %s v%d: 200 %s", l.key, id, version, strings.TrimSpace(body))
	l.checkPlanTreeReadLog(log, ref, id, version, wantRead)
	return issue.Generation
}

func (l *ownerStepsLive) checkPlanTreeReadLog(log *os.File, ref, id string, version int, wantRead string) {
	l.t.Helper()
	lines, err := io.ReadAll(log)
	if err != nil {
		l.t.Fatalf("read daemon evidence log %s: %v", log.Name(), err)
	}
	fields := fmt.Sprintf(` msg="api: register_plan read a given plan" issue=%s document=%s artifact=%s version=%d read=`, l.key, ref, id, version)
	var last string
	for line := range strings.Lines(string(lines)) {
		if strings.Contains(line, fields) {
			last = strings.TrimSpace(line)
		}
	}
	if !strings.Contains(last, fields+wantRead+" why=") {
		l.t.Fatalf("register_plan read in %s for %s v%d: %q, want read=%s", log.Name(), ref, version, last, wantRead)
	}
	l.note("%s", last)
}

func (l *ownerStepsLive) checkPlanTreeRows(generation uint64, id string, version int, wantText string) string {
	l.t.Helper()
	stored := l.storedPlan(l.key, generation)
	if stored == nil || stored.Version.Source != record.PlanSourceOwner || stored.Version.ArtifactID != id || stored.Version.Version != version {
		l.t.Fatalf("%s's stored plan = %+v, want the owner's plan for artifact %s version %d", l.key, stored, id, version)
	}
	if len(stored.Tasks) != 1 || stored.Tasks[0].Task != "a" || stored.Tasks[0].PlanVersion != version || stored.Tasks[0].BlockText != wantText {
		l.t.Fatalf("%s's plan_tasks = %+v, want only a at version %d with block_text %q", l.key, stored.Tasks, version, wantText)
	}
	l.note("%s's issue_plans holds artifact %s version %d, plan_tasks holds only a with block_text %q", l.key, id, version, stored.Tasks[0].BlockText)
	return stored.Tasks[0].BlockText
}
