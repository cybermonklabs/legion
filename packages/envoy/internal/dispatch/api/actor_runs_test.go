package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// actor_runs_test.go holds the run binding (actor_runs.go) to spec R2, "Server": each Actor of an
// agent session's write on an issue carries the one run of that issue whose record names the
// session and whose start and end hold the write's time. Runs are seeded as the daemon writes
// them, through the step records route (PUT /api/v1/issues/{key}/steps/{id}): a start that names
// no session and no model, and an end that names both.

// runRig is a server whose issues the tests write through the API, and whose runs they seed.
type runRig struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
	project  string
}

func newRunRig(t *testing.T, project string) *runRig {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	rig := &runRig{handler: handler, database: database, deps: deps, served: served, project: project}
	rig.createProject(t, project)
	return rig
}

func (rig *runRig) createProject(t *testing.T, key string) {
	t.Helper()
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
}

// issue files an issue of the rig's project as alice and answers its key.
func (rig *runRig) issue(t *testing.T, title string) string {
	t.Helper()
	return rig.issueIn(t, rig.project, title)
}

func (rig *runRig) issueIn(t *testing.T, project, title string) string {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": title}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("file issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response).Key
}

// as writes body as the session, which no credential proves: the body names it, as an agent
// that holds the shared token does.
func (rig *runRig) as(t *testing.T, session, method, target string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body = maps.Clone(body)
	if body == nil {
		body = map[string]any{}
	}
	body["actor"] = map[string]any{"kind": "session", "id": session}
	return sessionRequest(t, rig.handler, method, target, body)
}

// asOK is as for a write the row expects to land.
func (rig *runRig) asOK(t *testing.T, session, method, target string, body map[string]any) []byte {
	t.Helper()
	response := rig.as(t, session, method, target, body)
	if response.Code != http.StatusOK && response.Code != http.StatusCreated {
		t.Fatalf("%s %s as %s: status=%d body=%s", method, target, session, response.Code, response.Body.String())
	}
	return response.Body.Bytes()
}

// get reads target as alice.
func (rig *runRig) get(t *testing.T, target string) []byte {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return response.Body.Bytes()
}

// startRun writes the start of a run of issue, as the daemon writes it: no session, no model. It
// answers the run's id.
func (rig *runRig) startRun(t *testing.T, issue string, start time.Time) string {
	t.Helper()
	id := uuid.NewString()
	putStepOK(t, rig.handler, issue, id, withFields(stepIdentity(daemonSessionOf(projectOfIssue(issue))), map[string]any{
		"agent": "legion-test-implementer", "started_at": start,
	}))
	return id
}

// endRun writes the end of the run id of issue, naming the session and, where model is not empty,
// the model.
func (rig *runRig) endRun(t *testing.T, issue, id, session, model string, end time.Time) {
	t.Helper()
	body := map[string]any{"result": "passed", "ended_at": end, "session": session}
	if model != "" {
		body["model"] = model
	}
	putStepOK(t, rig.handler, issue, id, withFields(stepIdentity(daemonSessionOf(projectOfIssue(issue))), body))
}

// run seeds a whole run of issue, started at start and ended at end.
func (rig *runRig) run(t *testing.T, issue, session, model string, start, end time.Time) string {
	t.Helper()
	id := rig.startRun(t, issue, start)
	rig.endRun(t, issue, id, session, model, end)
	return id
}

// runAroundNow seeds a run whose window holds every write the test makes: an hour either side of
// now.
func (rig *runRig) runAroundNow(t *testing.T, issue, session, model string) string {
	t.Helper()
	now := time.Now().UTC()
	return rig.run(t, issue, session, model, now.Add(-time.Hour), now.Add(time.Hour))
}

func projectOfIssue(issue string) string {
	project, _, _ := strings.Cut(issue, "-")
	return project
}

const (
	sessionS     = "session-binder-s"
	sessionOther = "session-binder-other"
	modelM       = "anthropic/claude-opus-5"
)

// jsonDoc decodes body into the generic value a JSON document is.
func jsonDoc(t testing.TB, body []byte) any {
	t.Helper()
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return doc
}

// jsonAt is the member of doc that path names: a string is a key, an int an index.
func jsonAt(t testing.TB, doc any, path ...any) any {
	t.Helper()
	for index, step := range path {
		switch step := step.(type) {
		case string:
			object, ok := doc.(map[string]any)
			if !ok {
				t.Fatalf("%v of %v: %T is no object", path[:index+1], path, doc)
			}
			doc = object[step]
		case int:
			list, ok := doc.([]any)
			if !ok || step >= len(list) {
				t.Fatalf("%v of %v: no element %d in %v", path[:index+1], path, step, doc)
			}
			doc = list[step]
		}
	}
	return doc
}

// wantRun is the run an actor is to carry: its id, its issue and its model, "" for a run that
// names no model.
type wantRun struct{ id, issue, model string }

// requireRun fails unless actor is the session's actor of a write that carries want, or carries
// no run where want is nil.
func requireRun(t testing.TB, what string, actor any, want *wantRun) {
	t.Helper()
	object, ok := actor.(map[string]any)
	if !ok {
		t.Fatalf("%s: %v is no actor", what, actor)
	}
	run, held := object["run"]
	switch {
	case want == nil && held:
		t.Errorf("%s: carries the run %v, want none", what, run)
	case want != nil && !held:
		t.Errorf("%s: carries no run, want %+v", what, *want)
	case want != nil:
		got, _ := run.(map[string]any)
		wantMembers := map[string]any{"id": want.id, "issue": want.issue}
		if want.model != "" {
			wantMembers["model"] = want.model
		}
		if !reflect.DeepEqual(got, wantMembers) {
			t.Errorf("%s: carries the run %v, want %v", what, got, wantMembers)
		}
	}
}

// requireNoRunAnywhere fails if any member named run holds a value in doc.
func requireNoRunAnywhere(t testing.TB, what string, doc any) {
	t.Helper()
	switch doc := doc.(type) {
	case map[string]any:
		for key, value := range doc {
			if key == "run" {
				t.Errorf("%s: a run %v stands in the answer, want none", what, value)
			}
			requireNoRunAnywhere(t, what, value)
		}
	case []any:
		for _, value := range doc {
			requireNoRunAnywhere(t, what, value)
		}
	}
}

// specVersions is the versions of the issue's spec as its read lists them.
func (rig *runRig) specVersions(t *testing.T, issue string) []any {
	t.Helper()
	versions, _ := jsonAt(t, jsonDoc(t, rig.get(t, "/api/v1/issues/"+issue+"/artifacts/spec")), "versions").([]any)
	return versions
}

// versionTime is the creation time of version number of the issue's spec.
func (rig *runRig) versionTime(t *testing.T, issue string, number int) time.Time {
	t.Helper()
	for _, version := range rig.specVersions(t, issue) {
		if int(jsonAt(t, version, "number").(float64)) == number {
			created, err := time.Parse(time.RFC3339Nano, jsonAt(t, version, "created_at").(string))
			if err != nil {
				t.Fatalf("version %d of %s: %v", number, issue, err)
			}
			return created.UTC()
		}
	}
	t.Fatalf("%s's spec lists no version %d", issue, number)
	return time.Time{}
}

// saveVersion has the session save the next version of the issue's spec.
func (rig *runRig) saveVersion(t *testing.T, issue, session, words string) {
	t.Helper()
	rig.asOK(t, session, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts/spec/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": words + "\n"}},
		"summary": "a version",
	})
}

// versionRun is the run version number of the issue's spec carries on its first author, nil for
// none.
func (rig *runRig) versionAuthor(t *testing.T, issue string, number int) any {
	t.Helper()
	for _, version := range rig.specVersions(t, issue) {
		if int(jsonAt(t, version, "number").(float64)) == number {
			return jsonAt(t, version, "authors", 0)
		}
	}
	t.Fatalf("%s's spec lists no version %d", issue, number)
	return nil
}

// A version a session saves during its open run carries no run: the run's record names no session
// until the daemon writes its end. Once the end is recorded, the same version carries that run's
// id and model.
func TestAVersionSavedDuringAnOpenRunCarriesNoRunUntilItsEndIsRecorded(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "OPENR")
	issue := rig.issue(t, "A run still open")
	now := time.Now().UTC()
	id := rig.startRun(t, issue, now.Add(-time.Hour))
	rig.saveVersion(t, issue, sessionS, "Saved during the open run.")

	requireRun(t, "version 2 while the run is open", rig.versionAuthor(t, issue, 2), nil)

	rig.endRun(t, issue, id, sessionS, modelM, now.Add(time.Hour))
	requireRun(t, "version 2 once the end is recorded", rig.versionAuthor(t, issue, 2), &wantRun{id, issue, modelM})
	if author := jsonAt(t, jsonDoc(t, rig.get(t, "/api/v1/issues/"+issue+"/artifacts/spec")), "versions", 0, "authors", 0); true {
		requireRun(t, "version 1, which a person created", author, nil)
	}
}

// Two runs of one session on one issue: each version binds to the run whose time holds it.
func TestEachVersionOfASessionBindsToTheRunWhoseTimeHoldsIt(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "EACHV")
	issue := rig.issue(t, "Two runs of one session")
	rig.saveVersion(t, issue, sessionS, "First of the session.")
	rig.saveVersion(t, issue, sessionS, "Second of the session.")
	second, third := rig.versionTime(t, issue, 2), rig.versionTime(t, issue, 3)
	middle := second.Add(third.Sub(second) / 2).Truncate(time.Microsecond)
	first := rig.run(t, issue, sessionS, "model-a", second.Add(-time.Minute), middle)
	later := rig.run(t, issue, sessionS, "model-b", middle.Add(time.Microsecond), third.Add(time.Minute))

	requireRun(t, "version 2", rig.versionAuthor(t, issue, 2), &wantRun{first, issue, "model-a"})
	requireRun(t, "version 3", rig.versionAuthor(t, issue, 3), &wantRun{later, issue, "model-b"})
}

// A run's start and its end both hold a write: a write at the very moment a run began, and one at
// the very moment another ended, are each in their run.
func TestARunHoldsAWriteAtItsOwnStartAndEnd(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "BOUNDS")
	issue := rig.issue(t, "The bounds of a run")
	rig.saveVersion(t, issue, sessionS, "Written at a run's start.")
	rig.saveVersion(t, issue, sessionS, "Written at a run's end.")
	second, third := rig.versionTime(t, issue, 2), rig.versionTime(t, issue, 3)
	middle := second.Add(third.Sub(second) / 2).Truncate(time.Microsecond)
	starting := rig.run(t, issue, sessionS, modelM, second, middle)
	ending := rig.run(t, issue, sessionS, modelM, middle.Add(time.Microsecond), third)

	requireRun(t, "version 2, at its run's start", rig.versionAuthor(t, issue, 2), &wantRun{starting, issue, modelM})
	requireRun(t, "version 3, at its run's end", rig.versionAuthor(t, issue, 3), &wantRun{ending, issue, modelM})
}

// Where two runs of the session hold a write, or none does, the version carries no run.
func TestAVersionThatTwoRunsOrNoRunHoldCarriesNoRun(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "TWORUN")
	issue := rig.issue(t, "Two runs hold one write")
	rig.saveVersion(t, issue, sessionS, "Held by two runs.")
	rig.saveVersion(t, issue, sessionS, "Held by none.")
	second := rig.versionTime(t, issue, 2)
	rig.run(t, issue, sessionS, modelM, second.Add(-time.Minute), second)
	rig.run(t, issue, sessionS, modelM, second.Add(-2*time.Minute), second)

	requireRun(t, "version 2, held by two runs", rig.versionAuthor(t, issue, 2), nil)
	requireRun(t, "version 3, held by no run", rig.versionAuthor(t, issue, 3), nil)

	// A run of another session holds the write too, and is no run of this one.
	rig.run(t, issue, sessionOther, modelM, second.Add(-time.Hour), second.Add(time.Hour))
	requireRun(t, "version 2 beside another session's run", rig.versionAuthor(t, issue, 2), nil)
}

// A run of the same session on another issue holds no write on this one.
func TestARunOfTheSameSessionOnAnotherIssueBindsNothing(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "OTHERI")
	issue, other := rig.issue(t, "The issue written on"), rig.issue(t, "The issue the run is of")
	rig.saveVersion(t, issue, sessionS, "Written on one issue.")
	rig.runAroundNow(t, other, sessionS, modelM)

	requireRun(t, "version 2 of "+issue, rig.versionAuthor(t, issue, 2), nil)
}

// A run whose record names no model gives its id and its issue alone: the model is left out, not
// written empty.
func TestARunWithNoModelGivesItsIDAlone(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "NOMOD")
	issue := rig.issue(t, "A run with no model")
	rig.saveVersion(t, issue, sessionS, "Saved in a run that names no model.")
	id := rig.runAroundNow(t, issue, sessionS, "")

	requireRun(t, "version 2", rig.versionAuthor(t, issue, 2), &wantRun{id, issue, ""})
	author, _ := rig.versionAuthor(t, issue, 2).(map[string]any)
	if run, _ := author["run"].(map[string]any); run == nil || len(run) != 2 {
		t.Errorf("the run is %v, want its id and its issue alone", author["run"])
	}
}

// requestSites is the statements of one counted request that read step runs through the
// workflowstore fragment, found by its marker comment.
func fragmentStatements(trips, batched []string) int {
	count := 0
	for _, statement := range append(slices.Clone(trips), batched...) {
		if strings.Contains(statement, workflowstore.StepRunsFragmentMarker) {
			count++
		}
	}
	return count
}

// countedRunRequest sends one request as alice on a context a roundTrips counts.
func countedRunRequest(t *testing.T, handler http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the request: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequestWithContext(context.WithValue(context.Background(), countedRead{}, true), method, target, reader)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// The actor fields of the wire and the answers that hold one, found by the one guarded walk of
// every body a route declares (walkRouteShapeBodies).
func wireActorFields() map[actorField]bool {
	fields := map[actorField]bool{}
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
			t = t.Elem()
		}
		if t == actorType || seen[t] {
			return
		}
		seen[t] = true
		switch t.Kind() {
		case reflect.Map:
			walk(t.Elem())
		case reflect.Struct:
			for index := range t.NumField() {
				field := t.Field(index)
				if !field.IsExported() && !field.Anonymous || field.Tag.Get("json") == "-" {
					continue
				}
				if field.Type == actorType || field.Type == actorPtrType || field.Type == actorSliceType {
					fields[actorField{t, field.Name}] = true
					continue
				}
				walk(field.Type)
			}
		}
	}
	for _, entry := range walkRouteShapeBodies() {
		walk(entry.BodyType)
	}
	return fields
}

// Every Actor field of the wire is a field the binding reaches: an entry of actorWrites with the
// field that holds its write's time and the source of its issue, a field the binding names from a
// step run itself (actorFieldsOfARun: a bot's merge's session), or a field that binds no run, with
// its reason. Each entry names an issue source that exists: its own field, a field of a struct
// that holds its struct in some answer, or the route. A field a later change adds to an answer
// fails here until it is named.
func TestEveryActorFieldOfTheWireIsInTheBinding(t *testing.T) {
	t.Parallel()
	wire := wireActorFields()
	bodies := walkRouteShapeBodies()
	for field := range wire {
		_, bound := actorWriteByField[field]
		_, noIssue := actorFieldsOfNoIssue[field]
		_, ofARun := actorFieldsOfARun[field]
		switch {
		case bound && noIssue, bound && ofARun, noIssue && ofARun:
			t.Errorf("%s.%s is named in more than one of actorWrites, actorFieldsOfARun and the fields that bind no run", field.holder, field.field)
		case !bound && !noIssue && !ofARun:
			t.Errorf("the answers hold the Actor field %s.%s, which actorWrites names neither with its time and its issue nor as a field that binds no run, and the binding names from no run", field.holder, field.field)
		}
	}
	for field, reason := range actorFieldsOfNoIssue {
		if !wire[field] {
			t.Errorf("%s.%s binds no run (%s), and no answer holds it", field.holder, field.field, reason)
		}
	}
	for field, reason := range actorFieldsOfARun {
		if !wire[field] {
			t.Errorf("%s.%s is named from a run (%s), and no answer holds it", field.holder, field.field, reason)
		}
	}
	for _, entry := range actorWrites {
		name := entry.holder.String() + "." + entry.field
		if !wire[actorField{entry.holder, entry.field}] {
			t.Errorf("actorWrites names %s, which no answer holds", name)
		}
		if entry.issue.own == "" && len(entry.issue.enclosing) == 0 && !entry.issue.route {
			t.Errorf("actorWrites names no issue source for %s: its own field, a field of a struct that holds it, or the route", name)
		}
		if _, found := entry.holder.FieldByName(entry.at); !found {
			t.Errorf("%s names the time field %s, which %s does not declare", name, entry.at, entry.holder)
		}
		if entry.issue.own != "" && !pathResolves(entry.holder, entry.issue.own) {
			t.Errorf("%s names the issue %s of its own struct, which %s does not hold", name, entry.issue.own, entry.holder)
		}
		for _, enclosing := range entry.issue.enclosing {
			if !pathResolves(enclosing.holder, enclosing.path) {
				t.Errorf("%s names the issue %s of %s, which it does not hold", name, enclosing.path, enclosing.holder)
			}
			held := false
			for _, answer := range wireStructs(bodies) {
				if _, embeds := embeddedOf(reflect.New(answer).Elem(), enclosing.holder); embeds && wireTypeReaches(answer, entry.holder) {
					held = true
				}
			}
			if !held {
				t.Errorf("%s names %s as a struct that holds it, and no struct of an answer a route declares is or embeds %s and holds %s",
					name, enclosing.holder, enclosing.holder, entry.holder)
			}
		}
	}
}

// wireStructs is every struct type the answers the bodies declare reach, an Actor excepted.
func wireStructs(bodies []routeBodyEntry) []reflect.Type {
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
			t = t.Elem()
		}
		if t == actorType || seen[t] {
			return
		}
		switch t.Kind() {
		case reflect.Map:
			walk(t.Elem())
		case reflect.Struct:
			seen[t] = true
			for index := range t.NumField() {
				field := t.Field(index)
				if (field.IsExported() || field.Anonymous) && field.Tag.Get("json") != "-" {
					walk(field.Type)
				}
			}
		}
	}
	for _, body := range bodies {
		walk(body.BodyType)
	}
	return slices.Collect(maps.Keys(seen))
}

// pathResolves reports whether the dotted path names a string field of t, through the pointers and
// the named fields it runs through.
func pathResolves(t reflect.Type, path string) bool {
	for _, segment := range strings.Split(path, ".") {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct {
			return false
		}
		field, found := t.FieldByName(segment)
		if !found {
			return false
		}
		t = field.Type
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() == reflect.String
}

// typeActorPaths lists, for the type t answered at prefix, the pattern of every Actor field of
// actorWrites, with * for each array and each []Actor, and the field each pattern is of: the actors
// an answer of that type binds a run to, and, with /run after it, the members a past-time answer of
// that type leaves out.
func typeActorPaths(t reflect.Type, prefix string, onPath map[reflect.Type]bool, out map[string]actorField) {
	switch t.Kind() {
	case reflect.Pointer:
		typeActorPaths(t.Elem(), prefix, onPath, out)
	case reflect.Slice, reflect.Array:
		typeActorPaths(t.Elem(), prefix+"/*", onPath, out)
	case reflect.Struct:
		if onPath[t] || !mayHoldActorWrite(t) {
			return
		}
		onPath[t] = true
		defer delete(onPath, t)
		typeActorFields(t, prefix, onPath, out, map[string]bool{})
	}
}

func typeActorFields(t reflect.Type, prefix string, onPath map[reflect.Type]bool, out map[string]actorField, taken map[string]bool) {
	var embedded []reflect.Type
	for index := range t.NumField() {
		field := t.Field(index)
		if !field.IsExported() && !field.Anonymous {
			continue
		}
		name, tagged := jsonName(field)
		if name == "-" {
			continue
		}
		if field.Anonymous && !tagged && (field.Type.Kind() == reflect.Struct || field.Type.Kind() == reflect.Pointer && field.Type.Elem().Kind() == reflect.Struct) {
			held := field.Type
			if held.Kind() == reflect.Pointer {
				held = held.Elem()
			}
			embedded = append(embedded, held)
			continue
		}
		if !field.IsExported() || taken[name] {
			continue
		}
		taken[name] = true
		if _, bound := actorWriteByField[actorField{t, field.Name}]; bound {
			path := prefix + "/" + name
			if field.Type == actorSliceType {
				path += "/*"
			}
			out[path] = actorField{t, field.Name}
			continue
		}
		typeActorPaths(field.Type, prefix+"/"+name, onPath, out)
	}
	for _, held := range embedded {
		if mayHoldActorWrite(held) {
			typeActorFields(held, prefix, onPath, out, taken)
		}
	}
}

// Each route that answers as_of names, among the members it can leave out, the run of every
// Actor of a write on an issue its answer holds: a route whose answer holds one and whose
// asof.AbsentFields entry misses its pointer would leave the run unnamed at a cut. The page of
// threads an issue's lists serve at the present alone is no answer at a cut.
func TestEveryRunOfAnAnswerAtACutIsNamed(t *testing.T) {
	t.Parallel()
	reads := declaredReads()
	named := 0
	for _, entry := range walkRouteShapeBodies() {
		name := entry.Key.Method + " " + entry.Key.Route
		if read, ok := reads[name]; !ok || read.AsOf != asOfAnswers || entry.Key.Part != "Response" {
			continue
		}
		paths := map[string]actorField{}
		typeActorPaths(entry.BodyType, "", map[reflect.Type]bool{}, paths)
		for path := range paths {
			if !asof.Absent(name, path+"/run") {
				t.Errorf("%s leaves out %s at a cut, and asof.AbsentFields holds no such pointer for it", name, path+"/run")
			}
			named++
		}
	}
	if named == 0 {
		t.Fatal("no route of kind answers holds an Actor of a write, so the table is held to nothing")
	}
}

// issueFull files an issue of the rig's project as alice and answers it whole.
func (rig *runRig) issueFull(t *testing.T, title string) model.Issue {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": rig.project, "title": title}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("file issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response)
}

