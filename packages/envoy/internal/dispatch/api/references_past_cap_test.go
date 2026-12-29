package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type namedReferences struct {
	ID         string                   `json:"id"`
	ArtifactID string                   `json:"artifact_id"`
	Listed     []model.ChangedReference `json:"references_changed"`
	Cut        bool                     `json:"references_changed_truncated"`
	CutKinds   []string                 `json:"references_changed_truncated_kinds"`

	payload json.RawMessage
}

func (named namedReferences) issues() []string {
	keys := []string{}
	for _, reference := range named.Listed {
		if reference.Kind == "issue" {
			keys = append(keys, reference.ID)
		}
	}
	slices.Sort(keys)
	return keys
}

func surveyIssues(t *testing.T, rig *privateProjectRig, project string, count int) []string {
	t.Helper()
	const before = 1000
	seedExec(t, rig.database, "the survey issues of "+project, `insert into issues (key, project_key, number, title, created_by, rank)
		select $1::text || '-' || n, $1::text, n, 'Survey ' || n, '{"kind":"user","id":"alice"}', 'U' || n
		from generate_series($2::int + 1, $2::int + $3::int) n`, project, before, count)
	keys := make([]string, count)
	for index := range keys {
		keys[index] = fmt.Sprintf("%s-%d", project, before+index+1)
	}
	return keys
}

func readKeys(keys ...string) string { return "Read " + strings.Join(keys, " and ") + "." }

func referencesNamedBy(t *testing.T, rig *privateProjectRig, login, version, issue, eventType, id string) namedReferences {
	t.Helper()
	type row struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	path := "/api/" + version + "/issues/" + issue + "/events"
	response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
	requireTaken(t, "GET "+path+" as "+login, response, http.StatusOK)
	var rows []row
	if version == "v1" {
		rows = decodeBody[[]row](t, response)
	} else {
		rows = decodeBody[struct {
			Items []row `json:"items"`
		}](t, response).Items
	}
	for _, event := range rows {
		if event.Type != eventType {
			continue
		}
		named := namedReferences{payload: event.Payload}
		if err := json.Unmarshal(event.Payload, &named); err != nil {
			t.Fatalf("decode %s of %s: %v", eventType, path, err)
		}
		if id == "" || named.ID == id || named.ArtifactID == id {
			return named
		}
	}
	t.Fatalf("%s holds no %s %s for %s: %s", path, eventType, id, login, response.Body)
	return namedReferences{}
}

// TestAKindPastTheCapIsNamedOnlyToAReaderOfEveryProject: a member's comment names more issues than an event lists, one of
// them hidden from others or every one. The member's event names the kind. A reader outside gets the visible issues and no
// word of the kind, as for a text with as many keys of no issue.
func TestAKindPastTheCapIsNamedOnlyToAReaderOfEveryProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	outsiders := followerReaders[:2]
	for _, reader := range outsiders {
		rig.seedReader(t, reader)
	}
	issue := rig.issue(t, brokerTestProject, "Visible issue", nil)
	visible := surveyIssues(t, rig, brokerTestProject, refs.CountedChangeLimit)
	hidden := surveyIssues(t, rig, privateTestProject, refs.CountedChangeLimit+1)
	rig.makePrivate(t)
	for what, text := range map[string]struct{ keys, shown []string }{
		"one hidden issue among visible ones": {append(slices.Clone(visible), hidden[0]), visible},
		"hidden issues alone":                 {hidden, []string{}},
	} {
		comment := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": readKeys(text.keys...)}))
		for _, version := range []string{"v1", "v2"} {
			if named := referencesNamedBy(t, rig, brokerTestPerson, version, issue, "comment.created", comment); !named.Cut || !slices.Equal(named.CutKinds, []string{"issue"}) || !slices.Equal(named.issues(), text.shown) {
				t.Errorf("%s: a reader of every project gets the kinds %v past the cap and %d issues on %s, want the kind issue and the %d public ones",
					what, named.CutKinds, len(named.issues()), version, len(text.shown))
			}
			for _, reader := range outsiders {
				if named := referencesNamedBy(t, rig, reader.login, version, issue, "comment.created", comment); named.Cut || named.CutKinds != nil || !slices.Equal(named.issues(), text.shown) {
					t.Errorf("%s: %s gets the kinds %v past the cap and %d issues on %s, want none and %d",
						what, reader.login, named.CutKinds, len(named.issues()), version, len(text.shown))
				}
			}
		}
	}
}

