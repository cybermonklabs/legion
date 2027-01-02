package issues

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// legionRoleTypes holds the roles that Legion defines, each with the type of its work. A plan_role block of the same
// name changes none of them.
var legionRoleTypes = map[string]string{
	"architect": "", "merger": "", "controller": "", "sub-owner": "",
	"planner": "planning", "implementer": "implementation", "tester": "testing", "reviewer": "review", "acceptance": "review",
}

var taskPullRequestURL = regexp.MustCompile(refs.PullRequestURLPattern)

const mostPlanDocumentReasons = 20

// readDocumentTasks answers input with the tasks of the document version that it names, where it asks Dispatch to read
// them there. Any other write keeps the tasks that it gave.
func (s *Server) readDocumentTasks(ctx context.Context, issue string, input core.PlanRecordInput) (core.PlanRecordInput, error) {
	if !input.TasksFromDocument {
		return input, nil
	}
	document := input.Document()
	if input.Tasks != nil || input.PreviousVersion != nil || input.Source == nil || *input.Source != workflowstore.PlanSourceOwner ||
		document.ArtifactID == "" || document.Version == 0 {
		return input, core.Errorf(apicode.PlanInput,
			"tasks_from_document goes with source owner, an artifact_id and its version, and with neither tasks nor previous_version")
	}
	ref, _, blocks, err := s.readPlanTaskBlocks(ctx, s.Deps.Store.Pool, issue, document)
	if err != nil {
		return input, err
	}
	tasks, _, err := planTasksOfDocument(issue, ref, blocks)
	if err != nil {
		return input, err
	}
	if len(tasks) == 0 && !input.HasDisposition() {
		return input, core.Errorf(apicode.PlanInput, "version %d of the document has no plan_task block, so it gives no work", document.Version)
	}
	input.Tasks, input.TasksFromDocument = tasks, false
	return input, nil
}

// planTasksOfDocument reads the tasks that the blocks of one version of document, a document of issue, define. A
// plan_task block under another one is a detail of that task, and no task of its own. A task that attests others and
// names no role is a reviewer's where another task names a role. The refusal names every task that cannot run, up to
// mostPlanDocumentReasons.
func planTasksOfDocument(issue, document string, blocks []model.ArtifactBlock) ([]report.PlanTaskInput, map[string]planRoleTyping, error) {
	return readPlanTasksOfDocument(issue, document, blocks, false)
}

func registeredTasksOfDocument(issue, document string, blocks []model.ArtifactBlock) ([]report.PlanTaskInput, map[string]planRoleTyping, error) {
	return readPlanTasksOfDocument(issue, document, blocks, true)
}

func readPlanTasksOfDocument(issue, document string, blocks []model.ArtifactBlock, dropDetailNeeds bool) ([]report.PlanTaskInput, map[string]planRoleTyping, error) {
	read := planDocumentReading{issue: issue, document: document, held: map[string]bool{}, parents: map[string]string{},
		roles: map[string]map[string]string{}, typing: map[string]planRoleTyping{}, dropDetailNeeds: dropDetailNeeds}
	for _, block := range blocks {
		read.add(block)
	}
	tasks := make([]report.PlanTaskInput, 0, len(read.tasks))
	for _, block := range read.tasks {
		if read.detail(block.ID) {
			if _, named := block.attributes["role"]; named {
				read.refuse("block %s is a detail of another task and cannot name a role", block.ID)
			} else if read.circles(block.ID) {
				read.refuse("block %s stands under itself, so it belongs to no task", block.ID)
			}
			continue
		}
		tasks = append(tasks, read.task(block))
	}
	if len(read.reasons) != 0 {
		if read.omitted != 0 {
			read.reasons = append(read.reasons, fmt.Sprintf("This answer names the first %d reasons. It omits %d.", mostPlanDocumentReasons, read.omitted))
		}
		return nil, nil, core.Errorf(apicode.PlanInput, "%s", strings.Join(read.reasons, " "))
	}
	return tasks, read.typing, nil
}

type planRoleTyping int

const (
	roleTypedByPlan planRoleTyping = iota
	roleTypedByName
	roleTypedByNobody
)

func (typing planRoleTyping) admits(given, resolved string) bool {
	switch control := os.Getenv("LEGION_CONTROL"); {
	case control == "no-role-type",
		control == "untyped-role-credited" && typing == roleTypedByNobody,
		control == "no-builtin-role-type" && typing == roleTypedByName:
		return true
	}
	switch typing {
	case roleTypedByNobody:
		return false
	case roleTypedByName:
		return given == resolved || given == ""
	}
	return given == resolved
}

type planDocumentBlock struct {
	model.ArtifactBlock
	attributes map[string]string
}

type planDocumentReading struct {
	issue, document string
	// held has an entry for each block of the version: true for a plan_task block.
	held map[string]bool
	// parents holds the block of this document that a plan_task block stands under.
	parents         map[string]string
	tasks           []planDocumentBlock
	roles           map[string]map[string]string
	typing          map[string]planRoleTyping
	runnable        bool
	dropDetailNeeds bool
	reasons         []string
	omitted         int
}

func (d *planDocumentReading) refuse(format string, values ...any) {
	if len(d.reasons) == mostPlanDocumentReasons {
		d.omitted++
		return
	}
	d.reasons = append(d.reasons, strings.ToUpper(format[:1])+fmt.Sprintf(format[1:], values...)+".")
}

