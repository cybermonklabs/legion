package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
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
	if refusal, refused := errors.AsType[visible.Refusal](err); refused {
		return frameDrops(string(refusal))
	}
	switch {
	case errors.Is(err, roleframe.ErrPrototypeKey):
		return frameDrops(withheldPrototypeKey)
	case errors.Is(err, roleframe.ErrAmbiguousKey):
		return frameDrops(withheldAmbiguousKey)
	case errors.Is(err, frameprojects.ErrDispatchProjectUnread):
		return frameDrops(withheldDispatchProjectUnread)
	case errors.Is(err, visible.ErrPrivateName):
		return frameDrops(withheldProjectNotHeld)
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
	unnamedRole   bool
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
	if name, _ := scope.copied.PrivateName(); name != nil {
		switch {
		case name.Err != nil:
			return frameUnread(name.Err)
		case !slices.Contains(projects, name.Project):
			return frameDrops(withheldProjectNotHeld)
		}
		if verdict := edgeRulesVerdict(repositories, projects, edgeLoginRules(scope.copied.Login)); verdict.action != framePass {
			return verdict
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
	text := scope.copied.TextFor(visible.Reader{Session: scope.reader})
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
		case rule.Login != "":
			if !rule.Login.FulfilledBy(func(project string) bool { return slices.Contains(projects, project) }) {
				return frameDrops(rule.Reason)
			}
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
