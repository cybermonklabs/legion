package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/lonecr"
)

// storedRefusalTemplate is one row of the refusal templates that print an identifier, as the
// warning build or the main this head is based on wrote it: the code and the mounted routes
// ("<method> <pattern>") that answer it, and its text, whose slots holds one letter for each
// identifier capture of pattern. greedy is pattern with each raw identifier slot as long as it can
// be, so that a message the two read differently has slot boundaries that the text alone cannot
// fix.
type storedRefusalTemplate struct {
	code    string
	routes  *regexp.Regexp
	pattern *regexp.Regexp
	greedy  *regexp.Regexp
	slots   string
}

const storedQuotedString = `"(?:[^"\\]|\\.)*"`

// storedRefusal compiles format, a template written with Go's verbs, where an upper-case verb is
// an identifier slot: %S a raw value, %Q a %q value, %L a list of "<slug> (<name>)" labels and %A
// a list of "session <id> on <issue>" architects. Of the other verbs, %q is a quoted value, %d a
// number, %w a value with no space, and %s any text that holds no carriage return, so that a CR
// the message holds can only be read as part of an identifier slot.
func storedRefusal(code, routes, format string) storedRefusalTemplate {
	var lazy, greedy, slots strings.Builder
	lazy.WriteString("(?s)^")
	greedy.WriteString("(?s)^")
	for {
		before, after, found := strings.Cut(format, "%")
		lazy.WriteString(regexp.QuoteMeta(before))
		greedy.WriteString(regexp.QuoteMeta(before))
		if !found {
			break
		}
		verb := after[0]
		format = after[1:]
		part, wide := "", ""
		switch verb {
		case 'S', 'L', 'A':
			part, wide = `(.*?)`, `(.*)`
			slots.WriteByte(verb)
		case 'Q':
			part = `(` + storedQuotedString + `)`
			slots.WriteByte(verb)
		case 'q':
			part = storedQuotedString
		case 'd':
			part = `[0-9]+`
		case 'w':
			part = `\S+`
		case 's':
			part = `[^\r]*?`
		default:
			panic("storedRefusal: unknown verb %" + string(verb))
		}
		if wide == "" {
			wide = part
		}
		lazy.WriteString(part)
		greedy.WriteString(wide)
	}
	lazy.WriteByte('$')
	greedy.WriteByte('$')
	return storedRefusalTemplate{
		code:    code,
		routes:  regexp.MustCompile("^(?:" + routes + ")$"),
		pattern: regexp.MustCompile(lazy.String()),
		greedy:  regexp.MustCompile(greedy.String()),
		slots:   slots.String(),
	}
}

const (
	storedUploadRoutes   = `POST /api/v[12]/(?:(?:issues|projects|agents)/[^/]+/artifacts|artifacts/[^/]+/(?:versions|edits))`
	storedDocumentRoutes = `POST /api/v[12]/(?:(?:issues|projects|agents)/[^/]+/artifacts(?:/[^/]+/(?:edits|versions|premortem-convert))?|artifacts/[^/]+/(?:versions|edits))`
	storedRenameRoutes   = `PATCH /api/v[12]/artifacts/[^/]+`
	storedReviewRoutes   = `POST /api/v[12]/artifacts/[^/]+/(?:approval-requests|plan-reviews|reviews|versions/[^/]+/reviews)|(?:POST|PUT) /api/v[12]/asks/[^/]+/.+`
	storedGroupRoutes    = `(?:POST|PATCH) /api/v1/delivery/session-groups(?:/[^/]+)?|(?:POST|PATCH) /api/v2/session-groups(?:/[^/]+)?`
	storedClaimRoutes    = `(?:POST|PUT|DELETE) /api/v[12]/issues/[^/]+/claim`
	storedMarkRoutes     = `PATCH /api/v2/me/marks(?:/[^/]+/[^/]+)?`
	storedRoleRoutes     = `PUT /api/v2/issues/[^/]+/role-holder(?:-session)?-set`
	storedWriterRoutes   = `(?:POST|PUT|PATCH|DELETE) /api/v[12]/(?:issues|artifacts|asks|comments)(?:/.*)?`
	storedStepRoutes     = `PUT /api/v[12]/issues/[^/]+/steps/[^/]+(?:/rating|/experiment|/commit-set)?`
	storedAttestRoutes   = `PUT /api/v[12]/issues/[^/]+/attestations/[^/]+/[^/]+/[^/]+/[^/]+`
	storedPlanRoutes     = `PUT /api/v[12]/issues/[^/]+/plans/[^/]+`
)