// Every Actor of a write on an issue binds by the same rule: an ask's author, its last reply's
// author, its resolution's actor, a comment's and a message's author and an event's actor, each
// a write of session S during its ended run R, read back with R.
func TestEachActorOfAWriteOnAnIssueBindsItsRun(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "EACHA")
	issue := rig.issue(t, "Every actor of a write")
	run := rig.runAroundNow(t, issue, sessionS, modelM)
	want := &wantRun{run, issue, modelM}
	options := []map[string]string{{"label": "Yes"}, {"label": "No"}}

	t.Run("an ask's author", func(t *testing.T) {
		rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way?", "options": options})
		asks := jsonDoc(t, rig.get(t, "/api/v1/issues/"+issue+"/asks"))
		requireRun(t, "the ask's author", jsonAt(t, asks, 0, "author"), want)
	})
	t.Run("an ask's last reply's author", func(t *testing.T) {
		asks := jsonDoc(t, rig.get(t, "/api/v1/issues/"+issue+"/asks"))
		ask := jsonAt(t, asks, 0, "id").(string)
		rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A reply on the ask.", "ask_id": ask})
		asks = jsonDoc(t, rig.get(t, "/api/v1/issues/"+issue+"/asks"))
		requireRun(t, "the ask's last reply's author", jsonAt(t, asks, 0, "last_reply", "author"), want)
	})
	t.Run("an ask's resolution's actor", func(t *testing.T) {
		resolved := jsonAt(t, jsonDoc(t, rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
			map[string]any{"question": "Is this needed?", "options": options})), "id").(string)
		rig.asOK(t, sessionS, http.MethodPost, "/api/v1/asks/"+resolved+"/resolve", map[string]any{"kind": "resolved", "reason": "It is not needed."})
		read := jsonDoc(t, rig.get(t, "/api/v1/asks/"+resolved))
		requireRun(t, "the ask's resolution's actor", jsonAt(t, read, "ask", "resolution", "actor"), want)
	})
	t.Run("a comment's author", func(t *testing.T) {
		rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment on the issue."})
		comments, _ := jsonDoc(t, rig.get(t, "/api/v1/issues/"+issue+"/comments")).([]any)
		found := false
		for index, comment := range comments {
			if jsonAt(t, comment, "author", "id") == sessionS && jsonAt(t, comment, "ask_id") == nil {
				found = true
				requireRun(t, fmt.Sprintf("comment %d's author", index), jsonAt(t, comment, "author"), want)
			}
		}
		if !found {
			t.Fatalf("the comment list holds no comment of %s: %v", sessionS, comments)
		}
	})
	t.Run("a message's author", func(t *testing.T) {
		rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "A message on the issue."})
		messages := jsonDoc(t, rig.get(t, "/api/v1/issues/"+issue+"/messages"))
		requireRun(t, "the message's author", jsonAt(t, messages, 0, "message", "author"), want)
	})
	t.Run("an event's actor", func(t *testing.T) {
		events, _ := jsonDoc(t, rig.get(t, "/api/v1/issues/"+issue+"/events")).([]any)
		seen := 0
		for index, event := range events {
			if jsonAt(t, event, "actor", "id") == sessionS {
				seen++
				requireRun(t, fmt.Sprintf("event %d (%v)'s actor", index, jsonAt(t, event, "type")), jsonAt(t, event, "actor"), want)
			}
		}
		if seen == 0 {
			t.Fatalf("the event feed holds no event of %s: %v", sessionS, events)
		}
	})
}

// A person's write, and a write a person's token makes naming a session, carry no run, though a run
// of a session of the same name holds the time: a run binds an agent session's own write alone.
func TestAPersonsWriteAndAPersonsTokenCarryNoRun(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "PERSON")
	issue := rig.issueFull(t, "A person writes")
	rig.runAroundNow(t, issue.Key, "alice", modelM)
	sessionRun := rig.runAroundNow(t, issue.Key, sessionS, modelM)

	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "A person's comment."}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("a person comments: status=%d body=%s", response.Code, response.Body.String())
	}
	comments := jsonDoc(t, rig.get(t, "/api/v1/issues/"+issue.Key+"/comments"))
	requireRun(t, "a person's comment's author", jsonAt(t, comments, 0, "author"), nil)
	requireRun(t, "the issue's creator, a person", jsonAt(t, jsonDoc(t, rig.get(t, "/api/v1/issues/"+issue.Key)), "created_by"), nil)

	// A review a person's token writes names the session on the person's act, and the person is its
	// actor: a user, so no run, though session S has a run that holds the time.
	token := mintPersonalToken(t, rig.handler, "alice", "binder", nil)
	reviewed := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews", map[string]any{
		"state": "approved", "actor": map[string]any{"kind": "session", "id": sessionS},
	}, token.Token)
	if reviewed.Code != http.StatusCreated {
		t.Fatalf("review through a person's token: status=%d body=%s", reviewed.Code, reviewed.Body.String())
	}
	review := jsonDoc(t, reviewed.Body.Bytes())
	if jsonAt(t, review, "actor", "kind") != "user" || jsonAt(t, review, "actor", "act", "session") != sessionS {
		t.Fatalf("the review's actor = %v, want alice acting for %s", jsonAt(t, review, "actor"), sessionS)
	}
	requireRun(t, "the review's actor", jsonAt(t, review, "actor"), nil)
	reviews := jsonDoc(t, rig.get(t, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews"))
	requireRun(t, "the listed review's actor", jsonAt(t, reviews, 0, "actor"), nil)

	// An approval request on a spec a person approved: the ask carries that approval, whose `by` is
	// the person and holds no run.
	rig.saveVersion(t, issue.Key, sessionS, "A version after the approval.")
	requested := rig.asOK(t, sessionS, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{})
	approved := jsonAt(t, jsonDoc(t, requested), "ask", "approval", "approved")
	if jsonAt(t, approved, "by", "id") != "alice" {
		t.Fatalf("the request carries the approval %v, want alice's", approved)
	}
	requireRun(t, "the approval the request carries", jsonAt(t, approved, "by"), nil)
	requireRun(t, "the request's ask's author, session S", jsonAt(t, jsonDoc(t, requested), "ask", "author"), &wantRun{sessionRun, issue.Key, modelM})
	requireRun(t, "the approval's requested_by, session S", jsonAt(t, jsonDoc(t, requested), "approval", "requested_by"), &wantRun{sessionRun, issue.Key, modelM})
}

// A write on no issue carries no run, even if its session has a run on an issue at that time.
func TestAWriteOnNoIssueCarriesNoRun(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		settle: time.Hour, envoyURL: newAsOfListener(t),
	})
	rig := &runRig{handler: handler, database: database, deps: deps, served: served, project: "NOISSU"}
	rig.createProject(t, rig.project)
	issue := rig.issue(t, "The session works here")
	rig.runAroundNow(t, issue, sessionS, modelM)

	uploaded := rig.asOK(t, sessionS, http.MethodPost, "/api/v1/projects/"+rig.project+"/artifacts", map[string]any{
		"name": "handbook.md", "content": "# Handbook\n\nWritten by a session.\n",
	})
	requireNoRunAnywhere(t, "a project document's upload", jsonDoc(t, uploaded))
	if jsonAt(t, jsonDoc(t, uploaded), "artifact", "created_by", "id") != sessionS {
		t.Fatalf("the project document's creator = %v, want %s", jsonAt(t, jsonDoc(t, uploaded), "artifact", "created_by"), sessionS)
	}
	requireRun(t, "the project document's version author", jsonAt(t, jsonDoc(t, uploaded), "version", "authors", 0), nil)
	requireNoRunAnywhere(t, "the project's documents", jsonDoc(t, rig.get(t, "/api/v1/projects/"+rig.project+"/artifacts")))

	group := rig.asOK(t, sessionS, http.MethodPost, "/api/v2/session-groups", map[string]any{
		"name": "Binder group", "sessions": []string{"session-grouped"},
	})
	requireNoRunAnywhere(t, "a session group", jsonDoc(t, group))
	if jsonAt(t, jsonDoc(t, group), "created_by", "id") != sessionS {
		t.Fatalf("the session group's creator = %v, want %s", jsonAt(t, jsonDoc(t, group), "created_by"), sessionS)
	}

	groupID := jsonAt(t, jsonDoc(t, group), "id").(string)
	updated := jsonDoc(t, rig.asOK(t, sessionS, http.MethodPatch, "/api/v2/session-groups/"+groupID, map[string]any{"name": "Renamed"}))
	if jsonAt(t, updated, "updated_by", "id") != sessionS {
		t.Fatalf("the session group's updater = %v, want %s", jsonAt(t, updated, "updated_by"), sessionS)
	}
	requireRun(t, "the session group's updater", jsonAt(t, updated, "updated_by"), nil)

	daemon := jsonDoc(t, rig.asOK(t, sessionS, http.MethodPut, "/api/v2/projects/"+rig.project+"/legion/daemon", map[string]any{
		"state_url": "https://legion.example.test",
	}))
	if jsonAt(t, daemon, "created_by", "id") != sessionS {
		t.Fatalf("the setting's creator = %v, want %s", jsonAt(t, daemon, "created_by"), sessionS)
	}
	requireRun(t, "the Legion setting's creator", jsonAt(t, daemon, "created_by"), nil)

	// Broadcasts require a person credential, even when a token names an acting session.
	broadcast := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/broadcasts", map[string]any{
		"body": "One message for the listener.", "delivery": "btw", "session_ids": []string{asOfListenerSession},
	}, "alice")
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("send broadcast: status=%d body=%s", broadcast.Code, broadcast.Body)
	}
	requireNoRunAnywhere(t, "the broadcast", jsonDoc(t, broadcast.Body.Bytes()))
}

// A body's actor can name a run: the server clears it, stores none and answers none it did not
// bind itself.
func TestARunInABodysActorIsNeitherStoredNorRead(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "BODYRUN")
	issue := rig.issue(t, "A body names a run")
	forged := map[string]any{"kind": "session", "id": sessionS, "run": map[string]any{"id": "forged-run", "issue": issue, "model": "forged-model"}}
	write := func(body string) (answerAuthor any, stored string) {
		t.Helper()
		posted := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body, "actor": forged})
		if posted.Code != http.StatusCreated {
			t.Fatalf("comment with a run in its actor: status=%d body=%s", posted.Code, posted.Body.String())
		}
		answer := jsonDoc(t, posted.Body.Bytes())
		if err := rig.database.Pool.QueryRow(context.Background(), `select author::text from comments where id = $1`, jsonAt(t, answer, "id").(string)).Scan(&stored); err != nil {
			t.Fatalf("read the stored author: %v", err)
		}
		return jsonAt(t, answer, "author"), stored
	}

	// No run holds the session's write yet: the answer carries none, and nothing was stored.
	author, stored := write("A comment whose actor names a run, before any run.")
	requireRun(t, "the write's own answer, with no run recorded", author, nil)
	if strings.Contains(stored, "run") {
		t.Errorf("the stored author %s holds a run", stored)
	}

	// With the run recorded, the answer names the run the server found, never the one the body named,
	// and the list binds the same run to each of the two comments.
	run := rig.runAroundNow(t, issue, sessionS, modelM)
	want := &wantRun{run, issue, modelM}
	author, stored = write("A comment whose actor names a run, during a run.")
	requireRun(t, "the write's own answer, with the run recorded", author, want)
	if strings.Contains(stored, "run") {
		t.Errorf("the stored author %s holds a run", stored)
	}
	comments := jsonDoc(t, rig.get(t, "/api/v1/issues/"+issue+"/comments"))
	for index := range 2 {
		requireRun(t, fmt.Sprintf("comment %d read back", index), jsonAt(t, comments, index, "author"), want)
	}
}

// No event payload carries a run: a payload is stored bytes, and a run is bound to an answer when
// it is read. The event feed binds each event's own actor, and leaves each payload as stored.
func TestNoEventPayloadCarriesARun(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "EVPAY")
	issue := rig.issue(t, "Events of a session")
	rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which?", "options": []map[string]string{{"label": "Yes"}}})
	rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment."})
	rig.runAroundNow(t, issue, sessionS, modelM)

	events, _ := jsonDoc(t, rig.get(t, "/api/v1/issues/"+issue+"/events")).([]any)
	bound := 0
	for _, event := range events {
		if jsonAt(t, event, "actor", "id") == sessionS {
			if _, held := jsonAt(t, event, "actor").(map[string]any)["run"]; held {
				bound++
			}
		}
		requireNoRunAnywhere(t, fmt.Sprintf("the payload of event %v", jsonAt(t, event, "type")), jsonAt(t, event, "payload"))
	}
	if bound == 0 {
		t.Errorf("no event's own actor carries a run, so the payloads above were held to nothing")
	}
	rows, err := rig.database.Pool.Query(context.Background(), `select payload::text from events where issue_key = $1`, issue)
	if err != nil {
		t.Fatalf("read the stored payloads: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a stored payload: %v", err)
		}
		if strings.Contains(payload, `"run":`) {
			t.Errorf("a stored payload holds a run: %s", payload)
		}
	}
}

// The event feed's ask.opened answers its own actor with the run, and its payload's author with
// the members and values the ask's stored author holds, and no run.
func TestAnEventBindsItsActorAndLeavesItsPayloadAsStored(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "EVSTORE")
	issue := rig.issue(t, "An ask event")
	created := rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which?", "options": []map[string]string{{"label": "Yes"}}})
	askID := jsonAt(t, jsonDoc(t, created), "id").(string)
	run := rig.runAroundNow(t, issue, sessionS, modelM)

	var stored []byte
	if err := rig.database.Pool.QueryRow(context.Background(), `select author from asks where id = $1`, askID).Scan(&stored); err != nil {
		t.Fatalf("read the stored author: %v", err)
	}
	events, _ := jsonDoc(t, rig.get(t, "/api/v1/issues/"+issue+"/events")).([]any)
	found := false
	for _, event := range events {
		if jsonAt(t, event, "type") != "ask.opened" {
			continue
		}
		found = true
		requireRun(t, "the event's actor", jsonAt(t, event, "actor"), &wantRun{run, issue, modelM})
		payloadAuthor := jsonAt(t, event, "payload", "author")
		requireRun(t, "the payload's author", payloadAuthor, nil)
		if !reflect.DeepEqual(payloadAuthor, jsonDoc(t, stored)) {
			t.Errorf("the payload's author is %v, want the stored author %s", payloadAuthor, stored)
		}
	}
	if !found {
		t.Fatalf("the event feed holds no ask.opened: %v", events)
	}
}

// A write read at a past time carries no run: step records keep no history. The answer names the
// run it leaves out in Dispatch-As-Of-Absent, and the same read at the present carries it.
func TestAWriteReadAtACutCarriesNoRun(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: newAsOfListener(t), testHooks: true})
	rig := &runRig{handler: handler, database: database, deps: deps, served: served, project: "ATCUT"}
	rig.createProject(t, rig.project)
	issue := rig.issue(t, "Written before a cut")
	rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment before the cut."})
	run := rig.runAroundNow(t, issue, sessionS, modelM)
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())

	target := "/api/v1/issues/" + issue + "/comments"
	requireRun(t, "the comment now", jsonAt(t, jsonDoc(t, rig.get(t, target)), 0, "author"), &wantRun{run, issue, modelM})
	response := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, target, cut), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the comments at the cut: status=%d body=%s", response.Code, response.Body.String())
	}
	requireNoRunAnywhere(t, "the comments at the cut", jsonDoc(t, response.Body.Bytes()))
	if absent := absentPointers(response.Header().Get("Dispatch-As-Of-Absent")); !slices.Contains(absent, "/*/author/run") {
		t.Errorf("the answer at the cut names %v absent, want /*/author/run among them", absent)
	}
}

// parseTime reads an RFC 3339 time out of an answer.
func parseTime(t testing.TB, value any) time.Time {
	t.Helper()
	text, _ := value.(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("read the time %v: %v", value, err)
	}
	return at.UTC()
}

// newTracedRunRig is a runRig on a server whose statements counter counts, for a request sent
// through countedRunRequest.
func newTracedRunRig(t *testing.T, project string, counter *roundTrips) *runRig {
	t.Helper()
	options, _ := tracedIssueReadOptions(t, counter)
	handler, database, deps, served := newRegisteredTestServer(t, options)
	rig := &runRig{handler: handler, database: database, deps: deps, served: served, project: project}
	rig.createProject(t, project)
	return rig
}

// Each actor of a retraction binds through the issue of its own write, also where one answer holds
// writes of two issues: session S1 recorded a result on child C against a check of parent P during
// its run R1 of C, and session S2, which holds C's claim, retracted it during its run R2 of P. The
// results read of P lists the result by the check's document and answers its actor with R1 and its
// retraction's actor with R2; a run of S2 on C binds neither.
func TestARetractionBindsTheRunOfTheCheckIssue(t *testing.T) {
	t.Parallel()
	const recorder, retractor = "session-binder-recorder", "session-binder-retractor"
	// fixture files child C under parent P, whose Verification document holds the check, records
	// the recorder's result on C, and, once seed has recorded the runs, the retractor's retraction
	// of it: the retract route's answer is bound where it is written.
	fixture := func(t *testing.T, project string, seed func(rig *runRig, parent, child string)) (rig *runRig, parent, child string, retraction []byte) {
		t.Helper()
		rig = newRunRig(t, project)
		parent = rig.issue(t, "The parent")
		uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md", twoChecks)
		created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": "The child", "parent": parent, "force": true}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("file the child: status=%d body=%s", created.Code, created.Body.String())
		}
		child = decodeBody[model.Issue](t, created).Key
		result := recordResultAsSession(t, rig.handler, child, recorder, resultBody("k1", "pass", headCommit, nil))
		if result.CheckIssueKey != parent || result.IssueKey != child {
			t.Fatalf("the result stands on %s against the check of %s, want the child's result against the parent's check", result.IssueKey, result.CheckIssueKey)
		}
		claimIssueFor(t, rig.database, child, retractor)
		seed(rig, parent, child)
		retracted := retractAsSession(t, rig.handler, result.ID, retractor, "The run was against the wrong commit.")
		if retracted.Code != http.StatusCreated {
			t.Fatalf("retract the result: status=%d body=%s", retracted.Code, retracted.Body.String())
		}
		return rig, parent, child, retracted.Body.Bytes()
	}
	listed := func(t *testing.T, rig *runRig, parent string) (result, retracted any) {
		t.Helper()
		read := jsonDoc(t, rig.get(t, "/api/v1/issues/"+parent+"/results"))
		return jsonAt(t, read, "checks", 0, "results", 0, "actor"), jsonAt(t, read, "checks", 0, "results", 0, "retracted", "actor")
	}

	t.Run("the result binds the run of its own issue and the retraction the run of the check's", func(t *testing.T) {
		t.Parallel()
		var recorderOnChild, retractorOnParent string
		rig, parent, child, retraction := fixture(t, "RETRA", func(rig *runRig, parent, child string) {
			recorderOnChild = rig.runAroundNow(t, child, recorder, "model-of-the-recorder")
			rig.runAroundNow(t, parent, recorder, "a-decoy-on-the-parent")
			retractorOnParent = rig.runAroundNow(t, parent, retractor, modelM)
			rig.runAroundNow(t, child, retractor, "a-decoy-on-the-child")
		})
		result, retracted := listed(t, rig, parent)
		requireRun(t, "the result's actor", result, &wantRun{recorderOnChild, child, "model-of-the-recorder"})
		requireRun(t, "the retraction's actor", retracted, &wantRun{retractorOnParent, parent, modelM})
		requireRun(t, "the retract route's answer", jsonAt(t, jsonDoc(t, retraction), "actor"), &wantRun{retractorOnParent, parent, modelM})
	})
	t.Run("a run of the retractor on the recording issue alone binds nothing", func(t *testing.T) {
		t.Parallel()
		rig, parent, _, retraction := fixture(t, "RETRC", func(rig *runRig, parent, child string) {
			rig.runAroundNow(t, child, retractor, modelM)
		})
		_, retracted := listed(t, rig, parent)
		requireRun(t, "the retraction's actor", retracted, nil)
		requireRun(t, "the retract route's answer", jsonAt(t, jsonDoc(t, retraction), "actor"), nil)
	})
}

