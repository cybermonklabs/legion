package api

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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
	arguments map[string]any
	ignored   []string
	standIns  []standIn
	linked    refs.Scope
	closing   *capabilityStepAnswer
	file      bool
}

// standIn is what the check knows of an argument it has no value for: the answer of a step that
// needs the value, and the row the argument names, nil where only the command finds the value. Its
// id is random, so no caller can send it, and of version 8, which no row's id has.
type standIn struct {
	id      string
	pending capabilityStepAnswer
	names   *namedTarget
}

// namedTarget is a row named by something other than its id alone: an issue by a GitHub reference,
// or a document by its id, slug or file name on its owner, or by the role it plays there. One with
// no owner is a document by its id, which stands for itself unless an issue holds it: the command
// then calls that issue's route, on an owner that the request leaves out.
//
// The holder of a comment is a row of this kind too: the issue or the document that a reply to the
// comment goes on. holder is the argument that names it, "issue" or "artifact".
type namedTarget struct {
	issueRef string
	owner    artifactTarget
	document string
	role     string
	comment  string
	holder   string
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
func commandCallsOf(command string, given map[string]any) []commandCall {
	comment, bare := bareReply(command, given)
	if !bare {
		return []commandCall{commandCallOf(command, given)}
	}
	holders := []string{"issue", "artifact"}
	calls := make([]commandCall, len(holders))
	for index, holder := range holders {
		calls[index] = commandCallOf(command, given)
		calls[index].arguments[holder] = calls[index].named(namedTarget{comment: comment, holder: holder})
	}
	return calls
}

// bareReply is the comment that a call answers where the call names no place for the answer, the
// one form in which the command takes a comment without its owner (isBareCommentReply in
// packages/contracts).
func bareReply(command string, given map[string]any) (string, bool) {
	if command != "dispatch_comment" {
		return "", false
	}
	for _, place := range []string{"issue", "project", "artifact", "quote", "ref"} {
		if _, named := given[place]; named {
			return "", false
		}
	}
	comment, _ := given["reply_to"].(string)
	return commandUUID(comment)
}

func commandCallOf(command string, given map[string]any) commandCall {
	call := commandCall{arguments: maps.Clone(given)}
	call.addLines(command)
	call.takeOwner(command)
	call.nameTargets(command)
	for _, kind := range []string{"ask", "comment", "message"} {
		if link, held := dispatchLink(call.text(kind)); held && link.Kind == kind {
			call.arguments[kind] = link.ID
			call.linked = refs.Scope{IssueKey: link.IssueKey}
			if link.Document != "" {
				call.linked.Document = link.Project + "/" + link.Document
			}
		} else if id, respelled := canonicalUUIDSpelling(call.text(kind)); respelled {
			call.arguments[kind] = id
		}
	}
	switch command {
	case "dispatch_issue_update":
		for _, name := range []string{"parent", "repo", "due_date"} {
			if call.arguments[name] == "" {
				call.arguments[name] = nil
			}
		}
		call.sendLinks()
		if reason, given := call.arguments["reason"]; given && call.text("folded_into") != "" {
			call.arguments["fold_reason"] = reason
			delete(call.arguments, "reason")
		}
	case "dispatch_comment":
		if targets, named := call.arguments["mentions"].([]any); named {
			call.arguments["mentions"] = eachAs("target", targets)
		}
		call.splitReply("reply_to", "comment", "reply_to_block")
		call.splitReply("reply_to_ask", "ask", "reply_to_block")
		ask := call.text("reply_to_ask")
		if id, whole := commandUUID(ask); whole {
			call.arguments["reply_to_ask"] = id
		} else if mentions.IsIDPrefix(ask) {
			call.arguments["reply_to_ask"] = call.unresolved("reply_to_ask",
				"the command looks for a short id among the open asks of the issue or document: give the ask's whole id")
		}
	case "dispatch_message":
		call.splitReply("in_reply_to", "message", "in_reply_to_block")
		if link, held := dispatchLink(call.text("in_reply_to")); held && link.Kind == "message" {
			call.arguments["in_reply_to"] = link.ID
		}
		if id, whole := commandUUID(call.text("in_reply_to")); whole {
			call.arguments["in_reply_to"] = id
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
		call.arguments["issue"] = call.named(namedTarget{issueRef: ref})
	}
	name := call.text("artifact")
	role, acts := actsOnADocument[command]
	if name != "" || call.text("issue") != "" && role != "" {
		call.arguments["artifact"] = call.document("artifact", name, role, acts)
		if call.text("issue") == "" {
			delete(call.arguments, "project")
		} else if acts {
			delete(call.arguments, "issue")
		}
	}
	given, anchored := call.arguments["anchor"].(map[string]any)
	if !anchored {
		return
	}
	anchor := maps.Clone(given)
	call.arguments["anchor"] = anchor
	if document, named := call.arguments["artifact"]; named {
		anchor["artifact"] = document
	} else if name, _ := anchor["artifact"].(string); name != "" {
		anchor["artifact"] = call.document("anchor", name, "", false)
	}
}

func (call *commandCall) document(argument, name, role string, acts bool) string {
	if slices.ContainsFunc(call.standIns, func(held standIn) bool { return held.id == name }) {
		return name
	}
	target := namedTarget{document: name, role: role, owner: artifactTarget{Project: call.text("project")}}
	switch issue := call.text("issue"); {
	case issue != "":
		target.owner = artifactTarget{IssueKey: &issue}
	case target.owner.Project != "":
	case isDocumentID(name) && acts:
		return name
	case isDocumentID(name):
		return call.standIn(standIn{pending: ownerNotNamedStep(), names: &target})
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
	ref := call.text("ref")
	owned := call.text("issue") != "" || call.text("project") != ""
	if owned && (command != "dispatch_doc_edit" || ref == "") {
		return
	}
	if command == "dispatch_artifact" || command == "dispatch_message" && strings.HasPrefix(call.text("in_reply_to"), "dispatch://") {
		call.arguments["issue"] = call.standIn(standIn{pending: ownerNotNamedStep()})
		return
	}
	if ref == "" {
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
		delete(call.arguments, read)
	}
	call.arguments[named] = call.unresolved("ref",
		"the command reads the issue, the project and the document of the call from ref: name them themselves")
}

func ownerNotNamedStep() capabilityStepAnswer {
	return inputNotResolvedStep("issue", "the command takes the issue or project of a call that names neither from the session it runs in: name one")
}

// addedTo names the text that a command adds lines to: one for each picture, and one for an ask's
// reference.
var addedTo = map[string]string{"dispatch_comment": "body", "dispatch_message": "body", "dispatch_ask": "question"}

// addLines gives a text the lines that the command adds to it, which a rule on its length counts
// and a rule on a blank text does not meet. A picture's line names the upload the command makes.
func (call *commandCall) addLines(command string) {
	member := addedTo[command]
	given, sent := call.arguments[member].(string)
	if !sent {
		return
	}
	if images, _ := call.arguments["images"].([]any); len(images) > 0 {
		call.arguments[member] = call.unresolved("images", "the command adds a line to the text for each picture, once it has uploaded it")
	} else if ref := call.text("ref"); command == "dispatch_ask" && !strings.Contains(given, ref) {
		call.arguments[member] = given + "\n\nRef: " + ref
	}
}

// sendLinks gives each link in the form the command sends it. The command sends them beside the
// links the issue holds, which it reads first, and a close is judged on the pull requests of the
// whole set, so these links alone decide no close.
func (call *commandCall) sendLinks() {
	links, named := call.arguments["external_links"].([]any)
	if !named || len(links) == 0 {
		return
	}
	seen := make(map[any]bool, len(links))
	sent := make([]any, 0, len(links))
	for _, link := range links {
		if !seen[link] {
			seen[link], sent = true, append(sent, link)
		}
	}
	call.arguments["external_links"] = eachAs("url", sent)
	if call.arguments["status"] == "done" {
		call.closing = new(inputNotResolvedStep("external_links",
			"the command sends these links beside the ones the issue holds, and a close is judged on all of them: ask about the links and the close apart"))
	}
}

func (call *commandCall) splitReply(argument, kind, block string) {
	link, held := dispatchLink(call.text(argument))
	if !held || link.Kind != "block" || link.Item != kind || link.Pin != 0 {
		return
	}
	call.arguments[argument], call.arguments[block] = link.ID, link.Block
}

func (call *commandCall) text(argument string) string {
	value, _ := call.arguments[argument].(string)
	return value
}

func (call *commandCall) standIn(held standIn) string {
	held = newStandIn(held)
	call.standIns = append(call.standIns, held)
	return held.id
}

func newStandIn(held standIn) standIn {
	id := uuid.New()
	id[6] = 0x80 | id[6]&0x0f
	held.id = id.String()
	return held
}

func (call *commandCall) named(target namedTarget) string {
	return call.standIn(standIn{pending: unreadableTargetStep(), names: &target})
}

func (call *commandCall) unresolved(argument, why string) string {
	return call.standIn(standIn{pending: inputNotResolvedStep(argument, why)})
}

func eachAs(member string, values []any) []any {
	sent := make([]any, len(values))
	for index, value := range values {
		sent[index] = map[string]any{member: value}
	}
	return sent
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

// commandUUID is the id that value spells whole, in the spelling the command sends, where the
// command takes that spelling (normalizeUUID in packages/envoy-client).
func commandUUID(value string) (string, bool) {
	const urn = "urn:uuid:"
	switch {
	case len(value) > len(urn) && strings.EqualFold(value[:len(urn)], urn):
		value = value[len(urn):]
	case len(value) == 38 && value[0] == '{' && value[37] == '}':
		value = value[1:37]
	}
	if len(value) != 36 && len(value) != 32 {
		return "", false
	}
	id, err := uuid.Parse(value)
	return id.String(), err == nil
}

// isDocumentID tells an id from a name. The command compares a document's reference with the ids
// as Dispatch writes them, so any other spelling of an id is a name to it.
func isDocumentID(reference string) bool {
	id, whole := commandUUID(reference)
	return whole && id == reference
}

// findNamedTargets fills in the stand-ins that name a row, each once its caller is known to read
// the row's owner. A row that is hidden, one that is missing and a name that two rows hold leave
// the stand-in, and say nothing of which it was.
func (s *server) findNamedTargets(ctx context.Context, q queryer, viewer model.Viewer, step *ruleStep) error {
	found := map[string]string{}
	for _, held := range step.standIns {
		if held.names == nil {
			continue
		}
		target := *held.names
		if key := target.owner.IssueKey; key != nil && found[*key] != "" {
			target.owner.IssueKey = new(found[*key])
		}
		id, err := s.namedRow(ctx, q, viewer, target)
		if errors.Is(err, errStepReadsStandIn) {
			continue
		}
		if err != nil {
			return err
		}
		if id != "" {
			found[held.id] = id
			step.send(held.id, id)
		}
	}
	return nil
}

func (s *server) namedRow(ctx context.Context, q queryer, viewer model.Viewer, target namedTarget) (string, error) {
	if target.issueRef != "" {
		return issueNamed(ctx, q, viewer, target.issueRef)
	}
	if target.comment != "" {
		return holderOfComment(ctx, q, viewer, target.comment, target.holder)
	}
	owner := target.owner.refPrefix()
	if owner == "" {
		return documentOfNoIssue(ctx, q, viewer, target.document)
	}
	of := projectPathProject
	if target.owner.IssueKey != nil {
		of = projectPathIssue
	}
	if _, sees, err := readCallerRow(ctx, q, of, stepPath{"key": owner}, viewer); err != nil || !sees {
		return "", err
	}
	return s.documentNamed(ctx, q, target)
}

func issueNamed(ctx context.Context, q queryer, viewer model.Viewer, ref string) (string, error) {
	keys, err := issueRefKeysOn(ctx, q, ref)
	if err != nil {
		return "", noneFor(err)
	}
	var read []string
	for _, key := range keys {
		_, sees, err := readCallerRow(ctx, q, projectPathIssue, stepPath{"key": key}, viewer)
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
func holderOfComment(ctx context.Context, q queryer, viewer model.Viewer, comment, holder string) (string, error) {
	_, sees, err := readCallerRow(ctx, q, projectPathComment, stepPath{"id": comment}, viewer)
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
func documentOfNoIssue(ctx context.Context, q queryer, viewer model.Viewer, id string) (string, error) {
	_, sees, err := readCallerRow(ctx, q, projectPathArtifact, stepPath{"id": id}, viewer)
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

var planDocumentIDQuery = `select a.id::text` + roleDocumentFrom("a", "", "$1", model.ArtifactRolePlan) + roleHolderFirst

func (s *server) documentNamed(ctx context.Context, q queryer, target namedTarget) (string, error) {
	owner, name := target.owner, target.document
	var id string
	var err error
	switch {
	case owner.IssueKey != nil && (name == primaryDocument || name == "" && target.role == primaryDocument):
		err = q.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, *owner.IssueKey).Scan(&id)
	case name == "":
		err = q.QueryRow(ctx, planDocumentIDQuery, *owner.IssueKey).Scan(&id)
	case isDocumentID(name):
		err = q.QueryRow(ctx, `select id::text from artifacts where `+artifactOwnerKey+` = $1 and id = $2::uuid`, owner.refPrefix(), name).Scan(&id)
	default:
		id, err = resolveDocumentReferenceMatch(ctx, s, q, owner, name,
			func(slug string) (string, error) {
				document, err := loadArtifactRowAtSlug(ctx, q, owner, slug)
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
	var refusal *apiError
	if errors.Is(err, pgx.ErrNoRows) || errors.As(err, &refusal) {
		return nil
	}
	return err
}