var storedRefusalTemplates = []storedRefusalTemplate{
	storedRefusal("EXTERNAL_LINK_TAKEN", `PATCH /api/v[12]/issues/[^/]+`, "%S is already linked from %s"),
	storedRefusal("PRECONDITION_FAILED", storedUploadRoutes, "%Q has no token for an upload to name: send it again naming no token"),
	storedRefusal("PRECONDITION_FAILED", storedUploadRoutes, "%w upload precondition failed: %Q stands at version %d, whose token is not the one this upload names; %s"),
	storedRefusal("DECISIONS_ARE_NODES", storedDocumentRoutes+"|"+storedRenameRoutes, "%Q names a decisions document, and decisions are nodes now: %s"),
	storedRefusal("ARTIFACT_KIND_MISMATCH", storedUploadRoutes, "%Q names artifact %w (%S), whose kind is %w; this upload's kind is %w, so it cannot be its next version: give it another name"),
	storedRefusal("ARTIFACT_INPUT", storedUploadRoutes, "%Q names artifact %w (%S), which exists; %s"),
	storedRefusal("ARTIFACT_ROLE_NAME", storedUploadRoutes, "%Q gives the slug %w, the slug of the issue's %w document, which Dispatch makes itself; give this document another name"),
	storedRefusal("ARTIFACT_ROLE_NAME", storedUploadRoutes, "%Q names the issue's %w document (%w), which holds Markdown: %s"),
	storedRefusal("ARTIFACT_NAME_TAKEN", storedRenameRoutes, "%Q names artifact %w (%S) of this owner; %s"),
	storedRefusal("ARTIFACT_ROLE_NAME", storedRenameRoutes, "%Q gives the slug %w, the slug of the issue's %w document, which this document is not; give it another name"),
	storedRefusal("DELIVERY_SETTINGS_INPUT", `PUT /api/v2/settings/delivery`, "production_job_names names %Q twice"),
	storedRefusal("RESULT_INPUT", `POST /api/v[12]/issues/[^/]+/results`, "screenshot %Q names no image document of %w or %w"),
	storedRefusal("SESSION_GROUP_NAME_IS_SESSION_TITLE", storedGroupRoutes, "the group name %Q is the title of session %S, which is not in the group; add that session to it or choose another name"),
	storedRefusal("SESSION_IN_GROUP", storedGroupRoutes, "session %S is already in the group %Q; remove it there first"),
	storedRefusal("SESSION_GROUP_NAME_TAKEN", storedGroupRoutes, "a session group named %Q already exists"),
	storedRefusal("ARTIFACT_KIND_MISMATCH", storedRenameRoutes, "artifact %w (%S) is a %w; only a document's name changes"),
	storedRefusal("DOCUMENT_RETIRED", storedDocumentRoutes, "%S (%w, %w) was retired: %s"),
	storedRefusal("ARTIFACT_NOT_UNTOUCHED", `DELETE /api/v2/artifacts/[^/]+`, "artifact %w (%S) is not untouched: %s; a document is removed only while it holds nothing"),
	storedRefusal("ARTIFACT_PROJECT_DOCUMENT", `DELETE /api/v2/artifacts/[^/]+`, "artifact %w (%S) belongs to project %w; a project's document is not removed"),
	storedRefusal("REVIEW_VERSION_MOVED", storedReviewRoutes, "the review would record version %d of %S, not version %d: read version %d and review it"),
	storedRefusal("NO_VERSION", storedReviewRoutes, "%S has no settled version to approve yet"),
	storedRefusal("NOT_PLAN_DOCUMENT", storedReviewRoutes, "%S (%w) is %s, not a document: a plan review approves a version of a document; upload its Markdown under %S to make it one"),
	storedRefusal("TARGET_NOT_FOUND", `POST /api/v1/artifacts/[^/]+/blocks/[^/]+/keep`, "no decision %q in %S"),
	storedRefusal("BLOCK_NOT_FOUND", `PUT /api/v2/issues/[^/]+/decisions/[^/]+/state`, "no decision %q in %S"),
	storedRefusal("VERSION_NOT_FOUND", storedReviewRoutes, "%S has no version %d"),
	storedRefusal("INVALID_SESSION_ID", `POST /api/v[12]/agents/[^/]+/artifacts`, "session_id %Q is not a session id: %s"),
	storedRefusal("ARTIFACT_NOT_FOUND", storedDocumentRoutes, "document %Q not found by slug; %s documents: %L"),
	storedRefusal("ARTIFACT_NOT_FOUND", storedDocumentRoutes, "document %Q not found by slug; %s %d documents include: %L; GET %w lists them all"),
	storedRefusal("ARTIFACT_REFERENCE_AMBIGUOUS", storedDocumentRoutes, "%Q names %d documents on this %w; use a slug: %L"),
	storedRefusal("ARTIFACT_NOT_FOUND", storedDocumentRoutes, "%w holds no document %Q"),
	storedRefusal("ARTIFACT_NOT_FOUND", storedDocumentRoutes, "no issue %w holds a document %Q"),
	storedRefusal("INVALID_JSON", storedMarkRoutes, "the agent mark on %S: %s"),
	storedRefusal("INVALID_QUERY", storedMarkRoutes, "items names the agent mark on %S twice"),
	storedRefusal("INVALID_STATE", storedMarkRoutes, "session id %Q is not one Dispatch can route"),
	storedRefusal(contracts.StepInputCode, `PUT /api/v2/issues/[^/]+/steps/[^/]+(?:/rating)?`, "step input: session %Q is not an agent's text: %s"),
	storedRefusal(contracts.StepInputCode, storedStepRoutes, "step input: id %Q is not a uuid: a step record's id is the uuid the daemon derives for the run"),
	storedRefusal(contracts.StepInputCode, storedStepRoutes, "step input: task %Q is not a task id: %s"),
	storedRefusal(contracts.StepInputCode, storedStepRoutes, "step input: role %Q is not a role: %s"),
	storedRefusal(contracts.StepInputCode, storedStepRoutes, "step input: type %Q is not a type of work: %s, or empty"),
	storedRefusal(contracts.StepInputCode, storedStepRoutes, "step input: answers entry %d names %Q, which is not an agent's text: %s"),
	storedRefusal(contracts.StepInputCode, storedStepRoutes, "step input: report %Q is not a uuid: it is the id of the handoff the ending role's completion named"),
	storedRefusal(contracts.StepInputCode, storedStepRoutes, "step input: %w %Q is not a commit: %s"),
	storedRefusal(contracts.StepInputCode, storedStepRoutes, "step input: experiment %Q must match %s"),
	storedRefusal(contracts.StepInputCode, storedStepRoutes, "step input: variant %Q must match %s"),
	storedRefusal(contracts.StepInputCode, storedStepRoutes, "step input: repo %Q is no repository of the pull request: repository %Q is %s"),
	storedRefusal(contracts.StepWriterCode, storedStepRoutes, "the step is a record another writer made: role %Q is not acceptance: this writer records an acceptance alone, and a run of any other role is the daemon's record; otherwise %s"),
	storedRefusal(contracts.StepInputCode, storedAttestRoutes, "generation %Q is not a whole number: it is the plan's generation, from 1"),
	storedRefusal(contracts.StepInputCode, storedAttestRoutes, "place %Q is not a whole number: it is the place of the attesting step in its task, from 1"),
	storedRefusal(contracts.StepInputCode, storedAttestRoutes, "attestation input: %w %Q is not a task id: %s"),
	storedRefusal(contracts.StepInputCode, storedAttestRoutes, "attestation input: step %Q is not a uuid: it is the id of the attesting run's step record"),
	storedRefusal(contracts.StepInputCode, storedAttestRoutes, "attestation input: %w %Q is not a commit: %s"),
	storedRefusal(contracts.StepInputCode, storedAttestRoutes, "attestation input: report %Q is not a uuid: it is the id of the handoff the attesting completion named"),
	storedRefusal(contracts.PlanInputCode, storedPlanRoutes, "plan input: id %Q is not a uuid: a plan's id is the uuid the daemon derives for the issue's run"),
	storedRefusal(contracts.PlanInputCode, storedPlanRoutes, "plan input: artifact_id %Q is not a uuid: it is the id of the document the owner gave"),
	storedRefusal(contracts.PlanInputCode, storedPlanRoutes, "plan input: task %Q is not a task id: %s"),
	storedRefusal(contracts.PlanInputCode, storedPlanRoutes, "plan input: steps of task %w hold %Q, whose role %Q is not a role: %s"),
	storedRefusal(contracts.PlanInputCode, storedPlanRoutes, "plan input: steps of task %w hold %Q, whose key %Q is not a key: %s"),
	storedRefusal(contracts.PlanInputCode, storedPlanRoutes, "plan input: needs of task %w hold %Q, which names no task of this plan: %s"),
	storedRefusal(contracts.PlanInputCode, storedPlanRoutes, "plan input: attesters of task %w hold task %Q, which names no task of this plan: %s"),
	storedRefusal("INVALID_ROLE_HOLDER", storedRoleRoutes, "%S is no role of an issue. %s"),
	storedRefusal("INVALID_ROLE_HOLDER", storedRoleRoutes, "%S is no claim of %w. A claim is the Legion claim token of an agent of the issue."),
	storedRefusal("INVALID_ROLE_HOLDER", storedRoleRoutes, "claim %S is named twice. A claim holds one role of an issue."),
	storedRefusal("NOT_REMOVABLE", `DELETE /api/v2/(?:issues|artifacts)/[^/]+/subscribers/[^/]+`, "session is subscribed only via a broader topic (%S); removing it would affect every other issue and document"),
	storedRefusal("DOCUMENT_WRITER_NOT_ARCHITECT", storedWriterRoutes, "Session %S cannot %s. Project %w records proven sessions, so it takes this write only on a credential that proves the writer's session. This request's credential does not prove session %S."),
	storedRefusal("DOCUMENT_WRITER_NOT_ARCHITECT", storedWriterRoutes, "Session %S cannot %s. %s Only %s can %s. Session %S is the %w of %w. Dispatch records no architect on %w or above it. %s"),
	storedRefusal("DOCUMENT_WRITER_NOT_ARCHITECT", storedWriterRoutes, "Session %S cannot %s. %s Only %s can %s. Session %S holds no role on %w. Dispatch records no architect on %w or above it. %s"),
	storedRefusal("DOCUMENT_WRITER_NOT_ARCHITECT", storedWriterRoutes, "Session %S cannot %s. %s Only %s can %s. Session %S is the %w of %w. Dispatch records these architects on %w and above it: %A. %s"),
	storedRefusal("DOCUMENT_WRITER_NOT_ARCHITECT", storedWriterRoutes, "Session %S cannot %s. %s Only %s can %s. Session %S holds no role on %w. Dispatch records these architects on %w and above it: %A. %s"),
}

