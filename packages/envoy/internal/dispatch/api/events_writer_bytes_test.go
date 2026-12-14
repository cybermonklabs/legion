package api

import (
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type eventRouteSample struct {
	eventType string
	payload   eventsPayload
	jsonBound int64
	capBound  int64
}

const (
	commentFixedEnvelopeBytes int64 = 1024
	askFixedEnvelopeBytes     int64 = 1536
	messageFixedEnvelopeBytes int64 = 768
	versionFixedEnvelopeBytes int64 = 512
)

func eventJSONTextBytes(t *testing.T, value string) int64 {
	t.Helper()
	return int64(encodedSize(t, value) - 2)
}

func eventStorageAllowance(jsonBound, pages, indexes, copies int64) int64 {
	// This fixture has short owner/id index keys. Two 256-byte entries per index
	// allow half-full pages; the payload term covers JSONB, TOAST and heap slack.
	return 2*(2*jsonBound+1024+256*indexes) + (pages*eventsPageBytes+copies-1)/copies
}

func artifactVersionJSONBound(t *testing.T, name, summary string, authors int, references []string) int64 {
	t.Helper()
	// One extra reference target allows the owning issue alongside explicit document links.
	bound := versionFixedEnvelopeBytes + eventJSONTextBytes(t, name) + eventJSONTextBytes(t, summary) + int64(authors)*128 + 160
	for _, ref := range references {
		bound += 160 + eventJSONTextBytes(t, ref)
	}
	return bound
}

func eventBoundaryText(shape string, seed uint64, units int) string {
	random := rand.New(rand.NewPCG(seed, 7337))
	var body strings.Builder
	for range units {
		switch shape {
		case "ascii":
			const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
			body.WriteByte(alphabet[random.IntN(len(alphabet))])
		case "utf8":
			body.WriteRune(rune(0x4e00 + random.IntN(0x9fff-0x4e00)))
		case "escaped":
			body.WriteRune(rune(1 + random.IntN(7)))
		default:
			panic("unknown event boundary text shape: " + shape)
		}
	}
	return body.String()
}

func storedEventRouteSample(t *testing.T, database *store.Store, eventType, id, route string) eventsPayload {
	t.Helper()
	var raw []byte
	var actor model.Actor
	var actorJSON []byte
	if err := database.Pool.QueryRow(t.Context(), `
		select payload, actor from events
		where type = $1 and payload->>'id' = $2 order by id desc limit 1
	`, eventType, id).Scan(&raw, &actorJSON); err != nil {
		t.Fatalf("read the actual %s event from %s: %v", eventType, route, err)
	}
	if err := json.Unmarshal(actorJSON, &actor); err != nil {
		t.Fatal(err)
	}
	return eventsPayload{source: route, owner: eventsOnIssue, actor: actor, payload: decodeEventsPayload(t, route, raw)}
}

func eventTextField(t *testing.T, payload map[string]any, path string) (map[string]any, string) {
	t.Helper()
	var value any = payload
	parts := strings.Split(path, ".")
	for _, part := range parts[:len(parts)-1] {
		switch current := value.(type) {
		case map[string]any:
			value = current[part]
		case []any:
			index, err := strconv.Atoi(part)
			if err != nil || index < 0 || index >= len(current) {
				t.Fatalf("%s names no array member %q", path, part)
			}
			value = current[index]
		default:
			t.Fatalf("%s passes through %T", path, value)
		}
	}
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s has no object parent: %T", path, value)
	}
	return object, parts[len(parts)-1]
}

