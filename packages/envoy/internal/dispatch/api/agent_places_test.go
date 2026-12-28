package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var namesAnAgent = regexp.MustCompile(`session|agent|holder|claimant|recipient|^replaced_by$|^actor_id$|^ref$|ref_key|^address$`)

// agentFieldsJudgedElsewhere are the text members whose name can mean an agent and that agentPlaces leaves out, by what
// holds the rule for them.
var agentFieldsJudgedElsewhere = map[string][]string{
	"the list leaves a hidden agent out": {
		"api.agentPodRow.session_id", "api.agentStateRow.session_id", "envoy.Session.session_id", "listenerwire.TmuxPlace.session_name",
		"api.knownSession.session_id", "api.broadcastExclusion.session_id", "api.broadcastRecipient.session_id",
		"api.collaboratorAgent.session_id", "api.collaboratorV2.session_id", "api.collaboratorLegion.replaced_by",
		"api.commentThreadFollower.session_id", "model.AskFollower.session_id", "api.sessionAskCount.session_id",
		"api.issueRoleHolderRecord.session", "api.issueRoleHolderSetRecord.session", "api.subscriber.session_id",
		"model.CommentDelivery.session_id", "model.MessageDelivery.session_id", "model.Mention.session_id",
		"model.WriteRecipient.session_id", "model.WriteRecipientAttempt.session_id",
		"delivery.DeliveryPRView.sessions", "delivery.DeliveryPRView.parent_agent", "delivery.SessionGroup.sessions",
		"delivery.DeliveryTimelineResponse.session_titles", "delivery.DeliveryTimelineResponse.session_pr_counts",
	},
	"its handler empties it": {
		"api.commentRead.replaced_session", "api.newIssueSettings.session",
		"api.projectControllerRecord.session", "api.projectControllerRecord.status_session",
		"model.HandoffSummary.step_session", "model.IssueRouteReach.route_holder", "model.NearCopyCheck.actor_id",
	},
	"actingAgents finds it by its shape": {
		"api.definitionAgent.session", "model.ActorAct.session", "model.MyAgreementToken.session", "model.MyAnswerToken.session",
	},
	"it is part of an actor, which redactHiddenActors replaces": {"model.ActorOrigin.session_title"},
	"the request names the agent, or the agent is the caller": {
		"api.agentStreamHistoryResponse.session_id", "api.openAsksResponse.session_id", "api.sessionAnswersV2.session_id",
		"displaymodel.SessionAnswersChanges.session_id", "displaymodel.SessionAnswersResponse.session_id",
		"displaymodel.ReferenceTarget.ref", "api.meV2.session", "api.whoamiAgent.session",
		"api.sessionMoveAnswer.session_id", "api.sessionMoveConsumed.session_id", "model.CheckResultRetraction.session",
	},
	"it is the agent of the message's own target":                                         {"api.messageRead.replaced_session"},
	"it is the agent of the reader's own conversation":                                    {"displaymodel.MyReplyRow.ref"},
	"only the run's daemon and its worker read it":                                        {"report.Receipt.session"},
	"the row stays only where its project is visible, and a conversation's file has none": {"api.searchRecordShown.ref"},
	"it names no agent": {
		"model.ActorAct.agent", "model.SpecCheckRecorder.session", "model.StepRecord.agent", "model.IssueClaimLiveness.holder_state",
		"api.PremortemDocument.address", "api.PremortemLens.address", "api.PremortemRisk.address", "api.constraintRead.address",
		"api.lensFinding.address", "api.lensFindingRead.address", "api.lensInvoked.address", "api.lensRead.address",
		"api.reasoningEnd.address", "api.riskRead.address", "api.riskWritten.address",
		"api.askWriteV2.ref", "api.decisionEntry.ref", "api.decisionEntryDocument.ref", "api.lensKindRead.ref",
		"api.lensKindSourceRead.ref", "api.mergeBotStagingPushV2.ref", "api.myReviewRead.ref", "api.openAsk.ref",
		"displaymodel.CheckBlock.ref", "displaymodel.Decision.ref", "displaymodel.ItemBlock.ref", "displaymodel.MyAnswerItem.ref",
		"displaymodel.RequirementCoverage.ref", "displaymodel.SessionAnswerWithTrees.ref",
		"model.BlockPin.ref", "model.ReplyBlock.ref", "model.SpecCheckRun.ref", "refs.Candidate.ref",
		"api.artifactReferenceV2.ref_key", "model.ReferencedBy.ref_key",
	},
}

// holdsText reports whether t is text, a list of texts, or a map, whose keys are text.
func holdsText(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	return t.Kind() == reflect.String || t.Kind() == reflect.Map
}

