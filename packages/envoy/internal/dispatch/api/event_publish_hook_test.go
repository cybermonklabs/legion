package api

//ci:reads packages/contracts/fixtures/event-payloads.json TestTheEventPublishHook publishes the payload of each event type that the fixture holds

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The hook's two paths: its /api/v2 form (testHookRoutes) and its /api/v1 declaration.
var publishHookPaths = []string{"/api/v2/_test/events/publish", "/api/v1/events/_test/publish"}

// publishedEvent is what the hook answers: the event it appended.
type publishedEvent struct {
	ID   int64  `json:"id"`
	Seq  int    `json:"seq"`
	Type string `json:"type"`
}

// hookOwnerlessTypes are the types the broker appends with no owner (events.EventOwnerKey): a
// priority's write, a late document index's publication and a viewer's state on one session. The
// hook takes no owner for them.
var hookOwnerlessTypes = map[string]bool{
	"priority.updated":         true,
	"references.published":     true,
	"user_agent_state.updated": true,
}

// hookMessageTypes are the message events, which messageEvent appends on the message's issue, or
// with no owner for a message on no issue.
var hookMessageTypes = map[string]bool{
	"message.accepted":  true,
	"message.answered":  true,
	"message.created":   true,
	"message.deleted":   true,
	"message.delivery":  true,
	"message.edited":    true,
	"message.withdrawn": true,
}

// hookProjectOwnedTypes are the types whose writers append them on a project: the architecture
// importer, the project and settings routes, and a viewer's issue and thread state. The removed
// repository-project writer used a project too.
var hookProjectOwnedTypes = map[string]bool{
	"architecture.sync_failed":                  true,
	"architecture.synced":                       true,
	"project.access_changed":                    true,
	"project.controller_changed":                true,
	"project.created":                           true,
	"project.updated":                           true,
	"settings.architecture_source.updated":      true,
	"settings.project_default_assignee.updated": true,
	"settings.repo_project.updated":             true,
	"settings.spec_source.updated":              true,
	"user_state.updated":                        true,
	"user_thread_state.updated":                 true,
}

// hookIssueOwnedTypes are the types whose writers append them on an issue, or on a document that
// an issue owns (ownerForArtifact, documentAskEvent). role.undelivered copies its source event's
// owner, so its row here publishes on the issue and its own row publishes on both.
var hookIssueOwnedTypes = map[string]bool{
	"artifact.approved":                      true,
	"artifact.changes_requested":             true,
	"artifact.created":                       true,
	"artifact.human_edited":                  true,
	"artifact.removed":                       true,
	"artifact.renamed":                       true,
	"artifact.restored":                      true,
	"artifact.version":                       true,
	"ask.anchor_refreshed":                   true,
	"ask.answered":                           true,
	"ask.asked_of":                           true,
	"ask.edited":                             true,
	"ask.follower_added":                     true,
	"ask.follower_removed":                   true,
	"ask.handed_back":                        true,
	"ask.opened":                             true,
	"ask.resolved":                           true,
	"ask.rewrite_failed":                     true,
	"ask.rewriting":                          true,
	"block.invalid":                          true,
	"block.repaired":                         true,
	"child.added":                            true,
	"child.removed":                          true,
	"child.status":                           true,
	"comment.anchor_refreshed":               true,
	"comment.answered":                       true,
	"comment.created":                        true,
	"comment.deleted":                        true,
	"comment.delivery":                       true,
	"comment.edited":                         true,
	"comment.reopened":                       true,
	"comment.resolved":                       true,
	"decision.kept":                          true,
	"deploy.recorded":                        true,
	"document.retired":                       true,
	"handoff.recorded":                       true,
	"issue.claimed":                          true,
	"issue.closed":                           true,
	"issue.created":                          true,
	"issue.deployed":                         true,
	"issue.pull_request_attribution_changed": true,
	"issue.pull_request_closed":              true,
	"issue.released":                         true,
	"issue.role_holders_changed":             true,
	"issue.updated":                          true,
	"result.recorded":                        true,
	"result.retracted":                       true,
	"role.undelivered":                       true,
	"subscription.remove_requested":          true,
	"subscription.removed":                   true,
	"suggestion.accepted":                    true,
	"suggestion.rejected":                    true,
	"thread.follower_added":                  true,
	"thread.follower_removed":                true,
}

// hookOwnerOf is the owner the first row publishes eventType with payload on: none for a type the
// broker appends with no owner, the issue a message event's payload names (none where it names
// none), as messageEvent appends it, and the project or the issue its writers append it on. A
// type none of these lists names fails the test.
func hookOwnerOf(t *testing.T, eventType string, payload json.RawMessage, issue, project string) map[string]string {
	t.Helper()
	switch {
	case hookOwnerlessTypes[eventType]:
		return nil
	case hookMessageTypes[eventType]:
		var message struct {
			IssueKey *string `json:"issue_key"`
		}
		if err := json.Unmarshal(payload, &message); err != nil {
			t.Fatalf("decode the %s payload %s: %v", eventType, payload, err)
		}
		if message.IssueKey == nil {
			return nil
		}
		return map[string]string{"issue": *message.IssueKey}
	case hookProjectOwnedTypes[eventType]:
		return map[string]string{"project": project}
	case hookIssueOwnedTypes[eventType]:
		return map[string]string{"issue": issue}
	}
	t.Fatalf("hookOwnerOf names no owner for %s: add it to the list of the writers' owner kind", eventType)
	return nil
}

