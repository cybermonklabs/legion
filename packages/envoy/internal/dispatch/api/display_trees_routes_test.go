// display_trees_routes_test.go holds every read of stored text to one rule: the read answers the
// display tree of that text, and answers it only under `Dispatch-Trees: 1`
// (TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader). Where
// display_trees_test.go names the reads it checks one by one, this walks the route table itself,
// so a read that answers a stored text with no tree beside it fails here by name, and a route
// added later joins the walk without a line written for it.
package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type treeForm int

const (
	treeSibling treeForm = iota
	treeSiblingList
	treeUpSibling
	treeHandoffFields
	treeEventEnvelope
	treeAttributeFields
)

type storedTextField struct {
	row   any
	field string
	form  treeForm
	mode  textMode
	reads string
	only  func(holder map[string]any) bool
}

type textMode func(above, holder map[string]any) pmdoc.DisplayMode

func bodyMode(_, _ map[string]any) pmdoc.DisplayMode { return pmdoc.DisplayBody }

func kindMode(_, holder map[string]any) pmdoc.DisplayMode {
	return texttrees.ModeOfKind(memberString(holder, "kind"))
}

func replyBlockMode(_, holder map[string]any) pmdoc.DisplayMode {
	return texttrees.ModeOfKind(string(replyBlockOwner(memberString(holder, "node"))))
}

func replyRowMode(_, holder map[string]any) pmdoc.DisplayMode { return rowKindMode(holder) }

func replyLineMode(above, holder map[string]any) pmdoc.DisplayMode {
	if memberString(holder, "kind") == "answer" {
		return pmdoc.DisplayLatest
	}
	if memberString(above, "kind") == "message" {
		return texttrees.ModeOfKind("message")
	}
	return texttrees.ModeOfKind("comment")
}

func rowKindMode(row map[string]any) pmdoc.DisplayMode {
	kind := memberString(row, "kind")
	if kind == myReplyKindAgent {
		kind = "comment"
	}
	return texttrees.ModeOfKind(kind)
}

func ownNodeMode(_, holder map[string]any) pmdoc.DisplayMode { return nodeMode(holder) }

func pinnedNodeMode(above, _ map[string]any) pmdoc.DisplayMode { return nodeMode(above) }

func edgeExcerptMode(above, _ map[string]any) pmdoc.DisplayMode {
	return nodeMode(memberObject(above, "node"))
}

func rowNodeMode(_, holder map[string]any) pmdoc.DisplayMode {
	return nodeMode(memberObject(holder, "node"))
}

func nodeMode(node map[string]any) pmdoc.DisplayMode {
	kind := memberString(node, "kind")
	if kind == "block" {
		if parent := memberObject(node, "parent"); parent != nil {
			kind = memberString(parent, "kind")
		}
	}
	return texttrees.ModeOfKind(kind)
}

func memberString(holder map[string]any, member string) string {
	text, _ := holder[member].(string)
	return text
}

func memberObject(holder map[string]any, member string) map[string]any {
	object, _ := holder[member].(map[string]any)
	return object
}

func descriptionAct(holder map[string]any) bool {
	field, _ := holder["field"].(string)
	return field == "description"
}

var targetNamesWithoutATree = map[string]string{
	"issue":     "an issue's title is plain text",
	"artifact":  "a document's name is plain text",
	"component": "a component's title is plain text",
	"block":     "text_tree draws the block the name is cut from",
}

func nameTreeTarget(holder map[string]any) bool {
	gone, _ := holder["gone"].(bool)
	_, bare := targetNamesWithoutATree[memberString(holder, "kind")]
	return !gone && !bare
}

var storedTextRegistry = []storedTextField{
	{model.Comment{}, "Body", treeSibling, bodyMode, "the comment lists and threads, one comment, the inbox, the event logs", nil},
	{model.Suggestion{}, "ReplaceWith", treeSibling, bodyMode, "every read that answers a comment", nil},
	{postHistoryEntry{}, "Body", treeSibling, bodyMode, "a comment's and a message's history and corrections entries", nil},
	{displaymodel.MyAnswerReply{}, "Body", treeSibling, bodyMode, "the reply of a row of the caller's answer history", nil},
	{model.Message{}, "Body", treeSibling, bodyMode, "the message lists and threads, one message, the agent's messages, the event logs", nil},
	{displaymodel.ItemBlock{}, "Text", treeSibling, bodyMode, "the comment and message block reads, and include=blocks of /api/v2's reads of one", nil},
	{model.ReplyBlock{}, "Text", treeSibling, replyBlockMode, "the block a reply answers, on every read that carries a reply", nil},
	{broadcast{}, "Body", treeSibling, bodyMode, "the broadcast list and one broadcast", nil},
	{model.Ask{}, "Question", treeSibling, nil, "every ask read", nil},
	{workflowstore.WorkflowAsk{}, "Question", treeSibling, nil, "the workflow snapshot's asks", nil},
	{model.AskOption{}, "Label", treeSibling, nil, "every ask read", nil},
	{model.AskOption{}, "Description", treeSibling, nil, "every ask read", nil},
	{model.AskAnswer{}, "Text", treeSibling, nil, "every read that answers an ask's answer", nil},
	{model.AskAnswer{}, "Selected", treeSiblingList, nil, "every read that answers an ask's answer", nil},
	{model.AskResolution{}, "Reason", treeSibling, nil, "every read that answers an ask's resolution", nil},
	{model.AskEditPrevious{}, "Question", treeSibling, nil, "an ask's recorded rewordings", nil},
	{rewriteWordingRead{}, "Body", treeSibling, nil, "an ask rewrite's original question", nil},
	{openAsk{}, "Question", treeSibling, nil, "GET /api/v1/asks/open", nil},
	{displaymodel.MyAnswerItem{}, "Question", treeSibling, nil, "the caller's answer history, the row of /api/v2 and the item /api/v1's row embeds", nil},
	{displaymodel.SessionAnswerWithTrees{}, "Text", treeSibling, kindMode, "the session answers reads", nil},
	{displaymodel.SessionAnswerWithTrees{}, "Selected", treeSiblingList, nil, "the session answers reads", nil},
	{model.SessionAnswerAsk{}, "Question", treeSibling, nil, "the session answers reads", nil},
	{model.TextAsk{}, "Answer", treeSibling, nil, "the text reads' asks", nil},
	{model.TextAsk{}, "Selected", treeSiblingList, nil, "the text reads' asks", nil},
	{artifactText{}, "Markdown", treeSibling, nil, "the document text reads", nil},
	{artifactVersionText{}, "Markdown", treeSibling, nil, "the version reads", nil},
	{artifactV2{}, "Markdown", treeSibling, nil, "include=text of /api/v2's document reads", nil},
	{model.ArtifactApproval{}, "Reason", treeSibling, nil, "every document read", nil},
	{model.ArtifactReview{}, "Reason", treeSibling, nil, "the reviews reads", nil},
	{model.Handoff{}, "Body", treeHandoffFields, nil, "one handoff and the latest of a phase", nil},
	{handoffBody{}, "Body", treeHandoffFields, nil, "the bodies of an issue's handoffs", nil},
	{handoffV2{}, "Body", treeHandoffFields, nil, "include=body of GET /api/v2/issues/{key}/handoffs", nil},
	{model.IssueComponents{}, "Reason", treeUpSibling, nil, "the issue reads and the issue lists", nil},
	{displaymodel.Priority{}, "Description", treeSibling, nil, "the priority lists", nil},
	{displaymodel.PriorityAct{}, "Value", treeSibling, nil, "the priority history and acts", descriptionAct},
	{model.ArchitectureTreeComponent{}, "Prose", treeSibling, nil, "the architecture reads", nil},
	{model.ArchitectureTreeNone{}, "Reason", treeSibling, nil, "the architecture reads", nil},
	{displaymodel.RequirementCoverage{}, "Text", treeSibling, nil, "the coverage reads", nil},
	{displaymodel.Decision{}, "Text", treeSibling, nil, "the decisions reads", nil},
	{decisionEntry{}, "Text", treeSibling, nil, "the decisions read", nil},
	{decisionEntry{}, "Answer", treeSibling, nil, "the decisions read", nil},
	{displaymodel.CheckBlock{}, "Text", treeSibling, nil, "the results reads", nil},
	{displaymodel.CheckResult{}, "Observed", treeSibling, nil, "the results reads", nil},
	{displaymodel.IssueTreeNode{}, "Text", treeSibling, kindMode, "GET /api/v2/issues/{key}/tree", nil},
	{displaymodel.IssueTreeNode{}, "Attributes", treeAttributeFields, nil, "GET /api/v2/issues/{key}/tree", nil},
	{model.GraphNode{}, "Text", treeSibling, ownNodeMode, "the references reads", nil},
	{model.BlockPin{}, "Text", treeSibling, pinnedNodeMode, "the references reads", nil},
	{model.GraphExcerpt{}, "Text", treeSibling, edgeExcerptMode, "the references reads", nil},
	{model.ReferencedBy{}, "Excerpt", treeSibling, kindMode, "the artifact references reads", nil},
	{artifactReferenceV2{}, "Excerpt", treeSibling, kindMode, "GET /api/v2/artifacts/{id}/references", nil},
	{model.ReferenceLink{}, "Name", treeSibling, rowNodeMode, "the issue references reads", nil},
	{referenceLinkRead{}, "Name", treeSibling, rowNodeMode, "GET /api/v1/issues/{key}/references", nil},
	{displaymodel.MyReplyRow{}, "Subject", treeSibling, replyRowMode, "the caller's replies read", nil},
	{displaymodel.MyReplyReply{}, "FirstLine", treeSibling, replyLineMode, "the caller's replies read", nil},
	{personNode{}, "Title", treeSibling, kindMode, "GET /api/v1/people/{login}/nodes and GET /api/v2/nodes", nil},
	{displaymodel.SearchResult{}, "Snippet", treeSibling, kindMode, "the search reads", nil},
	{displaymodel.WriteSuggestion{}, "Snippet", treeSibling, kindMode, "the related reads", nil},
	{constraintRead{}, "Standard", treeSibling, nil, "the constraints read and its write", nil},
	{constraintRead{}, "Reference", treeSibling, nil, "the constraints read and its write", nil},
	{constraintRead{}, "Measurement", treeSibling, nil, "the constraints read and its write", nil},
	{constraintRead{}, "Value", treeSibling, nil, "the constraints read and its write", nil},
	{constraintRead{}, "TakenWhere", treeSibling, nil, "the constraints read and its write", nil},
	{goingRequest{}, "Words", treeSibling, nil, "the going requests' writes", nil},
	{goingrun.Run{}, "Words", treeSibling, nil, "GET /api/v2/going-runs/{id}", nil},
	{decisionEntry{}, "Selected", treeSiblingList, nil, "GET /api/v1/issues/{key}/decisions", nil},
	{decisionReading{}, "Text", treeSibling, nil, "GET /api/v1/issues/{key}/decisions", nil},
	{commentBodyV2{}, "Body", treeSibling, bodyMode, "GET /api/v2/comments/{id}/body", nil},
	{commentBodyBlockV2{}, "Text", treeSibling, bodyMode, "GET /api/v2/comments/{id}/body", nil},
	{report.Facts{}, "Body", treeHandoffFields, nil, "the run report reads and the workflow read", nil},
	{report.PlanTask{}, "Text", treeSibling, nil, "the workflow read's plan and the finished plans of a project", nil},
	{report.PlanTask{}, "RolePrompt", treeSibling, nil, "the workflow read's plan and the finished plans of a project", nil},
	{report.AttemptPlanTask{}, "Text", treeSibling, nil, "the workflow read's attempts", nil},
	{report.AttemptPlanTask{}, "RolePrompt", treeSibling, nil, "the workflow read's attempts", nil},
	{lensRead{}, "Verdict", treeSibling, nil, "GET /api/v1/lenses", nil},
	{lensFindingRead{}, "Text", treeSibling, nil, "GET /api/v1/lenses", nil},
	{lensReadKind{}, "Words", treeSibling, nil, "GET /api/v1/lenses", nil},
	{riskTexts{}, "Heading", treeSibling, nil, "GET /api/v1/lenses, the risk write and the pre-mortem conversion", nil},
	{riskTexts{}, "EarlyWarning", treeSibling, nil, "GET /api/v1/lenses, the risk write and the pre-mortem conversion", nil},
	{riskTexts{}, "Prevention", treeSibling, nil, "GET /api/v1/lenses, the risk write and the pre-mortem conversion", nil},
	{lensInvoked{}, "Verdict", treeSibling, nil, "the lens write", nil},
	{lensFinding{}, "Text", treeSibling, nil, "the lens and finding writes", nil},
	{PremortemLens{}, "Verdict", treeSibling, nil, "the pre-mortem conversion", nil},
	{lensKindRead{}, "Words", treeSibling, nil, "the block schema reads", nil},
	{lensKindSourceRead{}, "Standard", treeSibling, nil, "the block schema reads", nil},
	{lensKindSourceRead{}, "Reference", treeSibling, nil, "the block schema reads", nil},
	{displaymodel.ReferenceTarget{}, "Name", treeSibling, kindMode, "the reference targets reads", nameTreeTarget},
	{displaymodel.ReferenceTargetPin{}, "Text", treeSibling, nil, "a document block's historical text in the reference targets reads", nil},
	{model.Event{}, "Payload", treeEventEnvelope, nil, "the event logs", nil},
}

