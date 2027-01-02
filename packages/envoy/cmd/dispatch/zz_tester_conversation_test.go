//go:build twobuild && testhooks

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	ztOrigin = "https://dispatch.example"
	ztPerson = "zt-talk@example.com"
)

// ztTalk signs requests of sessions whose broker token names one project. Such a session's new version of a file of its
// conversation takes the file into that project, and a person's new version takes it out again.
type ztTalk struct {
	env    map[string]string
	broker *ciphertokentest.StubBroker
	caller *ciphertokentest.Caller
}

type ztFile struct {
	session, project, id, text string
	versions                   int
}

func ztConversations(t *testing.T) *ztTalk {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	return &ztTalk{broker: broker, caller: ciphertokentest.NewCaller(t), env: map[string]string{
		"DISPATCH_SERVER_URL":                       ztOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "zt-account", "dispatch-account-token\n"),
	}}
}

func (k *ztTalk) file(tag, project string) *ztFile {
	f := &ztFile{session: "ses_zt" + tag, project: project}
	k.broker.Says("token-of-"+f.session, ciphertoken.Introspection{
		Active: true, Person: ztPerson, Session: f.session, ProjectScope: cipheroauth.ProjectScopeNamed,
		Projects: []string{project}, Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(),
		ValidFor: new(int64(8)), ClientID: cipheroauth.ExchangeClientID, Thumbprint: k.caller.JKT(),
	})
	return f
}

func (k *ztTalk) upload(t *testing.T, p *dispatchProcess, f *ztFile, asSession bool) error {
	path, text := "/api/v1/agents/"+f.session+"/artifacts", fmt.Sprintf("Words %d of %s.", f.versions+1, f.session)
	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "talk.txt"}, "talk.txt", "text/plain", []byte(text))
	if err != nil {
		return err
	}
	header := asUser(dispatchTestLogin)
	if asSession {
		signed := k.caller.Signed(t, http.MethodPost, ztOrigin+path, "token-of-"+f.session)
		header = http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}}
	}
	header.Set("Content-Type", bodyType)
	answer, err := p.trySend(http.MethodPost, path, body.String(), header)
	if err != nil {
		return err
	}
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if answer.status != http.StatusCreated {
		return errors.New(answer.String())
	}
	if err := json.Unmarshal(answer.body, &uploaded); err != nil || uploaded.Artifact.ID == "" || uploaded.Version.Number != f.versions+1 {
		return fmt.Errorf("want version %d: %v: %s", f.versions+1, err, answer)
	}
	f.id, f.text, f.versions = uploaded.Artifact.ID, text, uploaded.Version.Number
	return nil
}

func (k *ztTalk) key(t *testing.T, b *twoBuilds, f *ztFile) string {
	t.Helper()
	return ztOne[string](t, b, `select coalesce(subject_project, '-') || ' ' || coalesce(owner, '-') from artifacts where id = $1::uuid`, f.id)
}

// moveOnce makes a file as a person and gives it its next version as the session, which takes it into the project.
func (k *ztTalk) moveOnce(t *testing.T, p *dispatchProcess, f *ztFile) error {
	if err := k.upload(t, p, f, false); err != nil {
		return err
	}
	return k.upload(t, p, f, true)
}

// move gives a conversation its file through first, as a person, and the file's next version through next, as the session.
func (k *ztTalk) move(t *testing.T, b *twoBuilds, first, next *dispatchProcess, tag, project string) *ztFile {
	t.Helper()
	f := k.file(tag, project)
	for n, p := range []*dispatchProcess{first, next} {
		if err := k.upload(t, p, f, n == 1); err != nil {
			t.Errorf("%s: version %d through the %s: %v", tag, n+1, b.buildName(p), err)
			return f
		}
		if key, moved := k.key(t, b, f), n == 1; moved != (key == f.project+" -") {
			t.Errorf("%s: at version %d the file belongs to %q; in its project: want %t", tag, n+1, key, moved)
		} else {
			t.Logf("%s: version %d through the %s: the file belongs to %q", tag, n+1, b.buildName(p), key)
		}
	}
	return f
}

func (k *ztTalk) read(t *testing.T, b *twoBuilds, p *dispatchProcess, files ...*ztFile) {
	t.Helper()
	for _, f := range files {
		path := "/api/v1/agents/" + f.session + "/artifacts"
		if answer := p.send(t, http.MethodGet, path+"/talk-txt/versions/"+strconv.Itoa(f.versions), "", asUser(dispatchTestLogin)); answer.status != http.StatusOK || string(answer.body) != f.text {
			t.Errorf("the %s reads version %d of %s as %s, want %q", b.buildName(p), f.versions, f.session, answer, f.text)
		}
		if answer := p.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin)); answer.status != http.StatusOK || !strings.Contains(string(answer.body), f.id) {
			t.Errorf("the %s lists the files of %s without %s: %s", b.buildName(p), f.session, f.id, answer)
		}
	}
}