// Bound the stored event against an input-derived JSON ceiling frozen before the write,
// never against the event's own stored residual fields. Six JSON bytes cover one UTF-16 unit
// even when it needs a \uXXXX escape.
func checkEventTextFields(
	t *testing.T,
	eventType string,
	payload eventsPayload,
	fields map[string]string,
	allowances map[string]int64,
	envelopeBytes int64,
	extraJSONBytes int64,
	extraCapBytes int64,
) eventRouteSample {
	t.Helper()
	var suppliedTextBytes, textCapBytes int64
	for path, want := range fields {
		object, key := eventTextField(t, payload.payload, path)
		if got, ok := object[key].(string); !ok || got != want {
			t.Fatalf("%s from %s: %s did not retain its complete route-accepted text", eventType, payload.source, path)
		}
		textBytes := eventJSONTextBytes(t, want)
		allowance, stated := allowances[path]
		if !stated || textBytes > allowance {
			t.Fatalf("%s: %s exceeds its source-derived JSON text allowance %d", eventType, path, allowance)
		}
		suppliedTextBytes += textBytes
		textCapBytes += allowance
	}
	jsonBound := envelopeBytes + suppliedTextBytes + extraJSONBytes
	capBound := envelopeBytes + textCapBytes + extraCapBytes
	if jsonBound > capBound {
		t.Fatalf("%s: input-derived bound %d exceeds worst-case allowance %d", eventType, jsonBound, capBound)
	}
	got := int64(encodedSize(t, payload.payload))
	if got > jsonBound {
		t.Errorf("%s JSON is %d bytes, beyond its pre-write input-derived bound %d (fixed_envelope=%d supplied_text=%d extra=%d)",
			eventType, got, jsonBound, envelopeBytes, suppliedTextBytes, extraJSONBytes)
	}
	t.Logf("events text allowance: type=%s route=%q payload_json_bytes=%d prewrite_json_bound=%d route_cap_json_bound=%d fixed_envelope_bytes=%d supplied_text_json_bytes=%d universal_type_cap=false",
		eventType, payload.source, got, jsonBound, capBound, envelopeBytes, suppliedTextBytes)
	return eventRouteSample{eventType: eventType, payload: payload, jsonBound: jsonBound, capBound: capBound}
}

