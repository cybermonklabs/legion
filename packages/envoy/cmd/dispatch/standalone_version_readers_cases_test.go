//go:build basebuild

package main

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The five readers hold 6 + 5 + 6 + 8 + 4 = 29 cases. version-2 is one case, and holds all four
// projects to their own exact bytes.
func (arm *standaloneReaderArm) checkReader(t *testing.T, reader string) {
	t.Helper()
	switch reader {
	case "census":
		arm.checkDisplayReadCensus(t)
	case "replay":
		arm.checkReplay(t)
	case "approval":
		arm.checkApproval(t)
	case "export":
		arm.checkExport(t)
	case "count":
		arm.checkCount(t)
	default:
		t.Fatalf("unknown standalone reader %s", reader)
	}
}

type standaloneCensusRecord struct {
	Unit   string `json:"unit"`
	Served string `json:"served"`
	Texts  []struct {
		Markdown string `json:"markdown"`
	} `json:"texts"`
	Error *string `json:"error"`
}

func (arm *standaloneReaderArm) checkDisplayReadCensus(t *testing.T) {
	dir := filepath.Join(arm.dir, "census")
	corpus := filepath.Join(dir, "corpus.jsonl")
	work := filepath.Join(dir, "work")
	program := arm.program("census", "scripts/dispatch/display-read-census.ts")
	args := []string{program, "--fetch-only"}
	for _, spec := range arm.fixture.specs {
		args = append(args, "--project", spec.project)
	}
	args = append(args, "--corpus", corpus, "--work", work)
	command := arm.run(t, "census", "bun", args...)
	if command.Code != 0 {
		t.Fatalf("census --fetch-only did not finish: exit %d: %s", command.Code, command.Stderr)
	}
	records := map[string]standaloneCensusRecord{}
	for _, row := range standaloneJSONLines[standaloneCensusRecord](t, standaloneReadFile(t, corpus)) {
		if _, duplicate := records[row.Unit]; duplicate {
			t.Fatalf("fresh census repeated unit %s", row.Unit)
		}
		records[row.Unit] = row
		if row.Error != nil && !(arm.name == "census" && row.Unit == "version/"+arm.fixture.specs[2].id+"/1" && standaloneJSONError(*row.Error)) {
			t.Errorf("unrelated census read failure %s: %s", row.Unit, *row.Error)
		}
	}
	for _, spec := range arm.fixture.specs[:3] {
		arm.check(t, "census", spec.name, func(t *testing.T) standaloneReaderObservation {
			unit := "version/" + spec.id + "/1"
			row, exists := records[unit]
			positive := exists && row.Served == "file" && row.Texts != nil && len(row.Texts) == 0 && row.Error == nil
			fault := false
			switch spec.name {
			case "json-file":
				fault = exists && row.Served == "markdown" && row.Error == nil && len(row.Texts) == 1 && row.Texts[0].Markdown == standaloneFileText
			case "json-empty":
				fault = exists && row.Served == "markdown" && row.Error == nil && row.Texts != nil && len(row.Texts) == 0
			case "bytes":
				fault = exists && row.Served == "" && len(row.Texts) == 0 && row.Error != nil && standaloneJSONError(*row.Error) && strings.Contains(*row.Error, standaloneVersionPath(spec.id, 1))
			}
			return standaloneReaderObservation{positive: positive, fault: fault, detail: fmt.Sprintf("unit=%s record=%s", unit, encodeJSON(t, row))}
		})
	}
	arm.check(t, "census", "empty-markdown", func(t *testing.T) standaloneReaderObservation {
		row, exists := records["version/"+arm.fixture.specs[3].id+"/1"]
		return standaloneReaderObservation{
			positive: exists && row.Served == "markdown" && row.Texts != nil && len(row.Texts) == 0 && row.Error == nil,
			detail:   fmt.Sprintf("empty document record=%s", encodeJSON(t, row)),
		}
	})
	arm.check(t, "census", "version-2", func(t *testing.T) standaloneReaderObservation {
		var details []string
		positive := true
		for _, spec := range arm.fixture.specs {
			row, exists := records["version/"+spec.id+"/2"]
			positive = positive && exists && row.Served == "markdown" && row.Error == nil && len(row.Texts) == 1 && row.Texts[0].Markdown == spec.second
			details = append(details, fmt.Sprintf("%s=%s", spec.project, encodeJSON(t, row)))
		}
		return standaloneReaderObservation{positive: positive, detail: strings.Join(details, "; ")}
	})
	arm.check(t, "census", "guard", func(t *testing.T) standaloneReaderObservation {
		file := filepath.Join(dir, "file-text.md")
		standaloneWriteFile(t, file, []byte(standaloneFileText+"\n"))
		guard := arm.run(t, "census/guard", "bun", program, "--check-no-stored-text", file, "--corpus", corpus, "--work", work)
		return standaloneReaderObservation{
			positive: guard.Code == 0 && strings.HasSuffix(strings.TrimSuffix(guard.Stdout, "\n"), ": no stored text"),
			fault:    guard.Code == 1 && strings.Contains(guard.Stdout, "hits") && strings.Contains(guard.Stderr, "holds a paragraph of the stored text version/"+arm.fixture.specs[0].id+"/1"),
			detail:   fmt.Sprintf("exit=%d stdout=%q stderr=%q", guard.Code, guard.Stdout, guard.Stderr),
		}
	})
}