// ztTimeline notes when each migration is recorded, so that a long request can be laid beside the one that ran.
func ztTimeline(t *testing.T, b *twoBuilds) (end func()) {
	t.Helper()
	known := ztOne[[]int64](t, b, `select array_agg(version::bigint) from schema_migrations`)
	stopped, done, began := make(chan struct{}), make(chan struct{}), time.Now()
	var lines []string
	go func() {
		defer close(done)
		for {
			var fresh []int64
			if err := b.database.Pool.QueryRow(testwait.Context(t), `select coalesce(array_agg(version::bigint order by version), '{}') from schema_migrations where version::bigint <> all($1::bigint[])`, known).Scan(&fresh); err == nil && len(fresh) > 0 {
				known = append(known, fresh...)
				lines = append(lines, fmt.Sprintf("%s %v", time.Since(began).Round(time.Millisecond), fresh))
			}
			select {
			case <-stopped:
				return
			case <-time.After(30 * time.Millisecond):
			}
		}
	}()
	return func() {
		close(stopped)
		<-done
		t.Logf("began %s; recorded: %s", began.Format("15:04:05.000"), strings.Join(lines, "; "))
	}
}

// TestZZTesterAConversationFileMovesInOneStep: one migrate step applies every pending migration, the change's and the other
// ones, while the earlier build serves and files move between projects through its own requests. Then each build moves
// files beside the other, and the earlier build alone again.
func TestZZTesterAConversationFileMovesInOneStep(t *testing.T) {
	ztEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		b, talk := ztPair(t, earlier), ztConversations(t)
		old := b.startPrevious(t, talk.env)
		if _, err := b.database.Pool.Exec(testwait.Context(t), `insert into people (email, member_kind) values ($1, 'full')`, ztPerson); err != nil {
			t.Fatal(err)
		}
		project := uniqueProjectKey(t, "ZC")
		old.createProject(t, project, "Conversations")
		issue := createLegionIssue(t, old, project, "Load")
		_, first := createDocument(t, old, project, "First", "# First\n\nEdit 0.\n")
		_, second := createDocument(t, old, project, "Second", "# Second\n\nEdit 0.\n")
		ztSeed(t, b, project, first)
		before := talk.move(t, b, old, old, "before", project)
		var busy []*ztFile
		if stand := ztStanding(t, b); stand != len(ztTables) {
			t.Fatalf("%d of the tables stand before the step", stand)
		}

		versions := ztOne[int](t, b, `select count(*) from schema_migrations`)
		load, end := ztStartLoad(t, old, project, issue, first, second), ztTimeline(t, b)
		load.each("make and move a conversation file", func(i int) error {
			f := talk.file(fmt.Sprintf("busy%d", i), project)
			if err := talk.moveOnce(t, old, f); err != nil {
				return err
			}
			busy = append(busy, f)
			return nil
		})
		time.Sleep(3 * time.Second)
		began := time.Now()
		finishLaneMigrate(t, startLaneMigrate(t, b.executable, b.databaseURL(t), lanePage(t), nil), 0)
		t.Logf("one step applied %d migrations in %s", ztOne[int](t, b, `select count(*) from schema_migrations`)-versions, time.Since(began))
		time.Sleep(3 * time.Second)
		load.finish(t, "while one step ran all migrations")
		end()
		if stand := ztStanding(t, b); stand != 0 {
			t.Errorf("%d of the tables stand after the step", stand)
		}
		moved := ztOne[int](t, b, `select count(*) from artifacts where session_id like 'ses\_ztbusy%' and subject_project = $1 and owner is null`, project)
		if moved != len(busy) || moved < 20 {
			t.Errorf("%d files moved during the step, and %d of them are in the project", len(busy), moved)
		}
		ztCleanLog(t, "earlier build through the step", old)

		current := b.startCurrent(t, talk.env)
		files := []*ztFile{
			before,
			talk.move(t, b, old, old, "older", project), talk.move(t, b, current, current, "newer", project),
			talk.move(t, b, old, current, "oldernewer", project), talk.move(t, b, current, old, "newerolder", project),
		}
		if len(busy) > 0 {
			files = append(files, busy[0], busy[len(busy)/2], busy[len(busy)-1])
		}
		gone := makeTypedDocument(t, old, b.buildName(old), issue, "Gone.md")
		removeTypedDocument(t, old, b.buildName(old), gone)
		created := ztOne[string](t, b, `select key from issues where title = $1 and project_key = $2`, fmt.Sprintf("Load %d", load.count["create issue"]-1), project)
		for _, p := range []*dispatchProcess{old, current} {
			talk.read(t, b, p, files...)
			for n, document := range []string{first, second} {
				want := fmt.Sprintf("Edit %d.", load.count[fmt.Sprintf("edit-%d", n)])
				testwait.Eventually(t, "the "+b.buildName(p)+" to read "+want, func() bool { return strings.Contains(p.documentText(t, document), want) })
			}
			p.call(t, http.MethodGet, "/api/v1/issues/"+created, "", http.StatusOK)
			answer := p.send(t, http.MethodGet, "/api/v1/artifacts/"+gone.id, "", asUser(dispatchTestLogin))
			t.Logf("the %s answers %d for the removed document", b.buildName(p), answer.status)
			if answer.status == http.StatusOK {
				t.Errorf("the %s still serves a removed document: %s", b.buildName(p), answer)
			}
		}
		stop(t, old, current)
		ztCleanLog(t, "earlier build beside the head", old)
		ztCleanLog(t, "current build", current)

		finishLaneMigrate(t, startLaneMigrate(t, b.build.executable(), b.databaseURL(t), b.build.path("web"), nil), 0)
		again := b.startPrevious(t, talk.env)
		talk.read(t, b, again, append(files, talk.move(t, b, again, again, "return", project))...)
		stop(t, again)
		ztCleanLog(t, "earlier build alone again", again)
	})
}
