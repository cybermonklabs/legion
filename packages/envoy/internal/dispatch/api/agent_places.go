package api

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// agentPlaces are the members that name an agent as plain text, by its id or by an address made of it, each with the
// JSON that a reader gets who may not see that agent. A member that holds an actor needs no place: redactHiddenActors
// finds it by its shape, as it finds the agent that acted for a person. TestEveryFieldThatCanNameAnAgentIsJudged holds
// the table to the types of the answers.
var agentPlaces = map[reflect.Type]map[string]string{
	reflect.TypeFor[artifactV2]():             {"session_id": `null`, "ref_key": `""`},
	reflect.TypeFor[model.Artifact]():         {"session_id": `null`, "ref_key": `""`},
	reflect.TypeFor[model.ReferenceMember]():  {"address": `""`},
	reflect.TypeFor[model.GraphNode]():        {"ref": `""`},
	reflect.TypeFor[model.NodeParent]():       {"ref": `""`},
	reflect.TypeFor[model.ChangedReference](): {"ref": `""`},
}

// placedAgent is a place of an encoded answer that tells of the agent id, and the JSON that a reader gets there who may
// not see that agent.
type placedAgent struct {
	id         string
	start, end int
	hidden     string
}

func blankAgentPlaces(encoded []byte, found []placedAgent, hides func(id string) bool) ([]byte, bool) {
	size := len(encoded)
	for _, place := range found {
		size += max(0, len(place.hidden)-(place.end-place.start))
	}
	var shown []byte
	at := 0
	for _, place := range found {
		if !hides(place.id) {
			continue
		}
		if shown == nil {
			shown = make([]byte, 0, size)
		}
		shown = append(append(shown, encoded[at:place.start]...), place.hidden...)
		at = place.end
	}
	if shown == nil {
		return encoded, false
	}
	return append(shown, encoded[at:]...), true
}

// placeMakers names the member that tells who made an object of the type. Whoever sends a file to an agent may write
// any id, and a hidden agent must read as one that does not exist, so what the reader made keeps the ids it names.
var placeMakers = map[reflect.Type]string{
	reflect.TypeFor[artifactV2]():            "created_by",
	reflect.TypeFor[model.Artifact]():        "created_by",
	reflect.TypeFor[model.ReferenceMember](): "artifact",
	reflect.TypeFor[model.GraphNode]():       "made_by",
}

var actorType = reflect.TypeFor[model.Actor]()

type answerMember struct {
	typ         reflect.Type
	hidden      string
	maker, deep bool
}

var answerMemberSets, agentPlaceHolders sync.Map

func answerMembers(t reflect.Type) map[string]answerMember {
	if cached, ok := answerMemberSets.Load(t); ok {
		return cached.(map[string]answerMember)
	}
	members := map[string]answerMember{}
	collectDeclaredMembers(t, func(owner reflect.Type, name string, field reflect.Type) {
		if _, shadows := members[name]; shadows && owner != t {
			return
		}
		members[name] = answerMember{
			typ: field, hidden: agentPlaces[owner][name], maker: placeMakers[owner] == name, deep: holdsAgentPlace(field),
		}
	})
	cached, _ := answerMemberSets.LoadOrStore(t, members)
	return cached.(map[string]answerMember)
}

func holdsAgentPlace(t reflect.Type) bool {
	if cached, ok := agentPlaceHolders.Load(t); ok {
		return cached.(bool)
	}
	holds := reachesAgentPlace(t, map[reflect.Type]bool{})
	agentPlaceHolders.Store(t, holds)
	return holds
}

func reachesAgentPlace(t reflect.Type, seen map[reflect.Type]bool) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return reachesAgentPlace(t.Elem(), seen)
	case reflect.Struct:
	default:
		return false
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	reaches := false
	collectDeclaredMembers(t, func(owner reflect.Type, name string, field reflect.Type) {
		reaches = reaches || agentPlaces[owner][name] != "" || reachesAgentPlace(field, seen)
	})
	return reaches
}

type agentPlaceFinder struct {
	decoder *jsontext.Decoder
	reader  model.Viewer
	found   []placedAgent
}