func writeEventTextRoutes(t *testing.T, handler http.Handler, database *store.Store, shape string, fillRequest bool) []eventRouteSample {
	t.Helper()
	const units = contracts.DispatchEventBodyMax
	text := func(name string, count int) string { return eventBoundaryText(shape, eventsSeed(shape, name), count) }
	var samples []eventRouteSample
	observe := func(eventType, id, route string, fields map[string]string, allowances map[string]int64, envelopeBytes, extraJSON, extraCap int64) {
		t.Helper()
		samples = append(samples, checkEventTextFields(t, eventType,
			storedEventRouteSample(t, database, eventType, id, route), fields, allowances, envelopeBytes, extraJSON, extraCap))
	}
	body, replacement := text("comment", units), text("suggestion", units)
	input := map[string]any{"body": body, "suggestion": map[string]string{"replace_with": ""}}
	if fillRequest {
		room := int(maxJSONRequestBytes) - encodedSize(t, input)
		bytesPerUnit := encodedSize(t, text("unit", 1)) - 2
		replacement = text("suggestion", room/bytesPerUnit)
	}
	input["suggestion"] = map[string]string{"replace_with": replacement}
	comment := createThreadComment(t, handler, eventsIssue, input, "alice")
	commentFields := map[string]string{"body": body, "suggestion.replace_with": replacement}
	commentAllowances := map[string]int64{"body": 6 * units, "suggestion.replace_with": maxJSONRequestBytes}
	observe("comment.created", comment.ID, "POST /api/v1/issues/{key}/comments (suggestion)", commentFields, commentAllowances, commentFixedEnvelopeBytes, 0, 0)
	rejected := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reject", nil, "alice")
	if rejected.Code != http.StatusOK {
		t.Fatalf("reject the suggestion: status=%d body=%.600s", rejected.Code, rejected.Body.String())
	}
	observe("suggestion.rejected", comment.ID, "POST /api/v1/comments/{id}/reject", commentFields, commentAllowances, commentFixedEnvelopeBytes, 0, 0)
	ordinary := createThreadComment(t, handler, eventsIssue, map[string]any{"body": body}, "alice")
	for _, action := range []string{"resolve", "reopen"} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+ordinary.ID+"/"+action, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s the comment: status=%d body=%.600s", action, response.Code, response.Body.String())
		}
		eventType := "comment.resolved"
		if action == "reopen" {
			eventType = "comment.reopened"
		}
		observe(eventType, ordinary.ID, "POST /api/v1/comments/{id}/"+action,
			map[string]string{"body": body}, map[string]int64{"body": 6 * units}, commentFixedEnvelopeBytes, 0, 0)
	}
	editedBody := text("comment edit", units)
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+ordinary.ID, map[string]any{"body": editedBody}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("edit the boundary comment: status=%d body=%.600s", response.Code, response.Body.String())
	}
	observe("comment.edited", ordinary.ID, "PATCH /api/v1/comments/{id}",
		map[string]string{"body": editedBody}, map[string]int64{"body": 6 * units}, commentFixedEnvelopeBytes, 0, 0)
	deleteThreadComment(t, handler, ordinary.ID, "alice")
	observe("comment.deleted", ordinary.ID, "DELETE /api/v1/comments/{id}", map[string]string{"body": ""}, map[string]int64{"body": 0}, commentFixedEnvelopeBytes, 0, 0)
	open := func(question string, options []map[string]string) model.Ask {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+eventsIssue+"/asks",
			map[string]any{"question": question, "options": options}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("open the boundary ask: status=%d body=%.600s", response.Code, response.Body.String())
		}
		return decodeBody[model.Ask](t, response)
	}
	label := text("label", units-1)
	ask := open("A", []map[string]string{{"label": label}})
	observe("ask.opened", ask.ID, "POST /api/v1/issues/{key}/asks",
		map[string]string{"question": "A", "options.0.label": label}, map[string]int64{"question": 6, "options.0.label": 6 * (units - 1)}, askFixedEnvelopeBytes, 0, 0)
	newLabel := text("new label", units-1)
	edited := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+ask.ID,
		map[string]any{"question": "B", "options": []map[string]string{{"label": newLabel}}}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("edit the boundary ask: status=%d body=%.600s", edited.Code, edited.Body.String())
	}
	ask = decodeBody[model.Ask](t, edited)
	observe("ask.edited", ask.ID, "PATCH /api/v1/asks/{id}",
		map[string]string{"question": "B", "options.0.label": newLabel, "previous.question": "A", "previous.options.0.label": label},
		map[string]int64{"question": 6, "options.0.label": 6 * (units - 1), "previous.question": 6, "previous.options.0.label": 6 * (units - 1)}, askFixedEnvelopeBytes, 0, 0)
	firstAnswer := text("first answer", units)
	answer := func(value string, previous any) model.Ask {
		t.Helper()
		input := map[string]any{"selected": []string{newLabel}, "text": value, "expected_edited_at": ask.EditedAt}
		if previous != nil {
			input["expected_answer_at"] = previous
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", input, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("answer the boundary ask: status=%d body=%.600s", response.Code, response.Body.String())
		}
		return decodeBody[model.Ask](t, response)
	}
	answered := answer(firstAnswer, nil)
	if answered.Answer == nil {
		t.Fatal("the accepted answer has no answer timestamp")
	}
	secondAnswer := text("replacement answer", units)
	answer(secondAnswer, answered.Answer.At)
	// Selected labels duplicate the wording, and a changed answer also retains the prior answer.
	answerPayload := storedEventRouteSample(t, database, "ask.answered", ask.ID, "POST /api/v1/asks/{id}/answer (replacement)")
	var typed model.AskAnsweredEventPayload
	raw, err := json.Marshal(answerPayload.payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &typed); err != nil {
		t.Fatal(err)
	}
	if typed.Answer == nil || typed.PreviousAnswer == nil ||
		!slices.Equal(typed.Answer.Selected, []string{newLabel}) || !slices.Equal(typed.PreviousAnswer.Selected, []string{newLabel}) {
		t.Fatal("the changed answer did not retain both selected-label lists")
	}
	selectedJSONBytes := 2 * (eventJSONTextBytes(t, newLabel) + 4)
	selectedCapBytes := int64(2 * (6*units + 4))
	answerSample := checkEventTextFields(t, "ask.answered", answerPayload,
		map[string]string{"question": "B", "options.0.label": newLabel, "answer.text": secondAnswer, "previous_answer.text": firstAnswer},
		map[string]int64{"question": 6, "options.0.label": 6 * (units - 1), "answer.text": 6 * units, "previous_answer.text": 6 * units},
		askFixedEnvelopeBytes, selectedJSONBytes, selectedCapBytes)
	samples = append(samples, answerSample)
	resolvingQuestion, reason := text("resolved question", units), text("resolution", units)
	resolving := open(resolvingQuestion, nil)
	resolved := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+resolving.ID+"/resolve",
		map[string]any{"kind": "resolved", "reason": reason}, "alice")
	if resolved.Code != http.StatusOK {
		t.Fatalf("resolve the boundary ask: status=%d body=%.600s", resolved.Code, resolved.Body.String())
	}
	observe("ask.resolved", resolving.ID, "POST /api/v1/asks/{id}/resolve",
		map[string]string{"question": resolvingQuestion, "resolution.reason": reason},
		map[string]int64{"question": 6 * units, "resolution.reason": 6 * units}, askFixedEnvelopeBytes, 0, 0)

	root := createIssueMessage(t, handler, eventsIssue, map[string]any{"body": body}, "alice")
	observe("message.created", root.ID, "POST /api/v1/issues/{key}/messages", map[string]string{"body": body}, map[string]int64{"body": 6 * units}, messageFixedEnvelopeBytes, 0, 0)
	replyBody := text("message reply", units)
	reply := createIssueMessage(t, handler, eventsIssue, map[string]any{"body": replyBody, "in_reply_to": root.ID}, "alice")
	preview := body[:maxMessageReplyPreview16]
	if shape == "utf8" {
		preview = string([]rune(body)[:maxMessageReplyPreview16])
	}
	observe("message.answered", reply.ID, "POST /api/v1/issues/{key}/messages (reply)",
		map[string]string{"body": replyBody, "reply_body": preview},
		map[string]int64{"body": 6 * units, "reply_body": 6 * maxMessageReplyPreview16}, messageFixedEnvelopeBytes, 0, 0)
	editIssueMessage(t, handler, reply.ID, editedBody, "alice")
	observe("message.edited", reply.ID, "PATCH /api/v1/messages/{id}",
		map[string]string{"body": editedBody, "reply_body": preview},
		map[string]int64{"body": 6 * units, "reply_body": 6 * maxMessageReplyPreview16}, messageFixedEnvelopeBytes, 0, 0)
	deleteIssueMessage(t, handler, reply.ID, "alice")
	observe("message.deleted", reply.ID, "DELETE /api/v1/messages/{id}", map[string]string{"body": ""}, map[string]int64{"body": 0}, messageFixedEnvelopeBytes, 0, 0)
	return samples
}

