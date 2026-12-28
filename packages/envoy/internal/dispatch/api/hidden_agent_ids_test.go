package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The home of an agentOfHiddenProject is the project of its stored session, and its entries note the project of its
// credential. Either one hides the agent where it is private.
type agentOfHiddenProject struct{ session, home, credential string }

var (
	privateAgent       = agentOfHiddenProject{"worker-at-home-in-the-private-project", privateTestProject, privateTestProject}
	privateEntryAgent  = agentOfHiddenProject{"worker-whose-entries-note-the-private-project", brokerTestProject, privateTestProject}
	privateHomeAgent   = agentOfHiddenProject{"worker-whose-entries-note-the-public-project", privateTestProject, brokerTestProject}
	behindPersonAgent  = agentOfHiddenProject{session: "worker-that-acts-for-a-person", home: privateTestProject}
	everyHiddenAgent   = []agentOfHiddenProject{privateAgent, privateEntryAgent, privateHomeAgent, behindPersonAgent}
	hiddenEntryWriters = []agentOfHiddenProject{privateAgent, privateEntryAgent, privateHomeAgent}
	// A step stores the id alone, so nothing but the session's home can hide it.
	hiddenStepWorkers = []agentOfHiddenProject{privateAgent, privateHomeAgent}
	// A list of agents judges each by its home, so it shows an agent of a public project whose entries stay hidden.
	hiddenFromLists = []agentOfHiddenProject{privateAgent, privateHomeAgent, behindPersonAgent}
)

func (agent agentOfHiddenProject) token() string { return "a-token-of-" + agent.session }

func (agent agentOfHiddenProject) field() string { return `"session":"` + agent.session + `"` }

func (agent agentOfHiddenProject) fileAddress() string {
	return "dispatch://agent/" + agent.session + "/artifact/"
}

func newHiddenAgentRig(t *testing.T) *privateProjectRig {
	t.Helper()
	rig := newHiddenHolderRig(t, testServerOptions{files: filestest.NewMemory(), lifetime: t.Context()})
	for _, agent := range everyHiddenAgent {
		seedBroadcastSession(t, rig, agent.session, agent.home)
		answer := personScopedTokenAnswer(rig.caller.jkt)
		if agent.credential != "" {
			answer = liveNamedToken(rig.caller.jkt)
			answer.Projects = []string{agent.credential}
		}
		answer.Session = agent.session
		rig.broker.Says(agent.token(), answer)
	}
	return rig
}

// agentTraces are what the hidden agents left on one issue of the public project.
type agentTraces struct {
	issue, document, ask string
	comments, steps      []string
	results              []string
}

const agentRetraction = "It ran at the wrong commit."