// eventPayloadFixture is one entry of packages/contracts/fixtures/event-payloads.json: a payload of
// one event type that the type's contract reads, and where the payload came from.
type eventPayloadFixture struct {
	Type    string          `json:"type"`
	Source  string          `json:"source"`
	Payload json.RawMessage `json:"payload"`
}

// eventPayloadFixtures is the fixture's payloads by type. It fails t for an entry whose type is no
// type of contracts.DispatchEventTypes and for a second entry of one type; a type with no entry is
// the first row's to name.
func eventPayloadFixtures(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "event-payloads.json"))
	if err != nil {
		t.Fatalf("read the event payload fixture: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var entries []eventPayloadFixture
	if err := decoder.Decode(&entries); err != nil {
		t.Fatalf("decode the event payload fixture: %v", err)
	}
	payloads := make(map[string]json.RawMessage, len(entries))
	for _, entry := range entries {
		if _, known := slices.BinarySearch(contracts.DispatchEventTypes, entry.Type); !known {
			t.Errorf("the event payload fixture holds %q, which is no type of contracts.DispatchEventTypes", entry.Type)
		}
		if _, repeated := payloads[entry.Type]; repeated {
			t.Errorf("the event payload fixture holds %s twice", entry.Type)
		}
		payloads[entry.Type] = entry.Payload
	}
	return payloads
}

// publishBody is the hook's body: the type, the owner (nil for none) and the payload.
func publishBody(eventType string, owner map[string]string, payload json.RawMessage) map[string]any {
	body := map[string]any{"type": eventType, "payload": payload}
	for member, key := range owner {
		body[member] = key
	}
	return body
}

// publishHook posts body to the hook at path as alice.
func publishHook(t *testing.T, handler http.Handler, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
}

// requirePublished is the event the hook answered a 200 with, failing t on any other answer.
func requirePublished(t *testing.T, path string, response *httptest.ResponseRecorder) publishedEvent {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("POST %s: status=%d body=%s, want 200", path, response.Code, response.Body.String())
	}
	return decodeBody[publishedEvent](t, response)
}

// requireHookRefusal fails t unless the hook at path refuses body with status and code, and, where
// names is given, with an error that names it.
func requireHookRefusal(t *testing.T, handler http.Handler, path string, body map[string]any, status int, code, names string) {
	t.Helper()
	// The body by every member but its payload, which the failure need not print whole.
	called := fmt.Sprintf("POST %s type=%v issue=%v project=%v", path, body["type"], body["issue"], body["project"])
	response := publishHook(t, handler, path, body)
	if response.Code != status {
		t.Errorf("%s: status=%d body=%s, want %d %s", called, response.Code, response.Body.String(), status, code)
		return
	}
	got, text := refusalOf(t, response)
	if got != code || !strings.Contains(text, names) {
		t.Errorf("%s: %s %q, want %s naming %q", called, got, text, code, names)
	}
}