// TestAKindPastTheCapIsNamedToAFullMemberForItsPublicItems: a comment names as many public issues as an event lists, and
// one of the project LATER. While LATER is public, a full member outside another private project is told of the kind, as
// one who sees every project is. A comment written while LATER is private never tells them, and one written before stops
// telling them. A limited member is never told.
func TestAKindPastTheCapIsNamedToAFullMemberForItsPublicItems(t *testing.T) {
	t.Parallel()
	const later = "LATER"
	rig := newPrivateProjectRig(t, testServerOptions{})
	full, limited := followerReaders[0], followerReaders[1]
	rig.seedReader(t, full)
	rig.seedReader(t, limited)
	requireTaken(t, "create "+later, rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": later, "name": later}), http.StatusCreated)
	issue := rig.issue(t, brokerTestProject, "Visible issue", nil)
	visible := surveyIssues(t, rig, brokerTestProject, refs.CountedChangeLimit)
	text := readKeys(append(slices.Clone(visible), surveyIssues(t, rig, later, 1)...)...)
	rig.makePrivate(t)
	turn := func(visibility string) {
		t.Helper()
		accessWrite(t, rig.database, "make "+later+" "+visibility, func(tx pgx.Tx) error {
			by := model.BrowserActor(brokerTestPerson)
			if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, later, brokerTestPerson, by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, later, visibility, by)
			return err
		})
	}
	comment := func() string {
		t.Helper()
		return createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": text}))
	}
	require := func(when, id string, listed []string, told map[string]bool) {
		t.Helper()
		for _, reader := range []string{brokerTestPerson, full.login, limited.login} {
			var kinds []string
			if told[reader] {
				kinds = []string{"issue"}
			}
			for _, version := range []string{"v1", "v2"} {
				named := referencesNamedBy(t, rig, reader, version, issue, "comment.created", id)
				if named.Cut != told[reader] || !slices.Equal(named.CutKinds, kinds) || !slices.Equal(named.issues(), listed) {
					t.Errorf("%s: %s gets the kinds %v past the cap and %d issues on %s, want %v and %d",
						when, reader, named.CutKinds, len(named.issues()), version, kinds, len(listed))
				}
				if strings.Contains(string(named.payload), "references_changed_truncated_projects") {
					t.Errorf("%s: %s gets the counts that only the server needs on %s: %s", when, reader, version, named.payload)
				}
			}
		}
	}
	everyProject, andFull := map[string]bool{brokerTestPerson: true}, map[string]bool{brokerTestPerson: true, full.login: true}

	before := comment()
	require("written while LATER is public", before, []string{}, andFull)
	turn(model.ProjectPrivate)
	during := comment()
	require("written before LATER turned private", before, []string{}, everyProject)
	require("written while LATER is private", during, visible, everyProject)
	turn(model.ProjectPublic)
	require("written before LATER was private", before, []string{}, andFull)
	require("written while LATER was private", during, visible, everyProject)
}

// TestTheCountsPastTheCapStayInDispatch: with everything public, a comment names one issue more than an event lists. Its stored
// event counts them by project. The message to an agent has the members of one about a comment that names no issue, and the two
// marks of the cut.
func TestTheCountsPastTheCapStayInDispatch(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "Visible issue", nil)
	const past = refs.CountedChangeLimit + 1
	write := func(text string) (stored, published map[string]json.RawMessage) {
		t.Helper()
		comment := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": text}))
		var payload json.RawMessage
		if err := rig.database.Pool.QueryRow(t.Context(),
			`select payload from events where type = 'comment.created' and payload->>'id' = $1`, comment).Scan(&payload); err != nil {
			t.Fatalf("read the stored event of comment %s: %v", comment, err)
		}
		message, _, err := outbox.Envelope(model.Event{ID: 1, Type: "comment.created", IssueKey: &issue, Project: brokerTestProject, Payload: payload}, "")
		if err != nil {
			t.Fatalf("publish the event of comment %s: %v", comment, err)
		}
		var event struct {
			Payload map[string]json.RawMessage `json:"payload"`
		}
		if err := errors.Join(json.Unmarshal(payload, &stored), json.Unmarshal([]byte(message.Payload), &event)); err != nil {
			t.Fatalf("decode the event of comment %s: %v", comment, err)
		}
		return stored, event.Payload
	}
	_, plain := write("Read nothing else.")
	stored, published := write(readKeys(surveyIssues(t, rig, brokerTestProject, past)...))

	var counts map[string]map[string]int
	if err := json.Unmarshal(stored[model.ReferencesChangedTruncatedProjectsKey], &counts); err != nil || counts["issue"][brokerTestProject] != past {
		t.Errorf("the stored event counts %s past the cap, %v, want %d issues of %s", stored[model.ReferencesChangedTruncatedProjectsKey], err, past, brokerTestProject)
	}
	want := slices.Sorted(maps.Keys(plain))
	want = append(want, model.ReferencesChangedTruncatedKey, model.ReferencesChangedTruncatedKindsKey)
	slices.Sort(want)
	if got := slices.Sorted(maps.Keys(published)); !slices.Equal(got, want) {
		t.Errorf("the message to an agent has the members %q, want %q", got, want)
	}
}

