package requestkit

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// CommandCall is a tool's arguments as the dispatch command sends them. The command turns some
// arguments into others before it calls: a link into the id and the block it names, a document's
// name into its id, an empty value into the null that clears a field.
//
// It reads nothing, since it runs before any rule. A value that takes a read to find is a stand-in
// here, an id that no row has: findNamedTargets fills in those that name a row, and the others
// stay, so the rules that do not read them are judged and their pending answer says why the rest
// are not (judgeStep).
//
// linked is the owner that the link in the call's path names. The command looks for the link's
// short id on that owner alone. closing is the answer of a close that the call's own route cannot
// judge, since the command sends more than the call gives. unsent is why the command sends no request
// on a route of the call's own tool, in the command's words where it refuses the arguments.
type CommandCall struct {
	Arguments goingtools.Arguments       `json:"-" dispatch:"private"`
	Ignored   []string                   `json:"-" dispatch:"private"`
	StandIns  []core.StandIn             `json:"-" dispatch:"private"`
	Linked    refs.Scope                 `json:"-" dispatch:"private"`
	Closing   *core.CapabilityStepAnswer `json:"-" dispatch:"private"`
	Unsent    string                     `json:"-" dispatch:"private"`
	File      bool                       `json:"-" dispatch:"private"`
}

const primaryDocument = "spec"

// actsOnADocument names the tools whose call takes a document's id alone, each with the document
// of an issue that the tool takes where the call names none.
var actsOnADocument = map[string]string{
	"dispatch_doc_edit":         primaryDocument,
	"dispatch_request_approval": primaryDocument,
	"dispatch_plan_approve":     model.ArtifactRolePlan,
	"dispatch_artifact_delete":  "",
	"dispatch_artifact_restore": "",
}

// CommandCallsOf is each call that the command may make: one, except for a reply that names its
// comment alone. The command reads that comment and replies on the issue or the document that holds
// it, so such a reply has a call on the route of each, and the comment, once its caller is known to
// read it, rules one out (ErrCallNotMade).
func CommandCallsOf(command string, given goingtools.Arguments) []CommandCall {
	comment, bare := bareReply(command, given)
	if !bare {
		return []CommandCall{commandCallOf(command, given)}
	}
	holders := []string{"issue", "artifact"}
	calls := make([]CommandCall, len(holders))
	for index, holder := range holders {
		calls[index] = commandCallOf(command, given)
		calls[index].send(holder, calls[index].named(core.NamedTarget{Comment: comment, Holder: holder}))
	}
	return calls
}

// bareReply is the comment that a call answers where the call names no place for the answer, the
// one form in which the command takes a comment without its owner (isBareCommentReply in
// packages/contracts).
func bareReply(command string, given goingtools.Arguments) (string, bool) {
	if command != "dispatch_comment" {
		return "", false
	}
	for _, place := range []string{"issue", "project", "artifact", "quote", "ref"} {
		if _, named := given[place]; named {
			return "", false
		}
	}
	return core.CommandUUID(given.Text("reply_to"))
}