// findAgentPlaces reads the places of an answer of type t, in their order. A value without a type, such as an event's
// payload or a document's tree, holds none.
func findAgentPlaces(encoded []byte, t reflect.Type, reader model.Viewer) ([]placedAgent, error) {
	if !holdsAgentPlace(t) {
		return nil, nil
	}
	finder := agentPlaceFinder{
		decoder: jsontext.NewDecoder(bytes.NewBuffer(encoded), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)),
		reader:  reader,
	}
	if _, err := finder.value(t); err != nil {
		return nil, fmt.Errorf("find the agents that an answer names: %w", err)
	}
	return finder.found, nil
}

// value reads one value and answers the id of the actor that made it, where that is the reader.
func (f *agentPlaceFinder) value(t reflect.Type) (string, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch kind := f.decoder.PeekKind(); {
	case t == actorType:
		return f.actor()
	case kind == jsontext.KindBeginObject && (t.Kind() == reflect.Struct || t.Kind() == reflect.Map):
		return f.object(t)
	case kind == jsontext.KindBeginArray && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array):
		if _, err := f.decoder.ReadToken(); err != nil {
			return "", err
		}
		var own string
		for f.decoder.PeekKind() != jsontext.KindEndArray {
			made, err := f.value(t.Elem())
			if err != nil {
				return "", err
			}
			if own == "" {
				own = made
			}
		}
		_, err := f.decoder.ReadToken()
		return own, err
	}
	return "", f.decoder.SkipValue()
}

func (f *agentPlaceFinder) actor() (string, error) {
	encoded, err := f.decoder.ReadValue()
	if err != nil {
		return "", err
	}
	var actor model.Actor
	if err := json.Unmarshal(encoded, &actor); err != nil {
		return "", err
	}
	return readersOwnID(f.reader, actor), nil
}

// readersOwnID is the id under which reader wrote as actor, and empty where another wrote.
func readersOwnID(reader model.Viewer, actor model.Actor) string {
	byPerson := reader.Person != "" && (actor.Kind == "user" && actor.ID == reader.Person || deref(actor.Owner) == reader.Person)
	if byPerson || reader.Session != "" && actor.Kind == "session" && actor.ID == reader.Session {
		return actor.ID
	}
	return ""
}

func (f *agentPlaceFinder) object(t reflect.Type) (string, error) {
	if _, err := f.decoder.ReadToken(); err != nil {
		return "", err
	}
	var members map[string]answerMember
	if t.Kind() == reflect.Struct {
		members = answerMembers(t)
	}
	first, own := len(f.found), ""
	for f.decoder.PeekKind() != jsontext.KindEndObject {
		name, err := f.decoder.ReadValue()
		if err != nil {
			return "", err
		}
		var member answerMember
		if t.Kind() == reflect.Map {
			member = answerMember{typ: t.Elem(), deep: true}
		} else {
			member = members[string(name[1:len(name)-1])]
		}
		switch {
		case member.hidden != "":
			err = f.place(member.hidden)
		case member.maker:
			own, err = f.value(member.typ)
		case member.deep:
			_, err = f.value(member.typ)
		default:
			err = f.decoder.SkipValue()
		}
		if err != nil {
			return "", err
		}
	}
	if own != "" {
		// An agent that the reader writes through did not have to be told its own id by the reader.
		others := func(place placedAgent) bool { return place.id != own }
		f.found = append(f.found[:first], slices.DeleteFunc(f.found[first:], others)...)
	}
	_, err := f.decoder.ReadToken()
	return own, err
}

func (f *agentPlaceFinder) place(hidden string) error {
	value, err := f.decoder.ReadValue()
	if err != nil {
		return err
	}
	if id := agentNamedBy(value); id != "" {
		end := int(f.decoder.InputOffset())
		f.found = append(f.found, placedAgent{id: id, start: end - len(value), end: end, hidden: hidden})
	}
	return nil
}