// TestAGuessedKeyInANewSpecCountsAsOneOfNoIssue: an outsider files an issue whose spec names as many visible issues as an
// event lists, and one key more. Whether that key is of a hidden issue or of none, the event lists the visible ones. The
// same spec by a member passes the cap.
func TestAGuessedKeyInANewSpecCountsAsOneOfNoIssue(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	rig.seedReader(t, followerReaders[0])
	outsider := followerReaders[0].login
	visible := surveyIssues(t, rig, brokerTestProject, refs.CountedChangeLimit)
	hidden := surveyIssues(t, rig, privateTestProject, 1)[0]
	rig.makePrivate(t)
	file := func(writer, key string) string {
		t.Helper()
		return createdIssue(t, "file an issue as "+writer, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": brokerTestProject, "title": "Survey plan", "force": true,
			"spec": "# Spec\n\n" + readKeys(append(slices.Clone(visible), key)...) + "\n",
		}, writer)).Key
	}
	for what, key := range map[string]string{"a hidden issue": hidden, "no issue": privateTestProject + "-9999"} {
		issue := file(outsider, key)
		for _, reader := range []string{outsider, brokerTestPerson} {
			if named := referencesNamedBy(t, rig, reader, "v1", issue, "issue.created", ""); named.Cut || !slices.Equal(named.issues(), visible) {
				t.Errorf("an outsider's guess at %s: %s gets the kinds %v past the cap and %d issues, want none and the %d visible ones",
					what, reader, named.CutKinds, len(named.issues()), len(visible))
			}
		}
	}
	if named := referencesNamedBy(t, rig, brokerTestPerson, "v1", file(brokerTestPerson, hidden), "issue.created", ""); !named.Cut || !slices.Equal(named.issues(), visible) {
		t.Errorf("a member's spec with one issue more than the cap gives the kinds %v past it and %d issues, want the kind issue and the %d public ones",
			named.CutKinds, len(named.issues()), len(visible))
	}
}

// TestAGuessedKeyTellsItsWriterNothing: a member of one private project names as many issues that they see as an event
// lists, and one key of another private project. The event is the same whether that key is of an issue or of none, also
// for text that they type live, which the server settles with a role that sees every issue.
func TestAGuessedKeyTellsItsWriterNothing(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour, browserPeers: true})
	for _, reader := range followerReaders {
		rig.seedReader(t, reader)
	}
	writer := followerReaders[2].login
	public := surveyIssues(t, rig, brokerTestProject, refs.CountedChangeLimit-40)
	visible := append(slices.Clone(public), surveyIssues(t, rig, secondPrivateProject, 40)...)
	hidden, unknown := surveyIssues(t, rig, privateTestProject, 1)[0], privateTestProject+"-9999"
	issue := rig.issue(t, brokerTestProject, "Guesses", nil)
	rig.makePrivate(t)
	documents := rig.deps.Docs.(*docs.Service)
	for _, write := range []struct {
		name, eventType string
		send            func(t *testing.T, key string) string
	}{
		{"a comment", "comment.created", func(t *testing.T, key string) string {
			return createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
				map[string]any{"body": readKeys(append(slices.Clone(visible), key)...)}, writer))
		}},
		{"text typed live", "artifact.version", func(t *testing.T, key string) string {
			document := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "guess-"+key+".md", "Placeholder.\n").Artifact.ID
			peer := connectPeerAs(t, documents, document, writer)
			testcleanup.Add(t, peer.close)
			peer.edit(t, func(tree *pmdoc.Node) error {
				typed := false
				pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
					if node.Text == "Placeholder." {
						node.Text, typed = readKeys(append(slices.Clone(visible), key)...), true
					}
					return !typed
				})
				if !typed {
					return errors.New("the document holds no placeholder")
				}
				return nil
			})
			peer.barrier(t)
			documents.SettleNow(document)
			awaitOwingNothingOn(t, rig.database, document)
			return document
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			ofHidden, ofUnknown := write.send(t, hidden), write.send(t, unknown)
			for login, shown := range map[string][]string{writer: visible, followerReaders[0].login: public} {
				read := func(id, key string) (namedReferences, string) {
					named := referencesNamedBy(t, rig, login, "v1", issue, write.eventType, id)
					return named, strings.NewReplacer(key, "GUESS-1", strings.ToLower(key), "guess-1").Replace(string(normalizeReadAsBefore(named.payload)))
				}
				named, got := read(ofHidden, hidden)
				_, want := read(ofUnknown, unknown)
				if got != want {
					t.Errorf("%s gets, for a key of a hidden issue,\n%s\nand for a key of no issue\n%s", login, got, want)
				}
				if !slices.Equal(named.issues(), shown) {
					t.Errorf("%s gets %d issues, want the %d that they see, or the comparison above says nothing", login, len(named.issues()), len(shown))
				}
			}
		})
	}
}