func commandCallOf(command string, given goingtools.Arguments) CommandCall {
	call := CommandCall{Arguments: maps.Clone(given), Unsent: refusedArguments(command, given)}
	call.addLines(command)
	call.takeOwner(command)
	call.nameTargets(command)
	for _, kind := range []string{"ask", "comment", "message"} {
		if link, held := dispatchLink(call.text(kind)); held && link.Kind == kind {
			call.send(kind, link.ID)
			call.Linked = refs.Scope{IssueKey: link.IssueKey}
			if link.Document != "" {
				call.Linked.Document = link.Project + "/" + link.Document
			}
		} else if id, respelled := canonicalUUIDSpelling(call.text(kind)); respelled {
			call.send(kind, id)
		}
	}
	switch command {
	case "dispatch_issue_update":
		for _, name := range []string{"parent", "repo", "due_date"} {
			if string(call.Arguments[name]) == `""` {
				call.Arguments[name] = json.RawMessage("null")
			}
		}
		call.sendLinks()
		switch {
		case call.Arguments.Picks("ended", goingtools.GuardTrue{}):
			if call.text("status") == "done" {
				delete(call.Arguments, "status")
			}
			for _, option := range []string{"include_children", "unlink_children"} {
				if !call.Arguments.Picks(option, goingtools.GuardTrue{}) {
					delete(call.Arguments, option)
				}
			}
			call.send("request_id", uuid.NewString())
		case call.text("folded_into") != "":
			if reason, given := call.Arguments["reason"]; given {
				call.Arguments["fold_reason"] = reason
				delete(call.Arguments, "reason")
			}
		}
	case "dispatch_comment":
		if targets, named := goingtools.ArgumentList[json.RawMessage](call.Arguments["mentions"]); named {
			call.Arguments["mentions"] = eachAs("target", targets)
		}
		link, linked := itemLink(call.text("reply_to"), "comment")
		call.splitReply("reply_to", "comment", "reply_to_block")
		if document := given.Text("artifact"); linked && link.Document != "" && document != "" && document != link.Document {
			call.send("reply_to", call.unresolved("reply_to",
				"the command looks up the document of the link and the document of the call to compare them: give the comment's id, or name the document as the link does"))
		}
		call.splitReply("reply_to_ask", "ask", "reply_to_block")
		if message, named := messageAddress(call.text("under")); named {
			call.Unsent = "the command sends a comment under a message as a reply to that message, on POST /api/v2/issues/{key}/messages: ask about dispatch_message with in_reply_to " + message
		}
		call.holdShortID("reply_to",
			"the command looks for a short id among the comments of the issue or document: give the comment's whole id")
		call.holdShortID("reply_to_ask",
			"the command looks for a short id among the open asks of the issue or document: give the ask's whole id")
	case "dispatch_message":
		call.splitReply("in_reply_to", "message", "in_reply_to_block")
	case "dispatch_result":
		if _, named := call.Arguments["role"]; named {
			call.Ignored = append(call.Ignored, "role")
			delete(call.Arguments, "role")
		}
	case "dispatch_artifact":
		if _, call.File = call.Arguments["path"]; call.File {
			delete(call.Arguments, "path")
		}
	}
	return call
}

var nativeIssueKey = regexp.MustCompile(`^` + keyshape.ProjectNumberShape + `$`)

func refusedArguments(command string, given goingtools.Arguments) string {
	issue, project, document := given.Text("issue"), given.Text("project"), given.Text("artifact")
	documentAlone := document != "" && issue == "" && project == "" && given.Text("ref") == ""
	switch command {
	case "dispatch_comment":
		reply := given.Text("reply_to")
		link, linked := itemLink(reply, "comment")
		if linked && (project != "" && project != link.Project ||
			project == "" && issue != "" && issue != link.IssueKey && (link.IssueKey == "" || nativeIssueKey.MatchString(issue))) {
			var selectors []string
			for _, selector := range []string{"issue", "project", "artifact", "ref"} {
				if value := given.Text(selector); value != "" {
					selectors = append(selectors, selector+" "+value)
				}
			}
			owner := link.IssueKey
			if owner == "" {
				owner = link.Project + "/" + link.Document
			}
			return strings.Join(selectors, ", ") + " and reply_to " + reply + " name two owners; --reply-to " + reply + " alone writes on " + owner
		}
		if documentAlone && given.Text("quote") == "" && !(linked && link.Document != "") {
			return "dispatch comment posts on the issue unless quote anchors it in a document, so document " + document +
				" would be dropped: add --quote to comment on a passage of it, or name only the issue"
		}
	case "dispatch_ask":
		if _, anchored := goingtools.ArgumentObject(given["anchor"]); documentAlone && !anchored {
			quoted, _ := jsontext.AppendQuote(nil, document)
			return "dispatch ask opens the ask on the issue unless anchor quotes a document, so artifact " + document +
				` would be dropped: add --anchor-json '{"artifact":` + string(quoted) +
				`,"quote":"<exact text>"}' to ask about a passage of it, or drop --artifact`
		}
	}
	return ""
}

