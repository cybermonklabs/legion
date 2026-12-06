package api

//ci:reads packages/contracts/fixtures/live/* TestEveryListOfEveryLiveKindNamesItsIDField

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"
)

// liveListFixtures is, for each view kind whose body holds a list, the frames of it that
// TestTheLiveFixturesAreWhatTheDiffWrites writes to packages/contracts/fixtures/live: its
// snapshots and its delta, which the contracts' and the web app's tests read.
var liveListFixtures = map[string][]string{
	deliveryLiveTimeline:       {"snapshot.json", "delta.json", "after.json"},
	agentsLiveView:             {"agents_snapshot.json", "agents_delta.json", "agents_after.json"},
	credentialRequestsLiveView: {"credential_requests_snapshot.json", "credential_requests_delta.json", "credential_requests_after.json"},
	inboxLiveView:              {"inbox_snapshot.json", "inbox_delta.json", "inbox_after.json"},
}

// TestEveryListOfEveryLiveKindNamesItsIDField: a page merges each list of a view by the field
// its items are keyed by, and the server revises and diffs them by the same field
// (deliveryLiveClasses.idField). A list keyed by a field its items do not write is refused at
// every encode, and one whose frames hold an item without it leaves a page holding a row no
// delta can reach, so each list of each kind names a field its items write, every id field the
// classes name is one of the kind's lists, and every item of the kind's frames holds its field.
func TestEveryListOfEveryLiveKindNamesItsIDField(t *testing.T) {
	t.Parallel()
	for kind, classes := range everyLiveKind(t) {
		for list := range classes.ids {
			if !slices.Contains(classes.lists, list) {
				t.Errorf("%s: ids names %q, which is none of its lists %v", kind, list, classes.lists)
			}
		}
		if len(classes.lists) == 0 {
			continue
		}
		fields := map[string]reflect.Type{}
		for _, field := range liveJSONFields(classes.body) {
			fields[field.name] = field.typ
		}
		for _, list := range classes.lists {
			typ := fields[list]
			if typ == nil || typ.Kind() != reflect.Slice || typ.Elem().Kind() != reflect.Struct {
				t.Errorf("%s: list %q is %v, want a slice of structs", kind, list, typ)
				continue
			}
			id := classes.idField(list)
			if !slices.ContainsFunc(liveJSONFields(typ.Elem()), func(f liveJSONField) bool { return f.name == id }) {
				t.Errorf("%s: list %q is keyed by %q, which its items do not write", kind, list, id)
			}
		}
		names, held := liveListFixtures[kind]
		if !held {
			t.Errorf("%s: its body holds lists %v and no fixture holds a frame of it", kind, classes.lists)
			continue
		}
		for _, name := range names {
			var frame struct {
				Body  map[string]json.RawMessage `json:"body"`
				Items map[string]struct {
					Upsert []json.RawMessage `json:"upsert"`
				} `json:"items"`
			}
			if err := json.Unmarshal(readLiveFixture(t, name), &frame); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for _, list := range classes.lists {
				var items []json.RawMessage
				if raw, inBody := frame.Body[list]; inBody {
					if err := json.Unmarshal(raw, &items); err != nil {
						t.Fatalf("%s: body.%s: %v", name, list, err)
					}
				}
				items = append(items, frame.Items[list].Upsert...)
				for _, item := range items {
					var members map[string]json.RawMessage
					if err := json.Unmarshal(item, &members); err != nil {
						t.Fatalf("%s: an item of %s: %v", name, list, err)
					}
					if id, has := members[classes.idField(list)]; !has || string(id) == "null" {
						t.Errorf("%s: an item of %s has no %s: %s", name, list, classes.idField(list), item)
					}
				}
			}
		}
	}
}

// everyLiveKind is every view kind whose body encodeDeliveryBody encodes, by its classes: the
// delivery hub's (deliveryLiveKinds) and the list views' (listLiveKinds). A kind in both tables
// fails the test, since a subscription names one kind and one set of classes.
func everyLiveKind(t *testing.T) map[string]deliveryLiveClasses {
	t.Helper()
	kinds := maps.Clone(deliveryLiveKinds)
	for kind, classes := range listLiveKinds {
		if _, twice := kinds[kind]; twice {
			t.Fatalf("%s is both a delivery view kind and a list view kind", kind)
		}
		kinds[kind] = classes
	}
	return kinds
}