type plainTextField struct {
	row        any
	field, why string
}

const (
	plainIssueTitle   = "an issue's title is plain text"
	plainDocumentName = "a document's name is plain text"
	plainTaskGuidance = "it is taken out of the task's text or of an attribute, and text_tree draws the text"
	plainCutWords     = "it is plain words cut from a stored text: a section's heading or a table's cell"
	plainProgramWords = "a program writes it: a label, a cause, a description or a line of a log"
	plainUndrawn      = "no page draws it as Markdown"
)

var plainTextFields = []plainTextField{
	{model.Issue{}, "Title", plainIssueTitle},
	{model.IssueChild{}, "Title", plainIssueTitle},
	{model.IssueBlocker{}, "Title", plainIssueTitle},
	{displaymodel.IssueSummary{}, "Title", plainIssueTitle},
	{issueSummary{}, "Title", plainIssueTitle},
	{inboxIssue{}, "Title", plainIssueTitle},
	{issueMapHead{}, "Title", plainIssueTitle},
	{issueMapOutside{}, "Title", plainIssueTitle},
	{legionBoardCard{}, "Title", plainIssueTitle},
	{model.OpenAskIssue{}, "Title", plainIssueTitle},
	{model.PriorityIssue{}, "Title", plainIssueTitle},
	{model.SearchIssue{}, "Title", plainIssueTitle},
	{model.FinishedIssue{}, "Title", plainIssueTitle},
	{model.ArchitectureTreeIssue{}, "Title", plainIssueTitle},
	{model.ArchitectureTreeIssueRef{}, "Title", plainIssueTitle},
	{model.ArchitectureTreeNone{}, "Title", plainIssueTitle},
	{displaymodel.IssueTreeParent{}, "FirstLine", "it names the parent, whose own row carries the tree of its text"},
	{model.Artifact{}, "Name", plainDocumentName},
	{artifactV2{}, "Name", plainDocumentName},
	{documentSummary{}, "Name", plainDocumentName},
	{issueSummaryDocument{}, "Name", plainDocumentName},
	{inboxDocument{}, "Name", plainDocumentName},
	{model.OpenAskDocument{}, "Name", plainDocumentName},
	{model.MyReviewDocument{}, "Name", plainDocumentName},
	{model.SearchArtifact{}, "Name", plainDocumentName},
	{displaymodel.ReferenceTarget{}, "DocumentName", plainDocumentName},
	{displaymodel.Priority{}, "Title", "a priority's title is plain text"},
	{model.ArchitectureTreeComponent{}, "Title", "a component's title is plain text"},
	{decisionEntry{}, "Question", "the question of an entry is its text, and text_tree draws it"},
	{report.PlanTaskGuidance{}, "Skills", plainTaskGuidance},
	{report.PlanTaskGuidance{}, "Docs", plainTaskGuidance},
	{report.TaskSlot{}, "CancelReason", plainUndrawn},
	{issueCloseState{}, "Reason", plainUndrawn},
	{displaymodel.CheckResultSupersession{}, "Reason", plainUndrawn},
	{displaymodel.CheckResult{}, "Verdict", plainProgramWords},
	{displaymodel.Decision{}, "Heading", plainCutWords},
	{model.BlockTableCell{}, "Text", plainCutWords},
	{artifactSectionChange{}, "Heading", plainCutWords},
	{artifactSectionChange{}, "AfterHeading", plainCutWords},
	{model.CheckResultRetracted{}, "Reason", plainUndrawn},
	{model.CheckCI{}, "Line", plainProgramWords},
	{model.SpecCheckPredicate{}, "Verdict", plainProgramWords},
	{model.AskResolution{}, "DispatchWords", plainUndrawn},
	{displaymodel.SessionAnswerWithTrees{}, "DispatchWords", plainUndrawn},
	{askRewriteRead{}, "Reason", plainUndrawn},
	{askRewriteRead{}, "Instructions", plainUndrawn},
	{decisionEntry{}, "UncertaintyReason", plainUndrawn},
	{definitionRead{}, "Words", "the words as the person selected them"},
	{definitionAgent{}, "Question", plainUndrawn},
	{definitionAgent{}, "Answer", plainUndrawn},
	{reviewer.Definition{}, "Words", "the words as the person selected them"},
	{report.Receipt{}, "Reason", plainUndrawn},
	{report.Facts{}, "RatingReason", plainUndrawn},
	{report.StepRecord{}, "RatingReason", plainUndrawn},
	{model.PlanRating{}, "Reason", plainUndrawn},
	{report.Facts{}, "Verdict", plainProgramWords},
	{report.ReviewCheckReadiness{}, "Reason", plainProgramWords},
	{report.TaskCheck{}, "Reason", plainProgramWords},
	{wire.PendingEntry{}, "Reason", plainUndrawn},
	{wire.LauncherCredentialResp{}, "Reason", plainUndrawn},
	{issueCloseRecord{}, "Reason", plainUndrawn},
	{issueReadV2{}, "StartHoldReason", plainProgramWords},
	{agentStateRow{}, "MachineLabel", plainProgramWords},
	{forwardMergesResponse{}, "Reason", plainProgramWords},
	{GoingAction{}, "Description", plainProgramWords},
	{goingActionV2{}, "Description", plainProgramWords},
	{envoy.Session{}, "MachineLabel", plainProgramWords},
	{model.IssueRouteReach{}, "RouteStatusReason", plainProgramWords},
	{goingrun.Run{}, "StopReason", plainProgramWords},
	{deliveryrank.Unread{}, "Reason", plainProgramWords},
	{legion.RankUnread{}, "Reason", plainProgramWords},
	{legionBoardColumn{}, "Label", plainProgramWords},
	{legionBoardWaiting{}, "Reason", plainProgramWords},
	{mergeBotShadowDifferenceV2{}, "Reason", plainProgramWords},
	{mergeBotJournalEntryV2{}, "RefusedReason", plainProgramWords},
	{mergeBotStagingV2{}, "Verdict", plainProgramWords},
	{mergeBotTreeCheckV2{}, "Verdict", plainProgramWords},
	{newIssueSettings{}, "Label", plainProgramWords},
	{routeIndexEntry{}, "Description", plainProgramWords},
	{routeIndexV2Entry{}, "Description", plainProgramWords},
	{toolspec.ToolField{}, "Description", plainProgramWords},
	{searchRecordRead{}, "Words", "the words that a person typed into the search"},
	{searchRecordRead{}, "FallbackReason", plainProgramWords},
	{model.SpecCheckRunRead{}, "Reason", plainProgramWords},
	{specform.Finding{}, "Excerpt", "the words of a spec that its form check quotes, taken out as plain words"},
	{specFormUnread{}, "Line", "the line of a spec that its form check could not read, quoted as written"},
}