// A request for approval a session S1 makes during its run R1 stays open: while it is, the
// document's read answers approval.requested_by with R1, bound at the time of the ask that opened
// the request, not at the time of the read. R1 is open until its end is recorded, and a later run
// of S1 that holds the read's time is not the request's.
func TestAnOpenApprovalRequestNamesTheRunOfItsRequester(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "OPENRQ")
	issue := rig.issueFull(t, "A spec awaiting approval")
	spec := issue.PrimaryArtifactID
	open := rig.startRun(t, issue.Key, databaseClock(t, rig.database).Add(-time.Minute))
	requested := jsonDoc(t, rig.asOK(t, sessionS, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{}))
	askAt := parseTime(t, jsonAt(t, requested, "ask", "created_at"))
	targets := []string{"/api/v1/artifacts/" + spec, "/api/v2/artifacts/" + spec}

	for _, target := range targets {
		approval := jsonAt(t, jsonDoc(t, rig.get(t, target)), "approval")
		if jsonAt(t, approval, "state") != "awaiting" {
			t.Fatalf("GET %s: the approval is %v, want a request that is open", target, approval)
		}
		requireRun(t, "GET "+target+" while the run is open", jsonAt(t, approval, "requested_by"), nil)
	}
	rig.endRun(t, issue.Key, open, sessionS, modelM, askAt)
	rig.run(t, issue.Key, sessionS, "a-later-model", askAt.Add(time.Microsecond), time.Now().UTC().Add(time.Hour))
	for _, target := range targets {
		approval := jsonAt(t, jsonDoc(t, rig.get(t, target)), "approval")
		requireRun(t, "GET "+target+" with the run ended", jsonAt(t, approval, "requested_by"), &wantRun{open, issue.Key, modelM})
	}
}

// A plan takes a session's review and no approval request: the review of session S2 during its
// run R2 approves the plan, and the plan's approval answers by with R2.
func TestASessionsPlanReviewNamesItsRun(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "PLANRV")
	issue := rig.issueFull(t, "A plan to review")
	plan := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nOne.\n")
	const reviewer = "session-binder-reviewer"
	reviewed := rig.as(t, reviewer, http.MethodPost, "/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews", map[string]any{"version": 1})
	if reviewed.Code != http.StatusCreated {
		t.Fatalf("record the plan review: status=%d body=%s", reviewed.Code, reviewed.Body.String())
	}
	requireRun(t, "the review's own answer, before any run holds it", jsonAt(t, jsonDoc(t, reviewed.Body.Bytes()), "actor"), nil)
	run := rig.runAroundNow(t, issue.Key, reviewer, modelM)
	want := &wantRun{run, issue.Key, modelM}

	for _, target := range []string{"/api/v1/artifacts/" + plan.Artifact.ID, "/api/v2/artifacts/" + plan.Artifact.ID} {
		approval := jsonAt(t, jsonDoc(t, rig.get(t, target)), "approval")
		if jsonAt(t, approval, "state") != "approved" {
			t.Fatalf("GET %s: the plan's approval is %v, want approved", target, approval)
		}
		requireRun(t, "GET "+target+" approval.by", jsonAt(t, approval, "by"), want)
	}
	reviews := jsonDoc(t, rig.get(t, "/api/v1/artifacts/"+plan.Artifact.ID+"/reviews"))
	requireRun(t, "the listed review's actor", jsonAt(t, reviews, 0, "actor"), want)
}

// A status change a later step refuses answers, in changed, the issues of the steps that
// committed, and an issue a session created during its run names that run in created_by: a refusal
// body binds its actors as an answer does.
func TestAPartialStatusChangeRefusalBindsTheRunOfEachChangedIssuesCreator(t *testing.T) {
	t.Parallel()
	rig := newStatusChangeRig(t, true)
	runs := &runRig{handler: rig.handler, database: rig.database, deps: rig.deps, served: rig.served, project: ruleProject}
	named := rig.file(t, "Parent closed with its children", "in_progress", "")
	created := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": ruleProject, "title": "First child, filed by a session", "parent": named, "force": true,
		"actor": map[string]any{"kind": "session", "id": sessionS},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("file the first child as a session: status=%d body=%s", created.Code, created.Body.String())
	}
	first := decodeBody[model.Issue](t, created).Key
	setIssueStatus(t, rig.handler, first, "todo")
	second := rig.file(t, "Second child", "todo", named)
	run := runs.runAroundNow(t, first, sessionS, modelM)

	rig.afterStep(t, func(ctx context.Context, step int) {
		if step != 0 {
			return
		}
		if filed := rig.send(t, createUnder(second, "Filed between two steps")); filed.Code != http.StatusCreated {
			t.Errorf("file an issue under %s between two steps: status=%d body=%s", second, filed.Code, filed.Body.String())
		}
	})
	response := rig.send(t, statusChangeOf(named, map[string]any{"status": "done", "include_children": true}))
	if response.Code != http.StatusConflict {
		t.Fatalf("the status change: status=%d body=%s, want the 409 a later step's refusal answers", response.Code, response.Body.String())
	}
	changed, _ := jsonAt(t, jsonDoc(t, response.Body.Bytes()), "changed").([]any)
	if len(changed) != 1 || jsonAt(t, changed[0], "issue", "key") != first {
		t.Fatalf("the refusal's changed is %v, want the one step that committed, %s", changed, first)
	}
	requireRun(t, "the changed issue's created_by", jsonAt(t, changed[0], "issue", "created_by"), &wantRun{run, first, modelM})
}

// A person's first ask on issue I1 draws a related-item check that suggests an ask of issue I2,
// which session S resolved during its run R2 of I2: the suggestion's resolution actor names R2,
// the run of I2 where the resolution was written, and not S's run of I1.
func TestASuggestedAsksResolverNamesItsOwnIssuesRun(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "SUGGR")
	const question = "Should the billing service public API use REST or GraphQL?"
	other := rig.issue(t, "Quarterly hangar roster")
	asked := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+other+"/asks", map[string]any{"question": question}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("open the ask on %s: status=%d body=%s", other, asked.Code, asked.Body.String())
	}
	askID := decodeBody[model.Ask](t, asked).ID
	rig.asOK(t, sessionS, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", map[string]any{"kind": "resolved", "reason": "REST."})
	runOfOther := rig.runAroundNow(t, other, sessionS, modelM)
	target := rig.issue(t, "Pick an API transport for the checkout service")
	rig.runAroundNow(t, target, sessionS, "model-of-the-target")

	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+target+"/asks", map[string]any{"question": question}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("open the first ask on %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	related, _ := jsonAt(t, jsonDoc(t, response.Body.Bytes()), "advice", "suggestions", "related").([]any)
	for _, item := range related {
		if jsonAt(t, item, "kind") == "ask" && jsonAt(t, item, "id") == askID {
			requireRun(t, "the suggested ask's resolution actor", jsonAt(t, item, "ask", "resolution", "actor"), &wantRun{runOfOther, other, modelM})
			return
		}
	}
	t.Fatalf("advice.suggestions.related = %v, want the resolved ask %s", related, askID)
}

// An issue PATCH answers created_by with the run of the session that created the issue, and the
// request reads the step records once, in the load after the change.
func TestAnIssuePatchReadsTheStepRecordsOnce(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	rig := newTracedRunRig(t, "PATCHR", counter)
	issue := jsonAt(t, jsonDoc(t, rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "PATCHR", "title": "A session made this",
	})), "key").(string)
	run := rig.runAroundNow(t, issue, sessionS, modelM)
	counter.takeBatched()

	response := countedRunRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"title": "A person changed this"})
	trips, batched := counter.takeBatched()
	if response.Code != http.StatusOK {
		t.Fatalf("PATCH %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	requireRun(t, "the answer's created_by", jsonAt(t, jsonDoc(t, response.Body.Bytes()), "created_by"), &wantRun{run, issue, modelM})
	if got := fragmentStatements(trips, batched); got != 1 {
		t.Errorf("the PATCH sent %d statements that read the step records, want the one load after the change: %v", got, issueReadStatementNames(append(trips, batched...)))
	}
	before, after := slices.Index(trips, issueRowBareStatement), slices.Index(trips, issueRowAnswerStatement)
	if before < 0 || after <= before {
		t.Errorf("the PATCH must read the issue before and after the change, with runs only in the after-image: %v",
			issueReadStatementNames(trips))
	}
}

// An answer reads the step records of every issue its actors' writes are on in one statement: an
// Inbox over asks of three issues, and an issue read holding a version, an ask and a comment of a
// session.
func TestOneAnswerReadsTheStepRecordsOnce(t *testing.T) {
	t.Parallel()
	t.Run("an Inbox answer over asks of three issues", func(t *testing.T) {
		t.Parallel()
		counter := &roundTrips{}
		rig := newTracedRunRig(t, "ONEIN", counter)
		runs := map[string]string{}
		for index := range 3 {
			issue := rig.issue(t, fmt.Sprintf("Issue %d", index+1))
			ask := jsonAt(t, jsonDoc(t, rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
				"question": fmt.Sprintf("Which way on issue %d?", index+1), "options": []map[string]string{{"label": "Yes"}},
			})), "id").(string)
			runs[ask] = rig.runAroundNow(t, issue, sessionS, modelM)
		}
		counter.takeBatched()
		response := countedGet(t, rig.handler, "/api/v1/inbox")
		trips, batched := counter.takeBatched()
		if response.Code != http.StatusOK {
			t.Fatalf("read the inbox: status=%d body=%s", response.Code, response.Body.String())
		}
		rows, _ := jsonDoc(t, response.Body.Bytes()).([]any)
		seen := 0
		for _, row := range rows {
			ask := jsonAt(t, row, "id").(string)
			if run, ours := runs[ask]; ours {
				seen++
				issue := jsonAt(t, row, "issue", "key").(string)
				requireRun(t, "the inbox row of "+ask, jsonAt(t, row, "author"), &wantRun{run, issue, modelM})
			}
		}
		if seen != 3 {
			t.Errorf("the inbox holds %d of the three asks: %s", seen, response.Body.String())
		}
		if got := fragmentStatements(trips, batched); got != 1 {
			t.Errorf("the inbox sent %d statements that read the step records, want one: %v", got, issueReadStatementNames(append(trips, batched...)))
		}
	})
	t.Run("an issue read holding a version, an ask and a comment", func(t *testing.T) {
		t.Parallel()
		counter := &roundTrips{}
		rig := newTracedRunRig(t, "ONEIS", counter)
		issue := rig.issue(t, "The issue read")
		rig.saveVersion(t, issue, sessionS, "A version by the session.")
		rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way?", "options": []map[string]string{{"label": "Yes"}}})
		rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment by the session."})
		mergedAt := databaseClock(t, rig.database)
		writePullRequestHeads(t, rig.database, pullRequestHead{
			repo: "acme/widgets", number: 17, state: "merged", url: "https://github.com/acme/widgets/pull/17",
			issue: issue, eventAt: &mergedAt, mergedAt: &mergedAt,
		})
		run := rig.runAroundNow(t, issue, sessionS, modelM)
		counter.takeBatched()

		response := countedGet(t, rig.handler, "/api/v1/issues/"+issue)
		trips, batched := counter.takeBatched()
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", issue, response.Code, response.Body.String())
		}
		read := jsonDoc(t, response.Body.Bytes())
		if status := jsonAt(t, read, "pull_request", "state"); status != "merged" {
			t.Fatalf("the issue's pull request state = %v, want merged", status)
		}
		want := &wantRun{run, issue, modelM}
		requireRun(t, "the open ask's author", jsonAt(t, read, "open_asks", 0, "author"), want)
		versions, _ := jsonAt(t, read, "artifacts", 0, "versions").([]any)
		bound := 0
		for _, version := range versions {
			if jsonAt(t, version, "authors", 0, "id") == sessionS {
				bound++
				requireRun(t, "a version's first author", jsonAt(t, version, "authors", 0), want)
			}
		}
		if bound == 0 {
			t.Errorf("no version of the first document is the session's: %v", versions)
		}
		if got := fragmentStatements(trips, batched); got != 1 {
			t.Errorf("the issue read sent %d statements that read the step records, want one: %v", got, issueReadStatementNames(append(trips, batched...)))
		}
	})
}

// splitRuns seeds two runs of session on issue that meet between two writes: the first holds
// the earlier write and ends midway between them, the second starts a microsecond later and holds
// the later write. It answers the ids of the first and the second.
func (rig *runRig) splitRuns(t *testing.T, issue, session string, first, second time.Time) (before, after string) {
	t.Helper()
	if !second.After(first) {
		t.Fatalf("the second write, at %s, is not after the first, at %s", second, first)
	}
	middle := first.Add(second.Sub(first) / 2).Truncate(time.Microsecond)
	before = rig.run(t, issue, session, "model-before", first.Add(-time.Hour), middle)
	after = rig.run(t, issue, session, "model-after", middle.Add(time.Microsecond), second.Add(time.Hour))
	return before, after
}

// commentOnIssue has the session write a comment on the issue and answers its id and its time.
func (rig *runRig) commentOnIssue(t *testing.T, issue, session, body string) (id string, at time.Time) {
	t.Helper()
	comment := jsonDoc(t, rig.asOK(t, session, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}))
	return jsonAt(t, comment, "id").(string), parseTime(t, jsonAt(t, comment, "created_at"))
}

// editComment has the session rewrite the comment's body and answers the time of the edit.
func (rig *runRig) editComment(t *testing.T, id, session, body string) time.Time {
	t.Helper()
	edited := jsonDoc(t, rig.asOK(t, session, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": body}))
	return parseTime(t, jsonAt(t, edited, "edited_at"))
}

// blockRef is the reference of the block of the comment whose text is text.
func (rig *runRig) blockRef(t *testing.T, id, text string) string {
	t.Helper()
	blocks, _ := jsonAt(t, jsonDoc(t, rig.get(t, "/api/v1/comments/"+id+"/blocks")), "blocks").([]any)
	for _, block := range blocks {
		if jsonAt(t, block, "text") == text {
			return jsonAt(t, block, "ref").(string)
		}
	}
	t.Fatalf("the comment %s has no block with the text %q: %v", id, text, blocks)
	return ""
}

// referenceNode is the node GET <prefix>/references?to=ref answers.
func (rig *runRig) referenceNode(t *testing.T, prefix, ref string) any {
	t.Helper()
	return jsonAt(t, jsonDoc(t, rig.get(t, prefix+"/references?"+url.Values{"to": {ref}}.Encode())), "node")
}

// A reference to a comment names the run of the write that made the comment, and a reference to
// a block a later edit added names the run of that edit: session S writes the comment during run
// A and adds a block to it during run B, in v1 and in v2.
func TestAReferenceNamesTheRunOfTheRevisionThatMadeItsBlock(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "REFRUN")
	issue := rig.issue(t, "A comment gains a block")
	id, createdAt := rig.commentOnIssue(t, issue, sessionS, "Alpha paragraph.\n")
	editedAt := rig.editComment(t, id, sessionS, "Alpha paragraph.\n\nBeta paragraph.\n")
	runA, runB := rig.splitRuns(t, issue, sessionS, createdAt, editedAt)
	comment := "dispatch://" + issue + "/comment/" + id
	added := rig.blockRef(t, id, "Beta paragraph.")
	first := rig.blockRef(t, id, "Alpha paragraph.")

	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		requireRun(t, prefix+" the comment's maker", jsonAt(t, rig.referenceNode(t, prefix, comment), "made_by", 0), &wantRun{runA, issue, "model-before"})
		requireRun(t, prefix+" the added block's maker", jsonAt(t, rig.referenceNode(t, prefix, added), "made_by", 0), &wantRun{runB, issue, "model-after"})
		requireRun(t, prefix+" the first block's maker", jsonAt(t, rig.referenceNode(t, prefix, first), "made_by", 0), &wantRun{runA, issue, "model-before"})
	}
}

// A block's maker and its changer bind their own runs: session S makes the block during run A and
// rewrites it during run B, and the references read of the block answers its node with made_by
// naming A and changed_by naming B, in v1 and in v2.
func TestABlocksMakerAndChangerBindTheirOwnRuns(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "BLKRUN")
	issue := rig.issue(t, "A block is rewritten")
	id, createdAt := rig.commentOnIssue(t, issue, sessionS, "Alpha paragraph.\n")
	ref := rig.blockRef(t, id, "Alpha paragraph.")
	editedAt := rig.editComment(t, id, sessionS, "Alpha paragraph, rewritten.\n")
	runA, runB := rig.splitRuns(t, issue, sessionS, createdAt, editedAt)

	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		node := rig.referenceNode(t, prefix, ref)
		if jsonAt(t, node, "text") != "Alpha paragraph, rewritten." {
			t.Fatalf("GET %s/references?to=%s: the node is %v, want the block as rewritten", prefix, ref, node)
		}
		requireRun(t, prefix+" the block's maker", jsonAt(t, node, "made_by", 0), &wantRun{runA, issue, "model-before"})
		requireRun(t, prefix+" the block's changer", jsonAt(t, node, "changed_by", 0), &wantRun{runB, issue, "model-after"})
	}
}

// A reference target names the run of its own node's issue: session S writes comment C1 on issue I1
// during run A and comment C2 on issue I2 during run B, the two windows overlapping, and a comment
// on a project document. One read names C1, C2, C2 again by its full id under a reference that
// names I1, and the project document's comment: A, B, B and no run, in v1 and in v2.
func TestAReferenceTargetBindsTheRunOfItsOwnNodesIssue(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "TGTRUN")
	first, second := rig.issue(t, "The first issue"), rig.issue(t, "The second issue")
	c1, _ := rig.commentOnIssue(t, first, sessionS, "A comment on the first issue.")
	c2, _ := rig.commentOnIssue(t, second, sessionS, "A comment on the second issue.")
	document := jsonDoc(t, rig.asOK(t, sessionS, http.MethodPost, "/api/v1/projects/"+rig.project+"/artifacts", map[string]any{
		"name": "handbook.md", "content": "# Handbook\n\nWritten by a session.\n",
	}))
	documentID, slug := jsonAt(t, document, "artifact", "id").(string), jsonAt(t, document, "artifact", "slug").(string)
	onDocument := jsonDoc(t, rig.asOK(t, sessionS, http.MethodPost, "/api/v1/artifacts/"+documentID+"/comments", map[string]any{"body": "A comment on the handbook."}))
	runA := rig.runAroundNow(t, first, sessionS, "model-a")
	runB := rig.runAroundNow(t, second, sessionS, "model-b")

	byFirst := "dispatch://" + first + "/comment/" + c1
	bySecond := "dispatch://" + second + "/comment/" + c2
	underFirst := "dispatch://" + first + "/comment/" + c2
	byDocument := "dispatch://" + rig.project + "/artifact/" + slug + "/comment/" + jsonAt(t, onDocument, "id").(string)
	want := map[string]*wantRun{
		byFirst:    {runA, first, "model-a"},
		bySecond:   {runB, second, "model-b"},
		underFirst: {runB, second, "model-b"},
		byDocument: nil,
	}
	query := url.Values{"ref": {byFirst, bySecond, underFirst, byDocument}}.Encode()
	for _, route := range []struct{ target, members string }{
		{"/api/v1/reference-targets?" + query, "targets"},
		{"/api/v2/reference-targets?" + query, "items"},
	} {
		targets, _ := jsonAt(t, jsonDoc(t, rig.get(t, route.target)), route.members).([]any)
		seen := 0
		for _, target := range targets {
			if wanted, listed := want[jsonAt(t, target, "ref").(string)]; listed {
				seen++
				requireRun(t, route.target[:strings.Index(route.target, "?")]+" "+jsonAt(t, target, "ref").(string), jsonAt(t, target, "author"), wanted)
			}
		}
		if seen != len(want) {
			t.Errorf("GET %s answers %d of the %d references: %v", route.target, seen, len(want), targets)
		}
	}
}

