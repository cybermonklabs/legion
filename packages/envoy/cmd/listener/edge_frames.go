package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/session"
)

const withheldProjectNotHeld = "project_not_held"

const withheldAmbiguousKey = "ambiguous_key"

const withheldPrototypeKey = "prototype_key"

const withheldDispatchProjectUnread = "dispatch_project_unread"

const withheldAnotherSessionForm = "another_session_form"

const withheldShownFormSubject = "shown_form_subject"

func frameUnread(err error) frameVerdict {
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
}

func (verdict frameVerdict) data(data []byte) []byte {
	if verdict.projected != nil {
		return *verdict.projected
	}
	return data
}

func framePasses() frameVerdict             { return frameVerdict{action: framePass} }
func frameDrops(reason string) frameVerdict { return frameVerdict{action: frameDrop, reason: reason} }
func frameEnds(reason string) frameVerdict  { return frameVerdict{action: frameEnd, reason: reason} }
func frameHolds() frameVerdict              { return frameVerdict{action: frameHold, reason: withheldNotAdmitted} }
func frameAnswerUnknownVerdict() frameVerdict {
	return frameVerdict{action: frameAnswerUnknown, reason: withheldAnswerUnknown}
}
func frameGivesBack() frameVerdict { return frameVerdict{action: frameGiveBack} }

func edgeFrameVerdict(repositories *edgeRepositories, projects []string, scope copyScope) frameVerdict {
	canonical := func(subject string) string { return subject }
	if repositories != nil {
		canonical = repositories.renames.CanonicalTopic
	}
	event, place := edgeFrameRules(scope, canonical)
	if verdict := edgeRulesVerdict(repositories, projects, event); verdict.action != framePass {
		return verdict
	}
	cut := framePasses()
	if scope.text.Owner != "" {
		cut = cutFrame(scope.text, func(project string) bool { return slices.Contains(projects, project) }, nil)
	}
	if cut.action != framePass {
		return cut
	}
	verdict := edgeRulesVerdict(repositories, projects, place)
	verdict.projected = cut.projected
	return verdict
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

func cutFrame(text frameprojects.Text, sees func(string) bool, seesUnknownReplySource func() bool) frameVerdict {
	shown, err := text.Cut(sees, seesUnknownReplySource)
	if err != nil {
		return frameUnread(err)
	}
	if bytes.Equal(shown, text.Data) {
		return framePasses()
	}
	projected := json.RawMessage(shown)
	return frameVerdict{action: framePass, projected: &projected}
}

var (
	directMessageEventKeys = []string{"id", "issue_key", "artifact_id", "project", "seq", "type", "actor", "notify", "created_at", "payload"}
	directMessageKeys      = []string{"id", "issue_key", "author", "body", "target", "in_reply_to", "broadcast_id",
		"created_at", "edited_at", "deleted_at", "deleted_by", "deliveries", "reply_block", "body_truncated", "reply_body", "thread_target"}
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
	admitted map[string]edgeAdmission
}

type edgeAdmission struct {
	projects []string
	at       time.Time
}

const edgeAdmissionGrace = relayPruneInterval

func (a *edgeAdmissions) admit(sessionID string, projects []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.admitted == nil {
		a.admitted = map[string]edgeAdmission{}
	}
	a.admitted[sessionID] = edgeAdmission{projects: slices.Clone(projects), at: time.Now()}
}

func (a *edgeAdmissions) of(sessionID string) ([]string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	admission, admitted := a.admitted[sessionID]
	return admission.projects, admitted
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
