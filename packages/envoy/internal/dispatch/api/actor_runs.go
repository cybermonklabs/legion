package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// actor_runs.go binds each Actor of an agent session's write on an issue to the step run the
// write was made in, when the write is read (spec R2, "Server"). A step run is recorded by the
// Legion daemon (PUT /api/v1/issues/{key}/steps/{id}): a start with no session, and an end that
// names the session and the model. The run of a write is the one run of the write's issue whose
// record names the actor's session and whose start and end hold the write's time, both bounds
// inclusive. Exactly one such run gives the actor its run (id, issue, model); none, two or more,
// an open run (its record names no session yet), a person, a `user` actor that names a session in
// its act, and a write on no issue give none.
//
// The binding is a fact of an answer: model.Actor.Run is never read from a body, never stored
// (Recorded drops it) and never in an event payload, since payloads are stored bytes and a
// binding runs on answers alone. A keyed replay repeats the stored answer as stored.
//
// actorWrites says, for each Go struct type that declares an Actor field, which field holds the
// actor of which write: the field holding the time of that write and the source of its issue.
// bindRuns walks an answer by reflection, collects each session actor with its time and issue,
// reads the step records of every issue it collected in one statement, and sets the run on the
// actors that exactly one run matches. bindRunsFrom does the same from records a handler read
// inside a statement of its own. WriteJSON binds an answer of a route whose declared answer holds
// an Actor, once, unless the handler has bound it itself (answerBinder). An answer that is kept
// (listAnswers) or answered under an ETag is bound before its validator is made, so the runs it
// binds move the validator: from records read in the validator's own statement, folded in as their
// digest (runsDigest), or bound into the bytes the validator hashes. The live socket binds where
// it reads stored records: the events view's replay, and each delivery view's read (bindBody).

// issueFrom is where the issue of an actor's write comes from. It is named per entry and never
// taken by position in an answer:
//
//   - own is the path, in the struct that declares the actor, of a string (or *string) naming the
//     issue of the write: CheckResult's IssueKey, an Ask's IssueKey;
//   - enclosing lists the structs that hold the actor's struct, each with the path of the issue in
//     it: the nearest ancestor in the answer of a listed type (or one that embeds it) gives the
//     issue, even where it is empty, and an entry whose struct stands outside every such ancestor
//     takes route;
//   - route says the issue of the route that answers (answerBinder.routeIssue), which the handler
//     passes to bindRuns: the issue in the path, or the issue of the document, comment, ask or
//     message the path names.
type issueFrom struct {
	own       string
	enclosing []enclosingIssue
	route     bool
}

// enclosingIssue is one struct type that holds an actor's struct, and the path of the issue in
// it. The path may run through pointers and named fields (Owner.Issue.Key); a nil pointer on it
// names no issue.
type enclosingIssue struct {
	holder reflect.Type
	path   string
}

// actorWrite is the entry of one Actor field of the wire: the struct that declares it, the field,
// the field of that struct that holds the time of the write the actor made, and where that write's
// issue comes from.
type actorWrite struct {
	holder reflect.Type
	field  string
	at     string
	issue  issueFrom
}

type actorField struct {
	holder reflect.Type
	field  string
}

func typeOf[T any]() reflect.Type { return reflect.TypeFor[T]() }

func writeAt[T any](field, at string, issue issueFrom) actorWrite {
	return actorWrite{holder: typeOf[T](), field: field, at: at, issue: issue}
}

func ownIssue(path string) issueFrom { return issueFrom{own: path} }

func routeIssue() issueFrom { return issueFrom{route: true} }

func insideOf(route bool, enclosing ...enclosingIssue) issueFrom {
	return issueFrom{enclosing: enclosing, route: route}
}

func within[T any](path string) enclosingIssue {
	return enclosingIssue{holder: typeOf[T](), path: path}
}

