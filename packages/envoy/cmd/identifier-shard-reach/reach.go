package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

const (
	verdictCarried = "carried"
	verdictReached = "reached"
)

type commitPair struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// reachInput is what reach reads: the two pairs of commits, the root of each commit's tree, the
// paths each pair's diff changes, and the evidence of the shards' runs at the old pair.
type reachInput struct {
	heads, mains commitPair
	trees        map[string]string
	paths        map[pairKind][]string
	evidence     []*evidence
}

type toolInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type report struct {
	Tool    toolInfo      `json:"tool"`
	Heads   commitPair    `json:"heads"`
	Mains   commitPair    `json:"mains"`
	Shards  []shardReport `json:"shards"`
	Changes []finding     `json:"changes"`
}

// shardReport is one shard's verdict: carried where no change reaches it, and reached otherwise,
// with Deciding, every change that reaches it; and, by pair, where its routes came from.
type shardReport struct {
	Shard    string                   `json:"shard"`
	Verdict  string                   `json:"verdict"`
	Roots    map[pairKind]rootsReport `json:"roots"`
	Deciding []deciding               `json:"deciding"`
}

// rootsReport is where a shard's routes on one pair's build came from: the routes-hit records of
// Evidence (source "evidence"), or every route (source "every-route") for Reason.
type rootsReport struct {
	Source   string       `json:"source"`
	Reason   string       `json:"reason,omitempty"`
	Evidence *evidenceRef `json:"evidence,omitempty"`
	Observed int          `json:"observed_routes,omitempty"`
}

type evidenceRef struct {
	Run        string `json:"run"`
	Path       string `json:"path"`
	SHA256     string `json:"sha256"`
	HeadCommit string `json:"head_commit"`
	TestedMain string `json:"tested_main"`
	Role       string `json:"role"`
}

type deciding struct {
	Pair        pairKind `json:"pair"`
	Side        string   `json:"side"`
	File        string   `json:"file"`
	Line        int      `json:"line,omitempty"`
	Declaration string   `json:"declaration"`
	Reason      string   `json:"reason"`
}

// reach is the report for in: the shards from the new head's harness, each shard's routes from its
// evidence, and each pair's changes judged on both of its sides.
func reach(in reachInput) (*report, error) {
	m, err := readModel(in.trees[in.heads.New])
	if err != nil {
		return nil, err
	}
	rep := &report{Heads: in.heads, Mains: in.mains}
	roots := map[pairKind]map[int][]string{headPair: {}, mainPair: {}}
	byShard := map[string]*evidence{}
	for _, ev := range in.evidence {
		if !slices.Contains(m.shards, ev.Shard) {
			return nil, fmt.Errorf("evidence %s (%s) is of shard %q, which the new head's harness does not declare", ev.Run, ev.Path, ev.Shard)
		}
		if prev := byShard[ev.Shard]; prev != nil {
			return nil, fmt.Errorf("evidence %s and %s are both of shard %s", prev.Run, ev.Run, ev.Shard)
		}
		byShard[ev.Shard] = ev
	}
	entryRoutes := m.entryRoutes()
	for i, shard := range m.shards {
		sr := shardReport{Shard: shard, Roots: map[pairKind]rootsReport{}, Deciding: []deciding{}}
		ev := byShard[shard]
		for _, kind := range []pairKind{headPair, mainPair} {
			role := "B"
			if kind == headPair {
				role = "H"
				if ev != nil && ev.Mode == "production" {
					role = "P"
				}
			}
			if ev == nil {
				sr.Roots[kind] = rootsReport{Source: "every-route", Reason: "no evidence of the shard's previous run was given"}
				continue
			}
			ref := &evidenceRef{Run: ev.Run, Path: ev.Path, SHA256: ev.SHA256, HeadCommit: ev.HeadCommit, TestedMain: ev.TestedMain, Role: role}
			keys, why := ev.rootsOf(role, in.heads.Old, in.mains.Old)
			if why != "" {
				sr.Roots[kind] = rootsReport{Source: "every-route", Reason: why, Evidence: ref}
				continue
			}
			sr.Roots[kind] = rootsReport{Source: "evidence", Evidence: ref, Observed: len(keys)}
			roots[kind][i] = slices.Concat(keys, entryRoutes[i])
		}
		rep.Shards = append(rep.Shards, sr)
	}

	for _, kind := range []pairKind{headPair, mainPair} {
		pair := in.heads
		if kind == mainPair {
			pair = in.mains
		}
		if len(in.paths[kind]) == 0 {
			continue
		}
		oldA, err := analyzeSide(kind, in.trees[pair.Old], m, roots[kind])
		if err != nil {
			return nil, err
		}
		runtime.GC()
		newA, err := analyzeSide(kind, in.trees[pair.New], m, roots[kind])
		if err != nil {
			return nil, err
		}
		runtime.GC()
		found, err := analyzePair(oldA, newA, in.paths[kind])
		if err != nil {
			return nil, err
		}
		rep.Changes = append(rep.Changes, found...)
	}
	for i := range rep.Changes {
		c := &rep.Changes[i]
		c.Shards = m.names(c.shards)
		if c.Shards == nil {
			c.Shards = []string{}
		}
		for j := range rep.Shards {
			if c.shards&(shardSet(1)<<j) != 0 {
				rep.Shards[j].Deciding = append(rep.Shards[j].Deciding, deciding{c.Pair, c.Side, c.File, c.Line, c.Declaration, c.Reason})
			}
		}
	}
	for j := range rep.Shards {
		rep.Shards[j].Verdict = verdictCarried
		if len(rep.Shards[j].Deciding) > 0 {
			rep.Shards[j].Verdict = verdictReached
		}
	}
	return rep, nil
}