var (
	storedLabelItem         = storedRefusal("", ".*", "%w (%S)")
	storedArchitectItem     = storedRefusal("", ".*", "session %S on %w")
	storedBroadcastItem     = storedRefusal("", ".*", "%S no live session")
	storedBroadcastModeItem = storedRefusal("", ".*", "%S does not advertise %w")
	storedAskRetype         = storedRefusal("", ".*", "ask %S, asking %q, is answered; an agent cannot retype its ask block %S to %w")
	storedAskRemove         = storedRefusal("", ".*", "ask %S, asking %q, is answered; an agent cannot remove its ask block %S from this document")

	storedReviewRoute    = regexp.MustCompile("^(?:" + storedReviewRoutes + ")$")
	storedClaimRoute     = regexp.MustCompile("^(?:" + storedClaimRoutes + ")$")
	storedDocumentRoute  = regexp.MustCompile("^(?:" + storedDocumentRoutes + "|" + storedUploadRoutes + ")$")
	storedBroadcastRoute = regexp.MustCompile(`^POST /api/v[12]/broadcasts$`)
)

// show is message with each identifier slot that holds a lone carriage return shown as
// lonecr.LoneCRWords, and whether message is this template's at all.
func (t storedRefusalTemplate) show(message string) (string, bool) {
	at := t.pattern.FindStringSubmatchIndex(message)
	if at == nil {
		return message, false
	}
	ambiguous := !slices.Equal(at, t.greedy.FindStringSubmatchIndex(message))
	changes := make([]storedSlotChange, 0, len(t.slots))
	changed := false
	for index, kind := range []byte(t.slots) {
		start, end := at[2*index+2], at[2*index+3]
		value := message[start:end]
		shown := value
		switch kind {
		case 'Q':
			decoded, err := strconv.Unquote(value)
			if err != nil {
				return message, false
			}
			if lonecr.HoldsALoneCR(decoded) {
				shown = strconv.Quote(lonecr.LoneCRWords)
			}
		case 'L':
			shown = storedIdentifierList(value, ", ", storedLabelItem)
		case 'A':
			shown = storedIdentifierList(value, ", ", storedArchitectItem)
		default:
			shown = lonecr.Diagnostic(value)
		}
		changed = changed || shown != value
		changes = append(changes, storedSlotChange{start: start, end: end, value: shown})
	}
	if !changed {
		return message, true
	}
	if ambiguous {
		for index := range changes {
			changes[index].value = lonecr.LoneCRWords
			if t.slots[index] == 'Q' {
				changes[index].value = strconv.Quote(lonecr.LoneCRWords)
			}
		}
	}
	var out strings.Builder
	from := 0
	for _, change := range changes {
		out.WriteString(message[from:change.start])
		out.WriteString(change.value)
		from = change.end
	}
	out.WriteString(message[from:])
	return out.String(), true
}

