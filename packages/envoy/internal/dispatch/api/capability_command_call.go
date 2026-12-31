package api

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// commandCall is a tool's arguments as the dispatch command sends them. The command turns some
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
// judge, since the command sends more than the call gives.
type commandCall struct {
	arguments goingtools.Arguments
	ignored   []string
	standIns  []core.StandIn
	linked    refs.Scope
	closing   *core.CapabilityStepAnswer
	elsewhere string
	file      bool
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

// commandCallsOf is each call that the command may make: one, except for a reply that names its
// comment alone. The command reads that comment and replies on the issue or the document that holds
// it, so such a reply has a call on the route of each, and the comment, once its caller is known to
// read it, rules one out (errCallNotMade).
func commandCallsOf(command string, given goingtools.Arguments) []commandCall {
	comment, bare := bareReply(command, given)
	if !bare {
		return []commandCall{commandCallOf(command, given)}
	}
	holders := []string{"issue", "artifact"}
	calls := make([]commandCall, len(holders))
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

func commandCallOf(command string, given goingtools.Arguments) commandCall {
	call := commandCall{arguments: maps.Clone(given)}
	call.addLines(command)
	call.takeOwner(command)
	call.nameTargets(command)
	for _, kind := range []string{"ask", "comment", "message"} {
		if link, held := dispatchLink(call.text(kind)); held && link.Kind == kind {
			call.send(kind, link.ID)
			call.linked = refs.Scope{IssueKey: link.IssueKey}
			if link.Document != "" {
				call.linked.Document = link.Project + "/" + link.Document
			}
		} else if id, respelled := canonicalUUIDSpelling(call.text(kind)); respelled {
			call.send(kind, id)
		}
	}
	switch command {
	case "dispatch_ask":
		call.uploadedPictures()
	case "dispatch_edit_ask":
		// --clear-images (images null) sends an empty list of pictures, and --clear-ref (ref null) an
		// empty reference: on the route a null keeps either.
		if images, given := call.arguments["images"]; given && goingtools.ArgumentKind(images) == jsontext.KindNull {
			call.arguments["pictures"] = goingtools.ArgumentArray()
			delete(call.arguments, "images")
		}
		if ref, given := call.arguments["ref"]; given && goingtools.ArgumentKind(ref) == jsontext.KindNull {
			call.send("ref", "")
		}
		call.uploadedPictures()
	case "dispatch_issue_update":
		for _, name := range []string{"parent", "repo", "due_date"} {
			if string(call.arguments[name]) == `""` {
				call.arguments[name] = json.RawMessage("null")
			}
		}
		call.sendLinks()
		if reason, given := call.arguments["reason"]; given && call.text("folded_into") != "" {
			call.arguments["fold_reason"] = reason
			delete(call.arguments, "reason")
		}
	case "dispatch_comment":
		if targets, named := goingtools.ArgumentList[json.RawMessage](call.arguments["mentions"]); named {
			call.arguments["mentions"] = eachAs("target", targets)
		}
		if link, held := commentLink(call.text("reply_to")); held {
			call.send("reply_to", link.ID)
			if link.Block != "" {
				call.send("reply_to_block", link.Block)
			}
		}
		call.splitReply("reply_to_ask", "ask", "reply_to_block")
		if id, whole := core.CommandUUID(call.text("reply_to_ask")); whole {
			call.send("reply_to_ask", id)
		}
		if message, named := messageAddress(call.text("under")); named {
			call.elsewhere = "the command sends a comment under a message as a reply to that message, on POST /api/v2/issues/{key}/messages: ask about dispatch_message with in_reply_to " + message
		}
		call.holdShortID("reply_to",
			"the command looks for a short id among the comments of the issue or document: give the comment's whole id")
		call.holdShortID("reply_to_ask",
			"the command looks for a short id among the open asks of the issue or document: give the ask's whole id")
	case "dispatch_message":
		call.splitReply("in_reply_to", "message", "in_reply_to_block")
		if link, held := dispatchLink(call.text("in_reply_to")); held && link.Kind == "message" {
			call.send("in_reply_to", link.ID)
		}
		if id, whole := core.CommandUUID(call.text("in_reply_to")); whole {
			call.send("in_reply_to", id)
		}
	case "dispatch_result":
		if _, named := call.arguments["role"]; named {
			call.ignored = append(call.ignored, "role")
			delete(call.arguments, "role")
		}
	case "dispatch_artifact":
		if _, call.file = call.arguments["path"]; call.file {
			delete(call.arguments, "path")
		}
	}
	return call
}

func (call *commandCall) nameTargets(command string) {
	if ref := call.text("issue"); strings.Contains(ref, "#") {
		call.send("issue", call.named(core.NamedTarget{IssueRef: ref}))
	}
	name := call.text("artifact")
	role, acts := actsOnADocument[command]
	if name != "" || call.text("issue") != "" && role != "" {
		call.send("artifact", call.document("artifact", name, role, acts))
		if call.text("issue") == "" {
			delete(call.arguments, "project")
		} else if acts {
			delete(call.arguments, "issue")
		}
	}
	anchor, anchored := goingtools.ArgumentObject(call.arguments["anchor"])
	if !anchored {
		return
	}
	if document, named := call.arguments["artifact"]; named {
		anchor["artifact"] = document
	} else if name := anchor.Text("artifact"); name != "" {
		anchor["artifact"] = goingtools.ArgumentString(call.document("anchor", name, "", false))
	}
	call.arguments["anchor"] = anchor.JSON()
}

func (call *commandCall) document(argument, name, role string, acts bool) string {
	if slices.ContainsFunc(call.standIns, func(held core.StandIn) bool { return held.Id == name }) {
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
func (call *commandCall) takeOwner(command string) {
	if command == "dispatch_edit_ask" {
		return
	}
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
	delete(call.arguments, "issue")
	delete(call.arguments, "project")
	if command != "dispatch_ask" {
		delete(call.arguments, "ref")
	}
	call.send(named, call.unresolved("ref",
		"the command reads the issue, the project and the document of the call from ref: name them themselves"))
}

func (call *commandCall) takeOwnerOfReply() {
	link, held := commentLink(call.text("reply_to"))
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
	return inputNotResolvedStep("issue", "the command takes the issue or project of a call that names neither from the session it runs in: name one")
}

// addedTo names the text that a command adds lines to: one for each picture. An ask's pictures and
// reference are members of their own (uploadedPictures).
var addedTo = map[string]string{"dispatch_comment": "body", "dispatch_message": "body"}

// addLines gives a text the lines that the command adds to it, which a rule on its length counts
// and a rule on a blank text does not meet. A picture's line names the upload the command makes.
func (call *commandCall) addLines(command string) {
	member := addedTo[command]
	if goingtools.ArgumentKind(call.arguments[member]) != jsontext.KindString {
		return
	}
	if images, _ := goingtools.ArgumentList[json.RawMessage](call.arguments["images"]); len(images) > 0 {
		call.send(member, call.unresolved("images", "the command adds a line to the text for each picture, once it has uploaded it"))
	}
}

// sendLinks gives each link in the form the command sends it. The command sends them beside the
// links the issue holds, which it reads first, and a close is judged on the pull requests of the
// whole set, so these links alone decide no close.
func (call *commandCall) sendLinks() {
	links, _ := goingtools.ArgumentList[json.RawMessage](call.arguments["external_links"])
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
	call.arguments["external_links"] = eachAs("url", sent)
	if call.text("status") == "done" {
		call.closing = new(inputNotResolvedStep("external_links",
			"the command sends these links beside the ones the issue holds, and a close is judged on all of them: ask about the links and the close apart"))
	}
}

func (call *commandCall) splitReply(argument, kind, block string) {
	link, held := dispatchLink(call.text(argument))
	if !held || link.Kind != "block" || link.Item != kind || link.Pin != 0 {
		return
	}
	call.send(argument, link.ID)
	call.send(block, link.Block)
}

func (call *commandCall) holdShortID(argument, why string) {
	if given := call.text(argument); mentions.IsIDPrefix(given) && refs.CanStartUUID(given) {
		call.send(argument, call.unresolved(argument, why))
	}
}

func (call *commandCall) text(argument string) string {
	return call.arguments.Text(argument)
}

func (call *commandCall) send(argument, value string) {
	call.arguments[argument] = goingtools.ArgumentString(value)
}

// uploadedPictures stands in for the pictures that a call's images become: the command uploads each
// image and sends the artifact versions that the uploads answered.
func (call *commandCall) uploadedPictures() {
	if images, _ := goingtools.ArgumentList[json.RawMessage](call.arguments["images"]); len(images) > 0 {
		ref := "dispatch://PIC-1/artifact/" + call.unresolved("images", "the command needs the artifact versions returned by the image uploads") + "@v1"
		picture := goingtools.Arguments{"name": goingtools.ArgumentString("picture"), "ref": goingtools.ArgumentString(ref)}
		call.arguments["pictures"] = goingtools.ArgumentArray(picture.JSON())
		call.ignored = append(call.ignored, "images")
		delete(call.arguments, "images")
	}
}

func (call *commandCall) standIn(held core.StandIn) string {
	held = core.NewStandIn(held)
	call.standIns = append(call.standIns, held)
	return held.Id
}

func (call *commandCall) named(target core.NamedTarget) string {
	return call.standIn(core.StandIn{Pending: unreadableTargetStep(), Names: &target})
}

func (call *commandCall) unresolved(argument, why string) string {
	return call.standIn(core.StandIn{Pending: inputNotResolvedStep(argument, why)})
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

var commentOfDocument = regexp.MustCompile(`^dispatch://[A-Z][A-Z0-9]{1,9}/artifact/([^/]+)/comment/`)

func commentLink(value string) (text.Ref, bool) {
	link, held := dispatchLink(value)
	if at := commentOfDocument.FindStringSubmatchIndex(value); at != nil {
		name := value[at[2]:at[3]]
		if _, fragment, _ := strings.Cut(name, "#"); strings.Contains(name, "@") || strings.HasPrefix(fragment, "b-") {
			return text.Ref{}, false
		}
		link, held = dispatchLink(value[:at[2]] + "named" + value[at[3]:])
		link.Document = name
	}
	return link, held && link.Pin == 0 && (link.Kind == "comment" || link.Kind == "block" && link.Item == "comment")
}

// findNamedTargets fills in the stand-ins that name a row, each once its caller is known to read
// the row's owner. A row that is hidden, one that is missing and a name that two rows hold leave
// the stand-in, and say nothing of which it was.
func (s *server) findNamedTargets(ctx context.Context, q core.Queryer, viewer model.Viewer, step *core.RuleStep) error {
	found := map[string]string{}
	for _, held := range step.StandIns {
		if held.Names == nil {
			continue
		}
		target := *held.Names
		if key := target.Owner.IssueKey; key != nil && found[*key] != "" {
			target.Owner.IssueKey = new(found[*key])
		}
		id, err := s.namedRow(ctx, q, viewer, target)
		if errors.Is(err, errStepReadsStandIn) {
			continue
		}
		if err != nil {
			return err
		}
		if id != "" {
			found[held.Id] = id
			step.Send(held.Id, id)
		}
	}
	return nil
}

func (s *server) namedRow(ctx context.Context, q core.Queryer, viewer model.Viewer, target core.NamedTarget) (string, error) {
	if target.IssueRef != "" {
		return issueNamed(ctx, q, viewer, target.IssueRef)
	}
	if target.Comment != "" {
		return holderOfComment(ctx, q, viewer, target.Comment, target.Holder)
	}
	owner := target.Owner.RefPrefix()
	if owner == "" {
		return documentOfNoIssue(ctx, q, viewer, target.Document)
	}
	of := core.ProjectPathProjectForAPI
	if target.Owner.IssueKey != nil {
		of = core.ProjectPathIssueForAPI
	}
	if _, sees, err := core.ReadCallerRow(ctx, q, of, core.StepPath{"key": owner}, viewer); err != nil || !sees {
		return "", err
	}
	return s.documentNamed(ctx, q, target)
}

func issueNamed(ctx context.Context, q core.Queryer, viewer model.Viewer, ref string) (string, error) {
	keys, err := core.IssueRefKeysOn(ctx, q, ref)
	if err != nil {
		return "", noneFor(err)
	}
	var read []string
	for _, key := range keys {
		_, sees, err := core.ReadCallerRow(ctx, q, core.ProjectPathIssueForAPI, core.StepPath{"key": key}, viewer)
		if err != nil {
			return "", err
		}
		if sees {
			read = append(read, key)
		}
	}
	if len(read) != 1 {
		return "", nil
	}
	return read[0], nil
}

var errCallNotMade = errors.New("the comment that the call answers is held by a row of another kind than the call's route takes")

// holderOfComment is the issue or the document, as holder says, that holds the comment. It is
// errCallNotMade where the other of the two holds it, and "" where the caller does not read the
// comment or neither holds it, which leaves both calls at call: a check with every call ruled out
// would have no step to deny or to wait for, and so answer allowed.
func holderOfComment(ctx context.Context, q core.Queryer, viewer model.Viewer, comment, holder string) (string, error) {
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
		return "", errCallNotMade
	}
	return "", nil
}

// documentOfNoIssue is id, or "" where the caller reads the document and an issue holds it.
func documentOfNoIssue(ctx context.Context, q core.Queryer, viewer model.Viewer, id string) (string, error) {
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

var planDocumentIDQuery = `select a.id::text` + core.RoleDocumentFrom("a", "", "$1", model.ArtifactRolePlan) + core.RoleHolderFirst

func (s *server) documentNamed(ctx context.Context, q core.Queryer, target core.NamedTarget) (string, error) {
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
		id, err = core.ResolveDocumentReferenceMatch(ctx, s.Server, q, owner, name,
			func(slug string) (string, error) {
				document, err := core.LoadArtifactRowAtSlug(ctx, q, owner, slug)
				return document.ID, err
			},
			func(matched model.Artifact) (string, error) { return matched.ID, nil })
	}
	if err != nil {
		return "", noneFor(err)
	}
	return id, nil
}

// noneFor is nil for an answer that no row, or no one row, has the name. The lookups' own refusals
// list the owner's documents, so no word of theirs goes into an answer.
func noneFor(err error) error {
	var refusal *apicode.Refused
	if errors.Is(err, pgx.ErrNoRows) || errors.As(err, &refusal) {
		return nil
	}
	return err
}
