//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestPreparedBindingsRejectUnverifiedValues(t *testing.T) {
	t.Parallel()
	leftTime := time.Date(2025, 1, 2, 3, 4, 5, 123000000, time.UTC)
	rightTime := leftTime.Add(time.Hour)
	leftID := "11111111-1111-4111-8111-111111111111"
	rightID := "22222222-2222-4222-8222-222222222222"
	makePair := func() (*r4Observation, *r4Observation) {
		left, right := r4PreparedNewObservation("B"), r4PreparedNewObservation("H")
		for _, side := range []struct {
			obs *r4Observation
			id  string
			at  time.Time
		}{{left, leftID, leftTime}, {right, rightID, rightTime}} {
			body, err := json.Marshal(map[string]any{"id": side.id, "created_at": side.at.Format(time.RFC3339Nano), "write_recipients": map[string]any{"known": true, "event_ids": []any{}, "items": []any{map[string]any{"kind": "session", "id": "recipient-a", "state": "delivered", "session_id": "recipient-a"}}}, "error": "diagnostic literal 2025-01-01T01:02:03Z"})
			if err != nil {
				t.Fatal(err)
			}
			side.obs.Answers["created"] = identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusCreated, Header: http.Header{"Content-Type": {"application/json"}}, Body: body}
			r4PreparedRememberSource(side.obs, "answer:created:$.id", r4PreparedSource{Value: side.id, Source: "artifacts[name=fixture].id"})
			r4PreparedRememberSource(side.obs, "answer:created:$.created_at", r4PreparedSource{Value: side.at.Format(time.RFC3339Nano), Source: "artifacts[name=fixture].created_at", Clock: true})
		}
		return left, right
	}
	compare := func(left, right *r4Observation) identifierComparisonResult {
		var cfg r4ComparisonConfig
		if err := r4PreparedBindObservations(&cfg, left, right); err != nil {
			return identifierComparisonResult{Differences: []string{err.Error()}}
		}
		return compareR4BToH(*left, *right, cfg)
	}
	mutate := func(obs *r4Observation, change func(map[string]any)) {
		answer := obs.Answers["created"]
		body, err := decodeStrictJSON(answer.Body)
		if err != nil {
			t.Fatal(err)
		}
		change(body.(map[string]any))
		answer.Body, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		obs.Answers["created"] = answer
	}
	t.Run("source-verified-values", func(t *testing.T) {
		left, right := makePair()
		result := compare(left, right)
		if !result.Equal || len(result.Bindings) < 2 {
			t.Fatalf("source-verified values did not compare with a path audit: equal=%t bindings=%d differences=%v", result.Equal, len(result.Bindings), result.Differences)
		}
	})
	for _, control := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"unrelated-uuid", func(body map[string]any) { body["id"] = "33333333-3333-4333-8333-333333333333" }},
		{"preexisting-timestamp", func(body map[string]any) { body["created_at"] = rightTime.Add(time.Second).Format(time.RFC3339Nano) }},
		{"changed-recipient", func(body map[string]any) {
			body["write_recipients"].(map[string]any)["items"].([]any)[0].(map[string]any)["session_id"] = "recipient-b"
		}},
		{"timestamp-looking-diagnostic-literal", func(body map[string]any) { body["error"] = "diagnostic literal 2025-01-01T01:02:04Z" }},
		{"unknown-member", func(body map[string]any) { body["unknown"] = "value" }},
	} {
		t.Run(control.name, func(t *testing.T) {
			left, right := makePair()
			mutate(right, control.change)
			if result := compare(left, right); result.Equal {
				t.Fatal("corrupted observation compared equal")
			}
		})
	}
	t.Run("unbound-uuid", func(t *testing.T) {
		left, right := r4PreparedNewObservation("B"), r4PreparedNewObservation("H")
		r4PreparedObserveRow(left, "unrelated", "row", map[string]any{"value": leftID})
		r4PreparedObserveRow(right, "unrelated", "row", map[string]any{"value": rightID})
		if result := compare(left, right); result.Equal {
			t.Fatal("unbound UUIDs compared equal")
		}
	})
	t.Run("stored-timestamp-in-a-read", func(t *testing.T) {
		caseStart := leftTime.Add(-time.Hour)
		stored := leftTime.Add(-30 * time.Minute)
		makeRead := func(role, method string, served time.Time) *r4Observation {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: caseStart, End: leftTime.Add(time.Minute)}
			body, err := json.Marshal(map[string]any{"updated_at": served.Format(time.RFC3339Nano)})
			if err != nil {
				t.Fatal(err)
			}
			obs.Answers["read"] = identifierObservedAnswer{Method: method, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: body,
				Window: identifierTimeWindow{Start: leftTime, End: leftTime.Add(time.Second)}}
			r4PreparedRememberSource(obs, "answer:read:$.updated_at", r4PreparedSource{Value: stored.Format(time.RFC3339Nano), Source: "delivery_settings.updated_at", Clock: true})
			return obs
		}
		if result := compare(makeRead("B", http.MethodGet, stored), makeRead("H", http.MethodGet, stored)); !result.Equal {
			t.Fatalf("a read's stored source timestamp written before the read did not bind: %v", result.Differences)
		}
		if result := compare(makeRead("B", http.MethodPost, stored), makeRead("H", http.MethodPost, stored)); result.Equal {
			t.Fatal("a write's timestamp written before its own request bound as preexisting")
		}
		if result := compare(makeRead("B", http.MethodGet, stored), makeRead("H", http.MethodGet, stored.Add(time.Second))); result.Equal {
			t.Fatal("a read's timestamp that differs from its stored source bound")
		}
	})
	t.Run("log-time-in-the-observed-window", func(t *testing.T) {
		makeLog := func(role string, at time.Time) *r4Observation {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: leftTime, End: leftTime.Add(time.Minute)}
			r4PreparedObserveLog(obs, "dispatch", []string{`{"time":"` + at.Format(time.RFC3339Nano) + `","level":"INFO","msg":"wrote"}`})
			return obs
		}
		inside := leftTime.Add(time.Second)
		if result := compare(makeLog("B", inside), makeLog("H", inside.Add(time.Second))); !result.Equal {
			t.Fatalf("log times inside the observed window did not bind: %v", result.Differences)
		}
		if result := compare(makeLog("B", inside), makeLog("H", leftTime.Add(-time.Second))); result.Equal {
			t.Fatal("a log time before the observed window bound")
		}
	})
	t.Run("watched-write", func(t *testing.T) {
		type side struct {
			written, served time.Time
			writer          identifierTimeWindow
		}
		seeded := func(written time.Time) side {
			return side{written: written, served: written, writer: identifierTimeWindow{Start: written.Add(-time.Millisecond), End: written.Add(time.Millisecond)}}
		}
		// Each control's observations take roles of their own: a role and its window's start key
		// the sources and the writes remembered for an observation.
		makeSync := func(t *testing.T, role string, at side, sourced, watched bool) *r4Observation {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: leftTime.Add(-time.Hour), End: leftTime.Add(time.Minute)}
			body, err := json.Marshal(map[string]any{"created_at": at.served.Format(time.RFC3339Nano)})
			if err != nil {
				t.Fatal(err)
			}
			obs.Answers["synced"] = identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: body,
				Window: identifierTimeWindow{Start: leftTime, End: leftTime.Add(time.Second)}}
			const column = "architecture_sources[fixture].created_at"
			if sourced {
				r4PreparedRememberSource(obs, "answer:synced:$.created_at", r4PreparedSource{Value: at.written.Format(time.RFC3339Nano), Source: column, Clock: true})
			}
			if watched {
				r4PreparedRememberWrite(t, obs, column, r4PreparedWrite{Operation: "fixture seed", Window: at.writer, Value: at.written.Format(time.RFC3339Nano)})
			}
			return obs
		}
		left, right := seeded(leftTime.Add(-20*time.Minute)), seeded(leftTime.Add(-10*time.Minute))
		changed := right
		changed.served = right.served.Add(time.Second)
		outside := right
		outside.writer = identifierTimeWindow{Start: right.written.Add(time.Millisecond), End: right.written.Add(2 * time.Millisecond)}
		late := right
		late.writer.End = leftTime.Add(time.Millisecond)
		for _, control := range []struct {
			name             string
			right            side
			sourced, watched bool
			equal            bool
		}{
			{"written-before-the-request", right, true, true, true},
			{"value-differs-from-its-source", changed, true, true, false},
			{"no-source", right, false, true, false},
			{"no-watched-write", right, true, false, false},
			{"value-outside-its-writer-window", outside, true, true, false},
			{"writer-ends-after-the-request-began", late, true, true, false},
		} {
			t.Run(control.name, func(t *testing.T) {
				result := compare(makeSync(t, "B "+control.name, left, control.sourced, control.watched), makeSync(t, "H "+control.name, control.right, control.sourced, control.watched))
				if result.Equal != control.equal {
					t.Fatalf("equal=%t, want %t: %v", result.Equal, control.equal, result.Differences)
				}
				preexisting := false
				for _, binding := range result.Bindings {
					preexisting = preexisting || (binding.Kind == "preexisting-timestamp" && strings.HasSuffix(binding.Path, "$.created_at"))
				}
				if control.equal && !preexisting {
					t.Fatalf("the watched value bound without a preexisting-timestamp record: %v", result.Bindings)
				}
			})
		}
	})
	t.Run("payload-copy-of-a-row-a-later-event-reached", func(t *testing.T) {
		// The copied row reads unchanged, as a later event whose created_at is not past it leaves
		// it (events.Broker's greatest), so only its last_seq tells the later write apart.
		makeCopy := func(t *testing.T, role string, at time.Time, lastSeq json.Number) *r4Observation {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: leftTime, End: leftTime.Add(time.Minute)}
			stamp := at.Format(time.RFC3339Nano)
			r4PreparedObserveRow(obs, "events", "id=2", map[string]any{"type": "issue.created", "payload": map[string]any{"updated_at": stamp}})
			row := map[string]any{"key": "R4AT-1", "updated_at": stamp, "last_seq": lastSeq}
			sources, err := r4PreparedArchCopySources(r4PreparedSourceCatalog{"issues": {row}}, "issues", row, "last_seq", 1, map[string]string{"updated_at": "updated_at"})
			switch {
			case err == nil:
				r4PreparedRememberSource(obs, "table:events[id=2].payload.updated_at", sources["updated_at"])
			case lastSeq == "1":
				t.Fatalf("the copy of a row its own event's write left was refused: %v", err)
			}
			return obs
		}
		inside := leftTime.Add(time.Second)
		if result := compare(makeCopy(t, "B copy", inside, "1"), makeCopy(t, "H copy", inside.Add(time.Second), "1")); !result.Equal {
			t.Fatalf("a copy of the row its own event's write left did not bind: %v", result.Differences)
		}
		if result := compare(makeCopy(t, "B reached copy", inside, "1"), makeCopy(t, "H reached copy", inside.Add(time.Second), "2")); result.Equal {
			t.Fatal("a copy bound to a row a later event's write had reached")
		}
	})
	t.Run("historical-rows-named-by-what-they-are", func(t *testing.T) {
		// One side's generated values: the comment's document and the block its quote stands in,
		// another block, the comment and another comment, a direct message, and the receipts of
		// the comment's one attempt, settled and then resumed, with the other comment's receipt
		// between them. That receipt commits first on H, so each side's owner seqs name other
		// receipts.
		type side struct {
			artifact, block, otherBlock, comment, other, message string
			events, seqs                                         [3]json.Number
			at                                                   time.Time
		}
		bSide := side{
			artifact: "a1111111-1111-4111-8111-111111111111", block: "b1111111-1111-4111-8111-111111111111", otherBlock: "b1111111-1111-4111-8111-11111111111f",
			comment: "c1111111-1111-4111-8111-111111111111", other: "c1111111-1111-4111-8111-11111111111f", message: "e1111111-1111-4111-8111-111111111111",
			events: [3]json.Number{"10", "11", "12"}, seqs: [3]json.Number{"5", "6", "7"}, at: leftTime,
		}
		hSide := side{
			artifact: "a2222222-2222-4222-8222-222222222222", block: "b2222222-2222-4222-8222-222222222222", otherBlock: "b2222222-2222-4222-8222-22222222222f",
			comment: "c2222222-2222-4222-8222-222222222222", other: "c2222222-2222-4222-8222-22222222222f", message: "e2222222-2222-4222-8222-222222222222",
			events: [3]json.Number{"21", "20", "22"}, seqs: [3]json.Number{"6", "5", "7"}, at: rightTime,
		}
		catalogOf := func(s side) r4PreparedSourceCatalog {
			stamp := func(seconds int) string {
				return s.at.Add(time.Duration(seconds) * time.Second).Format(time.RFC3339Nano)
			}
			receipt := func(index int, comment string) map[string]any {
				return map[string]any{"id": s.events[index], "issue_key": "R4AT-1", "seq": s.seqs[index], "type": "comment.delivery", "created_at": stamp(5 + index),
					"payload": map[string]any{"comment_id": comment, "target": "session:s", "attempt": json.Number("1")}}
			}
			return r4PreparedSourceCatalog{
				"issues":    {{"key": "R4AT-1"}},
				"artifacts": {{"id": s.artifact, "issue_key": "R4AT-1", "name": "spec", "slug": "spec"}},
				"document_blocks": {
					{"artifact_id": s.artifact, "block_id": s.block, "text_sha256": "quoted-sum"},
					{"artifact_id": s.artifact, "block_id": s.otherBlock, "text_sha256": "other-sum"},
				},
				"comments": {
					{"id": s.comment, "issue_key": "R4AT-1", "body": "first", "created_at": stamp(0),
						"anchor": map[string]any{"artifact_id": s.artifact, "block_id": s.block, "mark_id": s.comment}},
					{"id": s.other, "issue_key": "R4AT-1", "body": "second", "created_at": stamp(1)},
				},
				"comment_deliveries": {{"comment_id": s.comment, "target": "session:s", "attempt": json.Number("1"), "created_at": stamp(2)}},
				"messages":           {{"id": s.message, "body": "direct", "created_at": stamp(3)}},
				"message_deliveries": {{"message_id": s.message, "attempt": json.Number("1"), "created_at": stamp(4)}},
				"events":             {receipt(0, s.comment), receipt(1, s.other), receipt(2, s.comment)},
			}
		}
		observe := func(role string, s side, change func(comment, message map[string]any, receipts []map[string]any)) (*r4Observation, r4PreparedSourceCatalog) {
			catalog := catalogOf(s)
			stored := func(table, column string) any { return catalog[table][0][column] }
			comment := map[string]any{
				"id": s.comment, "issue_key": "R4AT-1", "body": "first", "created_at": stored("comments", "created_at"),
				"anchor": map[string]any{"artifact_id": s.artifact, "block_id": s.block, "mark_id": s.comment, "quote": "quick brown"},
				"deliveries": []any{map[string]any{"comment_id": s.comment, "target": "session:s", "attempt": json.Number("1"), "state": "failed",
					"created_at": stored("comment_deliveries", "created_at")}},
			}
			message := map[string]any{
				"id": s.message, "body": "direct", "created_at": stored("messages", "created_at"),
				"deliveries": []any{map[string]any{"message_id": s.message, "attempt": json.Number("1"), "delivery": "steer", "state": "failed",
					"created_at": stored("message_deliveries", "created_at")}},
				"write_recipients": map[string]any{"known": true, "event_ids": []any{}, "items": []any{map[string]any{
					"kind": "session", "id": "s", "state": "failed", "attempts": []any{map[string]any{
						"item_id": s.message, "target": "session:s", "state": "failed", "delivery": "steer", "kept": false, "attempt": json.Number("1"),
					}},
				}}},
			}
			receipts := []map[string]any{maps.Clone(catalog["events"][0]), maps.Clone(catalog["events"][2])}
			if change != nil {
				change(comment, message, receipts)
			}
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: s.at.Add(-time.Minute), End: s.at.Add(time.Hour)}
			for name, answer := range map[string]any{"comments": []any{comment}, "message": message} {
				body, err := json.Marshal(answer)
				if err != nil {
					t.Fatal(err)
				}
				obs.Answers[name] = identifierObservedAnswer{Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: body,
					Window: identifierTimeWindow{Start: s.at.Add(time.Minute), End: s.at.Add(2 * time.Minute)}}
				decoded, err := decodeStrictJSON(body)
				if err != nil {
					t.Fatal(err)
				}
				catalog.observe(obs, "answer:"+name+":$", "", decoded, r4PreparedResource{})
			}
			for index, receipt := range receipts {
				key := []string{"receipt=settled", "receipt=resumed"}[index]
				r4PreparedObserveRow(obs, "receipts", key, receipt)
				catalog.observe(obs, "table:receipts["+key+"]", "", receipt, r4PreparedResource{})
			}
			t.Cleanup(func() { r4PreparedSourceFacts.Delete(r4PreparedSourceKey{obs.Role, obs.Window.Start}) })
			return obs, catalog
		}
		// Each side's receipt seq is that side's own stored seq of the event its row names, as the
		// historical family holds a copied seq (r4PreparedSeqRule).
		compareSides := func(left, right *r4Observation, leftCatalog, rightCatalog r4PreparedSourceCatalog) identifierComparisonResult {
			storedSeq := func(obs *r4Observation, catalog r4PreparedSourceCatalog, key string) any {
				for _, row := range obs.Tables["receipts"] {
					if event := catalog.find("events", map[string]any{"id": row.Columns["id"]}); row.Key == key && event != nil {
						return event["seq"]
					}
				}
				return nil
			}
			var cfg r4ComparisonConfig
			for _, key := range []string{"receipt=settled", "receipt=resumed"} {
				leftSeq, rightSeq := storedSeq(left, leftCatalog, key), storedSeq(right, rightCatalog, key)
				cfg.TablePermissions = append(cfg.TablePermissions, r4TablePermission{RuleID: r4PreparedSeqRule, Location: r4TableLocation("receipts", key, "seq"),
					Check: func(l, r any) error {
						if l != leftSeq || r != rightSeq {
							return fmt.Errorf("seq left=%v right=%v, stored left=%v right=%v", l, r, leftSeq, rightSeq)
						}
						return nil
					}})
			}
			if err := r4PreparedBindObservations(&cfg, left, right); err != nil {
				return identifierComparisonResult{Differences: []string{err.Error()}}
			}
			return compareR4BToH(*left, *right, cfg)
		}
		left, leftCatalog := observe("B historical rows", bSide, nil)
		right, rightCatalog := observe("H historical rows", hSide, nil)
		result := compareSides(left, right, leftCatalog, rightCatalog)
		if !result.Equal {
			t.Fatalf("rows named by what they are did not compare: %v", result.Differences)
		}
		bound := map[string]string{}
		for _, binding := range result.Bindings {
			bound[binding.Path] = binding.Source
		}
		for path, want := range map[string]string{
			"answer:comments:$[0].id":                                        "comments[",
			"answer:comments:$[0].anchor.mark_id":                            "comments[",
			"answer:comments:$[0].anchor.block_id":                           "/document_blocks[text_sha256=quoted-sum].block_id",
			"answer:comments:$[0].deliveries[0].created_at":                  "/target=session:s,attempt=1.created_at",
			"answer:message:$.deliveries[0].created_at":                      "/attempt=1.created_at",
			"answer:message:$.write_recipients.items[0].attempts[0].item_id": "messages[",
			"table:receipts[receipt=settled].id":                             "events[subject-sha256=",
			"table:receipts[receipt=resumed].id":                             "events[subject-sha256=",
		} {
			if !strings.Contains(bound[path], want) {
				t.Errorf("%s bound to %q, want a source holding %q", path, bound[path], want)
			}
		}
		for _, control := range []struct {
			name   string
			change func(comment, message map[string]any, receipts []map[string]any)
		}{
			{"comment-another-comment", func(comment, _ map[string]any, _ []map[string]any) { comment["id"] = hSide.other }},
			{"anchor-block-of-other-text", func(comment, _ map[string]any, _ []map[string]any) {
				comment["anchor"].(map[string]any)["block_id"] = hSide.otherBlock
			}},
			{"delivery-time-of-its-message", func(_, message map[string]any, _ []map[string]any) {
				message["deliveries"].([]any)[0].(map[string]any)["created_at"] = message["created_at"]
			}},
			{"item-no-post-holds", func(_, message map[string]any, _ []map[string]any) {
				message["write_recipients"].(map[string]any)["items"].([]any)[0].(map[string]any)["attempts"].([]any)[0].(map[string]any)["item_id"] = "f2222222-2222-4222-8222-222222222222"
			}},
			{"receipt-of-the-other-settlement", func(_, _ map[string]any, receipts []map[string]any) { receipts[1]["id"] = receipts[0]["id"] }},
		} {
			t.Run(control.name, func(t *testing.T) {
				left, leftCatalog := observe("B "+control.name, bSide, nil)
				right, rightCatalog := observe("H "+control.name, hSide, control.change)
				if result := compareSides(left, right, leftCatalog, rightCatalog); result.Equal {
					t.Fatal("a value naming another row than its counterpart's compared equal")
				}
			})
		}
	})
	t.Run("historical-replay-echoes-the-key-its-side-sent", func(t *testing.T) {
		// Each side replays its stored broadcast under the key the case sent on that side, and
		// each answer names that key back (api/request_keys.go:562 at B, :569 at H). The comparison pairs the B
		// key with the H key and no other value.
		for _, form := range r4PreparedHistoryIDForms {
			if r4PreparedHoldsLoneCR(form.id) {
				continue
			}
			t.Run(form.name, func(t *testing.T) {
				key := func(side string) string { return fmt.Sprintf("r4p17-hbc-W-%s-empty-%s", form.name, side) }
				replay := func(role, echoed string) (*r4Observation, httpAnswer) {
					answer := httpAnswer{status: http.StatusBadRequest, body: []byte(`{"error":{"code":"BROADCAST_EMPTY"}}`),
						header: http.Header{"Content-Type": {"application/json"}, contracts.IdempotencyKeyHeader: {echoed}}}
					obs := r4PreparedNewObservation(role)
					r4PreparedObserveAnswer(obs, "replay", http.MethodPost, answer, identifierTimeWindow{Start: leftTime, End: rightTime})
					return obs, answer
				}
				compareKeys := func(left, right *r4Observation, paired bool) identifierComparisonResult {
					cfg := r4ComparisonConfig{IDBinder: newIdentifierIDBinder()}
					if paired {
						if err := cfg.IDBinder.BindPair(key("b"), key("h"), "request_keys.idempotency_key"); err != nil {
							t.Fatal(err)
						}
					}
					if err := r4PreparedBindObservations(&cfg, left, right); err != nil {
						return identifierComparisonResult{Differences: []string{err.Error()}}
					}
					return compareR4BToH(*left, *right, cfg)
				}
				left, leftAnswer := replay("B replay "+form.name, key("b"))
				right, rightAnswer := replay("H replay "+form.name, key("h"))
				for _, err := range []error{r4PreparedEchoedKey(leftAnswer, key("b")), r4PreparedEchoedKey(rightAnswer, key("h"))} {
					if err != nil {
						t.Fatalf("a side's own key did not read as echoed: %v", err)
					}
				}
				if result := compareKeys(left, right, true); !result.Equal {
					t.Fatalf("each side's echoed key did not compare: %v", result.Differences)
				}
				if result := compareKeys(left, right, false); result.Equal {
					t.Fatal("two echoed keys no binding pairs compared equal")
				}
				otherForm := "lf"
				if form.name == otherForm {
					otherForm = "crlf"
				}
				for name, echoed := range map[string]string{
					"other-side-key":    key("b"),
					"key-not-sent":      key("x"),
					"changed-byte":      strings.ToUpper(key("h")),
					"trailing-space":    key("h") + " ",
					"key-of-other-form": fmt.Sprintf("r4p17-hbc-W-%s-empty-h", otherForm),
				} {
					t.Run(name, func(t *testing.T) {
						changed, changedAnswer := replay("H replay "+form.name+" "+name, echoed)
						if r4PreparedEchoedKey(changedAnswer, key("h")) == nil {
							t.Fatalf("H's replay naming %q read as echoing %q", echoed, key("h"))
						}
						// The other side's key compares equal by value alone, which is why each
						// side is held to the key it sent.
						if result := compareKeys(left, changed, true); echoed != key("b") && result.Equal {
							t.Fatalf("H's replay naming %q compared equal to B's", echoed)
						}
					})
				}
			})
		}
	})
	t.Run("historical-comment-list-etag-from-its-own-basis", func(t *testing.T) {
		// Each side's comment list carries the tag its own build's commentListETag and listETag
		// derive from that side's own issue, list basis, display parser version and build commit.
		// B and H write the raise and storage lines at a later parser version than W's (10 at B
		// 9021eea7 and H; this case stands in 9); W writes the older lines at version 8, and the
		// historical base seed the older lines at version 9
		// (r4PreparedCommentListDerivationOf). The bodies are equal, so the tags compare by
		// derivation.
		raised := r4PreparedCommentListDerivation{parser: 9, raisedBy: true}
		warning := r4PreparedCommentListDerivation{parser: 8}
		seed := r4PreparedCommentListDerivation{parser: 9}
		bBasis := r4PreparedCommentListBasis{watermark: 7, lastSeq: 29, createdMicros: leftTime.UnixMicro(), raisedBy: 811, epoch: leftTime.UnixMicro() - 1, storage: "0f1e"}
		hBasis := r4PreparedCommentListBasis{watermark: 8, lastSeq: 30, createdMicros: rightTime.UnixMicro(), raisedBy: 812, epoch: rightTime.UnixMicro() - 1, storage: "1e2f"}
		withField := func(change func(*r4PreparedCommentListBasis)) r4PreparedCommentListBasis {
			basis := hBasis
			change(&basis)
			return basis
		}
		const bCommit, hCommit = "fd466c8eb29549598b0eaa4e26aba8b8429543ab", "74cb076fd92e74cb076fd92e74cb076fd92e74cb"
		bTag, hTag := r4PreparedCommentListETag("R4AT-1", bBasis, bCommit, raised), r4PreparedCommentListETag("R4AT-2", hBasis, hCommit, raised)
		list := func(role, etag string) *r4Observation {
			obs := r4PreparedNewObservation(role)
			r4PreparedObserveAnswer(obs, "comments", http.MethodGet, httpAnswer{status: http.StatusOK, body: []byte(`[]`),
				header: http.Header{"Content-Type": {"application/json"}, "Etag": {etag}}}, identifierTimeWindow{Start: leftTime, End: rightTime})
			return obs
		}
		compareTags := func(left, right *r4Observation, leftDerived, rightDerived string) identifierComparisonResult {
			cfg := r4PreparedHistoryReadBindings(r4PreparedHistoryRead{etags: map[string]string{"comments": leftDerived}}, r4PreparedHistoryRead{etags: map[string]string{"comments": rightDerived}})
			if err := r4PreparedBindObservations(&cfg, left, right); err != nil {
				return identifierComparisonResult{Differences: []string{err.Error()}}
			}
			return compareR4BToH(*left, *right, cfg)
		}
		derived := func(result identifierComparisonResult) bool {
			return result.Equal && slices.ContainsFunc(result.Bindings, func(record identifierBindingRecord) bool { return record.Kind == "derived-etag" })
		}
		if result := compareTags(list("B comment list", bTag), list("H comment list", hTag), bTag, hTag); !derived(result) {
			t.Fatalf("each side's derived tag did not compare as derived: equal=%t bindings=%+v differences=%v", result.Equal, result.Bindings, result.Differences)
		}
		for name, etag := range map[string]string{
			"b-tag-on-h":        bTag,
			"other-side-basis":  r4PreparedCommentListETag("R4AT-2", bBasis, hCommit, raised),
			"other-raised-by":   r4PreparedCommentListETag("R4AT-2", withField(func(b *r4PreparedCommentListBasis) { b.raisedBy = bBasis.raisedBy }), hCommit, raised),
			"other-epoch":       r4PreparedCommentListETag("R4AT-2", withField(func(b *r4PreparedCommentListBasis) { b.epoch = bBasis.epoch }), hCommit, raised),
			"other-storage":     r4PreparedCommentListETag("R4AT-2", withField(func(b *r4PreparedCommentListBasis) { b.storage = bBasis.storage }), hCommit, raised),
			"other-side-commit": r4PreparedCommentListETag("R4AT-2", hBasis, bCommit, raised),
			"other-side-issue":  r4PreparedCommentListETag("R4AT-1", hBasis, hCommit, raised),
			"weak-tag":          "W/" + hTag,
			"not-the-function":  `"` + strings.Repeat("0", 64) + `"`,
		} {
			t.Run(name, func(t *testing.T) {
				if compareTags(list("B comment list "+name, bTag), list("H comment list "+name, etag), bTag, hTag).Equal {
					t.Fatalf("H's comment list tag %s compared equal", etag)
				}
			})
		}
		// An older build's tag is its own derivation's: W's lines at its parser version 8, the
		// historical base seed's older lines at version 9.
		for _, older := range []struct {
			name       string
			derivation r4PreparedCommentListDerivation
			wrong      map[string]r4PreparedCommentListDerivation
		}{
			{"warning", warning, map[string]r4PreparedCommentListDerivation{
				"version-9":           {parser: 9},
				"raised-lines":        {parser: 8, raisedBy: true},
				"head-raised-lines-9": raised,
			}},
			{"historical-base-seed", seed, map[string]r4PreparedCommentListDerivation{
				"version-8":    {parser: 8},
				"raised-lines": raised,
			}},
		} {
			t.Run(older.name, func(t *testing.T) {
				own := r4PreparedCommentListETag("R4AT-1", bBasis, bCommit, older.derivation)
				if result := compareTags(list(older.name+" comment list", own), list("H comment list", hTag), own, hTag); !derived(result) {
					t.Fatalf("%s's tag of its own derivation did not compare as derived: equal=%t differences=%v", older.name, result.Equal, result.Differences)
				}
				for name, wrong := range older.wrong {
					t.Run(name, func(t *testing.T) {
						tag := r4PreparedCommentListETag("R4AT-1", bBasis, bCommit, wrong)
						if tag == own {
							t.Fatalf("%s: the wrong derivation answered %s's own tag", name, older.name)
						}
						if compareTags(list(older.name+" comment list "+name, tag), list("H comment list", hTag), own, hTag).Equal {
							t.Fatalf("%s's comment list tag of derivation %+v compared equal", older.name, wrong)
						}
					})
				}
			})
		}
	})
	t.Run("historical-owed-seq-follows-its-own-outbox-order", func(t *testing.T) {
		// Two comments' resumed receipts settle in one order on B and in the other on H, so each
		// side's seqs, and the owed_seq its outbox recorded as it published them, name the other
		// receipt. Each side's ids follow its seqs, as one owner's events commit in id order, and
		// each side published its receipts in the order of their owed_seq.
		type receipt struct {
			id        json.Number
			seq, owed int64
			published time.Duration
		}
		bReceipts := map[string]receipt{"resumed-receipt|lone-cr": {"41", 28, 29, 2 * time.Second}, "resumed-receipt|mixed": {"40", 27, 28, time.Second}}
		hReceipts := map[string]receipt{"resumed-receipt|lone-cr": {"50", 27, 28, time.Second}, "resumed-receipt|mixed": {"51", 28, 29, 2 * time.Second}}
		number := func(value int64) json.Number { return json.Number(strconv.FormatInt(value, 10)) }
		observe := func(role string, receipts map[string]receipt, change func(stored r4PreparedStoredSequences, rows map[string]map[string]any)) (*r4Observation, r4PreparedStoredSequences) {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: leftTime, End: rightTime}
			stored := r4PreparedStoredSequences{seq: map[string]int64{}, owed: map[string]*int64{}, owner: map[string]string{},
				ownerLast: map[string]int64{}, published: map[string]time.Time{}}
			rows := map[string]map[string]any{}
			for table, r := range receipts {
				id, owed := r.id.String(), r.owed
				stored.seq[id], stored.owed[id], stored.owner[id], stored.ownerLast[id] = r.seq, &owed, "R4AT-1", 30
				stored.published[id] = leftTime.Add(r.published)
				rows[table] = map[string]any{"id": r.id, "type": "comment.delivery", "seq": number(r.seq), "owed_seq": number(r.owed)}
			}
			if change != nil {
				change(stored, rows)
			}
			for table, row := range rows {
				r4PreparedObserveRow(obs, table, "type=comment.delivery", row)
				r4PreparedRememberSource(obs, "table:"+table+"[type=comment.delivery].id", r4PreparedSource{Value: row["id"], Source: "events[" + table + "].id"})
			}
			t.Cleanup(func() { r4PreparedSourceFacts.Delete(r4PreparedSourceKey{obs.Role, obs.Window.Start}) })
			return obs, stored
		}
		compareOwed := func(left, right *r4Observation, b, h r4PreparedStoredSequences) identifierComparisonResult {
			cfg := r4ComparisonConfig{TablePermissions: r4PreparedPublishedSeqBindings(left, right, b, h)}
			if err := r4PreparedBindObservations(&cfg, left, right); err != nil {
				return identifierComparisonResult{Differences: []string{err.Error()}}
			}
			return compareR4BToH(*left, *right, cfg)
		}
		left, b := observe("B owed receipts", bReceipts, nil)
		right, h := observe("H owed receipts", hReceipts, nil)
		if result := compareOwed(left, right, b, h); !result.Equal {
			t.Fatalf("each side's owed_seq in its own outbox order did not compare: %v", result.Differences)
		}
		const lone, mixed = "resumed-receipt|lone-cr", "resumed-receipt|mixed"
		for _, control := range []struct {
			name   string
			change func(stored r4PreparedStoredSequences, rows map[string]map[string]any)
		}{
			{"not-its-stored-record", func(_ r4PreparedStoredSequences, rows map[string]map[string]any) { rows[lone]["owed_seq"] = number(29) }},
			{"reordered-against-its-records", func(stored r4PreparedStoredSequences, rows map[string]map[string]any) {
				high, low := int64(29), int64(28)
				stored.owed["50"], stored.owed["51"] = &high, &low
				rows[lone]["owed_seq"], rows[mixed]["owed_seq"] = number(high), number(low)
			}},
			{"one-record-two-owed", func(stored r4PreparedStoredSequences, _ map[string]map[string]any) {
				stored.published["51"] = stored.published["50"]
			}},
			{"missing-on-one-side", func(stored r4PreparedStoredSequences, rows map[string]map[string]any) {
				stored.owed["50"] = nil
				rows[lone]["owed_seq"] = nil
			}},
			{"below-its-own-seq", func(stored r4PreparedStoredSequences, rows map[string]map[string]any) {
				below := int64(26)
				stored.owed["50"] = &below
				rows[lone]["owed_seq"] = number(below)
			}},
			{"seq-of-the-other-receipt", func(_ r4PreparedStoredSequences, rows map[string]map[string]any) {
				rows[lone]["seq"], rows[mixed]["seq"] = number(28), number(27)
			}},
		} {
			t.Run(control.name, func(t *testing.T) {
				left, b := observe("B owed "+control.name, bReceipts, nil)
				right, h := observe("H owed "+control.name, hReceipts, control.change)
				if result := compareOwed(left, right, b, h); result.Equal {
					t.Fatal("an owed_seq or seq outside its side's own stored order compared equal")
				}
			})
		}
	})
	t.Run("producer-log-lines", func(t *testing.T) {
		// Each side's broadcast delivery line names its own message, which each side's catalog
		// names by the broadcast's body; every other attribute compares exactly.
		type side struct{ message, other string }
		bSide := side{"d1111111-1111-4111-8111-111111111111", "d1111111-1111-4111-8111-11111111111f"}
		hSide := side{"d2222222-2222-4222-8222-222222222222", "d2222222-2222-4222-8222-22222222222f"}
		const refused = "deliver message: the listener refused the send"
		at := leftTime.Add(time.Second)
		line := func(at time.Time, message, target, errorText string) string {
			return fmt.Sprintf(`time=%s level=ERROR msg="dispatch: broadcast delivery" message=%s target=%s error=%q`,
				at.Format(time.RFC3339Nano), message, target, errorText)
		}
		observe := func(role string, s side, lines ...string) *r4Observation {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: leftTime, End: leftTime.Add(time.Minute)}
			r4PreparedObserveLog(obs, "broadcast-delivery", lines)
			r4PreparedSourceCatalog{"messages": {
				{"id": s.message, "body": "R4 broadcast fixture 0", "target": "session:r4p-bc-ok-0"},
				{"id": s.other, "body": "R4 broadcast fixture 1", "target": "session:r4p-bc-ok-1"},
			}}.observeLogs(obs)
			t.Cleanup(func() { r4PreparedSourceFacts.Delete(r4PreparedSourceKey{obs.Role, obs.Window.Start}) })
			return obs
		}
		result := compare(observe("B lines", bSide, line(at, bSide.message, "session:r4p-bc-ok-0", refused)),
			observe("H lines", hSide, line(at.Add(time.Second), hSide.message, "session:r4p-bc-ok-0", refused)))
		if !result.Equal || !slices.ContainsFunc(result.Bindings, func(record identifierBindingRecord) bool {
			return record.Path == "log:broadcast-delivery[0].message" && record.Kind == "id-bijection"
		}) {
			t.Fatalf("each side's line naming its own message did not compare through its source: equal=%t differences=%v", result.Equal, result.Differences)
		}
		for _, control := range []struct {
			name  string
			lines []string
		}{
			{"error-differs-by-a-byte", []string{line(at, hSide.message, "session:r4p-bc-ok-0", refused+".")}},
			{"target-differs", []string{line(at, hSide.message, "session:r4p-bc-ok-1", refused)}},
			{"line-missing", nil},
			{"line-repeated", []string{line(at, hSide.message, "session:r4p-bc-ok-0", refused), line(at, hSide.message, "session:r4p-bc-ok-0", refused)}},
			{"names-another-message-of-its-side", []string{line(at, hSide.other, "session:r4p-bc-ok-0", refused)}},
			{"names-the-other-sides-message", []string{line(at, bSide.message, "session:r4p-bc-ok-0", refused)}},
			{"time-outside-the-case", []string{line(leftTime.Add(-time.Second), hSide.message, "session:r4p-bc-ok-0", refused)}},
		} {
			t.Run(control.name, func(t *testing.T) {
				left := observe("B lines "+control.name, bSide, line(at, bSide.message, "session:r4p-bc-ok-0", refused))
				if compare(left, observe("H lines "+control.name, hSide, control.lines...)).Equal {
					t.Fatal("a producer line other than its counterpart's compared equal")
				}
			})
		}
	})
	t.Run("anchor-line-names-a-block-of-its-document", func(t *testing.T) {
		// The anchor line (api/anchors.go) names a document and one of its blocks; each side's
		// block is the one of its own document that holds the quoted text.
		type side struct{ artifact, block, otherBlock string }
		bSide := side{"a1111111-1111-4111-8111-111111111111", "b1111111-1111-4111-8111-111111111111", "b1111111-1111-4111-8111-11111111111f"}
		hSide := side{"a2222222-2222-4222-8222-222222222222", "b2222222-2222-4222-8222-222222222222", "b2222222-2222-4222-8222-22222222222f"}
		at := leftTime.Add(time.Second)
		line := func(artifact, block string) string {
			return fmt.Sprintf(`time=%s level=WARN msg="dispatch: answer a comment or ask read without its anchor's block position" artifact=%s block=%s anchor_block_error=DOC_SERVICE_UNAVAILABLE error="document service unavailable"`,
				at.Format(time.RFC3339Nano), artifact, block)
		}
		observe := func(role string, s side, logged string) *r4Observation {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: leftTime, End: leftTime.Add(time.Minute)}
			r4PreparedObserveLog(obs, "anchor-position", []string{logged})
			r4PreparedSourceCatalog{
				"artifacts": {{"id": s.artifact, "issue_key": "R4AT-1", "name": "spec", "slug": "spec"}},
				"document_blocks": {
					{"artifact_id": s.artifact, "block_id": s.block, "text_sha256": "quoted-sum"},
					{"artifact_id": s.artifact, "block_id": s.otherBlock, "text_sha256": "other-sum"},
				},
			}.observeLogs(obs)
			t.Cleanup(func() { r4PreparedSourceFacts.Delete(r4PreparedSourceKey{obs.Role, obs.Window.Start}) })
			return obs
		}
		result := compare(observe("B anchor line", bSide, line(bSide.artifact, bSide.block)), observe("H anchor line", hSide, line(hSide.artifact, hSide.block)))
		if !result.Equal || !slices.ContainsFunc(result.Bindings, func(record identifierBindingRecord) bool {
			return record.Path == "log:anchor-position[0].block" && record.Kind == "id-bijection"
		}) {
			t.Fatalf("each side's block of its own document did not bind: equal=%t differences=%v", result.Equal, result.Differences)
		}
		for name, logged := range map[string]string{
			"block-of-other-text":    line(hSide.artifact, hSide.otherBlock),
			"the-other-sides-block":  line(hSide.artifact, bSide.block),
			"block-of-no-document":   line("a3333333-3333-4333-8333-333333333333", hSide.block),
			"document-of-other-side": line(bSide.artifact, hSide.block),
		} {
			t.Run(name, func(t *testing.T) {
				if compare(observe("B anchor line "+name, bSide, line(bSide.artifact, bSide.block)), observe("H anchor line "+name, hSide, logged)).Equal {
					t.Fatal("an anchor line naming another block than its counterpart's compared equal")
				}
			})
		}
	})
	t.Run("act-token-named-by-its-mint", func(t *testing.T) {
		// Each stack mints a person and a read credential under one owner, and a later stack on
		// the same database mints another person credential; an answer's act.token_id names the
		// credential its request was made with.
		type tokens struct {
			person, read, later string
			at                  time.Time
		}
		bTokens := tokens{"a1111111-1111-4111-8111-111111111111", "a1111111-1111-4111-8111-11111111111e", "a1111111-1111-4111-8111-11111111111f", leftTime}
		hTokens := tokens{"a2222222-2222-4222-8222-222222222222", "a2222222-2222-4222-8222-22222222222e", "a2222222-2222-4222-8222-22222222222f", rightTime}
		observe := func(role string, s tokens, token string, tied bool) *r4Observation {
			stamp := func(seconds int) string {
				return s.at.Add(time.Duration(seconds) * time.Second).Format(time.RFC3339Nano)
			}
			later := stamp(10)
			if tied {
				later = stamp(0)
			}
			catalog := r4PreparedSourceCatalog{"agent_tokens": {
				{"id": s.person, "owner": idRefPersonEmail, "name": "idref-person", "created_at": stamp(0)},
				{"id": s.read, "owner": idRefPersonEmail, "name": "idref-read", "created_at": stamp(1)},
				{"id": s.later, "owner": idRefPersonEmail, "name": "idref-person", "created_at": later},
			}}
			obs := r4PreparedNewObservation(role)
			body, err := json.Marshal(map[string]any{"author": map[string]any{"kind": "user", "id": idRefPersonEmail,
				"act": map[string]any{"token_id": token, "token_name": "idref-person", "scopes": []any{"person"}}}})
			if err != nil {
				t.Fatal(err)
			}
			obs.Answers["create"] = identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusCreated, Header: http.Header{"Content-Type": {"application/json"}}, Body: body}
			decoded, err := decodeStrictJSON(body)
			if err != nil {
				t.Fatal(err)
			}
			catalog.observe(obs, "answer:create:$", "", decoded, r4PreparedResource{})
			t.Cleanup(func() { r4PreparedSourceFacts.Delete(r4PreparedSourceKey{obs.Role, obs.Window.Start}) })
			return obs
		}
		if result := compare(observe("B token", bTokens, bTokens.person, false), observe("H token", hTokens, hTokens.person, false)); !result.Equal {
			t.Fatalf("each side's own person credential did not bind: %v", result.Differences)
		}
		for _, control := range []struct {
			name  string
			token string
			tied  bool
		}{
			{"read-credential", hTokens.read, false},
			{"later-stacks-credential", hTokens.later, false},
			{"minted-at-one-instant", hTokens.person, true},
			{"the-other-sides-credential", bTokens.person, false},
		} {
			t.Run(control.name, func(t *testing.T) {
				if compare(observe("B token "+control.name, bTokens, bTokens.person, false), observe("H token "+control.name, hTokens, control.token, control.tied)).Equal {
					t.Fatal("a token id naming another credential than its counterpart's compared equal")
				}
			})
		}
	})
	t.Run("boolean-singleton-key", func(t *testing.T) {
		// route_roster's one row is keyed by the boolean true, which no program generates, so it
		// compares exactly, and the row's sent_at still binds to its column.
		const path = "table:first|route_roster[id=true]"
		observe := func(role string, id any, sent, stored time.Time) *r4Observation {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: leftTime, End: leftTime.Add(time.Minute)}
			row := map[string]any{"id": id, "answered": true, "sent_at": sent.Format(time.RFC3339Nano)}
			r4PreparedObserveRow(obs, "first|route_roster", "id=true", row)
			catalog := r4PreparedSourceCatalog{"route_roster": {{"id": true, "answered": true, "sent_at": stored.Format(time.RFC3339Nano)}}}
			catalog.observe(obs, path, "", row, r4PreparedResource{"route_roster", catalog["route_roster"][0]})
			t.Cleanup(func() { r4PreparedSourceFacts.Delete(r4PreparedSourceKey{obs.Role, obs.Window.Start}) })
			return obs
		}
		inside := leftTime.Add(time.Second)
		left, right := observe("B roster", true, inside, inside), observe("H roster", true, inside.Add(time.Second), inside.Add(time.Second))
		var cfg r4ComparisonConfig
		if err := r4PreparedBindObservations(&cfg, left, right); err != nil {
			t.Fatalf("the boolean key failed the binding: %v", err)
		}
		if binding, bound := cfg.TableTimestamps[path+".sent_at"]; !bound || binding.SourceColumn != "route_roster[singleton].sent_at" {
			t.Fatalf("sent_at did not bind to its column: %+v", binding)
		}
		if result := compareR4BToH(*left, *right, cfg); !result.Equal {
			t.Fatalf("the roster row did not compare: %v", result.Differences)
		}
		for _, control := range []struct {
			name         string
			id           any
			sent, stored time.Time
		}{
			{"key-differs", false, inside.Add(time.Second), inside.Add(time.Second)},
			{"sent-at-not-its-column", true, inside.Add(2 * time.Second), inside.Add(time.Second)},
		} {
			t.Run(control.name, func(t *testing.T) {
				if compare(observe("B roster "+control.name, true, inside, inside), observe("H roster "+control.name, control.id, control.sent, control.stored)).Equal {
					t.Fatal("a roster row other than its counterpart's compared equal")
				}
			})
		}
	})
	t.Run("one-failed-path-leaves-the-others-bound", func(t *testing.T) {
		left, right := makePair()
		r4PreparedRememberSource(left, "answer:created:$.error", r4PreparedSource{Value: "diagnostic literal 2025-01-01T01:02:03Z", Source: "left alone"})
		var cfg r4ComparisonConfig
		if err := r4PreparedBindObservations(&cfg, left, right); err == nil {
			t.Fatal("a value with one side's source alone bound")
		}
		answer := cfg.AnswerConfigs["created"]
		if _, id := answer.IDPaths["$.id"]; !id {
			t.Fatalf("a failed path left the id unbound: %+v", answer.IDPaths)
		}
		if _, stamp := answer.TimestampPaths["$.created_at"]; !stamp {
			t.Fatalf("a failed path left the time unbound: %+v", answer.TimestampPaths)
		}
	})
	t.Run("rows-keyed-by-a-generated-id", func(t *testing.T) {
		// A message's attempt row is keyed by the message's id, which each side generates, so the
		// two sides' rows pair through that id's source.
		type side struct{ message, other string }
		bSide := side{"d1111111-1111-4111-8111-111111111111", "d1111111-1111-4111-8111-11111111111f"}
		hSide := side{"d2222222-2222-4222-8222-222222222222", "d2222222-2222-4222-8222-22222222222f"}
		observe := func(role string, s side, keyed string) *r4Observation {
			obs := r4PreparedNewObservation(role)
			catalog := r4PreparedSourceCatalog{
				"messages": {{"id": s.message, "body": "R4 broadcast fixture 0"}, {"id": s.other, "body": "R4 broadcast fixture 1"}},
				"message_deliveries": {
					{"message_id": s.message, "attempt": json.Number("1"), "state": "delivered"},
					{"message_id": s.other, "attempt": json.Number("1"), "state": "delivered"},
				},
			}
			row := map[string]any{"message_id": keyed, "attempt": json.Number("1"), "state": "delivered"}
			key := "message_id=" + keyed + ",attempt=1"
			r4PreparedObserveRow(obs, "v0|message_deliveries", key, row)
			catalog.observe(obs, "table:v0|message_deliveries["+key+"]", "", row,
				r4PreparedResource{"message_deliveries", catalog.find("message_deliveries", map[string]any{"message_id": keyed, "attempt": json.Number("1")})})
			t.Cleanup(func() { r4PreparedSourceFacts.Delete(r4PreparedSourceKey{obs.Role, obs.Window.Start}) })
			return obs
		}
		if result := compare(observe("B attempts", bSide, bSide.message), observe("H attempts", hSide, hSide.message)); !result.Equal {
			t.Fatalf("each side's attempt row of its own message did not pair: %v", result.Differences)
		}
		if compare(observe("B attempts of another", bSide, bSide.message), observe("H attempts of another", hSide, hSide.other)).Equal {
			t.Fatal("the attempt row of another message paired with its counterpart")
		}
	})
	t.Run("run-read-named-by-its-run", func(t *testing.T) {
		// An answer spells a run read's run_id as text, while its row stores the bigint.
		observe := func(role string, runID string, served, stored time.Time) *r4Observation {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: leftTime.Add(-time.Hour), End: leftTime.Add(time.Hour)}
			body, err := json.Marshal(map[string]any{"run_reads": []any{map[string]any{
				"repository": "acme/r4", "run_id": runID, "attempt": 1, "read_at": served.Format(time.RFC3339Nano),
			}}})
			if err != nil {
				t.Fatal(err)
			}
			obs.Answers["results"] = identifierObservedAnswer{Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: body,
				Window: identifierTimeWindow{Start: leftTime, End: leftTime.Add(time.Second)}}
			decoded, err := decodeStrictJSON(body)
			if err != nil {
				t.Fatal(err)
			}
			r4PreparedSourceCatalog{"spec_check_run_reads": {{
				"repository": "acme/r4", "run_id": json.Number("4242"), "attempt": json.Number("1"), "read_at": stored.Format(time.RFC3339Nano),
			}}}.observe(obs, "answer:results:$", "", decoded, r4PreparedResource{})
			t.Cleanup(func() { r4PreparedSourceFacts.Delete(r4PreparedSourceKey{obs.Role, obs.Window.Start}) })
			return obs
		}
		bRead, hRead := leftTime.Add(-20*time.Minute), leftTime.Add(-10*time.Minute)
		if result := compare(observe("B run read", "4242", bRead, bRead), observe("H run read", "4242", hRead, hRead)); !result.Equal {
			t.Fatalf("each side's read_at did not bind to its run read: %v", result.Differences)
		}
		for _, control := range []struct {
			name         string
			runID        string
			served, read time.Time
		}{
			{"another-run", "4243", hRead, hRead},
			{"read-at-not-its-column", "4242", hRead.Add(time.Second), hRead},
		} {
			t.Run(control.name, func(t *testing.T) {
				if compare(observe("B run read "+control.name, "4242", bRead, bRead), observe("H run read "+control.name, control.runID, control.served, control.read)).Equal {
					t.Fatal("a read_at not of its own run read compared equal")
				}
			})
		}
	})
	t.Run("projected-answer-carries-its-writes", func(t *testing.T) {
		// W answers a bare array where B answers it under value. B's stored created_at in that
		// member binds through the write B's case watched, and no table of either side is
		// projected, so a table source of one side alone fails nothing here.
		const column = "architecture_sources[fixture].created_at"
		observe := func(t *testing.T, role string, body any, path string, written time.Time, watched bool) *r4Observation {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: leftTime.Add(-time.Hour), End: leftTime.Add(time.Minute)}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			obs.Answers["sync"] = identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: raw,
				Window: identifierTimeWindow{Start: leftTime, End: leftTime.Add(time.Second)}}
			stamp := written.Format(time.RFC3339Nano)
			r4PreparedRememberSource(obs, "answer:sync:"+path, r4PreparedSource{Value: stamp, Source: column, Clock: true})
			r4PreparedObserveRow(obs, "architecture_sources", "repo=acme/arch-a", map[string]any{"last_sync_at": stamp})
			if role[0] == 'W' {
				r4PreparedRememberSource(obs, "table:architecture_sources[repo=acme/arch-a].last_sync_at", r4PreparedSource{Value: stamp, Source: "architecture_sources[fixture].last_sync_at", Clock: true})
			}
			if watched {
				r4PreparedRememberWrite(t, obs, column, r4PreparedWrite{Operation: "fixture seed", Window: identifierTimeWindow{Start: written.Add(-time.Millisecond), End: written.Add(time.Millisecond)}, Value: stamp})
			}
			t.Cleanup(func() { r4PreparedSourceFacts.Delete(r4PreparedSourceKey{obs.Role, obs.Window.Start}) })
			return obs
		}
		wWritten, bWritten := leftTime.Add(-20*time.Minute), leftTime.Add(-10*time.Minute)
		for _, watched := range []bool{true, false} {
			t.Run(fmt.Sprintf("watched=%t", watched), func(t *testing.T) {
				w := observe(t, fmt.Sprintf("W projected %t", watched), []any{map[string]any{"created_at": wWritten.Format(time.RFC3339Nano)}}, "$[0].created_at", wWritten, true)
				b := observe(t, fmt.Sprintf("B projected %t", watched), map[string]any{"value": []any{map[string]any{"created_at": bWritten.Format(time.RFC3339Nano)}}}, "$.value[0].created_at", bWritten, watched)
				var cfg r4ComparisonConfig
				if err := r4PreparedBindProjectedAnswer(&cfg, w, b, "sync", "$.value", r4PreparedDecodeMember(b.Answers["sync"].Body, "value")); err != nil {
					t.Fatalf("the projection failed: %v", err)
				}
				if binding := cfg.AnswerConfigs["sync"].TimestampPaths["$[0].created_at"]; binding.Preexisting != watched || binding.SourceColumn != column {
					t.Fatalf("the projected created_at bound %+v, want preexisting=%t through %s", binding, watched, column)
				}
			})
		}
	})
}

