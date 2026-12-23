package api

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/lonecr"
)

type loneCRRule func(s *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error

// bodyMayHoldJSONLoneCR reports whether raw can hold a lone CR inside a JSON string, where it can
// only be written escaped: a raw CR byte there is not valid JSON.
func bodyMayHoldJSONLoneCR(raw []byte) bool {
	return bytes.Contains(raw, []byte(`\r`)) ||
		bytes.Contains(raw, []byte(`\u000d`)) ||
		bytes.Contains(raw, []byte(`\u000D`))
}

func decodeKeyedV1JSON[T any](r *http.Request, body *keyedBody) (T, bool) {
	var zero T
	if body == nil || body.size == 0 {
		return zero, false
	}
	if jsonContentTypeRefusal(r) != nil {
		return zero, false
	}
	if body.spill == nil && !bodyMayHoldJSONLoneCR(body.head) {
		return zero, false
	}
	reader, err := body.reader()
	if err != nil {
		return zero, false
	}
	var dst T
	decoder := json.NewDecoder(reader)
	if err := decoder.Decode(&dst); err != nil {
		return zero, false
	}
	if decoder.More() {
		return zero, false
	}
	return dst, true
}

func decodeKeyedEOFJSON[T any](body *keyedBody) (T, bool) {
	var zero T
	if body == nil || body.size == 0 {
		return zero, false
	}
	if body.spill == nil && !bodyMayHoldJSONLoneCR(body.head) {
		return zero, false
	}
	reader, err := body.reader()
	if err != nil {
		return zero, false
	}
	var dst T
	decoder := json.NewDecoder(reader)
	if err := decoder.Decode(&dst); err != nil {
		return zero, false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return zero, false
	}
	return dst, true
}

func decodeKeyedEOFJSONString[T any](raw string) (*T, bool) {
	if raw == "" {
		return nil, true
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	var dst T
	if err := decoder.Decode(&dst); err != nil {
		return nil, false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, false
	}
	return &dst, true
}

func decodeKeyedV1Actor(r *http.Request, body *keyedBody) (*model.Actor, bool) {
	if !lonecr.HoldsALoneCR(requestSessionSent(r)) && (body == nil || (body.spill == nil && !bodyMayHoldJSONLoneCR(body.head))) {
		return nil, false
	}
	if body == nil || body.size == 0 {
		return nil, true
	}
	if jsonContentTypeRefusal(r) != nil {
		return nil, false
	}
	reader, err := body.reader()
	if err != nil {
		return nil, false
	}
	var input actorInput
	decoder := json.NewDecoder(reader)
	if err := decoder.Decode(&input); err != nil || decoder.More() {
		return nil, false
	}
	return input.Actor, true
}

func loneCRCheckBodyActor(caller model.Actor, human bool, supplied *model.Actor) error {
	if human || credentialProvesSession(caller) {
		return nil
	}
	return loneCRActorIDRefusal(supplied)
}

func loneCRCheckActQuery(r *http.Request, caller model.Actor) error {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return nil
	}
	if !caller.Credential.Holds(model.ScopePerson) {
		return nil
	}
	credential := caller.Credential
	if credential.TokenID == "" && credential.Session == "" {
		return nil
	}
	return loneCRActSessionRefusal("session", requestSessionSent(r), credential.Session)
}

func loneCRResolvedActSession(r *http.Request, caller model.Actor) (session string, hasAct bool) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return "", false
	}
	if !caller.Credential.Holds(model.ScopePerson) {
		return "", false
	}
	credential := caller.Credential
	if credential.TokenID == "" && credential.Session == "" {
		return "", false
	}
	session = credential.Session
	if named := strings.TrimSpace(requestSessionSent(r)); named != "" {
		if session != "" && named != session {
			return "", false
		}
		session = named
	}
	return session, true
}

func loneCRCheckActBody(r *http.Request, caller model.Actor, supplied *model.Actor) error {
	if err := loneCRCheckActQuery(r, caller); err != nil {
		return err
	}
	session, hasAct := loneCRResolvedActSession(r, caller)
	if !hasAct {
		return nil
	}
	if supplied != nil && supplied.Kind == "session" {
		return loneCRActSessionRefusal("actor.id", supplied.ID, session)
	}
	return nil
}

func loneCRCheckCorrection(r *http.Request, caller model.Actor, human bool, supplied *model.Actor) error {
	if !credentialProvesSession(caller) && !actorNamesWriter(supplied) && caller.Credential.Holds(model.ScopePerson) {
		return loneCRCheckActQuery(r, caller)
	}
	return loneCRCheckBodyActor(caller, human, supplied)
}