func TestEventTextBoundariesThroughRealRoutes(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"ascii", "utf8", "escaped"} {
		t.Run(shape, func(t *testing.T) {
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
			world := makeEventsWorld(t, handler, 2)
			if blockBytes := eventsScalar[int64](t, database, "the database page size", `select current_setting('block_size')::bigint`); blockBytes != eventsPageBytes {
				t.Fatalf("the conditional storage allowance assumes %d-byte pages, got %d", eventsPageBytes, blockBytes)
			}
			if _, err := database.Pool.Exec(t.Context(), `alter table events set (autovacuum_enabled = off, toast.autovacuum_enabled = off)`); err != nil {
				t.Fatal(err)
			}
			body := eventBoundaryText(shape, 7337, contracts.DispatchEventBodyMax)
			if itemblocks.Units16(body) != contracts.DispatchEventBodyMax || (shape == "utf8" && len(body) != 3*contracts.DispatchEventBodyMax) {
				t.Fatal("the boundary input does not reach the stated UTF-16/UTF-8 boundary")
			}
			samples := writeEventTextRoutes(t, handler, database, shape, true)
			if shape == "ascii" {
				compression := eventsScalar[string](t, database, "the ASCII boundary payload compression", `
					select coalesce(pg_column_compression(payload), '') from events
					where type = 'comment.created' and payload->>'id' = $1 order by id desc limit 1
				`, samples[0].payload.payload["id"])
				if compression != "" {
					t.Fatalf("the ASCII boundary payload was compressed with %s", compression)
				}
			}
			settleEventsFixture(t, database, served)
			before := eventsScalar[int64](t, database, "the event count before a refused body", `select count(*) from events`)
			refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+eventsIssue+"/comments", map[string]any{"body": "contains\x00nul"}, "alice")
			if refused.Code != http.StatusBadRequest || eventsScalar[int64](t, database, "the event count after a refused body", `select count(*) from events`) != before {
				t.Fatalf("the unstoreable body was not refused without an event: status=%d body=%.600s", refused.Code, refused.Body.String())
			}
			fixture := &eventsFixture{database: database, broker: served.deps.Events, world: world}
			pages, indexes := eventsAllowancePages(t, database)
			const copies = 32
			for _, sample := range samples {
				figure := measureEventCopies(t, fixture, sample.eventType, sample.payload, copies)
				storageAllowance := eventStorageAllowance(sample.jsonBound, pages, indexes, copies)
				t.Logf("events boundary: shape=%s type=%s rows=%d allocated_bytes=%d payload_text_bytes=%d payload_stored_bytes=%d prewrite_json_bound=%d route_cap_json_bound=%d prewrite_storage_bytes_per_event=%d universal_type_cap=false",
					shape, sample.eventType, figure.Rows, figure.AllocatedBytes, figure.PayloadBytes, figure.StoredBytes, sample.jsonBound, sample.capBound, storageAllowance)
				if figure.AllocatedBytes > storageAllowance*copies {
					t.Errorf("%s/%s storage copies exceed their pre-write input-derived allowance: %d > %d", shape, sample.eventType, figure.AllocatedBytes, storageAllowance*copies)
				}
			}
		})
	}
}

