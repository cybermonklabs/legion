package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	reasonsOutsider = "reasons-outsider@example.com"
	reasonsAgent    = "agent-with-two-credentials"
	reasonsOther    = "another-agent-with-two-credentials"

	reasonsHidden      = "a-hidden-credential-of-the-agent"
	reasonsOpen        = "an-open-credential-of-the-agent"
	reasonsOtherHidden = "a-hidden-credential-of-the-other-agent"
)

var followKinds = []string{"question", "approval", "thread"}

// followReasonsRig holds a public issue on which two agents that everybody sees write, each also with the credential of a
// hidden project.
type followReasonsRig struct {
	*privateProjectRig
	issue, spec string
}

func newFollowReasonsRig(t *testing.T) *followReasonsRig {
	t.Helper()
	rig := newPublicFollowReasonsRig(t, nil)
	rig.makePrivate(t)
	return rig
}

func newPublicFollowReasonsRig(t *testing.T, tracer pgx.QueryTracer) *followReasonsRig {
	t.Helper()
	rig := &followReasonsRig{privateProjectRig: newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), envoyURL: liveFollowerListener(t), tracer: tracer})}
	seedMember(t, rig.database, rig.deps, reasonsOutsider, "full", "")
	seedExec(t, rig.database, "two agents of the public project", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $3, true, $4), ($2, $3, true, $4)`, reasonsAgent, reasonsOther, brokerTestProject, brokerTestPerson)
	for token, holder := range map[string]struct{ session, project string }{
		reasonsHidden:      {reasonsAgent, privateTestProject},
		reasonsOpen:        {reasonsAgent, brokerTestProject},
		reasonsOtherHidden: {reasonsOther, privateTestProject},
	} {
		answer := liveNamedToken(rig.caller.jkt)
		answer.Session, answer.Projects = holder.session, []string{holder.project}
		rig.broker.Says(token, answer)
	}
	rig.issue = rig.privateProjectRig.issue(t, brokerTestProject, "Followed by an agent", map[string]any{"spec": "# Spec\n\nReadable specification."})
	rig.spec = decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+rig.issue, nil)).PrimaryArtifactID
	return rig
}

func (rig *followReasonsRig) outsider(t *testing.T, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, rig.handler, method, path, nil, reasonsOutsider)
}

type followSubject struct{ kind, id string }

func (subject followSubject) thread() bool { return subject.kind == "thread" }

// bases are the paths below which each version of the API changes the subject's followers.
func (subject followSubject) bases() []string {
	if subject.thread() {
		return []string{"/api/v1/comments/" + subject.id}
	}
	return []string{"/api/v1/asks/" + subject.id, "/api/v2/asks/" + subject.id}
}

func (rig *followReasonsRig) open(t *testing.T, kind, token string) followSubject {
	t.Helper()
	switch kind {
	case "question":
		return followSubject{kind, createdID(t, rig.send(t, token, http.MethodPost, "/api/v1/issues/"+rig.issue+"/asks",
			map[string]any{"question": "Which day do we ship?"}))}
	case "approval":
		requested := rig.send(t, token, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/approval-requests", map[string]any{})
		requireTaken(t, "request the approval", requested, http.StatusCreated)
		return followSubject{kind, decodeBody[struct {
			Ask model.Ask `json:"ask"`
		}](t, requested).Ask.ID}
	default:
		return followSubject{kind, createdID(t, rig.send(t, token, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
			map[string]any{"body": "Which day do we ship?"}))}
	}
}

func (rig *followReasonsRig) openAsPerson(t *testing.T) followSubject {
	t.Helper()
	return followSubject{"thread", createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
		map[string]any{"body": "A person's thread."}))}
}

func (subject followSubject) reply(body string) map[string]any {
	if subject.thread() {
		return map[string]any{"reply_to": subject.id, "body": body}
	}
	return map[string]any{"ask_id": subject.id, "body": body}
}

func (rig *followReasonsRig) personReplies(t *testing.T, subject followSubject) {
	t.Helper()
	createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", subject.reply("Readable reply.")))
}

func (rig *followReasonsRig) agentReplies(t *testing.T, subject followSubject, token string) (comment string) {
	t.Helper()
	return createdID(t, rig.send(t, token, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", subject.reply("An agent's reply.")))
}

// requireNamed reads every place that names the subject's followers: the outsider finds the agent's id there as want says,
// and the owner of both projects and the agent itself always do.
func (rig *followReasonsRig) requireNamed(t *testing.T, when string, subject followSubject, want bool) {
	t.Helper()
	paths := []string{"/api/v1/issues/" + rig.issue + "/events", "/api/v2/issues/" + rig.issue + "/events?limit=200"}
	var inboxes []string
	if subject.thread() {
		paths = append(paths, "/api/v1/comments/"+subject.id+"/followers", "/api/v2/comments/"+subject.id+"/followers")
	} else {
		paths = append(paths,
			"/api/v1/asks/"+subject.id, "/api/v1/asks/"+subject.id+"/followers", "/api/v2/asks/"+subject.id+"?include=thread",
			"/api/v1/issues/"+rig.issue+"/asks?thread=1", "/api/v2/issues/"+rig.issue+"/asks?include=thread",
			"/api/v2/asks?project="+brokerTestProject+"&include=thread",
			"/api/v1/references?kind=followed_by&from=dispatch://"+rig.issue+"/ask/"+subject.id)
		inboxes = []string{"/api/v1/inbox?project=" + brokerTestProject, "/api/v2/me/inbox?waiting_on=anyone&issue=" + rig.issue}
	}
	require := func(reader, path string, response *httptest.ResponseRecorder, want bool) {
		t.Helper()
		requireTaken(t, when+": "+path+" as "+reader, response, http.StatusOK)
		if named := strings.Contains(response.Body.String(), reasonsAgent); named != want {
			t.Errorf("%s: %s names the agent to %s: %t, want %t: %s", when, path, reader, named, want, response.Body)
		}
	}
	for _, path := range append(slices.Clone(paths), inboxes...) {
		require("the outsider", path, rig.outsider(t, http.MethodGet, path), want)
		require("the owner", path, rig.asPerson(t, http.MethodGet, path, nil), true)
	}
	for _, path := range paths {
		require("the agent", path, rig.send(t, reasonsOpen, http.MethodGet, path, nil), true)
	}
}

// follow is the agent's entry in the list of the ask's followers that the person reads.
func (rig *followReasonsRig) follow(t *testing.T, subject followSubject, login string) model.AskFollower {
	t.Helper()
	path := "/api/v1/asks/" + subject.id + "/followers"
	listed := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
	requireTaken(t, path+" as "+login, listed, http.StatusOK)
	followers := decodeBody[askFollowersRead](t, listed).Followers
	at := slices.IndexFunc(followers, func(follower model.AskFollower) bool { return follower.SessionID == reasonsAgent })
	if at < 0 {
		t.Fatalf("%s gives %s no agent: %s", path, login, listed.Body)
	}
	return followers[at]
}

// how is the way in which the thread's list names the agent to the person, "" where it does not.
func (rig *followReasonsRig) how(t *testing.T, subject followSubject, login string) string {
	t.Helper()
	path := "/api/v2/comments/" + subject.id + "/followers"
	listed := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
	requireTaken(t, path+" as "+login, listed, http.StatusOK)
	for _, follower := range decodeBody[commentThreadFollowers](t, listed).Followers {
		if follower.SessionID == reasonsAgent {
			return follower.How
		}
	}
	return ""
}

func (rig *followReasonsRig) eventTime(t *testing.T, kind, member, value string) time.Time {
	t.Helper()
	var at time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `select created_at from events where type = $1 and payload->>$2 = $3 order by id desc limit 1`,
		kind, member, value).Scan(&at); err != nil {
		t.Fatalf("read when the %s of %s was written: %v", kind, value, err)
	}
	return at
}

func (rig *followReasonsRig) stored(t *testing.T, subject followSubject) string {
	t.Helper()
	return followerStoredState(t, rig.privateProjectRig, rig.issue, subject.id, subject.id)
}

// TestAFollowerThatOnlyItsHiddenEntryMadeIsFoundNowhere: the agent opens the question or the thread with its hidden
// credential, so an outsider reads dispatch as the writer. The agent's id beside it would say who that is.
func TestAFollowerThatOnlyItsHiddenEntryMadeIsFoundNowhere(t *testing.T) {
	t.Parallel()
	for _, kind := range followKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newFollowReasonsRig(t)
			subject := rig.open(t, kind, reasonsHidden)
			rig.personReplies(t, subject)
			rig.requireNamed(t, "opened with the hidden credential", subject, false)

			gone := http.StatusNotFound
			if subject.thread() {
				gone = http.StatusNoContent
			}
			for _, base := range subject.bases() {
				before := rig.stored(t, subject)
				ofFollower := rig.outsider(t, http.MethodDelete, base+"/followers/"+reasonsAgent)
				if after := rig.stored(t, subject); !subject.thread() && after != before {
					t.Errorf("DELETE below %s changed the follow that its caller does not find", base)
				}
				ofOther := rig.outsider(t, http.MethodDelete, base+"/followers/"+reasonsOther)
				if differences := answerDifferences(ofFollower, ofOther, strings.NewReplacer(reasonsOther, reasonsAgent)); len(differences) > 0 || ofFollower.Code != gone {
					t.Errorf("DELETE below %s: %d for the hidden follower, want %d as for an agent that does not follow: %s", base, ofFollower.Code, gone, strings.Join(differences, "; "))
				}
			}
			if !subject.thread() {
				rig.requireNamed(t, "after the outsider's removals", subject, false)
			}

			for index, base := range subject.bases() {
				added := rig.outsider(t, http.MethodPut, base+"/followers/"+reasonsAgent)
				if added.Code != http.StatusNoContent && added.Code != http.StatusOK {
					t.Fatalf("the outsider adds the agent below %s: %d %s", base, added.Code, added.Body)
				}
				if index == 0 {
					rig.requireNamed(t, "added by the outsider", subject, true)
				}
				before := rig.stored(t, subject)
				rig.outsider(t, http.MethodPut, base+"/followers/"+reasonsAgent)
				if after := rig.stored(t, subject); after != before {
					t.Errorf("a second PUT below %s wrote something", base)
				}
			}
			if subject.thread() {
				if how := rig.how(t, subject, reasonsOutsider); how != threadreach.HowExplicit {
					t.Errorf("the outsider's list names the agent that they added as %q, want %q", how, threadreach.HowExplicit)
				}
				return
			}
			if since, at := rig.follow(t, subject, reasonsOutsider).Since, rig.eventTime(t, "ask.follower_added", "session_id", reasonsAgent); !since.Equal(at) {
				t.Errorf("the outsider's follower follows since %s, want %s, when the outsider added it", since, at)
			}
			if since, at := rig.follow(t, subject, brokerTestPerson).Since, rig.eventTime(t, "ask.opened", "id", subject.id); since.After(at.Add(time.Second)) {
				t.Errorf("the owner's follower follows since %s, want the time of the question, %s", since, at)
			}
		})
	}
}

// TestAVisibleEntryShowsAFollowerFromItsTimeOn: the agent that opened the subject with its hidden credential replies with
// its open one. The time of the follow is that of the reply, since the earlier one is the time of what it hides.
func TestAVisibleEntryShowsAFollowerFromItsTimeOn(t *testing.T) {
	t.Parallel()
	for _, kind := range followKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newFollowReasonsRig(t)
			subject := rig.open(t, kind, reasonsHidden)
			rig.personReplies(t, subject)
			comment := rig.agentReplies(t, subject, reasonsOpen)
			rig.personReplies(t, subject)
			rig.requireNamed(t, "after a visible reply", subject, true)
			if subject.thread() {
				if how := rig.how(t, subject, reasonsOutsider); how != threadreach.HowWriter {
					t.Errorf("the outsider's list names the agent as %q, want %q", how, threadreach.HowWriter)
				}
				return
			}
			at := rig.eventTime(t, "comment.created", "id", comment)
			hidden := rig.follow(t, subject, brokerTestPerson).Since
			if since := rig.follow(t, subject, reasonsOutsider).Since; !since.Equal(at) || !hidden.Before(at) {
				t.Errorf("the agent follows since %s for the outsider and %s for the owner, want %s, the visible reply, and earlier", since, hidden, at)
			}
			edges := rig.outsider(t, http.MethodGet, "/api/v1/references?kind=followed_by&from=dispatch://"+rig.issue+"/ask/"+subject.id)
			requireTaken(t, "read the outsider's edges", edges, http.StatusOK)
			for _, edge := range decodeBody[struct {
				Edges []model.GraphEdge `json:"edges"`
			}](t, edges).Edges {
				if edge.Node.ID == reasonsAgent && !edge.CreatedAt.Equal(at) {
					t.Errorf("the outsider's edge to the agent is of %s, want %s", edge.CreatedAt, at)
				}
			}
			var replies []string
			for _, line := range rig.followerEvents(t, rig.issue, reasonsOutsider, subject.id) {
				if named, isReply := strings.CutPrefix(line, "reply "); isReply {
					replies = append(replies, named)
				}
			}
			if want := []string{"", reasonsAgent, reasonsAgent}; !slices.Equal(replies, want) {
				t.Errorf("the replies' copies of the followers name %q to the outsider, want %q: the first is older than the visible reply", replies, want)
			}
		})
	}
}

// TestAThreadsFollowIsFoundByWhoMadeIt: the row of a follow does not say who made it. Its event does, whose time is the
// start of a transaction that can have waited for a lock.
func TestAThreadsFollowIsFoundByWhoMadeIt(t *testing.T) {
	t.Parallel()
	rig := newFollowReasonsRig(t)
	follow := func(token, method string, subject followSubject) {
		t.Helper()
		path := subject.bases()[0] + "/followers/" + reasonsAgent
		var response *httptest.ResponseRecorder
		if token == "" {
			response = rig.asPerson(t, method, path, nil)
		} else {
			response = rig.send(t, token, method, path, map[string]any{})
		}
		requireTaken(t, method+" "+path, response, http.StatusNoContent)
	}
	late := func(subject followSubject) {
		t.Helper()
		seedExec(t, rig.database, "a follow whose transaction waited", `update comment_thread_follows set since = since + interval '2 minutes'
			where comment_id = $1::text::uuid`, subject.id)
	}
	for _, row := range []struct {
		name  string
		make  func(subject followSubject)
		shown string
	}{
		{"a person", func(subject followSubject) { follow("", http.MethodPut, subject) }, threadreach.HowExplicit},
		{"a person, two minutes earlier", func(subject followSubject) { follow("", http.MethodPut, subject); late(subject) }, threadreach.HowExplicit},
		{"the agent, openly", func(subject followSubject) { follow(reasonsOpen, http.MethodPut, subject) }, threadreach.HowExplicit},
		{"the agent, hidden", func(subject followSubject) { follow(reasonsHidden, http.MethodPut, subject) }, ""},
		{"the agent, hidden, two minutes earlier", func(subject followSubject) { follow(reasonsHidden, http.MethodPut, subject); late(subject) }, ""},
		{"a person, then the agent, hidden, after it left", func(subject followSubject) {
			follow("", http.MethodPut, subject)
			follow("", http.MethodDelete, subject)
			follow(reasonsHidden, http.MethodPut, subject)
		}, ""},
		{"the agent, hidden, then a person after it left", func(subject followSubject) {
			follow(reasonsHidden, http.MethodPut, subject)
			follow("", http.MethodDelete, subject)
			follow("", http.MethodPut, subject)
		}, threadreach.HowExplicit},
		{"nobody known", func(subject followSubject) {
			seedExec(t, rig.database, "a follow without its event", `insert into comment_thread_follows (comment_id, session_id, follows, since)
				values ($1::text::uuid, $2, true, clock_timestamp())`, subject.id, reasonsAgent)
		}, ""},
		{"the agent, hidden, beside its visible reply", func(subject followSubject) {
			follow(reasonsHidden, http.MethodPut, subject)
			rig.agentReplies(t, subject, reasonsOpen)
		}, threadreach.HowWriter},
	} {
		t.Run(row.name, func(t *testing.T) {
			subject := rig.openAsPerson(t)
			row.make(subject)
			if how := rig.how(t, subject, reasonsOutsider); how != row.shown {
				t.Errorf("the outsider's list names the agent as %q, want %q", how, row.shown)
			}
			if how := rig.how(t, subject, brokerTestPerson); how != threadreach.HowExplicit {
				t.Errorf("the owner's list names the agent as %q, want %q", how, threadreach.HowExplicit)
			}
		})
	}
}

// TestAThreadWriteTellsNothingOfAHiddenReply: an outsider removes and adds the agent around a reply that shows dispatch as
// its writer. Whether the agent or another one wrote it, the answers and the events have to be the same.
func TestAThreadWriteTellsNothingOfAHiddenReply(t *testing.T) {
	t.Parallel()
	rig := newFollowReasonsRig(t)
	written := map[string][]string{}
	for _, writer := range []string{reasonsHidden, reasonsOtherHidden} {
		subject := rig.openAsPerson(t)
		path := subject.bases()[0] + "/followers/" + reasonsAgent
		for _, method := range []string{http.MethodPut, http.MethodDelete, "", http.MethodDelete, http.MethodPut, "", http.MethodPut} {
			if method == "" {
				rig.agentReplies(t, subject, writer)
				continue
			}
			requireTaken(t, method+" "+path, rig.outsider(t, method, path), http.StatusNoContent)
		}
		written[writer] = rig.followerEvents(t, rig.issue, reasonsOutsider, subject.id)
	}
	want := []string{"thread.follower_added " + reasonsAgent, "thread.follower_removed " + reasonsAgent, "thread.follower_added " + reasonsAgent}
	for writer, events := range written {
		if !slices.Equal(events, want) {
			t.Errorf("around a reply with %s the outsider's writes make the events %q, want %q", writer, events, want)
		}
	}
	subject := rig.openAsPerson(t)
	path := subject.bases()[0] + "/followers/" + reasonsAgent
	requireTaken(t, "the owner removes the agent", rig.asPerson(t, http.MethodDelete, path, nil), http.StatusNoContent)
	rig.agentReplies(t, subject, reasonsHidden)
	requireTaken(t, "the owner removes the agent again", rig.asPerson(t, http.MethodDelete, path, nil), http.StatusNoContent)
	if events := rig.followerEvents(t, rig.issue, brokerTestPerson, subject.id); len(events) != 2 {
		t.Errorf("the owner, who sees who replied, removes the agent twice with the events %q, want two", events)
	}
}

// TestFollowersCostNoStatementMoreWhileNothingIsHidden: what an entry's writer is matters only to a reader from whom
// something is hidden. The same requests send each of these statements once a project is private.
func TestFollowersCostNoStatementMoreWhileNothingIsHidden(t *testing.T) {
	t.Parallel()
	recorder := &listReadStatements{}
	rig := newPublicFollowReasonsRig(t, recorder)
	served := rig.handler
	rig.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), countedRead{}, true)))
	})
	added := map[string]string{
		"the entries of a question's followers": "select entry.ask_id, entry.session_id, entry.id, entry.type",
		"the entries of a thread's followers":   threadreach.ReasonsQuery,
		"the choices of a thread's follower":    threadreach.ChoicesQuery,
		"the writers of a thread's follower":    threadWritersQuery,
	}
	sent := func() []string {
		t.Helper()
		question, thread := rig.open(t, "question", reasonsOpen), rig.open(t, "thread", reasonsOpen)
		rig.personReplies(t, question)
		recorder.take()
		for _, subject := range []followSubject{question, thread} {
			base := subject.bases()[0] + "/followers"
			for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPut} {
				requireTaken(t, method+" "+base, rig.outsider(t, method, base+"/"+reasonsAgent), http.StatusNoContent)
			}
			requireTaken(t, "GET "+base, rig.outsider(t, http.MethodGet, base), http.StatusOK)
		}
		rig.followerEvents(t, rig.issue, reasonsOutsider, question.id)
		var names []string
		statements := recorder.take()
		for name, text := range added {
			if slices.ContainsFunc(statements, func(statement listReadStatement) bool { return strings.Contains(statement.sql, text) }) {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		return names
	}
	if names := sent(); len(names) != 0 {
		t.Errorf("with every project public the server reads %q", names)
	}
	rig.makePrivate(t)
	if names := sent(); len(names) != len(added) {
		t.Errorf("beside a private project the server reads only %q, so the public half proves nothing about the rest", names)
	}
}

// TestOnlyAFullMemberOfEveryProjectSeesEveryWriter: a limited member who sees every project still reads dispatch as the
// writer where an agent without a project wrote, so the follower lists judge that member's entries one by one.
func TestOnlyAFullMemberOfEveryProjectSeesEveryWriter(t *testing.T) {
	t.Parallel()
	rig := newFollowReasonsRig(t)
	var every []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select array_agg(key order by key) from projects`).Scan(&every); err != nil {
		t.Fatal(err)
	}
	some := slices.DeleteFunc(slices.Clone(every), func(project string) bool { return project == privateTestProject })
	for _, row := range []struct {
		name   string
		viewer model.Viewer
		want   bool
	}{
		{"the server", *model.ServerViewer, true},
		{"a full member while every project is public", model.Viewer{Open: true, Sees: some}, true},
		{"a full member of every project", model.Viewer{Open: true, AnyPrivate: true, Sees: every}, true},
		{"a full member outside one", model.Viewer{Open: true, AnyPrivate: true, Sees: some}, false},
		{"a limited member of every project", model.Viewer{Restricted: true, AnyPrivate: true, Sees: every}, false},
	} {
		ctx := rig.served.requestContext(withHeldViewer(t.Context(), row.viewer))
		if got, err := seesEveryWriter(ctx, rig.served.deps.Store.Pool); err != nil || got != row.want {
			t.Errorf("%s sees every writer: %t (%v), want %t", row.name, got, err, row.want)
		}
	}
}