func TestATitleThatIsPlainTextHasNoTreeBesideIt(t *testing.T) {
	t.Parallel()
	for _, problem := range plainTextProblems(plainTextFields) {
		t.Error(problem)
	}
}

func plainTextProblems(fields []plainTextField) []string {
	var problems []string
	plain := map[reflect.Type]map[string]plainTextField{}
	unreached := map[string]bool{}
	for _, entry := range fields {
		row := reflect.TypeOf(entry.row)
		if plain[row] == nil {
			plain[row] = map[string]plainTextField{}
		}
		plain[row][entry.field] = entry
		unreached[row.String()+"."+entry.field] = true
	}
	for _, route := range (&server{}).routes() {
		shape := route.shape()
		bodies := []any{shape.Response}
		for _, answer := range shape.Also {
			bodies = append(bodies, answer.Body)
		}
		walked := map[reflect.Type]bool{}
		for _, body := range bodies {
			if body == nil {
				continue
			}
			walkAnswerObjects(reflect.TypeOf(body), walked, func(object reflect.Type, members map[string]reflect.StructField, holders map[string]reflect.Type) {
				for name, member := range members {
					entry, listed := plain[holders[name]][member.Name]
					if !listed {
						continue
					}
					delete(unreached, holders[name].String()+"."+member.Name)
					for _, tree := range []string{name + "_tree", name + "_trees"} {
						if _, beside := members[tree]; beside {
							problems = append(problems, fmt.Sprintf("%s %s answers %s beside %s of %s, but %s", route.Method, route.Pattern, tree, name, object, entry.why))
						}
					}
				}
			})
		}
	}
	for name := range unreached {
		problems = append(problems, "no route answers "+name+", which the list says stays plain")
	}
	sort.Strings(problems)
	return problems
}

var wordsThatNameAText = []string{
	"text", "body", "reason", "question", "answer", "description", "words", "prompt", "instructions", "verdict", "excerpt", "heading", "label", "line",
}

// TestEachTextOfAReadHasATreeOrAReason fails for a field of a read's answer that is named as a text
// is and stands neither in storedTextRegistry nor in plainTextFields, so a read cannot start to send
// a stored text without its tree unnoticed.
func TestEachTextOfAReadHasATreeOrAReason(t *testing.T) {
	t.Parallel()
	judged := map[string]bool{}
	judge := func(row any, field string) {
		holder := reflect.TypeOf(row)
		held, _ := holder.FieldByName(field)
		for _, position := range held.Index[:len(held.Index)-1] {
			holder = holder.Field(position).Type
			for holder.Kind() == reflect.Pointer {
				holder = holder.Elem()
			}
		}
		judged[holder.String()+"."+field] = true
	}
	for _, entry := range storedTextRegistry {
		judge(entry.row, entry.field)
	}
	for _, entry := range plainTextFields {
		judge(entry.row, entry.field)
	}
	unjudged := map[string]string{}
	for _, route := range (&server{}).routes() {
		read := route.Method + " " + route.Pattern
		if _, posted := storedTextReads[read]; route.Method != http.MethodGet && !posted {
			continue
		}
		shape := route.shape()
		bodies := []any{shape.Response}
		for _, answer := range shape.Also {
			bodies = append(bodies, answer.Body)
		}
		walked := map[reflect.Type]bool{}
		for _, body := range bodies {
			if body == nil {
				continue
			}
			walkAnswerObjects(reflect.TypeOf(body), walked, func(_ reflect.Type, members map[string]reflect.StructField, holders map[string]reflect.Type) {
				for name, member := range members {
					held := member.Type
					for held.Kind() == reflect.Pointer || held.Kind() == reflect.Slice {
						held = held.Elem()
					}
					field := holders[name].String() + "." + member.Name
					if held.Kind() == reflect.String && member.Tag.Get("enum") == "" && !judged[field] &&
						slices.Contains(wordsThatNameAText, name[strings.LastIndexByte(name, '_')+1:]) {
						unjudged[field] = read
					}
				}
			})
		}
	}
	for _, field := range slices.Sorted(maps.Keys(unjudged)) {
		t.Errorf("%s answers %s, which has no entry in storedTextRegistry and no reason in plainTextFields", unjudged[field], field)
	}
}

func walkAnswerObjects(row reflect.Type, walked map[reflect.Type]bool, visit func(reflect.Type, map[string]reflect.StructField, map[string]reflect.Type)) {
	switch row.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		walkAnswerObjects(row.Elem(), walked, visit)
		return
	case reflect.Struct:
	default:
		return
	}
	if walked[row] {
		return
	}
	walked[row] = true
	members, holders := map[string]reflect.StructField{}, map[string]reflect.Type{}
	var flatten func(reflect.Type)
	flatten = func(holder reflect.Type) {
		for holder.Kind() == reflect.Pointer {
			holder = holder.Elem()
		}
		if holder.Kind() != reflect.Struct {
			return
		}
		for position := range holder.NumField() {
			field := holder.Field(position)
			if field.Anonymous && field.Tag.Get("json") == "" {
				flatten(field.Type)
				continue
			}
			if name, encoded := jsonName(field); encoded {
				members[name], holders[name] = field, holder
			}
		}
	}
	flatten(row)
	visit(row, members, holders)
	for _, member := range members {
		walkAnswerObjects(member.Type, walked, visit)
	}
}

func storedTextIndex(t *testing.T) map[reflect.Type]map[string]storedTextField {
	t.Helper()
	index := map[reflect.Type]map[string]storedTextField{}
	for _, entry := range storedTextRegistry {
		row := reflect.TypeOf(entry.row)
		if _, held := row.FieldByName(entry.field); !held {
			t.Fatalf("the registry names %s.%s, which that type does not hold", row, entry.field)
		}
		if index[row] == nil {
			index[row] = map[string]storedTextField{}
		}
		index[row][entry.field] = entry
	}
	return index
}

const (
	listStep = "[]"
	mapStep  = "{}"
)

type storedTextPath struct {
	steps []string
	entry storedTextField
}

func (p storedTextPath) at() string { return strings.Join(p.steps, ".") }

func jsonName(field reflect.StructField) (string, bool) {
	if field.PkgPath != "" && !field.Anonymous {
		return "", false
	}
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	switch name {
	case "-":
		return "", false
	case "":
		return field.Name, true
	}
	return name, true
}

func walkStoredTexts(row reflect.Type, steps []string, index map[reflect.Type]map[string]storedTextField, walking map[reflect.Type]bool, found *[]storedTextPath) {
	for row.Kind() == reflect.Pointer {
		row = row.Elem()
	}
	switch row.Kind() {
	case reflect.Slice, reflect.Array:
		walkStoredTexts(row.Elem(), append(steps, listStep), index, walking, found)
		return
	case reflect.Map:
		walkStoredTexts(row.Elem(), append(steps, mapStep), index, walking, found)
		return
	case reflect.Struct:
	default:
		return
	}
	if walking[row] {
		return
	}
	walking[row] = true
	defer delete(walking, row)
	for position := range row.NumField() {
		field := row.Field(position)
		name, encoded := jsonName(field)
		if !encoded {
			continue
		}
		at := steps
		if field.Anonymous && field.Tag.Get("json") == "" {
			walkStoredTexts(field.Type, at, index, walking, found)
			continue
		}
		at = append(slices.Clone(steps), name)
		if entry, registered := index[row][field.Name]; registered {
			*found = append(*found, storedTextPath{steps: at, entry: entry})
			continue
		}
		walkStoredTexts(field.Type, at, index, walking, found)
	}
}

func storedTextPathsOf(route apiRoute, index map[reflect.Type]map[string]storedTextField) []storedTextPath {
	shape := route.shape()
	bodies := []any{shape.Response}
	for _, answer := range shape.Also {
		bodies = append(bodies, answer.Body)
	}
	var found []storedTextPath
	for _, body := range bodies {
		if body == nil {
			continue
		}
		walkStoredTexts(reflect.TypeOf(body), nil, index, map[reflect.Type]bool{}, &found)
	}
	seen := map[string]bool{}
	paths := make([]storedTextPath, 0, len(found))
	for _, path := range found {
		if key := path.at(); !seen[key] {
			seen[key] = true
			paths = append(paths, path)
		}
	}
	sort.Slice(paths, func(left, right int) bool { return paths[left].at() < paths[right].at() })
	return paths
}

