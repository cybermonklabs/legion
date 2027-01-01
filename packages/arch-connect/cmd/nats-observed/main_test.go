package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const natsTestRows = `{"generator": {"name": "fixture"}, "rows": [
 {"kind": "nats", "name": "ENVOY_CI_COPIES", "from": [{"file": "packages/envoy/internal/bus/ci_stream.go", "line": 20}],
  "to": {"open": "x"}, "join": {"detail": "(github.com/nats-io/nats.go.JetStreamManager).AddStream; compiled filters cover packages/envoy/internal/bus/ci_stream.go:20:3"},
  "via": [{"medium": "jetstream", "store": "ENVOY_CI_COPIES", "name": "envoy.ci.copies.>", "role": "create"}]},
 {"kind": "nats", "name": "$JS.API.STREAM.INFO.ENVOY_CI_COPIES", "from": [{"file": "packages/envoy/internal/bus/ci_stream.go", "line": 38}],
  "to": {"thing": "nats|stream:ENVOY_CI_COPIES"}, "join": {"detail": "(*github.com/nats-io/nats.go.Conn).RequestWithContext; the JetStream server answers it for stream ENVOY_CI_COPIES"},
  "via": [{"medium": "nats", "name": "$JS.API.STREAM.INFO.ENVOY_CI_COPIES", "role": "request"}]},
 {"kind": "nats", "name": "$JS.EVENT.ADVISORY.STREAM.CREATED.ENVOY_CI_COPIES", "from": [{"file": "packages/envoy/cmd/listener/ci_copy_epoch.go", "line": 52}],
  "to": {"thing": "nats|stream:ENVOY_CI_COPIES"}, "join": {"detail": "(*github.com/nats-io/nats.go.Conn).Subscribe subscription"},
  "via": [{"medium": "nats", "name": "$JS.EVENT.ADVISORY.STREAM.CREATED.ENVOY_CI_COPIES", "role": "subscribe"}]},
 {"kind": "nats", "name": "fixture.wake", "from": [{"file": "packages/envoy/cmd/listener/wake.go", "line": 310}],
  "to": {"open": "x"}, "join": {"detail": "(*github.com/nats-io/nats.go.Conn).Publish"},
  "via": [{"medium": "nats", "name": "fixture.wake", "role": "publish"}]}
]}`

const natsTestListener = `{"cid": 7, "name": "envoy-listener fixture", "cmd": "/bin/listener"}`

func natsTestRun(t *testing.T, records ...string) map[string]any {
	t.Helper()
	dir := t.TempDir()
	rows := filepath.Join(dir, "rows.json")
	if err := os.WriteFile(rows, []byte(natsTestRows), 0o600); err != nil {
		t.Fatal(err)
	}
	var specs []string
	for i, rec := range records {
		path := filepath.Join(dir, "record"+string(rune('a'+i))+".json")
		if err := os.WriteFile(path, []byte(rec), 0o600); err != nil {
			t.Fatal(err)
		}
		specs = append(specs, path+"=record"+string(rune('a'+i))+".json")
	}
	out := filepath.Join(dir, "observed.json")
	if err := natsRun(rows, "rows.json", out, specs); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func natsTestConfirmed(doc map[string]any) map[string][]string {
	got := map[string][]string{}
	confirmed, _ := doc["confirmed"].([]any)
	for _, c := range confirmed {
		m := c.(map[string]any)
		for _, ev := range m["evidence"].([]any) {
			got[m["name"].(string)] = append(got[m["name"].(string)], ev.(map[string]any)["pointer"].(string))
		}
	}
	return got
}

// A stream definition's join detail goes on after its API with text that holds dots (a
// file:line end of the filters it covers); the method is the API's, so a consumer being made on
// the stream does not confirm the definition.
func TestNATSObservedStreamDefinitionReadsTheAPIBeforeTheDetail(t *testing.T) {
	rows, _, err := natsRows([]byte(natsTestRows))
	if err != nil {
		t.Fatal(err)
	}
	if !rows[0].streamDef || rows[1].streamDef {
		t.Fatalf("streamDef: AddStream row %v, request row %v; want true, false", rows[0].streamDef, rows[1].streamDef)
	}
	doc := natsTestRun(t, `{"connections": [`+natsTestListener+`], "events": [
 {"connection": 7, "act": "consumer-create", "stream": "ENVOY_CI_COPIES", "filter": "envoy.ci.copies.>", "first": "t0"}]}`)
	if got := natsTestConfirmed(doc); len(got) != 0 {
		t.Fatalf("a consumer being made confirmed %v", got)
	}
}

// observed-cut-v1.json holds its runs under nats_runs, each with its own connections; an event's
// pointer names its run.
func TestNATSObservedReadsEachRunOfACutRecord(t *testing.T) {
	doc := natsTestRun(t, `{"what": "cut", "nats_runs": [
 {"run": 1, "connections": [{"cid": 3, "name": "nats-cli", "cmd": "/bin/nats"}], "events": [
  {"connection": 3, "act": "publish", "subject": "fixture.wake", "first": "t1"}]},
 {"run": 2, "connections": [`+natsTestListener+`], "events": [
  {"connection": 7, "act": "subscribe", "subject": "_INBOX.x.*", "first": "t2"},
  {"connection": 7, "act": "publish", "subject": "fixture.wake", "first": "t3"}]}]}`)
	got := natsTestConfirmed(doc)["fixture.wake"]
	if len(got) != 1 || got[0] != "/nats_runs/1/events/1" {
		t.Fatalf("fixture.wake evidence %v, want [/nats_runs/1/events/1]", got)
	}
}

// A JetStream API call and a stream advisory subscription confirm the rows that name their
// subjects; the same acts on subjects no row names are library protocol, counted as skipped and
// never as seen without a row.
func TestNATSObservedProtocolEventsConfirmTheRowsThatNameThem(t *testing.T) {
	doc := natsTestRun(t, `{"connections": [`+natsTestListener+`], "events": [
 {"connection": 7, "act": "js-api", "subject": "$JS.API.STREAM.INFO.ENVOY_CI_COPIES", "first": "t0"},
 {"connection": 7, "act": "subscribe", "subject": "$JS.EVENT.ADVISORY.STREAM.CREATED.ENVOY_CI_COPIES", "first": "t1"},
 {"connection": 7, "act": "js-api", "subject": "$JS.API.STREAM.INFO.KV_fixture", "first": "t2"},
 {"connection": 7, "act": "consume-pull", "subject": "$JS.API.CONSUMER.MSG.NEXT.FIXTURE.d", "first": "t3"}]}`)
	got := natsTestConfirmed(doc)
	if len(got["$JS.API.STREAM.INFO.ENVOY_CI_COPIES"]) != 1 || len(got["$JS.EVENT.ADVISORY.STREAM.CREATED.ENVOY_CI_COPIES"]) != 1 {
		t.Fatalf("confirmed %v, want the API request and the advisory subscription", got)
	}
	if gaps, _ := doc["seen_without_row"].([]any); len(gaps) != 0 {
		t.Fatalf("seen without row %v, want none", gaps)
	}
	var protocol int
	for why, n := range doc["skipped"].(map[string]any) {
		if strings.Contains(why, "no row names") {
			protocol += int(n.(float64))
		}
	}
	if protocol != 2 {
		t.Fatalf("skipped %v, want the 2 unnamed protocol events", doc["skipped"])
	}
}
