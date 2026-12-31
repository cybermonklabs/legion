package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/session"
)

const withheldProjectNotHeld = "project_not_held"

const withheldAmbiguousKey = "ambiguous_key"

const withheldPrototypeKey = "prototype_key"

const withheldDispatchProjectUnread = "dispatch_project_unread"

const withheldAnotherSessionForm = "another_session_form"

const withheldSessionList = "session_list"

const withheldShownFormSubject = "shown_form_subject"

func frameUnread(err error) frameVerdict {
	if failure, failed := errors.AsType[*frameprojects.Failure](err); failed {
		return frameVerdict{action: frameDrop, reason: withheldFrameUnread, failure: failure}
	}
	switch {
	case errors.Is(err, roleframe.ErrPrototypeKey):
		return frameDrops(withheldPrototypeKey)
	case errors.Is(err, roleframe.ErrAmbiguousKey):
		return frameDrops(withheldAmbiguousKey)
	case errors.Is(err, frameprojects.ErrDispatchProjectUnread):
		return frameDrops(withheldDispatchProjectUnread)
	}
	return frameDrops(withheldFrameUnread)
}

const withheldNotAdmitted = "not_admitted"

type frameAction uint8

const (
	framePass frameAction = iota
	frameDrop
	frameHold
	frameAnswerUnknown
	frameGiveBack
	frameEnd
)

type frameVerdict struct {
	action        frameAction
	reason        string
	answered      bool
	storedSubject string
	projected     *json.RawMessage
	judgedBy      string
	failure       *frameprojects.Failure
	source        *sourceJudgment
}

func (verdict frameVerdict) data(data []byte) []byte {
	if verdict.projected != nil {
		return *verdict.projected
	}
	return data
}

func lastFrameStep(verdict frameVerdict, data []byte, toSession bool, sessionID string, logger *logging.Logger) frameVerdict {
	if verdict.action == framePass && toSession {
		passed := verdict.data(data)
		shown, err := frameprojects.WithoutListenerFields(passed)
		if err != nil {
			verdict = frameUnread(err)
		} else if !bytes.Equal(shown, passed) {
			projected := json.RawMessage(shown)
			verdict.projected = &projected
		}
	}
	if failure := verdict.failure; failure != nil {
		logger.Error("listener: the code that cuts a Dispatch event for its reader failed, so the session does not get the event",
			slog.String("session_id", sessionID), slog.String("event_id", failure.EventID), slog.String("event_type", failure.Kind),
			slog.Any("error", failure), slog.String("stack", string(failure.Stack)))
	}
	return verdict
}

func framePasses() frameVerdict             { return frameVerdict{action: framePass} }
func frameDrops(reason string) frameVerdict { return frameVerdict{action: frameDrop, reason: reason} }
func frameEnds(reason string) frameVerdict  { return frameVerdict{action: frameEnd, reason: reason} }
func frameHolds() frameVerdict              { return frameVerdict{action: frameHold, reason: withheldNotAdmitted} }
func frameAnswerUnknownVerdict() frameVerdict {
	return frameVerdict{action: frameAnswerUnknown, reason: withheldAnswerUnknown}
}
func frameGivesBack() frameVerdict { return frameVerdict{action: frameGiveBack} }
func frameFailsSourceRule(judged sourceJudgment) frameVerdict {
	return frameVerdict{action: frameDrop, reason: judged.reason, source: &judged}
}

func edgeFrameVerdict(repositories *edgeRepositories, projects []string, scope copyScope) frameVerdict {
	if scope.refusal != "" {
		return frameDrops(scope.refusal)
	}
	if project, refused, record := privateRecordFrame(scope); record {
		switch {
		case refused.action != framePass:
			return refused
		case !slices.Contains(projects, project):
			return frameDrops(withheldProjectNotHeld)
		}
		return cutForProjects(scope, projects)
	}
	canonical := func(subject string) string { return subject }
	if repositories != nil {
		canonical = repositories.renames.CanonicalTopic
	}
	event, place := edgeFrameRules(scope, canonical)
	if verdict := edgeRulesVerdict(repositories, projects, event); verdict.action != framePass {
		return verdict
	}
	cut := cutForProjects(scope, projects)
	if cut.action != framePass {
		return cut
	}
	verdict := edgeRulesVerdict(repositories, projects, place)
	verdict.projected = cut.projected
	return verdict
}

