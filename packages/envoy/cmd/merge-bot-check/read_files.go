package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// readRecordFile reads one recorded file strictly. An absent file and an unreadable one are
// different evidence, and both are gaps: a check that cannot tell them apart reads a missing file
// as an empty one.
func readRecordFile[T any](source, name string, closed bool) (T, gaps) {
	var out T
	var g gaps
	raw, err := os.ReadFile(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		g.at("", "is absent")
		return out, g.from(source)
	case err != nil:
		g.at("", "is unreadable")
		return out, g.from(source)
	}
	return decodeStrict[T](source, raw, closed)
}

// readLineRecords reads a file of one JSON record a line. Each line carries its own path, so a
// gap names the line it came from, and a repeated key is scoped to that key.
func readLineRecords[T any, K comparable](source string, raw []byte, closed bool, key func(T) K) ([]T, gaps) {
	var g gaps
	var out []T
	for i, line := range bytes.Split(raw, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		record, lineGaps := decodeStrict[T](source, line, closed)
		g = append(g, lineGaps.under(fmt.Sprintf("line %d", i+1))...)
		out = append(out, record)
	}
	if key != nil {
		_, repeated := uniqueBy("records", out, key)
		g = append(g, repeated.from(source)...)
	}
	return out, g
}

// gitBlob reads one path at one ref of a checkout. It tells an absent path from an unread one: git
// answers "does not exist" for a path the tree does not hold, and anything else means the read
// failed, which is not evidence of absence.
func gitBlob(ctx context.Context, dir, ref, name string) (string, bool, gaps) {
	var g gaps
	source := fmt.Sprintf("%s:%s", ref, name)
	if strings.HasPrefix(ref, "-") || strings.HasPrefix(name, "-") {
		g.at("", "names no git object")
		return "", false, g.from(source)
	}
	command := exec.CommandContext(ctx, "git", "-C", dir, "cat-file", "blob", ref+":"+name)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		message := stderr.String()
		if strings.Contains(message, "does not exist") || strings.Contains(message, "exists on disk, but not in") {
			return "", false, nil
		}
		g.at("", "is unreadable: %s", strings.TrimSpace(message))
		return "", false, g.from(source)
	}
	return stdout.String(), true, nil
}

// The query run of the full suite: its labels, their count, the Bazel exit and the commit it ran
// at. A label the query repeats is counted twice by any sum over the list, so the labels must be
// unique and their count must equal the number read.
type queryRunFile struct {
	closedObject
	Commit string   `json:"commit"`
	Exit   int      `json:"exit"`
	Count  int      `json:"count"`
	Labels []string `json:"labels"`
}

func readQueryRun(source string, raw []byte) (queryRunFile, gaps) {
	run, g := decodeStrict[queryRunFile](source, raw, true)
	seen := map[string]bool{}
	for i, label := range run.Labels {
		if seen[label] {
			g = append(g, gap{source: source, path: fmt.Sprintf("labels[%d]", i), scope: label, reason: fmt.Sprintf("repeats the label %s", label)})
			continue
		}
		seen[label] = true
	}
	if run.Count != len(run.Labels) {
		g.at("count", "says %d where the file lists %d labels", run.Count, len(run.Labels))
		g = g.from(source)
	}
	if run.Commit == "" {
		g.at("commit", "is empty, so the query is bound to no commit")
		g = g.from(source)
	}
	return run, g
}

// The approved baseline of the full suite, pinned so a later measurement is compared with the one
// the Verification approved and not with whatever a fresh read returns.
const (
	approvedBaselineRuns    = 12217
	approvedBaselineMinutes = 57.9
)

// requirePinnedBaseline reports the gaps between a baseline read and the approved pin. A baseline
// read that enumerated nothing is UNKNOWN, never a pass.
func requirePinnedBaseline(source string, runs int, minutes float64) gaps {
	var g gaps
	switch {
	case runs == 0:
		g.at("runs", "enumerated nothing")
	case runs != approvedBaselineRuns:
		g.at("runs", "reads %d where the approved baseline holds %d", runs, approvedBaselineRuns)
	}
	if math.Abs(minutes-approvedBaselineMinutes) > 0.05 {
		g.at("minutes", "reads %.1f where the approved baseline holds %.1f", minutes, approvedBaselineMinutes)
	}
	return g.from(source)
}

// uniqueIDs reports a repeated identity in a list of records read from a file. The gap is scoped
// to the identity, so one repeated row does not make the whole file unread.
func uniqueIDs(source, path string, ids []string) gaps {
	var g gaps
	seen := map[string]bool{}
	for i, id := range ids {
		switch {
		case id == "":
			g.at(fmt.Sprintf("%s[%d]", path, i), "names no identity")
		case seen[id]:
			g.item(fmt.Sprintf("%s[%d]", path, i), id, "repeats the identity %s", id)
		default:
			seen[id] = true
		}
	}
	return g.from(source)
}

// jsonFields lists the keys one recorded object holds, in order, so a reader can say which key of
// a closed shape the record does not hold.
func jsonFields(raw []byte) ([]string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys, nil
}