func leaveAgentTraces(t *testing.T, rig *privateProjectRig, title string) agentTraces {
	t.Helper()
	left := agentTraces{issue: rig.issue(t, brokerTestProject, title, nil)}
	path := "/api/v1/issues/" + left.issue
	var checks strings.Builder
	for index := range len(hiddenEntryWriters) + 1 {
		fmt.Fprintf(&checks, ":::check{#k%d surface=\"cli\" run=\"go test ./...\"}\nThe server keeps promise %d.\n:::\n\n", index+1, index+1)
	}
	left.document = uploadDocument(t, rig.handler, path, "verification.md", checks.String()).Artifact.ID
	record := func(agent agentOfHiddenProject, index int) string {
		t.Helper()
		result := resultBody(fmt.Sprintf("k%d", index+1), "pass", headCommit, nil)
		delete(result, "role")
		recorded := rig.send(t, agent.token(), http.MethodPost, path+"/results", result)
		requireTaken(t, "record a result as "+agent.session, recorded, http.StatusCreated)
		return decodeBody[recordedResult](t, recorded).Result.ID
	}

	for index, agent := range hiddenEntryWriters {
		left.results = append(left.results, record(agent, index))

		upload := rig.serve(rig.caller.presentingUpload(t, "/api/v1/agents/"+agent.session+"/artifacts", agent.token(),
			"notes of "+left.issue+".txt", "text/plain", []byte("What the run printed.")))
		requireTaken(t, "leave a file as "+agent.session, upload, http.StatusCreated)
		// The link spells the first letter in percent encoding, so that the comment's own words do not hold the id.
		link := fmt.Sprintf("%s/agents/%%%02x%s/artifacts/%s", testServerURL, agent.session[0], agent.session[1:],
			decodeBody[artifactUploadResponse](t, upload).Artifact.Slug)
		left.comments = append(left.comments, createdID(t, rig.send(t, agent.token(), http.MethodPost, path+"/comments", map[string]any{
			"body": "See [what the run printed](" + link + ").", "actor": model.Actor{Kind: "session", ID: agent.session},
		})))
	}
	requireTaken(t, "retract a result as "+privateHomeAgent.session, rig.send(t, privateHomeAgent.token(), http.MethodPost,
		"/api/v1/results/"+record(privateHomeAgent, len(hiddenEntryWriters))+"/retract", map[string]any{"reason": agentRetraction}), http.StatusCreated)

	daemon := daemonSessionOf(privateTestProject)
	for index, agent := range hiddenStepWorkers {
		step, generation := uuid.NewString(), map[string]any{"generation": index + 1}
		left.steps = append(left.steps, step)
		for _, body := range []map[string]any{
			implementerStart(daemon),
			withFields(implementerEnd(daemon, "passed", stepEnd), map[string]any{"session": agent.session}),
		} {
			requireTaken(t, "work a step as "+agent.session,
				rig.send(t, insideDaemonToken, http.MethodPut, path+"/steps/"+step, withFields(body, generation)), http.StatusOK)
		}
	}

	left.ask = createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, path+"/asks", map[string]any{"question": "Which way?"}, "alice"))
	requireTaken(t, "answer for a person as "+behindPersonAgent.session, rig.send(t, behindPersonAgent.token(), http.MethodPost,
		"/api/v1/asks/"+left.ask+"/answer", map[string]any{"text": "This way.", "expected_edited_at": nil}), http.StatusOK)
	comment := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, path+"/comments", map[string]any{"body": "It holds."}, "alice"))
	left.comments = append(left.comments, comment)
	const throughAgent = ` || jsonb_build_object('act', jsonb_build_object('session', $2::text, 'session_proven', true)) where `
	seedExec(t, rig.database, "write a comment through an agent", `update comments set author = author`+throughAgent+`id = $1`,
		comment, behindPersonAgent.session)
	seedExec(t, rig.database, "create the issue through an agent", `update issues set created_by = created_by`+throughAgent+`key = $1`,
		left.issue, behindPersonAgent.session)
	return left
}

type agentTraceRead struct {
	path  string
	shows []string
}

// reads are the answers that name the agents, each with what a member of the private project finds there.
func (left agentTraces) reads() []agentTraceRead {
	fields := func(agents ...agentOfHiddenProject) []string {
		shown := make([]string, len(agents))
		for index, agent := range agents {
			shown[index] = agent.field()
		}
		return shown
	}
	files := make([]string, len(hiddenEntryWriters))
	for index, agent := range hiddenEntryWriters {
		files[index] = agent.fileAddress()
	}
	results := append(fields(hiddenEntryWriters...),
		`"reason":"`+agentRetraction+`","actor":{"kind":"session","id":"`+privateHomeAgent.session+`"`)
	v1, v2 := "/api/v1/issues/"+left.issue, "/api/v2/issues/"+left.issue
	reads := []agentTraceRead{
		{v1 + "/results", results},
		{v2 + "/checks", results},
		{v1 + "/steps", fields(hiddenStepWorkers...)},
		{v2 + "/steps", fields(hiddenStepWorkers...)},
		{v2 + "/step-tasks", fields(hiddenStepWorkers...)},
		{v1 + "/events", append(fields(hiddenStepWorkers...), behindPersonAgent.field())},
		{v2 + "/events", append(fields(hiddenStepWorkers...), behindPersonAgent.field())},
		{"/api/v1/issues?project=" + brokerTestProject, []string{behindPersonAgent.field()}},
		{v1 + "/comments", []string{behindPersonAgent.field()}},
		{v2 + "/comments", []string{behindPersonAgent.field()}},
		{"/api/v1/asks/" + left.ask, []string{behindPersonAgent.field()}},
		{"/api/v2/asks/" + left.ask, []string{behindPersonAgent.field()}},
		{v1 + "/references", files},
		// While any project is private, this page leaves out the files of conversations for the agent's own project too.
		{v2 + "/references?relation=members", nil},
	}
	for index := range hiddenEntryWriters {
		comment := left.comments[index]
		from := url.QueryEscape("dispatch://" + left.issue + "/comment/" + comment)
		reads = append(reads, agentTraceRead{"/api/v1/references?from=" + from, files[index : index+1]},
			agentTraceRead{"/api/v2/references?from=" + from, files[index : index+1]})
	}
	return reads
}