// A search hit names the run of the post it found: an ask and a comment of session S, written
// during runs A and B, each hit's author naming its own run.
func TestASearchHitNamesTheRunOfThePostItFound(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "SRCHRUN")
	issue := rig.issue(t, "Orrery restoration")
	ask := jsonDoc(t, rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Which orrery gear metal?", "options": []map[string]string{{"label": "Brass"}, {"label": "Copper"}},
	}))
	askID, askAt := jsonAt(t, ask, "id").(string), parseTime(t, jsonAt(t, ask, "created_at"))
	commentID, commentAt := rig.commentOnIssue(t, issue, sessionS, "The orrery needs oiling.")
	runA, runB := rig.splitRuns(t, issue, sessionS, askAt, commentAt)
	want := map[string]*wantRun{
		"ask/" + askID:         {runA, issue, "model-before"},
		"comment/" + commentID: {runB, issue, "model-after"},
	}
	for _, route := range []struct{ target, members string }{
		{"/api/v1/search?q=orrery&limit=50", "results"},
		{"/api/v2/search-results?q=orrery&limit=50", "items"},
	} {
		hits, _ := jsonAt(t, jsonDoc(t, rig.get(t, route.target)), route.members).([]any)
		seen := 0
		for _, hit := range hits {
			key := fmt.Sprintf("%v/%v", jsonAt(t, hit, "kind"), jsonAt(t, hit, "id"))
			if wanted, listed := want[key]; listed {
				seen++
				requireRun(t, "GET "+route.target+" "+key, jsonAt(t, hit, "author"), wanted)
			}
		}
		if seen != len(want) {
			t.Errorf("GET %s finds %d of the two posts: %v", route.target, seen, hits)
		}
	}
}

// readUnder reads target as alice through handler, under the validator etag where it is not "".
func readUnder(t *testing.T, handler http.Handler, target, etag string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// sessionActorsAt adds to found, by its RFC 6901 pointer under pointer, every actor in doc of the
// agent session session, or of any session where session is "". An event's payload is left out: it
// is stored bytes, and carries no run.
func sessionActorsAt(doc any, pointer, session string, found map[string]any) {
	switch doc := doc.(type) {
	case map[string]any:
		if doc["kind"] == "session" && (session == "" || doc["id"] == session) {
			found[pointer] = doc
			return
		}
		for key, value := range doc {
			if key != "payload" {
				sessionActorsAt(value, pointer+"/"+key, session, found)
			}
		}
	case []any:
		for index, value := range doc {
			sessionActorsAt(value, pointer+"/"+strconv.Itoa(index), session, found)
		}
	}
}

// An answer the server keeps, or gives under an ETag, shows a run that ended after it was first
// read. A run's end record appends no event and moves no counter, so each such route reads the
// step records its answer binds from before it makes its validator, and folds them into it. Each
// row reads its answer while S's run is open (so S's actors carry no run), keeps its ETag, records
// the run's end, and reads again under that ETag, from the server that kept the answer and from a
// fresh server on the same database: each answers 200 under a new ETag, every actor of S carrying
// the run of the issue its write is on. A project document's comment list binds no run, before
// the end or after it, and its validator does not move.
func TestAnETagAnswerChangesWhenARunEnds(t *testing.T) {
	t.Parallel()
	rig := newRunRig(t, "ETAGRUN")
	fresh, _, _ := newTestServer(t, testServerOptions{store: rig.database, settle: time.Hour})
	start := time.Now().UTC().Add(-time.Hour)
	// file files an issue as alice past the duplicate check, since every row files two of one title.
	file := func(t *testing.T, title string) string {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": rig.project, "title": title, "force": true}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("file issue %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response).Key
	}

	comment := func(t *testing.T, issue, body string) string {
		t.Helper()
		id, _ := rig.commentOnIssue(t, issue, sessionS, body)
		return id
	}
	// targetsOf is the reference-targets read of route naming the comment S wrote on other.
	targetsOf := func(t *testing.T, route, other string) string {
		t.Helper()
		id := comment(t, other, "A comment a reference names.")
		return route + "?" + url.Values{"ref": {"dispatch://" + other + "/comment/" + id}}.Encode()
	}
	// documentComments has S write a project document and a comment on it, and answers the comment
	// list of route for that document.
	documentComments := func(t *testing.T, route, name string) string {
		t.Helper()
		document := jsonDoc(t, rig.asOK(t, sessionS, http.MethodPost, "/api/v1/projects/"+rig.project+"/artifacts", map[string]any{
			"name": name, "content": "# Handbook\n\nWritten by a session.\n",
		}))
		id := jsonAt(t, document, "artifact", "id").(string)
		rig.asOK(t, sessionS, http.MethodPost, "/api/v1/artifacts/"+id+"/comments", map[string]any{"body": "A remark on the handbook."})
		return route + id + "/comments"
	}
	// Each row writes what its read shows and answers the read's target and the issue whose run S's
	// actors in it carry, "" where none binds one.
	rows := []struct {
		name string
		seed func(t *testing.T, issue, other string) (target, runIssue string)
	}{
		{"GET /api/v1/issues/{key}/comments", func(t *testing.T, issue, _ string) (string, string) {
			comment(t, issue, "A comment of the session.")
			return "/api/v1/issues/" + issue + "/comments", issue
		}},
		{"GET /api/v1/issues/{key}/comments?order=activity", func(t *testing.T, issue, _ string) (string, string) {
			comment(t, issue, "A thread of the session.")
			return "/api/v1/issues/" + issue + "/comments?order=activity", issue
		}},
		{"GET /api/v2/issues/{key}/comments", func(t *testing.T, issue, _ string) (string, string) {
			comment(t, issue, "A comment of the session.")
			return "/api/v2/issues/" + issue + "/comments", issue
		}},
		{"GET /api/v1/issues/{key}/events", func(t *testing.T, issue, _ string) (string, string) {
			comment(t, issue, "A comment whose event the feed shows.")
			return "/api/v1/issues/" + issue + "/events", issue
		}},
		{"GET /api/v2/issues/{key}/events", func(t *testing.T, issue, _ string) (string, string) {
			comment(t, issue, "A comment whose event the feed shows.")
			return "/api/v2/issues/" + issue + "/events", issue
		}},
		{"GET /api/v1/issues/{key}/references", func(t *testing.T, issue, other string) (string, string) {
			comment(t, other, "It cites dispatch://"+issue+" here.")
			return "/api/v1/issues/" + issue + "/references", other
		}},
		{"GET /api/v2/issues/{key}/references", func(t *testing.T, issue, other string) (string, string) {
			comment(t, other, "It cites dispatch://"+issue+" here.")
			return "/api/v2/issues/" + issue + "/references?relation=linked_from", other
		}},
		{"GET /api/v1/reference-targets", func(t *testing.T, _, other string) (string, string) {
			return targetsOf(t, "/api/v1/reference-targets", other), other
		}},
		{"GET /api/v2/reference-targets", func(t *testing.T, _, other string) (string, string) {
			return targetsOf(t, "/api/v2/reference-targets", other), other
		}},
		{"GET /api/v1/artifacts/{id}/comments", func(t *testing.T, _, _ string) (string, string) {
			return documentComments(t, "/api/v1/artifacts/", "handbook-v1.md"), ""
		}},
		{"GET /api/v2/artifacts/{id}/comments", func(t *testing.T, _, _ string) (string, string) {
			return documentComments(t, "/api/v2/artifacts/", "handbook-v2.md"), ""
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			issue, other := file(t, "The issue read"), file(t, "Another issue")
			runs := map[string]string{issue: rig.startRun(t, issue, start), other: rig.startRun(t, other, start)}
			target, runIssue := row.seed(t, issue, other)

			first := readUnder(t, rig.handler, target, "")
			etag := first.Header().Get("ETag")
			if first.Code != http.StatusOK || etag == "" {
				t.Fatalf("the first read of %s: status=%d ETag=%q body=%s, want 200 under an ETag", target, first.Code, etag, first.Body.String())
			}
			before := map[string]any{}
			sessionActorsAt(jsonDoc(t, first.Body.Bytes()), "", sessionS, before)
			if len(before) == 0 {
				t.Fatalf("the first read of %s holds no actor of %s, so the row holds nothing: %s", target, sessionS, first.Body.String())
			}
			for pointer, actor := range before {
				requireRun(t, "while the run is open, "+pointer, actor, nil)
			}

			end := time.Now().UTC().Add(time.Hour)
			for key, id := range runs {
				rig.endRun(t, key, id, sessionS, modelM, end)
			}
			for _, server := range []struct {
				name    string
				handler http.Handler
			}{{"the server that kept the answer", rig.handler}, {"a fresh server", fresh}} {
				again := readUnder(t, server.handler, target, etag)
				if runIssue == "" {
					if again.Code != http.StatusNotModified {
						t.Errorf("%s, under the ETag read before the run's end: status=%d body=%s, want 304: no run binds an actor of a project document",
							server.name, again.Code, again.Body.String())
					}
					whole := readUnder(t, server.handler, target, "")
					requireNoRunAnywhere(t, server.name+" after the run's end", jsonDoc(t, whole.Body.Bytes()))
					continue
				}
				if again.Code != http.StatusOK || again.Header().Get("ETag") == etag {
					t.Errorf("%s, under the ETag read before the run's end: status=%d ETag=%q (was %q), want 200 under a new ETag",
						server.name, again.Code, again.Header().Get("ETag"), etag)
					continue
				}
				after := map[string]any{}
				sessionActorsAt(jsonDoc(t, again.Body.Bytes()), "", sessionS, after)
				if len(after) != len(before) {
					t.Errorf("%s answers %d actors of %s, want the %d the first read held", server.name, len(after), sessionS, len(before))
				}
				for pointer, actor := range after {
					requireRun(t, server.name+", after the run's end, "+pointer, actor, &wantRun{runs[runIssue], runIssue, modelM})
				}
			}
		})
	}
}

// A socket that resumes the events view is replayed the events it missed with their runs: session
// S opens an ask during its open run, the run's end is recorded, and a page that resumes from an
// id before the ask's event is replayed ask.opened with its top-level actor carrying the run's id
// and model, and its payload's author as the ask stores it, with no run.
func TestALiveResumeReplaysEventsWithTheirRuns(t *testing.T) {
	t.Parallel()
	socket := newLiveSocketRig(t, testServerOptions{}, nil)
	rig := &runRig{handler: socket.handler, database: socket.database, served: socket.served, project: "LIVERUN"}
	rig.createProject(t, rig.project)
	issue := rig.issue(t, "An issue a session asks on")
	now := time.Now().UTC()
	run := rig.startRun(t, issue, now.Add(-time.Hour))
	since := eventHead(t, rig.database)
	created := rig.asOK(t, sessionS, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Which way?", "options": []map[string]string{{"label": "Yes"}},
	})
	askID := jsonAt(t, jsonDoc(t, created), "id").(string)
	rig.endRun(t, issue, run, sessionS, modelM, now.Add(time.Hour))
	var stored []byte
	if err := rig.database.Pool.QueryRow(context.Background(), `select author from asks where id = $1`, askID).Scan(&stored); err != nil {
		t.Fatalf("read the stored author: %v", err)
	}

	// The resume replays (since, published], published the relay's cursor when the subscription
	// begins, which a relay that starts then takes at the log's head: so every event above is the
	// replay's, read from the log, and none reaches the page live, as the relay encoded it.
	head := eventHead(t, rig.database)
	relay := socket.served.eventRelay
	testwait.Until(t, fmt.Sprintf("the event stream relay idle or published through event %d", head), func() (bool, bool) {
		relay.mu.Lock()
		running := relay.generation != nil
		relay.mu.Unlock()
		return true, !running || relayPublished(relay) >= head
	})
	client := socket.dial(t, withBearer("agent-token"))
	if start := subscribeEventsStart(t, client, "events", &since); start != liveEventsStart("events", since, true) {
		t.Fatalf("events_start = %+v, want the replay from %d, complete", start, since)
	}
	frame, _ := eventOfType(t, client, "events", "ask.opened")
	event := jsonDoc(t, frame.Event)
	requireRun(t, "the replayed event's actor", jsonAt(t, event, "actor"), &wantRun{run, issue, modelM})
	payloadAuthor := jsonAt(t, event, "payload", "author")
	requireRun(t, "the replayed event's payload's author", payloadAuthor, nil)
	if !reflect.DeepEqual(payloadAuthor, jsonDoc(t, stored)) {
		t.Errorf("the replayed payload's author is %v, want the stored author %s", payloadAuthor, stored)
	}
}

// Each delivery view's snapshot is its own GET route's body at the same resolved window, bound as
// that route binds it. After a run's end, the snapshot of every view kind is compared with its
// route's answer (requireSameBody, which leaves out the computed_at each compute stamps), and every
// actor of an agent session in either body is compared exactly, its run included. The kinds are a
// literal list, which fails on a kind deliveryLiveKinds holds and it does not, or the reverse.
func TestEveryLiveViewSnapshotIsItsRoutesBody(t *testing.T) {
	t.Parallel()
	rig := newStillHubRig(t, nil)
	seedHubSettings(t, rig.database)
	fixed := time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC)
	upsertPR(t, rig.database, hubPR(1, fixed))
	upsertDeploy(t, rig.database, 100, fixed.Add(time.Hour), fixed.Add(2*time.Hour))
	seedLegionProjects(t, rig.handler, "INFRA")
	writes := &runRig{handler: rig.handler, database: rig.database, deps: rig.deps, project: "INFRA"}
	// The board's daemon setting and a session group are writes of session S, so each body that
	// shows one holds a session's actor.
	writes.asOK(t, sessionS, http.MethodPut, "/api/v1/projects/INFRA/legion/daemon", map[string]any{"state_url": "http://legion-infra.internal:13370"})
	seedLegionBoard(t, rig.database, "INFRA", rig.clock.Now())
	writes.asOK(t, sessionS, http.MethodPost, "/api/v2/session-groups", map[string]any{"name": "A group", "sessions": []string{"session-grouped"}})
	// A run of S on the issue one view shows the Legion state of, ended before any view is read.
	writes.runAroundNow(t, "INFRA-4", sessionS, modelM)

	from, to := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 8, 0, 0, 0, 0, time.UTC)
	at := fixed.Add(30 * time.Hour)
	rows := []struct {
		kind  string
		view  DeliveryLiveView
		query string
	}{
		{deliveryLiveTimeline, timelineRange(from, to, ""), ""},
		{deliveryLiveMeasures, measuresRange(from, to, ""), ""},
		{deliveryLivePipeline, livePipelineView(&at), "at=" + at.Format(time.RFC3339Nano)},
		{legionBoardView, legionView("INFRA"), ""},
		{legionIssueView, legionIssueSubscription("INFRA-4"), ""},
	}
	listed := map[string]bool{}
	for _, row := range rows {
		listed[row.kind] = true
		if _, served := deliveryLiveKinds[row.kind]; !served {
			t.Errorf("the list names the view kind %s, which deliveryLiveKinds does not hold", row.kind)
		}
	}
	for kind := range deliveryLiveKinds {
		if !listed[kind] {
			t.Errorf("deliveryLiveKinds holds the view kind %s, which the list does not name", kind)
		}
	}
	for _, row := range rows {
		t.Run(row.kind, func(t *testing.T) {
			conn := newFakeLiveConn()
			rig.hub.Subscribe(conn, subscribeFrame(row.kind, row.view))
			snapshot := conn.snapshot(t, row.kind)
			route := getBody(t, rig.handler, windowTarget(t, row.kind, snapshot.Body, row.query))
			requireSameBody(t, row.kind, snapshot.Body, route)
			live, got := map[string]any{}, map[string]any{}
			sessionActorsAt(jsonDoc(t, snapshot.Body), "", "", live)
			sessionActorsAt(jsonDoc(t, route), "", "", got)
			if !reflect.DeepEqual(live, got) {
				t.Errorf("the snapshot's session actors %v, the GET route's %v: want the same actors, each with the same run", live, got)
			}
			t.Logf("%s: %d actors of a session in the body", row.kind, len(got))
		})
	}
}

// The inventory of every answer that holds an Actor.
//
// runR and noRun are what a row expects of the actors of session S in its answer: run R, the one
// run of the seeded issue whose window holds every write of S in the test, or no run, for a write
// on no issue.
const (
	runR  = "run"
	noRun = "none"
)

// answerRow is one (method, route, status, part, type) row the guarded walk of every route's bodies
// finds with an Actor in it, as routeBodyKey.String() spells it, with the expectation of the
// actors of session S in it.
type answerRow struct{ key, want string }