// eventLogCount is how many rows the event log holds.
func eventLogCount(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events`).Scan(&count); err != nil {
		t.Fatalf("count the events: %v", err)
	}
	return count
}

// jsonValue decodes raw with each number kept as written.
func jsonValue(t *testing.T, raw []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return value
}

// withMember is payload with member set to value.
func withMember(t *testing.T, payload json.RawMessage, member string, value any) json.RawMessage {
	t.Helper()
	object, ok := jsonValue(t, payload).(map[string]any)
	if !ok {
		t.Fatalf("the payload %s is no object", payload)
	}
	object[member] = value
	encoded, err := json.Marshal(object)
	if err != nil {
		t.Fatalf("encode the payload with %s: %v", member, err)
	}
	return encoded
}

// jsonHolds is "" when got holds want, and else the path of the first value it does not hold and
// what it holds there. An object of got may carry members that want does not (a read adds some:
// the ids of an ask event's options, attachAskEventFields), and skip names the paths whose value a
// read sets itself.
func jsonHolds(path string, want, got any, skip map[string]bool) string {
	switch want := want.(type) {
	case map[string]any:
		object, ok := got.(map[string]any)
		if !ok {
			return fmt.Sprintf("%s holds %v, want an object", path, got)
		}
		for _, name := range slices.Sorted(maps.Keys(want)) {
			member := path + "/" + name
			if skip[member] {
				continue
			}
			value, held := object[name]
			if !held {
				return member + " is absent"
			}
			if difference := jsonHolds(member, want[name], value, skip); difference != "" {
				return difference
			}
		}
		return ""
	case []any:
		list, ok := got.([]any)
		if !ok || len(list) != len(want) {
			return fmt.Sprintf("%s holds %v, want %d items", path, got, len(want))
		}
		for index := range want {
			if difference := jsonHolds(path+"/"+strconv.Itoa(index), want[index], list[index], skip); difference != "" {
				return difference
			}
		}
		return ""
	case json.Number:
		number, ok := got.(json.Number)
		if !ok || !jsonNumbersEqual(want, number) {
			return fmt.Sprintf("%s holds %v, want %v", path, got, want)
		}
		return ""
	}
	if !reflect.DeepEqual(want, got) {
		return fmt.Sprintf("%s holds %#v, want %#v", path, got, want)
	}
	return ""
}

// jsonNumbersEqual is whether two JSON numbers are one value, however each is written.
func jsonNumbersEqual(a, b json.Number) bool {
	if a == b {
		return true
	}
	x, xOK := new(big.Rat).SetString(string(a))
	y, yOK := new(big.Rat).SetString(string(b))
	return xOK && yOK && x.Cmp(y) == 0
}

// payloadNamingAsk is payload with its id replaced by ask. The payload of an ask event is the whole
// ask, and every read of such an event reads the first event of the ask that its id names
// (attachAskEventFields, applyOpenedEventIDs), so the id must be that of an ask the log holds an
// event of: the ask the rig opened.
func payloadNamingAsk(t *testing.T, payload json.RawMessage, ask string) json.RawMessage {
	t.Helper()
	return withMember(t, payload, "id", ask)
}

// askReadMembers are the members of an ask event's payload that every read of it sets from the
// ask's own rows, whatever the event stored: the ask's first event, its count of referrers and its
// part revision (attachAskEventFields), and the documents its anchor and its approval name, as
// they are now (attachAskDocumentArtifacts).
var askReadMembers = map[string]bool{
	"/opened_event_id":     true,
	"/referenced_by_count": true,
	"/revision":            true,
	"/anchor_artifact":     true,
	"/approval_artifact":   true,
}

// awaitFeedEvent reads the events of client's subscription "events" until the one whose id the
// hook answered. An event of the rig's own writes before it is passed over, and one the feed
// already carried fails t.
func awaitFeedEvent(t *testing.T, client *socketClient, id int64, received map[int64]feedEvent) feedEvent {
	t.Helper()
	for range maxLiveReplay {
		_, event := nextEvent(t, client, "events")
		if event.ID == id {
			return event
		}
		if _, again := received[event.ID]; again {
			t.Fatalf("the feed carried event %d (%s) a second time, waiting for event %d", event.ID, event.Type, id)
		}
	}
	t.Fatalf("event %d did not reach the feed within %d events", id, maxLiveReplay)
	return feedEvent{}
}

// rowDigest is one row of a table: the md5 of its row_to_json, and the md5 of the row without the
// owner's bookkeeping columns (ownerBookkeeping).
type rowDigest struct {
	whole, withoutBookkeeping string
}

// ownerBookkeeping are the columns the broker's insert of an event also writes on the event's
// owner row, in the same statement (events/broker.go, QueueAppendWithLogins).
var ownerBookkeeping = []string{"last_seq", "last_event_at", "last_event_at_seq", "updated_at"}

// publicRowDigests is every row of every table of schema public, by table and then by the row's
// key: the JSON array of its primary key's columns, or, for a table with no primary key, the md5
// of the row itself, numbered where two rows are equal.
func publicRowDigests(t *testing.T, database *store.Store) map[string]map[string]rowDigest {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select c.relname::text,
			coalesce(array_agg(a.attname::text order by k.ord) filter (where a.attname is not null), '{}')
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		left join pg_index i on i.indrelid = c.oid and i.indisprimary
		left join lateral unnest(i.indkey) with ordinality as k(attnum, ord) on true
		left join pg_attribute a on a.attrelid = c.oid and a.attnum = k.attnum
		where n.nspname = 'public' and c.relkind in ('r', 'p') and not c.relispartition
		group by c.relname
		order by c.relname
	`)
	if err != nil {
		t.Fatalf("list the tables of schema public: %v", err)
	}
	type table struct {
		name string
		key  []string
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (table, error) {
		var read table
		err := row.Scan(&read.name, &read.key)
		return read, err
	})
	if err != nil {
		t.Fatalf("read the tables of schema public: %v", err)
	}
	if len(tables) == 0 {
		t.Fatal("schema public holds no table, so a digest of it proves nothing")
	}
	digests := make(map[string]map[string]rowDigest, len(tables))
	for _, read := range tables {
		key, order := "md5(row_to_json(t)::text)", "1"
		if len(read.key) > 0 {
			columns := make([]string, len(read.key))
			for index, column := range read.key {
				columns[index] = "t." + pgx.Identifier{column}.Sanitize()
			}
			key, order = "json_build_array("+strings.Join(columns, ", ")+")::text", strings.Join(columns, ", ")
		}
		rows, err := database.Pool.Query(ctx, fmt.Sprintf(
			`select %s, md5(row_to_json(t)::text), md5((to_jsonb(t) - $1::text[])::text) from %s t order by %s`,
			key, pgx.Identifier{"public", read.name}.Sanitize(), order), ownerBookkeeping)
		if err != nil {
			t.Fatalf("digest the rows of %s: %v", read.name, err)
		}
		table := map[string]rowDigest{}
		var rowKey string
		var digest rowDigest
		if _, err := pgx.ForEachRow(rows, []any{&rowKey, &digest.whole, &digest.withoutBookkeeping}, func() error {
			named := rowKey
			for copies := 2; ; copies++ {
				if _, taken := table[named]; !taken {
					break
				}
				named = rowKey + "#" + strconv.Itoa(copies)
			}
			table[named] = digest
			return nil
		}); err != nil {
			t.Fatalf("digest the rows of %s: %v", read.name, err)
		}
		digests[read.name] = table
	}
	return digests
}