func cutForProjects(scope copyScope, projects []string) frameVerdict {
	text := scope.readableText()
	if text.Event == nil {
		return framePasses()
	}
	return cutFrame(text, frameprojects.Reader{Session: scope.reader, Sees: func(project string) bool {
		return project != "" && slices.Contains(projects, project)
	}})
}

func edgeRulesVerdict(repositories *edgeRepositories, projects []string, rules []session.ExpiryAccessRule) frameVerdict {
	passed := framePasses()
	for _, rule := range rules {
		switch {
		case rule.ReadRepository:
			verdict := repositories.ruleVerdict(projects, rule)
			if verdict.action != framePass {
				return verdict
			}
			passed = verdict
		case rule.Project == "":
			return frameDrops(rule.Reason)
		case !slices.Contains(projects, rule.Project):
			return frameDrops(cmp.Or(rule.Reason, withheldProjectNotHeld))
		}
	}
	return passed
}

func frameIsJSON(data []byte) bool {
	return json.Valid(roleframe.TrimBOM(data))
}

func (s copyScope) readableText() frameprojects.Text {
	text := s.text
	if s.direct && s.ownSubject() {
		text.EventErr = nil
	}
	if project, verdict, record := privateRecordFrame(s); record && verdict.action == framePass {
		text.Owner, text.EventErr = project, nil
	}
	return text
}

func cutFrame(text frameprojects.Text, reader frameprojects.Reader) frameVerdict {
	projected, err := copyrules.Cut(text, reader)
	switch {
	case err != nil:
		return frameUnread(err)
	case projected == nil:
		return framePasses()
	}
	return frameVerdict{action: framePass, projected: &projected}
}

var (
	directMessageEventKeys = []string{"id", "issue_key", "artifact_id", "project", "seq", "type", "actor", "notify", "created_at", "payload"}
	directMessageKeys      = []string{"id", "issue_key", "author", "body", "target", "in_reply_to", "broadcast_id",
		"created_at", "edited_at", "deleted_at", "deleted_by", "deliveries", "reply_block", "body_truncated", "reply_body", "thread_target",
		"inherited_target", "payload_omitted"}
)

func directMessageSession(event map[string]json.RawMessage, delivery json.RawMessage) (string, error) {
	if roleframe.JSONText(event["project"]) != "" || roleframe.JSONText(event["issue_key"]) != "" ||
		!jsonKeysAmong(event, directMessageEventKeys...) || roleframe.JSONText(event["type"]) != "message.created" ||
		roleframe.JSONText(event["artifact_id"]) != "" {
		return "", nil
	}
	steps, err := roleframe.JSONObject(delivery)
	if err != nil || steps == nil || !jsonKeysAmong(steps, "attempt", "mode") {
		return "", err
	}
	message, err := roleframe.JSONObject(event["payload"])
	if err != nil || message == nil {
		return "", err
	}
	target, thread := roleframe.JSONText(message["target"]), roleframe.JSONText(message["thread_target"])
	session, named := strings.CutPrefix(target, "session:")
	if !named || !jsonKeysAmong(message, directMessageKeys...) || roleframe.JSONText(message["issue_key"]) != "" || (thread != "" && thread != target) {
		return "", nil
	}
	return session, nil
}

var directPostKeys = []string{"id", "issue_key", "artifact_id", "artifact_name", "direct_session_id", "broadcast_id",
	"author", "body", "body_truncated", "reply_to", "answers", "ask_id", "thread_root_id", "created_at", "edited_at",
	"deleted_at", "deleted_by", "mentions", "deliveries", "reply_block", "reply_with", "payload_omitted"}