// actorRows is the literal list of those rows: writes, Also answers, declared refusals and advice
// included. The test fails on a row the walk finds and the list does not, and on the reverse, so a
// route that gains an answer with an Actor names it here, with the issue its write is on: "run"
// for a write on the seeded issue, "none" for a write on no issue (a project's document, a
// broadcast, a session group, a project's Legion settings, a priority, a deploy).
var actorRows = []answerRow{
	{"DELETE /api/v1/comments/{id} 200 Response model.Comment", runR},
	{"DELETE /api/v1/issues/{key}/claim 200 Response api.claimAnswer", runR},
	{"DELETE /api/v1/issues/{key}/claim 409 Refusals.Body api.issueClaimedError", runR},
	{"DELETE /api/v1/messages/{id} 200 Response model.Message", runR},
	{"DELETE /api/v2/comments/{id} 200 Response model.Comment", runR},
	{"DELETE /api/v2/issues/{key}/claim 200 Response api.claimAnswer", runR},
	{"DELETE /api/v2/issues/{key}/claim 409 Refusals.Body api.issueClaimedError", runR},
	{"DELETE /api/v2/messages/{id} 200 Response model.Message", runR},
	{"GET /api/v1/agents/{session_id}/answers 200 Response model.SessionAnswersResponse", runR},
	{"GET /api/v1/agents/{session_id}/artifacts 200 Response []api.artifactRead", noRun},
	{"GET /api/v1/agents/{session_id}/artifacts/{slug} 200 Response api.artifactRead", noRun},
	{"GET /api/v1/agents/{session_id}/messages 200 Response []api.messageRead", noRun},
	{"GET /api/v1/artifacts/{id} 200 Response api.artifactRead", runR},
	{"GET /api/v1/artifacts/{id}/asks 200 Response []api.shapedAsk", noRun},
	{"GET /api/v1/artifacts/{id}/comments 200 Response []api.shapedComment", noRun},
	{"GET /api/v1/artifacts/{id}/events 200 Response []model.Event", noRun},
	{"GET /api/v1/artifacts/{id}/references 200 Response model.ArtifactReferences", runR},
	{"GET /api/v1/artifacts/{id}/reviews 200 Response []api.artifactReviewRead", runR},
	{"GET /api/v1/artifacts/{id}/versions/{number} 200 Response api.artifactVersionText", runR},
	{"GET /api/v1/asks/open 200 Response api.openAsksResponse", runR},
	{"GET /api/v1/asks/{id} 200 Response api.askRead", runR},
	{"GET /api/v1/block-links 200 Response model.BlockLinks", runR},
	{"GET /api/v1/broadcasts 200 Response []api.broadcastSummary", noRun},
	{"GET /api/v1/broadcasts/{id} 200 Response api.broadcastRead", noRun},
	{"GET /api/v1/comments/{id} 200 Response api.commentRead", runR},
	{"GET /api/v1/comments/{id}/blocks 200 Response model.ItemBlocks", runR},
	{"GET /api/v1/comments/{id}/history 200 Response api.postHistoryRead", runR},
	{"GET /api/v1/delivery/timeline 200 Response api.deliveryTimelineWithMeasures", noRun},
	{"GET /api/v1/deploys 200 Response api.deploysResponse", noRun},
	{"GET /api/v1/events/log 200 Response []model.Event", runR},
	{"GET /api/v1/handoffs/{id} 200 Response api.handoffRead", runR},
	{"GET /api/v1/inbox 200 Response []api.inboxAsk", runR},
	{"GET /api/v1/issues 200 Also.Body model.IssueSummaryPage", runR},
	{"GET /api/v1/issues 200 Response []model.IssueSummary", runR},
	{"GET /api/v1/issues/{key} 200 Response api.issueDetail", runR},
	{"GET /api/v1/issues/{key}/artifacts 200 Response []api.artifactRead", runR},
	{"GET /api/v1/issues/{key}/artifacts/{slug} 200 Response api.artifactRead", runR},
	{"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number} 200 Response api.artifactVersionText", runR},
	{"GET /api/v1/issues/{key}/asks 200 Also.Body api.askThreadPage", runR},
	{"GET /api/v1/issues/{key}/asks 200 Response []api.issueAskRow", runR},
	{"GET /api/v1/issues/{key}/comments 200 Also.Body api.commentThreadPage", runR},
	{"GET /api/v1/issues/{key}/comments 200 Response []api.shapedComment", runR},
	{"GET /api/v1/issues/{key}/decisions 200 Response api.issueDecisions", runR},
	{"GET /api/v1/issues/{key}/events 200 Response []model.Event", runR},
	{"GET /api/v1/issues/{key}/handoffs 200 Response []model.HandoffSummary", runR},
	{"GET /api/v1/issues/{key}/handoffs/{phase}/latest 200 Response api.handoffRead", runR},
	{"GET /api/v1/issues/{key}/messages 200 Also.Body api.messageThreadPage", runR},
	{"GET /api/v1/issues/{key}/messages 200 Response []api.messageRead", runR},
	{"GET /api/v1/issues/{key}/messages/{id} 200 Response api.messageRead", runR},
	{"GET /api/v1/issues/{key}/references 200 Response api.issueReferencesRead", runR},
	{"GET /api/v1/issues/{key}/results 200 Response api.issueCheckResults", runR},
	{"GET /api/v1/me/answers 200 Response model.MyAnswersResponse", runR},
	{"GET /api/v1/me/replies 200 Response model.MyRepliesResponse", runR},
	{"GET /api/v1/messages/{id} 200 Response api.messageRead", runR},
	{"GET /api/v1/messages/{id}/blocks 200 Response model.ItemBlocks", runR},
	{"GET /api/v1/messages/{id}/history 200 Response api.postHistoryRead", runR},
	{"GET /api/v1/people/{login}/nodes 200 Response api.personNodes", noRun},
	{"GET /api/v1/priorities 200 Response model.Priorities", runR},
	{"GET /api/v1/priorities/{id}/history 200 Response []model.PriorityAct", runR},
	{"GET /api/v1/projects/{key}/architecture-source 200 Response model.ArchitectureSource", noRun},
	{"GET /api/v1/projects/{key}/architecture-sources 200 Response []model.ArchitectureSource", noRun},
	{"GET /api/v1/projects/{key}/artifacts 200 Response []api.artifactRead", noRun},
	{"GET /api/v1/projects/{key}/artifacts/{slug} 200 Response api.artifactRead", noRun},
	{"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number} 200 Response api.artifactVersionText", noRun},
	{"GET /api/v1/projects/{key}/legion/daemon 200 Response legion.Settings", noRun},
	{"GET /api/v1/projects/{key}/related 200 Response model.Suggestions", runR},
	{"GET /api/v1/projects/{key}/spec-sources 200 Response []model.SpecSource", noRun},
	{"GET /api/v1/reference-targets 200 Response model.ReferenceTargets", runR},
	{"GET /api/v1/references 200 Response api.graphReferencesRead", runR},
	{"GET /api/v1/search 200 Response model.SearchResponse", runR},
	{"GET /api/v1/search/results 200 Response model.SearchResponse", runR},
	{"GET /api/v1/settings/architecture-sources 200 Response []model.ArchitectureSource", noRun},
	{"GET /api/v1/settings/delivery 200 Response delivery.DeliverySettings", noRun},
	{"GET /api/v2/agents/{session_id}/answers 200 Response api.sessionAnswersV2", runR},
	{"GET /api/v2/agents/{session_id}/artifacts 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.artifactV2]", noRun},
	{"GET /api/v2/agents/{session_id}/messages 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.agentMessageV2]", noRun},
	{"GET /api/v2/artifacts/{id} 200 Response api.artifactV2", runR},
	{"GET /api/v2/artifacts/{id}/asks 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.askV2]", noRun},
	{"GET /api/v2/artifacts/{id}/comments 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.shapedComment]", noRun},
	{"GET /api/v2/artifacts/{id}/events 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/model.Event]", noRun},
	{"GET /api/v2/artifacts/{id}/references 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.artifactReferenceV2]", runR},
	{"GET /api/v2/artifacts/{id}/reviews 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.artifactReviewRead]", runR},
	{"GET /api/v2/artifacts/{id}/versions 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/model.Version]", runR},
	{"GET /api/v2/artifacts/{id}/versions/{number} 200 Response api.artifactVersionText", runR},
	{"GET /api/v2/asks 200 Response api.askListV2", runR},
	{"GET /api/v2/asks/{id} 200 Response api.askV2", runR},
	{"GET /api/v2/block-links 200 Response api.blockLinksV2", runR},
	{"GET /api/v2/broadcasts 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.broadcastSummary]", noRun},
	{"GET /api/v2/broadcasts/{id} 200 Response api.broadcastRead", noRun},
	{"GET /api/v2/comments/{id} 200 Response api.commentReadV2", runR},
	{"GET /api/v2/comments/{id}/corrections 200 Response api.postCorrectionsV2", runR},
	{"GET /api/v2/delivery/timeline 200 Response api.deliveryTimelineWithMeasures", noRun},
	{"GET /api/v2/deploys 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/model.Deploy]", noRun},
	{"GET /api/v2/events 200 Response api.logPage[github.com/sjawhar/envoy/internal/dispatch/model.Event]", runR},
	{"GET /api/v2/handoffs/{id} 200 Response api.handoffRead", runR},
	{"GET /api/v2/issues 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/model.IssueSummary]", runR},
	{"GET /api/v2/issues/{key} 200 Response api.issueReadV2", runR},
	{"GET /api/v2/issues/{key}/artifacts 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.artifactV2]", runR},
	{"GET /api/v2/issues/{key}/asks 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.askV2]", runR},
	{"GET /api/v2/issues/{key}/checks 200 Response api.issueChecksV2", runR},
	{"GET /api/v2/issues/{key}/comments 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.shapedComment]", runR},
	{"GET /api/v2/issues/{key}/decisions 200 Response api.issueDecisionsV2", runR},
	{"GET /api/v2/issues/{key}/events 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/model.Event]", runR},
	{"GET /api/v2/issues/{key}/handoffs 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.handoffV2]", runR},
	{"GET /api/v2/issues/{key}/messages 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.messageThreadV2]", runR},
	{"GET /api/v2/issues/{key}/references 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.referenceRowV2]", runR},
	{"GET /api/v2/me/answers 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/model.MyAnswerRow]", runR},
	{"GET /api/v2/me/threads 200 Response api.myThreadsV2", runR},
	{"GET /api/v2/messages/{id} 200 Response api.messageReadV2", runR},
	{"GET /api/v2/messages/{id}/corrections 200 Response api.postCorrectionsV2", runR},
	{"GET /api/v2/nodes 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.personNode]", noRun},
	{"GET /api/v2/priorities 200 Response api.prioritiesV2", runR},
	{"GET /api/v2/priorities/{id}/acts 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/model.PriorityAct]", runR},
	{"GET /api/v2/projects/{key}/architecture-sources 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/model.ArchitectureSource]", noRun},
	{"GET /api/v2/projects/{key}/artifacts 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/api.artifactV2]", noRun},
	{"GET /api/v2/projects/{key}/issues 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/model.IssueSummary]", runR},
	{"GET /api/v2/projects/{key}/legion/daemon 200 Response legion.Settings", noRun},
	{"GET /api/v2/reference-targets 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/model.ReferenceTarget]", runR},
	{"GET /api/v2/references 200 Response api.referencesV2", runR},
	{"GET /api/v2/search-results 200 Response api.searchResultsV2", runR},
	{"GET /api/v2/settings/delivery 200 Response delivery.DeliverySettings", noRun},
	{"PATCH /api/v1/artifacts/{id} 200 Response model.Artifact", runR},
	{"PATCH /api/v1/asks/{id} 200 Response api.shapedAsk", runR},
	{"PATCH /api/v1/comments/{id} 200 Response api.shapedComment", runR},
	{"PATCH /api/v1/delivery/session-groups/{id} 200 Response delivery.SessionGroup", noRun},
	{"PATCH /api/v1/issues/{key} 200 Advice api.writeAdvice", runR},
	{"PATCH /api/v1/issues/{key} 200 Response model.Issue", runR},
	{"PATCH /api/v1/messages/{id} 200 Response model.Message", runR},
	{"PATCH /api/v1/priorities/{id} 200 Response model.Priority", noRun},
	{"PATCH /api/v2/artifacts/{id} 200 Response api.artifactV2", runR},
	{"PATCH /api/v2/asks/{id} 200 Response api.askWriteV2", runR},
	{"PATCH /api/v2/comments/{id} 200 Response api.shapedComment", runR},
	{"PATCH /api/v2/issues/{key} 200 Advice api.writeAdvice", runR},
	{"PATCH /api/v2/issues/{key} 200 Also.Body api.statusChangeAnswer", runR},
	{"PATCH /api/v2/issues/{key} 200 Response model.Issue", runR},
	{"PATCH /api/v2/issues/{key} 400 Refusals.Body api.statusChangeRefusal", runR},
	{"PATCH /api/v2/issues/{key} 401 Refusals.Body api.statusChangeRefusal", runR},
	{"PATCH /api/v2/issues/{key} 403 Refusals.Body api.statusChangeRefusal", runR},
	{"PATCH /api/v2/issues/{key} 404 Refusals.Body api.statusChangeRefusal", runR},
	{"PATCH /api/v2/issues/{key} 409 Refusals.Body api.statusChangeConflict", runR},
	{"PATCH /api/v2/issues/{key} 409 Refusals.Body api.statusChangeRefusal", runR},
	{"PATCH /api/v2/issues/{key} 422 Refusals.Body api.statusChangeRefusal", runR},
	{"PATCH /api/v2/issues/{key} 429 Refusals.Body api.statusChangeRefusal", runR},
	{"PATCH /api/v2/issues/{key} 500 Refusals.Body api.statusChangeRefusal", runR},
	{"PATCH /api/v2/issues/{key} 503 Refusals.Body api.statusChangeRefusal", runR},
	{"PATCH /api/v2/messages/{id} 200 Response model.Message", runR},
	{"PATCH /api/v2/priorities/{id} 200 Response model.Priority", noRun},
	{"PATCH /api/v2/session-groups/{id} 200 Response delivery.SessionGroup", noRun},
	{"POST /api/v1/agents/{session_id}/artifacts 201 Response api.artifactUploadResponse", noRun},
	{"POST /api/v1/agents/{session_id}/messages 201 Response api.shapedMessage", noRun},
	{"POST /api/v1/artifacts/{id}/approval-requests 200 Also.Body api.approvalRequestResponse", runR},
	{"POST /api/v1/artifacts/{id}/approval-requests 201 Response api.approvalRequestResponse", runR},
	{"POST /api/v1/artifacts/{id}/asks 201 Advice api.writeAdvice", runR},
	{"POST /api/v1/artifacts/{id}/asks 201 Response api.shapedAsk", noRun},
	{"POST /api/v1/artifacts/{id}/comments 201 Advice api.writeAdvice", runR},
	{"POST /api/v1/artifacts/{id}/comments 201 Response api.commentWriteResponse", noRun},
	{"POST /api/v1/artifacts/{id}/edits 200 Advice api.writeAdvice", runR},
	{"POST /api/v1/artifacts/{id}/edits 200 Response api.editArtifactResponse", runR},
	{"POST /api/v1/artifacts/{id}/edits 409 Refusals.Body api.editLostError", noRun},
	{"POST /api/v1/artifacts/{id}/plan-reviews 201 Response model.ArtifactReview", runR},
	{"POST /api/v1/artifacts/{id}/reviews 201 Response model.ArtifactReview", runR},
	{"POST /api/v1/artifacts/{id}/versions 201 Response model.Version", runR},
	{"POST /api/v1/artifacts/{id}/versions/{number}/reviews 201 Response model.ArtifactReview", runR},
	{"POST /api/v1/asks/{id}/answer 200 Response api.shapedAsk", runR},
	{"POST /api/v1/asks/{id}/decline 200 Response api.shapedAsk", runR},
	{"POST /api/v1/asks/{id}/resolve 200 Response api.shapedAsk", runR},
	{"POST /api/v1/broadcasts 201 Response api.broadcastCreated", noRun},
	{"POST /api/v1/comments/{id}/accept 200 Response api.acceptedComment", runR},
	{"POST /api/v1/comments/{id}/reject 200 Response api.shapedComment", runR},
	{"POST /api/v1/comments/{id}/reopen 200 Response api.shapedComment", runR},
	{"POST /api/v1/comments/{id}/reply 200 Also.Body model.Comment", runR},
	{"POST /api/v1/comments/{id}/reply 201 Response api.commentWriteResponse", runR},
	{"POST /api/v1/comments/{id}/resolve 200 Response api.shapedComment", runR},
	{"POST /api/v1/delivery/session-groups 201 Response delivery.SessionGroup", noRun},
	{"POST /api/v1/deploys 200 Also.Body api.deployResponse", noRun},
	{"POST /api/v1/deploys 201 Response api.deployResponse", noRun},
	{"POST /api/v1/going/requests 201 Response api.goingRequest", noRun},
	{"POST /api/v1/issues 200 Also.Body model.Issue", runR},
	{"POST /api/v1/issues 201 Advice api.writeAdvice", runR},
	{"POST /api/v1/issues 201 Response model.Issue", noRun},
	{"POST /api/v1/issues/{key}/artifacts 201 Advice api.writeAdvice", runR},
	{"POST /api/v1/issues/{key}/artifacts 201 Response api.artifactUploadResponse", runR},
	{"POST /api/v1/issues/{key}/artifacts/{slug}/edits 200 Advice api.writeAdvice", runR},
	{"POST /api/v1/issues/{key}/artifacts/{slug}/edits 200 Response api.editArtifactResponse", runR},
	{"POST /api/v1/issues/{key}/artifacts/{slug}/edits 409 Refusals.Body api.editLostError", noRun},
	{"POST /api/v1/issues/{key}/artifacts/{slug}/versions 201 Response model.Version", runR},
	{"POST /api/v1/issues/{key}/asks 201 Advice api.writeAdvice", runR},
	{"POST /api/v1/issues/{key}/asks 201 Response api.shapedAsk", runR},
	{"POST /api/v1/issues/{key}/claim 200 Response api.claimAnswer", runR},
	{"POST /api/v1/issues/{key}/claim 409 Refusals.Body api.issueClaimedError", runR},
	{"POST /api/v1/issues/{key}/comments 201 Advice api.writeAdvice", runR},
	{"POST /api/v1/issues/{key}/comments 201 Response api.commentWriteResponse", runR},
	{"POST /api/v1/issues/{key}/handoffs/{phase} 201 Response model.HandoffSummary", runR},
	{"POST /api/v1/issues/{key}/messages 201 Advice api.writeAdvice", runR},
	{"POST /api/v1/issues/{key}/messages 201 Response api.shapedMessage", runR},
	{"POST /api/v1/issues/{key}/results 201 Response api.checkResultRecorded", runR},
	{"POST /api/v1/issues/{key}/status-change 200 Response api.statusChangeAnswer", runR},
	{"POST /api/v1/issues/{key}/status-change 403 Refusals.Body api.statusChangeRefusal", runR},
	{"POST /api/v1/issues/{key}/status-change 409 Refusals.Body api.statusChangeConflict", runR},
	{"POST /api/v1/issues/{key}/status-change 409 Refusals.Body api.statusChangeRefusal", runR},
	{"POST /api/v1/messages/{id}/deliveries 201 Response model.MessageDelivery", runR},
	{"POST /api/v1/messages/{id}/deliveries/{attempt}/accept 200 Response api.acceptedDelivery", noRun},
	{"POST /api/v1/messages/{id}/reply 200 Also.Body api.replyRead", runR},
	{"POST /api/v1/messages/{id}/reply 200 Also.Body model.MessageDelivery", runR},
	{"POST /api/v1/messages/{id}/reply 201 Response api.replyRead", runR},
	{"POST /api/v1/priorities 201 Response model.Priority", noRun},
	{"POST /api/v1/projects/{key}/architecture-source/sync 200 Response model.ArchitectureSource", noRun},
	{"POST /api/v1/projects/{key}/architecture-sources/sync 200 Response []model.ArchitectureSource", noRun},
	{"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync 200 Response model.ArchitectureSource", noRun},
	{"POST /api/v1/projects/{key}/artifacts 201 Advice api.documentWriteAdvice", noRun},
	{"POST /api/v1/projects/{key}/artifacts 201 Response api.artifactUploadResponse", noRun},
	{"POST /api/v1/projects/{key}/artifacts/{slug}/edits 200 Advice api.documentWriteAdvice", noRun},
	{"POST /api/v1/projects/{key}/artifacts/{slug}/edits 200 Response api.editArtifactResponse", noRun},
	{"POST /api/v1/projects/{key}/artifacts/{slug}/edits 409 Refusals.Body api.editLostError", noRun},
	{"POST /api/v1/projects/{key}/artifacts/{slug}/versions 201 Response model.Version", noRun},
	{"POST /api/v1/projects/{key}/related 200 Response model.Suggestions", runR},
	{"POST /api/v1/results/{id}/retract 201 Response model.CheckResultRetraction", runR},
	{"POST /api/v2/agents/{session_id}/artifacts 201 Response api.artifactUploadV2", noRun},
	{"POST /api/v2/agents/{session_id}/messages 201 Response api.shapedMessage", noRun},
	{"POST /api/v2/artifacts/{id}/approval-requests 200 Also.Body api.approvalRequestV2", runR},
	{"POST /api/v2/artifacts/{id}/approval-requests 201 Response api.approvalRequestV2", runR},
	{"POST /api/v2/artifacts/{id}/asks 201 Advice api.writeAdvice", runR},
	{"POST /api/v2/artifacts/{id}/asks 201 OtherAdvice api.suggestionsOnlyAdvice", runR},
	{"POST /api/v2/artifacts/{id}/asks 201 Response api.askWriteV2", noRun},
	{"POST /api/v2/artifacts/{id}/comments 201 Advice api.writeAdvice", runR},
	{"POST /api/v2/artifacts/{id}/comments 201 Response api.commentWriteResponse", noRun},
	{"POST /api/v2/artifacts/{id}/edits 200 Advice api.writeAdvice", runR},
	{"POST /api/v2/artifacts/{id}/edits 200 OtherAdvice api.documentWriteAdvice", runR},
	{"POST /api/v2/artifacts/{id}/edits 200 Response api.editArtifactResponse", runR},
	{"POST /api/v2/artifacts/{id}/edits 409 Refusals.Body api.editLostError", noRun},
	{"POST /api/v2/artifacts/{id}/plan-reviews 201 Response model.ArtifactReview", runR},
	{"POST /api/v2/artifacts/{id}/reviews 201 Response model.ArtifactReview", runR},
	{"POST /api/v2/artifacts/{id}/versions 201 Response model.Version", runR},
	{"POST /api/v2/broadcasts 201 Response api.broadcastCreated", noRun},
	{"POST /api/v2/comments/{id}/replies 200 Also.Body model.Comment", runR},
	{"POST /api/v2/comments/{id}/replies 201 Response api.commentWriteResponse", runR},
	{"POST /api/v2/deploys 200 Also.Body model.Deploy", noRun},
	{"POST /api/v2/deploys 201 Response model.Deploy", noRun},
	{"POST /api/v2/going-requests 201 Response api.goingRequest", noRun},
	{"POST /api/v2/issues 200 Also.Advice api.writeAdvice", runR},
	{"POST /api/v2/issues 200 Also.Body model.Issue", runR},
	{"POST /api/v2/issues 200 Also.OtherAdvice api.suggestionsOnlyAdvice", runR},
	{"POST /api/v2/issues 201 Advice api.writeAdvice", runR},
	{"POST /api/v2/issues 201 OtherAdvice api.suggestionsOnlyAdvice", runR},
	{"POST /api/v2/issues 201 Response model.Issue", noRun},
	{"POST /api/v2/issues/{key}/artifacts 201 Advice api.writeAdvice", runR},
	{"POST /api/v2/issues/{key}/artifacts 201 OtherAdvice api.documentWriteAdvice", runR},
	{"POST /api/v2/issues/{key}/artifacts 201 Response api.artifactUploadV2", runR},
	{"POST /api/v2/issues/{key}/asks 201 Advice api.writeAdvice", runR},
	{"POST /api/v2/issues/{key}/asks 201 OtherAdvice api.suggestionsOnlyAdvice", runR},
	{"POST /api/v2/issues/{key}/asks 201 Response api.askWriteV2", runR},
	{"POST /api/v2/issues/{key}/comments 201 Advice api.writeAdvice", runR},
	{"POST /api/v2/issues/{key}/comments 201 Response api.commentWriteResponse", runR},
	{"POST /api/v2/issues/{key}/handoffs 201 Response model.HandoffSummary", runR},
	{"POST /api/v2/issues/{key}/messages 201 Advice api.writeAdvice", runR},
	{"POST /api/v2/issues/{key}/messages 201 Response api.shapedMessage", runR},
	{"POST /api/v2/issues/{key}/results 201 Response api.checkResultRecorded", runR},
	{"POST /api/v2/messages/{id}/deliveries 201 Response model.MessageDelivery", runR},
	{"POST /api/v2/messages/{id}/replies 200 Also.Body api.replyRead", runR},
	{"POST /api/v2/messages/{id}/replies 200 Also.Body model.MessageDelivery", runR},
	{"POST /api/v2/messages/{id}/replies 201 Response api.replyRead", runR},
	{"POST /api/v2/priorities 201 Response model.Priority", noRun},
	{"POST /api/v2/projects/{key}/architecture-syncs 200 Response api.page[github.com/sjawhar/envoy/internal/dispatch/model.ArchitectureSource]", noRun},
	{"POST /api/v2/projects/{key}/artifacts 201 Advice api.documentWriteAdvice", noRun},
	{"POST /api/v2/projects/{key}/artifacts 201 Response api.artifactUploadV2", noRun},
	{"POST /api/v2/projects/{key}/related-searches 200 Response model.Suggestions", runR},
	{"POST /api/v2/session-groups 201 Response delivery.SessionGroup", noRun},
	{"PUT /api/v1/asks/{id}/asked-of 200 Response api.shapedAsk", runR},
	{"PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo} 200 Response model.ArchitectureSource", noRun},
	{"PUT /api/v1/projects/{key}/legion/daemon 200 Response legion.Settings", noRun},
	{"PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo} 200 Response model.SpecSource", noRun},
	{"PUT /api/v1/settings/delivery 200 Response delivery.DeliverySettings", noRun},
	{"PUT /api/v2/asks/{id}/state 200 Response api.askWriteV2", runR},
	{"PUT /api/v2/comments/{id}/state 200 Also.Body api.acceptedComment", runR},
	{"PUT /api/v2/comments/{id}/state 200 Response api.shapedComment", runR},
	{"PUT /api/v2/comments/{id}/state 409 Refusals.Body api.editLostError", noRun},
	{"PUT /api/v2/issues/{key}/claim 200 Response api.claimAnswer", runR},
	{"PUT /api/v2/issues/{key}/claim 409 Refusals.Body api.issueClaimedError", runR},
	{"PUT /api/v2/messages/{id}/deliveries/{attempt}/state 200 Response api.acceptedDelivery", noRun},
	{"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo} 200 Response model.ArchitectureSource", noRun},
	{"PUT /api/v2/projects/{key}/legion/daemon 200 Response legion.Settings", noRun},
	{"PUT /api/v2/results/{id}/state 200 Response model.CheckResult", runR},
	{"PUT /api/v2/settings/delivery 200 Response delivery.DeliverySettings", noRun},
}