// actorWrites is every Actor field of the wire that binds a run: the struct that declares it, the
// field that holds the time of its write and the source of that write's issue.
// TestEveryActorFieldOfTheWireIsInTheBinding holds it to the fields the route tables' answers
// hold. A field whose time sits beside it on the wire names it; the fields marked * in the plan's
// "The Actor fields of the wire" have the code that fills them put the time (and, where the
// struct holds no issue, the issue) into a field with `json:"-"`.
var actorWrites = []actorWrite{
	writeAt[model.Ask]("Author", "CreatedAt", ownIssue("IssueKey")),
	writeAt[model.AskLastReply]("Author", "CreatedAt", insideOf(false,
		within[model.Ask]("IssueKey"), within[openAsk]("Owner.Issue.Key"))),
	writeAt[model.AskResolution]("Actor", "At", insideOf(false,
		within[model.Ask]("IssueKey"), within[model.WriteSuggestion]("Owner.Key"), within[model.SearchResult]("Owner.Key"))),
	writeAt[model.AskEdit]("EditedBy", "At", insideOf(false,
		within[model.Ask]("IssueKey"), within[askRead]("Ask.IssueKey"))),
	writeAt[model.Comment]("Author", "CreatedAt", ownIssue("IssueKey")),
	writeAt[model.Comment]("ResolvedBy", "ResolvedAt", ownIssue("IssueKey")),
	writeAt[model.Comment]("DeletedBy", "DeletedAt", ownIssue("IssueKey")),
	writeAt[model.Message]("Author", "CreatedAt", ownIssue("IssueKey")),
	writeAt[model.Message]("DeletedBy", "DeletedAt", ownIssue("IssueKey")),
	writeAt[model.MessageDelivery]("RequestedBy", "CreatedAt", insideOf(true, within[model.Message]("IssueKey"))),
	writeAt[model.ReplyBlock]("DeletedBy", "DeletedAt", insideOf(false,
		within[model.Comment]("IssueKey"), within[model.Message]("IssueKey"))),
	writeAt[model.Event]("Actor", "CreatedAt", ownIssue("IssueKey")),
	writeAt[model.HandoffSummary]("Author", "CreatedAt", ownIssue("IssueKey")),
	writeAt[model.CheckResult]("Actor", "CreatedAt", ownIssue("IssueKey")),
	writeAt[model.CheckResultRetracted]("Actor", "CreatedAt", insideOf(false, within[model.CheckResult]("CheckIssueKey"))),
	writeAt[model.CheckResultRetraction]("Actor", "CreatedAt", routeIssue()),
	writeAt[model.Issue]("CreatedBy", "CreatedAt", ownIssue("Key")),
	writeAt[model.IssueSummary]("CreatedBy", "CreatedAt", ownIssue("Key")),
	writeAt[model.IssueSummary]("MovedBy", "MovedAt", ownIssue("Key")),
	writeAt[model.IssueClaim]("Actor", "At", insideOf(true,
		within[model.Issue]("Key"), within[model.IssueSummary]("Key"), within[model.IssueChild]("Key"), within[model.PriorityIssue]("Key"))),
	writeAt[model.PriorityIssue]("MovedBy", "MovedAt", ownIssue("Key")),
	writeAt[model.PriorityAct]("Actor", "At", ownIssue("Issue")),
	writeAt[model.Artifact]("CreatedBy", "CreatedAt", ownIssue("IssueKey")),
	writeAt[artifactV2]("CreatedBy", "CreatedAt", ownIssue("IssueKey")),
	writeAt[model.Version]("Authors", "CreatedAt", insideOf(true, within[model.Artifact]("IssueKey"))),
	writeAt[model.ArtifactReview]("Actor", "CreatedAt", routeIssue()),
	writeAt[model.ArtifactApproval]("By", "At", insideOf(true,
		within[model.Artifact]("IssueKey"), within[artifactV2]("IssueKey"))),
	writeAt[model.ArtifactApproval]("RequestedBy", "RequestedAt", insideOf(true,
		within[model.Artifact]("IssueKey"), within[artifactV2]("IssueKey"))),
	writeAt[model.GraphNode]("MadeBy", "MadeAt", ownIssue("IssueKey")),
	writeAt[model.GraphNode]("ChangedBy", "ChangedAt", ownIssue("IssueKey")),
	writeAt[model.GraphNode]("DeletedBy", "DeletedAt", ownIssue("IssueKey")),
	writeAt[model.ReferenceTarget]("Author", "MadeAt", ownIssue("IssueKey")),
	writeAt[model.ReferenceTarget]("DeletedBy", "DeletedAt", ownIssue("IssueKey")),
	writeAt[model.SearchResult]("Author", "AuthoredAt", ownIssue("AuthorIssue")),
	writeAt[model.SearchResult]("DeletedBy", "DeletedAt", ownIssue("AuthorIssue")),
	writeAt[model.SessionAnswer]("Author", "At", ownIssue("Owner.Issue.Key")),
	writeAt[model.SessionAnswer]("DeletedBy", "DeletedAt", ownIssue("Owner.Issue.Key")),
	writeAt[model.MyAnswerReply]("DeletedBy", "DeletedAt", insideOf(false, within[model.MyAnswerRow]("Owner.Issue.Key"))),
	writeAt[model.MyReplyReply]("Author", "CreatedAt", insideOf(false, within[model.MyReplyRow]("Issue.Key"))),
	writeAt[model.MyReplyReply]("DeletedBy", "DeletedAt", insideOf(false, within[model.MyReplyRow]("Issue.Key"))),
	writeAt[model.MyReplyRow]("DeletedBy", "DeletedAt", ownIssue("Issue.Key")),
	writeAt[model.MyReplyRow]("RootAuthor", "RootAt", ownIssue("Issue.Key")),
	writeAt[postHistoryEntry]("EditedBy", "EditedAt", routeIssue()),
	writeAt[postHistoryRead]("DeletedBy", "DeletedAt", routeIssue()),
	writeAt[postCorrectionsV2]("DeletedBy", "DeletedAt", routeIssue()),
	writeAt[model.Decision]("ChangedBy", "ChangedVersionAt", routeIssue()),
}

