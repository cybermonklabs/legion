package question

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func filesRun(written ...string) *fakeRun {
	run := ferryRun(written...)
	run.reads["/api/v2/issues/FERRY-7/artifacts"] = `{"items":[
		{"id":"a1","issue_key":"FERRY-7","project":"FERRY","slug":"spec","name":"spec","kind":"doc","primary":true,"latest_version":1},
		{"id":"a2","issue_key":"FERRY-7","project":"FERRY","slug":"deck","name":"deck.png","kind":"image","primary":false,"latest_version":1,"latest_version_size":240000},
		{"id":"a3","issue_key":"FERRY-7","project":"FERRY","slug":"lag","name":"lag-report.csv","kind":"file","primary":false,"latest_version":1,"latest_version_size":1160000},
		{"id":"a4","issue_key":"FERRY-7","project":"FERRY","slug":"notes","name":"notes.csv","kind":"file","primary":false,"latest_version":1,"latest_version_size":40}
	],"total":4}`
	run.reads["/api/v2/artifacts/a1?include=text"] = `{"id":"a1","issue_key":"FERRY-7","project":"FERRY","slug":"spec","name":"spec","kind":"doc","primary":true,"markdown":"The winter timetable."}`
	run.reads["/api/v2/artifacts/a2/versions/1"] = "\x89PNG\r\n\x1a\n\x00\x00the picture bytes"
	run.reads["/api/v2/artifacts/a3/versions/1"] = strings.Repeat("lag,1\n", 100)
	run.reads["/api/v2/artifacts/a4/versions/1"] = "day,sailings\nmonday,3\n"
	return run
}

func TestAPictureIsNotReadAsTextAndALargeFileIsReadInItsFirstPart(t *testing.T) {
	run := filesRun("[FERRY-7](1) holds a spec and three files.")
	run.yes = map[string]bool{aspectDocument: true}
	ask(t, run, "what do the documents of FERRY-7 hold")
	facts := factsOf(run)
	for _, want := range []string{"is a picture, so Dispatch did not read it as text", "The winter timetable.", "day,sailings"} {
		if !strings.Contains(facts, want) {
			t.Errorf("the items given to the writer do not hold %q:\n%s", want, facts)
		}
	}
	lines := strings.Split(facts, "\n")
	at := slices.IndexFunc(lines, func(line string) bool {
		return strings.Contains(line, "lag-report.csv") && strings.Contains(line, "1160000")
	})
	if at < 0 || at+1 == len(lines) || lines[at+1] != "lag,1" {
		t.Errorf("the large file is not given in its first part under a line with its name and its size:\n%s", facts)
	}
	if !slices.ContainsFunc(lines, func(line string) bool {
		return strings.Contains(line, "600 bytes") && strings.Contains(line, `"lag,1" (100 times)`)
	}) {
		t.Errorf("the item of the large file does not say that its 100 lines read are one line:\n%s", facts)
	}
	varied := filesRun("[FERRY-7](1) holds a spec and three files.")
	varied.yes = run.yes
	varied.reads["/api/v2/artifacts/a3/versions/1"] = "lag,1\nlag,2\nlag,3\nlag,4\nlag,5\n"
	ask(t, varied, "what do the documents of FERRY-7 hold")
	if !slices.ContainsFunc(strings.Split(factsOf(varied), "\n"), func(line string) bool {
		return strings.Contains(line, "30 bytes") && strings.Contains(line, `"lag,1"`) && strings.Contains(line, `"lag,5"`) && !strings.Contains(line, "times)")
	}) {
		t.Errorf("the item of a large file of five different lines does not give the bytes read with its first and last line alone:\n%s", factsOf(varied))
	}
	for _, frame := range run.frames {
		if frame.name == FrameStep && strings.Contains(frame.data, "deck.png") {
			t.Errorf("the picture was read: %s", frame.data)
		}
	}
	if strings.Contains(facts, "PNG") {
		t.Errorf("the bytes of a picture reached the writer:\n%s", facts)
	}
}

func TestALongDocumentIsCutAndTheAnswerSaysHowLongItIs(t *testing.T) {
	run := filesRun("[FERRY-7](1) holds a long spec.")
	run.reads["/api/v2/artifacts/a1?include=text"] = fmt.Sprintf(`{"id":"a1","issue_key":"FERRY-7","project":"FERRY","slug":"spec","name":"spec","kind":"doc","primary":true,"markdown":%q}`,
		strings.Repeat("the winter timetable. ", 1000))
	run.yes = map[string]bool{aspectDocument: true}
	ask(t, run, "what does the spec of FERRY-7 say")
	facts := factsOf(run)
	if !strings.Contains(facts, "22000 characters") || !strings.Contains(facts, fmt.Sprintf("read its first %d", documentChars)) {
		t.Errorf("the items do not say how long the spec is and how much was read:\n%s", facts)
	}
}