type storedSlotChange struct {
	start, end int
	value      string
}

// storedIdentifierList is text, items joined by separator, with each item read by the first of
// templates that reads it. An item none reads is one that an identifier holding separator split,
// so the whole list is shown as lonecr.LoneCRWords.
func storedIdentifierList(text, separator string, templates ...storedRefusalTemplate) string {
	if !lonecr.HoldsALoneCR(text) {
		return text
	}
	items := strings.Split(text, separator)
	for index, item := range items {
		read := false
		for _, template := range templates {
			if shown, ok := template.show(item); ok {
				items[index], read = shown, true
				break
			}
		}
		if !read {
			return lonecr.LoneCRWords
		}
	}
	return strings.Join(items, separator)
}

// replayedRefusal is body, a 4xx answer a key stored, as a repeat of the request is answered it:
// each identifier that holds a lone carriage return in a refusal template that prints one, for
// the route the request reached, shown as lonecr.LoneCRWords, and every other byte as stored. The
// stored row itself is never rewritten.
func replayedRefusal(r *http.Request, status int, body []byte) []byte {
	if status < http.StatusBadRequest || status >= http.StatusInternalServerError || !bytes.Contains(body, []byte(`\r`)) {
		return body
	}
	mounted, ok := mountedRoute(r.Context())
	if !ok {
		return body
	}
	route := mounted.Method + " " + mounted.Pattern
	var stored struct {
		Code  string            `json:"code"`
		Error string            `json:"error"`
		Claim *model.IssueClaim `json:"claim"`
	}
	if json.Unmarshal(body, &stored) != nil {
		return body
	}
	if stored.Code == apicode.SpecForm.Name() && storedReviewRoute.MatchString(route) {
		return replayedSpecForm(body)
	}
	shown := stored.Error
	switch {
	case (stored.Code == apicode.IssueClaimed.Name() || stored.Code == apicode.ClaimContended.Name()) && storedClaimRoute.MatchString(route):
		shown = storedClaimHolder(stored.Code, shown, stored.Claim)
	case stored.Code == apicode.ApprovalWaitsOnHuman.Name() && storedReviewRoute.MatchString(route):
		shown = storedApprovalQuestion(shown)
	case stored.Code == apicode.BroadcastEmpty.Name() && storedBroadcastRoute.MatchString(route):
		const head = "no selected session can receive this message: "
		if items, ok := strings.CutPrefix(shown, head); ok {
			shown = head + storedIdentifierList(items, "; ", storedBroadcastItem, storedBroadcastModeItem)
		}
	case stored.Code == apicode.AnsweredAskKept.Name() && storedDocumentRoute.MatchString(route):
		shown = storedIdentifierList(shown, ". ", storedAskRetype, storedAskRemove)
	default:
		for _, template := range storedRefusalTemplates {
			if template.code != stored.Code || !template.routes.MatchString(route) {
				continue
			}
			if value, ok := template.show(shown); ok {
				shown = value
				break
			}
		}
	}
	if shown == stored.Error {
		return body
	}
	return replacedJSONStrings(body, map[string]string{"error": shown})
}

