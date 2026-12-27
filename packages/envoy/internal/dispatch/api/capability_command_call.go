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
// short id on that owner alone.
type commandCall struct {
	arguments map[string]any
	ignored   []string
	standIns  []standIn
	linked    refs.Scope
	closing   *capabilityStepAnswer
	ownerless bool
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
// or a document by its id, slug or file name on its owner, or by the role it plays there.
type namedTarget struct {
	issueRef string
	owner    artifactTarget
	document string
	role     string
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

func commandCallOf(command string, given map[string]any) commandCall {
	call := commandCall{arguments: maps.Clone(given)}
	call.takeOwner(command)
	call.nameTargets(command)
	for _, kind := range []string{"ask", "comment", "message"} {
		if link, held := itemLink(call.text(kind)); held && link.Kind == kind {
			call.arguments[kind] = link.ID
			call.linked = refs.Scope{IssueKey: link.IssueKey}
			if link.Document != "" {
				call.linked.Document = link.Project + "/" + link.Document
			}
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
	case "dispatch_comment":
		if targets, named := call.arguments["mentions"].([]any); named {
			call.arguments["mentions"] = eachAs("target", targets)
		}
		call.splitReply("reply_to", "comment", "reply_to_block")
		call.splitReply("reply_to_ask", "ask", "reply_to_block")
		ask := call.text("reply_to_ask")
		if id, whole := wholeID(ask); whole {
			call.arguments["reply_to_ask"] = id
		} else if mentions.IsIDPrefix(ask) {
			call.arguments["reply_to_ask"] = call.unresolved("reply_to_ask",
				"the command looks for a short id among the open asks of the issue or document: give the ask's whole id")
		}
	case "dispatch_message":
		call.splitReply("in_reply_to", "message", "in_reply_to_block")
		if link, held := itemLink(call.text("in_reply_to")); held && link.Kind == "message" {
			call.arguments["in_reply_to"] = link.ID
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
		call.arguments["artifact"] = call.document("artifact", name, role)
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
		anchor["artifact"] = call.document("anchor", name, "")
	}
}

func (call *commandCall) document(argument, name, role string) string {
	id, whole := wholeID(name)
	if whole {
		name = id
	}
	target := namedTarget{document: name, role: role, owner: artifactTarget{Project: call.text("project")}}
	switch issue := call.text("issue"); {
	case issue != "":
		target.owner = artifactTarget{IssueKey: &issue}
	case target.owner.Project != "":
	case whole:
		return id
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
		call.ownerless = true
		return
	}
	named := "issue"
	if link, read := text.ParseRef(ref, text.Origins{}); command == "dispatch_doc_edit" || read && link.IssueKey == "" {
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

// sendLinks gives each link in the form the command sends it. The command sends them beside the
// links the issue holds, which it reads first, and a close is judged on the pull requests of the
// whole set, so these links alone decide no close.
func (call *commandCall) sendLinks() {
	links, named := call.arguments["external_links"].([]any)
	if !named || len(links) == 0 {
		return
	}
	var sent []any
	for _, link := range links {
		if !slices.Contains(sent, link) {
			sent = append(sent, link)
		}
	}
	call.arguments["external_links"] = eachAs("url", sent)
	if call.arguments["status"] == "done" {
		delete(call.arguments, "status")
		call.closing = new(inputNotResolvedStep("external_links",
			"the command sends these links beside the ones the issue holds, and a close is judged on all of them: ask about the links and the close apart"))
	}
}

func (call *commandCall) splitReply(argument, kind, block string) {
	link, held := itemLink(call.text(argument))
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
	id := uuid.New()
	id[6] = 0x80 | id[6]&0x0f
	held.id = id.String()
	call.standIns = append(call.standIns, held)
	return held.id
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

func itemLink(value string) (text.Ref, bool) {
	if !strings.HasPrefix(value, "dispatch://") {
		return text.Ref{}, false
	}
	return text.ParseRef(value, text.Origins{})
}

// wholeID is the id that value spells whole, in the spelling the command sends.
func wholeID(value string) (string, bool) {
	const urn = "urn:uuid:"
	if len(value) > len(urn) && strings.EqualFold(value[:len(urn)], urn) {
		value = value[len(urn):]
	}
	return postgresUUID(value)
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
	of := projectPathProject
	if target.owner.IssueKey != nil {
		of = projectPathIssue
	}
	owner := target.owner.refPrefix()
	if _, sees, err := readSightRow(ctx, q, of, stepPath{"key": owner}, viewer); err != nil || !sees {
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
		_, sees, err := readSightRow(ctx, q, projectPathIssue, stepPath{"key": key}, viewer)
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

func (s *server) documentNamed(ctx context.Context, q queryer, target namedTarget) (string, error) {
	owner, name := target.owner, target.document
	id, whole := wholeID(name)
	var err error
	switch {
	case owner.IssueKey != nil && (name == primaryDocument || name == "" && target.role == primaryDocument):
		err = q.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, *owner.IssueKey).Scan(&id)
	case name == "":
		err = q.QueryRow(ctx, `select a.id::text from artifacts a where a.issue_key = $1 and `+aliasedPlanRole, *owner.IssueKey).Scan(&id)
	case whole:
		err = q.QueryRow(ctx, `select id::text from artifacts where `+artifactOwnerKey+` = $1 and id = $2::uuid`, owner.refPrefix(), id).Scan(&id)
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