func directPostSession(event map[string]json.RawMessage, delivery json.RawMessage) (string, error) {
	if !jsonKeysAmong(event, directMessageEventKeys...) || roleframe.JSONText(event["type"]) != "comment.created" ||
		!jsonNull(event["issue_key"]) || !jsonNull(event["artifact_id"]) {
		return "", nil
	}
	line, err := roleframe.JSONObject(delivery)
	if err != nil || line == nil || !jsonKeysAmong(line, "attempt", "mode", "comment_id", "target") {
		return "", err
	}
	target := roleframe.JSONText(line["target"])
	session, named := strings.CutPrefix(target, "session:")
	if !named || session == "" {
		return "", nil
	}
	post, err := roleframe.JSONObject(event["payload"])
	if err != nil || post == nil {
		return "", err
	}
	if !jsonKeysAmong(post, directPostKeys...) || roleframe.JSONText(post["id"]) == "" || roleframe.JSONText(line["comment_id"]) != roleframe.JSONText(post["id"]) ||
		roleframe.JSONText(post["direct_session_id"]) != session || !jsonNull(post["issue_key"]) || !jsonNull(post["artifact_id"]) ||
		!jsonNull(post["ask_id"]) || !jsonEmptyText(post["artifact_name"]) || !jsonNullOrText(post["broadcast_id"]) {
		return "", nil
	}
	mentions, listed, err := jsonObjectList(post["mentions"])
	if err != nil || !listed || len(mentions) != 1 || roleframe.JSONText(mentions[0]["target"]) != target {
		return "", err
	}
	attempts, listed, err := jsonObjectList(post["deliveries"])
	if err != nil || !listed {
		return "", err
	}
	for _, attempt := range attempts {
		if roleframe.JSONText(attempt["target"]) != target {
			return "", nil
		}
	}
	return session, nil
}

func jsonNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func jsonNullOrText(raw json.RawMessage) bool {
	var text *string
	return json.Unmarshal(raw, &text) == nil
}

func jsonEmptyText(raw json.RawMessage) bool {
	var text *string
	return json.Unmarshal(raw, &text) == nil && text != nil && *text == ""
}

func jsonObjectList(raw json.RawMessage) ([]map[string]json.RawMessage, bool, error) {
	if raw == nil || jsonNull(raw) {
		return nil, true, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil, false, nil
	}
	objects := make([]map[string]json.RawMessage, len(items))
	for index, item := range items {
		object, err := roleframe.JSONObject(item)
		if err != nil || object == nil {
			return nil, false, err
		}
		objects[index] = object
	}
	return objects, true, nil
}

func jsonKeysAmong(fields map[string]json.RawMessage, keys ...string) bool {
	for name := range fields {
		if !slices.Contains(keys, name) {
			return false
		}
	}
	return true
}

type edgeAdmissions struct {
	mu       sync.Mutex
	admitted map[string]*edgeAdmission
	replaced map[string]*edgeAdmission
	underWay map[string]int
	claimed  map[string]claimDuringRegistration
	turns    uint64
}

type claimDuringRegistration struct {
	projects []string
	landed   bool
}

type edgeAdmission struct {
	projects []string
	revision uint64
	at       time.Time
	turn     uint64
}

const edgeAdmissionGrace = relayPruneInterval

func (a *edgeAdmissions) admitUnstored(sessionID string, projects []string) (ended func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.underWay == nil {
		a.underWay, a.replaced = map[string]int{}, map[string]*edgeAdmission{}
	}
	if a.underWay[sessionID] == 0 {
		a.replaced[sessionID] = a.admitted[sessionID]
	}
	a.put(sessionID, projects, 0, a.nextTurn())
	a.underWay[sessionID]++
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.underWay[sessionID]--; a.underWay[sessionID] == 0 {
			delete(a.underWay, sessionID)
			delete(a.replaced, sessionID)
		}
	}
}