// analyzePair is a finding for each change between the pair's two trees among paths: each Go file
// a program of a side compiles, by its declarations on that side (classifyGo), and each other file
// whole (classifyPath).
func analyzePair(oldA, newA *sideAnalysis, paths []string) ([]finding, error) {
	var out []finding
	for _, p := range paths {
		oldSrc, err := readTreeFile(oldA.dir, p)
		if err != nil {
			return nil, err
		}
		newSrc, err := readTreeFile(newA.dir, p)
		if err != nil {
			return nil, err
		}
		if bytes.Equal(oldSrc, newSrc) && (oldSrc == nil) == (newSrc == nil) {
			continue
		}
		_, oldCompiled := oldA.compiled[p]
		_, newCompiled := newA.compiled[p]
		if oldCompiled || newCompiled {
			oldLines, newLines := changedLines(oldSrc, newSrc)
			if oldCompiled && len(oldLines) > 0 {
				out = append(out, oldA.classifyGo(p, "old", oldSrc, oldLines)...)
			}
			if newCompiled && len(newLines) > 0 {
				out = append(out, newA.classifyGo(p, "new", newSrc, newLines)...)
			}
			continue
		}
		embedded := newA.embedded[p]
		if embedded == "" {
			embedded = oldA.embedded[p]
		}
		reached, reason := classifyPath(oldA.kind, p, embedded)
		f := finding{Pair: oldA.kind, Side: "new", File: p, Declaration: "file", Reason: reason}
		if newSrc == nil {
			f.Side = "old"
		}
		if reached {
			f.shards = oldA.model.all()
		}
		out = append(out, f)
	}
	return out, nil
}

// readTreeFile is the file rel of the tree at root as git holds it: a symbolic link's target, nil
// where the tree holds no file there (none, or a directory).
func readTreeFile(root, rel string) ([]byte, error) {
	p := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(p)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(p)
		return []byte(target), err
	case info.IsDir():
		return nil, nil
	}
	return os.ReadFile(p)
}

const summaryDeciding = 12

// writeSummary writes the report for a reader: the tool and the commits, one line a shard with its
// verdict and where its routes came from, and each reached shard's deciding changes.
func writeSummary(w *bufio.Writer, rep *report) {
	fmt.Fprintf(w, "%s %s\n", rep.Tool.Name, rep.Tool.Version)
	fmt.Fprintf(w, "heads %s -> %s\nmains %s -> %s\n\n", rep.Heads.Old, rep.Heads.New, rep.Mains.Old, rep.Mains.New)
	roots := func(r rootsReport) string {
		if r.Source == "evidence" {
			return fmt.Sprintf("%d routes of run %s", r.Observed, r.Evidence.Run)
		}
		return "every route: " + r.Reason
	}
	fmt.Fprintf(w, "%-26s %-8s %8s  %s\n", "shard", "verdict", "changes", "routes (head; main)")
	for _, s := range rep.Shards {
		fmt.Fprintf(w, "%-26s %-8s %8d  %s; %s\n", s.Shard, s.Verdict, len(s.Deciding), roots(s.Roots[headPair]), roots(s.Roots[mainPair]))
	}
	for _, s := range rep.Shards {
		if s.Verdict != verdictReached {
			continue
		}
		fmt.Fprintf(w, "\n%s reached by %d changes:\n", s.Shard, len(s.Deciding))
		for i, d := range s.Deciding {
			if i == summaryDeciding {
				fmt.Fprintf(w, "  ... %d more in the JSON report\n", len(s.Deciding)-summaryDeciding)
				break
			}
			at := d.File
			if d.Line > 0 {
				at = d.File + ":" + strconv.Itoa(d.Line)
			}
			fmt.Fprintf(w, "  %s/%s %s %s: %s\n", d.Pair, d.Side, at, d.Declaration, strings.TrimPrefix(d.Reason, "a "))
		}
	}
}