// storedClaimHolder is message, a claim refusal, with the holder's id located from the stored
// claim (claimHolder's "<kind> <id>" opening it, and the id a human's refusal asks to release it)
// shown as lonecr.LoneCRWords. A title the message prints after the id stays as stored.
func storedClaimHolder(code, message string, claim *model.IssueClaim) string {
	if claim == nil || !lonecr.HoldsALoneCR(claim.Actor.ID) {
		return message
	}
	rest, ok := strings.CutPrefix(message, claim.Actor.Kind+" "+claim.Actor.ID)
	if !ok {
		return message
	}
	said := " claimed this issue at "
	if code == apicode.ClaimContended.Name() {
		said = " holds the claim on "
	}
	if !strings.Contains(rest, said) {
		return message
	}
	if claim.Actor.Kind != "session" {
		rest = strings.Replace(rest, "; ask "+claim.Actor.ID+" to release it, ", "; ask "+lonecr.LoneCRWords+" to release it, ", 1)
	}
	return claim.Actor.Kind + " " + lonecr.LoneCRWords + rest
}

// storedApprovalQuestion is message, an APPROVAL_WAITS_ON_HUMAN refusal, with its whole quoted
// question shown as loneCRApprovalQuestionWords where the question holds a lone carriage return.
// A question that does not decode takes them where an unescaped \r that no \n follows is in it.
func storedApprovalQuestion(message string) string {
	const head = "the approval request already waits on the human, asking "
	const tail = ", and a different summary or another document would rewrite the card they are reading, so nothing was changed; raise what changed with the human first, in the request's thread or as an ask block in the document, and once they have agreed to every point in it and a reply or a new version leaves the request waiting on you, hand it back with the new summary"
	quoted, ok := strings.CutPrefix(message, head)
	if !ok {
		return message
	}
	if quoted, ok = strings.CutSuffix(quoted, tail); !ok || len(quoted) < 2 || quoted[0] != '"' || quoted[len(quoted)-1] != '"' {
		return message
	}
	shown := head + strconv.Quote(loneCRApprovalQuestionWords) + tail
	if question, err := strconv.Unquote(quoted); err == nil {
		if lonecr.HoldsALoneCR(question) {
			return shown
		}
		return message
	}
	for index := 1; index < len(quoted)-1; index++ {
		if quoted[index] != '\\' {
			continue
		}
		index++
		if quoted[index] == 'r' && !strings.HasPrefix(quoted[index+1:], `\n`) {
			return shown
		}
	}
	return message
}