// actorFieldsOfNoIssue are the Actor fields of the wire that bind no run, each with its reason:
// a field that records no write, and the writes on no issue, which a step run of an issue cannot
// hold. A project's objects are such writes, as are a broadcast, a session group and the
// deployment's settings: "a write on no issue" is a decision of the plan, held by
// TestAWriteOnNoIssueCarriesNoRun.
var actorFieldsOfNoIssue = map[actorField]string{
	{typeOf[editLostError](), "Participants"}:          "names the editors of a document's room, and records no write",
	{typeOf[legion.Settings](), "CreatedBy"}:           "a project's Legion setting is a write on no issue, and its table stores no creation time",
	{typeOf[model.AskApprovalApproved](), "By"}:        "always a person: a review takes actingPerson, and an approval request refuses a plan",
	{typeOf[broadcast](), "Author"}:                    "a broadcast is a write on no issue",
	{typeOf[goingRequest](), "Author"}:                 "a going request is a write on no issue",
	{typeOf[personNode](), "DeletedBy"}:                "a person's page holds no issue",
	{typeOf[delivery.DeliverySettings](), "UpdatedBy"}: "the deployment's settings are a write on no issue",
	{typeOf[delivery.SessionGroup](), "CreatedBy"}:     "a session group is a write on no issue",
	{typeOf[delivery.SessionGroup](), "UpdatedBy"}:     "a session group is a write on no issue",
	{typeOf[model.Deploy](), "RecordedBy"}:             "a deploy is a write on no issue",
	{typeOf[model.ArchitectureSource](), "CreatedBy"}:  "a project's architecture source is a write on no issue",
	{typeOf[model.SpecSource](), "CreatedBy"}:          "a project's spec source is a write on no issue",
	{typeOf[model.Priority](), "MadeBy"}:               "a priority is a write on no issue",
}

// actorFieldsOfARun are the Actor fields of the wire that no write stores, which the binding names
// from a step run itself: a bot's merge's session (issuePullRequestMerger.Session), the session of
// the one passed merger run of the pull request's own issue whose start and end hold the merge's
// time (matchMergerRun), with that run.
var actorFieldsOfARun = map[actorField]string{
	{typeOf[issuePullRequestMerger](), "Session"}: "the session of the issue's one passed merger run whose window holds the merge, which the binding names with that run",
}

var (
	actorWriteByField = func() map[actorField]*actorWrite {
		table := make(map[actorField]*actorWrite, len(actorWrites))
		for index := range actorWrites {
			entry := &actorWrites[index]
			table[actorField{entry.holder, entry.field}] = entry
		}
		return table
	}()
	actorType      = reflect.TypeFor[model.Actor]()
	actorPtrType   = reflect.TypeFor[*model.Actor]()
	actorSliceType = reflect.TypeFor[[]model.Actor]()
	actorTimeType  = reflect.TypeFor[time.Time]()
	advisedType    = reflect.TypeFor[advisedResponse]()
	mergerType     = reflect.TypeFor[issuePullRequestMerger]()
	boundTypes     sync.Map
	actorHolders   sync.Map
)

// mayHoldActorWrite reports whether a value of type t can hold, through its struct fields,
// pointers, slices and arrays, a struct that declares an Actor field of actorWrites. An interface
// is never descended into: an event's payload holds actors and carries no run. The answer is
// kept, so a walk skips the types that hold none at the cost of one lookup.
func mayHoldActorWrite(t reflect.Type) bool {
	if cached, ok := boundTypes.Load(t); ok {
		return cached.(bool)
	}
	held := holdsActorWrite(t, map[reflect.Type]bool{})
	boundTypes.Store(t, held)
	return held
}

func holdsActorWrite(t reflect.Type, visiting map[reflect.Type]bool) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return holdsActorWrite(t.Elem(), visiting)
	case reflect.Struct:
		// A pull request's merger is where the binding names a bot's merge's session (merger).
		if t == mergerType {
			return true
		}
		if visiting[t] {
			return false
		}
		visiting[t] = true
		for index := range t.NumField() {
			field := t.Field(index)
			if !field.IsExported() && !field.Anonymous || field.Tag.Get("json") == "-" {
				continue
			}
			if _, bound := actorWriteByField[actorField{t, field.Name}]; bound {
				return true
			}
			if holdsActorWrite(field.Type, visiting) {
				return true
			}
		}
	}
	return false
}

// actorSite is one session actor that an answer holds, with the time of its write and the issue
// of that write; path is the actor's place in the answer as an RFC 6901 pointer, kept only for a
// read at a cut.
type actorSite struct {
	id    string
	at    time.Time
	issue string
	path  string
	// merger is a bot's merge, whose session the binding names from the merger run that holds
	// at, where the actor sites' sessions are the ones their writes stored.
	merger bool
}

// runWalk walks the values of an answer for the actors of actorWrites. In its collecting form it
// lists the sites; in its applying form, which walks the same values in the same order, it sets
// the run of each site its runs name, copying every pointer target, slice and []Actor it writes
// through first, so a value the answer shares with an event's payload, a cache or another answer
// keeps no run.
type runWalk struct {
	paths      bool
	routeIssue func() string
	apply      bool
	runs       []*model.ActorRun
	// sessions is, beside runs, the session of each merger site's run.
	sessions []string
	next     int
	sites    []actorSite
}

