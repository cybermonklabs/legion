package main

import (
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestATryRecordIsWrittenWholeAndReadBackFromItsPlace(t *testing.T) {
	out := t.TempDir()
	want := tryRecord{Task: "change-01", Kind: "change", Try: 2, Pass: true, Line: "do", Missing: []string{"x"}}
	if err := writeJSON(out, tryName(want.Task, want.Try), want); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "tries", "change-01", ".2.json.123"), []byte("half a write"), 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := readRecords(out)
	if err != nil {
		t.Fatal(err)
	}
	got, found := held.lookup("change-01", 2)
	if !found || got.Line != "do" || !got.Pass || len(got.Missing) != 1 {
		t.Fatalf("read back %+v (found %v), want the record written", got, found)
	}
	if err := writeJSON(out, filepath.Join("tries", "change-01", "3.json"), want); err != nil {
		t.Fatal(err)
	}
	if _, err := readRecords(out); err == nil || !strings.Contains(err.Error(), "belongs at") {
		t.Fatalf("a record of try 2 in the file of try 3 read as %v, want it refused", err)
	}
}

func TestAnEmptyRecordsDirectoryHoldsNoTry(t *testing.T) {
	held, err := readRecords(filepath.Join(t.TempDir(), "never-made"))
	if err != nil || len(held) != 0 {
		t.Fatalf("readRecords of a new directory = %v, %v; want nothing and no error", held, err)
	}
}

func TestAResumedRunRedoesOnlyTheTriesWithNoResult(t *testing.T) {
	held := records{"t": {
		1: {Task: "t", Try: 1, Pass: true},
		2: {Task: "t", Try: 2, Error: "the server did not start"},
		3: {Task: "t", Try: 3, Unjudged: "the judge answered 429"},
		4: {Task: "t", Try: 4, NotOnBuild: "this build files no new issue"},
		5: {Task: "t", Try: 5, Pass: false, Missing: []string{"DEMO-3 status"}},
		7: {Task: "t", Try: 7, CannotCheck: "could not check the writes against the plan rows"},
	}}
	for try, want := range map[int]tryWork{1: tryKept, 2: tryRun, 3: tryJudge, 4: tryRun, 5: tryKept, 6: tryRun, 7: tryRun} {
		if got := held.work("t", try); got != want {
			t.Errorf("try %d: work %d, want %d", try, got, want)
		}
	}
}

func TestEachSessionOfARunIsKept(t *testing.T) {
	out := t.TempDir()
	at := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	for i, highest := range []int{300_000, 480_000} {
		if err := appendSession(out, session{Started: at.Add(time.Duration(i) * time.Hour), HighestMinute: highest, Calls: 10}); err != nil {
			t.Fatal(err)
		}
	}
	sessions, err := readSessions(out)
	if err != nil || len(sessions) != 2 || sessions[1].HighestMinute != 480_000 {
		t.Fatalf("readSessions = %+v, %v; want both sessions in order", sessions, err)
	}
}

func TestTheLogsOfTheServerCodeTheRunnerCallsGoToItsLogFile(t *testing.T) {
	out, before, output, flags := t.TempDir(), slog.Default(), log.Writer(), log.Flags()
	logs, err := logTo(out)
	if err != nil {
		t.Fatal(err)
	}
	slog.Info("dispatch: committed a searchable write", "kind", "issue")
	log.Print("dispatch: a line of the log package")
	if err := logs.Close(); err != nil {
		t.Fatal(err)
	}
	if slog.Default() != before || log.Writer() != output || log.Flags() != flags {
		t.Error("the logs still go to the closed log file")
	}
	data, err := os.ReadFile(filepath.Join(out, "runner.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"committed a searchable write", "a line of the log package"} {
		if !strings.Contains(string(data), line) {
			t.Errorf("runner.log lacks %q: %s", line, data)
		}
	}
}