// drawVariants names the call that draws a row whose method, route and status another row shares
// with an answer of another type: the page a list answers once it is windowed, the answer of a
// status change, the two answers a reply to a delivery can give, the conflict a status change
// refuses with and the refusal beside it.
var drawVariants = map[string]string{
	"GET /api/v1/issues 200 Also.Body model.IssueSummaryPage":                            "page",
	"GET /api/v1/issues/{key}/asks 200 Also.Body api.askThreadPage":                      "page",
	"GET /api/v1/issues/{key}/comments 200 Also.Body api.commentThreadPage":              "page",
	"GET /api/v1/issues/{key}/messages 200 Also.Body api.messageThreadPage":              "page",
	"PATCH /api/v2/issues/{key} 200 Also.Body api.statusChangeAnswer":                    "status-change",
	"PATCH /api/v2/issues/{key} 409 Refusals.Body api.statusChangeConflict":              "conflict",
	"POST /api/v1/issues/{key}/status-change 409 Refusals.Body api.statusChangeConflict": "conflict",
	"POST /api/v1/messages/{id}/reply 200 Also.Body model.MessageDelivery":               "delivery",
	"POST /api/v2/messages/{id}/replies 200 Also.Body model.MessageDelivery":             "delivery",
	"PUT /api/v2/comments/{id}/state 200 Also.Body api.acceptedComment":                  "accepted",
}

// drawKey is the call that draws a row: its method, route and status, and the variant it names.
func drawKey(row string) string {
	fields := strings.Fields(row)
	key := strings.Join(fields[:3], " ")
	if variant, found := drawVariants[row]; found {
		return key + " " + variant
	}
	return key
}

// rowCall is the call that draws the answers of one draw key: who makes it ("S", the session whose
// writes the answers hold, which names itself in the body's actor, or "alice", a person), the
// method and target, and the body. A name in braces is an id of the fixture, and a name with a star
// after it is a fresh object of that kind, written by S for the call: so each write has the object
// it needs, whatever an earlier call did to the others.
type rowCall struct{ as, call, body string }

// rowFixture is the world every row is drawn in: one issue and the writes session S made on it
// (a version, an ask, a reply, a resolution, a comment, a message, a handoff, a check result, a
// review and their events), the writes of S on no issue (a project's document, a broadcast, a
// session group, a priority), and, once they are written, run R of S on the issue, whose start is
// an hour before the test and whose end an hour after it, so every write of S in the test falls
// inside it.
type rowFixture struct {
	*runRig
	t           *testing.T
	counter     *roundTrips
	ids         map[string]string
	runs        map[string]string
	makers      map[string]func() string
	count       int
	listenerRun string
}

var rowPlaceholder = regexp.MustCompile(`\{([a-z0-9]+)(\*?)\}`)

// expand writes the ids and the fresh objects a call names into its text.
func (f *rowFixture) expand(text string) string {
	return rowPlaceholder.ReplaceAllStringFunc(text, func(match string) string {
		parts := rowPlaceholder.FindStringSubmatch(match)
		if parts[2] == "*" {
			maker, found := f.makers[parts[1]]
			if !found {
				f.t.Fatalf("no maker of a fresh %s for %s", parts[1], text)
			}
			return maker()
		}
		if parts[1] == "n" {
			f.count++
			return strconv.Itoa(f.count)
		}
		id, found := f.ids[parts[1]]
		if !found {
			f.t.Fatalf("the fixture holds no %s for %s", parts[1], text)
		}
		return id
	})
}

func (f *rowFixture) send(as, method, target string, body map[string]any, keys ...string) *httptest.ResponseRecorder {
	f.t.Helper()
	session := ""
	switch as {
	case "S":
		session = sessionS
	case "listener":
		session = asOfListenerSession
	}
	if session != "" {
		if body == nil {
			body = map[string]any{}
		}
		body["actor"] = map[string]any{"kind": "session", "id": session}
	}
	var encoded []byte
	if body != nil {
		var err error
		encoded, err = json.Marshal(body)
		if err != nil {
			f.t.Fatalf("encode the body of %s %s: %v", method, target, err)
		}
	}
	request := httptest.NewRequestWithContext(f.t.Context(), method, target, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	if session != "" {
		request.Header.Set("Authorization", "Bearer agent-token")
	} else if as != "none" {
		request.Header.Set("X-Dispatch-User", "alice")
	}
	if len(keys) > 0 {
		request.Header.Set(contracts.IdempotencyKeyHeader, keys[0])
	}
	return f.serveCounted(f.t, request)
}

// serveCounted reads the step-run statement count for a single route request.
func (f *rowFixture) serveCounted(t *testing.T, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	ctx := context.WithValue(request.Context(), countedRead{}, true)
	f.handler.ServeHTTP(response, request.WithContext(ctx))
	trips, batched := f.counter.takeBatched()
	if count := fragmentStatements(trips, batched); count > 1 {
		t.Errorf("%s %s read step runs in %d statements, want at most one: %v",
			request.Method, request.URL, count, issueReadStatementNames(append(trips, batched...)))
	}
	return response
}

// write sends an uncounted request as session S (or alice) the seeding makes, which must land.
func (f *rowFixture) write(as, method, target string, body map[string]any) []byte {
	f.t.Helper()
	if as == "alice" {
		response := dispatchRequest(f.t, f.handler, method, target, body, "alice")
		if response.Code/100 != 2 {
			f.t.Fatalf("seed %s %s as alice: status=%d body=%s", method, target, response.Code, response.Body.String())
		}
		return response.Body.Bytes()
	}
	return f.asOK(f.t, sessionS, method, target, body)
}

// seedRun gives S the run that holds every write it makes on the issue.
func (f *rowFixture) seedRun(issue string) string {
	f.t.Helper()
	run := f.runAroundNow(f.t, issue, sessionS, modelM)
	f.runs[issue] = run
	return run
}

func newRowFixture(t *testing.T) *rowFixture {
	t.Helper()
	counter := &roundTrips{}
	options, _ := tracedIssueReadOptions(t, counter)
	options.envoyURL = newAsOfListener(t)
	options.parentStatusRule = true
	remote := twoSourceFake()
	remote.installations["acme/widgets"] = "read"
	github := architectureAppOptions(t, remote)
	options.embedder = &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	options.app, options.githubAPIBase = github.app, github.githubAPIBase
	handler, database, deps, served := newRegisteredTestServer(t, options)
	const project = "ACTRUN"
	f := &rowFixture{
		runRig:  &runRig{handler: handler, database: database, deps: deps, served: served, project: project},
		t:       t,
		counter: counter,
		ids:     map[string]string{"session": sessionS, "project": project, "login": "alice", "number": "2", "phase": "implement", "owner": "acme", "repo": "widgets", "attempt": "1"},
		runs:    map[string]string{},
	}
	f.createProject(t, project)
	f.seed()
	f.makers = f.fresh()
	return f
}

// stringAtJSON reads a nonempty string member of an answer.
func stringAtJSON(t *testing.T, body []byte, path ...any) string {
	t.Helper()
	id, _ := jsonAt(t, jsonDoc(t, body), path...).(string)
	if id == "" {
		t.Fatalf("%s holds no string at %v", body, path)
	}
	return id
}

// seed writes what the rows read.
func (f *rowFixture) seed() {
	t := f.t
	project := f.ids["project"]
	options := []map[string]any{{"label": "Yes"}, {"label": "No"}}
	issueBody := func(title string, extra map[string]any) map[string]any {
		body := map[string]any{"project": project, "title": title, "force": true}
		maps.Copy(body, extra)
		return body
	}

	created := f.write("S", http.MethodPost, "/api/v1/issues", issueBody("The seeded issue", map[string]any{"spec": "# Spec\n\nFirst paragraph.\n"}))
	issue, spec := stringAtJSON(t, created, "key"), stringAtJSON(t, created, "primary_artifact_id")
	f.ids["issue"], f.ids["spec"] = issue, spec
	child := stringAtJSON(t, f.write("S", http.MethodPost, "/api/v1/issues", issueBody("A child of the seeded issue", map[string]any{"parent": issue})), "key")
	moved := stringAtJSON(t, f.write("S", http.MethodPost, "/api/v1/issues", issueBody("An issue moved into backlog", nil)), "key")
	f.write("S", http.MethodPatch, "/api/v1/issues/"+moved, map[string]any{"status": "backlog"})
	f.ids["child"], f.ids["moved"] = child, moved
	f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/claim", map[string]any{})

	f.saveVersion(t, issue, sessionS, "A second paragraph.")
	planUpload := f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": "plan.md", "content": "# Plan\n\nOne.\n"})
	plan := stringAtJSON(t, planUpload, "artifact", "id")
	f.ids["plan"], f.ids["planslug"] = plan, stringAtJSON(t, planUpload, "artifact", "slug")
	f.write("S", http.MethodPost, "/api/v1/artifacts/"+plan+"/plan-reviews", map[string]any{"version": 1})
	f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": "verification.md", "content": twoChecks})
	// The decisions document is S's, so each decision's changed_by names S.
	f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": "decisions.md", "content": "## A decision of the session\n\nChosen for the test.\n"})
	retracted := recordResultAsSession(t, f.handler, issue, sessionS, resultBody("k1", "pass", headCommit, nil))
	if response := retractAsSession(t, f.handler, retracted.ID, sessionS, "The run was against the wrong commit."); response.Code != http.StatusCreated {
		t.Fatalf("seed a retraction: status=%d body=%s", response.Code, response.Body.String())
	}
	f.ids["result"] = recordResultAsSession(t, f.handler, issue, sessionS, resultBody("k1", "fail", newHeadCommit, map[string]any{"failed": 1})).ID
	f.write("S", http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{})

	ask := stringAtJSON(t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way?", "options": options}), "id")
	f.ids["ask"] = ask
	f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A reply on the ask.", "ask_id": ask})
	personReply := stringAtJSON(t, f.write("alice", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "A person's reply on the ask.", "ask_id": ask,
	}), "id")
	f.write("alice", http.MethodDelete, "/api/v1/comments/"+personReply, nil)
	f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The session has the last reply.", "ask_id": ask})
	f.write("S", http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{"question": "Which way, then?"})
	resolved := stringAtJSON(t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Is it needed?", "options": options}), "id")
	f.write("S", http.MethodPost, "/api/v1/asks/"+resolved+"/resolve", map[string]any{"kind": "resolved", "reason": "It is not needed."})

	comment := stringAtJSON(t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment on the issue."}), "id")
	f.ids["comment"] = comment
	f.write("alice", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A person answers the comment.", "reply_to": comment})
	f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The session answers again.", "reply_to": comment})
	f.write("S", http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "A comment on the issue, edited."})
	deleted := stringAtJSON(t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment its author withdraws."}), "id")
	f.ids["deleted"] = deleted
	f.editComment(t, deleted, sessionS, "A comment withdrawn after an edit.")
	f.write("alice", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "A person quotes it before it goes.", "reply_to": deleted, "reply_to_block": "b1", "quote": "withdrawn after an edit",
	})
	f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "A reply on the thread its author will delete.", "reply_to": deleted,
	})
	personRoot := stringAtJSON(t, f.write("alice", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Which check is left?"}), "id")
	deletedReply := stringAtJSON(t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "My answer on a person's thread.", "reply_to": personRoot,
	}), "id")
	f.write("S", http.MethodDelete, "/api/v1/comments/"+deletedReply, map[string]any{})
	embedder := f.deps.Embedder.(*fakeEmbedder)
	embedWindowsAs(t, f.database, embedder, "comment_block", "comment/"+deleted, angledVector(0.9, 2))
	processAllPending(t, f.database, embedder)
	windows := postWindowRows(t, f.database, "comment/"+deleted)
	f.write("S", http.MethodDelete, "/api/v1/comments/"+deleted, map[string]any{})
	// The search can still answer a meaning hit if it read an old window; use
	// the same stored window fixture as TestSearchMeaningHitOfADeletedPostCarriesItsDeleteMark.
	writeBackPostWindows(t, f.database, "comment_block_state", "comment_id", deleted, windows)
	settled := stringAtJSON(t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment its author settles."}), "id")
	f.write("S", http.MethodPost, "/api/v1/comments/"+settled+"/resolve", map[string]any{})
	f.ids["settled"] = settled
	f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "It cites dispatch://" + issue + "/comment/" + comment + " and dispatch://" + issue + "/spec.",
	})

	message := stringAtJSON(t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "A message on the issue."}), "id")
	f.ids["message"] = message
	withdrawn := stringAtJSON(t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "A message its author withdraws."}), "id")
	f.write("S", http.MethodDelete, "/api/v1/messages/"+withdrawn, map[string]any{})
	delivered := stringAtJSON(t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{
		"body": "Please check the reads.", "target": "session:" + asOfListenerSession, "delivery": "btw",
	}), "id")
	f.ids["delivered"] = delivered
	if reply := bearerRequest(t, f.handler, http.MethodPost, "/api/v1/messages/"+delivered+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": asOfListenerSession}, "attempt": 1, "body": "Checked.",
	}); reply.Code != http.StatusCreated {
		t.Fatalf("seed the listener's reply: status=%d body=%s", reply.Code, reply.Body.String())
	}
	f.ids["handoff"] = stringAtJSON(t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/handoffs/implement", map[string]any{"body": `{"summary":"A handoff."}`}), "id")

	f.ids["priority"] = "actrun-priority"
	f.write("S", http.MethodPost, "/api/v1/priorities", map[string]any{"id": "actrun-priority", "title": "A priority"})
	f.write("S", http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"advances": []string{"actrun-priority"}})
	f.write("S", http.MethodPatch, "/api/v1/issues/"+moved, map[string]any{"advances": []string{"actrun-priority"}})
	f.write("S", http.MethodPut, "/api/v1/projects/"+project+"/architecture-sources/acme/infra", map[string]any{"branch": "main"})
	f.write("S", http.MethodPut, "/api/v1/projects/"+project+"/legion/daemon", map[string]any{"state_url": "https://legion.example.test"})
	f.write("S", http.MethodPut, "/api/v1/projects/"+project+"/spec-sources/acme/infra", map[string]any{"branch": "main"})
	f.write("S", http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo": "acme/widgets", "deploy_workflow_path": ".github/workflows/deploy.yml",
		"production_job_names": []string{"deploy"}, "pr_checks_workflow_path": ".github/workflows/checks.yml",
		"population_authors": []string{"alice"},
	})
	f.write("alice", http.MethodPost, "/api/v1/deploys", deployBody("seeded", "3333333333333333333333333333333333333333"))

	f.ids["broadcast"] = stringAtJSON(t, f.write("alice", http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": "A broadcast.", "delivery": "btw", "session_ids": []string{asOfListenerSession},
	}), "id")
	handbook := f.write("S", http.MethodPost, "/api/v1/projects/"+project+"/artifacts", map[string]any{"name": "handbook.md", "content": "# Handbook\n\nWritten by a session.\n"})
	f.ids["doc"], f.ids["docslug"] = stringAtJSON(t, handbook, "artifact", "id"), stringAtJSON(t, handbook, "artifact", "slug")
	f.write("S", http.MethodPost, "/api/v1/artifacts/"+f.ids["doc"]+"/comments", map[string]any{"body": "A remark on the handbook."})
	f.write("S", http.MethodPost, "/api/v1/artifacts/"+f.ids["doc"]+"/asks", map[string]any{"question": "What belongs in the handbook?"})
	brief := f.agentUpload(t, "/api/v1/agents/"+sessionS+"/artifacts", "brief.txt")
	if brief.Code != http.StatusCreated {
		t.Fatalf("seed an agent file: status=%d body=%s", brief.Code, brief.Body)
	}
	f.ids["agentslug"] = stringAtJSON(t, brief.Body.Bytes(), "artifact", "slug")
	f.ids["group"] = stringAtJSON(t, f.write("S", http.MethodPost, "/api/v2/session-groups", map[string]any{"name": "A group", "sessions": []string{asOfListenerSession}}), "id")
	f.write("S", http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
		"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/issues/7"}},
	})

	for _, key := range []string{issue, child, moved} {
		f.seedRun(key)
	}
	f.listenerRun = f.runAroundNow(t, issue, asOfListenerSession, modelM)
	answers := &answersFixture{database: f.database}
	answers.publishOutbox(t)
}

// fresh is the makers of the fresh objects a call names, each a write of S on the seeded issue
// (or, for an issue, a new one, which holds a run of S too).
func (f *rowFixture) fresh() map[string]func() string {
	issue := f.ids["issue"]
	post := func(path []any, target string, body map[string]any) func() string {
		return func() string {
			f.count++
			return stringAtJSON(f.t, f.write("S", http.MethodPost, strings.ReplaceAll(target, "{issue}", issue), body), path...)
		}
	}
	options := []map[string]any{{"label": "Yes"}, {"label": "No"}}
	return map[string]func() string{
		"ask":     post([]any{"id"}, "/api/v1/issues/{issue}/asks", map[string]any{"question": "A fresh question?", "options": options}),
		"comment": post([]any{"id"}, "/api/v1/issues/{issue}/comments", map[string]any{"body": "A fresh comment."}),
		"message": post([]any{"id"}, "/api/v1/issues/{issue}/messages", map[string]any{"body": "A fresh message."}),
		"result": func() string {
			return recordResultAsSession(f.t, f.handler, issue, sessionS, resultBody("k1", "pass", headCommit, nil)).ID
		},
		"doc": func() string {
			f.count++
			return stringAtJSON(f.t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
				map[string]any{"name": fmt.Sprintf("scratch-%d.md", f.count), "content": "# Scratch\n\nA fresh document.\n"}), "artifact", "id")
		},
		"issue": func() string {
			f.count++
			key := stringAtJSON(f.t, f.write("S", http.MethodPost, "/api/v1/issues", map[string]any{
				"project": f.ids["project"], "title": fmt.Sprintf("A fresh issue %d", f.count), "force": true,
			}), "key")
			f.seedRun(key)
			return key
		},
		"parent": func() string {
			f.count++
			parent := stringAtJSON(f.t, f.write("S", http.MethodPost, "/api/v1/issues", map[string]any{
				"project": f.ids["project"], "title": fmt.Sprintf("A fresh parent %d", f.count), "force": true,
			}), "key")
			f.seedRun(parent)
			child := stringAtJSON(f.t, f.write("S", http.MethodPost, "/api/v1/issues", map[string]any{
				"project": f.ids["project"], "title": "An open child", "parent": parent, "force": true,
			}), "key")
			f.seedRun(child)
			return parent
		},
		"suggestion": func() string {
			doc := f.makers["doc"]()
			artifact := f.get(f.t, "/api/v1/artifacts/"+doc)
			return stringAtJSON(f.t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
				"body": "Use this wording.", "suggestion": map[string]any{"replace_with": "A new version."},
				"anchor": map[string]any{"artifact": stringAtJSON(f.t, artifact, "slug"), "quote": "A fresh document."},
			}), "id")
		},
		"requested": func() string {
			doc := f.makers["doc"]()
			f.write("S", http.MethodPost, "/api/v1/artifacts/"+doc+"/approval-requests", map[string]any{})
			return doc
		},
		"direct": func() string {
			return stringAtJSON(f.t, f.write("alice", http.MethodPost, "/api/v1/agents/"+asOfListenerSession+"/messages", map[string]any{
				"body": "Please take this turn.", "delivery": "aside",
			}), "id")
		},
		"mentioned": func() string {
			id := stringAtJSON(f.t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
				"body": "Please review.", "delivery": "btw",
				"mentions": []map[string]any{{"target": "session:" + asOfListenerSession}},
			}), "id")
			if attempts := settledCommentDeliveries(f.t, f.database, id); len(attempts) != 1 || attempts[0].State != "sent" {
				f.t.Fatalf("comment %s: want one sent delivery, got %+v", id, attempts)
			}
			return id
		},
		"answeredmention": func() string {
			id := f.makers["mentioned"]()
			reply := f.send("listener", http.MethodPost, "/api/v1/comments/"+id+"/reply", map[string]any{
				"target": "session:" + asOfListenerSession, "attempt": 1, "body": "Reviewed.",
			})
			if reply.Code != http.StatusCreated {
				f.t.Fatalf("seed a comment reply: status=%d body=%s", reply.Code, reply.Body)
			}
			return id
		},
		"delivered": func() string {
			return stringAtJSON(f.t, f.write("S", http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{
				"body": "Please check again.", "target": "session:" + asOfListenerSession, "delivery": "btw",
			}), "id")
		},
	}
}

