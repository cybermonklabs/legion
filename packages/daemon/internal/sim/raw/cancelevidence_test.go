package raw

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// capturedCancelLog is a capture's extract of an actor job's log (CAPTURED.md, "Cancellation
// evidence"): the lines the capture kept of the job's whole log, each at its own line of that log,
// how many lines the log held and the sha256 of the whole log, which the extract does not hold.
type capturedCancelLog struct {
	JobID      int64  `json:"source_job_id"`
	CapturedAt string `json:"captured_at"`
	Original   string `json:"original_sha256"`
	LineCount  int    `json:"original_line_count"`
	Lines      []struct {
		Number int    `json:"line_number"`
		Text   string `json:"text"`
	} `json:"lines"`
}

func parseCapturedCancelLog(data []byte) (capturedCancelLog, error) {
	var extract capturedCancelLog
	if err := decodeStrict(data, &extract); err != nil {
		return capturedCancelLog{}, err
	}
	if len(extract.Lines) == 0 || extract.LineCount < extract.Lines[len(extract.Lines)-1].Number {
		return capturedCancelLog{}, fmt.Errorf("the extract of job %d holds no line, or one past its log's end", extract.JobID)
	}
	return extract, nil
}

// cancelLogAround is a log GitHub could serve of the job a captured extract is of: the extract's
// lines at their own lines, and at every other line of the log the next line of before (above the
// first captured line) or of after (below it), stamped as the runner stamps a line, the log opened
// by the byte-order mark GitHub opens one with. Each line of before and after is one that must not
// be kept.
func cancelLogAround(extract capturedCancelLog, before, after []string) string {
	captured := map[int]string{}
	for _, line := range extract.Lines {
		captured[line.Number] = line.Text
	}
	var log strings.Builder
	log.WriteString("\ufeff")
	for n := 1; n <= extract.LineCount; n++ {
		text, held := captured[n]
		if !held {
			fill := after
			if n < extract.Lines[0].Number {
				fill = before
			}
			text = fmt.Sprintf("2026-12-06T22:16:00.%07dZ %s", n, fill[n%len(fill)])
		}
		log.WriteString(text)
		log.WriteByte('\n')
	}
	return log.String()
}

// readCapturedCancelLog is the reading of a captured extract as the collector keeps it: the log
// built around it with unrelated lines, filtered, each kept line as its number, kind (an inferred
// call marked so), run and status.
func readCapturedCancelLog(data []byte) (any, error) {
	extract, err := parseCapturedCancelLog(data)
	if err != nil {
		return nil, err
	}
	body := cancelLogAround(extract, []string{"unrelated job output"}, []string{"unrelated job output"})
	log, err := FilterCancelLog(Job{ID: extract.JobID, RunID: 1, Attempt: 1}, StartedAct, time.Unix(0, 0), strings.NewReader(body))
	shape := capacityShape{FirstID: log.JobID, Count: len(log.Lines)}
	for _, line := range log.Lines {
		kind := line.Kind
		if line.Inferred {
			kind += "(inferred)"
		}
		shape.Samples = append(shape.Samples, fmt.Sprintf("%d:%s:%d:%d", line.Number, kind, line.Run, line.Status))
	}
	return shape, err
}

// readCapturedAnnotations is the reading of a captured annotations listing as the collector keeps
// it: each kept annotation's kind and group or actor, then the digest of the pages.
func readCapturedAnnotations(data []byte) (any, error) {
	var pages []json.RawMessage
	count, err := capturedPages(data, func(page []byte) error { pages = append(pages, page); return nil })
	if err != nil {
		return nil, err
	}
	d, err := FilterCancelAnnotations(Job{ID: 1, RunID: 1, Attempt: 1}, 1, time.Unix(0, 0), pages)
	shape := capacityShape{Pages: count, Count: len(d.Annotations)}
	for _, a := range d.Annotations {
		shape.Samples = append(shape.Samples, a.Kind+":"+a.Group+a.Actor)
	}
	shape.Samples = append(shape.Samples, d.Digest)
	return shape, err
}