func TestOnlyAFileReadTakesTheFirstPartOfAnAnswerTheServerCut(t *testing.T) {
	const children, file = "/api/v2/issues?limit=250&parent=FERRY-7", "/api/v2/artifacts/a3/versions/1"
	run := filesRun()
	run.reads[children] = `{"items":[{"key":"FERRY-8"`
	run.cut = map[string]bool{children: true, file: true}
	a := newAnswer(run, Request{Words: "what holds up FERRY-7", Now: noon})
	var read list[issueRead]
	if _, found, err := a.get(t.Context(), "Read the sub-issues", children, &read); err != nil || found {
		t.Errorf("a cut list decoded into a target is found %t, %v, want not found", found, err)
	}
	if _, found, err := a.get(t.Context(), "Read the sub-issues", children, nil); err != nil || found {
		t.Errorf("a cut list read raw is found %t, %v, want not found", found, err)
	}
	part, found, err := a.getPart(t.Context(), "Read lag-report.csv", file)
	if err != nil || !found || string(part.Body) != run.reads[file] {
		t.Errorf("a cut file is found %t, %v, with %d bytes, want found with its first part", found, err, len(part.Body))
	}
}

func TestAFileTheServerCutIsReadOnInPartsUpToABound(t *testing.T) {
	const file, line = "/api/v2/artifacts/a3/versions/1", "2026-11-17T10:00:00Z shard=07 lag_seconds=312\n"
	first, rest := strings.Repeat(line, 300), strings.Repeat(line, 60)
	sized := func(size int) *fakeRun {
		run := filesRun("[FERRY-7](1) holds a spec and three files.")
		run.yes = map[string]bool{aspectDocument: true}
		run.reads["/api/v2/issues/FERRY-7/artifacts"] = strings.Replace(run.reads["/api/v2/issues/FERRY-7/artifacts"], "1160000", strconv.Itoa(size), 1)
		run.reads[file] = first
		run.cut = map[string]bool{file: true}
		return run
	}
	said := func(run *fakeRun, words string) string {
		for _, line := range strings.Split(factsOf(run), "\n") {
			if strings.Contains(line, words) {
				return line
			}
		}
		return ""
	}
	whole := sized(len(first) + len(rest))
	whole.reads[file+"?from_byte="+strconv.Itoa(len(first))] = rest
	ask(t, whole, "what do the documents of FERRY-7 hold")
	if line := said(whole, `lag_seconds=312" (`); !strings.Contains(line, fmt.Sprintf("all %d bytes", len(first)+len(rest))) || !strings.Contains(line, `lag_seconds=312" (360 times)`) || strings.Contains(line, "not read") {
		t.Errorf("the item of a file read in two parts does not say that all its 360 lines are one line:\n%s", factsOf(whole))
	}
	half := sized(len(first) + len(rest))
	ask(t, half, "what do the documents of FERRY-7 hold")
	if line := said(half, `lag_seconds=312" (`); !strings.Contains(line, `lag_seconds=312" (300 times)`) || !strings.Contains(line, "The rest of the file was not read") {
		t.Errorf("the item of a file whose second part did not answer does not say that only its first part was read:\n%s", factsOf(half))
	}
	part := strings.Repeat("x\n", 1<<19)
	long := sized(8 << 20)
	long.reads[file] = part
	for from := len(part); from <= fileBytesRead; from += len(part) {
		long.reads[file+"?from_byte="+strconv.Itoa(from)] = part
		long.cut[file+"?from_byte="+strconv.Itoa(from)] = true
	}
	ask(t, long, "what do the documents of FERRY-7 hold")
	var parts []string
	for _, path := range long.steps {
		if strings.HasPrefix(path, file) {
			parts = append(parts, path)
		}
	}
	if len(parts) != fileBytesRead/len(part) || slices.Contains(parts, file+"?from_byte="+strconv.Itoa(fileBytesRead)) {
		t.Errorf("a file that the server cuts in each part was read in %d parts, %v, want %d parts and no byte past %d", len(parts), parts, fileBytesRead/len(part), fileBytesRead)
	}
	if line := said(long, `"x" (`); !strings.Contains(line, fmt.Sprintf(`"x" (%d times)`, fileBytesRead/2)) || !strings.Contains(line, "The rest of the file was not read") {
		t.Errorf("the item of a file read up to the bound does not say that the rest was not read: %s", line)
	}
}