func agentFieldsOf(t reflect.Type, fields map[string]string, seen map[reflect.Type]bool) {
	for slices.Contains([]reflect.Kind{reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map}, t.Kind()) {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true
	collectDeclaredMembers(t, func(owner reflect.Type, name string, field reflect.Type) {
		if namesAnAgent.MatchString(name) && holdsText(field) {
			fields[owner.String()+"."+name] = agentPlaces[owner][name]
		}
		agentFieldsOf(field, fields, seen)
	})
}

// TestEveryFieldThatCanNameAnAgentIsJudged reads the types of every answer and live body. It knows a field by its name
// alone, so TestNoAnswerNamesAHiddenAgentsID also searches whole answers for the id.
func TestEveryFieldThatCanNameAnAgentIsJudged(t *testing.T) {
	t.Parallel()
	fields, seen := map[string]string{}, map[reflect.Type]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		shape := route.shape()
		bodies := []any{shape.Response}
		for _, answer := range slices.Concat(shape.Also, route.richRefusals(shape)) {
			bodies = append(bodies, answer.Body)
		}
		for _, body := range bodies {
			if body != nil {
				agentFieldsOf(reflect.TypeOf(body), fields, seen)
			}
		}
	}
	for _, kind := range deliveryLiveKinds {
		agentFieldsOf(kind.body, fields, seen)
	}
	agentFieldsOf(reflect.TypeFor[model.WriteRecipients](), fields, seen)
	agentFieldsOf(changedReferences, fields, seen)

	excepted := map[string]string{}
	for reason, names := range agentFieldsJudgedElsewhere {
		for _, name := range names {
			excepted[name] = reason
			if _, answered := fields[name]; !answered {
				t.Errorf("%s stands under %q, and no answer holds it", name, reason)
			}
		}
	}
	for name, hidden := range fields {
		switch reason := excepted[name]; {
		case hidden == "" && reason == "":
			t.Errorf("%s can name an agent: add it to agentPlaces, or say in agentFieldsJudgedElsewhere what holds the rule for it", name)
		case hidden != "" && reason != "":
			t.Errorf("%s stands in agentPlaces and under %q", name, reason)
		}
	}
	for owner, places := range agentPlaces {
		for name := range places {
			if _, answered := fields[owner.String()+"."+name]; !answered {
				t.Errorf("agentPlaces names %s of %s, and no answer holds it", name, owner)
			}
		}
	}

	type control struct {
		Watcher struct {
			SessionID *string `json:"session_id"`
		} `json:"watcher"`
	}
	made := map[string]string{}
	agentFieldsOf(reflect.TypeFor[[]control](), made, map[reflect.Type]bool{})
	if len(made) != 1 {
		t.Errorf("a new field for a session's id is found as %v, want it alone", made)
	}
}

func TestAPlaceIsBlankOnlyWhereItsAgentIsHidden(t *testing.T) {
	t.Parallel()
	const hidden, file = "agent-hidden", "dispatch://agent/agent-hidden/artifact/notes"
	reader := model.Viewer{Person: "reader", Open: true, AnyPrivate: true}
	by := func(id, owner string) model.Actor { return model.Actor{Kind: "session", ID: id, Owner: &owner} }
	person := model.Actor{Kind: "user", ID: reader.Person}
	fileOf := func(maker model.Actor) model.Artifact {
		return model.Artifact{ID: "f", SessionID: new(hidden), RefKey: "agent/" + hidden + "/notes", CreatedBy: maker}
	}
	for _, row := range []struct {
		name string
		body any
		// kept is whether the reader still gets the places, and places is how many the answer has.
		kept   bool
		places int
	}{
		{"steps under their tasks", []model.StepTask{{Steps: []model.StepRecord{{Session: hidden}, {Session: "agent-seen"}, {}}}}, false, 1},
		{"a result whose words hold the same text", displaymodel.CheckResult{Session: hidden, Observed: `"session":"agent-hidden"`}, false, 1},
		{"an embedded reach", askThread{askReach: askReach{Claimant: new(hidden), Route: new("session:" + hidden)}}, false, 1},
		{"a colleague's file", fileOf(by(hidden, "colleague")), false, 2},
		{"the reader's own file", fileOf(person), true, 2},
		{"a file of the reader's agent", fileOf(by("helper", reader.Person)), true, 2},
		{"a file that the hidden agent wrote for the reader", fileOf(by(hidden, reader.Person)), false, 2},
		{"a member", model.ReferenceMember{Artifact: fileOf(by(hidden, "colleague")), Address: file}, false, 3},
		{"a member that the reader made", model.ReferenceMember{Artifact: fileOf(person), Address: file}, true, 3},
		{"a node and its parent", model.GraphNode{Ref: file, MadeBy: []model.Actor{by("agent-seen", "")}, Parent: &model.NodeParent{Ref: file}}, false, 2},
		{"a node that the reader made", model.GraphNode{Ref: file, MadeBy: []model.Actor{person}, Parent: &model.NodeParent{Ref: file}}, true, 2},
		{"an issue's node", model.GraphNode{Ref: "dispatch://PUB-1"}, true, 0},
		{"a document's node", model.GraphNode{Ref: "dispatch://PUB-1/artifact/" + hidden}, true, 0},
		{"changed references", []model.ChangedReference{{Kind: "issue", ID: "PUB-1", Ref: "dispatch://PUB-1"}, {Kind: "artifact", ID: "f", Ref: file}}, false, 1},
		{"a type that holds none", model.Message{Body: `"session":"agent-hidden"`}, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			encoded, err := json.Marshal(row.body)
			if err != nil {
				t.Fatal(err)
			}
			blank := strings.NewReplacer(`"session":"`+hidden+`"`, `"session":""`, `"claimant":"`+hidden+`"`, `"claimant":null`,
				`"session_id":"`+hidden+`"`, `"session_id":null`, `"ref_key":"agent/`+hidden+`/notes"`, `"ref_key":""`,
				`"ref":"`+file+`"`, `"ref":""`, `"address":"`+file+`"`, `"address":""`)
			want := string(encoded)
			if !row.kept {
				want = blank.Replace(want)
			}
			found, err := findAgentPlaces(encoded, reflect.TypeOf(row.body), reader)
			if err != nil {
				t.Fatal(err)
			}
			shown, changed := blankAgentPlaces(encoded, found, func(id string) bool { return id == hidden })
			if string(shown) != want || changed == row.kept {
				t.Errorf("the reader gets %s (changed %t)\nwant %s", shown, changed, want)
			}
			stranger, err := findAgentPlaces(encoded, reflect.TypeOf(row.body), model.Viewer{})
			if err != nil {
				t.Fatal(err)
			}
			if named := len(slices.DeleteFunc(stranger, func(place placedAgent) bool { return place.id != hidden })); named != row.places {
				t.Errorf("a stranger's answer names the agent in %d places, want %d", named, row.places)
			}
		})
	}
}