// publishWrites is what one publish writes beside its event, which rowChanges passes over: the
// event's own row, the owner's row, whose bookkeeping columns the insert writes, and the display
// trees s.publish stores for the event's texts.
type publishWrites struct {
	event      int64
	ownerTable string
	ownerKey   string
	// trees holds the sum, as row_to_json writes a bytea, and the mode of each display tree.
	trees map[[2]string]bool
}

// displayTreesOf is each display tree key s.publish stores for an event of eventType with
// payload (storeEventDisplayTrees): the sum of each text, as row_to_json writes a bytea, and the
// mode it is read in.
func displayTreesOf(eventType string, payload json.RawMessage) map[[2]string]bool {
	keys := map[[2]string]bool{}
	for _, text := range eventDisplayTexts(nil, model.Event{Type: eventType, Payload: payload}) {
		sum := pmdoc.TextSum(text.Text)
		keys[[2]string{`\x` + hex.EncodeToString(sum[:]), strconv.Itoa(int(text.Mode))}] = true
	}
	return keys
}

// rowChanges names, sorted, every row of every table that differs between two digests: added,
// removed, or changed in any value, but the rows and columns writes says the publish writes.
func rowChanges(t *testing.T, before, after map[string]map[string]rowDigest, writes publishWrites) []string {
	t.Helper()
	var changes []string
	tables := maps.Clone(before)
	maps.Copy(tables, after)
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		was, is := before[table], after[table]
		for key, digest := range is {
			old, held := was[key]
			switch {
			case !held && table == "events" && key == "["+strconv.FormatInt(writes.event, 10)+"]":
			case !held && table == "text_trees" && writes.trees[treeKey(t, key)]:
			case !held:
				changes = append(changes, fmt.Sprintf("%s: row %s added", table, key))
			case table == writes.ownerTable && key == writes.ownerKey:
				if old.withoutBookkeeping != digest.withoutBookkeeping {
					changes = append(changes, fmt.Sprintf("%s: row %s changed beyond %v", table, key, ownerBookkeeping))
				}
			case old.whole != digest.whole:
				changes = append(changes, fmt.Sprintf("%s: row %s changed", table, key))
			}
		}
		for key := range was {
			if _, held := is[key]; !held {
				changes = append(changes, fmt.Sprintf("%s: row %s removed", table, key))
			}
		}
	}
	slices.Sort(changes)
	return changes
}

// treeKey is the sum and the mode a key of text_trees names, as publicRowDigests writes the key:
// the JSON array of its primary key, (sum, mode, version).
func treeKey(t *testing.T, key string) [2]string {
	t.Helper()
	var columns []any
	if err := json.Unmarshal([]byte(key), &columns); err != nil || len(columns) != 3 {
		t.Fatalf("the text_trees key %s is not (sum, mode, version): %v", key, err)
	}
	sum, _ := columns[0].(string)
	mode, _ := columns[1].(float64)
	return [2]string{sum, strconv.Itoa(int(mode))}
}