type standaloneReplayCounts struct {
	Counts struct {
		Unreadable int `json:"docs_unreadable"`
		FellBack   int `json:"docs_fell_back"`
	} `json:"counts"`
}

func (arm *standaloneReaderArm) replay(t *testing.T, spec standaloneReaderSpec, number int) (standaloneReaderCommand, string, standaloneReplayCounts) {
	t.Helper()
	relative := "replay/at-version-" + strconv.Itoa(number) + "/" + spec.project
	bundle := filepath.Join(arm.dir, relative, "bundle")
	at, until := arm.fixture.at, arm.fixture.windowEnd
	if number == 2 {
		at, until = arm.fixture.windowEnd, arm.fixture.later
	}
	command := arm.run(t, relative, arm.loadgen, "replay-fetch", "-project", spec.project, "-at", at, "-until", until, "-out", bundle)
	var counts standaloneReplayCounts
	if command.Code == 0 {
		meta := standaloneJSON[struct {
			Counts struct {
				Unreadable *int `json:"docs_unreadable"`
				FellBack   *int `json:"docs_fell_back"`
			} `json:"counts"`
		}](t, standaloneReadFile(t, filepath.Join(bundle, "bundle.meta.json")))
		if meta.Counts.Unreadable == nil || meta.Counts.FellBack == nil {
			t.Fatal("replay bundle omits docs_unreadable or docs_fell_back")
		}
		counts.Counts.Unreadable, counts.Counts.FellBack = *meta.Counts.Unreadable, *meta.Counts.FellBack
	}
	return command, bundle, counts
}

func (arm *standaloneReaderArm) checkReplay(t *testing.T) {
	for _, spec := range arm.fixture.specs[:3] {
		arm.check(t, "replay", spec.name, func(t *testing.T) standaloneReaderObservation {
			command, bundle, counts := arm.replay(t, spec, 1)
			doc := filepath.Join(bundle, "docs", spec.id+".md")
			marker := filepath.Join(bundle, "raw/versions", spec.id, "1.unreadable")
			cache := filepath.Join(bundle, "raw/versions", spec.id, "1.document.json")
			positive := command.Code == 0 && standaloneAbsent(doc) && standaloneFileIs(marker, "attachment\n") && counts.Counts.Unreadable == 1
			fault := false
			if spec.name == "bytes" {
				fault = command.Code == 1 && standaloneFileIs(cache, string(spec.stored)) && standaloneAbsent(marker) &&
					strings.Contains(command.Stderr, "artifact "+spec.id+" version 1:") && strings.Contains(command.Stderr, "invalid character")
			} else {
				text := standaloneFileText
				if spec.name == "json-empty" {
					text = ""
				}
				fault = command.Code == 0 && standaloneFileIs(doc, text) && standaloneAbsent(marker) && counts.Counts.Unreadable == 0
			}
			return standaloneReaderObservation{
				positive: positive, fault: fault,
				detail: fmt.Sprintf("exit=%d docs_unreadable=%d docs_fell_back=%d doc_absent=%t marker_attachment=%t stderr=%q", command.Code, counts.Counts.Unreadable, counts.Counts.FellBack, standaloneAbsent(doc), standaloneFileIs(marker, "attachment\n"), command.Stderr),
			}
		})
	}
	arm.check(t, "replay", "empty-markdown", func(t *testing.T) standaloneReaderObservation {
		spec := arm.fixture.specs[3]
		command, bundle, counts := arm.replay(t, spec, 1)
		return standaloneReaderObservation{
			positive: command.Code == 0 && standaloneFileIs(filepath.Join(bundle, "docs", spec.id+".md"), "") && counts.Counts.Unreadable == 0,
			detail:   fmt.Sprintf("exit=%d counts=%+v stderr=%q", command.Code, counts.Counts, command.Stderr),
		}
	})
	arm.check(t, "replay", "version-2", func(t *testing.T) standaloneReaderObservation {
		positive := true
		var details []string
		for _, spec := range arm.fixture.specs {
			command, bundle, counts := arm.replay(t, spec, 2)
			exact := standaloneFileIs(filepath.Join(bundle, "docs", spec.id+".md"), spec.second)
			positive = positive && command.Code == 0 && exact && counts.Counts.Unreadable == 0 && counts.Counts.FellBack == 0
			details = append(details, fmt.Sprintf("%s exit=%d exact_bytes=%t counts=%+v stderr=%q", spec.project, command.Code, exact, counts.Counts, command.Stderr))
		}
		return standaloneReaderObservation{positive: positive, detail: strings.Join(details, "; ")}
	})
}