// replayedSpecForm is body, a stored SPEC_FORM refusal, as specFormWithoutLoneCRNames shows it,
// each changed string written in its stored place and every other byte as stored.
func replayedSpecForm(body []byte) []byte {
	var stored specFormError
	if json.Unmarshal(body, &stored) != nil {
		return body
	}
	shown := specFormWithoutLoneCRNames(stored)
	changed := map[string]string{}
	for key, values := range map[string][2]string{
		"error":          {stored.Error, shown.Error},
		"refusal":        {stored.Refusal, shown.Refusal},
		"changes_reason": {stored.ChangesReason, shown.ChangesReason},
	} {
		if values[0] != values[1] {
			changed[key] = values[1]
		}
	}
	for index, finding := range stored.Findings {
		path := "findings/" + strconv.Itoa(index) + "/"
		for key, values := range map[string][2]string{
			"document": {finding.Document, shown.Findings[index].Document},
			"where":    {finding.Where, shown.Findings[index].Where},
			"node":     {finding.Node, shown.Findings[index].Node},
			"detail":   {finding.Detail, shown.Findings[index].Detail},
		} {
			if values[0] != values[1] {
				changed[path+key] = values[1]
			}
		}
	}
	if len(changed) == 0 {
		return body
	}
	return replacedJSONStrings(body, changed)
}

var (
	specFormWhere       = regexp.MustCompile(`(?s)^(.*)( version [0-9]+(?: of \S+)?)$`)
	specFormMoreName    = regexp.MustCompile(`dispatch spec-form --issue \S+ --artifact (.*?) --version [0-9]+ `)
	specFormUnreadName  = regexp.MustCompile(`Dispatch cannot read (.*?) version [0-9]+ of \S+, an (?:approved document|older approved version of a document) under the root`)
	specFormDefinitions = []string{" already defines this term. ", " defines this term. This line has the form of a definition, "}
)