func (call *CommandCall) nameTargets(command string) {
	if ref := call.text("issue"); strings.Contains(ref, "#") {
		call.send("issue", call.named(core.NamedTarget{IssueRef: ref}))
	}
	name := call.text("artifact")
	role, acts := actsOnADocument[command]
	if name != "" || call.text("issue") != "" && role != "" {
		call.send("artifact", call.document("artifact", name, role, acts))
		if call.text("issue") == "" {
			delete(call.Arguments, "project")
		} else if acts {
			delete(call.Arguments, "issue")
		}
	}
	anchor, anchored := goingtools.ArgumentObject(call.Arguments["anchor"])
	if !anchored {
		return
	}
	if document, named := call.Arguments["artifact"]; named {
		anchor["artifact"] = document
	} else if name := anchor.Text("artifact"); name != "" {
		anchor["artifact"] = goingtools.ArgumentString(call.document("anchor", name, "", false))
	}
	call.Arguments["anchor"] = anchor.JSON()
}

func (call *CommandCall) document(argument, name, role string, acts bool) string {
	if slices.ContainsFunc(call.StandIns, func(held core.StandIn) bool { return held.Id == name }) {
		return name
	}
	target := core.NamedTarget{Document: name, Role: role, Owner: core.ArtifactTarget{Project: call.text("project")}}
	switch issue := call.text("issue"); {
	case issue != "":
		target.Owner = core.ArtifactTarget{IssueKey: &issue}
	case target.Owner.Project != "":
	case core.IsDocumentID(name) && acts:
		return name
	case core.IsDocumentID(name):
		return call.standIn(core.StandIn{Pending: ownerNotNamedStep(), Names: &target})
	default:
		return call.unresolved(argument,
			"the command looks for the name on the issue or project of the call, and this call names neither: name one, or give the document's id")
	}
	return call.named(target)
}

// takeOwner stands in for the owner of a call that names neither its issue nor its project, and
// for the document of an edit that names it in ref: the command reads both from ref, and takes an
// owner that ref does not name from the session it runs in. A reply to a bare message id has no
// owner, and one to a link has.
func (call *CommandCall) takeOwner(command string) {
	ref := call.text("ref")
	owned := call.text("issue") != "" || call.text("project") != ""
	if owned && (command != "dispatch_doc_edit" || ref == "") {
		return
	}
	if command == "dispatch_artifact" || command == "dispatch_message" && strings.HasPrefix(call.text("in_reply_to"), "dispatch://") {
		call.send("issue", call.standIn(core.StandIn{Pending: ownerNotNamedStep()}))
		return
	}
	if ref == "" {
		if command == "dispatch_comment" {
			call.takeOwnerOfReply()
		}
		return
	}
	named := "issue"
	if link, read := dispatchLink(ref); command == "dispatch_doc_edit" || read && link.IssueKey == "" {
		named = "artifact"
	}
	if call.text(named) != "" {
		return
	}
	for _, read := range []string{"ref", "issue", "project"} {
		delete(call.Arguments, read)
	}
	call.send(named, call.unresolved("ref",
		"the command reads the issue, the project and the document of the call from ref: name them themselves"))
}

func (call *CommandCall) takeOwnerOfReply() {
	link, held := itemLink(call.text("reply_to"), "comment")
	switch {
	case !held:
	case link.IssueKey != "":
		call.send("issue", link.IssueKey)
	default:
		call.send("project", link.Project)
		if call.text("artifact") == "" {
			call.send("artifact", link.Document)
		}
	}
}

func ownerNotNamedStep() core.CapabilityStepAnswer {
	return InputNotResolvedStep("issue", "the command takes the issue or project of a call that names neither from the session it runs in: name one")
}

// addedTo names the text that a command adds lines to: one for each picture, and one for an ask's
// reference.
var addedTo = map[string]string{"dispatch_comment": "body", "dispatch_message": "body", "dispatch_ask": "question"}