func TestNamedVersionWriterOmitsDiffAndKeepsItsStorageBudget(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	previous := eventBoundaryText("ascii", 7337, 9000)
	issue := createInteractionIssue(t, handler, eventsProject, "Named version bytes", previous)
	var latest eventsPayload
	const namedSummary = "A bounded named version"
	// Frozen before the write: restoring the 4 KiB old diff or adding an unexpected output field exceeds this bound.
	preWriteJSONBound := artifactVersionJSONBound(t, "spec.md", namedSummary, 1, nil)
	for index := range 2 {
		current := eventBoundaryText("ascii", uint64(index+7338), 9000)
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops":     []map[string]string{{"op": "replace", "find": previous, "with": current}},
			"summary": namedSummary, "actor": sessionActor(),
		})
		if response.Code != http.StatusOK {
			t.Fatalf("write the real named version: status=%d body=%.600s", response.Code, response.Body.String())
		}
		var raw, actorJSON []byte
		if err := database.Pool.QueryRow(t.Context(), `select payload, actor from events where type = 'artifact.version' and payload->>'artifact_id' = $1 order by id desc limit 1`, issue.PrimaryArtifactID).Scan(&raw, &actorJSON); err != nil {
			t.Fatal(err)
		}
		latest = eventsPayload{source: "POST /api/v1/artifacts/{id}/edits", owner: eventsOnIssue, payload: decodeEventsPayload(t, "the actual named writer", raw)}
		if err := json.Unmarshal(actorJSON, &latest.actor); err != nil {
			t.Fatal(err)
		}
		if !versionPartsOf(t, latest).version.Named {
			t.Error("the route's artifact.version is not named")
		}
		if _, present := latest.payload["diff"]; present {
			t.Error("the actual named-version writer stored a diff")
		}
		if got := int64(encodedSize(t, latest.payload)); got > preWriteJSONBound {
			t.Errorf("the actual named-version payload JSON is %d bytes, beyond its pre-write bound %d", got, preWriteJSONBound)
		}
		if diff := preRuleUnifiedDiff(previous, current); len(diff) != preRuleDiffBytes {
			t.Fatalf("the real named edit would produce only %d old-writer diff bytes", len(diff))
		}
		previous = current
	}
	settleEventsFixture(t, database, served)
	figure := measureEventCopies(t, &eventsFixture{database: database, broker: served.deps.Events}, "artifact.version", latest, eventsBatch)
	const strictNamedVersionBudget = 3484
	parts := versionPartsOf(t, latest)
	t.Logf("events named writer: metadata_shape=short-summary authors=%d references=%d rows=%d allocated_bytes=%d payload_text_bytes=%d payload_stored_bytes=%d strict_fixture_bytes_per_event=%d universal_type_cap=false",
		len(parts.version.Authors), len(parts.changes.Targets), figure.Rows, figure.AllocatedBytes, figure.PayloadBytes, figure.StoredBytes, strictNamedVersionBudget)
	if figure.AllocatedBytes > strictNamedVersionBudget*int64(figure.Rows) {
		t.Errorf("the actual named writer's payload costs %d bytes over %d storage copies, beyond the unchanged %d-byte budget", figure.AllocatedBytes, figure.Rows, strictNamedVersionBudget)
	}
}