func loneCRCheckFollowerOrSubscriber(r *http.Request, caller model.Actor, human bool, supplied *model.Actor, sessionID string, checkPath bool) error {
	if checkPath {
		// A path blank but for a lone CR is refused here too: followerPathSession answers it as a
		// blank id only after the key is claimed, and the key's row holds the path as sent
		// (claimRequestKey).
		if err := loneCRFollowerRefusal(r.PathValue("session_id")); err != nil {
			return err
		}
	}
	if human {
		return loneCRCheckActQuery(r, caller)
	}
	if credentialProvesSession(caller) {
		// A session actor whose id trims to nothing names no other writer: sessionOrPersonActor
		// reads the request as the caller's act and refuses its lone CR in actSessionFromBody, after
		// the key is claimed, unless this check refuses it first.
		if actorNamesWriter(supplied) && (supplied.Kind != "session" || namesAnotherSession(supplied.ID, caller.ID)) {
			return nil
		}
		if caller.ID == sessionID {
			return nil
		}
		if caller.Credential.Holds(model.ScopePerson) {
			return loneCRCheckActBody(r, caller, supplied)
		}
		return nil
	}
	if supplied != nil && supplied.Kind == "session" && strings.TrimSpace(supplied.ID) != "" && supplied.ID == sessionID {
		return loneCRActorIDRefusal(supplied)
	}
	if caller.Credential.Holds(model.ScopePerson) {
		return loneCRCheckActBody(r, caller, supplied)
	}
	return nil
}

// namesAnotherSession reports whether a session actor's id names a session other than caller's.
func namesAnotherSession(id, caller string) bool {
	named := strings.TrimSpace(id)
	return named != "" && named != caller
}

func loneCRCheckRewordAsk(r *http.Request, caller model.Actor, human bool, supplied *model.Actor) error {
	if !human {
		if credentialProvesSession(caller) {
			if actorNamesWriter(supplied) && (supplied.Kind != "session" || strings.TrimSpace(supplied.ID) != caller.ID) {
				return nil
			}
		} else {
			if supplied == nil || supplied.Kind != "session" || strings.TrimSpace(supplied.ID) == "" {
				return nil
			}
			if err := loneCRActorIDRefusal(supplied); err != nil {
				return err
			}
		}
	}
	if caller.Credential.Holds(model.ScopePerson) {
		return loneCRCheckActBody(r, caller, supplied)
	}
	return nil
}

type keyedUploadParts struct {
	names  []string
	actors []string
}

func readKeyedMultipartParts(r *http.Request, body *keyedBody) (keyedUploadParts, bool) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return keyedUploadParts{}, false
	}
	reader, err := body.reader()
	if err != nil {
		return keyedUploadParts{}, false
	}
	mr := multipart.NewReader(reader, params["boundary"])
	var out keyedUploadParts
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			return out, true
		}
		if err != nil {
			return keyedUploadParts{}, false
		}
		if part.FileName() != "" {
			_ = part.Close()
			continue
		}
		name := part.FormName()
		if name != "name" && name != "actor" {
			_ = part.Close()
			continue
		}
		// Bound each form-value read so a malformed giant field cannot fill RAM before the handler rejects it.
		raw, err := io.ReadAll(io.LimitReader(part, 1<<20+1))
		_ = part.Close()
		if err != nil || len(raw) > 1<<20 {
			return keyedUploadParts{}, false
		}
		if name == "name" {
			out.names = append(out.names, string(raw))
		} else {
			out.actors = append(out.actors, string(raw))
		}
	}
}

func loneCRV1UploadRule(agentOwner bool) loneCRRule {
	return func(_ *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			return nil
		}
		switch mediaType {
		case "application/json":
			if agentOwner {
				return nil
			}
			input, ok := decodeKeyedEOFJSON[struct {
				Name    string       `json:"name"`
				Primary *bool        `json:"primary"`
				Actor   *model.Actor `json:"actor"`
			}](body)
			if !ok || input.Primary != nil {
				return nil
			}
			if err := loneCRArtifactNameRefusal(input.Name); err != nil {
				return err
			}
			return loneCRCheckBodyActor(caller, human, input.Actor)
		case "multipart/form-data":
			parts, ok := readKeyedMultipartParts(r, body)
			if !ok {
				return nil
			}
			query := r.URL.Query()
			firstValue := func(key string, formValues []string) (string, bool) {
				if vals, present := query[key]; present && len(vals) > 0 {
					return vals[0], true
				}
				if len(formValues) > 0 {
					return formValues[0], true
				}
				return "", false
			}
			var supplied *model.Actor
			if rawActor, present := firstValue("actor", parts.actors); present {
				var parsed bool
				supplied, parsed = decodeKeyedEOFJSONString[model.Actor](rawActor)
				if !parsed {
					return nil
				}
			}
			if rawName, present := firstValue("name", parts.names); present {
				if err := loneCRArtifactNameRefusal(rawName); err != nil {
					return err
				}
			}
			return loneCRCheckBodyActor(caller, human, supplied)
		default:
			return nil
		}
	}
}