func (p storedTextPath) treeMember() string {
	last := p.steps[len(p.steps)-1]
	switch p.entry.form {
	case treeSiblingList:
		return last + "_trees"
	case treeUpSibling:
		return p.steps[len(p.steps)-2] + "_" + last + "_tree"
	case treeHandoffFields:
		return "field_trees"
	case treeEventEnvelope:
		return "trees"
	case treeAttributeFields:
		return "attribute_trees"
	}
	return last + "_tree"
}

func (p storedTextPath) schemaPath() string {
	above := p.steps[:len(p.steps)-1]
	if p.entry.form == treeUpSibling {
		above = p.steps[:len(p.steps)-2]
	}
	steps := make([]string, 0, len(above)+2)
	for _, step := range above {
		switch step {
		case listStep:
			steps = append(steps, "0")
		case mapStep:
			steps = append(steps, "value")
		default:
			steps = append(steps, step)
		}
	}
	steps = append(steps, p.treeMember())
	switch p.entry.form {
	case treeSiblingList:
		steps = append(steps, "0")
	case treeHandoffFields, treeAttributeFields:
		steps = append(steps, "value")
	}
	return strings.Join(steps, ".")
}

func eachPlace(value any, steps []string, at int, above, holder map[string]any, visit func(above, holder map[string]any, value any)) {
	if at == len(steps) {
		visit(above, holder, value)
		return
	}
	switch steps[at] {
	case listStep:
		items, _ := value.([]any)
		for _, item := range items {
			eachPlace(item, steps, at+1, above, holder, visit)
		}
	case mapStep:
		values, _ := value.(map[string]any)
		for _, name := range sortedMembers(values) {
			eachPlace(values[name], steps, at+1, above, holder, visit)
		}
	default:
		object, isObject := value.(map[string]any)
		if !isObject {
			return
		}
		child, held := object[steps[at]]
		if !held {
			return
		}
		eachPlace(child, steps, at+1, holder, object, visit)
	}
}

func sortedMembers(values map[string]any) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

type storedTextRead struct {
	target string
	also   []string
	body   any
	why    string
}

const workflowStoredTextRead = "GET /api/v2/issues/{key}/workflow"

const (
	relatedRead         = "POST /api/v1/projects/{key}/related"
	relatedSearchesRead = "POST /api/v2/projects/{key}/related-searches"
)

var relatedAsked = map[string]any{
	"title": "The ledger and the rows of its page",
	"text":  "Which ledger posts each row, and which ledger does the page draw its rows from?",
}

var storedTextReads = map[string]storedTextRead{
	workflowStoredTextRead: {
		also: []string{"/api/v2/issues/$plannedIssue/workflow"},
		why:  "the drive's plan is the default steps, whose tasks have no words of a document",
	},
	relatedRead: {
		target: "/api/v1/projects/$project/related",
		body:   relatedAsked,
		why:    "a read served over POST, which the read drive's registry of GET rows does not hold",
	},
	relatedSearchesRead: {
		target: "/api/v2/projects/$project/related-searches",
		body:   relatedAsked,
		why:    "a read served over POST, which the read drive's registry of GET rows does not hold",
	},
	"GET /api/v1/agents/{session_id}/answers": {
		also: []string{"/api/v1/agents/$session/answers?after=$answersCursor"},
		why:  "an after read answers what changed since an earlier read's cursor, which the walk takes before one answer it writes",
	},
	"GET /api/v1/references": {
		also: []string{"/api/v1/references?to=$runRef"},
		why:  "a run target answers the run's whole words at node.text",
	},
	"GET /api/v2/references": {
		also: []string{"/api/v2/references?to=$runRef"},
		why:  "a run target answers the run's whole words at node.text",
	},
	"GET /api/v2/asks": {
		also: []string{
			"/api/v2/asks?project=$project&include=thread&limit=10&state=answered",
			"/api/v2/asks?project=$project&include=thread&limit=10&state=resolved",
			"/api/v2/asks?project=$project&include=thread&limit=10&state=all",
		},
		why: "an answered or resolved ask carries its answer, its thread's answers and its resolution's reason, which no open ask does",
	},
	"GET /api/v2/issues/{key}/tree": {
		also: []string{"/api/v2/issues/$issue/tree?kind=issue", "/api/v2/issues/$issue/tree?view=plan"},
		why:  "issue children and the Plan view answer stored titles and plan blocks through their own reads",
	},
	"GET /api/v1/projects/{key}/related": {
		target: "/api/v1/projects/$project/related?title=The+ledger+and+the+rows+of+its+page" +
			"&text=Which+ledger+posts+each+row%2C+and+which+ledger+does+the+page+draw+its+rows+from%3F",
		why: "the drive reads the related check of a project with no work at all, which offers no item",
	},
	"GET /api/v1/comments/{id}": {also: []string{"/api/v1/comments/$blockReply", "/api/v1/comments/$pieceReply", "/api/v1/comments/$suggestion"},
		why: "the drive names a thread root, which answers no reply_block and suggests no replacement"},
	"GET /api/v2/comments/{id}": {also: []string{
		"/api/v2/comments/$blockReply?include=blocks", "/api/v2/comments/$footerComment?include=blocks",
		"/api/v2/comments/$pieceComment?include=blocks", "/api/v2/comments/$pieceReply", "/api/v2/comments/$suggestion",
	}, why: "the drive names a thread root, which answers no reply_block and suggests no replacement, and a comment that carries no footer"},
	"GET /api/v1/issues/{key}/messages/{id}": {also: []string{"/api/v1/issues/$issue/messages/$blockReplyMessage"},
		why: "the drive names a thread root, which answers no reply_block"},
	"GET /api/v1/comments/{id}/blocks": {also: []string{"/api/v1/comments/$footerComment/blocks", "/api/v1/comments/$pieceComment/blocks"},
		why: "the drive names a comment whose body holds no HTML and no U+FEFF, which reads alike in both modes and as a whole text or a piece"},
	"GET /api/v1/comments/{id}/history": {also: []string{"/api/v1/comments/$footerComment/history"},
		why: "the drive names a corrected comment whose kept body holds no HTML, which reads alike in both modes"},
	"GET /api/v2/comments/{id}/corrections": {also: []string{"/api/v2/comments/$footerComment/corrections"},
		why: "the drive names a corrected comment whose kept body holds no HTML, which reads alike in both modes"},
	"GET /api/v2/comments/{id}/body": {also: []string{"/api/v2/comments/$footerComment/body", "/api/v2/comments/$pieceComment/body"},
		why: "the drive names a comment whose body holds no HTML and no U+FEFF, which reads alike in both modes and as a whole text or a piece"},
	"GET /api/v1/issues/{key}/decisions": {also: []string{"/api/v1/issues/$issue/decisions?view=spec-marks"},
		why: "the drive reads every decision, and the view of the spec's marks answers its entries through a read of its own"},
	"GET /api/v1/issues/{key}/events": {also: []string{"/api/v1/issues/$closedIssue/events"},
		why: "the drive names an issue that stands open and was created with no reason for its components"},
	"GET /api/v2/issues/{key}/events": {also: []string{"/api/v2/issues/$closedIssue/events"},
		why: "the drive names an issue that stands open and was created with no reason for its components"},
	"GET /api/v1/asks/{id}": {also: []string{"/api/v1/asks/$resolvedAsk"}, why: "the drive names an answered ask, which carries no resolution"},
	"GET /api/v2/asks/{id}": {also: []string{"/api/v2/asks/$resolvedAsk?include=thread"}, why: "the drive names an answered ask, which carries no resolution"},
	"GET /api/v1/issues/{key}/references": {also: []string{"/api/v1/issues/$issue/references?direction=out", "/api/v1/issues/$issue/references?direction=in"},
		why: "the drive reads the whole closure, and a page of one direction alone answers its rows as items"},
	"GET /api/v2/artifacts/{id}/references": {also: []string{"/api/v2/artifacts/$spec/references"},
		why: "the drive reads direction=out, whose rows are cited items and carry no excerpt"},
	"GET /api/v1/issues": {also: []string{"/api/v1/issues?advances=$priority"},
		why: "the drive reads the listing of a project, and a listing of one priority's issues is answered by a read of its own"},
	"GET /api/v2/issues": {also: []string{"/api/v2/issues?advances=$priority&limit=50"},
		why: "the drive reads the listing of a project, and a page of one priority's issues takes its keys from the stored membership"},
	"GET /api/v1/lenses": {also: []string{"/api/v1/lenses?on=$specRef", "/api/v1/lenses?on=$lensRef", "/api/v1/lenses?on=$premortemRef"},
		why: "the drive reads the lenses on the issue, and the seed's stand on the spec"},
	"GET /api/v2/lenses": {also: []string{"/api/v2/lenses?on=$specRef", "/api/v2/lenses?on=$lensRef", "/api/v2/lenses?on=$premortemRef", "/api/v2/lenses?chain=$lensRef"},
		why: "the drive reads the lenses on the issue, and the seed's stand on the spec"},
	"GET /api/v1/reference-targets": {also: []string{"/api/v1/reference-targets?ref=$lensRef&ref=$riskRef&ref=$constraintRef&ref=$specRef%23b-r1%40v1",
		"/api/v1/reference-targets?ref=$issueRef%2Fask%2F$ask&ref=$issueRef%2Fcomment%2F$comment&ref=$issueRef%2Fmessage%2F$message&ref=$resultRef&ref=$runRef",
		"/api/v1/reference-targets?ref=$issueRef&ref=$specRef&ref=$specRef%23b-r1&ref=$componentRef"},
		why: "the drive names an issue and a document, whose names carry no tree"},
	"GET /api/v2/reference-targets": {also: []string{"/api/v2/reference-targets?ref=$lensRef&ref=$riskRef&ref=$constraintRef&ref=$specRef%23b-r1%40v1",
		"/api/v2/reference-targets?ref=$issueRef%2Fask%2F$ask&ref=$issueRef%2Fcomment%2F$comment&ref=$issueRef%2Fmessage%2F$message&ref=$resultRef&ref=$runRef",
		"/api/v2/reference-targets?ref=$issueRef&ref=$specRef&ref=$specRef%23b-r1&ref=$componentRef"},
		why: "the drive names an issue and a document, whose names carry no tree"},
}

