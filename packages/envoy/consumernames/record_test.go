package consumernames

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestDecodeRecordTakesOnlyTheRecordOfTheKeyItRead(t *testing.T) {
	const key = "ses_reader"
	reserved := `"reserved_at":"2026-11-21T12:00:00Z"`
	for _, value := range []string{
		`{"key":"ses_reader"}`,
		`{"key":"ses_reader","current":"session~A","start":5,"last_floor":{"floor":4,"name":"session~A","stream_id":"stream"},"retired":["session~B"]}`,
		`{"key":"ses_reader","current":"s-ses_reader"}`,
		`{"key":"ses_reader","current":"session~A","op":{"kind":"replace","owner":"o","candidate":"session~C","old":"session~A",` + reserved + `}}`,
		`{"key":"ses_reader","op":{"kind":"create","candidate":"session~C","native":"new",` + reserved + `}}`,
		`{"key":"ses_reader","current":"session~A","op":{"kind":"delete","old":"session~A","floor_recorded":true,` + reserved + `}}`,
		`{"key":"ses_reader","restore":{"target":"s-ses_reader","start":3,"phase":"planned"}}`,
		` {"key":"ses_reader"} ` + "\n",
	} {
		t.Run("takes "+value, func(t *testing.T) {
			record, err := DecodeRecord(key, []byte(value))
			if err != nil || record.Key != key {
				t.Fatalf("DecodeRecord(%q) = %+v, %v; want the record of %s", value, record, err, key)
			}
		})
	}
	for name, value := range map[string]string{
		"a STREAM.INFO answer":       `{"type":"io.nats.jetstream.api.v1.stream_info_response","total":0,"config":{"name":"KV_envoy_session_consumers"},"state":{"messages":1}}`,
		"a lease of another bucket":  `{"holder":"listener-a","renewed_at":"2026-11-21T12:00:00Z"}`,
		"another key's record":       `{"key":"ses_other","current":"session~A","start":5}`,
		"a record carrying no key":   `{"current":"session~A","start":5}`,
		"an empty key":               `{"key":"","current":"session~A"}`,
		"a field no record has":      `{"key":"ses_reader","currnet":"session~A"}`,
		"an op field no op has":      `{"key":"ses_reader","op":{"kind":"create","candidate":"session~C","extra":1,` + reserved + `}}`,
		"data after the record":      `{"key":"ses_reader"} {"key":"ses_reader"}`,
		"bytes after the record":     `{"key":"ses_reader"}x`,
		"a field of the wrong type":  `{"key":"ses_reader","start":"5"}`,
		"an unknown op kind":         `{"key":"ses_reader","op":{"kind":"rename","candidate":"session~C",` + reserved + `}}`,
		"an op reserved at no time":  `{"key":"ses_reader","op":{"kind":"create","candidate":"session~C"}}`,
		"a create with no candidate": `{"key":"ses_reader","op":{"kind":"create",` + reserved + `}}`,
		"a replace with no old":      `{"key":"ses_reader","op":{"kind":"replace","candidate":"session~C",` + reserved + `}}`,
		"a delete with no old":       `{"key":"ses_reader","op":{"kind":"delete",` + reserved + `}}`,
		"an unknown native policy":   `{"key":"ses_reader","op":{"kind":"create","candidate":"session~C","native":"last",` + reserved + `}}`,
		"a current no consumer has":  `{"key":"ses_reader","current":"session A"}`,
		"a dotted current":           `{"key":"ses_reader","current":"session.A"}`,
		"an empty retired name":      `{"key":"ses_reader","retired":[""]}`,
		"a last floor of no name":    `{"key":"ses_reader","last_floor":{"floor":4,"stream_id":"stream"}}`,
		"a restore of no target":     `{"key":"ses_reader","restore":{"start":3,"phase":"planned"}}`,
		"a restore of no phase":      `{"key":"ses_reader","restore":{"target":"s-ses_reader","start":3}}`,
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			if _, err := DecodeRecord(key, []byte(value)); !errors.Is(err, ErrMalformedRecord) {
				t.Fatalf("DecodeRecord(%q) = %v, want ErrMalformedRecord", value, err)
			}
		})
	}
	for name, value := range map[string]string{"null": "null", "an array": "[]", "a string": `"x"`, "nothing": "", "a number": "5"} {
		t.Run("refuses "+name, func(t *testing.T) {
			if _, err := DecodeRecord(key, []byte(value)); !errors.Is(err, ErrMalformedRecord) {
				t.Fatalf("DecodeRecord(%q) = %v, want ErrMalformedRecord", value, err)
			}
		})
	}
	t.Run("control: today's decode takes a STREAM.INFO answer and another key's record", func(t *testing.T) {
		for _, value := range []string{
			`{"type":"io.nats.jetstream.api.v1.stream_info_response","total":0,"config":{"name":"KV_envoy_session_consumers"}}`,
			`{"key":"ses_other","current":"session~A","start":5}`,
		} {
			var record Record
			if err := json.Unmarshal([]byte(value), &record); err != nil {
				t.Fatalf("json.Unmarshal(%q) = %v, want today's lenient decode to take it", value, err)
			}
		}
	})
}