func loneCRV2UploadRule(agentOwner bool) loneCRRule {
	return func(_ *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error {
		mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mediaType == "multipart/form-data" {
			parts, ok := readKeyedMultipartParts(r, body)
			if !ok {
				return nil
			}
			if len(parts.names) > 1 || len(parts.actors) > 1 {
				return nil
			}
			var supplied *model.Actor
			if len(parts.actors) == 1 {
				var a model.Actor
				if err := json.Unmarshal([]byte(parts.actors[0]), &a); err != nil {
					return nil
				}
				supplied = &a
			}
			if len(parts.names) == 1 {
				if err := loneCRArtifactNameRefusal(parts.names[0]); err != nil {
					return err
				}
			}
			return loneCRCheckBodyActor(caller, human, supplied)
		}
		if agentOwner {
			return nil
		}
		input, ok := decodeKeyedV1JSON[struct {
			Name    string       `json:"name"`
			Primary *bool        `json:"primary"`
			Actor   *model.Actor `json:"actor"`
		}](r, body)
		if !ok || input.Primary != nil {
			return nil
		}
		if err := loneCRArtifactNameRefusal(input.Name); err != nil {
			return err
		}
		return loneCRCheckBodyActor(caller, human, input.Actor)
	}
}

func loneCRActQueryRule(_ *server, r *http.Request, caller model.Actor, _ bool, _ *keyedBody) error {
	return loneCRCheckActQuery(r, caller)
}

// loneCRGoingRunCreateRule holds a run's create to the act's ?session check only where
// createGoingRun reaches that check: after goingGrantOf, whose 403 RUN_NEEDS_PERSON_CREDENTIAL to
// a credential that starts no run, a broker-issued token among them, is left to the handler.
func loneCRGoingRunCreateRule(s *server, r *http.Request, caller model.Actor, _ bool, _ *keyedBody) error {
	if _, err := s.goingGrantOf(r); err != nil {
		return nil
	}
	return loneCRCheckActQuery(r, caller)
}

func loneCRV2BodyActorRule[T any](actorOf func(T) *model.Actor) loneCRRule {
	return func(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
		return loneCRCheckBodyActor(caller, human, actorOf(v2Body[T](r)))
	}
}

func loneCRV2CorrectionRule[T any](actorOf func(T) *model.Actor) loneCRRule {
	return func(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
		return loneCRCheckCorrection(r, caller, human, actorOf(v2Body[T](r)))
	}
}

func loneCRV2ActBodyRule[T any](actorOf func(T) *model.Actor) loneCRRule {
	return func(_ *server, r *http.Request, caller model.Actor, _ bool, _ *keyedBody) error {
		return loneCRCheckActBody(r, caller, actorOf(v2Body[T](r)))
	}
}

// loneCRV2NewIssueSettingsRule holds the new-issue settings' write to putNewIssueSettings' order:
// the body actor first, and the label and session only once the body names both, since a body
// that leaves one out is refused for it first.
func loneCRV2NewIssueSettingsRule(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	input := v2Body[putNewIssueSettingsInput](r)
	if err := loneCRCheckBodyActor(caller, human, input.Actor); err != nil {
		return err
	}
	decoded, _ := decodedV2(r)
	label, hasLabel := decoded.members["label"]
	session, hasSession := decoded.members["session"]
	if !hasLabel || !hasSession || string(label) == "null" || string(session) == "null" {
		return nil
	}
	return loneCRNewIssueSettingsRefusal(input.Label, input.Session)
}

func loneCRV2ArtifactRenameRule(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	body := v2Body[renameArtifactInput](r)
	if err := loneCRCheckCorrection(r, caller, human, body.Actor); err != nil {
		return err
	}
	return loneCRArtifactNameRefusal(body.Name)
}

func loneCRV2AskPatchRule(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	input := v2Body[editAskV2Input](r)
	reword := input.Question != nil || input.Options != nil || input.Multiple != nil || input.Urgency != nil
	if input.AskedOf != nil && reword {
		return nil
	}
	if input.AskedOf != nil {
		return loneCRCheckActQuery(r, caller)
	}
	return loneCRCheckRewordAsk(r, caller, human, input.Actor)
}

func loneCRV2AskStateRule(s *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	switch arm := v2BodyArm(r).(type) {
	case resolveAskStateInput:
		if err := loneCRCheckBodyActor(caller, human, arm.Actor); err != nil {
			return err
		}
		return loneCRCheckAskCloser(s, r, caller, human, arm.Actor)
	case answerAskStateInput:
		return loneCRCheckAskStateNoOp(s, r, caller, arm.Actor, false)
	case declineAskStateInput:
		return loneCRCheckAskStateNoOp(s, r, caller, arm.Actor, true)
	}
	return nil
}

// loneCRCheckAskCloser holds a resolve or a retract that askCloser records as the person (a
// session's close of another session's ask, on a credential whose act on it is the person's) to
// the act's checks, which personWithAgent makes there. The ask's author decides it, as there. The
// closing session is the one bearerSessionActor resolves, read here without its access-log note,
// since a refused request names no caller; a body actor it answers 403 ACTOR_SESSION_MISMATCH
// before askCloser runs is left to it.
func loneCRCheckAskCloser(s *server, r *http.Request, caller model.Actor, human bool, supplied *model.Actor) error {
	if human || s == nil || s.deps.Store == nil || s.deps.Store.Pool == nil || !actsAsPerson(r, caller.Credential.Holds(model.ScopePerson)) {
		return nil
	}
	closer := model.Actor{Kind: "session", ID: caller.ID}
	if credentialProvesSession(caller) {
		if actorNamesWriter(supplied) && (supplied.Kind != "session" || strings.TrimSpace(supplied.ID) != caller.ID) {
			return nil
		}
	} else {
		if supplied == nil || supplied.Kind != "session" || strings.TrimSpace(supplied.ID) == "" {
			return nil
		}
		closer.ID = supplied.ID
	}
	ask, err := s.loadAsk(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil || ask.Author.SameAs(closer) {
		return nil
	}
	return loneCRCheckActBody(r, caller, supplied)
}

func loneCRCheckAskStateNoOp(s *server, r *http.Request, caller model.Actor, supplied *model.Actor, decline bool) error {
	if err := loneCRCheckActQuery(r, caller); err != nil {
		return err
	}
	session, hasAct := loneCRResolvedActSession(r, caller)
	if !hasAct || supplied == nil || supplied.Kind != "session" {
		return nil
	}
	if err := loneCRActSessionRefusal("actor.id", supplied.ID, session); err != nil {
		return err
	}
	if !lonecr.HoldsALoneCR(supplied.ID) || s == nil || s.deps.Store == nil || s.deps.Store.Pool == nil {
		return nil
	}
	// On an equal-PUT no-op, putAskStateV2 checks actor.id before actSessionFromBody's session
	// comparison, so a broker token's mismatched lone-CR actor.id is refused ACT_SESSION_INPUT
	// instead of 403 ACTOR_SESSION_MISMATCH.
	ask, err := s.loadAsk(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		return nil
	}
	alreadyInState := ask.State == "answered" && ask.Answer != nil
	if decline {
		alreadyInState = ask.State == "resolved" && ask.Resolution != nil && ask.Resolution.Kind == model.AskResolutionDeclined
	}
	if alreadyInState {
		return loneCRActSessionRefusal("actor.id", supplied.ID, "")
	}
	return nil
}

func loneCRV2AskFollowerRule(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	body := v2Body[actorInput](r)
	return loneCRCheckFollowerOrSubscriber(r, caller, human, body.Actor, strings.TrimSpace(r.PathValue("session_id")), true)
}

func loneCRV2SubscriberRule(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	body := v2Body[actorInput](r)
	return loneCRCheckFollowerOrSubscriber(r, caller, human, body.Actor, r.PathValue("session_id"), false)
}

func loneCRV2CommentStateRule(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	switch arm := v2BodyArm(r).(type) {
	case resolveCommentStateInput:
		return loneCRCheckBodyActor(caller, human, arm.Actor)
	case commentStateInput:
		return loneCRCheckCorrection(r, caller, human, arm.Actor)
	}
	return nil
}

func loneCRV2BroadcastRule(_ *server, r *http.Request, caller model.Actor, _ bool, _ *keyedBody) error {
	if err := loneCRCheckActQuery(r, caller); err != nil {
		return err
	}
	return loneCRBroadcastSessionsRefusal(v2Body[createBroadcastV2Input](r).SessionIDs)
}

func loneCRV2InterruptRule(_ *server, r *http.Request, caller model.Actor, _ bool, _ *keyedBody) error {
	if err := loneCRCheckActQuery(r, caller); err != nil {
		return err
	}
	return loneCRInterruptTurnIDRefusal(v2Body[agentInterruptInput](r).TurnID)
}

func loneCRV2DeployRule(_ *server, r *http.Request, _ model.Actor, _ bool, _ *keyedBody) error {
	body := v2Body[deployInput](r)
	return loneCRDeployRefusal(body.URL, body.ConfigFingerprint)
}

func loneCRV2IssueCreateRule(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	body := v2Body[createIssueInput](r)
	if err := loneCRCheckBodyActor(caller, human, body.Actor); err != nil {
		return err
	}
	return loneCRLabelsRefusal("labels", body.Labels)
}

func loneCRV2IssuePatchRule(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	body := v2Body[patchIssueV2Input](r)
	if body.isStatusChange() {
		return loneCRCheckBodyActor(caller, human, body.Actor)
	}
	if body.DesignGates != nil {
		if err := loneCRDesignGateArtifactRefusal(*body.DesignGates); err != nil {
			return err
		}
	}
	if err := loneCRCheckBodyActor(caller, human, body.Actor); err != nil {
		return err
	}
	if body.Labels != nil {
		if err := loneCRLabelsRefusal("labels", *body.Labels); err != nil {
			return err
		}
	}
	if body.LabelsAdd != nil {
		if err := loneCRLabelsRefusal("labels_add", *body.LabelsAdd); err != nil {
			return err
		}
	}
	if body.ExternalLinks != nil {
		if err := loneCRExternalLinkRefusal(*body.ExternalLinks); err != nil {
			return err
		}
	}
	return nil
}

func loneCRV2ResultsRule(dryRun bool) loneCRRule {
	return func(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
		body := v2Body[checkResultInput](r)
		if err := loneCRCheckBodyActor(caller, human, body.Actor); err != nil {
			return err
		}
		return loneCRResultScreenshotsRefusal(body.Screenshots, dryRun)
	}
}

// loneCRV2StepCommitsRule judges the writer before its fix_check, as putIssueStepCommits does
// (requireStepWriter): the act of a caller that holds the person scope, an assignee, is held as
// any person's act is, and the daemon's fix_check only where the actor is a daemon that writes the
// issue's records.
func loneCRV2StepCommitsRule(s *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	body := v2Body[stepCommitsInput](r)
	if err := loneCRCheckActBody(r, caller, body.Actor); err != nil {
		return err
	}
	if err := loneCRFixCheckRefusal(body.FixCheck); err == nil {
		return nil
	}
	var actor model.Actor
	switch {
	case human || credentialProvesSession(caller):
		actor = caller.Recorded()
	case body.Actor != nil && body.Actor.Kind == "session" && strings.TrimSpace(body.Actor.ID) != "":
		actor = model.Actor{Kind: "session", ID: body.Actor.ID, Owner: caller.Owner, Service: caller.Service}
	default:
		return nil
	}
	if !s.isIssueDaemon(r, actor, r.PathValue("key")) {
		return nil
	}
	return loneCRFixCheckRefusal(body.FixCheck)
}

func loneCRV2MarkRule(_ *server, r *http.Request, caller model.Actor, _ bool, _ *keyedBody) error {
	if err := loneCRCheckActQuery(r, caller); err != nil {
		return err
	}
	if arm, ok := v2BodyArm(r).(issueMarkV2Input); ok {
		if err := loneCRCheckActBody(r, caller, arm.Actor); err != nil {
			return err
		}
		return loneCRPinnedItemsRefusal(arm.PinnedItems)
	}
	return nil
}

func loneCRV2MarksRule(_ *server, r *http.Request, caller model.Actor, _ bool, _ *keyedBody) error {
	if err := loneCRCheckActQuery(r, caller); err != nil {
		return err
	}
	body := v2Body[marksPatchV2Input](r)
	if len(body.Items) > 0 && (body.Filter != nil || body.Set != nil) {
		return nil
	}
	for _, item := range body.Items {
		write, err := markItemWrite(item)
		if err != nil {
			return nil
		}
		if arm, ok := write.arm.(issueMarkV2Input); ok {
			if err := loneCRCheckActBody(r, caller, arm.Actor); err != nil {
				return err
			}
			if err := loneCRPinnedItemsRefusal(arm.PinnedItems); err != nil {
				return err
			}
		}
	}
	return nil
}

func loneCRV2ProjectPatchRule(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	body := v2Body[patchProjectV2Input](r)
	if body.DefaultAssignee != nil || (body.ProvenSessions != nil && !*body.ProvenSessions) {
		return loneCRCheckSettingsWriter(r, caller, human, body.Actor)
	}
	return loneCRCheckBodyActor(caller, human, body.Actor)
}

// loneCRCheckSettingsWriter holds a write to settingsWriter's order: a caller holding the person
// scope has actingPerson's ?session check, a body that names a writer has its actor's, and any
// other caller has its ?session refused against the session its credential proved, but for a CR
// alone from a credential that proved none, which the handler refuses 400 ACTOR_KIND.
func loneCRCheckSettingsWriter(r *http.Request, caller model.Actor, human bool, supplied *model.Actor) error {
	if caller.Credential.Holds(model.ScopePerson) {
		return loneCRCheckActQuery(r, caller)
	}
	if actorNamesWriter(supplied) {
		return loneCRCheckBodyActor(caller, human, supplied)
	}
	sent, proven := requestSessionSent(r), ""
	if caller.Credential != nil {
		proven = caller.Credential.Session
	}
	if strings.TrimSpace(sent) == "" && proven == "" {
		return nil
	}
	return loneCRActSessionRefusal("session", sent, proven)
}

func loneCRV2ProjectControllerRule(s *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	body := v2Body[projectControllerInput](r)
	if err := loneCRCheckBodyActor(caller, human, body.Actor); err != nil {
		return err
	}
	session, valid := controllerSessionInput(body.Session)
	if !valid {
		return nil
	}
	statusSession := session
	if len(body.StatusSession) != 0 {
		if statusSession, valid = controllerSessionInput(body.StatusSession); !valid {
			return nil
		}
	}
	if (session == nil && statusSession == nil) || (session != nil && statusSession != nil && *session != *statusSession) {
		return nil
	}
	callerProject, _ := s.callerProject(r)
	writer := issueWriter{actor: caller, credential: caller.Credential, callerProject: callerProject}
	if !writer.provesProjectDaemon(r.PathValue("key")) {
		return nil
	}
	if err := loneCRProjectControllerSessionRefusal("session", session); err != nil || len(body.StatusSession) == 0 {
		return err
	}
	return loneCRProjectControllerSessionRefusal("status_session", statusSession)
}

func loneCRV2SessionGroupCreateRule(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	body := v2Body[createDeliverySessionGroupInput](r)
	if err := loneCRCheckBodyActor(caller, human, body.Actor); err != nil {
		return err
	}
	if err := loneCRSessionGroupNameRefusal(body.Name); err != nil {
		return err
	}
	return loneCRSessionGroupSessionsRefusal("sessions", body.Sessions)
}

func loneCRV2SessionGroupUpdateRule(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	body := v2Body[updateDeliverySessionGroupInput](r)
	if err := loneCRCheckBodyActor(caller, human, body.Actor); err != nil {
		return err
	}
	if body.Name != nil {
		if err := loneCRSessionGroupNameRefusal(*body.Name); err != nil {
			return err
		}
	}
	if err := loneCRSessionGroupSessionsRefusal("add", body.Add); err != nil {
		return err
	}
	return loneCRSessionGroupSessionsRefusal("remove", body.Remove)
}

func loneCRV2DeliveryAcceptStateRule(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	if arm, ok := v2BodyArm(r).(acceptDeliveryStateInput); ok {
		return loneCRCheckBodyActor(caller, human, arm.Actor)
	}
	return nil
}

func loneCRV2ResultRetractStateRule(_ *server, r *http.Request, caller model.Actor, human bool, _ *keyedBody) error {
	if arm, ok := v2BodyArm(r).(retractResultStateInput); ok {
		return loneCRCheckBodyActor(caller, human, arm.Actor)
	}
	return nil
}

func loneCRV1BodyActorRule(_ *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error {
	if human || credentialProvesSession(caller) {
		return nil
	}
	input, ok := decodeKeyedV1JSON[actorInput](r, body)
	if !ok {
		return nil
	}
	return loneCRActorIDRefusal(input.Actor)
}

func loneCRV1ResolveRule(s *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error {
	supplied, ok := decodeKeyedV1Actor(r, body)
	if !ok {
		return nil
	}
	if err := loneCRCheckBodyActor(caller, human, supplied); err != nil {
		return err
	}
	return loneCRCheckAskCloser(s, r, caller, human, supplied)
}

func loneCRV1ActBodyRule(_ *server, r *http.Request, caller model.Actor, _ bool, body *keyedBody) error {
	if err := loneCRCheckActQuery(r, caller); err != nil {
		return err
	}
	input, ok := decodeKeyedV1JSON[actorInput](r, body)
	if !ok {
		return nil
	}
	return loneCRCheckActBody(r, caller, input.Actor)
}

func loneCRV1CorrectionRule(_ *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error {
	supplied, ok := decodeKeyedV1Actor(r, body)
	if !ok {
		return nil
	}
	return loneCRCheckCorrection(r, caller, human, supplied)
}

func loneCRV1NodeStateRule(_ *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error {
	if caller.Credential.Holds(model.ScopePerson) {
		return loneCRCheckActQuery(r, caller)
	}
	return loneCRV1BodyActorRule(nil, r, caller, human, body)
}

func loneCRV1ArtifactRenameRule(_ *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error {
	if err := loneCRV1CorrectionRule(nil, r, caller, human, body); err != nil {
		return err
	}
	input, ok := decodeKeyedV1JSON[struct {
		Name string `json:"name"`
	}](r, body)
	if !ok {
		return nil
	}
	return loneCRArtifactNameRefusal(input.Name)
}

func loneCRV1AskRewordRule(_ *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error {
	supplied, ok := decodeKeyedV1Actor(r, body)
	if !ok {
		return nil
	}
	return loneCRCheckRewordAsk(r, caller, human, supplied)
}

func loneCRV1IssueCreateRule(_ *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error {
	input, ok := decodeKeyedV1JSON[struct {
		Actor  *model.Actor `json:"actor"`
		Labels []string     `json:"labels"`
	}](r, body)
	if !ok {
		return nil
	}
	if err := loneCRCheckBodyActor(caller, human, input.Actor); err != nil {
		return err
	}
	return loneCRLabelsRefusal("labels", input.Labels)
}

func loneCRV1IssuePatchRule(_ *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error {
	input, ok := decodeKeyedV1JSON[struct {
		Actor         *model.Actor          `json:"actor"`
		Labels        *[]string             `json:"labels"`
		LabelsAdd     *[]string             `json:"labels_add"`
		ExternalLinks *[]model.ExternalLink `json:"external_links"`
	}](r, body)
	if !ok {
		return nil
	}
	if err := loneCRCheckBodyActor(caller, human, input.Actor); err != nil {
		return err
	}
	if input.Labels != nil {
		if err := loneCRLabelsRefusal("labels", *input.Labels); err != nil {
			return err
		}
	}
	if input.LabelsAdd != nil {
		if err := loneCRLabelsRefusal("labels_add", *input.LabelsAdd); err != nil {
			return err
		}
	}
	if input.ExternalLinks != nil {
		if err := loneCRExternalLinkRefusal(*input.ExternalLinks); err != nil {
			return err
		}
	}
	return nil
}

func loneCRV1BroadcastRule(_ *server, r *http.Request, caller model.Actor, _ bool, body *keyedBody) error {
	if err := loneCRCheckActQuery(r, caller); err != nil {
		return err
	}
	input, ok := decodeKeyedV1JSON[struct {
		SessionIDs     []string `json:"session_ids"`
		IdempotencyKey *string  `json:"idempotency_key"`
	}](r, body)
	if !ok || input.IdempotencyKey != nil {
		return nil
	}
	return loneCRBroadcastSessionsRefusal(input.SessionIDs)
}

func loneCRV1DeployRule(_ *server, r *http.Request, _ model.Actor, _ bool, body *keyedBody) error {
	input, ok := decodeKeyedV1JSON[struct {
		URL               string  `json:"url"`
		ConfigFingerprint *string `json:"config_fingerprint"`
	}](r, body)
	if !ok {
		return nil
	}
	return loneCRDeployRefusal(input.URL, input.ConfigFingerprint)
}

func loneCRV1SessionGroupCreateRule(_ *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error {
	input, ok := decodeKeyedV1JSON[struct {
		Name     string       `json:"name"`
		Sessions []string     `json:"sessions"`
		Actor    *model.Actor `json:"actor"`
	}](r, body)
	if !ok {
		return nil
	}
	if err := loneCRCheckBodyActor(caller, human, input.Actor); err != nil {
		return err
	}
	if err := loneCRSessionGroupNameRefusal(input.Name); err != nil {
		return err
	}
	return loneCRSessionGroupSessionsRefusal("sessions", input.Sessions)
}

func loneCRV1SessionGroupUpdateRule(_ *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error {
	input, ok := decodeKeyedV1JSON[struct {
		Name   *string      `json:"name"`
		Add    []string     `json:"add"`
		Remove []string     `json:"remove"`
		Actor  *model.Actor `json:"actor"`
	}](r, body)
	if !ok {
		return nil
	}
	if err := loneCRCheckBodyActor(caller, human, input.Actor); err != nil {
		return err
	}
	if input.Name != nil {
		if err := loneCRSessionGroupNameRefusal(*input.Name); err != nil {
			return err
		}
	}
	if err := loneCRSessionGroupSessionsRefusal("add", input.Add); err != nil {
		return err
	}
	return loneCRSessionGroupSessionsRefusal("remove", input.Remove)
}

func loneCRV1ResultsRule(dryRun bool) loneCRRule {
	return func(_ *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error {
		input, ok := decodeKeyedV1JSON[struct {
			Actor       *model.Actor `json:"actor"`
			Screenshots []string     `json:"screenshots"`
		}](r, body)
		if !ok {
			return nil
		}
		if err := loneCRCheckBodyActor(caller, human, input.Actor); err != nil {
			return err
		}
		return loneCRResultScreenshotsRefusal(input.Screenshots, dryRun)
	}
}

var keyedLoneCRRules = map[string]loneCRRule{
	http.MethodPatch + " /api/v1/artifacts/{id}":                                 loneCRV1ArtifactRenameRule,
	http.MethodPatch + " /api/v1/asks/{id}":                                      loneCRV1AskRewordRule,
	http.MethodPatch + " /api/v1/comments/{id}":                                  loneCRV1CorrectionRule,
	http.MethodPatch + " /api/v1/delivery/session-groups/{id}":                   loneCRV1SessionGroupUpdateRule,
	http.MethodPatch + " /api/v1/issues/{key}":                                   loneCRV1IssuePatchRule,
	http.MethodPatch + " /api/v1/me/agent-tokens/{id}":                           loneCRActQueryRule,
	http.MethodPatch + " /api/v1/messages/{id}":                                  loneCRV1CorrectionRule,
	http.MethodPatch + " /api/v1/priorities/{id}":                                loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/agents/{session_id}/artifacts":                   loneCRV1UploadRule(true),
	http.MethodPost + " /api/v1/agents/{session_id}/messages":                    loneCRActQueryRule,
	http.MethodPost + " /api/v1/agents/{session_id}/stream/_test/publish":        loneCRActQueryRule,
	http.MethodPost + " /api/v1/artifacts/{id}/approval-requests":                loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/artifacts/{id}/asks":                             loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/artifacts/{id}/blocks/{block_id}/keep":           loneCRActQueryRule,
	http.MethodPost + " /api/v1/artifacts/{id}/comments":                         loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/artifacts/{id}/edits":                            loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/artifacts/{id}/plan-reviews":                     loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/artifacts/{id}/rebuild":                          loneCRActQueryRule,
	http.MethodPost + " /api/v1/artifacts/{id}/reviews":                          loneCRV1ActBodyRule,
	http.MethodPost + " /api/v1/artifacts/{id}/versions":                         loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/artifacts/{id}/versions/{number}/reviews":        loneCRV1ActBodyRule,
	http.MethodPost + " /api/v1/asks/{id}/answer":                                loneCRV1ActBodyRule,
	http.MethodPost + " /api/v1/asks/{id}/decline":                               loneCRV1ActBodyRule,
	http.MethodPost + " /api/v1/asks/{id}/resolve":                               loneCRV1ResolveRule,
	http.MethodPost + " /api/v1/broadcasts":                                      loneCRV1BroadcastRule,
	http.MethodPost + " /api/v1/comments/{id}/accept":                            loneCRV1CorrectionRule,
	http.MethodPost + " /api/v1/comments/{id}/deliveries":                        loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/comments/{id}/reject":                            loneCRV1CorrectionRule,
	http.MethodPost + " /api/v1/comments/{id}/reopen":                            loneCRV1CorrectionRule,
	http.MethodPost + " /api/v1/comments/{id}/reply":                             loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/comments/{id}/resolve":                           loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/credential-grants/{id}/revoke":                   loneCRActQueryRule,
	http.MethodPost + " /api/v1/credential-requests/machine-lookup":              loneCRActQueryRule,
	http.MethodPost + " /api/v1/credential-requests/{id}/approve":                loneCRActQueryRule,
	http.MethodPost + " /api/v1/credential-requests/{id}/deny":                   loneCRActQueryRule,
	http.MethodPost + " /api/v1/credential-requests/{id}/dismiss":                loneCRActQueryRule,
	http.MethodPost + " /api/v1/delivery/session-groups":                         loneCRV1SessionGroupCreateRule,
	http.MethodPost + " /api/v1/deploys":                                         loneCRV1DeployRule,
	http.MethodPost + " /api/v1/issues":                                          loneCRV1IssueCreateRule,
	http.MethodPost + " /api/v1/issues/{key}/artifacts":                          loneCRV1UploadRule(false),
	http.MethodPost + " /api/v1/issues/{key}/artifacts/{slug}/edits":             loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/issues/{key}/artifacts/{slug}/versions":          loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/issues/{key}/asks":                               loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/issues/{key}/claim":                              loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/issues/{key}/comments":                           loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/issues/{key}/constraints":                        loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/issues/{key}/handoffs/{phase}":                   loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/issues/{key}/lenses":                             loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/issues/{key}/messages":                           loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/issues/{key}/nodes/{id}/findings":                loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/issues/{key}/nodes/{id}/pointers":                loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/issues/{key}/nodes/{id}/settle":                  loneCRV1NodeStateRule,
	http.MethodPost + " /api/v1/issues/{key}/nodes/{id}/state":                   loneCRV1NodeStateRule,
	http.MethodPost + " /api/v1/issues/{key}/results":                            loneCRV1ResultsRule(false),
	http.MethodPost + " /api/v1/issues/{key}/results/dry-run":                    loneCRV1ResultsRule(true),
	http.MethodPost + " /api/v1/issues/{key}/risks":                              loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/issues/{key}/status-change":                      loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/machine-logins/{id}/revoke":                      loneCRActQueryRule,
	http.MethodPost + " /api/v1/me/agent-tokens":                                 loneCRActQueryRule,
	http.MethodPost + " /api/v1/me/inbox/dismiss":                                loneCRActQueryRule,
	http.MethodPost + " /api/v1/me/inbox/dismiss-by-type":                        loneCRActQueryRule,
	http.MethodPost + " /api/v1/me/inbox/read":                                   loneCRActQueryRule,
	http.MethodPost + " /api/v1/me/inbox/read-by-type":                           loneCRActQueryRule,
	http.MethodPost + " /api/v1/messages/{id}/deliveries":                        loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/messages/{id}/deliveries/{attempt}/accept":       loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/messages/{id}/reply":                             loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/priorities":                                      loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/projects":                                        loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/projects/{key}/artifacts":                        loneCRV1UploadRule(false),
	http.MethodPost + " /api/v1/projects/{key}/artifacts/{slug}/edits":           loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/projects/{key}/artifacts/{slug}/versions":        loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/results/{id}/retract":                            loneCRV1BodyActorRule,
	http.MethodPost + " /api/v1/signins/{id}/revoke":                             loneCRActQueryRule,
}