// walk visits v, an addressable value of an answer, at the place path names.
func (w *runWalk) walk(v reflect.Value, path string, ancestors []reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() || !mayHoldActorWrite(v.Type().Elem()) {
			return
		}
		if w.apply && v.CanSet() {
			held := reflect.New(v.Type().Elem())
			held.Elem().Set(v.Elem())
			v.Set(held)
		}
		w.walk(v.Elem(), path, ancestors)
	case reflect.Slice:
		if v.IsNil() || v.Len() == 0 || !mayHoldActorWrite(v.Type().Elem()) {
			return
		}
		if w.apply && v.CanSet() {
			held := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			reflect.Copy(held, v)
			v.Set(held)
		}
		w.elements(v, path, ancestors)
	case reflect.Array:
		if mayHoldActorWrite(v.Type().Elem()) {
			w.elements(v, path, ancestors)
		}
	case reflect.Struct:
		if v.Type() == mergerType {
			w.merger(v, path)
			return
		}
		if mayHoldActorWrite(v.Type()) {
			w.fields(v, path, append(ancestors[:len(ancestors):len(ancestors)], v), map[string]bool{})
		}
	}
}

// merger visits a pull request's merger, v, a value of the answer: in the collecting walk it lists
// a bot's merger that names no session yet as a site of the pull request's issue at its merge
// time; in the applying walk it names, as the merger's session, the session of the run the
// collecting walk's list gave that site, with that run. A person's merge, and a bot's merge the
// list gave no run, name no session.
func (w *runWalk) merger(v reflect.Value, path string) {
	merger := v.Addr().Interface().(*issuePullRequestMerger)
	if !merger.Bot || merger.Session != nil || merger.issue == "" || merger.mergedAt == nil {
		return
	}
	if !w.apply {
		w.sites = append(w.sites, actorSite{at: *merger.mergedAt, issue: merger.issue, path: path + "/session", merger: true})
		return
	}
	run, session := w.runs[w.next], w.sessions[w.next]
	w.next++
	if run != nil {
		merger.Session = &model.Actor{Kind: "session", ID: session, Run: run}
	}
}

func (w *runWalk) elements(v reflect.Value, path string, ancestors []reflect.Value) {
	for index := range v.Len() {
		element := path
		if w.paths {
			element += "/" + strconv.Itoa(index)
		}
		w.walk(v.Index(index), element, ancestors)
	}
}

// fields visits the members of the struct v as encoding/json lays them out: a member a shallower
// field of the same name hides is not an answer's (shapedAsk's Resolution hides model.Ask's), and
// an embedded struct's members stand at the embedding struct's own place.
func (w *runWalk) fields(v reflect.Value, path string, ancestors []reflect.Value, taken map[string]bool) {
	t := v.Type()
	var embedded []int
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
			embedded = append(embedded, index)
			continue
		}
		if !field.IsExported() || taken[name] {
			continue
		}
		taken[name] = true
		member := path
		if w.paths {
			member += "/" + name
		}
		if entry, bound := actorWriteByField[actorField{t, field.Name}]; bound {
			w.actors(v, field, entry, member, ancestors)
			continue
		}
		w.walk(v.Field(index), member, ancestors)
	}
	for _, index := range embedded {
		field := v.Field(index)
		if field.Kind() == reflect.Pointer {
			if field.IsNil() {
				continue
			}
			if w.apply && field.CanSet() {
				held := reflect.New(field.Type().Elem())
				held.Elem().Set(field.Elem())
				field.Set(held)
			}
			field = field.Elem()
		}
		if !mayHoldActorWrite(field.Type()) {
			continue
		}
		w.fields(field, path, append(ancestors[:len(ancestors):len(ancestors)], field), taken)
	}
}

// jsonName is the member name encoding/json gives field and whether its tag named it.
func jsonName(field reflect.StructField) (string, bool) {
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	if name == "" {
		return field.Name, false
	}
	return name, true
}

// actors visits the actor or actors the field of entry holds: the collecting walk lists each
// session actor with the time of its write and its issue, and the applying walk sets the run of
// each listed one that has one. A *Actor and a []Actor are copied before a run is set in them, as
// the answer may share them with another value: a block's node gives MadeBy and ChangedBy one
// authors slice with two times.
func (w *runWalk) actors(holder reflect.Value, field reflect.StructField, entry *actorWrite, path string, ancestors []reflect.Value) {
	at, ok := timeOf(holder.FieldByName(entry.at))
	if !ok {
		return
	}
	value := holder.FieldByName(field.Name)
	switch field.Type {
	case actorType:
		if run := w.visit(value, at, entry, holder, path, ancestors); run != nil {
			value.FieldByName("Run").Set(reflect.ValueOf(run))
		}
	case actorPtrType:
		if value.IsNil() {
			return
		}
		if run := w.visit(value.Elem(), at, entry, holder, path, ancestors); run != nil && value.CanSet() {
			held := *value.Interface().(*model.Actor)
			held.Run = run
			value.Set(reflect.ValueOf(&held))
		}
	case actorSliceType:
		copied := false
		for index := range value.Len() {
			member := path
			if w.paths {
				member += "/" + strconv.Itoa(index)
			}
			run := w.visit(value.Index(index), at, entry, holder, member, ancestors)
			if run == nil {
				continue
			}
			if !copied && value.CanSet() {
				held := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
				reflect.Copy(held, value)
				value.Set(held)
				copied = true
			}
			value.Index(index).FieldByName("Run").Set(reflect.ValueOf(run))
		}
	}
}