func (a *edgeAdmissions) withdrawUnstored(sessionID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	admission, admitted := a.admitted[sessionID]
	if !admitted || admission.revision != 0 || a.underWay[sessionID] != 1 {
		return
	}
	if replaced := a.replaced[sessionID]; replaced != nil {
		a.admitted[sessionID] = replaced
	} else {
		delete(a.admitted, sessionID)
	}
}

func (a *edgeAdmissions) admitAt(sessionID string, projects []string, revision uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.putAt(sessionID, projects, revision, a.nextTurn())
}

func (a *edgeAdmissions) admitClaim(sessionID string, projects []string, revision uint64, landed bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.underWay[sessionID] == 0 {
		a.putClaim(sessionID, projects, revision, landed)
		return
	}
	if a.claimed == nil {
		a.claimed = map[string]claimDuringRegistration{}
	}
	a.claimed[sessionID] = claimDuringRegistration{projects: slices.Clone(projects), landed: landed || a.claimed[sessionID].landed}
}

func (a *edgeAdmissions) admitClaimedMeanwhile(sessionID string, named func(projects []string) (revision uint64, stored bool)) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	claim, claimed := a.claimed[sessionID]
	if !claimed || a.underWay[sessionID] != 0 {
		return false
	}
	delete(a.claimed, sessionID)
	revision, stored := named(claim.projects)
	if stored {
		a.putClaim(sessionID, claim.projects, revision, claim.landed)
	}
	return stored
}

func (a *edgeAdmissions) putClaim(sessionID string, projects []string, revision uint64, landed bool) {
	turn := a.turnOf(sessionID)
	if landed {
		turn = a.nextTurn()
	}
	a.putAt(sessionID, projects, revision, turn)
}

func (a *edgeAdmissions) putAt(sessionID string, projects []string, revision, turn uint64) {
	if admission, admitted := a.admitted[sessionID]; !admitted || admission.revision <= revision {
		a.put(sessionID, projects, revision, turn)
	}
}

func (a *edgeAdmissions) put(sessionID string, projects []string, revision, turn uint64) {
	if a.admitted == nil {
		a.admitted = map[string]*edgeAdmission{}
	}
	a.admitted[sessionID] = &edgeAdmission{projects: slices.Clone(projects), revision: revision, at: time.Now(), turn: turn}
}

func (a *edgeAdmissions) nextTurn() uint64 {
	a.turns++
	return a.turns
}

func (a *edgeAdmissions) turnOf(sessionID string) uint64 {
	if admission, admitted := a.admitted[sessionID]; admitted {
		return admission.turn
	}
	return 0
}

func (a *edgeAdmissions) held(sessionID string) (turn uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.turnOf(sessionID)
}

func (a *edgeAdmissions) stands(sessionID string, held uint64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.standsLocked(sessionID, held)
}

func (a *edgeAdmissions) standsLocked(sessionID string, held uint64) bool {
	admission, admitted := a.admitted[sessionID]
	return !admitted || admission.turn == held && a.underWay[sessionID] == 0
}

func (a *edgeAdmissions) narrow(sessionID string, held uint64, named []string, revision uint64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	admission, admitted := a.admitted[sessionID]
	ofAnOlderEntry := admitted && a.underWay[sessionID] == 0 && admission.revision < revision
	if !ofAnOlderEntry && !a.standsLocked(sessionID, held) {
		return false
	}
	if admitted {
		admission.projects, admission.revision = session.KeptProjects(admission.projects, named), max(admission.revision, revision)
	}
	return true
}

func (a *edgeAdmissions) of(sessionID string) ([]string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	admission, admitted := a.admitted[sessionID]
	if !admitted {
		return nil, false
	}
	return admission.projects, true
}

func (a *edgeAdmissions) prune(cutoff time.Time, gone func(sessionID string) bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for sessionID, admission := range a.admitted {
		if admission.at.Before(cutoff) && gone(sessionID) {
			delete(a.admitted, sessionID)
		}
	}
}