// The contended route copies a donor's claim into its target, so both rows hold one claim. A
// catalog read in either row order must name neither row for the answer's claim, and the claim's
// time binds only through the row the caller pins.
func TestPreparedSharedClaimBindsOnlyThroughItsPinnedRow(t *testing.T) {
	t.Parallel()
	actor := map[string]any{"kind": "session", "id": "holder-a"}
	leftTime := time.Date(2025, 1, 2, 3, 4, 5, 123000000, time.UTC)
	rightTime := leftTime.Add(time.Hour)
	rows := func(at time.Time) (target, donor map[string]any) {
		stamp := at.Format(time.RFC3339Nano)
		return map[string]any{"key": "CLM-1", "claimed_by": actor, "claimed_at": stamp},
			map[string]any{"key": "CLM-2", "claimed_by": actor, "claimed_at": stamp}
	}
	body := func(at time.Time) map[string]any {
		return map[string]any{"claim": map[string]any{"actor": actor, "at": at.Format(time.RFC3339Nano)}, "code": "CLAIM_CONTENDED"}
	}
	// observe gives obs an answer holding body's claim and observes it under a catalog that read
	// the target first or the donor first; pin pins the claim's time to the target row first.
	observe := func(role string, at time.Time, targetFirst, pin bool) *r4Observation {
		obs := r4PreparedNewObservation(role)
		raw, err := json.Marshal(body(at))
		if err != nil {
			t.Fatal(err)
		}
		obs.Answers["replay"] = identifierObservedAnswer{Method: http.MethodPut, Status: http.StatusConflict, Body: raw}
		target, donor := rows(at)
		catalog := r4PreparedSourceCatalog{"issues": {donor, target}}
		if targetFirst {
			catalog["issues"] = []map[string]any{target, donor}
		}
		if pin {
			source, ok := r4PreparedSourceCatalog{"issues": {target}}.scalar("claimed_at", target["claimed_at"], r4PreparedResource{"issues", target})
			if !ok {
				t.Fatal("the target row gives no claimed_at source")
			}
			r4PreparedRememberSource(obs, "answer:replay:$.claim.at", source)
		}
		catalog.observe(obs, "answer:replay:$", "", body(at), r4PreparedResource{})
		return obs
	}
	t.Run("either-row-order-names-no-row", func(t *testing.T) {
		target, donor := rows(leftTime)
		for _, order := range [][]map[string]any{{target, donor}, {donor, target}} {
			got := r4PreparedSourceCatalog{"issues": order}.resource(body(leftTime), r4PreparedResource{})
			if got.Table != "" || got.Row != nil {
				t.Fatalf("catalog order %v names row %v for a claim two rows hold", order[0]["key"], got.Row["key"])
			}
		}
		only := r4PreparedSourceCatalog{"issues": {target}}.resource(body(leftTime), r4PreparedResource{})
		if only.Row == nil || only.Row["key"] != "CLM-1" {
			t.Fatalf("a claim one row holds names %v, want CLM-1", only.Row)
		}
	})
	t.Run("an-unpinned-shared-claim-fails", func(t *testing.T) {
		left, right := observe("B", leftTime, true, false), observe("H", rightTime, false, false)
		var cfg r4ComparisonConfig
		err := r4PreparedBindObservations(&cfg, left, right)
		for _, role := range []string{"B", "H"} {
			want := role + " answer:replay:$.claim.at: issues rows CLM-1,CLM-2 hold this claim and no source pins the row it means"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("bind error %v, want it to name %q", err, want)
			}
		}
	})
	t.Run("a-pinned-shared-claim-binds-to-its-row", func(t *testing.T) {
		left, right := observe("B", leftTime, true, true), observe("H", rightTime, false, true)
		var cfg r4ComparisonConfig
		if err := r4PreparedBindObservations(&cfg, left, right); err != nil {
			t.Fatalf("a claim pinned to the same row on both sides fails to bind: %v", err)
		}
		target, _ := rows(leftTime)
		want := r4PreparedSourceCatalog{"issues": {target}}.identity("issues", target) + ".claimed_at"
		if got := cfg.AnswerConfigs["replay"].TimestampPaths["$.claim.at"]; got.SourceColumn != want || !got.LeftExpected.Equal(leftTime) || !got.RightExpected.Equal(rightTime) {
			t.Fatalf("claim time binds to %+v, want %s at %s and %s", got, want, leftTime, rightTime)
		}
	})
}

