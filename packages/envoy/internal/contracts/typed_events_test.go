package contracts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func requireTypedBody(t *testing.T, typ reflect.Type, seen map[reflect.Type]bool) {
	t.Helper()
	if seen[typ] {
		return
	}
	seen[typ] = true
	switch typ.Kind() {
	case reflect.Map, reflect.Interface:
		t.Errorf("decoded body retains an untyped/object map member: %s", typ)
	case reflect.Pointer, reflect.Slice, reflect.Array:
		requireTypedBody(t, typ.Elem(), seen)
	case reflect.Struct:
		for i := range typ.NumField() {
			requireTypedBody(t, typ.Field(i).Type, seen)
		}
	}
}
func TestEveryMapperDecodesATypedEvent(t *testing.T) {
	t.Parallel()
	if len(mapperRegistry) == 0 {
		t.Fatal(emptyMapperRegistry)
	}
	for _, declaration := range mapperRegistry {
		t.Run(declaration.Event+"/"+declaration.Map.kind(), func(t *testing.T) {
			if declaration.Decode == nil {
				t.Fatal("mapper has no typed decoder")
			}
			// Each unmodified recorded body of the event proves the event's shared decoder; the
			// consumer scenarios built from recordings are left to their own goldens.
			walked := 0
			for _, fixture := range githubEnvelopeGoldenFixtures {
				if fixture.event != declaration.Event || !strings.HasPrefix(fixture.name, "recorded/") {
					continue
				}
				walked++
				raw, err := os.ReadFile(filepath.Join(githubGoldenDeliveries, fixture.name+".json"))
				if err != nil {
					t.Fatal(err)
				}
				body, err := declaration.Decode(raw)
				if err != nil {
					t.Fatal(err)
				}
				requireTypedBody(t, reflect.TypeOf(body), map[reflect.Type]bool{})
				// Keeping only decoded fields must not change output: this tests the declaration's decoder
				// against its mapper, rather than a type name that production could ignore.
				reduced, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				delivery := githubDelivery{Event: declaration.Event, Body: raw, ID: "typed-replay", MentionTrigger: "@legion"}
				original := mapperOutput(t, declaration, delivery)
				delivery.Body = reduced
				if got := mapperOutput(t, declaration, delivery); !reflect.DeepEqual(got, original) {
					t.Fatalf("typed decode lost a field read by the mapper\noriginal: %#v\nredecoded: %#v", original, got)
				}
			}
			if walked == 0 {
				t.Fatal("no recorded body proves this mapper's typed event")
			}
		})
	}
}
func mapperOutput(t *testing.T, d mapperDecl, delivery githubDelivery) any {
	t.Helper()
	switch mapper := d.Map.(type) {
	case envelopeMapper:
		items, err := mapper(delivery)
		if err != nil {
			t.Fatal(err)
		}
		for i := range items {
			items[i].IssuedAt = 0
		}
		return items
	case observationMapper:
		items, err := mapper(delivery)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	t.Fatal("unknown mapper kind")
	return nil
}
func TestEverySlackMapperDecodesATypedEvent(t *testing.T) {
	t.Parallel()
	requireTypedBody(t, reflect.TypeOf(SlackBody{}), map[reflect.Type]bool{})
	for _, name := range []string{"event_callback", "url_verification"} {
		raw, err := os.ReadFile(slackFixture(name))
		if err != nil {
			t.Fatal(err)
		}
		body, err := DecodeSlackBody(raw)
		if err != nil {
			t.Fatal(err)
		}
		if body.Type != name {
			t.Fatalf("%s decoded type %q", name, body.Type)
		}
	}
}
func slackFixture(name string) string {
	return filepath.Join("..", "..", "scripts", "fixtures", "slack", name+".json")
}

//nolint:paralleltest // -update rewrites the shared Slack goldens.
func TestSlackEnvelopeGoldens(t *testing.T) {
	for _, name := range []string{"event_callback", "url_verification"} {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(slackFixture(name))
			if err != nil {
				t.Fatal(err)
			}
			body, err := DecodeSlackBody(raw)
			if err != nil {
				t.Fatal(err)
			}
			envelopes := []githubEnvelopeGolden{}
			if body.Type == "event_callback" {
				for _, item := range SlackEnvelopes(SlackEnvelopeInput{Body: body}) {
					envelopes = append(envelopes, githubEnvelopeGolden{item.Topic, item.PayloadSummary, json.RawMessage(item.Payload)})
				}
			}
			encoded, err := json.MarshalIndent(envelopes, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			encoded = append(encoded, '\n')
			path := filepath.Join("..", "..", "..", "contracts", "fixtures", "slack-envelopes", name+".json")
			if *updateGoldens {
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, encoded, 0644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(want) != string(encoded) {
				t.Fatalf("Slack replay changed\ngot:\n%s\nwant:\n%s", encoded, want)
			}
		})
	}
}
func TestTypedGithubOptionalFieldsAndTimestampText(t *testing.T) {
	t.Parallel()
	const timestamp = "2026-12-01T01:02:03.000+00:00"
	for _, number := range []string{`7.5`, `-1`, `"not-a-number"`, `{}`, `null`} {
		raw := []byte(`{"action":"submitted","repository":{"full_name":"acme/widgets"},"pull_request":{"number":7,"title":false,"stack":{"number":` + number + `}},"review":{"id":42,"body":"@legion text","user":{"login":"reader"},"author_association":"MEMBER","submitted_at":"` + timestamp + `"}}`)
		event, err := DecodeGithubEvent("pull_request_review", raw)
		if err != nil {
			t.Fatalf("optional field refused whole body: %v", err)
		}
		items := GithubEnvelopes(GithubEnvelopeInput{Event: "pull_request_review", Body: event}, "@legion")
		if len(items) != 3 {
			t.Fatalf("malformed optional number changed fan-out: %d", len(items))
		}
		for _, item := range items {
			var payload map[string]string
			if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
				t.Fatal(err)
			}
			if payload["submitted_at"] != timestamp || payload["author_association"] != "MEMBER" {
				t.Fatalf("timestamp/association changed: %+v", payload)
			}
		}
	}
	for _, event := range []string{"pull_request", "workflow_run"} {
		raw := `{"action":"requested","pull_request":{"merged_at":"` + timestamp + `","updated_at":"` + timestamp + `"},"workflow_run":{"path":"ci.yaml","run_started_at":"` + timestamp + `","updated_at":"` + timestamp + `"}}`
		body, err := DecodeGithubEvent(event, []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		payload := GithubEnvelope(GithubEnvelopeInput{Event: event, Body: body}).Payload
		if !strings.Contains(payload, timestamp) {
			t.Fatalf("%s lost exact timestamp text: %s", event, payload)
		}
	}
}