// visit lists the actor the value holds, in the collecting walk, where it is a session actor with
// a write on an issue; in the applying walk it takes the run the collecting walk's list gave that
// site, nil for none. Both walks decide which actors are sites by the same test on the same
// values, so they number them alike.
func (w *runWalk) visit(actor reflect.Value, at time.Time, entry *actorWrite, holder reflect.Value, path string, ancestors []reflect.Value) *model.ActorRun {
	id := actor.FieldByName("ID").String()
	if actor.FieldByName("Kind").String() != "session" || id == "" {
		return nil
	}
	issue := w.issueOf(entry, holder, ancestors)
	if issue == "" {
		return nil
	}
	if !w.apply {
		w.sites = append(w.sites, actorSite{id: id, at: at, issue: issue, path: path})
		return nil
	}
	run := w.runs[w.next]
	w.next++
	return run
}

// issueOf is the issue of the write the actor of entry made: the field of its own struct, else
// the field of the nearest enclosing struct the entry names, else, for an entry that names the
// route's issue, the route's. An entry naming none of these gives no issue.
func (w *runWalk) issueOf(entry *actorWrite, holder reflect.Value, ancestors []reflect.Value) string {
	if entry.issue.own != "" {
		return stringAt(holder, entry.issue.own)
	}
	for index := len(ancestors) - 1; index >= 0; index-- {
		for _, enclosing := range entry.issue.enclosing {
			if found, ok := embeddedOf(ancestors[index], enclosing.holder); ok {
				return stringAt(found, enclosing.path)
			}
		}
	}
	if entry.issue.route && w.routeIssue != nil {
		return w.routeIssue()
	}
	return ""
}

// embeddedOf is v when it is a struct of type t, and else the struct of type t that v embeds, at
// any depth.
func embeddedOf(v reflect.Value, t reflect.Type) (reflect.Value, bool) {
	if v.Type() == t {
		return v, true
	}
	for index := range v.NumField() {
		field := v.Type().Field(index)
		if !field.Anonymous {
			continue
		}
		member := v.Field(index)
		if member.Kind() == reflect.Pointer {
			if member.IsNil() {
				continue
			}
			member = member.Elem()
		}
		if member.Kind() != reflect.Struct {
			continue
		}
		if found, ok := embeddedOf(member, t); ok {
			return found, true
		}
	}
	return reflect.Value{}, false
}

// stringAt is the string (or *string) at the dotted path in v, "" where a pointer on the way is
// nil.
func stringAt(v reflect.Value, path string) string {
	for _, segment := range strings.Split(path, ".") {
		for v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return ""
			}
			v = v.Elem()
		}
		if v.Kind() != reflect.Struct {
			return ""
		}
		v = v.FieldByName(segment)
		if !v.IsValid() {
			return ""
		}
	}
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return ""
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.String {
		return ""
	}
	return v.String()
}

// timeOf is the time a field holds: a time.Time, a *time.Time, or a string or *string spelling one
// in RFC 3339. A field that holds none names no write.
func timeOf(v reflect.Value) (time.Time, bool) {
	if !v.IsValid() {
		return time.Time{}, false
	}
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return time.Time{}, false
		}
		v = v.Elem()
	}
	switch {
	case v.Type() == actorTimeType:
		at := v.Interface().(time.Time)
		return at, !at.IsZero()
	case v.Kind() == reflect.String:
		at, err := time.Parse(time.RFC3339Nano, v.String())
		return at, err == nil
	}
	return time.Time{}, false
}

// matchRun is the run of issue that holds the write of session at at: the one run whose record
// names the session and whose start and end hold the time, both inclusive. A run still open
// names no session (the daemon records the session when the run ends), so it never matches; none
// or two or more matches give nil.
func matchRun(records map[string]workflowstore.IssueRuns, issue, session string, at time.Time) *model.ActorRun {
	var found *workflowstore.Step
	for index := range records[issue].Steps {
		step := &records[issue].Steps[index]
		if step.Session != session || step.StartedAt == nil || step.EndedAt == nil ||
			at.Before(*step.StartedAt) || at.After(*step.EndedAt) {
			continue
		}
		if found != nil {
			return nil
		}
		found = step
	}
	if found == nil {
		return nil
	}
	return &model.ActorRun{ID: found.ID, Issue: issue, Model: found.Model}
}

// mergerRole and passedResult are the role and the result of the step run that merged a pull
// request, as the Legion daemon records it.
const (
	mergerRole   = "merger"
	passedResult = "passed"
)

// matchMergerRun is the run that merged issue's pull request at at, and its session: the one run
// of issue itself (not a child's) whose record has role merger, result passed and names its
// session, and whose start and end hold at, both bounds inclusive. None, or two or more, give nil.
func matchMergerRun(records map[string]workflowstore.IssueRuns, issue string, at time.Time) (*model.ActorRun, string) {
	var found *workflowstore.Step
	for index := range records[issue].Steps {
		step := &records[issue].Steps[index]
		if step.Role != mergerRole || step.Result != passedResult || step.Session == "" ||
			step.StartedAt == nil || step.EndedAt == nil || at.Before(*step.StartedAt) || at.After(*step.EndedAt) {
			continue
		}
		if found != nil {
			return nil, ""
		}
		found = step
	}
	if found == nil {
		return nil, ""
	}
	return &model.ActorRun{ID: found.ID, Issue: issue, Model: found.Model}, found.Session
}

