package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const trainReleaseTarget = "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test"

var (
	receiptMember  = regexp.MustCompile(`^(?:clean-merge-of \S+: )?#(\d+) ([0-9a-f]{40})(?: |$)`)
	receiptPart    = regexp.MustCompile(`^part \d+ run=([\w-]+)(?: |$)`)
	receiptReach   = regexp.MustCompile(`^REACH #(\d+) `)
	receiptRelease = regexp.MustCompile(`^RELEASE \d+/\d+ shards passed, .*; shard 4 \S+ (\S+) [0-9.]+s shard=(\S+) Bazel=(-?\d+) previous=\S+/[0-9a-f]{40} run=\S+$`)
	receiptEnds    = []string{"group-receipt.txt", "group-diagnostic.txt", "group-audited-receipt.txt", "group-audited-diagnostic.txt"}
)

func readTrainRecords(dir string) (*trainRecords, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	train := &trainRecords{Attempts: []trainAttempt{}}
	for _, entry := range entries {
		if entry.IsDir() {
			train.Attempts = append(train.Attempts, readTrainAttempt(filepath.Join(dir, entry.Name()), entry.Name()))
		}
	}
	if _, err := readTrainObject(dir, "job-folders.json", &train.JobFolders); err != nil {
		return nil, err
	}
	return train, nil
}

func readTrainObject(dir, name string, into any) (bool, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err == nil {
		err = json.Unmarshal(b, into)
	}
	if err != nil {
		return true, fmt.Errorf("%s: %w", name, err)
	}
	return true, nil
}

func readTrainAttempt(dir, id string) trainAttempt {
	a := trainAttempt{ID: id}
	var start struct {
		Attempt   string       `json:"attempt"`
		Mode      string       `json:"mode"`
		Head      string       `json:"head"`
		Base      string       `json:"base"`
		Tree      string       `json:"tree"`
		Members   []goalMember `json:"members"`
		WrittenAt time.Time    `json:"written_at"`
	}
	var first struct {
		Attempt string `json:"attempt"`
		Run     string `json:"run"`
	}
	startFound, err := readTrainObject(dir, "start", &start)
	firstFound := false
	if err == nil {
		firstFound, err = readTrainObject(dir, "first-job", &first)
	}
	switch {
	case err != nil:
		a.Unreadable = err.Error()
		return a
	case startFound && start.Attempt != id:
		a.Unreadable = fmt.Sprintf("start names attempt %q", start.Attempt)
		return a
	case firstFound && first.Attempt != id:
		a.Unreadable = fmt.Sprintf("first-job names attempt %q", first.Attempt)
		return a
	}
	if startFound {
		a.Start = &trainStart{At: start.WrittenAt, Mode: start.Mode, Head: start.Head, Base: start.Base, Tree: start.Tree, Members: start.Members}
	}
	a.FirstJob = first.Run
	var ends []string
	for _, name := range receiptEnds {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			ends = append(ends, name)
		}
	}
	switch {
	case len(ends) > 1:
		a.Unreadable = "it holds more than one end: " + strings.Join(ends, ", ")
	case len(ends) == 1:
		if a.End, err = readTrainEnd(dir, ends[0], id); err != nil {
			a.Unreadable = fmt.Sprintf("%s: %v", ends[0], err)
		}
	}
	return a
}

func readTrainEnd(dir, name, id string) (*trainEnd, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	verdict := strings.Fields(lines[0])
	if len(verdict) < 2 || verdict[0] != "GROUP" {
		return nil, errors.New("its first line is no GROUP verdict")
	}
	end := &trainEnd{Kind: "receipt", Verdict: verdict[0] + " " + verdict[1], Members: []goalMember{}, Named: []goalMember{}}
	if strings.HasSuffix(name, "diagnostic.txt") {
		end.Kind = "diagnostic"
	}
	attempt := ""
	var reached []int
	var runs []string
	for _, line := range lines[1:] {
		if m := receiptMember.FindStringSubmatch(line); m != nil {
			number, _ := strconv.Atoi(m[1])
			end.Members = append(end.Members, goalMember{Number: number, Head: m[2]})
			continue
		}
		switch {
		case receiptPart.MatchString(line):
			end.Parts++
			runs = append(runs, receiptPart.FindStringSubmatch(line)[1])
		case receiptRelease.MatchString(line):
			m := receiptRelease.FindStringSubmatch(line)
			exit, _ := strconv.Atoi(m[3])
			end.PreviousRelease = &previousRelease{Label: trainReleaseTarget, Exit: exit, Shard: m[2], Case: m[1], CheckedCandidate: true, CheckedPrevious: true}
		case strings.HasPrefix(line, "main="):
			for field := range strings.FieldsSeq(line) {
				switch key, value, _ := strings.Cut(field, "="); key {
				case "main":
					end.Main = value
				case "tree":
					end.Tree = value
				}
			}
		case receiptReach.MatchString(line):
			number, _ := strconv.Atoi(receiptReach.FindStringSubmatch(line)[1])
			if !slices.Contains(reached, number) {
				reached = append(reached, number)
			}
		case strings.HasPrefix(line, "attempt="):
			attempt = strings.TrimPrefix(line, "attempt=")
		}
	}
	if attempt != id {
		return nil, fmt.Errorf("it names attempt %q", attempt)
	}
	for _, number := range reached {
		i := slices.IndexFunc(end.Members, func(m goalMember) bool { return m.Number == number })
		if i < 0 {
			return nil, fmt.Errorf("its REACH line names #%d, which is not a member", number)
		}
		end.Named = append(end.Named, end.Members[i])
	}
	end.First, end.Matched, err = trainResults(dir, runs)
	if err != nil {
		return nil, err
	}
	return end, nil
}

func trainResults(dir string, runs []string) (map[string]string, map[string]string, error) {
	var first, matched map[string]string
	for _, run := range runs {
		for _, phase := range []string{"group", "matched"} {
			name := filepath.Join(run, "group-ci", phase+".bep.json")
			b, err := os.ReadFile(filepath.Join(dir, name))
			switch {
			case errors.Is(err, fs.ErrNotExist) && phase == "group":
				return nil, nil, nil
			case errors.Is(err, fs.ErrNotExist):
				continue
			case err != nil:
				return nil, nil, fmt.Errorf("%s: %w", name, err)
			}
			into := &first
			if phase == "matched" {
				into = &matched
			}
			if *into == nil {
				*into = map[string]string{}
			}
			if err := bepTestSummaries(b, *into); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	return first, matched, nil
}