// agentNamedBy reads the agent out of a session's id, a conversation file's key or its address. Any other address, and
// any other text with a slash, which no session's id holds, names something else.
func agentNamedBy(value jsontext.Value) string {
	if value.Kind() != jsontext.KindString {
		return ""
	}
	unquoted, err := jsontext.AppendUnquote(nil, value)
	if err != nil {
		return ""
	}
	key, address := strings.CutPrefix(string(unquoted), "dispatch://")
	if file, found := strings.CutPrefix(key, "agent/"); found {
		id, _, _ := strings.Cut(file, "/")
		return id
	}
	if address || strings.Contains(key, "/") {
		return ""
	}
	return key
}

// answerTypes are the types that the route of ctx declares for an answer of this status.
func answerTypes(ctx context.Context, status int) []reflect.Type {
	route, mounted := mountedRoute(ctx)
	if !mounted {
		return nil
	}
	shape := route.shape()
	var types []reflect.Type
	if shape.Response != nil && status == shape.Status {
		types = append(types, reflect.TypeOf(shape.Response))
	}
	for _, answer := range shape.Also {
		if answer.Body != nil && status == answer.Status {
			types = append(types, reflect.TypeOf(answer.Body))
		}
	}
	return types
}

func namesPlacedAgents(ctx context.Context, status int) bool {
	return slices.ContainsFunc(answerTypes(ctx, status), holdsAgentPlace)
}

// hidePlacedAgents blanks each place of an answer whose agent its reader may not see. An agent that the request's path
// names stays, or the answer would tell it from one that does not exist.
func (s *server) hidePlacedAgents(ctx context.Context, r *http.Request, status int, encoded []byte) ([]byte, bool, error) {
	if !viewerHidesRows(ctx) {
		return encoded, false, nil
	}
	viewer := viewerOrNobody(ctx, true)
	var found []placedAgent
	for _, t := range answerTypes(ctx, status) {
		var err error
		if found, err = findAgentPlaces(encoded, t, viewer); err != nil {
			return nil, false, err
		}
		if len(found) > 0 {
			break
		}
	}
	if len(found) == 0 {
		return encoded, false, nil
	}
	named := make([]contracts.DispatchWorkflowActor, len(found))
	for index, place := range found {
		named[index] = contracts.DispatchWorkflowActor{Kind: "session", ID: place.id}
	}
	hides, err := hiddenAgents(ctx, s.deps.Store.Pool, viewer, named)
	if err != nil {
		return nil, false, err
	}
	typed := r.PathValue("session_id")
	shown, blanked := blankAgentPlaces(encoded, found, func(id string) bool {
		return id != typed && hides(contracts.DispatchWorkflowActor{Kind: "session", ID: id})
	})
	return shown, blanked, nil
}

var changedReferences = reflect.TypeFor[[]model.ChangedReference]()

// changedFilesOfAgents are the conversation files among the references that an event's payload says it changed.
func changedFilesOfAgents(payload json.RawMessage) ([]placedAgent, error) {
	if !bytes.Contains(payload, referencesChangedPrefix) || !bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return nil, nil
	}
	var changed struct {
		References json.RawMessage `json:"references_changed"`
	}
	if err := json.Unmarshal(payload, &changed); err != nil || len(changed.References) == 0 {
		return nil, err
	}
	return findAgentPlaces(changed.References, changedReferences, model.Viewer{})
}

// hideChangedFiles blanks the address of each such file whose agent the reader may not see. Where the reader wrote the
// event, they wrote the address too.
func (reader eventReader) hideChangedFiles(event *model.Event, fields map[string]json.RawMessage) (bool, error) {
	raw := fields[model.ReferencesChangedKey]
	if len(raw) == 0 {
		return false, nil
	}
	files, err := findAgentPlaces(raw, changedReferences, reader.viewer)
	if err != nil {
		return false, err
	}
	own := readersOwnID(reader.viewer, event.Actor)
	shown, hidden := blankAgentPlaces(raw, files, func(id string) bool {
		return reader.agents.hides(contracts.DispatchWorkflowActor{Kind: "session", ID: id}) && (own == "" || own == id)
	})
	if hidden {
		fields[model.ReferencesChangedKey] = shown
	}
	return hidden, nil
}