// collectSites lists the session actors the answers hold, each with the time of its write and
// its issue, in the order they stand in the answers.
func collectSites(routeIssue func() string, paths bool, answers []any) []actorSite {
	walk := &runWalk{routeIssue: routeIssue, paths: paths}
	for _, answer := range answers {
		if target := settable(answer); target.IsValid() {
			walk.walk(target, "", nil)
		}
	}
	return walk.sites
}

// settable is the value answer points at, or the invalid value for an answer that holds no
// actor: a run is set through the pointer, so an answer is passed by pointer.
func settable(answer any) reflect.Value {
	v := reflect.ValueOf(answer)
	if v.Kind() != reflect.Pointer || v.IsNil() || !mayHoldActorWrite(v.Type().Elem()) {
		return reflect.Value{}
	}
	return v.Elem()
}

// applyRuns sets, in the answers, the runs of sites that records name, and the session of each
// bot's merge its merger run names, and does nothing where no site has a run.
func applyRuns(records map[string]workflowstore.IssueRuns, sites []actorSite, routeIssue func() string, answers []any) {
	runs := make([]*model.ActorRun, len(sites))
	sessions := make([]string, len(sites))
	matched := false
	for index, site := range sites {
		if site.merger {
			runs[index], sessions[index] = matchMergerRun(records, site.issue, site.at)
		} else {
			runs[index] = matchRun(records, site.issue, site.id, site.at)
		}
		if runs[index] != nil {
			matched = true
		}
	}
	if !matched {
		return
	}
	walk := &runWalk{routeIssue: routeIssue, apply: true, runs: runs, sessions: sessions}
	for _, answer := range answers {
		if target := settable(answer); target.IsValid() {
			walk.walk(target, "", nil)
		}
	}
}

// bindRuns binds the runs of the session actors the answers hold, each answer passed by pointer:
// the step records of every issue the actors' writes are on are read in one statement, and each
// actor that exactly one run matches gets that run (id, issue and model). issue is the route's
// issue, taken by the actors whose entry names it (a retraction's route is the issue that holds
// the check), "" for a route of no issue. An answer that holds no session actor of a write on an
// issue reads nothing.
//
// At a cut it binds nothing: step records keep no history, so each run the present answer would
// carry is left out of the answer and named in Dispatch-As-Of-Absent (asof.AbsentFields).
func (s *server) bindRuns(ctx context.Context, q queryer, issue string, answers ...any) error {
	return s.bind(ctx, q, func() string { return issue }, answers)
}

// bind is bindRuns for a route whose issue is read only when an actor takes it.
func (s *server) bind(ctx context.Context, q workflowstore.Queryer, routeIssue func() string, answers []any) error {
	noteBound(ctx)
	_, atCut := asof.CutFrom(ctx)
	sites := collectSites(routeIssue, atCut, answers)
	if atCut {
		leaveOutRuns(ctx, sites)
		return nil
	}
	if len(sites) == 0 {
		return nil
	}
	records, err := workflowstore.IssuesStepRuns(ctx, q, issuesOf(sites))
	if err != nil {
		return fmt.Errorf("bind the runs of an answer: %w", err)
	}
	applyRuns(records, sites, routeIssue, answers)
	return nil
}

// bindRunsFrom is bindRuns over the step records a handler read inside a statement it sends
// anyway (workflowstore.StepRunsJSON), so the answer costs no round trip of its own: the issue
// read selects them as one column of its row statement. A read at a cut reads none, and
// leaves the runs out as bindRuns does.
func bindRunsFrom(ctx context.Context, records map[string]workflowstore.IssueRuns, issue string, answers ...any) {
	noteBound(ctx)
	_, atCut := asof.CutFrom(ctx)
	routeIssue := func() string { return issue }
	sites := collectSites(routeIssue, atCut, answers)
	if atCut {
		leaveOutRuns(ctx, sites)
		return
	}
	applyRuns(records, sites, routeIssue, answers)
}