type standaloneApprovalAnswer struct {
	Name     string  `json:"name"`
	Complete *bool   `json:"complete"`
	Markdown *string `json:"markdown"`
	Refusal  *string `json:"refusal"`
	Error    *string `json:"error"`
}

func (arm *standaloneReaderArm) checkApproval(t *testing.T) {
	root := arm.proof.root
	if arm.name == "approval" {
		root = arm.source
	}
	args := []string{filepath.Join(arm.proof.root, "packages/envoy/cmd/dispatch/testdata/standalone-version-readers/approval.ts"), root}
	for _, spec := range arm.fixture.specs[:3] {
		args = append(args, arm.fixture.versionArgument(spec.name, spec.id, 1))
	}
	args = append(args, arm.fixture.versionArgument("data-json", arm.fixture.dataID, 1), arm.fixture.versionArgument("empty-markdown", arm.fixture.specs[3].id, 1))
	for _, spec := range arm.fixture.specs {
		args = append(args, arm.fixture.versionArgument("version-2-"+spec.project, spec.id, 2))
	}
	command := arm.run(t, "approval", "bun", args...)
	if command.Code != 0 {
		t.Fatalf("real approval replay helper did not load and finish: exit %d: %s", command.Code, command.Stderr)
	}
	answers := map[string]standaloneApprovalAnswer{}
	for _, answer := range standaloneJSONLines[standaloneApprovalAnswer](t, []byte(command.Stdout)) {
		if answer.Name == "" {
			t.Fatal("approval helper returned an unnamed answer")
		}
		if _, duplicate := answers[answer.Name]; duplicate {
			t.Fatalf("approval helper repeated %s", answer.Name)
		}
		answers[answer.Name] = answer
	}
	if len(answers) != 9 {
		t.Fatalf("approval helper returned %d/9 named document answers", len(answers))
	}
	for _, spec := range arm.fixture.specs[:3] {
		arm.check(t, "approval", spec.name, func(t *testing.T) standaloneReaderObservation {
			return standaloneApprovalStored(t, answers[spec.name], spec.id, spec.name, standaloneFileText)
		})
	}
	arm.check(t, "approval", "data-json", func(t *testing.T) standaloneReaderObservation {
		return standaloneApprovalStored(t, answers["data-json"], arm.fixture.dataID, "data-json", standaloneDataText)
	})
	arm.check(t, "approval", "empty-markdown", func(t *testing.T) standaloneReaderObservation {
		answer := answers["empty-markdown"]
		return standaloneReaderObservation{positive: standaloneApprovalText(answer, ""), detail: fmt.Sprintf("answer=%s", encodeJSON(t, answer))}
	})
	arm.check(t, "approval", "version-2", func(t *testing.T) standaloneReaderObservation {
		positive := true
		var details []string
		for _, spec := range arm.fixture.specs {
			answer := answers["version-2-"+spec.project]
			positive = positive && standaloneApprovalText(answer, spec.second)
			details = append(details, fmt.Sprintf("%s=%s", spec.project, encodeJSON(t, answer)))
		}
		return standaloneReaderObservation{positive: positive, detail: strings.Join(details, "; ")}
	})
}

func standaloneApprovalText(answer standaloneApprovalAnswer, text string) bool {
	return answer.Complete != nil && *answer.Complete && answer.Markdown != nil && *answer.Markdown == text && answer.Refusal == nil && answer.Error == nil
}

func standaloneApprovalStored(t *testing.T, answer standaloneApprovalAnswer, id, name, text string) standaloneReaderObservation {
	t.Helper()
	refusal := "GET " + standaloneVersionPath(id, 1) + " answered a stored file's bytes (Content-Disposition: attachment), not a document version"
	positive := answer.Name == name && answer.Complete != nil && !*answer.Complete && answer.Markdown == nil && answer.Error == nil && answer.Refusal != nil && *answer.Refusal == refusal
	fault := false
	switch name {
	case "bytes":
		fault = answer.Name == name && answer.Complete == nil && answer.Error != nil && standaloneJSONError(*answer.Error)
	case "json-empty":
		fault = standaloneApprovalText(answer, "")
	default:
		fault = standaloneApprovalText(answer, text)
	}
	return standaloneReaderObservation{positive: positive, fault: fault, detail: fmt.Sprintf("answer=%s expected_refusal=%q", encodeJSON(t, answer), refusal)}
}