var variantKeys = []string{"include", "order", "thread", "blocks"}

var shapeVariants = map[string][]readVariant{
	"GET /api/v1/issues": {{name: "limit=50", query: "limit=50"}},
}

type readVariant struct {
	name  string
	query string
}

func variantsOf(route apiRoute, cut string) []readVariant {
	variants := []readVariant{{name: "as the target asks"}}
	if params := route.shape().Params; params != nil {
		shape := reflect.TypeOf(params)
		for shape.Kind() == reflect.Pointer {
			shape = shape.Elem()
		}
		for position := range shape.NumField() {
			field := shape.Field(position)
			key, _, _ := strings.Cut(field.Tag.Get("query"), ",")
			if !slices.Contains(variantKeys, key) {
				continue
			}
			values := strings.Split(field.Tag.Get("enum"), ",")
			if field.Tag.Get("enum") == "" {
				if field.Type.Kind() != reflect.Bool {
					continue
				}
				values = []string{"true"}
			}
			for _, value := range values {
				variants = append(variants, readVariant{name: key + "=" + value, query: key + "=" + url.QueryEscape(value)})
			}
		}
	}
	variants = append(variants, shapeVariants[route.Method+" "+route.Pattern]...)
	if route.Method == http.MethodGet && route.Read.AsOf == asOfAnswers {
		variants = append(variants, readVariant{name: "as_of=" + cut, query: "as_of=" + url.QueryEscape(cut)})
	}
	return variants
}

func withQuery(target, query string) string {
	if query == "" {
		return target
	}
	if strings.Contains(target, "?") {
		return target + "&" + query
	}
	return target + "?" + query
}

// TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader walks every GET route of the
// table under /api/v1 and /api/v2, and the two reads served over POST, for the paths at which a
// stored text of the registry stands in the Go type the route answers. For each such path, on each
// variant of the read: the emitted document of that version declares the tree beside it, a request
// carrying `Dispatch-Trees: 1` is answered the tree pmdoc.DisplayJSON makes of exactly the text
// beside it, and a request without the header is answered no tree at all.
//
// It fails naming a route and a path that no variant's answer holds as a non-empty text, and an
// event's text that an issue's event log does not hold (loggedEventTexts), so a seed that misses a
// record cannot hide a route or an event.
func TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	index := storedTextIndex(t)

	world := newStoredTextWorld(t)
	world.values["answersCursor"] = world.answersCursorBeforeAnAnswer(t)
	cut := world.cut(t)
	atTheCut, err := asof.ParseCut(cut)
	if err != nil {
		t.Fatalf("read the walk's cut %q: %v", cut, err)
	}
	fillTextVersionsPast(t, world.raw, atTheCut)
	documents := map[apiVersion]map[string]any{}
	for _, version := range openAPIVersions {
		tree, _ := readOpenAPITreeOf(t, version)
		documents[version], _ = tree.(map[string]any)
	}

	routes, reads := 0, 0
	for _, route := range (&server{}).routes() {
		name := route.Method + " " + route.Pattern
		if route.Method != http.MethodGet && name != relatedRead && name != relatedSearchesRead {
			continue
		}
		paths := storedTextPathsOf(route, index)
		if len(paths) == 0 {
			continue
		}
		routes++
		read := storedTextReads[name]
		if read.target == "" {
			drive, held := readRowDrives[name]
			if !held {
				t.Errorf("%s answers registered stored text but has no request target", name)
				continue
			}
			read.target = drive.target
			if drive.stepReportTarget != "" {
				read.also = append(slices.Clone(read.also), drive.stepReportTarget)
			}
		}
		targets := make([]string, 0, 1+len(read.also))
		for _, at := range append([]string{read.target}, read.also...) {
			targets = append(targets, world.fill(t, at))
		}
		t.Run(name, func(t *testing.T) {
			reads += world.driveStoredText(t, route, targets, read.body, paths, documents[route.Version], cut)
		})
	}
	t.Logf("walked %d routes that answer stored text, in %d readings", routes, reads)
}

var loggedEventTexts = []string{
	"artifact.approved payload.reason",
	"artifact.changes_requested payload.reason",
	"artifact.renamed payload.artifact.approval.reason",
	"ask.answered payload.answer.selected.0",
	"comment.created payload.reply_block.text",
	"issue.closed payload.components.reason",
	"issue.created payload.components.reason",
	"issue.updated payload.components.reason",
	"message.answered payload.reply_block.text",
	"message.answered payload.reply_body",
}

func (w *driveWorld) driveStoredText(t *testing.T, route apiRoute, targets []string, body any, paths []storedTextPath, document map[string]any, cut string) int {
	t.Helper()
	name := route.Method + " " + route.Pattern
	for _, path := range paths {
		if path.noReadFills(name) {
			continue
		}
		t.Run("the document declares the tree of "+path.at(), func(t *testing.T) {
			requireTreeInRouteSchema(t, document, route.Method, route.Pattern, path.schemaPath(), path.entry.form != treeEventEnvelope)
		})
	}
	held := map[string]bool{}
	namedPlain, logged := map[string]bool{}, map[string]bool{}
	readings := 0
	for _, target := range targets {
		for _, variant := range variantsOf(route, cut) {
			at := withQuery(target, variant.query)
			bare := w.storedTextAnswer(t, route, at, body, false)
			if bare.Code != http.StatusOK {
				t.Errorf("%s %s (%s) answered %d, so this variant reads nothing: %s", route.Method, at, variant.name, bare.Code, cutBody(bare.Body.String()))
				continue
			}
			if name == "GET /api/v1/issues/{key}" || name == "GET /api/v2/issues/{key}" || name == "GET /api/v2/issues/{key}/tree" {
				requireNoTrees(t, name+" "+at+" ("+variant.name+")", bare)
			}
			carried := w.storedTextAnswer(t, route, at, body, true)
			if carried.Code != http.StatusOK {
				t.Errorf("%s %s (%s) answered %d under the header and %d without it: %s",
					route.Method, at, variant.name, carried.Code, bare.Code, cutBody(carried.Body.String()))
				continue
			}
			readings++
			if strings.HasSuffix(route.Pattern, "/reference-targets") {
				readPlainTargetNames(t, name+" "+at, carried, namedPlain)
			}
			if name == workflowStoredTextRead {
				requireWorkflowTreeVariant(t, bare, carried, paths)
			}
			for _, path := range paths {
				texts := readStoredTexts(t, carried, path)
				if len(texts) > 0 {
					held[path.at()] = true
				}
				t.Logf("%s %s (%s) %s: %d stored texts", name, at, variant.name, path.at(), len(texts))
				for _, text := range texts {
					text.check(t, name+" ("+variant.name+")", path)
					for member := range text.want {
						logged[text.event+" "+member] = true
					}
				}
				for _, bareText := range readStoredTexts(t, bare, path) {
					if bareText.tree != nil || len(bareText.trees) != 0 {
						t.Errorf("%s (%s) carries %s of %s without the header: %s %v",
							name, variant.name, path.treeMember(), path.at(), bareText.tree, bareText.trees)
					}
				}
			}
		}
	}
	if strings.HasSuffix(route.Pattern, "/reference-targets") {
		for kind, why := range targetNamesWithoutATree {
			if !namedPlain[kind] {
				t.Errorf("%s was read for no target of kind %s, whose name carries no tree (%s)", name, kind, why)
			}
		}
	}
	if strings.HasSuffix(route.Pattern, "/issues/{key}/events") {
		for _, text := range loggedEventTexts {
			if !logged[text] {
				t.Errorf("%s answered no event holding %s: the seed holds no such event", name, text)
			}
		}
	}
	for _, path := range paths {
		why, exempt := noTextAtPath[name][path.at()]
		if !exempt && strings.HasSuffix(path.at(), "replies.[].suggestion.replace_with") {
			why, exempt = noSuggestionInAReply, true
		}
		switch {
		case held[path.at()] && exempt:
			t.Errorf("%s answers %s (%s) filled, and noTextAtPath exempts it (%s): take that entry off",
				name, path.at(), path.entry.reads, why)
		case held[path.at()], path.noReadFills(name):
		case exempt:
			t.Logf("%s answers %s (%s), which no record of the seed fills: %s", name, path.at(), path.entry.reads, why)
		default:
			t.Errorf("%s answers %s (%s) and no variant's answer held a text there: the seed holds no such record",
				name, path.at(), path.entry.reads)
		}
	}
	return readings
}