// specFormWithoutLoneCRNames is body, a SPEC_FORM refusal, with each document name it prints shown
// as lonecr.LoneCRWords where the name holds a lone carriage return: a finding's document; the
// name its where holds before " version <n>[ of <issue>]"; the node of a finding of a version the
// parser refuses, which is that document's name; the place a second definition's detail names; and
// those names in each finding's line of error, refusal and changes_reason, in the command that
// lists the findings past the first ones and in each note of a version Dispatch cannot read. Free
// text, an excerpt, a text's node or a parser's error, stays as it is.
func specFormWithoutLoneCRNames(body specFormError) specFormError {
	texts := []*string{&body.Error, &body.Refusal, &body.ChangesReason}
	cloned := false
	for index, finding := range body.Findings {
		shown := finding
		shown.Document = lonecr.Diagnostic(finding.Document)
		shown.Where = specFormWhereShown(finding.Where)
		if finding.Kind == specform.KindDocument && finding.Rule == specform.Rule("unreadable") {
			shown.Node = lonecr.Diagnostic(finding.Node)
		}
		if finding.Rule == specform.Rule("term-second-definition") {
			for _, definition := range specFormDefinitions {
				if where, rest, ok := strings.Cut(finding.Detail, definition); ok {
					shown.Detail = specFormWhereShown(where) + definition + rest
					break
				}
			}
		}
		if shown == finding {
			continue
		}
		if !cloned {
			body.Findings, cloned = slices.Clone(body.Findings), true
		}
		body.Findings[index] = shown
		line, shownLine := "\n"+specFormLine(finding.Finding), "\n"+specFormLine(shown.Finding)
		for _, text := range texts {
			*text = strings.Replace(*text, line, shownLine, 1)
		}
	}
	for _, text := range texts {
		*text = specFormNameShown(specFormMoreName, *text)
		*text = specFormNameShown(specFormUnreadName, *text)
	}
	return body
}

// specFormLine is the line a refusal's words write for finding, which specform writes only as a
// line of a listing.
func specFormLine(finding specform.Finding) string {
	return specform.Listing("", 0, false, []specform.Finding{finding}, 1)[0]
}

func specFormWhereShown(where string) string {
	at := specFormWhere.FindStringSubmatchIndex(where)
	if at == nil || !lonecr.HoldsALoneCR(where[at[2]:at[3]]) {
		return where
	}
	return lonecr.LoneCRWords + where[at[4]:at[5]]
}

func specFormNameShown(pattern *regexp.Regexp, text string) string {
	found := pattern.FindAllStringSubmatchIndex(text, -1)
	if len(found) == 0 || !lonecr.HoldsALoneCR(text) {
		return text
	}
	var out strings.Builder
	from := 0
	for _, at := range found {
		out.WriteString(text[from:at[2]])
		out.WriteString(lonecr.Diagnostic(text[at[2]:at[3]]))
		from = at[3]
	}
	out.WriteString(text[from:])
	return out.String()
}

// replacedJSONStrings is body with the string at each path of values ("error",
// "findings/0/document") written as its value there, and every other byte as stored: its members'
// order, its spacing and its last newline. A value is written as WriteJSON writes one.
func replacedJSONStrings(body []byte, values map[string]string) []byte {
	decoder := json.NewDecoder(bytes.NewReader(body))
	var out []byte
	copied := 0
	var walk func(path string) error
	walk = func(path string) error {
		before := int(decoder.InputOffset())
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		switch token := token.(type) {
		case json.Delim:
			if token == '{' {
				for decoder.More() {
					key, err := decoder.Token()
					if err != nil {
						return err
					}
					if err := walk(path + key.(string) + "/"); err != nil {
						return err
					}
				}
			} else {
				for index := 0; decoder.More(); index++ {
					if err := walk(path + strconv.Itoa(index) + "/"); err != nil {
						return err
					}
				}
			}
			_, err := decoder.Token()
			return err
		case string:
			value, ok := values[strings.TrimSuffix(path, "/")]
			if !ok {
				return nil
			}
			end := int(decoder.InputOffset())
			start := before + bytes.IndexByte(body[before:end], '"')
			encoded, err := json.Marshal(value)
			if err != nil {
				return err
			}
			out = append(append(out, body[copied:start]...), encoded...)
			copied = end
		}
		return nil
	}
	if walk("") != nil || copied == 0 {
		return body
	}
	return append(out, body[copied:]...)
}