// addLines gives a text the lines that the command adds to it, which a rule on its length counts
// and a rule on a blank text does not meet. A picture's line names the upload the command makes.
func (call *CommandCall) addLines(command string) {
	member := addedTo[command]
	if goingtools.ArgumentKind(call.Arguments[member]) != jsontext.KindString {
		return
	}
	given := call.text(member)
	if images, _ := goingtools.ArgumentList[json.RawMessage](call.Arguments["images"]); len(images) > 0 {
		call.send(member, call.unresolved("images", "the command adds a line to the text for each picture, once it has uploaded it"))
	} else if ref := call.text("ref"); command == "dispatch_ask" && !strings.Contains(given, ref) {
		call.send(member, given+"\n\nRef: "+ref)
	}
}

// sendLinks gives each link in the form the command sends it. The command sends them beside the
// links the issue holds, which it reads first, and a close is judged on the pull requests of the
// whole set, so these links alone decide no close.
func (call *CommandCall) sendLinks() {
	links, _ := goingtools.ArgumentList[json.RawMessage](call.Arguments["external_links"])
	if len(links) == 0 {
		return
	}
	seen := make(map[string]bool, len(links))
	sent := make([]json.RawMessage, 0, len(links))
	for _, link := range links {
		if !seen[string(link)] {
			seen[string(link)], sent = true, append(sent, link)
		}
	}
	call.Arguments["external_links"] = eachAs("url", sent)
	if call.text("status") == "done" {
		call.Closing = new(InputNotResolvedStep("external_links",
			"the command sends these links beside the ones the issue holds, and a close is judged on all of them: ask about the links and the close apart"))
	}
}

func (call *CommandCall) splitReply(argument, kind, block string) {
	if link, held := itemLink(call.text(argument), kind); held && (kind != "ask" || link.Block != "") {
		call.send(argument, link.ID)
		if link.Block != "" {
			call.send(block, link.Block)
		}
	}
	if id, whole := core.CommandUUID(call.text(argument)); whole {
		call.send(argument, id)
	}
}

func (call *CommandCall) holdShortID(argument, why string) {
	if given := call.text(argument); mentions.IsIDPrefix(given) && refs.CanStartUUID(given) {
		call.send(argument, call.unresolved(argument, why))
	}
}

func (call *CommandCall) text(argument string) string {
	return call.Arguments.Text(argument)
}

func (call *CommandCall) send(argument, value string) {
	call.Arguments[argument] = goingtools.ArgumentString(value)
}

func (call *CommandCall) standIn(held core.StandIn) string {
	held = core.NewStandIn(held)
	call.StandIns = append(call.StandIns, held)
	return held.Id
}

func (call *CommandCall) named(target core.NamedTarget) string {
	return call.standIn(core.StandIn{Pending: UnreadableTargetStep(), Names: &target})
}

func (call *CommandCall) unresolved(argument, why string) string {
	return call.standIn(core.StandIn{Pending: InputNotResolvedStep(argument, why)})
}

func eachAs(member string, values []json.RawMessage) json.RawMessage {
	sent := make([]json.RawMessage, len(values))
	for index, value := range values {
		sent[index] = goingtools.Arguments{member: value}.JSON()
	}
	return goingtools.ArgumentArray(sent...)
}

// dispatchLink is what value names where all of it is one dispatch:// link. A reference in prose
// ends before the sentence's own punctuation, and an argument's does not. The command sends the id
// as the link writes it, so a link with any escape in its id stays as given.
func dispatchLink(value string) (text.Ref, bool) {
	if !strings.HasPrefix(value, "dispatch://") {
		return text.Ref{}, false
	}
	link, held := text.LocateSpan(value, text.Origins{}, false)
	path, _, _ := strings.Cut(value, "#")
	return link, held && strings.Contains(path, "/"+link.ID)
}

func messageAddress(under string) (string, bool) {
	link, held := dispatchLink(under)
	id, whole := core.CommandUUID(link.ID)
	return id, held && whole && under == "dispatch://"+link.IssueKey+"/message/"+id
}

var documentItemLink = regexp.MustCompile(`^dispatch://(` + keyshape.ProjectKeyShape + `)/artifact/([^/@]+)/(ask|comment)/([^/@#]+)$`)