type foundValue struct {
	pointer string
	value   any
}

// expandPointer is the values of doc at the pattern, an RFC 6901 pointer whose * stands for each
// element of an array.
func expandPointer(doc any, pattern string) []foundValue {
	var segments []string
	if pattern != "" {
		segments = strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	}
	var found []foundValue
	var walk func(value any, index int, pointer string)
	walk = func(value any, index int, pointer string) {
		if index == len(segments) {
			found = append(found, foundValue{pointer, value})
			return
		}
		if segments[index] == "*" {
			list, _ := value.([]any)
			for position, element := range list {
				walk(element, index+1, pointer+"/"+strconv.Itoa(position))
			}
			return
		}
		if list, ok := value.([]any); ok {
			if position, err := strconv.Atoi(segments[index]); err == nil && position >= 0 && position < len(list) {
				walk(list[position], index+1, pointer+"/"+segments[index])
			}
			return
		}
		object, _ := value.(map[string]any)
		if member, held := object[segments[index]]; held {
			walk(member, index+1, pointer+"/"+segments[index])
		}
	}
	walk(doc, 0, "")
	return found
}

// runPointers is the pointer of every member named run that holds an object in doc, except under
// an event's payload, which is stored bytes and carries none.
func runPointers(doc any, pointer string) []string {
	var found []string
	switch doc := doc.(type) {
	case map[string]any:
		for key, value := range doc {
			if key == "payload" {
				continue
			}
			if _, isObject := value.(map[string]any); isObject && key == "run" {
				found = append(found, pointer+"/run")
			}
			found = append(found, runPointers(value, pointer+"/"+key)...)
		}
	case []any:
		for index, value := range doc {
			found = append(found, runPointers(value, pointer+"/"+strconv.Itoa(index))...)
		}
	}
	return found
}

// check holds the answer a draw gave to the rows that name it: its status is the rows', every
// actor at an Actor path of a row's type that is session S carries run R where the row says "run" and
// none where it says "none", every other actor carries none, and no run stands anywhere else in the
// answer. It records each actorWrites entry it saw hold S with a run.
func (f *rowFixture) check(t *testing.T, key string, rows []answerRow, bodies map[string]routeBodyEntry, got *httptest.ResponseRecorder, seen map[actorField]bool) {
	t.Helper()
	wantStatus, _ := strconv.Atoi(strings.Fields(key)[2])
	if got.Code != wantStatus {
		t.Errorf("the call answered status %d, want %d: %.400s", got.Code, wantStatus, got.Body.String())
		return
	}
	var doc any
	if err := json.Unmarshal(got.Body.Bytes(), &doc); err != nil {
		t.Errorf("the answer is no JSON: %v: %.200s", err, got.Body.String())
		return
	}
	claimed := map[string]bool{}
	for _, row := range rows {
		entry := bodies[row.key]
		prefix := ""
		if strings.HasSuffix(entry.Key.Part, "Advice") {
			prefix = "/advice"
		}
		patterns := map[string]actorField{}
		typeActorPaths(entry.BodyType, prefix, map[reflect.Type]bool{}, patterns)
		for pattern, field := range patterns {
			for _, found := range expandPointer(doc, pattern) {
				actor, isObject := found.value.(map[string]any)
				if !isObject {
					continue
				}
				where := found.pointer
				if field.holder == typeOf[model.Ask]() || field.holder == typeOf[model.Event]() || field.holder == typeOf[model.PriorityAct]() {
					parent := where[:strings.LastIndex(where, "/")]
					pointer := "/issue_key"
					if field.holder == typeOf[model.PriorityAct]() {
						pointer = "/issue"
					}
					issue := expandPointer(doc, parent+pointer)
					if len(issue) == 0 || issue[0].value == nil || issue[0].value == "" {
						requireRun(t, where, actor, nil)
						continue
					}
					if actor["id"] == sessionS && row.want == runR {
						claimed[where+"/run"] = true
						key := issue[0].value.(string)
						requireRun(t, where, actor, &wantRun{f.runs[key], key, modelM})
						seen[field] = true
						continue
					}
				}
				if actor["kind"] == "session" && actor["id"] == asOfListenerSession && row.want == runR {
					claimed[where+"/run"] = true
					requireRun(t, where, actor, &wantRun{f.listenerRun, f.ids["issue"], modelM})
					seen[field] = true
					continue
				}
				if actor["kind"] != "session" || actor["id"] != sessionS {
					requireRun(t, where, actor, nil)
					continue
				}
				claimed[where+"/run"] = true
				if row.want != runR {
					requireRun(t, where, actor, nil)
					continue
				}
				seen[field] = true
				run, _ := actor["run"].(map[string]any)
				onIssue, _ := run["issue"].(string)
				if expected, known := f.runs[onIssue]; !known || run["id"] != expected || run["model"] != modelM {
					t.Errorf("%s: carries the run %v, want run %s of one of the issues S wrote on %v", where, actor["run"], modelM, f.runs)
				}
			}
		}
	}
	for _, pointer := range runPointers(doc, "") {
		if !claimed[pointer] {
			t.Errorf("%s: a run stands where no row of the answer names an actor of S", pointer)
		}
	}
}

// rowCalls are the calls that draw the writes' answers, refusals included, by draw key. A call by
// "none" sends no credential.
var rowCalls = map[string]rowCall{
	"DELETE /api/v1/comments/{id} 200":      {"S", "DELETE /api/v1/comments/{comment*}", `{}`},
	"DELETE /api/v2/comments/{id} 200":      {"S", "DELETE /api/v2/comments/{comment*}", `{}`},
	"DELETE /api/v1/messages/{id} 200":      {"S", "DELETE /api/v1/messages/{message*}", `{}`},
	"DELETE /api/v2/messages/{id} 200":      {"S", "DELETE /api/v2/messages/{message*}", `{}`},
	"DELETE /api/v1/issues/{key}/claim 200": {"S", "DELETE /api/v1/issues/{issue}/claim", `{}`},
	"DELETE /api/v2/issues/{key}/claim 200": {"S", "DELETE /api/v2/issues/{issue}/claim", `{}`},
	"DELETE /api/v1/issues/{key}/claim 409": {"S", "DELETE /api/v1/issues/{issue}/claim", `{}`},
	"DELETE /api/v2/issues/{key}/claim 409": {"S", "DELETE /api/v2/issues/{issue}/claim", `{}`},
	"POST /api/v1/issues/{key}/claim 200":   {"S", "POST /api/v1/issues/{issue}/claim", `{}`},
	"POST /api/v1/issues/{key}/claim 409":   {"S", "POST /api/v1/issues/{issue}/claim", `{}`},
	"PUT /api/v2/issues/{key}/claim 200":    {"S", "PUT /api/v2/issues/{issue}/claim", `{}`},
	"PUT /api/v2/issues/{key}/claim 409":    {"S", "PUT /api/v2/issues/{issue}/claim", `{}`},

	"PATCH /api/v1/artifacts/{id} 200":               {"alice", "PATCH /api/v1/artifacts/{doc*}", `{"name":"renamed-{n}.md"}`},
	"PATCH /api/v2/artifacts/{id} 200":               {"alice", "PATCH /api/v2/artifacts/{doc*}", `{"name":"renamed-{n}.md"}`},
	"PATCH /api/v1/asks/{id} 200":                    {"S", "PATCH /api/v1/asks/{ask*}", `{"question":"A reworded question {n}?"}`},
	"PATCH /api/v2/asks/{id} 200":                    {"alice", "PATCH /api/v2/asks/{ask*}", `{"asked_of":"alice"}`},
	"PATCH /api/v1/comments/{id} 200":                {"S", "PATCH /api/v1/comments/{comment*}", `{"body":"An edited comment {n}."}`},
	"PATCH /api/v2/comments/{id} 200":                {"S", "PATCH /api/v2/comments/{comment*}", `{"body":"An edited comment {n}."}`},
	"PATCH /api/v1/messages/{id} 200":                {"S", "PATCH /api/v1/messages/{message*}", `{"body":"An edited message {n}."}`},
	"PATCH /api/v2/messages/{id} 200":                {"S", "PATCH /api/v2/messages/{message*}", `{"body":"An edited message {n}."}`},
	"PATCH /api/v1/delivery/session-groups/{id} 200": {"S", "PATCH /api/v1/delivery/session-groups/{group}", `{"name":"Renamed {n}"}`},
	"PATCH /api/v2/session-groups/{id} 200":          {"S", "PATCH /api/v2/session-groups/{group}", `{"name":"Renamed {n}"}`},
	"PATCH /api/v1/priorities/{id} 200":              {"S", "PATCH /api/v1/priorities/{priority}", `{"title":"A renamed priority {n}"}`},
	"PATCH /api/v2/priorities/{id} 200":              {"S", "PATCH /api/v2/priorities/{priority}", `{"title":"A renamed priority {n}"}`},
	"PATCH /api/v1/issues/{key} 200":                 {"S", "PATCH /api/v1/issues/{issue*}", `{"title":"A retitled issue {n}"}`},
	"PATCH /api/v2/issues/{key} 200":                 {"S", "PATCH /api/v2/issues/{issue*}", `{"title":"A retitled issue {n}"}`},
	"PATCH /api/v2/issues/{key} 200 status-change":   {"alice", "PATCH /api/v2/issues/{issue*}", `{"status":"in_progress","include_parent":true}`},
	"PATCH /api/v2/issues/{key} 400":                 {"alice", "PATCH /api/v2/issues/{issue}", `{"status":"nonsense","dry_run":true}`},
	"PATCH /api/v2/issues/{key} 401":                 {"none", "PATCH /api/v2/issues/{issue}", `{"status":"in_progress","dry_run":true}`},
	"PATCH /api/v2/issues/{key} 403":                 {"S", "PATCH /api/v2/issues/{issue}", `{"status":"done","include_children":true}`},
	"PATCH /api/v2/issues/{key} 404":                 {"alice", "PATCH /api/v2/issues/NOPE-1", `{"status":"in_progress","dry_run":true}`},
	"PATCH /api/v2/issues/{key} 409":                 {"alice", "PATCH /api/v2/issues/{issue*}", `{"status":"in_progress","include_parent":true,"expected_sequence":9999}`},
	"PATCH /api/v2/issues/{key} 409 conflict":        {"alice", "PATCH /api/v2/issues/{parent*}", `{"status":"done","dry_run":true}`},
	"PATCH /api/v2/issues/{key} 422":                 {"reused", "PATCH /api/v2/issues/{issue*}", `{"status":"done","include_children":true}`},

	"POST /api/v1/agents/{session_id}/artifacts 201":                           {"file", "POST /api/v1/agents/{session}/artifacts", ""},
	"POST /api/v2/agents/{session_id}/artifacts 201":                           {"file", "POST /api/v2/agents/{session}/artifacts", ""},
	"POST /api/v1/agents/{session_id}/messages 201":                            {"alice", "POST /api/v1/agents/asof-listener/messages", `{"body":"A direct message.","delivery":"btw"}`},
	"POST /api/v2/agents/{session_id}/messages 201":                            {"alice", "POST /api/v2/agents/asof-listener/messages", `{"body":"A direct message.","delivery":"btw"}`},
	"POST /api/v1/artifacts/{id}/approval-requests 201":                        {"S", "POST /api/v1/artifacts/{doc*}/approval-requests", `{}`},
	"POST /api/v1/artifacts/{id}/approval-requests 200":                        {"S", "POST /api/v1/artifacts/{spec}/approval-requests", `{}`},
	"POST /api/v2/artifacts/{id}/approval-requests 201":                        {"S", "POST /api/v2/artifacts/{doc*}/approval-requests", `{}`},
	"POST /api/v2/artifacts/{id}/approval-requests 200":                        {"S", "POST /api/v2/artifacts/{requested*}/approval-requests", `{}`},
	"POST /api/v1/artifacts/{id}/asks 201":                                     {"S", "POST /api/v1/artifacts/{doc}/asks", `{"question":"An ask on the handbook {n}?"}`},
	"POST /api/v2/artifacts/{id}/asks 201":                                     {"S", "POST /api/v2/artifacts/{doc}/asks", `{"question":"An ask on the handbook {n}?"}`},
	"POST /api/v1/artifacts/{id}/comments 201":                                 {"S", "POST /api/v1/artifacts/{doc}/comments", `{"body":"A comment on the handbook {n}."}`},
	"POST /api/v2/artifacts/{id}/comments 201":                                 {"S", "POST /api/v2/artifacts/{doc}/comments", `{"body":"A comment on the handbook {n}."}`},
	"POST /api/v1/artifacts/{id}/edits 200":                                    {"S", "POST /api/v1/artifacts/{spec}/edits", `{"ops":[{"op":"insert","after":"end","markdown":"Edit {n}.\n"}],"summary":"An edit"}`},
	"POST /api/v2/artifacts/{id}/edits 200":                                    {"S", "POST /api/v2/artifacts/{spec}/edits", `{"ops":[{"op":"insert","after":"end","markdown":"Edit {n}.\n"}],"summary":"An edit"}`},
	"POST /api/v1/artifacts/{id}/plan-reviews 201":                             {"S", "POST /api/v1/artifacts/{plan}/plan-reviews", `{"version":1}`},
	"POST /api/v2/artifacts/{id}/plan-reviews 201":                             {"S", "POST /api/v2/artifacts/{plan}/plan-reviews", `{"version":1}`},
	"POST /api/v1/artifacts/{id}/reviews 201":                                  {"alice", "POST /api/v1/artifacts/{spec}/reviews", `{"state":"changes_requested","reason":"More."}`},
	"POST /api/v2/artifacts/{id}/reviews 201":                                  {"alice", "POST /api/v2/artifacts/{doc*}/reviews", `{"version":1,"state":"approved"}`},
	"POST /api/v1/artifacts/{id}/versions 201":                                 {"S", "POST /api/v1/artifacts/{spec}/versions", `{"summary":"A named version"}`},
	"POST /api/v2/artifacts/{id}/versions 201":                                 {"S", "POST /api/v2/artifacts/{spec}/versions", `{"summary":"A named version"}`},
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews 201":                {"alice", "POST /api/v1/artifacts/{doc*}/versions/1/reviews", `{"state":"changes_requested","reason":"More."}`},
	"POST /api/v1/asks/{id}/answer 200":                                        {"alice", "POST /api/v1/asks/{ask*}/answer", `{"selected":["Yes"],"expected_edited_at":null}`},
	"POST /api/v1/asks/{id}/decline 200":                                       {"alice", "POST /api/v1/asks/{ask*}/decline", `{"note":"I cannot answer."}`},
	"POST /api/v1/asks/{id}/resolve 200":                                       {"S", "POST /api/v1/asks/{ask*}/resolve", `{"kind":"resolved","reason":"Not needed."}`},
	"POST /api/v1/broadcasts 201":                                              {"alice", "POST /api/v1/broadcasts", `{"body":"A broadcast {n}.","delivery":"btw","session_ids":["asof-listener"]}`},
	"POST /api/v2/broadcasts 201":                                              {"alice", "POST /api/v2/broadcasts", `{"body":"A broadcast {n}.","delivery":"btw","session_ids":["asof-listener"]}`},
	"POST /api/v1/comments/{id}/resolve 200":                                   {"S", "POST /api/v1/comments/{comment*}/resolve", `{}`},
	"POST /api/v1/comments/{id}/accept 200":                                    {"alice", "POST /api/v1/comments/{suggestion*}/accept", `{}`},
	"POST /api/v1/comments/{id}/reject 200":                                    {"alice", "POST /api/v1/comments/{suggestion*}/reject", `{}`},
	"POST /api/v1/comments/{id}/reopen 200":                                    {"alice", "POST /api/v1/comments/{settled}/reopen", ``},
	"POST /api/v1/comments/{id}/reply 200":                                     {"listener", "POST /api/v1/comments/{answeredmention*}/reply", `{"target":"session:asof-listener","attempt":1,"body":"Reviewed."}`},
	"POST /api/v1/comments/{id}/reply 201":                                     {"listener", "POST /api/v1/comments/{mentioned*}/reply", `{"target":"session:asof-listener","attempt":1,"body":"Reviewed."}`},
	"POST /api/v2/comments/{id}/replies 200":                                   {"listener", "POST /api/v2/comments/{answeredmention*}/replies", `{"target":"session:asof-listener","attempt":1,"body":"Reviewed."}`},
	"POST /api/v2/comments/{id}/replies 201":                                   {"listener", "POST /api/v2/comments/{mentioned*}/replies", `{"target":"session:asof-listener","attempt":1,"body":"Reviewed."}`},
	"POST /api/v1/delivery/session-groups 201":                                 {"S", "POST /api/v1/delivery/session-groups", `{"name":"Group {n}","sessions":["binder-group-v1"]}`},
	"POST /api/v2/session-groups 201":                                          {"S", "POST /api/v2/session-groups", `{"name":"Group {n}","sessions":["binder-group-v2"]}`},
	"POST /api/v1/deploys 201":                                                 {"alice", "POST /api/v1/deploys", `{"repo":"acme/widgets","program":"widgets","commit":"1111111111111111111111111111111111111111"}`},
	"POST /api/v2/deploys 201":                                                 {"alice", "POST /api/v2/deploys", `{"repo":"acme/widgets","program":"widgets","commit":"2222222222222222222222222222222222222222"}`},
	"POST /api/v1/deploys 200":                                                 {"alice", "POST /api/v1/deploys", `{"repo":"acme/widgets","program":"seeded","commit":"3333333333333333333333333333333333333333"}`},
	"POST /api/v2/deploys 200":                                                 {"alice", "POST /api/v2/deploys", `{"repo":"acme/widgets","program":"seeded","commit":"3333333333333333333333333333333333333333"}`},
	"POST /api/v1/going/requests 201":                                          {"alice", "POST /api/v1/going/requests", `{"words":"Going to look at the issue."}`},
	"POST /api/v2/going-requests 201":                                          {"alice", "POST /api/v2/going-requests", `{"words":"Going to look at the issue."}`},
	"POST /api/v1/issues 201":                                                  {"S", "POST /api/v1/issues", `{"project":"ACTRUN","title":"A created issue {n}","force":true}`},
	"POST /api/v2/issues 201":                                                  {"S", "POST /api/v2/issues", `{"project":"ACTRUN","title":"A created issue {n}","force":true}`},
	"POST /api/v1/issues 200":                                                  {"S", "POST /api/v1/issues", `{"project":"ACTRUN","external":"acme/widgets#7"}`},
	"POST /api/v2/issues 200":                                                  {"S", "POST /api/v2/issues", `{"project":"ACTRUN","external":"acme/widgets#7"}`},
	"POST /api/v1/issues/{key}/artifacts 201":                                  {"S", "POST /api/v1/issues/{issue}/artifacts", `{"name":"upload-{n}.md","content":"# Upload\n"}`},
	"POST /api/v2/issues/{key}/artifacts 201":                                  {"S", "POST /api/v2/issues/{issue}/artifacts", `{"name":"upload-{n}.md","content":"# Upload\n"}`},
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits 200":                     {"S", "POST /api/v1/issues/{issue}/artifacts/spec/edits", `{"ops":[{"op":"insert","after":"end","markdown":"Edit {n}.\n"}],"summary":"An edit"}`},
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions 201":                  {"S", "POST /api/v1/issues/{issue}/artifacts/spec/versions", `{"summary":"A named version"}`},
	"POST /api/v1/issues/{key}/asks 201":                                       {"S", "POST /api/v1/issues/{issue}/asks", `{"question":"An ask {n}?"}`},
	"POST /api/v2/issues/{key}/asks 201":                                       {"S", "POST /api/v2/issues/{issue}/asks", `{"question":"An ask {n}?"}`},
	"POST /api/v1/issues/{key}/comments 201":                                   {"S", "POST /api/v1/issues/{issue}/comments", `{"body":"A comment {n}."}`},
	"POST /api/v2/issues/{key}/comments 201":                                   {"S", "POST /api/v2/issues/{issue}/comments", `{"body":"A comment {n}."}`},
	"POST /api/v1/issues/{key}/handoffs/{phase} 201":                           {"S", "POST /api/v1/issues/{issue}/handoffs/implement", `{"body":"{\"summary\":\"A handoff {n}.\"}"}`},
	"POST /api/v2/issues/{key}/handoffs 201":                                   {"S", "POST /api/v2/issues/{issue}/handoffs", `{"phase":"implement","body":"{\"summary\":\"A handoff {n}.\"}"}`},
	"POST /api/v1/issues/{key}/messages 201":                                   {"S", "POST /api/v1/issues/{issue}/messages", `{"body":"A message {n}."}`},
	"POST /api/v2/issues/{key}/messages 201":                                   {"S", "POST /api/v2/issues/{issue}/messages", `{"body":"A message {n}."}`},
	"POST /api/v1/issues/{key}/results 201":                                    {"S", "POST /api/v1/issues/{issue}/results", `{"check":"k1","role":"implementer","verdict":"pass","commit":"1111111111111111111111111111111111111111"}`},
	"POST /api/v2/issues/{key}/results 201":                                    {"S", "POST /api/v2/issues/{issue}/results", `{"check":"k1","role":"implementer","verdict":"pass","commit":"1111111111111111111111111111111111111111"}`},
	"POST /api/v1/issues/{key}/status-change 200":                              {"alice", "POST /api/v1/issues/{issue*}/status-change", `{"status":"in_progress"}`},
	"POST /api/v1/issues/{key}/status-change 403":                              {"S", "POST /api/v1/issues/{issue}/status-change", `{"status":"done","include_children":true}`},
	"POST /api/v1/issues/{key}/status-change 409":                              {"alice", "POST /api/v1/issues/{issue*}/status-change", `{"status":"in_progress","expected_sequence":9999}`},
	"POST /api/v1/issues/{key}/status-change 409 conflict":                     {"alice", "POST /api/v1/issues/{parent*}/status-change", `{"status":"done"}`},
	"POST /api/v1/messages/{id}/deliveries 201":                                {"S", "POST /api/v1/messages/{delivered*}/deliveries", `{"delivery":"aside"}`},
	"POST /api/v2/messages/{id}/deliveries 201":                                {"S", "POST /api/v2/messages/{delivered*}/deliveries", `{"delivery":"aside"}`},
	"POST /api/v1/messages/{id}/reply 200":                                     {"listener", "POST /api/v1/messages/{delivered}/reply", `{"attempt":1,"body":"Checked."}`},
	"POST /api/v1/messages/{id}/reply 200 delivery":                            {"listener", "POST /api/v1/messages/{delivered*}/reply", `{"attempt":1,"error":"Could not check."}`},
	"POST /api/v1/messages/{id}/reply 201":                                     {"listener", "POST /api/v1/messages/{delivered*}/reply", `{"attempt":1,"body":"Checked."}`},
	"POST /api/v2/messages/{id}/replies 200":                                   {"listener", "POST /api/v2/messages/{delivered}/replies", `{"attempt":1,"body":"Checked."}`},
	"POST /api/v2/messages/{id}/replies 200 delivery":                          {"listener", "POST /api/v2/messages/{delivered*}/replies", `{"attempt":1,"error":"Could not check."}`},
	"POST /api/v2/messages/{id}/replies 201":                                   {"listener", "POST /api/v2/messages/{delivered*}/replies", `{"attempt":1,"body":"Checked."}`},
	"POST /api/v1/priorities 201":                                              {"S", "POST /api/v1/priorities", `{"id":"actrun-priority-{n}","title":"A priority {n}"}`},
	"POST /api/v2/priorities 201":                                              {"S", "POST /api/v2/priorities", `{"id":"actrun-priority-{n}","title":"A priority {n}"}`},
	"POST /api/v1/projects/{key}/architecture-source/sync 200":                 {"alice", "POST /api/v1/projects/{project}/architecture-source/sync", ""},
	"POST /api/v1/projects/{key}/architecture-sources/sync 200":                {"alice", "POST /api/v1/projects/{project}/architecture-sources/sync", ""},
	"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync 200": {"alice", "POST /api/v1/projects/{project}/architecture-sources/acme/infra/sync", ""},
	"POST /api/v2/projects/{key}/architecture-syncs 200":                       {"alice", "POST /api/v2/projects/{project}/architecture-syncs", `{}`},
	"POST /api/v1/projects/{key}/artifacts 201":                                {"S", "POST /api/v1/projects/{project}/artifacts", `{"name":"doc-{n}.md","content":"# Doc\n"}`},
	"POST /api/v2/projects/{key}/artifacts 201":                                {"S", "POST /api/v2/projects/{project}/artifacts", `{"name":"doc-{n}.md","content":"# Doc\n"}`},
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits 200":                   {"S", "POST /api/v1/projects/{project}/artifacts/{docslug}/edits", `{"ops":[{"op":"insert","after":"end","markdown":"Edit {n}.\n"}],"summary":"An edit"}`},
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions 201":                {"S", "POST /api/v1/projects/{project}/artifacts/{docslug}/versions", `{"summary":"A named version"}`},
	"POST /api/v1/projects/{key}/related 200":                                  {"alice", "POST /api/v1/projects/{project}/related", `{"title":"Which way?","text":"A question about the way."}`},
	"POST /api/v2/projects/{key}/related-searches 200":                         {"alice", "POST /api/v2/projects/{project}/related-searches", `{"title":"Which way?","text":"A question about the way."}`},
	"POST /api/v1/results/{id}/retract 201":                                    {"S", "POST /api/v1/results/{result*}/retract", `{"reason":"The wrong commit."}`},
	"PUT /api/v1/asks/{id}/asked-of 200":                                       {"alice", "PUT /api/v1/asks/{ask*}/asked-of", `{"asked_of":"alice"}`},
	"PUT /api/v2/asks/{id}/state 200":                                          {"alice", "PUT /api/v2/asks/{ask*}/state", `{"state":"resolved","reason":"Not needed."}`},
	"PUT /api/v2/comments/{id}/state 200":                                      {"alice", "PUT /api/v2/comments/{comment*}/state", `{"state":"resolved"}`},
	"PUT /api/v2/comments/{id}/state 200 accepted":                             {"alice", "PUT /api/v2/comments/{suggestion*}/state", `{"state":"accepted"}`},
	"PUT /api/v2/messages/{id}/deliveries/{attempt}/state 200":                 {"listener", "PUT /api/v2/messages/{direct*}/deliveries/1/state", `{"state":"accepted"}`},
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept 200":               {"listener", "POST /api/v1/messages/{direct*}/deliveries/1/accept", `{}`},
	"PUT /api/v2/results/{id}/state 200":                                       {"S", "PUT /api/v2/results/{result*}/state", `{"state":"retracted","reason":"The wrong commit."}`},
	"PUT /api/v1/projects/{key}/legion/daemon 200":                             {"S", "PUT /api/v1/projects/{project}/legion/daemon", `{"state_url":"https://legion.example.test"}`},
	"PUT /api/v2/projects/{key}/legion/daemon 200":                             {"S", "PUT /api/v2/projects/{project}/legion/daemon", `{"state_url":"https://legion.example.test"}`},
	"PUT /api/v1/settings/delivery 200":                                        {"S", "PUT /api/v1/settings/delivery", `{"deploy_repo":"acme/widgets","deploy_workflow_path":".github/workflows/deploy.yml","production_job_names":["deploy"],"pr_checks_workflow_path":".github/workflows/checks.yml","population_authors":["alice"]}`},
	"PUT /api/v2/settings/delivery 200":                                        {"S", "PUT /api/v2/settings/delivery", `{"deploy_repo":"acme/widgets","deploy_workflow_path":".github/workflows/deploy.yml","production_job_names":["deploy"],"pr_checks_workflow_path":".github/workflows/checks.yml","population_authors":["alice"]}`},
	"PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo} 200":               {"S", "PUT /api/v1/projects/{project}/spec-sources/acme/infra", `{"branch":"main"}`},
	"PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo} 200":       {"S", "PUT /api/v1/projects/{project}/architecture-sources/acme/infra", `{"branch":"main"}`},
	"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo} 200":       {"S", "PUT /api/v2/projects/{project}/architecture-sources/acme/infra", `{"branch":"main"}`},
}