func readPlainTargetNames(t *testing.T, read string, response *httptest.ResponseRecorder, namedPlain map[string]bool) {
	t.Helper()
	for _, target := range referenceTargetMembers(t, response) {
		why, plain := targetNamesWithoutATree[target.Kind]
		if !plain || target.Gone {
			continue
		}
		namedPlain[target.Kind] = true
		if target.NameTree != nil {
			t.Errorf("%s gives the target %s a name_tree, and %s", read, target.Ref, why)
		}
	}
}

func requireWorkflowTreeVariant(t *testing.T, bare, carried *httptest.ResponseRecorder, paths []storedTextPath) {
	t.Helper()
	for _, response := range []*httptest.ResponseRecorder{bare, carried} {
		var varies bool
		for _, line := range response.Header().Values("Vary") {
			for _, field := range strings.Split(line, ",") {
				varies = varies || strings.EqualFold(strings.TrimSpace(field), displayTreesHeader)
			}
		}
		if !varies {
			t.Errorf("workflow Vary = %v, want %s", response.Header().Values("Vary"), displayTreesHeader)
		}
	}
	plain := decodeBody[map[string]any](t, bare)
	shaped := decodeBody[map[string]any](t, carried)
	for _, path := range paths {
		member := path.treeMember()
		steps := append(slices.Clone(path.steps[:len(path.steps)-1]), member)
		eachPlace(plain, steps, 0, nil, nil, func(_, _ map[string]any, _ any) {
			t.Errorf("workflow answers %s without the header", strings.Join(steps, "."))
		})
		eachPlace(shaped, steps, 0, nil, nil, func(_, holder map[string]any, value any) {
			field := path.steps[len(path.steps)-1]
			switch path.entry.form {
			case treeSiblingList:
				labels, _ := holder[field].([]any)
				trees, _ := value.([]any)
				if len(labels) == 0 || len(trees) != len(labels) {
					t.Errorf("workflow answers %s with %d trees for %d visible labels", strings.Join(steps, "."), len(trees), len(labels))
				}
			case treeSibling:
				if memberString(holder, field) == "" {
					t.Errorf("workflow answers %s with no visible text", strings.Join(steps, "."))
				}
			}
			delete(holder, member)
		})
	}
	if !reflect.DeepEqual(plain, shaped) {
		t.Errorf("the workflow header changes more than the display trees: %v", memberDifferences("", plain, shaped, nil))
	}
}

func (w *driveWorld) storedTextAnswer(t *testing.T, route apiRoute, target string, body any, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	var request *http.Request
	if strings.Contains(route.Pattern, "{session_id}") || readRowDrives[route.Method+" "+route.Pattern].provenSession {
		request = w.caller.presenting(t, route.Method, target, w.writer, body)
	} else {
		request = newDispatchRequest(t, route.Method, target, body, drivePerson)
	}
	if trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	if route.Method != http.MethodGet {
		request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("stored-text-%d", storedTextReadings.Add(1)))
	}
	return w.rig.serve(request)
}

type storedTextPlace struct {
	text        string
	tree        json.RawMessage
	mode        pmdoc.DisplayMode
	piece       bool
	trees, want map[string]json.RawMessage
	where       string
	event       string
}

var textsNoReadFills = map[reflect.Type][]string{
	reflect.TypeOf(model.GraphNode{}): {"Text"},
	reflect.TypeOf(model.BlockPin{}):  {"Text"},
}

var readsNeverFill = map[string]bool{noTextOnACitedDocument: true}

var nodeTextsAReadFills = map[string][]string{
	"GET /api/v1/references":             {"node.text"},
	"GET /api/v2/references":             {"node.text"},
	"GET /api/v1/issues/{key}/decisions": {"entries.[].shaped.[].to.text", "decisions.[].links.[].to.text"},
	"GET /api/v2/issues/{key}/decisions": {"items.[].links.[].to.text"},
}

func (path storedTextPath) noReadFills(route string) bool {
	if slices.Contains(nodeTextsAReadFills[route], path.at()) {
		return false
	}
	return slices.Contains(textsNoReadFills[reflect.TypeOf(path.entry.row)], path.entry.field) ||
		readsNeverFill[noTextAtPath[route][path.at()]]
}

const (
	noDocumentInAConversation = "an agent's conversation holds files and images alone " +
		"(agent_artifacts.go's agentOwnsFilesOnly, refused by artifacts.go), " +
		"and a markdown, an approval and an ask block are a document's"
	noBlockAboveARoot = "the rows are thread roots, which reply to nothing, and a reply_block is the block the " +
		"post it replies to holds (hydrateThreadReplyBlocks, from in_reply_to_block)"
	noSuggestionInAReply = "a write that replies, to a comment or in an ask's thread, may suggest no replacement (comment_create.go)"
	noAnswerOnAnOpenAsk  = "the rows are open asks, which have neither an answer nor a resolution " +
		"(inboxsql.AskOpenOf, and inbox_queries.go's shapeAskThread leaves Answers empty)"
	noThreadOnTheseAsks = "these ask rows carry no thread: specOpenQuestions (decisions.go) sets none, and " +
		"openIssueAsksV2 (v2_issues.go) completes its rows with thread false (completeAsksV2)"
	noRewriteOnTheseAsks = "these ask rows carry no rewrite: specOpenQuestions (decisions.go) attaches none, " +
		"where the ask reads a person is shown queue it (queueAskReadDetails, loadAskReadDetails), " +
		"/api/v2's decisions read among them"
	noTextOnACitedDocument = "the document row is built from its artifact columns alone " +
		"(newArtifactV2 through loadReferenceRowsV2, refs.Outgoing and loadArtifactsByRefKey), " +
		"which read no approval, and a markdown and its asks are include=text's (artifactRowsV2)"
	noSnippetAcrossProjects = "other_projects holds the answered questions of the other projects alone " +
		"(relatedOtherProjects reads asks), and an ask suggestion carries its state and no snippet " +
		"(suggestions.go, suggestionFromResult)"
	noTextOnTheIssuesDocuments = "the issue read builds its document rows with no include " +
		"(v2_issues.go, artifactRowsV2 with artifactV2Include{}), and a markdown and its asks are include=text's"
	noBlockAboveABroadcastCopy = "each recipient's message is the copy the broadcast sent, which replies to " +
		"nothing (broadcasts.go, which writes every copy with no in_reply_to)"
	noBlockAboveAThreadRead = "the read answers the thread's root whatever message its path names " +
		"(readableThreadAs, `select id::text from thread where in_reply_to is null`), and a root replies to nothing"
)