func itemLink(value, kind string) (text.Ref, bool) {
	item, fragment, ofBlock := strings.Cut(value, "#b-")
	part := documentItemLink.FindStringSubmatch(item)
	if part == nil {
		link, held := dispatchLink(value)
		if link.Kind == "block" {
			link.Kind, link.Item = link.Item, ""
		}
		return link, held && link.IssueKey != "" && link.Pin == 0 && link.Kind == kind
	}
	link := text.Ref{Kind: part[3], Project: part[1], Document: part[2], ID: part[4]}
	if !ofBlock {
		return link, link.Kind == kind
	}
	block, held := text.DecodeBlockID(fragment)
	link.Block = block
	return link, held && link.Kind == kind
}

var ErrCallNotMade = errors.New("the comment that the call answers is held by a row of another kind than the call's route takes")

// HolderOfComment is the issue or the document, as holder says, that holds the comment. It is
// ErrCallNotMade where the other of the two holds it, and "" where the caller does not read the
// comment or neither holds it, which leaves both calls at call: a check with every call ruled out
// would have no step to deny or to wait for, and so answer allowed.
func HolderOfComment(ctx context.Context, q core.Queryer, viewer model.Viewer, comment, holder string) (string, error) {
	_, sees, err := core.ReadCallerRow(ctx, q, core.ProjectPathCommentForAPI, core.StepPath{"id": comment}, viewer)
	if err != nil || !sees {
		return "", err
	}
	var issue, document *string
	if err := q.QueryRow(ctx, `select issue_key, artifact_id::text from comments where id = $1::uuid`, comment).Scan(&issue, &document); err != nil {
		return "", err
	}
	held, other := issue, document
	if holder == "artifact" {
		held, other = document, issue
	}
	switch {
	case held != nil:
		return *held, nil
	case other != nil:
		return "", ErrCallNotMade
	}
	return "", nil
}

// DocumentOfNoIssue is id, or "" where the caller reads the document and an issue holds it.
func DocumentOfNoIssue(ctx context.Context, q core.Queryer, viewer model.Viewer, id string) (string, error) {
	_, sees, err := core.ReadCallerRow(ctx, q, core.ProjectPathArtifactForAPI, core.StepPath{"id": id}, viewer)
	if err != nil || !sees {
		return id, err
	}
	var held bool
	err = q.QueryRow(ctx, `select exists (select 1 from artifacts where id = $1::uuid and issue_key is not null)`, id).Scan(&held)
	if err != nil || held {
		return "", err
	}
	return id, nil
}

var planDocumentIDQuery = `select a.id::text` + documentkit.RoleDocumentFrom("a", "", "$1", model.ArtifactRolePlan) + documentkit.RoleHolderFirst

func (s *Server) DocumentNamed(ctx context.Context, q core.Queryer, target core.NamedTarget) (string, error) {
	owner, name := target.Owner, target.Document
	var id string
	var err error
	switch {
	case owner.IssueKey != nil && (name == primaryDocument || name == "" && target.Role == primaryDocument):
		err = q.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, *owner.IssueKey).Scan(&id)
	case name == "":
		err = q.QueryRow(ctx, planDocumentIDQuery, *owner.IssueKey).Scan(&id)
	case core.IsDocumentID(name):
		where, of := owner.Owned()
		err = q.QueryRow(ctx, `select id::text from artifacts where `+where+` and id = $2::uuid`, of, name).Scan(&id)
	default:
		id, err = documentkit.ResolveDocumentReferenceMatch(ctx, s.Server, q, owner, name,
			func(slug string) (string, error) {
				document, err := documentkit.LoadArtifactRowAtSlug(ctx, q, owner, slug)
				return document.ID, err
			},
			func(matched model.Artifact) (string, error) { return matched.ID, nil })
	}
	if err != nil {
		return "", NoneFor(err)
	}
	return id, nil
}

// NoneFor is nil for an answer that no row, or no one row, has the name. The lookups' own refusals
// list the owner's documents, so no word of theirs goes into an answer.
func NoneFor(err error) error {
	var refusal *apicode.Refused
	if errors.Is(err, pgx.ErrNoRows) || errors.As(err, &refusal) {
		return nil
	}
	return err
}