// rowPre are the steps a draw takes before its call, by draw key: the state its answer needs.
var rowPre = map[string]func(f *rowFixture){
	"DELETE /api/v1/issues/{key}/claim 200": func(f *rowFixture) { f.holdClaim(sessionS) },
	"DELETE /api/v2/issues/{key}/claim 200": func(f *rowFixture) { f.holdClaim(sessionS) },
	"DELETE /api/v1/issues/{key}/claim 409": func(f *rowFixture) { f.holdClaim(asOfListenerSession) },
	"DELETE /api/v2/issues/{key}/claim 409": func(f *rowFixture) { f.holdClaim(asOfListenerSession) },
	"POST /api/v1/issues/{key}/claim 200":   func(f *rowFixture) { f.holdClaim("") },
	"POST /api/v1/issues/{key}/claim 409":   func(f *rowFixture) { f.holdClaim(asOfListenerSession) },
	"PUT /api/v2/issues/{key}/claim 200":    func(f *rowFixture) { f.holdClaim("") },
	"PUT /api/v2/issues/{key}/claim 409":    func(f *rowFixture) { f.holdClaim(asOfListenerSession) },
}

// holdClaim leaves the seeded issue claimed by session, or by none.
func (f *rowFixture) holdClaim(session string) {
	f.t.Helper()
	var held any
	if session != "" {
		held = fmt.Sprintf(`{"kind":"session","id":%q}`, session)
	}
	if _, err := f.database.Pool.Exec(context.Background(),
		`update issues set claimed_by = $2::jsonb, claimed_at = case when $2::jsonb is null then null else now() end where key = $1`,
		f.ids["issue"], held); err != nil {
		f.t.Fatalf("hold the claim of %s for %q: %v", f.ids["issue"], session, err)
	}
}

// getQueries are the queries the GET draws send, by draw key, beside the ids their routes name.
var getQueries = map[string]string{
	"GET /api/v2/priorities 200":                 "?include=fault_issues",
	"GET /api/v1/asks/open 200":                  "?project={project}",
	"GET /api/v1/block-links 200":                "?from=dispatch://{issue}/spec&to=dispatch://{issue}/artifact/{planslug}",
	"GET /api/v2/block-links 200":                "?from=dispatch://{issue}/spec&to=dispatch://{issue}/artifact/{planslug}",
	"GET /api/v1/deploys 200":                    "?repo=acme/widgets",
	"GET /api/v1/events/log 200":                 "?after=0&limit=100",
	"GET /api/v1/issues 200":                     "?project={project}&moved=true",
	"GET /api/v1/issues 200 page":                "?project={project}&moved=true&limit=20",
	"GET /api/v1/issues/{key}/asks 200 page":     "?order=activity&limit=1",
	"GET /api/v1/issues/{key}/comments 200 page": "?order=activity&limit=1",
	"GET /api/v1/issues/{key}/messages 200 page": "?order=activity&limit=1",
	"GET /api/v2/issues 200":                     "?project={project}",
	"GET /api/v1/projects/{key}/related 200":     "?title=Which+way&text=A+question+about+the+way",
	"GET /api/v1/projects/{key}/artifacts 200":   "?unlinked=true",
	"GET /api/v2/projects/{key}/artifacts 200":   "?issue=none",
	"GET /api/v1/reference-targets 200":          "?ref=dispatch://{issue}/comment/{comment}&ref=dispatch://{issue}/comment/{deleted}",
	"GET /api/v2/reference-targets 200":          "?ref=dispatch://{issue}/comment/{comment}&ref=dispatch://{issue}/comment/{deleted}",
	"GET /api/v1/references 200":                 "?to=dispatch://{issue}/comment/{deleted}",
	"GET /api/v2/references 200":                 "?to=dispatch://{issue}/comment/{deleted}",
	"GET /api/v1/search 200":                     "?q=wibbleflorp",
	"GET /api/v1/search/results 200":             "?q=wibbleflorp",
	"GET /api/v2/search-results 200":             "?q=wibbleflorp",
	"GET /api/v1/delivery/timeline 200":          "?from=2026-11-01T00:00:00Z&to=2026-12-01T00:00:00Z",
	"GET /api/v2/delivery/timeline 200":          "?from=2026-11-01T00:00:00Z&to=2026-12-01T00:00:00Z",
	"GET /api/v2/deploys 200":                    "?repo=acme/widgets",
	"GET /api/v2/nodes 200":                      "?person=alice",
}

// getTarget is the GET that draws a route: its placeholders written with the fixture's ids.
func (f *rowFixture) getTarget(route string) string {
	inProject, inAgent := strings.Contains(route, "/projects/{key}"), strings.Contains(route, "/agents/{session_id}")
	segments := strings.Split(route, "/")
	resource := map[string]string{
		"artifacts": "spec", "asks": "ask", "comments": "comment", "messages": "message",
		"handoffs": "handoff", "broadcasts": "broadcast", "priorities": "priority", "results": "result",
	}
	for index, segment := range segments {
		switch segment {
		case "{key}":
			segments[index] = f.ids["issue"]
			if inProject {
				segments[index] = f.ids["project"]
			}
		case "{session_id}":
			segments[index] = sessionS
		case "{slug}":
			segments[index] = "spec"
			if inProject {
				segments[index] = f.ids["docslug"]
			} else if inAgent {
				segments[index] = f.ids["agentslug"]
			}
		case "{number}":
			segments[index] = "2"
			if inProject || inAgent {
				segments[index] = "1"
			}
		case "{phase}":
			segments[index] = "implement"
		case "{login}":
			segments[index] = "alice"
		case "{id}":
			name := resource[segments[index-1]]
			switch {
			case strings.HasSuffix(route, "/reviews"):
				name = "plan"
			case name == "spec" && (strings.HasSuffix(route, "/asks") || strings.HasSuffix(route, "/comments") || strings.HasSuffix(route, "/events")):
				name = "doc"
			case name == "comment" && (strings.HasSuffix(route, "/history") || strings.HasSuffix(route, "/corrections")):
				name = "deleted"
			}
			segments[index] = f.ids[name]
		}
	}
	return strings.Join(segments, "/")
}

// rowsNotDrawn are the draws no fixture can reach, each with its reason: the rows that name them
// are held by the walk and by the literal list, and no answer exists to hold.
var rowsNotDrawn = map[string]string{
	"PATCH /api/v2/issues/{key} 429":                         "the status-change rate limit needs a separate rate-limited server; this fixture does not drive it",
	"PATCH /api/v2/issues/{key} 500":                         "requires an internal failure during a status change, not a fixture record the route can accept",
	"PATCH /api/v2/issues/{key} 503":                         "requires unavailable document work during close or reopen; this fixture uses a working document service",
	"POST /api/v1/artifacts/{id}/edits 409":                  "requires a concurrent document edit to remove this edit's text; the refusal has no actor of a write",
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits 409":   "requires a concurrent document edit to remove this edit's text; the refusal has no actor of a write",
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits 409": "requires a concurrent document edit to remove this edit's text; the refusal has no actor of a write",
	"POST /api/v2/artifacts/{id}/edits 409":                  "requires a concurrent document edit to remove this edit's text; the refusal has no actor of a write",
	"PUT /api/v2/comments/{id}/state 409":                    "requires a concurrent document edit to remove the accepted replacement; the refusal has no actor of a write",
}

// These readers select posts of people only. The delete endpoints require the same post
// author to delete them, and session answers otherwise only hold a person's answer or decline.
var personOnlyActorFields = map[actorField]string{
	{typeOf[model.MyAnswerReply](), "DeletedBy"}: "answers.go selects replies whose author is the signed-in person",
	{typeOf[model.SessionAnswer](), "Author"}:    "sessionanswers selects posts of users and answers and declines by people",
	{typeOf[model.SessionAnswer](), "DeletedBy"}: "sessionanswers selects posts only where the author was a person",
}

// Every answer a route declares that holds an Actor binds the run of the session that wrote what
// it shows, by the same rule: the actors of session S carry run R of the issue their write is on
// where the row says "run", and none where it says "none" (a write on no issue), whatever the
// route, its version, its status, the part of the declaration the answer is (the answer, its advice,
// an Also answer or a refusal), and whether it is a write's answer or a read's. The walk of every
// body the routes declare (walkRouteShapeBodies) and the literal list above name the same rows. The
// list's fixture holds a write of each kind by S, and the test fails naming every actorWrites entry
// it never saw hold S with a run, so a route whose answer held no session actor cannot pass in its
// place. For each request it sends it counts the statements that read the step records through
// workflowstore's fragment (by its marker comment) and fails on a request that sends more than one.
func TestEveryAnswerWithAnActorBindsItsRun(t *testing.T) {
	bodies := map[string]routeBodyEntry{}
	for _, entry := range walkRouteShapeBodies() {
		if holdsActor(entry.BodyType) {
			bodies[entry.Key.String()] = entry
		}
	}
	listed := map[string]bool{}
	byDraw := map[string][]answerRow{}
	for _, row := range actorRows {
		if listed[row.key] {
			t.Errorf("the list names %s twice", row.key)
		}
		listed[row.key] = true
		if _, found := bodies[row.key]; !found {
			t.Errorf("the list names %s, which the walk finds no answer holding an Actor for", row.key)
		}
		if row.want != runR && row.want != noRun {
			t.Errorf("%s expects %q, want %q or %q", row.key, row.want, runR, noRun)
		}
		byDraw[drawKey(row.key)] = append(byDraw[drawKey(row.key)], row)
	}
	for key := range bodies {
		if !listed[key] {
			t.Errorf("the walk finds %s holding an Actor, and the list does not name it", key)
		}
	}
	for key := range rowsNotDrawn {
		if _, named := byDraw[key]; !named {
			t.Errorf("rowsNotDrawn names %s, which no row draws", key)
		}
		if _, drawn := rowCalls[key]; drawn {
			t.Errorf("%s is named as undrawn and has a call that draws it", key)
		}
	}
	if t.Failed() {
		return
	}

	f := newRowFixture(t)
	seen := map[actorField]bool{}
	for _, key := range slices.Sorted(maps.Keys(byDraw)) {
		if reason, undrawn := rowsNotDrawn[key]; undrawn {
			t.Logf("%s: %s", key, reason)
			continue
		}
		t.Run(key, func(t *testing.T) {
			f.t = t
			defer func() { f.t = nil }()
			if setup := rowPre[key]; setup != nil {
				defer f.holdClaim(sessionS)
				setup(f)
			}
			var got *httptest.ResponseRecorder
			if call, found := rowCalls[key]; found {
				method, target, _ := strings.Cut(call.call, " ")
				var body map[string]any
				if text := f.expand(call.body); text != "" {
					if err := json.Unmarshal([]byte(text), &body); err != nil {
						t.Fatalf("the body of %s is no JSON object: %v: %s", key, err, text)
					}
				}
				target = f.expand(target)
				switch call.as {
				case "none":
					got = f.send("none", method, target, body, "inventory-no-caller")
				case "reused":
					const requestKey = "inventory-reused"
					seed := f.send("alice", method, target, map[string]any{"status": "in_progress", "include_parent": true}, requestKey)
					if seed.Code != http.StatusOK {
						t.Fatalf("prepare the reused request key: status=%d body=%s", seed.Code, seed.Body)
					}
					got = f.send("alice", method, target, body, requestKey)
				case "file":
					got = f.agentUpload(t, target, fmt.Sprintf("file-%d.txt", f.count))
					f.count++
				default:
					got = f.send(call.as, method, target, body)
				}
			} else if method, route, _ := strings.Cut(key, " "); method == http.MethodGet {
				route, _, _ = strings.Cut(route, " ")
				got = f.send("alice", http.MethodGet, f.getTarget(route)+f.expand(getQueries[key]), nil)
			} else {
				t.Fatalf("no call draws %s, and rowsNotDrawn does not name it", key)
			}
			f.check(t, key, byDraw[key], bodies, got, seen)
		})
	}
	f.t = t
	for _, entry := range actorWrites {
		field := actorField{entry.holder, entry.field}
		if _, personOnly := personOnlyActorFields[field]; !personOnly && !seen[field] {
			t.Errorf("no answer of the list held %s.%s as a session with a run", entry.holder, entry.field)
		}
	}
}

func (f *rowFixture) agentUpload(t *testing.T, target, name string) *httptest.ResponseRecorder {
	t.Helper()
	fields := map[string]string{"name": name, "actor": fmt.Sprintf(`{"kind":"session","id":%q}`, sessionS)}
	body, contentType, err := apitest.MultipartUpload(fields, name, "text/plain", []byte("A file for the session."))
	if err != nil {
		t.Fatalf("make the upload body: %v", err)
	}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, body)
	request.Header.Set("Content-Type", contentType)
	request.Header.Set("Authorization", "Bearer agent-token")
	return f.serveCounted(t, request)
}