type reasonsReader struct {
	ctx  context.Context
	pool *store.Pool
}

func (reader reasonsReader) QueryRow(_ context.Context, statement string, arguments ...any) pgx.Row {
	return reader.pool.QueryRow(reader.ctx, statement, arguments...)
}

const manyFollowers, otherEvents = 50, 5000

// seedManyFollows makes a question and a thread of many followers, and a thread whose one follow a minute of other events
// separates from its event.
func (rig *followReasonsRig) seedManyFollows(t *testing.T) (question, many, waited followSubject) {
	t.Helper()
	question = followSubject{"question", createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/asks", map[string]any{"question": "A person's question?"}))}
	many, waited = rig.openAsPerson(t), rig.openAsPerson(t)
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []struct {
			sql       string
			arguments []any
		}{
			{`alter table public.events disable trigger user`, nil},
			{`insert into agent_sessions (id, project_key, placed_by_broker, person)
				select 'one-of-many-' || g, $1, true, $2 from generate_series(1, $3::int) g`, []any{brokerTestProject, brokerTestPerson, manyFollowers}},
			{`insert into ask_followers (ask_id, session_id, since)
				select $1::text::uuid, 'one-of-many-' || g, now() + g * interval '10 milliseconds' from generate_series(1, $2::int) g`, []any{question.id, manyFollowers}},
			{`insert into comment_thread_follows (comment_id, session_id, follows, since)
				select $1::text::uuid, 'one-of-many-' || g, true, now() + g * interval '10 milliseconds' from generate_series(1, $3::int) g
				union all select $2::text::uuid, $4::text, true, now() + interval '50 seconds'`, []any{many.id, waited.id, manyFollowers, reasonsAgent}},
			{`insert into public.events (issue_key, seq, type, actor, payload, notify, created_at)
				select $1, 1000000 + row_number() over (), e.type, jsonb_build_object('kind', 'user', 'id', $4::text), e.payload, false, e.at
				from (
					select 'thread.follower_added' as type, now() + g * interval '10 milliseconds' as at,
						jsonb_build_object('comment_id', $2::text, 'session_id', 'one-of-many-' || g) as payload from generate_series(1, $5::int) g
					union all
					select 'ask.follower_added', now() + g * interval '10 milliseconds',
						jsonb_build_object('ask_id', $8::text, 'session_id', 'one-of-many-' || g) from generate_series(1, $5::int) g
					union all
					select 'thread.follower_added', now() + interval '1 second', jsonb_build_object('comment_id', $3::text, 'session_id', $6::text)
					union all
					select 'comment.created', now() + interval '2 seconds' + g * interval '8 milliseconds', jsonb_build_object('id', 'other-' || g)
					from generate_series(1, $7::int) g
				) e`, []any{rig.issue, many.id, waited.id, brokerTestPerson, manyFollowers, reasonsAgent, otherEvents, question.id}},
			{`update public.events set subject_project = $1, target_project_keys = '{}', target_owner_required = false, target_parties = '{}'
				where issue_key = $2 and seq > 1000000`, []any{brokerTestProject, rig.issue}},
			{`alter table public.events enable trigger user`, nil},
		} {
			if _, err := tx.Exec(t.Context(), statement.sql, statement.arguments...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the follows and the other events: %v", err)
	}
	seedExec(t, rig.database, "statistics", `analyze public.events, ask_followers, comment_thread_follows, comments`)
	return question, many, waited
}

// TestFollowsReadTheirEventsByTime: a thread's follow is found from its own time backwards, so a list of many reads about
// one event for each, and one whose event a full minute of other events lies before still searches events_created_at.
func TestFollowsReadTheirEventsByTime(t *testing.T) {
	t.Parallel()
	rig := newFollowReasonsRig(t)
	_, many, waited := rig.seedManyFollows(t)
	reader := reasonsReader{
		ctx:  rig.served.requestContext(withHeldViewer(t.Context(), model.Viewer{Open: true, AnyPrivate: true, Sees: []string{brokerTestProject}})),
		pool: rig.served.deps.Store.Pool,
	}
	for _, row := range []struct {
		name    string
		subject followSubject
		found   int
		most    float64
	}{
		{"many followers", many, manyFollowers, 20 * manyFollowers},
		{"a minute of other events", waited, 1, otherEvents + 200},
	} {
		arguments := []any{[]string{row.subject.id}, threadreach.MaxDepth, []time.Time(nil)}
		var raw []byte
		if err := reader.QueryRow(t.Context(), "explain (format json) "+threadreach.ReasonsQuery, arguments...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plans []struct {
			Plan json.RawMessage `json:"Plan"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("decode the plan: %v: %s", err, raw)
		}
		if !planReadsIndex(t, plans[0].Plan, "events_created_at") {
			t.Errorf("%s: the follows' events are not read through events_created_at: %s", row.name, raw)
		}
		reasons, err := threadFollowReasons(reader.ctx, reader.pool, []string{row.subject.id}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if found := len(reasons[row.subject.id]); found != row.found {
			t.Errorf("%s: the reasons name %d agents, want %d", row.name, found, row.found)
		}
		work := readListWork(t, reader, []listReadStatement{{sql: threadreach.ReasonsQuery, args: arguments}}, true)
		if work.rows > row.most {
			t.Errorf("%s: the reasons examine %.0f rows, want at most %.0f", row.name, work.rows, row.most)
		}
		t.Logf("%s: the reasons examine %.0f rows and %d buffers", row.name, work.rows, work.buffers)
	}
}

func TestAnEventsFollowerIsFoundByAnyEntryButItsOwnHiddenOnes(t *testing.T) {
	t.Parallel()
	const ask = "00000000-0000-4000-8000-000000000001"
	hidden := model.Actor{Kind: "session", ID: reasonsAgent, Project: new("PRIV")}
	open := model.Actor{Kind: "session", ID: reasonsAgent, Project: new("PUB")}
	person := model.Actor{Kind: "user", ID: "person"}
	other := model.Actor{Kind: "session", ID: reasonsOther, Project: new("PRIV")}
	entry := func(event int64, kind string, by model.Actor) asks.FollowEntry {
		return asks.FollowEntry{Event: event, Type: kind, By: by}
	}
	for _, row := range []struct {
		name            string
		entries         []asks.FollowEntry
		event           int64
		viewer, session string
		want            bool
	}{
		{"its hidden question", []asks.FollowEntry{entry(1, "ask.opened", hidden)}, 9, "", reasonsAgent, false},
		{"its visible question", []asks.FollowEntry{entry(1, "ask.opened", open)}, 9, "", reasonsAgent, true},
		{"its hidden follow", []asks.FollowEntry{entry(1, "ask.follower_added", hidden)}, 9, "", reasonsAgent, false},
		{"a person's addition", []asks.FollowEntry{entry(1, "ask.follower_added", person)}, 9, "", reasonsAgent, true},
		{"another hidden agent's addition", []asks.FollowEntry{entry(1, "ask.follower_added", other)}, 9, "", reasonsAgent, true},
		{"no entry", nil, 9, "", reasonsAgent, false},
		{"a hidden question and a visible reply", []asks.FollowEntry{entry(1, "ask.opened", hidden), entry(5, "comment.created", open)}, 9, "", reasonsAgent, true},
		{"a visible reply after the event", []asks.FollowEntry{entry(1, "ask.opened", hidden), entry(5, "comment.created", open)}, 4, "", reasonsAgent, false},
		{"a visible reply before it left", []asks.FollowEntry{
			entry(1, "comment.created", open), entry(2, "ask.follower_removed", person), entry(3, "ask.follower_added", hidden),
		}, 9, "", reasonsAgent, false},
		{"who asked visibly and left", []asks.FollowEntry{entry(1, "ask.opened", open), entry(2, "ask.follower_removed", person)}, 9, "", reasonsAgent, true},
		{"who asked hidden and was added again", []asks.FollowEntry{
			entry(1, "ask.opened", hidden), entry(2, "ask.follower_removed", person), entry(3, "ask.follower_added", person),
		}, 9, "", reasonsAgent, true},
		{"the reader's own session", []asks.FollowEntry{entry(1, "ask.opened", hidden)}, 9, reasonsAgent, reasonsAgent, true},
		{"a session that the reader does not see", []asks.FollowEntry{entry(1, "ask.follower_added", person)}, 9, "", "session-of-the-hidden-project", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			reader := eventReader{
				viewer:   model.Viewer{Sees: []string{"PUB"}, AnyPrivate: true, Session: row.viewer},
				sessions: map[string]bool{reasonsAgent: true},
				follows:  map[string]map[string][]asks.FollowEntry{ask: {row.session: row.entries}},
				agents: agentJudge{untitled: noAgent, hides: func(agent contracts.DispatchWorkflowActor) bool {
					return agent.Kind == "session" && slices.Contains(agent.Projects(), "PRIV")
				}},
			}
			if found := reader.findsFollower(row.event, ask, row.session); found != row.want {
				t.Errorf("found=%t, want %t", found, row.want)
			}
		})
	}
}