var noTextAtPath = map[string]map[string]string{
	"GET /api/v1/agents/{session_id}/artifacts":        {"[].approval.reason": noDocumentInAConversation},
	"GET /api/v1/agents/{session_id}/artifacts/{slug}": {"approval.reason": noDocumentInAConversation},
	"GET /api/v2/agents/{session_id}/artifacts": {
		"items.[].approval.reason":  noDocumentInAConversation,
		"items.[].markdown":         noDocumentInAConversation,
		"items.[].asks.[].answer":   noDocumentInAConversation,
		"items.[].asks.[].selected": noDocumentInAConversation,
	},
	"GET /api/v1/agents/{session_id}/messages": {"[].message.reply_block.text": noBlockAboveARoot},
	"GET /api/v2/agents/{session_id}/messages": {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v1/issues/{key}/messages": {
		"[].message.reply_block.text":         noBlockAboveARoot,
		"threads.[].message.reply_block.text": noBlockAboveARoot,
	},
	"GET /api/v2/issues/{key}/messages": {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v1/messages/{id}":         {"message.reply_block.text": noBlockAboveAThreadRead},
	"GET /api/v2/messages/{id}":         {"reply_block.text": noBlockAboveAThreadRead},
	"GET /api/v1/issues/{key}/comments": {"threads.[].comment.reply_block.text": noBlockAboveARoot},
	"GET /api/v1/broadcasts/{id}":       {"recipients.[].message.reply_block.text": noBlockAboveABroadcastCopy},
	"GET /api/v2/broadcasts/{id}":       {"recipients.[].message.reply_block.text": noBlockAboveABroadcastCopy},
	"GET /api/v1/inbox": {
		"[].answer.selected":            noAnswerOnAnOpenAsk,
		"[].answer.text":                noAnswerOnAnOpenAsk,
		"[].resolution.reason":          noAnswerOnAnOpenAsk,
		"[].thread.answers.[].selected": noAnswerOnAnOpenAsk,
		"[].thread.answers.[].text":     noAnswerOnAnOpenAsk,
	},
	"GET /api/v2/me/inbox": {
		"items.[].ask.answer.selected":            noAnswerOnAnOpenAsk,
		"items.[].ask.answer.text":                noAnswerOnAnOpenAsk,
		"items.[].ask.resolution.reason":          noAnswerOnAnOpenAsk,
		"items.[].ask.thread.answers.[].selected": noAnswerOnAnOpenAsk,
		"items.[].ask.thread.answers.[].text":     noAnswerOnAnOpenAsk,
	},
	"GET /api/v1/issues/{key}": {
		"open_asks.[].answer.selected":   noAnswerOnAnOpenAsk,
		"open_asks.[].answer.text":       noAnswerOnAnOpenAsk,
		"open_asks.[].resolution.reason": noAnswerOnAnOpenAsk,
	},
	"GET /api/v2/issues/{key}": {
		"open_asks.[].answer.selected":                                 noAnswerOnAnOpenAsk,
		"open_asks.[].answer.text":                                     noAnswerOnAnOpenAsk,
		"open_asks.[].resolution.reason":                               noAnswerOnAnOpenAsk,
		"open_asks.[].thread.answers.[].selected":                      noThreadOnTheseAsks,
		"open_asks.[].thread.answers.[].text":                          noThreadOnTheseAsks,
		"open_asks.[].thread.edits.[].previous.options.[].description": noThreadOnTheseAsks,
		"open_asks.[].thread.edits.[].previous.options.[].label":       noThreadOnTheseAsks,
		"open_asks.[].thread.edits.[].previous.question":               noThreadOnTheseAsks,
		"open_asks.[].thread.replies.[].body":                          noThreadOnTheseAsks,
		"open_asks.[].thread.replies.[].reply_block.text":              noThreadOnTheseAsks,
		"artifacts.[].markdown":                                        noTextOnTheIssuesDocuments,
		"artifacts.[].asks.[].answer":                                  noTextOnTheIssuesDocuments,
		"artifacts.[].asks.[].selected":                                noTextOnTheIssuesDocuments,
	},
	"GET /api/v1/issues/{key}/decisions": {
		"open_questions.[].answer.selected":                                 noAnswerOnAnOpenAsk,
		"open_questions.[].answer.text":                                     noAnswerOnAnOpenAsk,
		"open_questions.[].resolution.reason":                               noAnswerOnAnOpenAsk,
		"open_questions.[].rewrite.original.body":                           noRewriteOnTheseAsks,
		"open_questions.[].rewrite.original.options.[].description":         noRewriteOnTheseAsks,
		"open_questions.[].rewrite.original.options.[].label":               noRewriteOnTheseAsks,
		"open_questions.[].thread.answers.[].selected":                      noThreadOnTheseAsks,
		"open_questions.[].thread.answers.[].text":                          noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].description": noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].label":       noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.question":               noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].body":                          noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].reply_block.text":              noThreadOnTheseAsks,
	},
	"GET /api/v2/issues/{key}/decisions": {
		"open_questions.[].answer.selected":                                 noAnswerOnAnOpenAsk,
		"open_questions.[].answer.text":                                     noAnswerOnAnOpenAsk,
		"open_questions.[].resolution.reason":                               noAnswerOnAnOpenAsk,
		"open_questions.[].thread.answers.[].selected":                      noThreadOnTheseAsks,
		"open_questions.[].thread.answers.[].text":                          noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].description": noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].label":       noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.question":               noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].body":                          noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].reply_block.text":              noThreadOnTheseAsks,
	},
	"GET /api/v1/issues/{key}/references": {"members.[].artifact.approval.reason": noTextOnACitedDocument},
	"GET /api/v2/issues/{key}/references": {
		"items.[].artifact.approval.reason":  noTextOnACitedDocument,
		"items.[].artifact.markdown":         noTextOnACitedDocument,
		"items.[].artifact.asks.[].answer":   noTextOnACitedDocument,
		"items.[].artifact.asks.[].selected": noTextOnACitedDocument,
	},
	"GET /api/v1/artifacts/{id}/references": {"outgoing.[].artifact.approval.reason": noTextOnACitedDocument},
	"GET /api/v2/artifacts/{id}/references": {
		"items.[].artifact.approval.reason":  noTextOnACitedDocument,
		"items.[].artifact.markdown":         noTextOnACitedDocument,
		"items.[].artifact.asks.[].answer":   noTextOnACitedDocument,
		"items.[].artifact.asks.[].selected": noTextOnACitedDocument,
	},
	"GET /api/v1/projects/{key}/related": {
		"other_projects.[].snippet": noSnippetAcrossProjects,
	},
	relatedRead: {
		"other_projects.[].snippet": noSnippetAcrossProjects,
	},
	relatedSearchesRead: {
		"other_projects.[].snippet": noSnippetAcrossProjects,
	},
}

var snippetFields = map[reflect.Type]string{
	reflect.TypeOf(displaymodel.SearchResult{}):    "Snippet",
	reflect.TypeOf(displaymodel.WriteSuggestion{}): "Snippet",
}

type pieceField struct {
	field string
	of    func(holder map[string]any) bool
}

var pieceFields = map[reflect.Type]pieceField{
	reflect.TypeOf(displaymodel.IssueTreeNode{}): {"Text", func(holder map[string]any) bool {
		return memberString(holder, "kind") == "block"
	}},
	reflect.TypeOf(displaymodel.ItemBlock{}):          {"Text", func(map[string]any) bool { return true }},
	reflect.TypeOf(displaymodel.ReferenceTargetPin{}): {"Text", func(map[string]any) bool { return true }},
	reflect.TypeOf(decisionReading{}):                 {"Text", func(map[string]any) bool { return true }},
	reflect.TypeOf(commentBodyBlockV2{}):              {"Text", func(map[string]any) bool { return true }},
	reflect.TypeOf(model.ReplyBlock{}): {"Text", func(holder map[string]any) bool {
		return itemBodyBlock(replyBlockOwner(memberString(holder, "node")))
	}},
}

func isPiece(path storedTextPath, holder map[string]any) bool {
	rule, held := pieceFields[reflect.TypeOf(path.entry.row)]
	return held && rule.field == path.entry.field && rule.of(holder)
}

var snippetSentinels = strings.NewReplacer("<mark>", markStart, "</mark>", markEnd)

func snippetMarkdown(snippet string) string {
	return html.UnescapeString(snippetSentinels.Replace(snippet))
}

func (place storedTextPlace) check(t *testing.T, read string, path storedTextPath) {
	t.Helper()
	switch path.entry.form {
	case treeHandoffFields, treeEventEnvelope, treeAttributeFields:
		if !reflect.DeepEqual(place.trees, place.want) {
			t.Errorf("%s %s %s =\n\t%v\nwant the tree of each stored text it holds\n\t%v",
				read, place.where, path.treeMember(), place.trees, place.want)
		}
		return
	}
	markdown, as := place.text, "a whole text"
	if place.piece {
		markdown, as = pmdoc.PieceMarkdown(place.text), "a piece"
	}
	want := sameShape(t, pmdoc.DisplayJSON(markdown, place.mode))
	if snippetFields[reflect.TypeOf(path.entry.row)] == path.entry.field {
		want = sameShape(t, pmdoc.DisplaySnippetJSON(snippetMarkdown(place.text), markStart, markEnd, place.mode))
	}
	if place.tree == nil {
		t.Errorf("%s answers the stored text %s and carries no %s under the header", read, place.where, path.treeMember())
		return
	}
	if !bytes.Equal(place.tree, want) {
		t.Errorf("%s %s %s is\n\t%s\nwant the tree of %q read as %s in %v\n\t%s",
			read, place.where, path.treeMember(), place.tree, place.text, as, place.mode, want)
	}
}

func readStoredTexts(t *testing.T, response *httptest.ResponseRecorder, path storedTextPath) []storedTextPlace {
	t.Helper()
	var answer any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", cutBody(response.Body.String()), err)
	}
	var places []storedTextPlace
	tree := func(holder map[string]any, member string) json.RawMessage {
		raw, held := holder[member]
		if !held || raw == nil {
			return nil
		}
		return sameShape(t, mustEncode(t, raw))
	}
	eachPlace(answer, path.steps, 0, nil, nil, func(above, holder map[string]any, value any) {
		if path.entry.only != nil && !path.entry.only(holder) {
			return
		}
		mode := pmdoc.DisplayLatest
		if path.entry.mode != nil {
			mode = path.entry.mode(above, holder)
		}
		switch path.entry.form {
		case treeSiblingList:
			labels, _ := value.([]any)
			trees, _ := holder[path.treeMember()].([]any)
			for index, label := range labels {
				text, _ := label.(string)
				if text == "" {
					continue
				}
				var beside json.RawMessage
				if index < len(trees) && trees[index] != nil {
					beside = sameShape(t, mustEncode(t, trees[index]))
				}
				places = append(places, storedTextPlace{
					text: text, tree: beside, mode: mode, where: path.at() + "." + strconv.Itoa(index),
				})
			}
		case treeUpSibling:
			text, _ := value.(string)
			if text == "" {
				return
			}
			places = append(places, storedTextPlace{
				text: text, tree: tree(above, path.treeMember()), mode: mode, where: path.at(),
			})
		case treeHandoffFields:
			body, _ := value.(string)
			if body == "" {
				return
			}
			places = append(places, storedTextPlace{
				trees: treesIn(t, holder[path.treeMember()]), want: handoffBodyTrees(t, body, mode), where: path.at(),
			})
		case treeAttributeFields:
			attributes, _ := value.(map[string]any)
			want := map[string]json.RawMessage{}
			var fields []string
			switch memberString(holder, "kind") {
			case "constraint":
				fields = []string{"standard", "reference", "measurement", "value", "taken_where"}
			case "risk":
				fields = []string{"heading", "early_warning", "prevention"}
			case "lens":
				fields = []string{"verdict"}
			case "lens_kind", "interaction":
				fields = []string{"words"}
			}
			for _, field := range fields {
				if text := memberString(attributes, field); text != "" {
					want[field] = sameShape(t, pmdoc.DisplayJSON(text, mode))
				}
			}
			trees := treesIn(t, holder[path.treeMember()])
			if len(want) == 0 && len(trees) == 0 {
				return
			}
			places = append(places, storedTextPlace{
				trees: trees, want: want, where: path.at() + " of " + memberString(holder, "kind"),
			})
		case treeEventEnvelope:
			want := expectedEventTrees(t, holder)
			trees := treesIn(t, holder[path.treeMember()])
			if len(want) == 0 && len(trees) == 0 {
				return
			}
			kind := memberString(holder, "type")
			places = append(places, storedTextPlace{
				trees: trees, want: want, event: kind, where: path.at() + " of " + kind,
			})
		default:
			text, _ := value.(string)
			if text == "" {
				return
			}
			places = append(places, storedTextPlace{
				text: text, tree: tree(holder, path.treeMember()), mode: mode, piece: isPiece(path, holder), where: path.at(),
			})
		}
	})
	return places
}