// TestAReaderWhoLosesAProjectGetsTheNewAnswer: the rows behind each answer stay as they are, so a tag of what its
// handler built would answer 304 and leave the reader the agent's name.
func TestAReaderWhoLosesAProjectGetsTheNewAnswer(t *testing.T) {
	t.Parallel()
	rig := newHiddenAgentRig(t)
	const reader = "leaves-the-project@example.com"
	seedMember(t, rig.database, rig.deps, reader, "full", privateTestProject)
	focus := rig.issue(t, brokerTestProject, "Read before and after", nil)
	from := rig.issue(t, brokerTestProject, "Names the other", nil)
	comment := createdID(t, rig.send(t, privateAgent.token(), http.MethodPost, "/api/v1/issues/"+from+"/comments",
		map[string]any{"body": "It follows dispatch://" + focus + ".", "actor": model.Actor{Kind: "session", ID: privateAgent.session}}))
	createdID(t, rig.send(t, privateAgent.token(), http.MethodPost, "/api/v1/issues/"+focus+"/asks",
		map[string]any{"question": "Shall it ship?", "actor": model.Actor{Kind: "session", ID: privateAgent.session}}))
	rig.makePrivate(t)
	awaitBackgroundWrites(t, rig.served)

	target := "/reference-targets?ref=" + url.QueryEscape("dispatch://"+from+"/comment/"+comment)
	paths := []string{
		"/api/v1/issues/" + focus + "/references",
		"/api/v1/issues/" + focus + "/references?direction=in",
		"/api/v2/issues/" + focus + "/references?relation=linked_from",
		"/api/v1" + target,
		"/api/v2" + target,
		"/api/v2/me/inbox?waiting_on=anyone",
	}
	read := func(path, held string) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodGet, path, nil, reader)
		if held != "" {
			request.Header.Set("If-None-Match", held)
		}
		return rig.serve(request)
	}
	member := map[string]string{}
	for _, path := range paths {
		answer := read(path, "")
		requireTaken(t, "read "+path+" as a member", answer, http.StatusOK)
		member[path] = answer.Header().Get("ETag")
		if member[path] == "" || !strings.Contains(answer.Body.String(), privateAgent.session) {
			t.Fatalf("a member reads %s under the tag %q, want a tag and the agent %s: %s", path, member[path], privateAgent.session, answer.Body)
		}
		if again := read(path, member[path]); again.Code != http.StatusNotModified {
			t.Errorf("the member's second read of %s: status=%d, want 304", path, again.Code)
		}
	}
	requireTaken(t, "take the reader off the project", rig.asPerson(t, http.MethodDelete,
		"/api/v2/projects/"+privateTestProject+"/access/persons/"+reader, nil), http.StatusOK)
	for _, path := range paths {
		answer := read(path, member[path])
		if answer.Code != http.StatusOK || strings.Contains(answer.Body.String(), privateAgent.session) {
			t.Errorf("%s after the loss, holding the member's tag: status=%d, want 200 without the agent: %s", path, answer.Code, answer.Body)
			continue
		}
		if again := read(path, answer.Header().Get("ETag")); again.Code != http.StatusNotModified {
			t.Errorf("the second read of %s after the loss: status=%d, want 304", path, again.Code)
		}
	}
}