func TestCommentEventBytesGrowWithTheAcceptedFollowerSet(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, eventsProject, "Follower event growth", "A fixed spec.")
	const askQuestion = "A fixed question?"
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+eventsIssue+"/asks", map[string]any{"question": askQuestion}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("open the follower fixture ask: status=%d body=%s", response.Code, response.Body.String())
	}
	ask := decodeBody[model.Ask](t, response)
	if _, err := database.Pool.Exec(t.Context(), `alter table events set (autovacuum_enabled = off, toast.autovacuum_enabled = off)`); err != nil {
		t.Fatal(err)
	}
	pages, indexes := eventsAllowancePages(t, database)
	const body = "The body is identical at both follower counts."
	const rows = 32
	const idBytes = 36
	followers := 0
	var previousArrayBytes int64
	for _, count := range []int{8, 512} {
		for followers < count {
			session := eventBoundaryText("ascii", uint64(90000+followers), idBytes)
			followed := dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+ask.ID+"/followers/"+session, nil, "alice")
			if followed.Code != http.StatusNoContent {
				t.Fatalf("follow through the real route at follower %d: status=%d body=%.600s", followers+1, followed.Code, followed.Body.String())
			}
			followers++
		}
		held := readAskFollowers(t, handler, ask.ID)
		if len(held) != count {
			t.Fatalf("the route accepted %d followers but the ask reads %d", count, len(held))
		}
		wantArrayBytes := int64(len(held) * (idBytes + 4))
		// Frozen before the batch from independently read follower count and supplied text lengths.
		preWriteJSONBound := commentFixedEnvelopeBytes + eventJSONTextBytes(t, body) + eventJSONTextBytes(t, askQuestion) + wantArrayBytes
		preWriteStorageAllowance := eventStorageAllowance(preWriteJSONBound, pages, indexes, rows)
		settleEventsFixture(t, database, served)
		through := eventsScalar[int64](t, database, "the event cursor before the route growth batch", `select max(id) from events`)
		before := eventsTableSize(t, database)
		for range rows {
			createThreadComment(t, handler, eventsIssue, map[string]any{"body": body, "ask_id": ask.ID}, "alice")
		}
		settleEventsFixture(t, database, served)
		var actualRows int
		var payloadBytes, maxPayloadBytes, storedBytes, arrayBytes int64
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*)::int, sum(octet_length(payload::text)), max(octet_length(payload::text)),
			       sum(pg_column_size(payload)), min(octet_length((payload->'ask_sessions')::text))
			from events where id > $1 and type = 'comment.created'
		`, through).Scan(&actualRows, &payloadBytes, &maxPayloadBytes, &storedBytes, &arrayBytes); err != nil {
			t.Fatal(err)
		}
		if actualRows != rows {
			t.Fatalf("the real route wrote %d comment events, want %d", actualRows, rows)
		}
		if wrong := eventsScalar[int64](t, database, "the comments whose follower set or body changed", `
			select count(*) from events where id > $1 and type = 'comment.created'
			and (jsonb_array_length(payload->'ask_sessions') <> $2 or payload->>'body' <> $3)
		`, through, count, body); wrong != 0 {
			t.Errorf("%d real comment events lost followers or changed the fixed body", wrong)
		}
		if arrayBytes != wantArrayBytes {
			t.Errorf("%d fixed-length follower strings occupy %d JSONB-text array bytes, want n*(36+4)=%d", count, arrayBytes, wantArrayBytes)
		}
		if maxPayloadBytes > preWriteJSONBound {
			t.Errorf("comment.created at %d followers wrote %d JSONB-text bytes, beyond pre-write bound %d", count, maxPayloadBytes, preWriteJSONBound)
		}
		allocated := eventsTableSize(t, database) - before
		if allocated > preWriteStorageAllowance*rows {
			t.Errorf("comment.created at %d followers allocated %d bytes over %d rows, beyond pre-write allowance %d", count, allocated, rows, preWriteStorageAllowance*rows)
		}
		t.Logf("events follower growth: source=actual-http type=comment.created followers=%d follower_id_bytes=%d body_bytes=%d rows=%d allocated_bytes=%d payload_text_bytes=%d payload_stored_bytes=%d follower_array_text_bytes=%d prewrite_json_bound=%d prewrite_storage_bytes_per_event=%d allocated_bytes_per_event=%.6f array_formula=n*(id_bytes+4) universal_type_cap=false",
			count, idBytes, len(body), actualRows, allocated, payloadBytes, storedBytes, arrayBytes, preWriteJSONBound, preWriteStorageAllowance, float64(allocated)/float64(actualRows))
		if previousArrayBytes != 0 {
			t.Logf("events follower growth delta: extra_followers=%d extra_array_text_bytes=%d expected_extra_bytes=%d", 512-8, arrayBytes-previousArrayBytes, (512-8)*(idBytes+4))
		}
		previousArrayBytes = arrayBytes
	}
}

func requireNewNamedEventReads(t *testing.T, reads map[string][]eventsAnswer, after int64) {
	t.Helper()
	for _, name := range []string{"GET /api/v1/events/log", "GET /api/v2/events", "the live feed's replay from a cursor"} {
		found := 0
		for _, answer := range reads[name] {
			var event struct {
				ID      int64           `json:"id"`
				Type    string          `json:"type"`
				Payload map[string]any  `json:"payload"`
				Event   json.RawMessage `json:"event"`
			}
			if err := json.Unmarshal(answer.bytes, &event); err != nil {
				t.Fatal(err)
			}
			if len(event.Event) != 0 {
				if err := json.Unmarshal(event.Event, &event); err != nil {
					t.Fatal(err)
				}
			}
			if event.ID <= after || event.Type != "artifact.version" {
				continue
			}
			version, _ := event.Payload["version"].(map[string]any)
			if version["named"] != true {
				continue
			}
			found++
			if _, present := event.Payload["diff"]; present {
				t.Errorf("%s serves a diff from new named event %d", name, event.ID)
			}
		}
		if found == 0 {
			t.Errorf("%s read no newly written named artifact.version event", name)
		}
	}
}

func TestNamedVersionMetadataGrowthIsSeparateFromDiffSaving(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, eventsProject, "Version metadata", "The spec.")
	var references []string
	for index := range 100 {
		name := "metadata-ref-" + strconv.Itoa(index) + "-" + strings.ToLower(eventBoundaryText("ascii", uint64(index+50000), 160)) + ".md"
		document := createIssueDocument(t, handler, eventsIssue, name, "A referenced document.")
		references = append(references, "dispatch://"+eventsIssue+"/artifact/"+document.Slug)
	}
	type metadataSample struct {
		payload   eventsPayload
		jsonBound int64
	}
	var samples []metadataSample
	for _, shape := range []struct {
		name, summary string
		references    int
	}{
		{name: "small", summary: "A short summary"},
		{name: "summary", summary: eventBoundaryText("ascii", 98765, contracts.DispatchEventBodyMax)},
		{name: "references", summary: "A short summary", references: 100},
	} {
		docName := "metadata-source-" + shape.name + ".md"
		document := createIssueDocument(t, handler, eventsIssue, docName, "Metadata marker.")
		current := "Metadata marker changed."
		var linked []string
		if shape.references > 0 {
			linked = references[:shape.references]
			current += "\n\n" + strings.Join(linked, "\n\n")
		}
		preWriteJSONBound := artifactVersionJSONBound(t, docName, shape.summary, 1, linked)
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
			"ops":     []map[string]string{{"op": "replace", "find": "Metadata marker.", "with": current}},
			"summary": shape.summary, "actor": sessionActor(),
		})
		if response.Code != http.StatusOK {
			t.Fatalf("write the %s metadata shape: status=%d body=%.600s", shape.name, response.Code, response.Body.String())
		}
		var raw, actorJSON []byte
		if err := database.Pool.QueryRow(t.Context(), `
			select payload, actor from events where type = 'artifact.version' and payload->>'artifact_id' = $1 order by id desc limit 1
		`, document.ID).Scan(&raw, &actorJSON); err != nil {
			t.Fatal(err)
		}
		sample := eventsPayload{source: shape.name, owner: eventsOnIssue, payload: decodeEventsPayload(t, shape.name, raw)}
		if err := json.Unmarshal(actorJSON, &sample.actor); err != nil {
			t.Fatal(err)
		}
		parts := versionPartsOf(t, sample)
		if !parts.version.Named || parts.version.Summary == nil || *parts.version.Summary != shape.summary {
			t.Fatalf("the %s writer did not retain its complete named summary", shape.name)
		}
		namedArtifacts := 0
		for _, target := range parts.changes.Targets {
			if target.Kind == "artifact" {
				namedArtifacts++
			}
		}
		if namedArtifacts != shape.references {
			t.Errorf("the %s real version event names %d artifact references, want %d", shape.name, namedArtifacts, shape.references)
		}
		if _, present := sample.payload["diff"]; present {
			t.Errorf("the %s metadata shape stored a diff", shape.name)
		}
		payloadJSON := int64(encodedSize(t, sample.payload))
		if payloadJSON > preWriteJSONBound {
			t.Errorf("the %s artifact.version payload JSON is %d bytes, beyond its pre-write bound %d", shape.name, payloadJSON, preWriteJSONBound)
		}
		t.Logf("events version metadata: source=actual-http shape=%s type=artifact.version authors=%d artifact_references=%d all_references=%d summary_utf16_units=%d payload_json_bytes=%d prewrite_json_bound=%d universal_3484_byte_cap=false",
			shape.name, len(parts.version.Authors), namedArtifacts, len(parts.changes.Targets), itemblocks.Units16(shape.summary), payloadJSON, preWriteJSONBound)
		samples = append(samples, metadataSample{payload: sample, jsonBound: preWriteJSONBound})
	}
	settleEventsFixture(t, database, served)
	pages, indexes := eventsAllowancePages(t, database)
	fixture := &eventsFixture{database: database, broker: served.deps.Events}
	const copies = 32
	for _, sample := range samples {
		figure := measureEventCopies(t, fixture, "artifact.version", sample.payload, copies)
		storageAllowance := eventStorageAllowance(sample.jsonBound, pages, indexes, copies)
		t.Logf("events version metadata storage: shape=%s rows=%d allocated_bytes=%d payload_text_bytes=%d payload_stored_bytes=%d prewrite_json_bound=%d prewrite_storage_bytes_per_event=%d universal_3484_byte_cap=false",
			sample.payload.source, figure.Rows, figure.AllocatedBytes, figure.PayloadBytes, figure.StoredBytes, sample.jsonBound, storageAllowance)
		if figure.AllocatedBytes > storageAllowance*copies {
			t.Errorf("the %s artifact.version copies allocated %d bytes, beyond pre-write allowance %d", sample.payload.source, figure.AllocatedBytes, storageAllowance*copies)
		}
	}
}