func expectedEventTrees(t *testing.T, event map[string]any) map[string]json.RawMessage {
	t.Helper()
	want := map[string]json.RawMessage{}
	payload, _ := event["payload"].(map[string]any)
	add := func(object map[string]any, prefix, field string, mode pmdoc.DisplayMode) {
		if text, ok := object[field].(string); ok && text != "" {
			want[prefix+"."+field] = sameShape(t, pmdoc.DisplayJSON(text, mode))
		}
	}
	child := func(object map[string]any, name string) map[string]any {
		value, _ := object[name].(map[string]any)
		return value
	}
	options := func(object map[string]any, prefix string) {
		values, _ := object["options"].([]any)
		for index, raw := range values {
			option, _ := raw.(map[string]any)
			at := prefix + ".options." + strconv.Itoa(index)
			add(option, at, "label", pmdoc.DisplayLatest)
			add(option, at, "description", pmdoc.DisplayLatest)
		}
	}
	selected := func(object map[string]any, prefix string) {
		labels, _ := object["selected"].([]any)
		for index, raw := range labels {
			if text, ok := raw.(string); ok && text != "" {
				want[prefix+".selected."+strconv.Itoa(index)] = sameShape(t, pmdoc.DisplayJSON(text, pmdoc.DisplayLatest))
			}
		}
	}
	piece := func(object map[string]any, at, field string, mode pmdoc.DisplayMode) {
		if text := memberString(object, field); text != "" {
			want[at+"."+field] = sameShape(t, pmdoc.DisplayJSON(pmdoc.PieceMarkdown(text), mode))
		}
	}
	replyBlock := func() {
		block := child(payload, "reply_block")
		mode := replyBlockMode(nil, block)
		if itemBodyBlock(replyBlockOwner(memberString(block, "node"))) {
			piece(block, "payload.reply_block", "text", mode)
			return
		}
		add(block, "payload.reply_block", "text", mode)
	}
	ask := func(object map[string]any, prefix string) {
		add(object, prefix, "question", pmdoc.DisplayLatest)
		options(object, prefix)
		add(child(object, "answer"), prefix+".answer", "text", pmdoc.DisplayLatest)
		selected(child(object, "answer"), prefix+".answer")
		add(child(object, "resolution"), prefix+".resolution", "reason", pmdoc.DisplayLatest)
	}
	kind := memberString(event, "type")
	switch kind {
	case "ask.opened", "ask.answered", "ask.edited", "ask.resolved",
		"ask.rewriting", "ask.rewrite_failed":
		add(payload, "payload", "body", pmdoc.DisplayLatest)
		ask(payload, "payload")
		original := child(child(payload, "rewrite"), "original")
		add(original, "payload.rewrite.original", "body", pmdoc.DisplayLatest)
		options(original, "payload.rewrite.original")
		ask(child(payload, "previous"), "payload.previous")
		previousAnswer := child(payload, "previous_answer")
		add(previousAnswer, "payload.previous_answer", "text", pmdoc.DisplayLatest)
		selected(previousAnswer, "payload.previous_answer")
	case "comment.created", "comment.edited", "suggestion.accepted", "suggestion.rejected":
		add(payload, "payload", "body", pmdoc.DisplayBody)
		add(child(payload, "suggestion"), "payload.suggestion", "replace_with", pmdoc.DisplayBody)
		add(payload, "payload", "ask_question", pmdoc.DisplayLatest)
		replyBlock()
	case "plan.recorded":
		tasks, _ := payload["tasks"].([]any)
		for index, raw := range tasks {
			task, _ := raw.(map[string]any)
			at := "payload.tasks." + strconv.Itoa(index)
			add(task, at, "text", pmdoc.DisplayLatest)
			add(task, at, "role_prompt", pmdoc.DisplayLatest)
		}
	case "message.answered", "message.created", "message.delivery", "message.edited":
		add(payload, "payload", "body", pmdoc.DisplayBody)
		if child(payload, "reply_block") != nil {
			piece(payload, "payload", "reply_body", pmdoc.DisplayBody)
		} else {
			add(payload, "payload", "reply_body", pmdoc.DisplayBody)
		}
		replyBlock()
	case "artifact.approved", "artifact.changes_requested":
		add(payload, "payload", "reason", pmdoc.DisplayLatest)
	case "artifact.renamed":
		add(child(child(payload, "artifact"), "approval"), "payload.artifact.approval", "reason", pmdoc.DisplayLatest)
	case "issue.closed", "issue.created", "issue.updated":
		add(child(payload, "components"), "payload.components", "reason", pmdoc.DisplayLatest)
	case "architecture.synced", "artifact.created", "artifact.version", "handoff.recorded",
		"issue.pull_request_attribution_changed", "issue.role_holders_changed",
		"priority.updated", "project.created", "project.updated", "pull_request.finalized",
		"result.recorded", "settings.architecture_source.updated", "settings.project_default_assignee.updated",
		"settings.spec_source.updated", "step.recorded", "user_agent_state.updated", "user_state.updated",
		"workflow.task.changed", "workflow.report.accepted", "workflow.wait.declared":
	default:
		t.Errorf("the seed's event type %q has no independent tree expectation; add its text fields", kind)
	}
	return want
}

func treesIn(t *testing.T, value any) map[string]json.RawMessage {
	t.Helper()
	trees := map[string]json.RawMessage{}
	held, _ := value.(map[string]any)
	for name, tree := range held {
		trees[name] = sameShape(t, mustEncode(t, tree))
	}
	return trees
}

func mustEncode(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %v: %v", value, err)
	}
	return encoded
}

func handoffBodyTrees(t *testing.T, body string, mode pmdoc.DisplayMode) map[string]json.RawMessage {
	t.Helper()
	tree := func(text string) json.RawMessage { return sameShape(t, pmdoc.DisplayJSON(text, mode)) }
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &fields); err != nil || fields == nil {
		return map[string]json.RawMessage{"": tree(body)}
	}
	trees := map[string]json.RawMessage{}
	for name, raw := range fields {
		pointer := "/" + handoffPointerToken.Replace(name)
		var text string
		if err := json.Unmarshal(raw, &text); err == nil {
			if text != "" {
				trees[pointer] = tree(text)
			}
			continue
		}
		if name != handoffProofField {
			continue
		}
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			continue
		}
		for index, entry := range entries {
			var held string
			if err := json.Unmarshal(entry, &held); err == nil && held != "" {
				trees[pointer+"/"+strconv.Itoa(index)] = tree(held)
			}
		}
	}
	return trees
}

func requireTreeInRouteSchema(t *testing.T, document map[string]any, method, pattern, treePath string, tree bool) {
	t.Helper()
	if method == http.MethodGet {
		requireMemberInAnswerSchema(t, document, method, pattern, treePath, tree)
		return
	}
	paths, _ := document["paths"].(map[string]any)
	item, _ := paths[pattern].(map[string]any)
	operation, _ := item[strings.ToLower(method)].(map[string]any)
	responses, _ := operation["responses"].(map[string]any)
	schema := map[string]any{}
	for _, status := range []string{"200", "201"} {
		answer, _ := responses[status].(map[string]any)
		content, _ := answer["content"].(map[string]any)
		body, _ := content["application/json"].(map[string]any)
		if declared, isObject := body["schema"].(map[string]any); isObject {
			schema = declared
			break
		}
	}
	if len(schema) == 0 {
		t.Fatalf("the document declares no JSON answer for %s %s", method, pattern)
	}
	for _, step := range strings.Split(treePath, ".") {
		child := openAPISchemaChild(document, schema, step)
		if child == nil {
			t.Fatalf("the answer schema of %s %s reaches no %q on the way to %s", method, pattern, step, treePath)
		}
		schema = child
	}
	if !tree {
		return
	}
	if want := displayTreeSchema(t); !reflect.DeepEqual(schema, want) {
		t.Errorf("%s %s declares %s as %v, and the display tree is %v", method, pattern, treePath, schema, want)
	}
}

func requireMemberInAnswerSchema(t *testing.T, document map[string]any, method, pattern, treePath string, tree bool) {
	t.Helper()
	if tree {
		requireTreeInAnswerSchema(t, document, pattern, treePath)
		return
	}
	schema := openAPIAnswerSchema(t, document, pattern)
	for _, step := range strings.Split(treePath, ".") {
		child := openAPISchemaChild(document, schema, step)
		if child == nil {
			t.Fatalf("the 200 schema of %s %s reaches no %q on the way to %s", method, pattern, step, treePath)
		}
		schema = child
	}
}