func TestDecodeSentinelTakesOnlyTheSentinelOfItsKey(t *testing.T) {
	for value, family := range map[string]string{
		`{"key":"envoy.bucket","family":"session"}`:                                                                                                     SessionFamily,
		`{"key":"envoy.bucket","family":"session","cutover":"done","boundary":1,"stream_id":"stream"}`:                                                  SessionFamily,
		`{"key":"envoy.bucket","family":"dispatch","cutover":"rolled_back","replay_from":7,"orphans":["session~A"],"backup_sha256":"none","hold":"h1"}`: DispatchFamily,
		`{"key":"envoy.bucket","family":"daemon/legion-go"}`:                                                                                            daemonFamily(t, "legion-go"),
	} {
		t.Run("takes "+value, func(t *testing.T) {
			state, err := DecodeSentinel(SentinelKey, family, []byte(value))
			if err != nil || state.Key != SentinelKey || state.Family != family {
				t.Fatalf("DecodeSentinel(%q) = %+v, %v; want the sentinel of the family %s", value, state, err, family)
			}
		})
	}
	for name, value := range map[string]string{
		"a STREAM.INFO answer":          `{"type":"io.nats.jetstream.api.v1.stream_info_response","total":0,"config":{"name":"KV_envoy_session_consumers"}}`,
		"a sentinel carrying no key":    `{"family":"session","cutover":"done","boundary":1}`,
		"a sentinel naming no family":   `{"key":"envoy.bucket","cutover":"done","boundary":1}`,
		"an empty family":               `{"key":"envoy.bucket","family":"","cutover":"done"}`,
		"a family of no form":           `{"key":"envoy.bucket","family":"sessions","cutover":"done"}`,
		"a daemon family of no project": `{"key":"envoy.bucket","family":"daemon/","cutover":"done"}`,
		"a daemon project with a slash": `{"key":"envoy.bucket","family":"daemon/a/b","cutover":"done"}`,
		"a record of a session":         `{"key":"ses_a","current":"session~A"}`,
		"another store's sentinel":      `{"key":"envoy.sentinel","family":"session","cutover":"done"}`,
		"another family's sentinel":     `{"key":"envoy.bucket","family":"dispatch","cutover":"done"}`,
		"a daemon's sentinel":           `{"key":"envoy.bucket","family":"daemon/legion-go","cutover":"done"}`,
		"an unknown cutover marker":     `{"key":"envoy.bucket","family":"session","cutover":"started"}`,
		"an orphan no consumer has":     `{"key":"envoy.bucket","family":"session","orphans":["session A"]}`,
		"data after the sentinel":       `{"key":"envoy.bucket","family":"session"}{}`,
		"null":                          `null`,
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			if _, err := DecodeSentinel(SentinelKey, SessionFamily, []byte(value)); !errors.Is(err, ErrMalformedSentinel) || errors.Is(err, ErrNoSentinel) {
				t.Fatalf("DecodeSentinel(%q) = %v, want ErrMalformedSentinel", value, err)
			}
		})
	}
	t.Run("control: today's decode takes a STREAM.INFO answer for a sentinel with no marker", func(t *testing.T) {
		var state StoreState
		if err := json.Unmarshal([]byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","total":0}`), &state); err != nil || state.Cutover != "" {
			t.Fatalf("json.Unmarshal = %+v, %v; want a sentinel with no marker, taken", state, err)
		}
	})
	t.Run("control: today's decode takes a sentinel that names no family", func(t *testing.T) {
		var state StoreState
		if err := json.Unmarshal([]byte(`{"key":"envoy.bucket","cutover":"done","boundary":1}`), &state); err != nil || state.Family != "" || state.Cutover != CutoverDone {
			t.Fatalf("json.Unmarshal = %+v, %v; want a done sentinel with no family, taken", state, err)
		}
	})
}

func TestASentinelsFamilyRoundTrips(t *testing.T) {
	ctx := context.Background()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	if _, err := CreateSessionBucket(ctx, conn, connRequester{conn}, 1, StoreState{Family: DispatchFamily, Cutover: CutoverDone}); err == nil || !strings.Contains(err.Error(), SessionFamily) {
		t.Fatalf("CreateSessionBucket with the family %s = %v, want a refusal naming %s", DispatchFamily, err, SessionFamily)
	}
	kv, err := CreateSessionBucket(ctx, conn, connRequester{conn}, 1, StoreState{Cutover: CutoverDone, Boundary: 1})
	if err != nil {
		t.Fatal(err)
	}
	if state, err := kv.State(ctx); err != nil || state.Family != SessionFamily {
		t.Fatalf("the session bucket's sentinel read back as %+v, %v; want the family %s", state, err, SessionFamily)
	}
}

func TestAStoreIsMadeOnlyForAFamilyItCanKeep(t *testing.T) {
	for _, family := range []string{"daemon", "daemon/", "daemon/p/b", "daemon/p q", "", "sessions", "dispatch/x"} {
		if err := CheckStoreFamily(family); !errors.Is(err, ErrInvalidFamily) || !strings.Contains(err.Error(), fmt.Sprintf("%q", family)) {
			t.Fatalf("CheckStoreFamily(%q) = %v; want ErrInvalidFamily naming it", family, err)
		}
	}
	for _, project := range []string{"", "p/b", "p q"} {
		if family, err := DaemonFamily(project); !errors.Is(err, ErrInvalidFamily) || !strings.Contains(err.Error(), fmt.Sprintf("%q", "daemon/"+project)) || family != "" {
			t.Fatalf("DaemonFamily(%q) = %q, %v; want ErrInvalidFamily naming daemon/%s", project, family, err, project)
		}
	}
	for _, family := range []string{SessionFamily, DispatchFamily, "daemon/p", "daemon/legion-go_a.b"} {
		if err := CheckStoreFamily(family); err != nil {
			t.Fatalf("control: CheckStoreFamily(%q) = %v; want it kept", family, err)
		}
	}
	if family, err := DaemonFamily("legion-go"); err != nil || family != "daemon/legion-go" {
		t.Fatalf("control: DaemonFamily(legion-go) = %q, %v; want daemon/legion-go", family, err)
	}
}

func daemonFamily(t testing.TB, project string) string {
	t.Helper()
	family, err := DaemonFamily(project)
	if err != nil {
		t.Fatal(err)
	}
	return family
}