// TestPreparedAnchorRefreshWritesBindToTheirOwnSources holds historical/anchor-refresh's B-to-H
// comparison of its edit window to each side's own sources (r4PreparedRefreshBindings): the
// document_token of the version the edit wrote to the token of its side's stored tree, each time a
// refresh event copies to its side's comment or delivery attempt, exactly, in the window's rows and
// in the text its notifications carry, the coverage inputs' spec to the version row it is, and each
// comment whose anchor the edit refreshes to the row the edit's own transaction updates, which
// binds it before the window's list marks pair.
func TestPreparedAnchorRefreshWritesBindToTheirOwnSources(t *testing.T) {
	t.Parallel()
	const (
		refreshed = "comment.anchor_refreshed"
		target    = "session:r4p17-hist-ordinary"
		unbound   = "c3333333-3333-4333-8333-333333333333"
	)
	start := time.Date(2026, 12, 17, 12, 42, 0, 0, time.UTC)
	encoding := func(text string, marks ...string) []byte {
		held := make([]string, len(marks))
		for i, id := range marks {
			held[i] = fmt.Sprintf(`{"type":"proofComment","attrs":{"by":"session:r4p17-shared","id":%q}}`, id)
		}
		return []byte(fmt.Sprintf(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"The "},`+
			`{"type":"text","text":%q,"marks":[%s]},{"type":"text","text":" fox jumps over the lazy cat."}]}]}`, text, strings.Join(held, ",")))
	}
	// side is one reader's fixture: its document and the edit's version of it, its comment and
	// resumed comment with their stored times, the resumed attempt's an hour back, the seqs of
	// their list marks before the edit, and the edit's window.
	type side struct {
		role                                  string
		artifact, before, edited              string
		comment, resumed                      string
		commented, resumedAt, delivered, owed time.Time
		marks                                 [2]string
		window                                identifierTimeWindow
		encoded                               []byte
	}
	seeded := start.Add(-80 * time.Second)
	b := side{role: "B", artifact: "a1111111-1111-4111-8111-111111111111", before: "a1111111-1111-4111-8111-111111111112", edited: "a1111111-1111-4111-8111-111111111113",
		comment: "c1111111-1111-4111-8111-111111111111", resumed: "c1111111-1111-4111-8111-111111111112",
		commented: seeded.Add(696655 * time.Microsecond), resumedAt: seeded.Add(725168 * time.Microsecond),
		delivered: seeded.Add(690176 * time.Microsecond), owed: seeded.Add(-time.Hour + 139168*time.Microsecond),
		marks: [2]string{"5", "6"}, window: identifierTimeWindow{Start: start, End: start.Add(6 * time.Second)}}
	b.encoded = encoding("quick red", b.comment, b.resumed)
	seeded = start.Add(-40 * time.Second)
	h := side{role: "H", artifact: "a2222222-2222-4222-8222-222222222221", before: "a2222222-2222-4222-8222-222222222222", edited: "a2222222-2222-4222-8222-222222222223",
		comment: "c2222222-2222-4222-8222-222222222221", resumed: "c2222222-2222-4222-8222-222222222222",
		commented: seeded.Add(101000 * time.Microsecond), resumedAt: seeded.Add(133000 * time.Microsecond),
		delivered: seeded.Add(95000 * time.Microsecond), owed: seeded.Add(-time.Hour + 152813*time.Microsecond),
		marks: [2]string{"9", "8"}, window: identifierTimeWindow{Start: start.Add(20 * time.Second), End: start.Add(26 * time.Second)}}
	h.encoded = encoding("quick red", h.resumed, h.comment)
	// view is what one side's observation holds that a control changes: by event id, the
	// comment's and its attempt's created_at in the window's event row (copied) and in its
	// notification's text (sent), the version row's token and the side's stored tree, the comments
	// whose anchor rows the edit's window updates, and its observed version rows, by number.
	type view struct {
		copied, sent map[string][2]time.Time
		token        string
		tree         r4PreparedStoredTree
		updated      []string
		versions     bool
		numbered     map[string]string
	}
	decoded := func(v any) map[string]any {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out, err := decodeStrictJSON(raw)
		if err != nil {
			t.Fatal(err)
		}
		return out.(map[string]any)
	}
	stamp := func(at time.Time) string { return at.Format(time.RFC3339Nano) }
	payload := func(comment string, at [2]time.Time) map[string]any {
		return map[string]any{"id": comment, "issue_key": "K-1", "created_at": stamp(at[0]),
			"deliveries": []any{map[string]any{"comment_id": comment, "target": target, "attempt": 1, "created_at": stamp(at[1])}}}
	}
	observe := func(s side, control string, change func(*view)) (*r4Observation, r4PreparedRefreshSources) {
		v := view{
			copied:   map[string][2]time.Time{"46": {s.commented, s.delivered}, "47": {s.resumedAt, s.owed}},
			token:    r4PreparedDocumentToken(s.encoded),
			tree:     r4PreparedStoredTree{row: "id=" + s.edited, encoded: s.encoded},
			updated:  []string{s.comment, s.resumed},
			versions: true,
			numbered: map[string]string{"2": s.before, "3": s.edited},
		}
		v.sent = maps.Clone(v.copied)
		if change != nil {
			change(&v)
		}
		stored := map[string]map[string]any{
			"46": decoded(map[string]any{"id": 46, "type": refreshed, "payload": payload(s.comment, [2]time.Time{s.commented, s.delivered})}),
			"47": decoded(map[string]any{"id": 47, "type": refreshed, "payload": payload(s.resumed, [2]time.Time{s.resumedAt, s.owed})}),
		}
		catalog := r4PreparedSourceCatalog{"events": {stored["46"], stored["47"]}}
		for table, rows := range map[string][]map[string]any{
			"artifacts":         {{"id": s.artifact, "issue_key": "K-1", "project_key": nil, "session_id": nil, "name": "Spec", "slug": "spec"}},
			"artifact_versions": {{"id": s.before, "artifact_id": s.artifact, "number": 2}, {"id": s.edited, "artifact_id": s.artifact, "number": 3}},
			"comments": {
				{"id": s.comment, "issue_key": "K-1", "session_id": nil, "body": "R4 historical comment ordinary", "created_at": stamp(s.commented)},
				{"id": s.resumed, "issue_key": "K-1", "session_id": nil, "body": "R4 historical resumed comment ordinary", "created_at": stamp(s.resumedAt)},
			},
			"comment_deliveries": {
				{"comment_id": s.comment, "target": target, "attempt": 1, "created_at": stamp(s.delivered)},
				{"comment_id": s.resumed, "target": target, "attempt": 1, "created_at": stamp(s.owed)},
			},
		} {
			for _, row := range rows {
				catalog[table] = append(catalog[table], decoded(row))
			}
		}
		obs := r4PreparedNewObservation(s.role + " " + control)
		obs.Window = identifierTimeWindow{Start: start.Add(-5 * time.Minute), End: start.Add(time.Minute)}
		r4PreparedObserveRow(obs, "anchor-refreshed|ordinary", "type="+refreshed, stored["46"])
		if v.versions {
			for _, number := range []string{"2", "3"} {
				r4PreparedObserveRow(obs, "versions|artifact_versions", "artifact_id="+s.artifact+",number="+number,
					decoded(map[string]any{"id": v.numbered[number], "artifact_id": s.artifact, "number": json.Number(number)}))
			}
		}
		catalog.observeTables(obs)
		t.Cleanup(func() { r4PreparedSourceFacts.Delete(r4PreparedSourceKey{obs.Role, obs.Window.Start}) })

		event := func(id, comment string, at [2]time.Time) map[string]any {
			return decoded(map[string]any{"id": json.Number(id), "type": refreshed, "created_at": stamp(s.window.Start.Add(time.Second)), "payload": payload(comment, at)})
		}
		notification := func(sequence, id, comment string, at [2]time.Time) map[string]any {
			text, err := json.Marshal(event(id, comment, at))
			if err != nil {
				t.Fatal(err)
			}
			envelope, err := json.Marshal(map[string]any{"event_id": "dispatch-" + id, "payload": string(text)})
			if err != nil {
				t.Fatal(err)
			}
			return map[string]any{"stream": "S", "sequence": json.Number(sequence), "subject": "notifications.dispatch.issue.K-1." + refreshed,
				"headers": map[string]any{}, "data": identifierEffectPayload(envelope)}
		}
		created := start.Add(-10 * time.Minute)
		inputs := func(spec string) string {
			return fmt.Sprintf("%d.%06d:-:-:%s:-:%s:Spec", created.Unix(), created.Nanosecond()/1000, spec, strings.Repeat("ab", 32))
		}
		mark := func(comment, seq string) r4TableRow {
			image := map[string]any{"issue_key": "K-1", "artifact_id": nil, "comment_id": comment, "seq": json.Number(seq)}
			key, err := identifierKeylessRowKey(image)
			if err != nil {
				t.Fatal(err)
			}
			return r4TableRow{Key: key, Columns: map[string]any{"operation": "deleted", "before": image}}
		}
		// anchored is the edit's own update of each comment's anchor quote (refreshAnchors,
		// docs/anchor_refresh.go:248-255 at B 222d669e and H), in the edit's transaction.
		anchored := func(ids []string) []r4TableRow {
			rows := make([]r4TableRow, 0, len(ids))
			for _, id := range ids {
				anchor := func(quote string) map[string]any {
					return map[string]any{"id": id, "anchor": map[string]any{"quote": quote, "orphaned": false}}
				}
				rows = append(rows, r4TableRow{Key: "id=" + id, Columns: map[string]any{"operation": "changed",
					"before": decoded(anchor("quick brown")), "after": decoded(anchor("quick red"))}})
			}
			return rows
		}
		obs.Answers["window:"+r4PreparedRefreshWindow] = identifierObservedAnswer{Window: s.window, RequestEffects: &identifierRequestEffectDelta{
			Window: s.window, Probes: map[string]int64{},
			Calls: map[string][]map[string]any{"nats": {notification("1", "46", s.comment, v.sent["46"]), notification("2", "47", s.resumed, v.sent["47"])}},
			Tables: map[string][]r4TableRow{
				"artifact_versions": {{Key: "id=" + s.edited, Columns: map[string]any{"operation": "added",
					"after": decoded(map[string]any{"id": s.edited, "artifact_id": s.artifact, "number": 3, "document_token": v.token})}}},
				"events": {
					{Key: "id=46", Columns: map[string]any{"operation": "added", "after": event("46", s.comment, v.copied["46"])}},
					{Key: "id=47", Columns: map[string]any{"operation": "added", "after": event("47", s.resumed, v.copied["47"])}},
				},
				"search_coverage_issues": {{Key: "key=K-1", Columns: map[string]any{"operation": "changed",
					"before": map[string]any{"key": "K-1", "inputs": inputs(s.before)}, "after": map[string]any{"key": "K-1", "inputs": inputs(s.edited)}}}},
				"comment_list_marks": {mark(s.comment, s.marks[0]), mark(s.resumed, s.marks[1])},
				"comments":           anchored(v.updated),
			},
		}}
		times, err := r4PreparedRefreshTimesOf(catalog, []string{s.comment, s.resumed})
		if err != nil {
			t.Fatal(err)
		}
		return obs, r4PreparedRefreshSources{times: times, tree: v.tree}
	}
	compare := func(control string, bChange, hChange func(*view)) identifierComparisonResult {
		left, bSources := observe(b, control, bChange)
		right, hSources := observe(h, control, hChange)
		var cfg r4ComparisonConfig
		r4PreparedRefreshBindings(&cfg, bSources, hSources)
		if err := r4PreparedBindObservations(&cfg, left, right); err != nil {
			return identifierComparisonResult{Differences: []string{err.Error()}}
		}
		return compareR4BToH(*left, *right, cfg)
	}
	if res := compare("own-sources", nil, nil); !res.Equal {
		t.Fatalf("each side's values bound to its own sources did not compare equal: %s", strings.Join(res.Differences, "; "))
	}
	retoken := func(v *view, encoded []byte) {
		v.tree.encoded, v.token = encoded, r4PreparedDocumentToken(encoded)
	}
	for _, control := range []struct {
		name string
		// both applies change to B's observation too.
		both   bool
		change func(*view)
		// at is a location a difference must name.
		at string
	}{
		{"comment-time-one-second-off-its-source", false, func(v *view) {
			v.copied["46"] = [2]time.Time{h.commented.Add(time.Second), h.delivered}
			v.sent["46"] = v.copied["46"]
		}, "table:events[id=46].after.payload.created_at"},
		{"backdated-attempt-time-one-second-off-its-source", false, func(v *view) {
			v.copied["47"] = [2]time.Time{h.resumedAt, h.owed.Add(time.Second)}
			v.sent["47"] = v.copied["47"]
		}, "table:events[id=47].after.payload.deliveries[0].created_at"},
		{"comment-time-of-another-own-row", false, func(v *view) {
			v.copied["46"] = [2]time.Time{h.resumedAt, h.delivered}
			v.sent["46"] = v.copied["46"]
		}, "table:events[id=46].after.payload.created_at"},
		{"notification-copy-one-second-off-its-source", false, func(v *view) {
			v.sent["46"] = [2]time.Time{h.commented.Add(time.Second), h.delivered}
		}, "effect:nats-calls[0].data.json.payload"},
		{"token-not-of-its-own-tree", false, func(v *view) { v.token = r4PreparedDocumentToken(b.encoded) }, ".after.document_token"},
		{"tree-differs-under-bound-ids", false, func(v *view) { retoken(v, encoding("quick blue", h.resumed, h.comment)) }, ".after.document_token"},
		{"mark-of-an-unbound-comment", false, func(v *view) { retoken(v, encoding("quick red", h.resumed, unbound)) }, ".after.document_token"},
		{"stored-history-moved-on", false, func(v *view) { v.tree.err = errors.New("the document's stored history moved on") }, ".after.document_token"},
		{"versions-unobserved", true, func(v *view) { v.versions = false }, "table:search_coverage_issues[key=K-1].before.inputs"},
		{"version-under-another-number", false, func(v *view) { v.numbered = map[string]string{"2": h.edited, "3": h.before} }, "versions|artifact_versions"},
		{"resumed-comment-row-not-updated", false, func(v *view) { v.updated = []string{h.comment} }, "comment_list_marks"},
	} {
		t.Run(control.name, func(t *testing.T) {
			var bChange func(*view)
			if control.both {
				bChange = control.change
			}
			res := compare(control.name, bChange, control.change)
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, control.at) }) {
				t.Fatalf("compared equal=%t without a difference at %s: %s", res.Equal, control.at, strings.Join(res.Differences, "; "))
			}
		})
	}
}

type r4PreparedSource struct {
	Value  any
	Source string
	Clock  bool
	Parts  []r4PreparedClockPart
}

type r4PreparedClockPart struct {
	Needle string
	Source string
}

type r4PreparedSourceKey struct {
	Role  string
	Start time.Time
}

var r4PreparedSourceFacts sync.Map

func r4PreparedSourcesOf(obs *r4Observation) *sync.Map {
	key := r4PreparedSourceKey{obs.Role, obs.Window.Start}
	facts, _ := r4PreparedSourceFacts.LoadOrStore(key, &sync.Map{})
	return facts.(*sync.Map)
}

func r4PreparedRememberSource(obs *r4Observation, path string, source r4PreparedSource) {
	r4PreparedSourcesOf(obs).LoadOrStore(path, source)
}

func r4PreparedSourceAt(obs *r4Observation, path string) (r4PreparedSource, bool) {
	source, ok := r4PreparedSourcesOf(obs).Load(path)
	if !ok {
		return r4PreparedSource{}, false
	}
	return source.(r4PreparedSource), true
}

// r4PreparedSharedClaimKey prefixes, in an observation's sources, the path of an object whose
// claim several issues rows hold (catalog.resource names no row for it); its value names those
// rows' keys.
const r4PreparedSharedClaimKey = "shared-claim:"

// r4PreparedSharedClaim is an object of an observation whose claim several issues rows hold:
// its path, those rows' keys, and whether a source pins its claim time to the row it means.
type r4PreparedSharedClaim struct {
	Path, Rows string
	Pinned     bool
}

// r4PreparedSharedClaims answers obs's shared claims in path order.
func r4PreparedSharedClaims(obs *r4Observation) []r4PreparedSharedClaim {
	var claims []r4PreparedSharedClaim
	r4PreparedSourcesOf(obs).Range(func(key, value any) bool {
		if path, shared := strings.CutPrefix(key.(string), r4PreparedSharedClaimKey); shared {
			_, pinned := r4PreparedSourceAt(obs, path+".claim.at")
			claims = append(claims, r4PreparedSharedClaim{path, fmt.Sprint(value.(r4PreparedSource).Value), pinned})
		}
		return true
	})
	slices.SortFunc(claims, func(a, b r4PreparedSharedClaim) int { return strings.Compare(a.Path, b.Path) })
	return claims
}

type r4PreparedSourceCatalog map[string][]map[string]any

var r4PreparedSourceTables = []string{
	"issues", "artifacts", "artifact_versions", "comments", "messages", "message_deliveries",
	"comment_deliveries", "broadcasts", "architecture_sources", "architecture_snapshots",
	"component_facts", "events", "request_keys", "delivery_settings", "github_read_attempts",
	"spec_check_run_reads", "route_roster", "document_blocks", "agent_tokens",
}

func (catalog r4PreparedSourceCatalog) find(table string, selectors map[string]any) map[string]any {
	var found map[string]any
	for _, row := range catalog[table] {
		matches := len(selectors) != 0
		for key, value := range selectors {
			if !reflect.DeepEqual(row[key], value) {
				matches = false
				break
			}
		}
		if matches {
			if found != nil {
				return nil
			}
			found = row
		}
	}
	return found
}

func (catalog r4PreparedSourceCatalog) identity(table string, row map[string]any) string {
	var keys []string
	switch table {
	case "issues":
		keys = []string{"key"}
	case "artifacts":
		keys = []string{"issue_key", "project_key", "session_id", "name", "slug"}
	case "artifact_versions":
		parent := catalog.find("artifacts", map[string]any{"id": row["artifact_id"]})
		if parent == nil {
			return ""
		}
		return catalog.identity("artifacts", parent) + "/version=" + fmt.Sprint(row["number"])
	case "comments", "messages":
		keys = []string{"issue_key", "session_id", "body"}
	case "message_deliveries":
		return catalog.childIdentity("messages", row["message_id"], "/attempt="+fmt.Sprint(row["attempt"]))
	case "comment_deliveries":
		return catalog.childIdentity("comments", row["comment_id"], fmt.Sprintf("/target=%v,attempt=%v", row["target"], row["attempt"]))
	case "document_blocks":
		// A document's block is named by its document and the text it holds where no other block
		// of that document holds the same text; its id is minted by the document write that made it.
		same := 0
		for _, other := range catalog[table] {
			if reflect.DeepEqual(other["artifact_id"], row["artifact_id"]) && reflect.DeepEqual(other["text_sha256"], row["text_sha256"]) {
				same++
			}
		}
		if row["text_sha256"] == nil || same != 1 {
			return ""
		}
		return catalog.childIdentity("artifacts", row["artifact_id"], fmt.Sprintf("/document_blocks[text_sha256=%v]", row["text_sha256"]))
	case "broadcasts":
		keys = []string{"body", "created_by"}
	case "architecture_sources":
		keys = []string{"project_key", "repo", "branch"}
	case "architecture_snapshots":
		keys = []string{"project_key", "commit"}
	case "component_facts":
		keys = []string{"project_key", "id"}
	case "events":
		if subject := catalog.subjectEvent(row); subject != "" {
			return subject
		}
		keys = []string{"issue_key", "project_key", "type", "seq"}
		if strings.HasPrefix(fmt.Sprint(row["type"]), "architecture.") {
			payload, _ := row["payload"].(map[string]any)
			identity := map[string]any{"type": row["type"], "project_key": row["project_key"],
				"repo": payload["repo"], "branch": payload["branch"], "commit": payload["commit"]}
			matches := 0
			for _, candidate := range catalog[table] {
				other, _ := candidate["payload"].(map[string]any)
				if reflect.DeepEqual(candidate["type"], row["type"]) && reflect.DeepEqual(candidate["project_key"], row["project_key"]) &&
					reflect.DeepEqual(other["repo"], payload["repo"]) && reflect.DeepEqual(other["branch"], payload["branch"]) &&
					reflect.DeepEqual(other["commit"], payload["commit"]) {
					matches++
				}
			}
			if matches != 1 {
				return ""
			}
			raw, _ := json.Marshal(identity)
			return "events[architecture-source-sha256=" + sha256HexString(string(raw)) + "]"
		}
	case "request_keys":
		keys = []string{"login", "idempotency_key"}
	case "github_read_attempts":
		keys = []string{"read"}
	case "spec_check_run_reads":
		keys = []string{"repository", "run_id", "attempt"}
	case "delivery_settings", "route_roster":
		return table + "[singleton]"
	case "native_sessions":
		keys = []string{"session_id"}
	case "agent_tokens":
		// Each stack mints its own credentials under one owner and name, so a token is named by
		// how many tokens of its owner and name its database minted before it.
		minted, err := time.Parse(time.RFC3339Nano, fmt.Sprint(row["created_at"]))
		if err != nil {
			return ""
		}
		before := 0
		for _, other := range catalog[table] {
			if reflect.DeepEqual(other["id"], row["id"]) || !reflect.DeepEqual(other["owner"], row["owner"]) || !reflect.DeepEqual(other["name"], row["name"]) {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(other["created_at"]))
			if err != nil || at.Equal(minted) {
				return ""
			}
			if at.Before(minted) {
				before++
			}
		}
		raw, _ := json.Marshal(map[string]any{"owner": row["owner"], "name": row["name"], "before": before})
		return "agent_tokens[minted-sha256=" + sha256HexString(string(raw)) + "]"
	default:
		return ""
	}
	selector := map[string]any{}
	for _, key := range keys {
		if row[key] != nil {
			selector[key] = row[key]
		}
	}
	if len(selector) == 0 || catalog.find(table, selector) == nil {
		return ""
	}
	raw, _ := json.Marshal(selector)
	return table + "[selector-sha256=" + sha256HexString(string(raw)) + "]"
}

// childIdentity names a row under the row of table whose id is id, or answers "" where that row
// has no identity of its own.
func (catalog r4PreparedSourceCatalog) childIdentity(table string, id any, suffix string) string {
	parent := catalog.identity(table, catalog.find(table, map[string]any{"id": id}))
	if parent == "" {
		return ""
	}
	return parent + suffix
}

// subjectEvent names an event about one comment or message (its payload's comment_id or
// message_id, or the post its payload is) by its type, that post's identity, the target and
// attempt its payload names where it names them, and how many events of the same kind about the
// same post came before it. A delivery receipt's owner sequence, and so its id, is taken in the
// order concurrent settlements commit, while the post, the attempt and the order of one attempt's
// own settlements are what the event is. It answers "" for an event about no post the catalog
// names.
func (catalog r4PreparedSourceCatalog) subjectEvent(row map[string]any) string {
	subjectOf := func(event map[string]any) (string, any) {
		payload, _ := event["payload"].(map[string]any)
		for _, ref := range []struct{ member, table string }{{"comment_id", "comments"}, {"message_id", "messages"}, {"id", "comments"}, {"id", "messages"}} {
			if id := payload[ref.member]; id != nil && catalog.find(ref.table, map[string]any{"id": id}) != nil {
				return ref.table, id
			}
		}
		return "", nil
	}
	table, id := subjectOf(row)
	if table == "" {
		return ""
	}
	subject := catalog.identity(table, catalog.find(table, map[string]any{"id": id}))
	at, err := strconv.ParseInt(fmt.Sprint(row["id"]), 10, 64)
	if subject == "" || err != nil {
		return ""
	}
	payload, _ := row["payload"].(map[string]any)
	before := 0
	for _, other := range catalog["events"] {
		otherAt, err := strconv.ParseInt(fmt.Sprint(other["id"]), 10, 64)
		if err != nil || otherAt >= at || !reflect.DeepEqual(other["type"], row["type"]) {
			continue
		}
		otherTable, otherID := subjectOf(other)
		otherPayload, _ := other["payload"].(map[string]any)
		if otherTable == table && reflect.DeepEqual(otherID, id) &&
			reflect.DeepEqual(otherPayload["target"], payload["target"]) && reflect.DeepEqual(otherPayload["attempt"], payload["attempt"]) {
			before++
		}
	}
	raw, _ := json.Marshal(map[string]any{"type": row["type"], "subject": subject, "target": payload["target"], "attempt": payload["attempt"], "before": before})
	return "events[subject-sha256=" + sha256HexString(string(raw)) + "]"
}

type r4PreparedResource struct {
	Table string
	Row   map[string]any
}

func (catalog r4PreparedSourceCatalog) resource(object map[string]any, parent r4PreparedResource) r4PreparedResource {
	table, selectors := "", map[string]any{}
	if claim, ok := object["claim"].(map[string]any); ok {
		// The contended route copies a donor's claim into its target, so two rows can hold one
		// claim. Its value then names neither, and the first row the catalog read would be
		// whichever row Postgres returned first, so the caller pins the row it means.
		switch held := catalog.claimHolders(claim); len(held) {
		case 0:
		case 1:
			return r4PreparedResource{"issues", held[0]}
		default:
			return parent
		}
	}
	switch {
	case object["repo"] != nil && object["branch"] != nil:
		table, selectors = "architecture_sources", map[string]any{"repo": object["repo"], "branch": object["branch"]}
	case object["type"] != nil && object["payload"] != nil && object["id"] != nil:
		table, selectors = "events", map[string]any{"id": object["id"]}
	case object["session_id"] != nil && object["last_seen"] != nil:
		table, selectors = "native_sessions", map[string]any{"session_id": object["session_id"]}
	case object["repository"] != nil && object["run_id"] != nil && object["attempt"] != nil:
		// An answer spells run_id as the decimal text of the bigint the row stores.
		table, selectors = "spec_check_run_reads", map[string]any{"repository": object["repository"], "run_id": json.Number(fmt.Sprint(object["run_id"])), "attempt": object["attempt"]}
	case object["comment_id"] != nil && object["target"] != nil && object["attempt"] != nil:
		table, selectors = "comment_deliveries", map[string]any{"comment_id": object["comment_id"], "target": object["target"], "attempt": object["attempt"]}
	case object["message_id"] != nil && object["attempt"] != nil:
		table, selectors = "message_deliveries", map[string]any{"message_id": object["message_id"], "attempt": object["attempt"]}
	default:
		resource := fieldRowObjectResource(object, fieldRowBindingResource{})
		table = resource.Table
		if table != "" && resource.Key != "" {
			selectors[resource.Key] = resource.Value
		}
	}
	if table == "delivery_settings" && len(catalog[table]) == 1 {
		return r4PreparedResource{table, catalog[table][0]}
	}
	if row := catalog.find(table, selectors); row != nil {
		return r4PreparedResource{table, row}
	}
	// A comment reads as a message does (fieldRowObjectResource), so one whose id no message has
	// is looked for among the comments.
	if id := object["id"]; id != nil {
		if row := catalog.find("comments", map[string]any{"id": id}); row != nil {
			return r4PreparedResource{"comments", row}
		}
	}
	return parent
}

// claimHolders answers the issues rows that hold claim: its actor, since its time.
func (catalog r4PreparedSourceCatalog) claimHolders(claim map[string]any) []map[string]any {
	at, _ := claim["at"].(string)
	var held []map[string]any
	for _, row := range catalog["issues"] {
		if reflect.DeepEqual(row["claimed_by"], claim["actor"]) && r4PreparedSameTime(row["claimed_at"], at) {
			held = append(held, row)
		}
	}
	return held
}

func r4PreparedSameTime(left, right any) bool {
	ls, lok := left.(string)
	rs, rok := right.(string)
	if !lok || !rok {
		return false
	}
	lt, le := time.Parse(time.RFC3339Nano, ls)
	rt, re := time.Parse(time.RFC3339Nano, rs)
	return le == nil && re == nil && lt.Equal(rt)
}

func (catalog r4PreparedSourceCatalog) scalar(key string, value any, resource r4PreparedResource) (r4PreparedSource, bool) {
	table, column, row := resource.Table, key, resource.Row
	switch key {
	case "token_id":
		table, column, row = "agent_tokens", "id", catalog.find("agent_tokens", map[string]any{"id": value})
	case "event_ids", "event_id":
		table, column, row = "events", "id", catalog.find("events", map[string]any{"id": value})
	case "primary_artifact_id", "artifact_id", "verification_artifact_id", "plan_artifact_id", "check_artifact_id":
		table, column, row = "artifacts", "id", catalog.find("artifacts", map[string]any{"id": value})
	case "comment_id":
		table, column, row = "comments", "id", catalog.find("comments", map[string]any{"id": value})
	case "message_id":
		table, column, row = "messages", "id", catalog.find("messages", map[string]any{"id": value})
	case "broadcast_id":
		table, column, row = "broadcasts", "id", catalog.find("broadcasts", map[string]any{"id": value})
	case "item_id":
		table, column, row = "messages", "id", catalog.find("messages", map[string]any{"id": value})
		if row == nil {
			table, row = "comments", catalog.find("comments", map[string]any{"id": value})
		}
	case "mark_id":
		table, column, row = "comments", "id", catalog.find("comments", map[string]any{"id": value})
	case "block_id":
		// An anchor's block is the block of the anchor's document its quote stands in; a block a
		// log line names beside its document is that document's.
		var artifact any
		switch {
		case table == "comments" && row != nil:
			anchor, _ := row["anchor"].(map[string]any)
			artifact = anchor["artifact_id"]
		case table == "artifacts" && row != nil:
			artifact = row["id"]
		default:
			return r4PreparedSource{}, false
		}
		table, column, row = "document_blocks", "block_id", catalog.find("document_blocks", map[string]any{"artifact_id": artifact, "block_id": value})
	case "made_at_value":
		if table == "component_facts" {
			column = "made_at"
		}
	case "changed_at_value":
		if table == "component_facts" {
			column = "changed_at"
		}
	case "at":
		if table == "issues" {
			column = "claimed_at"
		}
	}
	if row == nil {
		return r4PreparedSource{}, false
	}
	source := catalog.identity(table, row)
	if source == "" {
		return r4PreparedSource{}, false
	}
	actual := row[column]
	if key == "last_seen" && table == "native_sessions" && reflect.DeepEqual(actual, value) {
		return r4PreparedSource{Value: actual, Source: source + ".last_seen"}, true
	}
	if r4PreparedSameTime(actual, value) {
		return r4PreparedSource{Value: actual, Source: source + "." + column, Clock: true}, true
	}
	// A key that is not text or a number, as route_roster's boolean singleton id, is no generated
	// value, so it compares exactly.
	if _, identity := jsonScalarString(value); identity && (column == "id" || key == "block_id" || key == "envelope_id") && reflect.DeepEqual(actual, value) {
		return r4PreparedSource{Value: actual, Source: source + "." + column}, true
	}
	return r4PreparedSource{}, false
}

func (catalog r4PreparedSourceCatalog) observe(obs *r4Observation, path, key string, value any, resource r4PreparedResource) {
	switch node := value.(type) {
	case map[string]any:
		if claim, ok := node["claim"].(map[string]any); ok {
			if held := catalog.claimHolders(claim); len(held) > 1 {
				keys := make([]string, len(held))
				for index, row := range held {
					keys[index] = fmt.Sprint(row["key"])
				}
				slices.Sort(keys)
				r4PreparedRememberSource(obs, r4PreparedSharedClaimKey+path, r4PreparedSource{Value: strings.Join(keys, ","), Source: "shared-claim"})
			}
		}
		resource = catalog.resource(node, resource)
		for member, child := range node {
			childResource := resource
			switch member {
			case "actor", "author", "created_by", "updated_by", "origin":
				childResource = r4PreparedResource{}
			case "freshness":
				if len(catalog["delivery_settings"]) == 1 {
					childResource = r4PreparedResource{"delivery_settings", catalog["delivery_settings"][0]}
				}
			}
			catalog.observe(obs, path+"."+member, member, child, childResource)
		}
	case []any:
		for index, child := range node {
			catalog.observe(obs, fmt.Sprintf("%s[%d]", path, index), key, child, resource)
		}
	default:
		if source, ok := catalog.scalar(key, value, resource); ok {
			r4PreparedRememberSource(obs, path, source)
		} else if source, ok := catalog.diagnostic(value, resource); ok {
			r4PreparedRememberSource(obs, path, source)
		}
	}
}

func r4PreparedObserveSources(t *testing.T, obs *r4Observation, stack *r4PreparedStack) {
	t.Helper()
	catalog := r4PreparedSourceCatalog{}
	for _, table := range r4PreparedSourceTables {
		var exists bool
		if err := stack.Pool.QueryRow(context.Background(), `select to_regclass($1) is not null`, table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			continue
		}
		rows, err := stack.Pool.Query(context.Background(), `select row_to_json(r)::text from `+table+` r`)
		if err != nil {
			t.Fatalf("%s source catalog %s: %v", stack.Role, table, err)
		}
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				t.Fatal(err)
			}
			value, err := decodeStrictJSON([]byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			catalog[table] = append(catalog[table], value.(map[string]any))
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if stack.Listener != nil {
		answer := r4PreparedListenerRead(t, stack, "/v1/sessions")
		if answer.status != http.StatusOK {
			t.Fatalf("%s native session source status=%d", stack.Role, answer.status)
		}
		value, err := decodeStrictJSON(answer.body)
		if err != nil {
			t.Fatal(err)
		}
		var collect func(any)
		collect = func(value any) {
			switch node := value.(type) {
			case map[string]any:
				if node["session_id"] != nil && node["last_seen"] != nil {
					catalog["native_sessions"] = append(catalog["native_sessions"], node)
				} else {
					for _, child := range node {
						collect(child)
					}
				}
			case []any:
				for _, child := range node {
					collect(child)
				}
			}
		}
		collect(value)
	}
	for name, answer := range obs.Answers {
		if value, err := decodeStrictJSON(answer.Body); err == nil {
			catalog.observe(obs, "answer:"+name+":$", "", value, r4PreparedResource{})
		}
	}
	catalog.observeTables(obs)
	catalog.observeLogs(obs)
	for _, claim := range r4PreparedSharedClaims(obs) {
		t.Logf("r4-shared-claim: role=%s path=%s rows=%s pinned=%t", obs.Role, claim.Path, claim.Rows, claim.Pinned)
	}
	key := r4PreparedSourceKey{obs.Role, obs.Window.Start}
	t.Cleanup(func() { r4PreparedSourceFacts.Delete(key) })
}

// observeTables gives each value of obs's table rows that names a row of catalog that row's source,
// each observed row read as the catalog row its key's columns pick out of the table its name ends
// with ("versions|artifact_versions" is artifact_versions).
func (catalog r4PreparedSourceCatalog) observeTables(obs *r4Observation) {
	for table, rows := range obs.Tables {
		actualTable := table[strings.LastIndex(table, "|")+1:]
		for _, row := range rows {
			selectors := map[string]any{}
			for _, part := range strings.Split(row.Key, ",") {
				column, raw, ok := strings.Cut(part, "=")
				if !ok {
					continue
				}
				if value, present := row.Columns[column]; present {
					selectors[column] = value
				} else {
					selectors[column] = raw
				}
			}
			if (actualTable == "delivery_settings" || actualTable == "route_roster") && len(catalog[actualTable]) == 1 {
				selectors = map[string]any{"id": catalog[actualTable][0]["id"]}
			}
			resource := r4PreparedResource{actualTable, catalog.find(actualTable, selectors)}
			catalog.observe(obs, fmt.Sprintf("table:%s[%s]", table, row.Key), "", row.Columns, resource)
		}
	}
}

// r4PreparedLogKeys names the member a log attribute reads as where a producer logs a generated id
// under a name of its own: the broadcast delivery and delivery sweep lines (api/broadcasts.go,
// api/delivery_sweep.go) name a message's and a comment's id message and comment, and the anchor
// line (api/anchors.go) names its document's id artifact and that document's block's id block.
var r4PreparedLogKeys = map[string]string{"message": "message_id", "comment": "comment_id", "artifact": "artifact_id", "block": "block_id"}

// observeLogs gives each attribute of obs's log lines that names a row of catalog that row's
// source, as a member of an answer takes it. A line that names a document reads its other
// attributes as that document's, as a block of it.
func (catalog r4PreparedSourceCatalog) observeLogs(obs *r4Observation) {
	for stream, entries := range obs.Logs {
		for index, entry := range entries {
			resource := r4PreparedResource{}
			if document := catalog.find("artifacts", map[string]any{"id": entry.Attrs["artifact"]}); entry.Attrs["artifact"] != nil && document != nil {
				resource = r4PreparedResource{"artifacts", document}
			}
			for attr, value := range entry.Attrs {
				path := fmt.Sprintf("log:%s[%d].%s", stream, index, attr)
				key := attr
				if member, renamed := r4PreparedLogKeys[attr]; renamed {
					key = member
				}
				if source, ok := catalog.scalar(key, value, resource); ok {
					r4PreparedRememberSource(obs, path, source)
				} else if source, ok := catalog.diagnostic(value, resource); ok {
					r4PreparedRememberSource(obs, path, source)
				}
			}
		}
	}
}

func r4PreparedBindSources(cfg *r4ComparisonConfig, left, right *r4Observation) error {
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	if cfg.TableIDPaths == nil {
		cfg.TableIDPaths = map[string]string{}
	}
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	bind := func(path, rightPath string, lv, rv any, ids map[string]string, times map[string]identifierTimestampBinding, lStart, rStart, lOp, rOp time.Time) error {
		for _, permission := range cfg.TablePermissions {
			if permission.Location.canonicalPath() == path {
				return nil
			}
		}
		for name, answerCfg := range cfg.AnswerConfigs {
			for _, permission := range answerCfg.R4Permissions {
				if path == "answer:"+name+":"+permission.Path {
					return nil
				}
			}
		}
		ls, lok := r4PreparedSourceAt(left, path)
		rs, rok := r4PreparedSourceAt(right, rightPath)
		if lok != rok {
			return fmt.Errorf("%s lacks one side's source evidence", path)
		}
		if !lok || !rok {
			return nil
		}
		if ls.Source != rs.Source || ls.Clock != rs.Clock {
			return fmt.Errorf("%s does not refer to corresponding source resources", path)
		}
		if len(ls.Parts) != 0 || len(rs.Parts) != 0 {
			if !reflect.DeepEqual(ls.Value, lv) || !reflect.DeepEqual(rs.Value, rv) {
				return fmt.Errorf("%s diagnostic changed after its source capture", path)
			}
			want, ok := lv.(string)
			if !ok || len(ls.Parts) != len(rs.Parts) {
				return fmt.Errorf("%s has incompatible diagnostic source slots", path)
			}
			for index := range cfg.Permitted {
				permission := cfg.Permitted[index]
				if permission.Location.canonicalPath() != path {
					continue
				}
				var err error
				want, err = computeR4Expected(permission, want)
				if err != nil {
					return fmt.Errorf("%s source transform: %w", path, err)
				}
				cfg.Permitted = append(cfg.Permitted[:index:index], cfg.Permitted[index+1:]...)
				break
			}
			for index, part := range ls.Parts {
				other := rs.Parts[index]
				if part.Source != other.Source || strings.Count(want, part.Needle) != 1 {
					return fmt.Errorf("%s diagnostic source slot is ambiguous", path)
				}
				want = strings.Replace(want, part.Needle, other.Needle, 1)
			}
			if want != rv {
				return fmt.Errorf("%s differs outside its exact source-clock and declared text transformation", path)
			}
			lid, _ := lv.(string)
			rid, _ := rv.(string)
			ids[path] = ls.Source
			return cfg.IDBinder.BindPair(lid, rid, ls.Source)
		}
		if ls.Clock {
			if !r4PreparedSameTime(ls.Value, lv) || !r4PreparedSameTime(rs.Value, rv) {
				return fmt.Errorf("%s timestamp differs from its source column", path)
			}
			lt, _ := time.Parse(time.RFC3339Nano, ls.Value.(string))
			rt, _ := time.Parse(time.RFC3339Nano, rs.Value.(string))
			lWritten, err := r4PreparedWrittenBefore(left, ls, lt, lOp)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			rWritten, err := r4PreparedWrittenBefore(right, rs, rt, rOp)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			times[path] = identifierTimestampBinding{SourceColumn: ls.Source, LeftExpected: lt, RightExpected: rt,
				Preexisting: lt.Before(lStart) || rt.Before(rStart) || (lWritten && rWritten)}
			return nil
		}
		if !reflect.DeepEqual(ls.Value, lv) || !reflect.DeepEqual(rs.Value, rv) {
			return fmt.Errorf("%s identity differs from its source column", path)
		}
		lid, lok := jsonScalarString(lv)
		rid, rok := jsonScalarString(rv)
		if !lok || !rok {
			return fmt.Errorf("%s source identity is not scalar", path)
		}
		ids[path] = ls.Source
		return cfg.IDBinder.BindPair(lid, rid, ls.Source)
	}
	// Every path is bound whatever another path's binding found, so which paths bind does not
	// depend on the order a map is walked in; each failure is reported.
	var failures []error
	var walk func(string, string, any, any, map[string]string, map[string]identifierTimestampBinding, time.Time, time.Time, time.Time, time.Time)
	walk = func(path, rightPath string, lv, rv any, ids map[string]string, times map[string]identifierTimestampBinding, lStart, rStart, lOp, rOp time.Time) {
		switch node := lv.(type) {
		case map[string]any:
			other, ok := rv.(map[string]any)
			if !ok {
				return
			}
			for key, value := range node {
				walk(path+"."+key, rightPath+"."+key, value, other[key], ids, times, lStart, rStart, lOp, rOp)
			}
		case []any:
			other, ok := rv.([]any)
			if !ok || len(node) != len(other) {
				return
			}
			for index := range node {
				suffix := "[" + strconv.Itoa(index) + "]"
				walk(path+suffix, rightPath+suffix, node[index], other[index], ids, times, lStart, rStart, lOp, rOp)
			}
		default:
			if err := bind(path, rightPath, lv, rv, ids, times, lStart, rStart, lOp, rOp); err != nil {
				failures = append(failures, err)
			}
		}
	}
	for name, answer := range left.Answers {
		other, ok := right.Answers[name]
		if !ok {
			continue
		}
		lv, le := decodeStrictJSON(answer.Body)
		rv, re := decodeStrictJSON(other.Body)
		if le != nil || re != nil {
			continue
		}
		answerCfg := cfg.AnswerConfigs[name]
		if answerCfg.IDPaths == nil {
			answerCfg.IDPaths = map[string]string{}
		}
		if answerCfg.TimestampPaths == nil {
			answerCfg.TimestampPaths = map[string]identifierTimestampBinding{}
		}
		ids, times := map[string]string{}, map[string]identifierTimestampBinding{}
		prefix := "answer:" + name + ":"
		// A read stores nothing, so a stored timestamp it returns was written before the read began.
		lStart, rStart := left.Window.Start, right.Window.Start
		if reads := func(method string) bool { return method == http.MethodGet || method == http.MethodHead }; reads(answer.Method) && reads(other.Method) &&
			!answer.Window.Start.IsZero() && !other.Window.Start.IsZero() {
			lStart, rStart = answer.Window.Start, other.Window.Start
		}
		walk(prefix+"$", prefix+"$", lv, rv, ids, times, lStart, rStart, answer.Window.Start, other.Window.Start)
		for path, source := range ids {
			answerCfg.IDPaths[strings.TrimPrefix(path, prefix)] = source
		}
		for path, source := range times {
			answerCfg.TimestampPaths[strings.TrimPrefix(path, prefix)] = source
		}
		cfg.AnswerConfigs[name] = answerCfg
	}
	// keyPairs reports whether candidate is the right side's row of the left row: each column of
	// the row's key names one source on both sides or holds one value, and one names a source.
	keyPairs := func(root, candidateRoot string, row, candidate r4TableRow) bool {
		sourced := false
		for _, part := range strings.Split(row.Key, ",") {
			column, _, ok := strings.Cut(part, "=")
			if !ok {
				return false
			}
			ls, lok := r4PreparedSourceAt(left, root+"."+column)
			rs, rok := r4PreparedSourceAt(right, candidateRoot+"."+column)
			switch {
			case lok && rok && !ls.Clock && ls.Source == rs.Source && reflect.DeepEqual(ls.Value, row.Columns[column]) && reflect.DeepEqual(rs.Value, candidate.Columns[column]):
				sourced = true
			case lok || rok || !reflect.DeepEqual(row.Columns[column], candidate.Columns[column]):
				return false
			}
		}
		return sourced
	}
	for table, rows := range left.Tables {
		others := right.Tables[table]
	rows:
		for _, row := range rows {
			root := fmt.Sprintf("table:%s[%s]", table, row.Key)
			var other *r4TableRow
			for index := range others {
				if others[index].Key == row.Key {
					other = &others[index]
					break
				}
			}
			if other == nil {
				for index := range others {
					candidate := &others[index]
					candidateRoot := fmt.Sprintf("table:%s[%s]", table, candidate.Key)
					matches := keyPairs(root, candidateRoot, row, *candidate)
					for key, value := range row.Columns {
						ls, lok := r4PreparedSourceAt(left, root+"."+key)
						rs, rok := r4PreparedSourceAt(right, candidateRoot+"."+key)
						if key == "id" && lok && rok && ls.Source == rs.Source && reflect.DeepEqual(ls.Value, value) {
							matches = true
						}
						if key == "event" {
							if event, ok := value.(map[string]any); ok {
								ls, lok := r4PreparedSourceAt(left, root+".event.id")
								rs, rok := r4PreparedSourceAt(right, candidateRoot+".event.id")
								if lok && rok && ls.Source == rs.Source && reflect.DeepEqual(ls.Value, event["id"]) {
									matches = true
								}
							}
						}
					}
					if matches {
						if other != nil {
							failures = append(failures, fmt.Errorf("%s has ambiguous source rows", root))
							continue rows
						}
						other = candidate
					}
				}
			}
			if other == nil {
				continue
			}
			rightRoot := fmt.Sprintf("table:%s[%s]", table, other.Key)
			walk(root, rightRoot, row.Columns, other.Columns, cfg.TableIDPaths, cfg.TableTimestamps, left.Window.Start, right.Window.Start, left.Window.Start, right.Window.Start)
		}
	}
	if cfg.LogIDAttrs == nil {
		cfg.LogIDAttrs = map[string]string{}
	}
	if cfg.LogRunScopedAttrs == nil {
		cfg.LogRunScopedAttrs = map[string]func(string, string) error{}
	}
	if cfg.LogTimestampAttrs == nil {
		cfg.LogTimestampAttrs = map[string]identifierTimestampBinding{}
	}
	for stream, entries := range left.Logs {
		others := right.Logs[stream]
		// No stored column holds a log line's time, so it binds to the window the case observed.
		if _, declared := cfg.LogTimestampAttrs[stream+".time"]; !declared {
			cfg.LogTimestampAttrs[stream+".time"] = identifierTimestampBinding{}
		}
		bound := map[string]int{}
		for index := range min(len(entries), len(others)) {
			for attr, value := range entries[index].Attrs {
				if attr == "time" {
					continue
				}
				path := fmt.Sprintf("log:%s[%d].%s", stream, index, attr)
				ids := map[string]string{}
				if err := bind(path, path, value, others[index].Attrs[attr], ids, map[string]identifierTimestampBinding{}, left.Window.Start, right.Window.Start, left.Window.Start, right.Window.Start); err != nil {
					failures = append(failures, err)
					continue
				}
				if source, ok := ids[path]; ok {
					cfg.LogIDAttrs[stream+"."+attr] = source
					bound[attr]++
				}
			}
		}
		for attr, count := range bound {
			if count != min(len(entries), len(others)) {
				failures = append(failures, fmt.Errorf("log:%s.%s mixes source-bound and unbound lines", stream, attr))
			}
		}
	}
	// A claim several issues rows hold names no row by its value (catalog.resource), so its time
	// binds only where the caller pinned the row it means.
	for _, side := range []*r4Observation{left, right} {
		for _, claim := range r4PreparedSharedClaims(side) {
			if !claim.Pinned {
				failures = append(failures, fmt.Errorf("%s %s.claim.at: issues rows %s hold this claim and no source pins the row it means", side.Role, claim.Path, claim.Rows))
			}
		}
	}
	return errors.Join(failures...)
}

func (catalog r4PreparedSourceCatalog) diagnostic(value any, resource r4PreparedResource) (r4PreparedSource, bool) {
	text, ok := value.(string)
	if !ok {
		return r4PreparedSource{}, false
	}
	var parts []r4PreparedClockPart
	if resource.Table == "issues" && resource.Row != nil {
		if raw, ok := resource.Row["claimed_at"].(string); ok {
			at, err := time.Parse(time.RFC3339Nano, raw)
			if err == nil {
				needle := r4PreparedClaimedAt(at)
				if strings.Count(text, needle) == 1 {
					parts = append(parts, r4PreparedClockPart{needle, catalog.identity("issues", resource.Row) + ".claimed_at/RFC3339"})
				}
			}
		}
	}
	if len(parts) == 0 {
		return r4PreparedSource{}, false
	}
	for index := 1; index < len(parts); index++ {
		for at := index; at > 0 && parts[at].Source < parts[at-1].Source; at-- {
			parts[at], parts[at-1] = parts[at-1], parts[at]
		}
	}
	sources := make([]string, len(parts))
	for index, part := range parts {
		sources[index] = part.Source
	}
	return r4PreparedSource{Value: value, Source: "generated-value-binding/" + strings.Join(sources, "+"), Parts: parts}, true
}

// r4PreparedBindProjectedAnswer binds the generated values of left's answer answerName against
// value, the member at memberPath of right's answer, under right's sources of that member and
// right's watched writes. The projections hold that answer alone: the two observations' own
// comparison binds their tables and log lines.
func r4PreparedBindProjectedAnswer(cfg *r4ComparisonConfig, left, right *r4Observation, answerName, memberPath string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	answer := right.Answers[answerName]
	answer.Body = body
	only := func(role string, window identifierTimeWindow, answer identifierObservedAnswer) *r4Observation {
		return &r4Observation{Role: role, Window: window, Answers: map[string]identifierObservedAnswer{answerName: answer},
			Tables: map[string][]r4TableRow{}, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{}}
	}
	projection := only(right.Role+"|projection:"+memberPath, right.Window, answer)
	prefix := "answer:" + answerName + ":" + memberPath
	forget := r4PreparedShareFacts(right, projection, func(path string) (string, bool) {
		suffix, ok := strings.CutPrefix(path, prefix)
		return "answer:" + answerName + ":$" + suffix, ok && (suffix == "" || suffix[0] == '.' || suffix[0] == '[')
	})
	defer forget()
	return r4PreparedBindSources(cfg, only(left.Role, left.Window, left.Answers[answerName]), projection)
}

// r4PreparedShareFacts gives to, an observation made from from's bytes under a role or window
// start of its own, from's watched writes and, at each path of from that mapPath names a path of
// to for, that path's source; a path mapPath answers false for takes no source in to. It answers
// the function that forgets what it gave.
func r4PreparedShareFacts(from, to *r4Observation, mapPath func(string) (string, bool)) func() {
	r4PreparedSourcesOf(from).Range(func(key, value any) bool {
		if path, ok := mapPath(key.(string)); ok {
			r4PreparedRememberSource(to, path, value.(r4PreparedSource))
		}
		return true
	})
	toKey := r4PreparedSourceKey{to.Role, to.Window.Start}
	if facts, ok := r4PreparedWriteFacts.Load(r4PreparedSourceKey{from.Role, from.Window.Start}); ok {
		target, _ := r4PreparedWriteFacts.LoadOrStore(toKey, &sync.Map{})
		facts.(*sync.Map).Range(func(source, writes any) bool {
			prior, _ := target.(*sync.Map).Load(source)
			held, _ := prior.([]r4PreparedWrite)
			target.(*sync.Map).Store(source, append(append([]r4PreparedWrite(nil), held...), writes.([]r4PreparedWrite)...))
			return true
		})
	}
	return func() {
		r4PreparedSourceFacts.Delete(toKey)
		r4PreparedWriteFacts.Delete(toKey)
	}
}

// r4PreparedCopyFacts is r4PreparedShareFacts for an observation a case derives from another and
// compares: what it gives is forgotten when the test ends.
func r4PreparedCopyFacts(t *testing.T, from, to *r4Observation, mapPath func(string) (string, bool)) {
	t.Helper()
	if (r4PreparedSourceKey{from.Role, from.Window.Start}) == (r4PreparedSourceKey{to.Role, to.Window.Start}) {
		t.Fatalf("%s: a derived observation under its source's role and window start would hold its source's facts", to.Role)
	}
	t.Cleanup(r4PreparedShareFacts(from, to, mapPath))
}

// r4PreparedWrite is a stored timestamp a case watched one of its own operations write: the
// operation, the window the case observed it over, and the value its column held once the
// operation returned.
type r4PreparedWrite struct {
	Operation string
	Window    identifierTimeWindow
	Value     string
}

var r4PreparedWriteFacts sync.Map

// r4PreparedRememberWrite records that write put its value into the stored column source names,
// as r4PreparedSource.Source names a column.
func r4PreparedRememberWrite(t *testing.T, obs *r4Observation, source string, write r4PreparedWrite) {
	key := r4PreparedSourceKey{obs.Role, obs.Window.Start}
	facts, _ := r4PreparedWriteFacts.LoadOrStore(key, &sync.Map{})
	prior, _ := facts.(*sync.Map).Load(source)
	writes, _ := prior.([]r4PreparedWrite)
	facts.(*sync.Map).Store(source, append(append([]r4PreparedWrite(nil), writes...), write))
	t.Cleanup(func() { r4PreparedWriteFacts.Delete(key) })
}

// r4PreparedWriteOf is the latest watched write that put source's value into its column.
func r4PreparedWriteOf(obs *r4Observation, source r4PreparedSource) (r4PreparedWrite, bool) {
	facts, ok := r4PreparedWriteFacts.Load(r4PreparedSourceKey{obs.Role, obs.Window.Start})
	if !ok {
		return r4PreparedWrite{}, false
	}
	stored, _ := facts.(*sync.Map).Load(source.Source)
	writes, _ := stored.([]r4PreparedWrite)
	for index := len(writes) - 1; index >= 0; index-- {
		if r4PreparedSameTime(writes[index].Value, source.Value) {
			return writes[index], true
		}
	}
	return r4PreparedWrite{}, false
}

// r4PreparedWrittenBefore reports whether the watched write of source's value, at, ended before
// op, the start of the operation whose bytes hold the value, which then found it stored. A watched
// write whose window does not hold at did not generate it, and is refused.
func r4PreparedWrittenBefore(obs *r4Observation, source r4PreparedSource, at, op time.Time) (bool, error) {
	write, ok := r4PreparedWriteOf(obs, source)
	if !ok {
		return false, nil
	}
	if write.Window.Start.IsZero() || write.Window.End.IsZero() || !write.Window.contains(at) {
		return false, fmt.Errorf("%s holds a value outside the window of %s, which wrote it", source.Source, write.Operation)
	}
	return !op.IsZero() && write.Window.End.Before(op), nil
}