// runsDigest is the digest of the runs in records that can bind an actor: each ended run whose
// record names its session, by its issue, id, session, model, start and end, in the order the runs
// happened. An answer that is kept (listAnswers) or answered under an ETag, and that binds from
// records read in its validator's own statement (workflowstore.StepRunsJSON), folds it into that
// validator beside what else the answer is made of (commentListETag, eventFeedETag): a run's end
// record appends no event and moves no counter, so a validator without it would answer 304, or the
// kept bytes, with no run after the run ended. Records that hold no such run digest to "".
func runsDigest(records map[string]workflowstore.IssueRuns) string {
	hash := sha256.New()
	held := false
	for _, issue := range slices.Sorted(maps.Keys(records)) {
		for _, step := range records[issue].Steps {
			if step.Session == "" || step.StartedAt == nil || step.EndedAt == nil {
				continue
			}
			held = true
			_, _ = fmt.Fprintf(hash, "%q %q %q %q %d %d\n", issue, step.ID, step.Session, step.Model,
				step.StartedAt.UnixMicro(), step.EndedAt.UnixMicro())
		}
	}
	if !held {
		return ""
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// bindBody is body with the runs of its session actors bound, as WriteJSON binds a route's answer
// (bindAnswer): the values it holds are copied before a run is set in them (bindingTargets), so the
// caller's own keep none, and a body that can hold no actor of a write reads nothing. It answers
// body as it stood, rebuilt from its copies, when the read of the step records fails.
func (s *server) bindBody(ctx context.Context, q workflowstore.Queryer, routeIssue func() string, body any) (any, error) {
	targets, rebuild := bindingTargets(body)
	if len(targets) == 0 {
		return body, nil
	}
	err := s.bind(ctx, q, routeIssue, targets)
	return rebuild(), err
}

// issuesOf is the distinct issues of sites.
func issuesOf(sites []actorSite) []string {
	var issues []string
	seen := map[string]bool{}
	for _, site := range sites {
		if !seen[site.issue] {
			seen[site.issue] = true
			issues = append(issues, site.issue)
		}
	}
	return issues
}

// leaveOutRuns names, among the members the answer of a read at a cut leaves out, the run of each
// session actor of a write on an issue: the records at the cut keep no step history, so the
// answer cannot say which run the actor's write was made in. A run the table of the route holds no
// pointer for is not named (a route whose answer names none of them has no `run` member to
// hold), which TestEveryRunOfAnAnswerAtACutIsNamed keeps from happening for a route of kind
// answers. A bot's merge names no session at a cut, which reads no pull request.
func leaveOutRuns(ctx context.Context, sites []actorSite) {
	for _, site := range sites {
		if !site.merger {
			leaveOutHeld(ctx, site.path+"/run")
		}
	}
}

// answerBinder is the state of one request whose route answers an Actor: the request, the route,
// and whether a handler has bound the answer already. WriteJSON binds an answer that nothing has
// bound, once; a handler that must read the step records inside a statement of its own, or that
// answers through bytes it kept (a list answer), binds the answer itself and says so (noteBound).
type answerBinder struct {
	server   *server
	request  *http.Request
	route    apiRoute
	bound    bool
	issue    *string
	issueErr error
}

type binderKey struct{}

// noteBound records that a handler of the request has bound its answer.
func noteBound(ctx context.Context) {
	if binder, _ := ctx.Value(binderKey{}).(*answerBinder); binder != nil {
		binder.bound = true
	}
}

// bindingWriter is the writer a route that answers an Actor hands its handler: it carries the
// request's answerBinder, which WriteJSON finds through the writers wrapped around it (Unwrap).
type bindingWriter struct {
	http.ResponseWriter
	binder *answerBinder
}

func (w *bindingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// bindsAnswers wraps a route's handler for a route whose declared answers hold an Actor of a
// write, giving it the writer that binds its answer (WriteJSON).
func (s *server) bindsAnswers(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	if !routeAnswersActors(route) {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		binder := &answerBinder{server: s, route: route}
		r = r.WithContext(context.WithValue(r.Context(), binderKey{}, binder))
		binder.request = r
		next(&bindingWriter{ResponseWriter: w, binder: binder}, r)
	}
}

var answerActors sync.Map

// routeAnswersActors reports whether a body the route declares can hold an actor of a write.
func routeAnswersActors(route apiRoute) bool {
	key := route.Method + " " + route.Pattern
	if cached, ok := answerActors.Load(key); ok {
		return cached.(bool)
	}
	holds := false
	shape := route.shape()
	bodies := []any{shape.Response, shape.Advice}
	bodies = append(bodies, shape.OtherAdvice...)
	for _, answers := range [][]routeAnswer{shape.Also, shape.Refusals} {
		for _, answer := range answers {
			bodies = append(bodies, answer.Body, answer.Advice)
			bodies = append(bodies, answer.OtherAdvice...)
		}
	}
	for _, body := range bodies {
		if body != nil && mayHoldActorWrite(reflect.TypeOf(body)) {
			holds = true
		}
	}
	answerActors.Store(key, holds)
	return holds
}

// binderOf is the answerBinder of the request w answers, found through the writers wrapped
// around the one the route's wrapper handed the handler.
func binderOf(w http.ResponseWriter) *answerBinder {
	for w != nil {
		if bound, ok := w.(*bindingWriter); ok {
			return bound.binder
		}
		next, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = next.Unwrap()
	}
	return nil
}

// bindAnswer is the body of an answer with the runs of its session actors bound, for WriteJSON: a
// request whose route's wrapper installed an answerBinder, and whose handler has not bound the
// answer, binds it in one read of the step records (bindBody). A read of the step records that
// fails does not fail the answer: a write has committed, and a reader that finds no run is told
// what it is told for an open run, that none is recorded yet; the failure is logged.
func bindAnswer(w http.ResponseWriter, body any) any {
	binder := binderOf(w)
	if binder == nil || binder.bound || body == nil {
		return body
	}
	ctx := binder.request.Context()
	routeIssue := func() string {
		issue, err := binder.routeIssueOf(ctx)
		if err != nil {
			binder.issueErr = err
		}
		return issue
	}
	bound, err := binder.server.bindBody(ctx, binder.server.deps.Store.Pool, routeIssue, body)
	if err == nil {
		err = binder.issueErr
	}
	if err != nil {
		slog.WarnContext(ctx, "dispatch: the runs of an answer were not bound",
			"route", binder.route.Method+" "+binder.route.Pattern, "error", err)
	}
	return bound
}

// bindingTargets is pointers to copies of the values an answer body holds, and the function that
// rebuilds the body from them: the body of a write with advice is its payload and its advice.
func bindingTargets(body any) (targets []any, rebuild func() any) {
	copyOf := func(value any) any {
		if value == nil || !mayHoldActorWrite(reflect.TypeOf(value)) {
			return nil
		}
		held := reflect.New(reflect.TypeOf(value))
		held.Elem().Set(reflect.ValueOf(value))
		return held.Interface()
	}
	if response, ok := body.(advisedResponse); ok {
		payload, advice := copyOf(response.payload), copyOf(response.advice)
		for _, target := range []any{payload, advice} {
			if target != nil {
				targets = append(targets, target)
			}
		}
		return targets, func() any {
			if payload != nil {
				response.payload = reflect.ValueOf(payload).Elem().Interface()
			}
			if advice != nil {
				response.advice = reflect.ValueOf(advice).Elem().Interface()
			}
			return response
		}
	}
	target := copyOf(body)
	if target == nil {
		return nil, nil
	}
	return []any{target}, func() any { return reflect.ValueOf(target).Elem().Interface() }
}

// routeIssueOf is the issue of the route a request is answered on, resolved on the first actor
// whose entry names it: the key in /issues/{key}, and, for a route on a document, a comment, an ask
// or a message, the issue that object is on, read in one statement. A route on neither, a
// project's, a session's or none, has no issue.
func (b *answerBinder) routeIssueOf(ctx context.Context) (string, error) {
	if b.issue != nil {
		return *b.issue, nil
	}
	issue, err := b.server.issueOfRoute(ctx, b.request, b.route.Pattern)
	if err != nil {
		return "", err
	}
	b.issue = &issue
	return issue, nil
}

// issueOfRoute is the issue the route pattern's resource is on: an issue's key from the path, or
// the issue key a document, comment, ask or message of the path carries.
func (s *server) issueOfRoute(ctx context.Context, r *http.Request, pattern string) (string, error) {
	path := strings.TrimPrefix(strings.TrimPrefix(pattern, "/api/v1"), "/api/v2")
	switch {
	case strings.HasPrefix(path, "/issues/{key}"):
		return r.PathValue("key"), nil
	case strings.HasPrefix(path, "/artifacts/{id}"):
		return s.issueKeyFrom(ctx, `select issue_key from artifacts where id = $1::uuid`, r.PathValue("id"))
	case strings.HasPrefix(path, "/comments/{id}"):
		return s.issueKeyFrom(ctx, `select issue_key from comments where id = $1::uuid`, r.PathValue("id"))
	case strings.HasPrefix(path, "/asks/{id}"):
		return s.issueKeyFrom(ctx, `select issue_key from asks where id = $1::uuid`, r.PathValue("id"))
	case strings.HasPrefix(path, "/messages/{id}"):
		return s.issueKeyFrom(ctx, `select issue_key from messages where id = $1::uuid`, r.PathValue("id"))
	case strings.HasPrefix(path, "/results/{id}"):
		return s.issueKeyFrom(ctx, `select check_issue_key from check_results where id = $1::uuid`, r.PathValue("id"))
	}
	return "", nil
}

func (s *server) issueKeyFrom(ctx context.Context, statement, id string) (string, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, statement, id)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var issue *string
	if rows.Next() {
		if err := rows.Scan(&issue); err != nil {
			return "", err
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if issue == nil {
		return "", nil
	}
	return *issue, nil
}

// clearBodyRuns clears the Run of every Actor the decoded request body holds: a run is a fact of
// an answer, which the server sets and never reads from a body. It is the body's own value that
// is cleared, so nothing stored from it can carry one (Recorded drops it too).
func clearBodyRuns(value any) {
	v := reflect.ValueOf(value)
	if v.Kind() != reflect.Pointer || v.IsNil() || !holdsActor(v.Type().Elem()) {
		return
	}
	clearRuns(v.Elem())
}

func clearRuns(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() && holdsActor(v.Type().Elem()) {
			clearRuns(v.Elem())
		}
	case reflect.Slice, reflect.Array:
		if holdsActor(v.Type().Elem()) {
			for index := range v.Len() {
				clearRuns(v.Index(index))
			}
		}
	case reflect.Struct:
		if v.Type() == actorType {
			if v.CanSet() {
				v.FieldByName("Run").SetZero()
			}
			return
		}
		for index := range v.NumField() {
			field := v.Type().Field(index)
			if (field.IsExported() || field.Anonymous) && field.Tag.Get("json") != "-" && holdsActor(field.Type) {
				clearRuns(v.Field(index))
			}
		}
	}
}

// holdsActor reports whether a value of type t can hold a model.Actor through its struct fields,
// pointers, slices and arrays.
func holdsActor(t reflect.Type) bool {
	if cached, ok := actorHolders.Load(t); ok {
		return cached.(bool)
	}
	held := holdsActorIn(t, map[reflect.Type]bool{})
	actorHolders.Store(t, held)
	return held
}

func holdsActorIn(t reflect.Type, visiting map[reflect.Type]bool) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return holdsActorIn(t.Elem(), visiting)
	case reflect.Struct:
		if t == actorType {
			return true
		}
		if visiting[t] {
			return false
		}
		visiting[t] = true
		for index := range t.NumField() {
			field := t.Field(index)
			if (field.IsExported() || field.Anonymous) && field.Tag.Get("json") != "-" && holdsActorIn(field.Type, visiting) {
				return true
			}
		}
	}
	return false
}
