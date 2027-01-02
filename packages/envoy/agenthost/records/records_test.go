package records

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agenthost/abi"
)

func record(session, id string) abi.Record {
	return abi.Record{Format: Format, Required: true, SessionID: session, JournalID: "journal-1", ID: id, RecordedAt: 1_700_000_000_000, Kind: "delivered", Payload: json.RawMessage(`{"event_id":"` + id + `"}`)}
}

func openStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(t.TempDir(), "session-a")
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestAppendedRecordsLoadInOrderAfterAFlush(t *testing.T) {
	store := openStore(t)
	for _, id := range []string{"one", "two", "three"} {
		if err := store.Append(t.Context(), record("session-a", id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.FlushState(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(t.Context())
	if err != nil || len(got) != 3 || got[0].ID != "one" || got[2].ID != "three" || string(got[1].Payload) != `{"event_id":"two"}` {
		t.Fatalf("Load = %+v, %v", got, err)
	}
	info, err := os.Stat(store.Path())
	if err != nil || info.Mode().Perm() != 0o600 || filepath.Base(store.Path()) != "envoy-host-records-session-a.ndjson" {
		t.Fatalf("records file %s: %v, %v", store.Path(), info, err)
	}
	reopened, _ := Open(filepath.Dir(store.Path()), "session-a")
	if again, err := reopened.Load(t.Context()); err != nil || len(again) != 3 {
		t.Fatalf("a second store of the session loads %d records, %v", len(again), err)
	}
}

func TestAMissingFileIsAbsentAndAnUnreadableOneIsUnavailable(t *testing.T) {
	store := openStore(t)
	if got, err := store.Load(t.Context()); !errors.Is(err, ErrAbsent) || got != nil {
		t.Fatalf("missing file: %v, %v; want ErrAbsent", got, err)
	}
	if err := os.Mkdir(store.Path(), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := store.Load(t.Context())
	var unavailable *UnavailableError
	if !errors.As(err, &unavailable) || errors.Is(err, ErrAbsent) || unavailable.Damaged {
		t.Fatalf("a directory in place of the file: %v; want unavailable, not damaged", err)
	}
	if err := store.Append(t.Context(), record("session-a", "x")); err == nil {
		t.Fatal("Append wrote through a directory")
	}
}

func TestAFileWithNoRecordYetIsFoundEmpty(t *testing.T) {
	store := openStore(t)
	if err := os.WriteFile(store.Path(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Load(t.Context()); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty file: %v, %v; want found with no records", got, err)
	}
}

func TestADamagedLineMakesTheRecordsUnavailable(t *testing.T) {
	for name, line := range map[string]string{
		"not json":      "{\"format\":1,",
		"other session": mustLine(t, record("session-b", "x")),
		"unknown field": `{"format":1,"required":true,"sessionId":"session-a","journalId":"j","id":"x","recordedAt":1,"kind":"k","payload":{},"extra":1}`,
		"no kind":       `{"format":1,"required":true,"sessionId":"session-a","journalId":"j","id":"x","recordedAt":1,"kind":"","payload":{}}`,
		"other format":  `{"format":2,"required":true,"sessionId":"session-a","journalId":"j","id":"x","recordedAt":1,"kind":"k","payload":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			store := openStore(t)
			if err := os.WriteFile(store.Path(), []byte(mustLine(t, record("session-a", "good"))+line+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := store.Load(t.Context())
			var unavailable *UnavailableError
			if !errors.As(err, &unavailable) || !unavailable.Damaged {
				t.Fatalf("Load = %v; want damaged records", err)
			}
		})
	}
}

func TestAnUnfinishedLastLineIsLeftOut(t *testing.T) {
	store := openStore(t)
	whole := mustLine(t, record("session-a", "whole"))
	if err := os.WriteFile(store.Path(), []byte(whole+`{"format":1,"sessionId":"sess`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(t.Context())
	if err != nil || len(got) != 1 || got[0].ID != "whole" {
		t.Fatalf("Load = %+v, %v; want the whole record alone", got, err)
	}
}

func TestAppendRefusesARecordOfAnotherSession(t *testing.T) {
	store := openStore(t)
	if err := store.Append(t.Context(), record("session-b", "x")); err == nil {
		t.Fatal("Append took a record of another session")
	}
	bad := record("session-a", "x")
	bad.Payload = json.RawMessage(`{`)
	if err := store.Append(t.Context(), bad); err == nil {
		t.Fatal("Append took a payload that is not JSON")
	}
	if _, err := store.Load(t.Context()); !errors.Is(err, ErrAbsent) {
		t.Fatalf("a refused record made a file: %v", err)
	}
}

func TestTwoStoresOfOneSessionAppendWholeLines(t *testing.T) {
	dir := t.TempDir()
	var group sync.WaitGroup
	for writer := range 4 {
		group.Go(func() {
			store, _ := Open(dir, "session-a")
			for n := range 50 {
				if err := store.Append(t.Context(), record("session-a", fmt.Sprintf("w%d-%d", writer, n))); err != nil {
					t.Error(err)
				}
			}
		})
	}
	group.Wait()
	store, _ := Open(dir, "session-a")
	got, err := store.Load(t.Context())
	if err != nil || len(got) != 200 {
		t.Fatalf("Load = %d records, %v; want 200", len(got), err)
	}
}

func TestCompactKeepsTheChosenRecordsInOrder(t *testing.T) {
	store := openStore(t)
	for _, id := range []string{"a", "b", "c", "d"} {
		if err := store.Append(t.Context(), record("session-a", id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Compact(t.Context(), func(rec abi.Record) bool { return rec.ID != "b" && rec.ID != "d" }); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(t.Context())
	if err != nil || len(got) != 2 || got[0].ID != "a" || got[1].ID != "c" {
		t.Fatalf("after Compact: %+v, %v", got, err)
	}
	if _, err := os.Stat(store.Path() + ".new"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Compact left its new file: %v", err)
	}
}

func TestOpenRefusesASessionIDThatIsNotOneFileName(t *testing.T) {
	for _, session := range []string{"", ".", "..", "a/b", "a b"} {
		if _, err := Open(t.TempDir(), session); err == nil {
			t.Errorf("Open(%q) named a file", session)
		}
	}
}

func mustLine(t *testing.T, rec abi.Record) string {
	t.Helper()
	line, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(line) + "\n"
}
