//go:build e2e

package daemon

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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

// TestPlanTreeReadLive proves that register_plan reads accepted and refused versions of a
// converted issue's plan.md from its tree, and of another issue's legion-plan.md from its document.
// The owner uses the real Dispatch CLI for every write. The CLI at 77e66b71 supports replacements
// with --force and --precondition-json, so no person-route uploads are needed.
// The whole daemon and the real Dispatch server use separate PostgreSQL databases. The rig
// stands in for GitHub, its Apps' tokens, the Envoy listener and the role panes. Both issues
// stay admitted, with their gates closed.
func TestPlanTreeReadLive(t *testing.T) {
	l := newOwnerStepsLive(t, "scripts/e2e/plan-tree-read.sh", 2)
	first, second := l.issues[0].key, l.issues[1].key
	l.note("Dispatch %s, project %s, issues %s and %s", l.dispatch.base, l.cfg.Project, first, second)
	const treeName, treeSlug = "plan.md", "plan-md"
	const documentName, documentSlug = "legion-plan.md", "legion-plan-md"
	treeRef := dispatch.DocumentRef(first, false, treeSlug)
	requirement := dispatch.DocumentRef(first, true, "") + "#b-r1"
	var queryID, treeID, treeText string
	var treeNeedsReasons []api.PlanReason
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
		spec := l.live(l.specs[first])
		markdown := strings.TrimRight(spec.Markdown, "\n") + "\n\n## Requirements\n\n:::requirement{#r1}\n**R1.** The requirement.\n:::\n"
		l.writePlanTreeFixture("spec.md", "spec", markdown, *spec.Version+1, spec.Token)
		// Dispatch does not create an empty plan query at issue creation. The upload creates it.
		l.writePlanTreeFixture(treeName, treeSlug, planTreeFixture(treeRef, ""), 1, "")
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
		const version = 1
		generation := l.takePlanTreeFixture(treeRef, treeID, version, "tree", "a")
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
		treeText = l.checkPlanTreeRows(generation, treeID, version, "a", a.Text).BlockText
	})
	l.check("tree-parent-requirement", func() {
		const version = 2
		l.writePlanTreeFixture(treeName, treeSlug, planTreeFixture(treeRef, requirement), version, l.live(treeID).Token)
		generation := l.takePlanTreeFixture(treeRef, treeID, version, "tree", "a")
		task := l.checkPlanTreeRows(generation, treeID, version, "a", treeText)
		if task.PartOf != "" || task.ParentRef != requirement {
			t.Fatalf("%s v%d task a has part_of %q and parent_ref %q, want a top-level task with parent_ref %q", treeRef, version, task.PartOf, task.ParentRef, requirement)
		}
		l.note("%s v%d keeps task a at the top with parent_ref %s", treeRef, version, task.ParentRef)
	})
	l.check("tree-needs-refused", func() {
		const version = 3
		l.writePlanTreeFixture(treeName, treeSlug, planTreeNeedsFixture(treeRef), version, l.live(treeID).Token)
		treeNeedsReasons = l.refusePlanTreeFixture(treeRef, treeID, version, "tree")
		if !slices.ContainsFunc(treeNeedsReasons, func(reason api.PlanReason) bool {
			return reason.Task == "b" && strings.Contains(reason.Reason, "task b needs a.")
		}) {
			t.Fatalf("%s v%d refusal reasons = %+v, want a reason that task b needs a", treeRef, version, treeNeedsReasons)
		}
	})
	l.check("tree-parent-heading-refused", func() {
		// Version 3 also writes the heading, so one more write makes version 4 the
		// version whose task a names it. Legion's refusal of v3 did not undo the write.
		doc := l.live(treeID)
		at := slices.IndexFunc(doc.Blocks, func(block liveBlock) bool {
			return block.Type == "heading" && block.ID != ""
		})
		if *doc.Version != 3 || at == -1 {
			t.Fatalf("live read of %s = %+v, want version 3 with a heading id", treeRef, doc)
		}
		const version = 4
		parent := treeRef + "#b-" + url.PathEscape(doc.Blocks[at].ID)
		l.writePlanTreeFixture(treeName, treeSlug, planTreeHeading+planTreeTaskA(parent), version, doc.Token)
		reasons := l.refusePlanTreeFixture(treeRef, treeID, version, "tree")
		if !slices.ContainsFunc(reasons, func(reason api.PlanReason) bool {
			return reason.Task == "a" && strings.Contains(reason.Reason, parent) && strings.Contains(reason.Reason, "as its parent")
		}) {
			t.Fatalf("%s v%d refusal reasons = %+v, want a reason naming task a's parent %s", treeRef, version, reasons, parent)
		}
	})
	l.check("tree-parent-other-document", func() {
		const taskID, taskText = "t", "Do task t."
		markdown := fmt.Sprintf(":::plan_task{#%s steps=%q parent=%q}\n%s\n:::\n", taskID, strings.Join(ownerStepsPlan, " "), requirement, taskText)
		l.writePlanTreeFixture(documentName, documentSlug, markdown, 1, "")

		const version = 5
		l.writePlanTreeFixture(treeName, treeSlug, planTreeHeading+"The task is in legion-plan.md.\n", version, l.live(treeID).Token)
		generation := l.takePlanTreeFixture(treeRef, treeID, version, "tree", taskID)
		task := l.checkPlanTreeRows(generation, treeID, version, taskID, taskText)
		if task.PartOf != "" || task.ParentRef != requirement {
			t.Fatalf("%s v%d task %s has part_of %q and parent_ref %q, want a top-level task with parent_ref %q", treeRef, version, taskID, task.PartOf, task.ParentRef, requirement)
		}
		l.note("%s v%d holds only task %s from %s, with part_of %q and parent_ref %s", treeRef, version, taskID, documentName, task.PartOf, task.ParentRef)
		// The checks after this one give plan.md's task a alone: legion-plan.md keeps no task.
		otherID := l.planTreeDocumentID(documentSlug)
		l.writePlanTreeFixture(documentName, documentSlug, "The tasks are in plan.md.\n", 2, l.live(otherID).Token)
	})
	l.check("tree-parent-spec-heading", func() {
		specRef := dispatch.DocumentRef(first, true, "")
		spec := l.live(l.specs[first])
		at := slices.IndexFunc(spec.Blocks, func(block liveBlock) bool {
			return block.Type == "heading" && block.ID != ""
		})
		if at == -1 {
			t.Fatalf("live read of %s = %+v, want a heading with an id", specRef, spec)
		}
		const version = 6
		headingID := spec.Blocks[at].ID
		parent := specRef + "#b-" + url.PathEscape(headingID)
		l.note("live spec %s has heading id %q; plan.md v%d names it as the parent", specRef, headingID, version)
		l.writePlanTreeFixture(treeName, treeSlug, planTreeTaskA(parent), version, l.live(treeID).Token)
		generation := l.takePlanTreeFixture(treeRef, treeID, version, "tree", "a")
		task := l.checkPlanTreeRows(generation, treeID, version, "a", treeText)
		if task.PartOf != "" || task.ParentRef != parent {
			t.Fatalf("%s v%d task a has part_of %q and parent_ref %q, want a top-level task with parent_ref %q", treeRef, version, task.PartOf, task.ParentRef, parent)
		}
		l.note("%s v%d keeps task a at the top with parent_ref %s", treeRef, version, task.ParentRef)
	})
	l.check("tree-parent-other-issue", func() {
		specRef := dispatch.DocumentRef(second, true, "")
		spec := l.live(l.specs[second])
		at := slices.IndexFunc(spec.Blocks, func(block liveBlock) bool {
			return block.ID != ""
		})
		if at == -1 {
			t.Fatalf("live read of %s = %+v, want a block with an id", specRef, spec)
		}
		const version = 7
		blockID := spec.Blocks[at].ID
		parent := specRef + "#b-" + url.PathEscape(blockID)
		l.note("live spec %s has block id %q; plan.md v%d names it as the parent", specRef, blockID, version)
		l.writePlanTreeFixture(treeName, treeSlug, planTreeTaskA(parent), version, l.live(treeID).Token)
		generation := l.takePlanTreeFixture(treeRef, treeID, version, "tree", "a")
		task := l.checkPlanTreeRows(generation, treeID, version, "a", treeText)
		if task.PartOf != "" || task.ParentRef != parent {
			t.Fatalf("%s v%d task a has part_of %q and parent_ref %q, want a top-level task with parent_ref %q", treeRef, version, task.PartOf, task.ParentRef, parent)
		}
		l.note("%s v%d keeps task a at the top with parent_ref %s", treeRef, version, task.ParentRef)
	})

	documentRef := dispatch.DocumentRef(second, false, documentSlug)
	var documentID string
	l.check("document-read", func() {
		l.on(second)
		const version = 1
		l.writePlanTreeFixture(documentName, documentSlug, planTreeFixture(documentRef, ""), version, "")
		documentID = l.planTreeDocumentID(documentSlug)
		generation := l.takePlanTreeFixture(documentRef, documentID, version, "document", "a")
		l.checkPlanTreeRows(generation, documentID, version, "a", treeText)
	})
	l.check("document-needs-refused", func() {
		// This document has not had a requirement-parent version. The text of
		// plan.md v3 is its second version, with its own reference for the need.
		const version = 2
		l.writePlanTreeFixture(documentName, documentSlug, planTreeNeedsFixture(documentRef), version, l.live(documentID).Token)
		reasons := l.refusePlanTreeFixture(documentRef, documentID, version, "document")
		if !slices.Equal(reasons, treeNeedsReasons) {
			t.Fatalf("%s v%d refusal reasons = %+v, want the same reasons in order as %s v3: %+v", documentRef, version, reasons, treeRef, treeNeedsReasons)
		}
		l.note("%s v%d and %s v3 give the same refusal reasons", documentRef, version, treeRef)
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

const planTreeHeading = "## Work\n\n"

func planTreeTaskA(parent string) string {
	markdown := planOf(ownerStepsPlan...)
	if parent != "" {
		markdown = strings.Replace(markdown, "}\n", fmt.Sprintf(" parent=%q}\n", parent), 1)
	}
	return markdown
}

func planTreeFixture(ref, parent string) string {
	return planTreeTaskA(parent) + fmt.Sprintf("\n:::plan_task{#a1 parent=%q}\nKeep this detail with task a.\n:::\n", ref+"#b-a")
}

func planTreeNeedsFixture(ref string) string {
	return planTreeHeading + planTreeTaskA("") + fmt.Sprintf("\n:::plan_task{#b needs=%q steps=%q}\nFollow task a.\n:::\n", ref+"#b-a", strings.Join(ownerStepsPlan, " "))
}

func (l *ownerStepsLive) writePlanTreeFixture(name, slug, markdown string, version int, token string) {
	l.t.Helper()
	owner := l.worker(claim.RoleArchitect)
	shell := cliShell{t: l.t, dir: l.reads.cliHome, session: owner.session, base: l.dispatch.base, token: l.dispatch.token}
	args := []string{"artifact", "--issue", l.key, "--name", name}
	if token == "" {
		args = append(args, "--content", markdown)
	} else {
		// A Markdown file lets the server handle rendering changes on replacement.
		path := filepath.Join(l.t.TempDir(), name)
		if err := os.WriteFile(path, []byte(markdown), 0o600); err != nil {
			l.t.Fatal(err)
		}
		args = append(args, "--path", path, "--force", "--precondition-json", fmt.Sprintf(`{"document":%q}`, token))
	}
	out, code := shell.bun(nil, dispatchCLI(l.reads.root), args...)
	printed := string(out.stdout) + string(out.stderr)
	want := fmt.Sprintf("Uploaded %s as version %d (artifact slug %s; %s)", name, version, slug, dispatch.DocumentRef(l.key, false, slug))
	if code != 0 || !strings.Contains(printed, want) {
		l.t.Fatalf("dispatch artifact --issue %s --name %s as session %s exited %d: %s; want exit 0 and %q", l.key, name, owner.session, code, printed, want)
	}
	l.note("dispatch artifact as the owner's session %s wrote %s on %s at version %d", owner.session, name, l.key, version)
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

func (l *ownerStepsLive) takePlanTreeFixture(ref, id string, version int, wantRead, wantTask string) uint64 {
	t := l.t
	t.Helper()
	generation, body := l.givePlanTreeFixture(ref, id, version, wantRead, http.StatusOK)
	var taken api.PlanRegisterResponse
	decodeInto(t, "register_plan answer", body, &taken)
	if taken.Plan.Version != version || len(taken.Plan.Tasks) != 1 || taken.Plan.Tasks[0].ID != wantTask || !slices.Equal(taken.Plan.Tasks[0].Steps, ownerStepsPlan) {
		t.Fatalf("register_plan answered %s, want version %d with task %s alone and steps %v", body, version, wantTask, ownerStepsPlan)
	}
	return generation
}

func (l *ownerStepsLive) refusePlanTreeFixture(ref, id string, version int, wantRead string) []api.PlanReason {
	t := l.t
	t.Helper()
	_, body := l.givePlanTreeFixture(ref, id, version, wantRead, http.StatusConflict)
	var refusal api.PlanRefusal
	decodeInto(t, "register_plan refusal", body, &refusal)
	if refusal.Code != "PLAN_REFUSED" || len(refusal.Reasons) == 0 {
		t.Fatalf("register_plan answered %s, want PLAN_REFUSED with reasons", body)
	}
	return refusal.Reasons
}

// givePlanTreeFixture gives one version before the gate opens and checks the final give's read log.
func (l *ownerStepsLive) givePlanTreeFixture(ref, id string, version int, wantRead string, wantStatus int) (uint64, string) {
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
		if status != wantStatus {
			t.Fatalf("register_plan %s %s v%d = %d %s, want %d", l.key, id, version, status, body, wantStatus)
		}
		return true
	}
	if !testwait.Holds(planTreeReadRetryBound, time.Second, give) {
		t.Fatalf("register_plan %s %s v%d still refused after %s: %s", l.key, id, version, planTreeReadRetryBound, body)
	}
	l.note("register_plan %s %s v%d: %d %s", l.key, id, version, wantStatus, strings.TrimSpace(body))
	l.checkPlanTreeReadLog(log, ref, id, version, wantRead)
	return issue.Generation, body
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

func (l *ownerStepsLive) checkPlanTreeRows(generation uint64, id string, version int, wantTask, wantText string) record.PlanTask {
	l.t.Helper()
	stored := l.storedPlan(l.key, generation)
	if stored == nil || stored.Version.Source != record.PlanSourceOwner || stored.Version.ArtifactID != id || stored.Version.Version != version {
		l.t.Fatalf("%s's stored plan = %+v, want the owner's plan for artifact %s version %d", l.key, stored, id, version)
	}
	if len(stored.Tasks) != 1 || stored.Tasks[0].Task != wantTask || stored.Tasks[0].PlanVersion != version || stored.Tasks[0].BlockText != wantText {
		l.t.Fatalf("%s's plan_tasks = %+v, want only %s at version %d with block_text %q", l.key, stored.Tasks, wantTask, version, wantText)
	}
	l.note("%s's issue_plans holds artifact %s version %d, plan_tasks holds only %s with block_text %q", l.key, id, version, stored.Tasks[0].Task, stored.Tasks[0].BlockText)
	return stored.Tasks[0]
}