func (d *planDocumentReading) add(block model.ArtifactBlock) {
	attributes := make(map[string]string, len(block.Attributes))
	for _, attribute := range block.Attributes {
		attributes[attribute.Name] = attribute.Value
	}
	switch block.Type {
	case "plan_role":
		d.roles[block.ID] = attributes
	case "plan_task":
		d.tasks = append(d.tasks, planDocumentBlock{ArtifactBlock: block, attributes: attributes})
		_, named := attributes["role"]
		d.runnable = d.runnable || named
		if parent := strings.TrimSpace(attributes["parent"]); parent != "" {
			if _, canonical := text.CanonicalBlockRef(parent); !canonical {
				d.refuse("task %s names the parent %q, which is no reference to a block", block.ID, parent)
			} else if under, local := d.local(parent); local {
				d.parents[block.ID] = under
			}
		}
	}
	d.held[block.ID] = block.Type == "plan_task"
}

// local answers the block of this document that word names, and whether word names one of this document's.
func (d *planDocumentReading) local(word string) (string, bool) {
	if !strings.HasPrefix(word, "dispatch://") {
		return word, true
	}
	ref, ok := text.CanonicalBlockRef(word)
	return ref.Block, ok && ref.IssueKey+"/"+ref.ID == d.document
}

func (d *planDocumentReading) otherIssue(word string) bool {
	rest, address := strings.CutPrefix(word, "dispatch://")
	key := rest
	if end := strings.IndexAny(rest, "/#@"); end >= 0 {
		key = rest[:end]
	}
	return address && key != d.issue && text.IsIssueKey(key)
}

func (d *planDocumentReading) detail(id string) bool { return d.held[d.parents[id]] }

// circles reports whether the way up from id comes back to id.
func (d *planDocumentReading) circles(id string) bool {
	at := id
	for range d.tasks {
		if at = d.parents[at]; at == id {
			return true
		}
	}
	return false
}

func (d *planDocumentReading) task(block planDocumentBlock) report.PlanTaskInput {
	id, attributes := block.ID, block.attributes
	role, named := attributes["role"]
	attests := strings.TrimSpace(attributes["attests"]) != ""
	steps, owner := strings.TrimSpace(attributes["steps"]) != "", attributes["owner"] != ""
	if !named && d.runnable && attests && !steps && !owner {
		role = "reviewer"
	}
	if role == "" || steps || owner {
		d.refuse("task %s needs one role, and neither steps nor an owner", id)
	}
	if parent := d.parents[id]; parent != "" {
		if _, held := d.held[parent]; !held {
			d.refuse("task %s stands under %s, which is no block of this version", id, parent)
		}
	}
	needs := d.references(id, "needs", attributes["needs"], true)
	task := report.PlanTaskInput{
		ID: id, BlockID: block.BlockID, Role: role, Agent: attributes["agent"], Model: attributes["model"],
		Needs: &needs, ChildIssue: strings.TrimPrefix(attributes["issue"], "dispatch://"),
	}
	if attests {
		task.Attests = d.references(id, "attests", attributes["attests"], false)
	}
	if workspace, given := attributes["workspace"]; given {
		task.Workspace = &workspace
	}
	if merges, given := attributes["merges"]; given {
		value, err := strconv.ParseBool(merges)
		if err != nil {
			d.refuse("task %s needs merges to be true or false", id)
		}
		task.Merges = &value
	}
	d.defineRole(&task)
	if pull := attributes["pull_request"]; pull != "" {
		part := taskPullRequestURL.FindStringSubmatch(pull)
		if part == nil {
			d.refuse("task %s needs its pull_request to be the URL of a GitHub pull request", id)
			return task
		}
		task.Repository = part[1] + "/" + part[2]
		task.PullRequest, _ = strconv.Atoi(part[3])
	}
	return task
}

// defineRole gives task the type of its role, and the role's model where the task names none.
func (d *planDocumentReading) defineRole(task *report.PlanTaskInput) {
	kind, legion := legionRoleTypes[task.Role]
	if legion {
		task.Type, d.typing[task.ID] = kind, roleTypedByName
		return
	}
	planned, declared := d.roles[task.Role]
	task.Type = planned["type"]
	switch {
	case task.Role == "joiner":
		task.Type, d.typing[task.ID] = "joining", roleTypedByName
	case !declared:
		d.typing[task.ID] = roleTypedByNobody
	}
	if task.Model == "" {
		task.Model = planned["model"]
	}
}

// references answers each input once that value names for the task id: the tasks of this version by their IDs and then,
// where others is true, the references into other issues as they stand. Legion's daemon writes a plan in the same order.
func (d *planDocumentReading) references(id, attribute, value string, others bool) []string {
	named, outside := []string{}, []string{}
	seen := make(map[string]bool)
	for _, word := range strings.Fields(value) {
		name, local := d.local(word)
		other := !local && others && d.otherIssue(word)
		switch {
		case other:
			name = word
		case !local || !d.held[name]:
			d.refuse("task %s names %q in %s, which is no task of this version", id, word, attribute)
			continue
		case d.detail(name) && d.dropDetailNeeds && attribute == "needs":
			continue
		case d.detail(name):
			d.refuse("task %s names %s in %s, which is a detail of another task", id, name, attribute)
			continue
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		if other {
			outside = append(outside, name)
		} else {
			named = append(named, name)
		}
	}
	return append(named, outside...)
}