// TestTheEventPublishHook: under DISPATCH_TEST_HOOKS, POST /api/v2/_test/events/publish and POST
// /api/v1/events/_test/publish append one event of any type of contracts.DispatchEventTypes,
// through the server's own event write, on the owner its type takes and with a payload its type's
// contract reads (packages/contracts/schemas/dispatch-event-payloads.schema.json). The feed and the
// event log carry it as any event of that type; the hook refuses any other type, payload and owner
// by code, and changes no row but the event, its owner's bookkeeping and the event's display trees.
func TestTheEventPublishHook(t *testing.T) {
	t.Parallel()

	t.Run("every contract type has an owner rule", func(t *testing.T) {
		for _, eventType := range contracts.DispatchEventTypes {
			if rule, ruled := publishedPayloads[eventType]; !ruled || rule.owners == unruledOwner {
				t.Errorf("%s has no owner rule in publishedPayloads", eventType)
			}
		}
	})

	t.Run("publishes every contract type at both route versions, and the feed and the log carry each", func(t *testing.T) {
		rig := newLiveSocketRig(t, testServerOptions{testHooks: true}, nil)
		// ACME and ACME-1 are the project and the issue the fixture's payloads name.
		issue := createPlainIssue(t, rig.handler, "ACME")
		ask := createIssueAsk(t, rig.handler, issue, "Which build ships?")
		fixtures := eventPayloadFixtures(t)

		// The ask.opened names an ask no asks row holds, as the measure's Inbox line publishes one:
		// no write opens an ask that the reader's Inbox answer holds no row of, so the measure makes
		// that line's ask.opened with the hook alone. An ask.opened is its own ask's first event, so
		// every read of it, and every event published after it, still reaches the feed.
		freshAsk := uuid.NewString()
		var freshOpened int64

		client := rig.dial(t, withBearer("agent-token"))
		subscribeEvents(t, client, "events", new(eventHead(t, rig.database)))
		sent := map[int64]string{}
		received := map[int64]feedEvent{}
		types := 0
		for _, eventType := range contracts.DispatchEventTypes {
			payload, held := fixtures[eventType]
			if !held {
				t.Errorf("packages/contracts/fixtures/event-payloads.json holds no payload of %s", eventType)
				continue
			}
			skip := map[string]bool{}
			switch {
			case eventType == "ask.opened":
				payload = payloadNamingAsk(t, payload, freshAsk)
				skip = askReadMembers
			case askEventKinds[eventType]:
				payload = payloadNamingAsk(t, payload, ask)
				skip = askReadMembers
			}
			owner := hookOwnerOf(t, eventType, payload, issue, "ACME")
			published := true
			for _, path := range publishHookPaths {
				response := publishHook(t, rig.handler, path, publishBody(eventType, owner, payload))
				if response.Code != http.StatusOK {
					t.Errorf("publish %s at %s: status=%d body=%s, want 200", eventType, path, response.Code, response.Body.String())
					published = false
					continue
				}
				answer := decodeBody[publishedEvent](t, response)
				if answer.Type != eventType || answer.ID <= 0 {
					t.Errorf("publish %s at %s answered %+v, want an event of that type", eventType, path, answer)
					published = false
					continue
				}
				event := awaitFeedEvent(t, client, answer.ID, received)
				received[answer.ID], sent[answer.ID] = event, eventType
				if eventType == "ask.opened" {
					freshOpened = answer.ID
				}
				if event.Type != eventType {
					t.Errorf("the feed carried event %d as %s, want %s", answer.ID, event.Type, eventType)
				}
				if wantIssue := owner["issue"]; (event.IssueKey == nil) != (wantIssue == "") || event.IssueKey != nil && *event.IssueKey != wantIssue {
					t.Errorf("the feed carried %s event %d on issue %v, want %q", eventType, answer.ID, event.IssueKey, wantIssue)
				}
				if difference := jsonHolds("", jsonValue(t, payload), jsonValue(t, event.Payload), skip); difference != "" {
					t.Errorf("the feed carried %s event %d with a payload that differs from the published one: %s", eventType, answer.ID, difference)
				}
			}
			if published {
				types++
			}
		}
		t.Logf("published %d types of %d", types, len(contracts.DispatchEventTypes))
		if types == 0 || types != len(contracts.DispatchEventTypes) {
			t.Fatalf("published %d types of %d, want every one", types, len(contracts.DispatchEventTypes))
		}
		var freshRows int
		if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from asks where id = $1::uuid`, freshAsk).Scan(&freshRows); err != nil {
			t.Fatalf("count the asks rows of %s: %v", freshAsk, err)
		}
		later := 0
		for id := range received {
			if id > freshOpened {
				later++
			}
		}
		if freshOpened == 0 || freshRows != 0 || later == 0 {
			t.Fatalf("the ask.opened of ask %s (no asks row: %d rows) was event %d, and the feed carried %d events after it; want a row-less ask opened and events after it", freshAsk, freshRows, freshOpened, later)
		}

		rows, logged := readEventLogBehindHorizon(t, rig.handler, rig.database, "the event log with every published event", func(rows []eventLogRow) bool {
			present := map[int64]bool{}
			for _, row := range rows {
				if _, published := sent[row.ID]; published {
					present[row.ID] = true
				}
			}
			return len(present) == len(sent)
		})
		listed := map[int64]int{}
		for _, row := range rows {
			listed[row.ID]++
		}
		for _, id := range slices.Sorted(maps.Keys(sent)) {
			if listed[id] != 1 {
				t.Errorf("the event log lists event %d (%s) %d times, want once", id, sent[id], listed[id])
				continue
			}
			var entry struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			}
			if err := json.Unmarshal(logged[id], &entry); err != nil {
				t.Fatalf("decode logged event %d: %v", id, err)
			}
			if entry.Type != sent[id] {
				t.Errorf("the event log lists event %d as %s, want %s", id, entry.Type, sent[id])
			}
			if fed, read := jsonValue(t, received[id].Payload), jsonValue(t, entry.Payload); !reflect.DeepEqual(fed, read) {
				t.Errorf("event %d (%s): the feed carried payload %s and the log reads %s", id, sent[id], received[id].Payload, entry.Payload)
			}
		}
	})

	t.Run("a message event on an issue is appended on that issue, and the feed and the issue's log carry it", func(t *testing.T) {
		rig := newLiveSocketRig(t, testServerOptions{testHooks: true}, nil)
		issue := createPlainIssue(t, rig.handler, "ACME")
		onIssue := withMember(t, eventPayloadFixtures(t)["message.created"], "issue_key", issue)
		client := rig.dial(t, withBearer("agent-token"))
		subscribeEvents(t, client, "events", new(eventHead(t, rig.database)))
		received := map[int64]feedEvent{}
		// A message on the issue's thread need address no session: the broker files it under the
		// issue (events.EventOwnerKey).
		for _, payload := range []json.RawMessage{onIssue, withMember(t, onIssue, "target", nil)} {
			for _, path := range publishHookPaths {
				body := publishBody("message.created", map[string]string{"issue": issue}, payload)
				answer := requirePublished(t, path, publishHook(t, rig.handler, path, body))
				event := awaitFeedEvent(t, client, answer.ID, received)
				received[answer.ID] = event
				if event.Type != "message.created" || event.IssueKey == nil || *event.IssueKey != issue {
					t.Errorf("the feed carried event %d as %s on issue %v, want message.created on %s", answer.ID, event.Type, event.IssueKey, issue)
				}
				if !issueLogHolds(t, rig.handler, issue, answer.ID) {
					t.Errorf("GET /api/v1/issues/%s/events does not carry the message.created published at %s (event %d)", issue, path, answer.ID)
				}
			}
		}
	})

	t.Run("role.undelivered publishes on either writer owner with its next sequence", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
		issue := createPlainIssue(t, handler, "ACME")
		payload := eventPayloadFixtures(t)["role.undelivered"]
		ctx := context.Background()
		for _, owner := range []map[string]string{{"issue": issue}, {"project": "ACME"}} {
			for _, path := range publishHookPaths {
				var previous int
				if err := database.Pool.QueryRow(ctx, `
					select last_seq from issues where key = $1
					union all select last_seq from projects where key = $2
				`, owner["issue"], owner["project"]).Scan(&previous); err != nil {
					t.Fatalf("read the sequence of owner %v: %v", owner, err)
				}
				answer := requirePublished(t, path, publishHook(t, handler, path, publishBody("role.undelivered", owner, payload)))
				var issueKey, artifactID, projectKey, eventType string
				var seq int
				if err := database.Pool.QueryRow(ctx, `
					select coalesce(issue_key, ''), coalesce(artifact_id::text, ''), coalesce(project_key, ''), seq, type
					from events where id = $1
				`, answer.ID).Scan(&issueKey, &artifactID, &projectKey, &seq, &eventType); err != nil {
					t.Fatalf("read the published role.undelivered event %d: %v", answer.ID, err)
				}
				if issueKey != owner["issue"] || projectKey != owner["project"] || artifactID != "" {
					t.Errorf("POST %s stored role.undelivered event %d on issue=%q artifact=%q project=%q, want owner %v",
						path, answer.ID, issueKey, artifactID, projectKey, owner)
				}
				if answer.Type != "role.undelivered" || eventType != "role.undelivered" || answer.Seq != previous+1 || seq != previous+1 {
					t.Errorf("POST %s answered %+v and stored type=%s seq=%d, want role.undelivered at owner %v sequence %d",
						path, answer, eventType, seq, owner, previous+1)
				}
			}
		}
	})

	t.Run("a type outside the list is refused at both versions", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
		issue := createPlainIssue(t, handler, "ACME")
		before := eventLogCount(t, database)
		for _, path := range publishHookPaths {
			for _, body := range []map[string]any{
				{"type": "issue.exploded", "issue": issue, "payload": map[string]any{}},
				{"type": "", "issue": issue, "payload": map[string]any{}},
				{"issue": issue, "payload": map[string]any{}},
			} {
				requireHookRefusal(t, handler, path, body, http.StatusBadRequest, "EVENT_TYPE_INPUT", "")
			}
		}
		if after := eventLogCount(t, database); after != before {
			t.Fatalf("the event log holds %d events after the refusals, want the %d before them", after, before)
		}
	})

	t.Run("a payload its type's contract does not read is refused at both versions", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
		issue := createPlainIssue(t, handler, "ACME")
		fixtures := eventPayloadFixtures(t)
		before := eventLogCount(t, database)
		for _, wrong := range []struct {
			eventType, member string
			owner             map[string]string
		}{
			{"comment.created", "body", map[string]string{"issue": issue}},
			{"artifact.restored", "artifact", map[string]string{"issue": issue}},
			{"project.created", "name", map[string]string{"project": "ACME"}},
			{"references.published", "artifact_id", nil},
		} {
			payload := withMember(t, fixtures[wrong.eventType], wrong.member, 7)
			for _, path := range publishHookPaths {
				requireHookRefusal(t, handler, path, publishBody(wrong.eventType, wrong.owner, payload),
					http.StatusBadRequest, "EVENT_PAYLOAD_INPUT", "/payload/"+wrong.member)
			}
		}
		attribution, ok := jsonValue(t, fixtures["issue.pull_request_attribution_changed"]).(map[string]any)
		if !ok {
			t.Fatal("the attribution fixture is no object")
		}
		delete(attribution, "reason")
		withoutReason, err := json.Marshal(attribution)
		if err != nil {
			t.Fatalf("encode the attribution payload without a reason: %v", err)
		}
		for _, path := range publishHookPaths {
			requireHookRefusal(t, handler, path,
				publishBody("issue.pull_request_attribution_changed", map[string]string{"issue": issue}, withoutReason),
				http.StatusBadRequest, "EVENT_PAYLOAD_INPUT", "reason")
			requireHookRefusal(t, handler, path,
				publishBody("issue.pull_request_attribution_changed", map[string]string{"issue": issue},
					withMember(t, fixtures["issue.pull_request_attribution_changed"], "reason", "")),
				http.StatusBadRequest, "EVENT_PAYLOAD_INPUT", "reason")
		}
		// An ask event names the ask its read shows: every read of one reads the ask's first event,
		// so an ask event but ask.opened naming an ask no event opens is refused, naming the ask,
		// and an ask id that is no uuid is refused for every ask event, ask.opened among them.
		for _, eventType := range asof.AskStateTypes() {
			if eventType == "ask.opened" {
				continue
			}
			unopened := uuid.NewString()
			payload := payloadNamingAsk(t, fixtures[eventType], unopened)
			for _, path := range publishHookPaths {
				requireHookRefusal(t, handler, path, publishBody(eventType, map[string]string{"issue": issue}, payload),
					http.StatusBadRequest, "EVENT_PAYLOAD_INPUT", "payload names ask "+unopened+", which no ask.opened event opens")
			}
		}
		for _, path := range publishHookPaths {
			requireHookRefusal(t, handler, path,
				publishBody("ask.opened", map[string]string{"issue": issue}, payloadNamingAsk(t, fixtures["ask.opened"], "not-an-ask-id")),
				http.StatusBadRequest, "EVENT_PAYLOAD_INPUT", "/payload/id")
		}
		if after := eventLogCount(t, database); after != before {
			t.Fatalf("the event log holds %d events after the refusals, want the %d before them", after, before)
		}
	})

	t.Run("an owner the type cannot take is refused", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
		issue := createPlainIssue(t, handler, "ACME")
		fixtures := eventPayloadFixtures(t)
		comment, priority := fixtures["comment.created"], fixtures["priority.updated"]
		before := eventLogCount(t, database)
		for _, path := range publishHookPaths {
			for _, body := range []map[string]any{
				publishBody("comment.created", map[string]string{"issue": issue, "project": "ACME"}, comment),
				publishBody("priority.updated", map[string]string{"issue": issue}, priority),
				publishBody("references.published", map[string]string{"issue": issue}, fixtures["references.published"]),
				publishBody("references.published", map[string]string{"project": "ACME"}, fixtures["references.published"]),
				publishBody("comment.created", nil, comment),
				publishBody("artifact.removed", nil, fixtures["artifact.removed"]),
				publishBody("artifact.restored", nil, fixtures["artifact.restored"]),
				publishBody("project.created", map[string]string{"issue": issue}, fixtures["project.created"]),
				publishBody("artifact.removed", map[string]string{"project": "ACME"}, fixtures["artifact.removed"]),
			} {
				requireHookRefusal(t, handler, path, body, http.StatusBadRequest, "EVENT_OWNER_INPUT", "")
			}
			// A message event takes an issue or no owner, never a project (messageEvent).
			for _, eventType := range contracts.DispatchEventTypes {
				if !strings.HasPrefix(eventType, "message.") {
					continue
				}
				requireHookRefusal(t, handler, path, publishBody(eventType, map[string]string{"project": "ACME"}, fixtures[eventType]),
					http.StatusBadRequest, "EVENT_OWNER_INPUT", "not a project")
			}
			// A payload of an ownerless type that its contract reads, but that names nothing the
			// broker files it under (events.EventOwnerKey): the refusal carries the broker's reason.
			for _, ownerless := range []struct {
				eventType, member string
				value             any
				reason            string
			}{
				{"message.created", "target", "role:reviewer", "session target"},
				{"message.created", "target", nil, "session target"},
				{"user_agent_state.updated", "session_id", "", "session target"},
				{"priority.updated", "id", "", "a priority id"},
				{"references.published", "artifact_id", "", "an artifact id"},
			} {
				payload := withMember(t, fixtures[ownerless.eventType], ownerless.member, ownerless.value)
				requireHookRefusal(t, handler, path, publishBody(ownerless.eventType, nil, payload),
					http.StatusBadRequest, "EVENT_OWNER_INPUT", ownerless.reason)
			}
			requireHookRefusal(t, handler, path, publishBody("comment.created", map[string]string{"issue": "ACME-404"}, comment),
				http.StatusNotFound, "ISSUE_NOT_FOUND", "")
			requireHookRefusal(t, handler, path, publishBody("project.updated", map[string]string{"project": "NOPE"}, fixtures["project.updated"]),
				http.StatusNotFound, "PROJECT_NOT_FOUND", "")
		}
		if after := eventLogCount(t, database); after != before {
			t.Fatalf("the event log holds %d events after the refusals, want the %d before them", after, before)
		}
	})

	t.Run("a publish changes no row but its event and the owner's bookkeeping", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
		issue := createPlainIssue(t, handler, "ACME")
		ask := createIssueAsk(t, handler, issue, "Which build ships?")
		// A comment's body is a stored text, so s.publish stores its display tree.
		comment := eventPayloadFixtures(t)["comment.created"]
		trees := displayTreesOf("comment.created", comment)
		if len(trees) == 0 {
			t.Fatal("the comment.created fixture carries no text with a display tree, so the publish stores none to pass over")
		}
		// publishBetweenDigests publishes the comment between two digests of every row, running
		// also between them, and answers what changed beyond the publish's own writes.
		publishBetweenDigests := func(t *testing.T, also func()) ([]string, map[string]map[string]rowDigest, map[string]map[string]rowDigest) {
			t.Helper()
			awaitBackgroundWrites(t, served)
			before := publicRowDigests(t, database)
			path := publishHookPaths[0]
			answer := requirePublished(t, path, publishHook(t, handler, path, publishBody("comment.created", map[string]string{"issue": issue}, comment)))
			also()
			awaitBackgroundWrites(t, served)
			after := publicRowDigests(t, database)
			writes := publishWrites{event: answer.ID, ownerTable: "issues", ownerKey: `["` + issue + `"]`, trees: trees}
			if _, appended := after["events"]["["+strconv.FormatInt(answer.ID, 10)+"]"]; !appended {
				t.Fatalf("the digest after the publish holds no events row %d", answer.ID)
			}
			return rowChanges(t, before, after, writes), before, after
		}

		t.Run("every other row is as it was", func(t *testing.T) {
			if changes, _, _ := publishBetweenDigests(t, func() {}); len(changes) != 0 {
				t.Fatalf("the publish changed rows beyond its event, its owner's bookkeeping and its display trees:\n%s", strings.Join(changes, "\n"))
			}
		})

		t.Run("an ask's question changed between the digests is named", func(t *testing.T) {
			changes, before, after := publishBetweenDigests(t, func() {
				if _, err := database.Pool.Exec(context.Background(), `update asks set question = question || ' (changed)' where id = $1`, ask); err != nil {
					t.Fatalf("change the ask's question: %v", err)
				}
			})
			if len(after["asks"]) != len(before["asks"]) {
				t.Fatalf("asks holds %d rows after the update and %d before, want one count", len(after["asks"]), len(before["asks"]))
			}
			changed := `asks: row ["` + ask + `"] changed`
			if !slices.Contains(changes, changed) {
				t.Fatalf("the comparison named %q, want %q among them", changes, changed)
			}
		})
	})

	t.Run("one call writes one event", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
		issue := createPlainIssue(t, handler, "ACME")
		comment := eventPayloadFixtures(t)["comment.created"]
		for _, path := range publishHookPaths {
			head := eventHead(t, database)
			// An agent's call names its session in actor, as e2e/api.ts sends it, and the event
			// records that session.
			body := publishBody("comment.created", map[string]string{"issue": issue}, comment)
			body["actor"] = sessionActor()
			answer := requirePublished(t, path, agentRequest(t, handler, http.MethodPost, path, body, "agent-token"))
			rows, err := database.Pool.Query(context.Background(), `
				select id, seq, type, actor->>'kind', actor->>'id' from events where id > $1 order by id
			`, head)
			if err != nil {
				t.Fatalf("read the events after %d: %v", head, err)
			}
			type logged struct {
				id         int64
				seq        int
				eventType  string
				kind, name string
			}
			appended, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (logged, error) {
				var read logged
				err := row.Scan(&read.id, &read.seq, &read.eventType, &read.kind, &read.name)
				return read, err
			})
			if err != nil {
				t.Fatalf("read the events after %d: %v", head, err)
			}
			want := logged{id: answer.ID, seq: answer.Seq, eventType: "comment.created", kind: "session", name: sessionActor()["id"].(string)}
			if len(appended) != 1 || appended[0] != want {
				t.Fatalf("POST %s appended %+v after event %d, want the one event it answered, %+v", path, appended, head, want)
			}
		}
	})

	t.Run("without DISPATCH_TEST_HOOKS both routes answer 404", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{})
		// A mounted hook appends this ownerless event, whose key it reads from the payload and whose
		// priority no row need hold, so a 404 here is the route's absence, not a refusal of the body.
		priority := eventPayloadFixtures(t)["priority.updated"]
		head := eventHead(t, database)
		for _, path := range publishHookPaths {
			response := publishHook(t, handler, path, publishBody("priority.updated", nil, priority))
			if response.Code != http.StatusNotFound {
				t.Errorf("POST %s on a server without test hooks: status=%d body=%s, want 404", path, response.Code, response.Body.String())
			}
		}
		if after := eventHead(t, database); after != head {
			t.Fatalf("the newest event is %d after the posts to a server without test hooks, want %d as before them", after, head)
		}
	})
}