// everyPath is each mounted read of the issue, its document and its comments that needs no other name.
func (left agentTraces) everyPath(t *testing.T, rig *privateProjectRig) []string {
	t.Helper()
	var paths []string
	for _, read := range left.reads() {
		paths = append(paths, read.path)
	}
	named := len(paths)
	for _, route := range rig.served.routes() {
		if route.Method != http.MethodGet || strings.Contains(route.Pattern, "/_test") {
			continue
		}
		for _, owner := range []struct {
			pattern string
			ids     []string
		}{{"/issues/{key}", []string{left.issue}}, {"/artifacts/{id}", []string{left.document}}, {"/comments/{id}", left.comments}} {
			version, rest, held := strings.Cut(route.Pattern, owner.pattern)
			if !held || strings.Contains(version+rest, "{") {
				continue
			}
			for _, id := range owner.ids {
				paths = append(paths, version+owner.pattern[:strings.Index(owner.pattern, "{")]+id+rest)
			}
		}
	}
	if len(paths) == named {
		t.Fatal("the server mounts no read of an issue, a document or a comment")
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

func requireNoHiddenAgent(t *testing.T, what, body string, hidden []agentOfHiddenProject) {
	t.Helper()
	for _, agent := range hidden {
		around := regexp.MustCompile(`.{0,90}`+regexp.QuoteMeta(agent.session)+`.{0,40}`).FindAllString(body, 4)
		if len(around) != 0 {
			t.Errorf("%s names %s: %q", what, agent.session, around)
		}
	}
}

func requireAgentsShown(t *testing.T, what, body string, shows []string) {
	t.Helper()
	for _, shown := range shows {
		if !strings.Contains(body, shown) {
			t.Errorf("%s does not show %s: %s", what, shown, body)
		}
	}
}

func TestNoAnswerNamesAHiddenAgentsID(t *testing.T) {
	t.Parallel()
	rig := newHiddenAgentRig(t)
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	before := eventHead(t, rig.database)
	early := leaveAgentTraces(t, rig, "Worked before the project was private")
	awaitBackgroundWrites(t, rig.served)
	for _, read := range early.reads() {
		member := readRoleAnswerAs(t, rig, read.path, brokerTestPerson).Body.String()
		requireAgentsShown(t, "with no private project, "+read.path, member, read.shows)
		if outsider := readRoleAnswerAs(t, rig, read.path, fullOutsider).Body.String(); outsider != member {
			t.Errorf("with no private project, two full members read %s apart: %s / %s", read.path, member, outsider)
		}
	}
	rig.makePrivate(t)

	dial := func(login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=hidden-agent-test", asUser(login)).
			servedBy(rig.database).read()
	}
	// GET /ws/live refuses a limited member.
	live := map[string]*socketClient{brokerTestPerson: dial(brokerTestPerson), fullOutsider: dial(fullOutsider)}
	for _, client := range live {
		subscribeEvents(t, client, "events", nil)
	}
	late := leaveAgentTraces(t, rig, "Worked while the project was private")
	marker := rig.issue(t, brokerTestProject, "End of the work", nil)
	awaitBackgroundWrites(t, rig.served)
	worked := []agentTraces{early, late}

	for _, left := range worked {
		t.Run("the member of the private project/"+left.issue, func(t *testing.T) {
			for _, read := range left.reads() {
				requireAgentsShown(t, read.path, readRoleAnswerAs(t, rig, read.path, brokerTestPerson).Body.String(), read.shows)
			}
		})
		for _, login := range []string{fullOutsider, limitedOutsider} {
			t.Run(login+"/"+left.issue, func(t *testing.T) {
				for _, read := range left.reads() {
					answer := dispatchRequest(t, rig.handler, http.MethodGet, read.path, nil, login)
					if answer.Code != http.StatusOK {
						t.Errorf("%s answers %d %s, want the issue that everybody reads", read.path, answer.Code, answer.Body)
					}
					if slices.Contains(read.shows, behindPersonAgent.field()) {
						requireAgentsShown(t, read.path, answer.Body.String(), []string{`"act":{"session":"dispatch"`})
					}
				}
				for _, path := range left.everyPath(t, rig) {
					hidden := everyHiddenAgent
					if strings.HasSuffix(path, "/collaborators") || strings.HasSuffix(path, "/followers") {
						hidden = hiddenFromLists
					}
					requireNoHiddenAgent(t, path, dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login).Body.String(), hidden)
				}
			})
		}
	}

	readFrames := func(t *testing.T, login string, client *socketClient, of ...agentTraces) {
		t.Helper()
		frames := map[string]*strings.Builder{}
		for _, left := range of {
			frames[left.issue] = &strings.Builder{}
		}
		for {
			frame, event := nextEvent(t, client, "events")
			if event.IssueKey != nil && *event.IssueKey == marker {
				break
			}
			if login != brokerTestPerson {
				requireNoHiddenAgent(t, "the frame of "+event.Type, string(frame.Event), everyHiddenAgent)
			}
			issue := event.IssueKey
			if event.Type == model.StepRecordedEventType {
				// No issue owns a step's event, so only its payload names one.
				var step model.StepRecordedEventPayload
				if err := json.Unmarshal(event.Payload, &step); err != nil {
					t.Fatalf("decode the step of %s: %v", frame.Event, err)
				}
				issue = &step.Issue
			}
			if issue != nil && frames[*issue] != nil {
				frames[*issue].Write(frame.Event)
			}
		}
		for issue, sent := range frames {
			shows := []string{model.StepRecordedEventType}
			if login == brokerTestPerson {
				shows = append(shows, privateAgent.field(), privateHomeAgent.field(), behindPersonAgent.field())
			}
			requireAgentsShown(t, "the frames of "+issue, sent.String(), shows)
		}
	}
	for login, client := range live {
		t.Run(login+"/live", func(t *testing.T) { readFrames(t, login, client, late) })
		t.Run(login+"/replay", func(t *testing.T) {
			again := dial(login)
			if start := subscribeEventsStart(t, again, "events", &before); !start.ReplayComplete {
				t.Fatalf("the replay left out events: %+v", start)
			}
			readFrames(t, login, again, worked...)
		})
	}

	t.Run("the answers of step writes", func(t *testing.T) {
		for index, step := range late.steps {
			for _, version := range []string{"v1", "v2"} {
				path := "/api/" + version + "/issues/" + late.issue + "/steps/" + step
				end := func(project string) map[string]any {
					return withFields(implementerEnd(daemonSessionOf(project), "passed", stepEnd), map[string]any{"generation": index + 1})
				}
				outside := bearerRequest(t, rig.handler, http.MethodPut, path, end(brokerTestProject))
				requireTaken(t, "write the step again from outside", outside, http.StatusOK)
				requireNoHiddenAgent(t, "PUT "+path, outside.Body.String(), everyHiddenAgent)
				inside := rig.send(t, insideDaemonToken, http.MethodPut, path, end(privateTestProject))
				requireTaken(t, "write the step again from inside", inside, http.StatusOK)
				requireAgentsShown(t, "PUT "+path, inside.Body.String(), []string{hiddenStepWorkers[index].field()})
			}
		}
	})
	t.Run("the answers of retractions", func(t *testing.T) {
		body := map[string]any{"state": "retracted", "reason": "Nobody can repeat it."}
		for index, result := range late.results {
			path := "/api/v2/results/" + result + "/state"
			outside := dispatchRequest(t, rig.handler, http.MethodPut, path, body, fullOutsider)
			requireTaken(t, "retract from outside", outside, http.StatusOK)
			requireNoHiddenAgent(t, "PUT "+path, outside.Body.String(), everyHiddenAgent)
			inside := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v2/results/"+early.results[index]+"/state", body, brokerTestPerson)
			requireTaken(t, "retract from inside", inside, http.StatusOK)
			requireAgentsShown(t, "PUT "+path, inside.Body.String(), []string{hiddenEntryWriters[index].field()})
		}
	})
}