// One invocation of the production export library's markdown function, as its own shell test
// calls it. This is not an acceptance driver: Go owns the fixture, the stale file and assertions.
const standaloneExportRead = `set -euo pipefail
. "$1"
dispatch_export_open standalone-version-readers
mkdir "$workdir/issues"
jq -n --arg id "$2" '{spec_artifact: $id}' >"$workdir/issues/KEY-1.json"
markdown KEY-1 "$3" "$4"
`

func (arm *standaloneReaderArm) exportVersion(t *testing.T, name, id string, number int) (standaloneReaderCommand, string) {
	t.Helper()
	relative := "export/" + name
	file := filepath.Join(arm.dir, relative, "version")
	standaloneWriteFile(t, file, []byte("A stale file at this path, which a read that refuses must not leave.\n"))
	command := arm.run(t, relative, "bash", "-c", standaloneExportRead, "standalone-export",
		arm.program("export", "packages/envoy/scripts/lib/dispatch-export.sh"), id, strconv.Itoa(number), file)
	return command, file
}

func standaloneExportRefusal(command standaloneReaderCommand, file, id string) bool {
	line := "GET /artifacts/" + id + "/versions/1 answered 200 with a stored file's bytes (Content-Disposition: attachment), not JSON"
	return command.Code == 1 && standaloneAbsent(file) && strings.TrimSuffix(command.Stderr, "\n") == line
}

func (arm *standaloneReaderArm) checkExport(t *testing.T) {
	for _, spec := range arm.fixture.specs[:3] {
		arm.check(t, "export", spec.name, func(t *testing.T) standaloneReaderObservation {
			command, file := arm.exportVersion(t, spec.name, spec.id, 1)
			fault := false
			switch spec.name {
			case "bytes":
				fault = command.Code == 1 && standaloneAbsent(file) && strings.Contains(command.Stderr, "parse error") && strings.Contains(command.Stderr, "GET /artifacts/"+spec.id+"/versions/1 answered no markdown")
			case "json-empty":
				fault = command.Code == 0 && standaloneFileIs(file, "")
			default:
				fault = command.Code == 0 && standaloneFileIs(file, standaloneFileText)
			}
			return standaloneReaderObservation{
				positive: standaloneExportRefusal(command, file, spec.id), fault: fault,
				detail: fmt.Sprintf("exit=%d output_absent=%t stderr=%q", command.Code, standaloneAbsent(file), command.Stderr),
			}
		})
	}
	arm.check(t, "export", "data-json", func(t *testing.T) standaloneReaderObservation {
		command, file := arm.exportVersion(t, "data-json", arm.fixture.dataID, 1)
		return standaloneReaderObservation{
			positive: standaloneExportRefusal(command, file, arm.fixture.dataID),
			fault:    command.Code == 0 && standaloneFileIs(file, standaloneDataText),
			detail:   fmt.Sprintf("exit=%d output_absent=%t stderr=%q", command.Code, standaloneAbsent(file), command.Stderr),
		}
	})
	arm.check(t, "export", "empty-markdown", func(t *testing.T) standaloneReaderObservation {
		command, file := arm.exportVersion(t, "empty-markdown", arm.fixture.specs[3].id, 1)
		return standaloneReaderObservation{
			positive: command.Code == 0 && standaloneFileIs(file, ""),
			detail:   fmt.Sprintf("exit=%d stderr=%q", command.Code, command.Stderr),
		}
	})
	arm.check(t, "export", "version-2", func(t *testing.T) standaloneReaderObservation {
		positive := true
		var details []string
		for _, spec := range arm.fixture.specs {
			command, file := arm.exportVersion(t, "version-2-"+spec.project, spec.id, 2)
			exact := standaloneFileIs(file, spec.second)
			positive = positive && command.Code == 0 && exact
			details = append(details, fmt.Sprintf("%s exit=%d exact_bytes=%t stderr=%q", spec.project, command.Code, exact, command.Stderr))
		}
		return standaloneReaderObservation{positive: positive, detail: strings.Join(details, "; ")}
	})
	arm.check(t, "export", "near-copy", func(t *testing.T) standaloneReaderObservation {
		spec := arm.fixture.specs[0]
		command, file := arm.nearCopy(t, spec.project)
		fault := command.Code == 0 && standaloneNearCopyVersions(t, file, standaloneFileText, spec.second)
		return standaloneReaderObservation{
			positive: standaloneExportRefusal(command, file, spec.id), fault: fault,
			detail: fmt.Sprintf("exit=%d output_absent=%t stderr=%q", command.Code, standaloneAbsent(file), command.Stderr),
		}
	})
	arm.check(t, "export", "near-copy-empty", func(t *testing.T) standaloneReaderObservation {
		spec := arm.fixture.specs[3]
		command, file := arm.nearCopy(t, spec.project)
		return standaloneReaderObservation{
			positive: command.Code == 0 && standaloneNearCopyVersions(t, file, "", spec.second),
			detail:   fmt.Sprintf("exit=%d stderr=%q", command.Code, command.Stderr),
		}
	})
}