func TestTheCancellationEvidenceOfAnActorJobIsKept(t *testing.T) {
	readAt := time.Date(2026, 12, 7, 2, 38, 55, 0, time.UTC)
	started, removal := StartedAct, RemovalAct
	// Above an act's first decision: gh's answer to another read of the job, and a line of a
	// call's shape the act never wrote, since it had decided nothing yet.
	before := []string{
		"unrelated private job output",
		"gh: Not Found (HTTP 404)",
		"cancel 47707008048",
	}
	// Below it: another program's lines — a dry run's, merge-group-cancels.sh's decision to cancel
	// nothing, the report's — and a refusal's shape holding a token.
	after := []string{
		"unrelated private job output",
		"would cancel 47707008048",
		"no group of pull request 7500 created before this run (2026-12-06T22:15:38Z) is still going",
		"cancels 1",
		"##[error]UNKNOWN: read refused: the list of ci.yaml merge-group runs, at every attempt gh-read.sh made",
		"gh: Bad credentials ghs_0123456789abcdefABCDEF0123456789 (HTTP 401)",
	}
	// Each row hand-worked from its captured extract and CAPTURED.md. A dequeued act's extract
	// holds the act's own lines that are no evidence too: the runner's echo of its script's decision,
	// call and warning lines, its line naming the removal, and its decision to cancel nothing.
	rows := []struct {
		file string
		job  Job
		act  CancelAct
		want []CancelLine
	}{
		{"cancel-log-146269995458.json", Job{ID: 146269995458, RunID: 47708988246, Attempt: 1}, started, []CancelLine{
			{Number: 280, Kind: CancelDecision, Run: 47707008048},
			{Number: 280, Kind: CancelCall, Run: 47707008048, Inferred: true},
		}},
		{"cancel-log-146326592723.json", Job{ID: 146326592723, RunID: 47726720661, Attempt: 1}, removal, []CancelLine{
			{Number: 262, Kind: CancelDecision, Run: 47725733999},
			{Number: 263, Kind: CancelCall, Run: 47725733999},
			{Number: 264, Kind: CancelAccepted, Run: 47725733999},
		}},
		{"cancel-log-146274141799.json", Job{ID: 146274141799, RunID: 47710288684, Attempt: 1}, removal, []CancelLine{
			{Number: 262, Kind: CancelDecision, Run: 47708988246},
			{Number: 263, Kind: CancelCall, Run: 47708988246},
			{Number: 264, Kind: CancelAccepted, Run: 47708988246},
		}},
		{"cancel-log-146269988295.json", Job{ID: 146269988295, RunID: 47708986669, Attempt: 1}, removal, []CancelLine{
			{Number: 262, Kind: CancelDecision, Run: 47707008048},
			{Number: 263, Kind: CancelCall, Run: 47707008048},
			{Number: 264, Kind: CancelRefused, Status: 409},
			{Number: 265, Kind: CancelRefused, Run: 47707008048, Status: 409},
		}},
		// The scored week's dequeued act that force-cancelled run 45891304040: its decision, and
		// the call the decision implies, which wrote no line and no warning.
		{"cancel-log-140166518622.json", Job{ID: 140166518622, RunID: 45894967902, Attempt: 1}, DequeuedAct, []CancelLine{
			{Number: 232, Kind: CancelDecision, Run: 45891304040},
			{Number: 232, Kind: CancelCall, Run: 45891304040, Inferred: true},
		}},
		// The scored week's dequeued act that found no run of the removed group still going and
		// cancelled nothing.
		{"cancel-log-141150277357.json", Job{ID: 141150277357, RunID: 46200144701, Attempt: 1}, DequeuedAct, []CancelLine{}},
	}
	var startedLog, removalLog, dequeuedLog CancelLog
	for _, row := range rows {
		t.Run(row.file, func(t *testing.T) {
			extract, err := parseCapturedCancelLog(capturedFile(t, "github/"+row.file))
			if err != nil {
				t.Fatal(err)
			}
			if extract.JobID != row.job.ID {
				t.Fatalf("the extract is of job %d, want job %d", extract.JobID, row.job.ID)
			}
			texts := map[int]string{}
			for _, line := range extract.Lines {
				texts[line.Number] = line.Text
			}
			want := make([]CancelLine, len(row.want))
			for i, line := range row.want {
				text, held := texts[line.Number]
				if !held {
					t.Fatalf("the extract holds no line %d", line.Number)
				}
				line.Text = text
				want[i] = line
			}
			body := cancelLogAround(extract, before, after)
			read, err := FilterCancelLog(row.job, row.act, readAt, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(body))
			if !reflect.DeepEqual(read.Lines, want) || read.Digest != hex.EncodeToString(sum[:]) || read.JobID != row.job.ID ||
				read.RunID != row.job.RunID || read.Attempt != 1 || read.Act != row.act || !read.ReadAt.Equal(readAt) || read.Unavailable != "" {
				t.Fatalf("kept\n  %+v\nwant the lines\n  %+v\nand the digest %x", read, want, sum)
			}
			encoded, err := json.Marshal(read)
			if err != nil {
				t.Fatal(err)
			}
			for _, unkept := range []string{"private", "Not Found", "would cancel", "is still going", "cancels 1", "UNKNOWN", "ghs_", "HTTP 401",
				"left the queue", "nothing is cancelled", `\u001b`, "$id"} {
				if bytes.Contains(encoded, []byte(unkept)) {
					t.Errorf("the record keeps a line holding %q: %s", unkept, encoded)
				}
			}
			parsed, err := ParseCancelLog(encoded)
			if err != nil || !reflect.DeepEqual(parsed, read) {
				t.Fatalf("the record does not read back as it was kept: %+v, %v", parsed, err)
			}
			switch {
			case row.act == started:
				startedLog = read
			case row.job.ID == 146326592723:
				removalLog = read
			case row.act == DequeuedAct && len(read.Lines) > 0:
				dequeuedLog = read
			}
		})
	}

	// The scripts' refusals the captures hold no line of: the started act's warning of a call
	// that failed (cancel-started-act.sh's started_act), gh's line of it, and the removal act's
	// error of a refusal other than a 409 (its removal_act).
	t.Run("the refusals of the scripts' source", func(t *testing.T) {
		lines := []string{
			"2026-12-06T22:16:18.4370725Z run 47707008048 (gh-readonly-queue/main/pr-7500-62f3270d435aaf884d5e8d33e8d5586d8f86fdf9) is a group of pull request 7500 created at 2026-12-06T21:56:55Z, before this run's 2026-12-06T22:15:38Z, and is in_progress, so it tests a tree that will not land: cancel it",
			"2026-12-06T22:16:18.9000000Z gh: Cannot cancel a workflow run that is completed. (HTTP 409)",
			"2026-12-06T22:16:18.9100000Z ##[warning]force-cancel of run 47707008048 failed; it may have completed already",
			"2026-12-06T22:16:19.0000000Z ##[error]force-cancel of run 47707008049 failed: gh: Resource not accessible by integration (HTTP 403)",
			"2026-12-06T22:16:19.1000000Z ##[error]force-cancel of run 47707008050 failed: error connecting to api.github.com",
		}
		read, err := FilterCancelLog(Job{ID: 1, RunID: 2, Attempt: 1}, started, readAt, strings.NewReader(strings.Join(lines, "\n")+"\n"))
		if err != nil {
			t.Fatal(err)
		}
		want := []CancelLine{
			{Number: 1, Kind: CancelDecision, Run: 47707008048, Text: lines[0]},
			{Number: 1, Kind: CancelCall, Run: 47707008048, Text: lines[0], Inferred: true},
			{Number: 2, Kind: CancelRefused, Status: 409, Text: lines[1]},
			{Number: 3, Kind: CancelRefused, Run: 47707008048, Text: lines[2]},
			{Number: 4, Kind: CancelRefused, Run: 47707008049, Status: 403, Text: lines[3]},
			{Number: 5, Kind: CancelRefused, Run: 47707008050, Text: lines[4]},
		}
		if !reflect.DeepEqual(read.Lines, want) {
			t.Fatalf("kept %+v\nwant %+v", read.Lines, want)
		}
		// The dequeued act's call refused, after its decision: the call the decision implies,
		// then gh's line of the refusal and the act's warning. Its reads' warnings, notices and
		// errors cancel nothing and are not kept.
		lines = []string{
			"2026-11-26T20:59:48.6980656Z run 45891304040 is the ci.yaml merge-group run of the group whose head is 2f8e8185b6584eb72988314e9c90e2c0a60e9947, and it has not completed: force-cancel it",
			"2026-11-26T20:59:49.0000000Z gh: Cannot cancel a workflow run that is completed. (HTTP 409)",
			"2026-11-26T20:59:49.0100000Z ##[warning]force-cancel of run 45891304040 failed; it may have completed already",
			"2026-11-26T20:59:49.0200000Z ##[warning]GitHub refused read 1 of 7 of pull request #4240's timeline, so that read says nothing about a removal",
			"2026-11-26T20:59:49.0300000Z ##[notice]no removal of pull request #4240 reached its timeline in the minute this run waited, so no run is named and none is cancelled; the group the queue builds next ends this one",
			"2026-11-26T20:59:49.0400000Z ##[warning]the removal names no beforeCommit, so there is no group head to look for and nothing is cancelled",
		}
		read, err = FilterCancelLog(Job{ID: 1, RunID: 2, Attempt: 1}, DequeuedAct, readAt, strings.NewReader(strings.Join(lines, "\n")+"\n"))
		if err != nil {
			t.Fatal(err)
		}
		want = []CancelLine{
			{Number: 1, Kind: CancelDecision, Run: 45891304040, Text: lines[0]},
			{Number: 1, Kind: CancelCall, Run: 45891304040, Text: lines[0], Inferred: true},
			{Number: 2, Kind: CancelRefused, Status: 409, Text: lines[1]},
			{Number: 3, Kind: CancelRefused, Run: 45891304040, Text: lines[2]},
		}
		if !reflect.DeepEqual(read.Lines, want) {
			t.Fatalf("kept %+v\nwant %+v", read.Lines, want)
		}
	})

	// A record keeps no line of another shape, nor a line as another kind, run or status than it
	// reads as, nor a line before a decision, nor an act of no actor job.
	if len(startedLog.Lines) != 2 || len(removalLog.Lines) != 3 || len(dequeuedLog.Lines) != 2 {
		t.Fatal("the started, removal or dequeued act's record was not kept")
	}
	token := "2026-12-06T22:16:20.0000000Z gh: Bad credentials ghs_0123456789abcdefABCDEF0123456789 (HTTP 401)"
	for name, tamper := range map[string]func(*CancelLog){
		"a token-shaped line": func(l *CancelLog) {
			l.Lines = append(l.Lines, CancelLine{Number: 281, Kind: CancelRefused, Status: 401, Text: token})
		},
		"an unrelated line": func(l *CancelLog) { l.Lines[0].Text = "2026-12-06T22:16:18.4370725Z unrelated private job output" },
		"another kind":      func(l *CancelLog) { l.Lines[0].Kind = CancelCall },
		"another run":       func(l *CancelLog) { l.Lines[0].Run = 47707008049 },
		"a call first": func(l *CancelLog) {
			l.Lines = []CancelLine{{Number: 1, Kind: CancelCall, Run: 47707008048, Text: "2026-12-06T22:16:18.0000000Z cancel 47707008048"}}
		},
		"lines out of order": func(l *CancelLog) { l.Lines = append(l.Lines, l.Lines[0]) },
		"another act":        func(l *CancelLog) { l.Act.Job = "ci-ok" },
		"no digest":          func(l *CancelLog) { l.Digest = "" },
		"an unavailable log with lines": func(l *CancelLog) {
			l.Unavailable, l.Digest = "http-404", ""
		},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			tampered := startedLog
			tampered.Lines = append([]CancelLine(nil), startedLog.Lines...)
			tamper(&tampered)
			encoded, err := json.Marshal(tampered)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseCancelLog(encoded); err == nil {
				t.Fatalf("accepted %s", encoded)
			}
		})
	}
	// An inferred call stands after each decision that implies one, as inferred, and nowhere else:
	// the removal act's decision implies none, since it writes its call's line itself.
	for _, row := range []struct {
		name  string
		base  CancelLog
		lines []CancelLine
	}{
		{"a dequeued decision without its inferred call", dequeuedLog, dequeuedLog.Lines[:1]},
		{"a started decision without its inferred call", startedLog, startedLog.Lines[:1]},
		{"an inferred call kept as observed", dequeuedLog, []CancelLine{dequeuedLog.Lines[0],
			{Number: 232, Kind: CancelCall, Run: 45891304040, Text: dequeuedLog.Lines[0].Text}}},
		{"an inferred call no decision implies", removalLog, append([]CancelLine{removalLog.Lines[0],
			{Number: 262, Kind: CancelCall, Run: 47725733999, Text: removalLog.Lines[0].Text, Inferred: true}}, removalLog.Lines[1:]...)},
	} {
		t.Run("refuses "+row.name, func(t *testing.T) {
			tampered := row.base
			tampered.Lines = row.lines
			encoded, err := json.Marshal(tampered)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseCancelLog(encoded); err == nil {
				t.Fatalf("accepted %s", encoded)
			}
		})
	}
	encoded, err := json.Marshal(startedLog)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseCancelLog(bytes.Replace(encoded, []byte(`"job_id":`), []byte(`"unknown":true,"job_id":`), 1)); err == nil {
		t.Fatal("accepted a cancellation log with an unknown field")
	}

	// The actor job is named by its run's workflow path and its own name, in the captured run and
	// every captured job of it: one job of each actor run, and that one ran. The dequeued act's
	// run is of the scored week, at a revision that held dequeued.yaml.
	for _, row := range []struct {
		run  string
		want string
	}{
		{"47708988246", "146269995458:started_act:.github/workflows/ci.yaml#cancel-started:true"},
		{"47726720661", "146326592723:removal_act:.github/workflows/merge-group-removed.yaml#cancel-removed-group:true"},
		{"47708986669", "146269988295:removal_act:.github/workflows/merge-group-removed.yaml#cancel-removed-group:true"},
		{"47710288684", "146274141799:removal_act:.github/workflows/merge-group-removed.yaml#cancel-removed-group:true"},
		{"45894967902", "140166518622:dequeued_act:.github/workflows/dequeued.yaml#cancel-dequeued:true"},
	} {
		run, err := ParseRun(capturedFile(t, "github/run-"+row.run+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var actors []string
		if _, err := capturedPages(capturedFile(t, "github/jobs-actor-"+row.run+".json"), func(page []byte) error {
			_, jobs, err := ParseJobs(page)
			for _, job := range jobs {
				if act, ok := CancelActOf(run, job); ok {
					actors = append(actors, fmt.Sprintf("%d:%s:%s#%s:%t", job.ID, act.Name, act.Workflow, act.Job, job.Ran()))
				}
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(actors) != 1 || actors[0] != row.want {
			t.Errorf("run %s's actor jobs are %v, want %s alone", row.run, actors, row.want)
		}
	}

	// A check run's annotations keep a concurrency group's cancel and a forced cancel's actor, and
	// the digest of the pages as GitHub served them: each captured listing is that answer's bytes,
	// so its digest is the original's of CAPTURED.md.
	for _, row := range []struct {
		file, digest string
		want         CancelAnnotation
	}{
		{"annotations-146327568936.json", "69b0ec185d51709fe261c5f3a57697e9a0057a22830cf34c4a5b01986de48cf6",
			CancelAnnotation{Kind: CancelConcurrency, Group: "ci-5781", Message: "Canceling since a higher priority waiting request for ci-5781 exists"}},
		{"annotations-146265029866.json", "bbbf9578d3137bdf04f5a689aa98c42c65ceb089a3ff706468c649c637073264",
			CancelAnnotation{Kind: CancelForced, Actor: "github-actions[bot]", Message: "The run was canceled forcefully by @github-actions[bot]."}},
		{"annotations-146324367019.json", "51a0f176b4410837207b713d25deb60124e1885ce85f7391f913ce43409e5eba",
			CancelAnnotation{Kind: CancelForced, Actor: "github-actions[bot]", Message: "The run was canceled forcefully by @github-actions[bot]."}},
	} {
		page := bytes.TrimSuffix(capturedFile(t, "github/"+row.file), []byte("\n"))
		job := Job{ID: 7, RunID: 8, Attempt: 1}
		d, err := FilterCancelAnnotations(job, 7, readAt, []json.RawMessage{page})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(d.Annotations, []CancelAnnotation{row.want}) || d.Digest != row.digest || d.CheckRunID != 7 || d.RunID != 8 || d.JobID != 7 {
			t.Errorf("%s keeps %+v, want %+v and the digest %s", row.file, d, row.want, row.digest)
		}
		encoded, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		if parsed, err := ParseCancelDiagnostics(encoded); err != nil || !reflect.DeepEqual(parsed, d) {
			t.Errorf("%s's record does not read back: %+v, %v", row.file, parsed, err)
		}
	}
	other := []json.RawMessage{
		json.RawMessage(`[{"message":"The operation was canceled."},{"message":"Canceling since a higher priority waiting request for ghs_0123456789abcdefABCDEF0123456789 exists"}]`),
		json.RawMessage(`[{"message":null},{"message":"Process completed with exit code 1."}]`),
	}
	d, err := FilterCancelAnnotations(Job{ID: 7, RunID: 8, Attempt: 1}, 7, readAt, other)
	sum := sha256.Sum256(append(append([]byte(nil), other[0]...), other[1]...))
	if err != nil || len(d.Annotations) != 0 || d.Digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("kept %+v (%v), want no annotation and the digest of both pages end to end", d, err)
	}
}