func (arm *standaloneReaderArm) nearCopy(t *testing.T, project string) (standaloneReaderCommand, string) {
	t.Helper()
	relative := "export/near-copy-" + project
	file := filepath.Join(arm.dir, relative, "export.jsonl")
	command := arm.run(t, relative, "bash", arm.program("export", "packages/envoy/scripts/near-copy-replay.sh"),
		project, file, "--from", arm.fixture.from, "--to", arm.fixture.to)
	return command, file
}

func standaloneNearCopyVersions(t *testing.T, file, first, second string) bool {
	t.Helper()
	type version struct {
		Number   int     `json:"number"`
		Markdown *string `json:"markdown"`
	}
	issues := 0
	exact := false
	for _, row := range standaloneJSONLines[struct {
		Record   string    `json:"record"`
		Versions []version `json:"spec_versions"`
	}](t, standaloneReadFile(t, file)) {
		if row.Record == "issue" {
			issues++
			exact = len(row.Versions) == 2 &&
				row.Versions[0].Number == 1 && row.Versions[0].Markdown != nil && *row.Versions[0].Markdown == first &&
				row.Versions[1].Number == 2 && row.Versions[1].Markdown != nil && *row.Versions[1].Markdown == second
		}
	}
	return issues == 1 && exact
}

type standaloneCountAnswer struct {
	Versions struct {
		Documents int            `json:"document_versions"`
		Reads     map[string]int `json:"reads"`
	} `json:"artifact_versions"`
}

func (arm *standaloneReaderArm) checkCount(t *testing.T) {
	for _, spec := range arm.fixture.specs {
		arm.check(t, "count", spec.name, func(t *testing.T) standaloneReaderObservation {
			relative := "count/" + spec.project
			dir := filepath.Join(arm.dir, relative)
			source := standaloneReadFile(t, arm.program("count", "docs/research/internet-of-cognition/coordination/count.py"))
			program := filepath.Join(dir, "count.py")
			standaloneWriteFile(t, program, source)
			standaloneWriteFile(t, filepath.Join(dir, "window.json"), []byte(encodeJSON(t, map[string]string{
				"from": arm.fixture.from, "to": arm.fixture.to, "project": spec.project,
			})))
			command := arm.run(t, relative, "python3", program)
			if command.Code != 0 {
				return standaloneReaderObservation{
					fault:  spec.name == "bytes" && command.Code == 1 && strings.Contains(command.Stderr, "UnicodeDecodeError") && strings.Contains(command.Stderr, "return json.load(r)"),
					detail: fmt.Sprintf("exit=%d stderr=%q", command.Code, command.Stderr),
				}
			}
			answer := standaloneJSON[standaloneCountAnswer](t, []byte(command.Stdout)).Versions
			_, previousUnreadable := answer.Reads["previous_unreadable"]
			_, versionUnreadable := answer.Reads["version_unreadable"]
			_, readBesidePrevious := answer.Reads["read_beside_previous"]
			readable := answer.Documents >= 1 && answer.Reads["read_beside_previous"] >= 1 && !previousUnreadable
			positive := answer.Documents >= 1 && !readBesidePrevious && answer.Reads["previous_unreadable"] >= 1
			if spec.name == "empty-markdown" {
				positive = readable && !versionUnreadable
			}
			return standaloneReaderObservation{
				positive: positive, fault: spec.name != "bytes" && spec.name != "empty-markdown" && readable,
				detail: fmt.Sprintf("exit=%d document_versions=%d reads=%v stderr=%q", command.Code, answer.Documents, answer.Reads, command.Stderr),
			}
		})
	}
}

func standaloneJSONError(message string) bool {
	return strings.Contains(message, "JSON") || strings.Contains(message, "SyntaxError")
}
