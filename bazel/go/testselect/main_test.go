package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestSelection(t *testing.T) {
	t.Parallel()
	declared := []string{"TestFirst", "TestOther", "TestWith_Space"}
	for _, row := range []struct {
		name, tagged, owned, caller, ownSkip, callerSkip, bazel string
		shard, selected                                         []string
		run, skip, errorText                                    string
		disjoint                                                bool
		extraTests                                              bool
	}{
		{
			name: "separate parent alternatives", owned: `^TestFirst$/^first|^TestOther$/^second$`, caller: `^Test`,
			selected: []string{"TestFirst", "TestOther"}, run: `^TestFirst$/^first|^TestOther$/^second$`,
		},
		{
			name: "literal child", owned: `^TestFirst$/^first`, caller: `^TestFirst$/^first\.child$`,
			selected: []string{"TestFirst"}, run: `^TestFirst$/^first\.child$`,
		},
		{
			name: "matched parent and three levels", owned: `^TestFirst$/^middle$/^below_`, caller: `^TestFirst$`,
			selected: []string{"TestFirst"}, run: `^TestFirst$/^middle$/^below_`,
		},
		{
			name: "finite child intersection with a prefix", owned: `^TestFirst$/^(left|right)$`, caller: `^TestFirst$/^ri`,
			selected: []string{"TestFirst"}, run: `^TestFirst$/^right$`,
		},
		{
			name: "disjoint child alternative drops out", owned: `^TestFirst$/^left$|^TestFirst$/^right$`, caller: `^TestFirst$/^left$`,
			selected: []string{"TestFirst"}, run: `^TestFirst$/^left$`,
		},
		{
			name: "incompatible child", owned: `^TestFirst$/^one_`, caller: `^TestFirst$/_last$`,
			errorText: `cannot narrow subtest selector for TestFirst at level 2`,
		},
		{
			name: "both caller inclusions", owned: `Test`, caller: `First`, bazel: `Other`, run: noMatch, disjoint: true,
		},
		{
			name: "tagged intersection", tagged: `First`, owned: `Other`, run: noMatch,
		},
		{
			name: "known name on another shard", caller: `^TestFirst$`, shard: []string{"TestOther"}, run: noMatch, disjoint: true,
		},
		{
			name: "benchmark-only run", caller: `^$`, extraTests: true, run: noMatch, disjoint: true,
		},
		{
			name: "unknown name on any shard", caller: `^TestGhost$`, shard: []string{"TestOther"}, errorText: "no tests matched filter ^TestGhost$",
		},
		{
			name: "nonbreaking space", caller: "^TestWith\u00a0Space$", selected: []string{"TestWith_Space"}, run: `^TestWith_Space$`,
		},
		{
			name: "skip leaves a parent in its own first branch", ownSkip: `^TestFirst$/^left$|^TestFirst$`, callerSkip: `^TestOther$`,
			selected: []string{"TestFirst", "TestWith_Space"}, skip: `^(TestOther)$|^TestFirst$/^left$|^TestFirst$/`,
		},
		{
			name: "single skip keeps its original text", ownSkip: "^TestFirst$/^has\u00a0space$|^TestFirst$",
			selected: declared, skip: "^TestFirst$/^has\u00a0space$|^TestFirst$",
		},
		{
			name: "partial skip sorted behind a full skip", ownSkip: `^TestFirst$/^child$/^grandchild$`, callerSkip: `^TestFirst$/^child$`,
			selected: declared, skip: `^TestFirst$/^child$|^TestFirst$/^child$/^grandchild$`,
		},
		{
			name: "mixed depths with partially overlapping paths are refused", ownSkip: `^TestFirst$/^left$/^deep$|^TestFirst$/left`, callerSkip: `^TestOther$`,
			errorText: "cannot combine exclusions for TestFirst at level 2",
		},
		{
			name: "mixed depths with disjoint prefixes retain both exclusions", ownSkip: `^TestFirst$/^left_/^deep$|^TestFirst$/^right_`, callerSkip: `^TestOther$`,
			selected: []string{"TestFirst", "TestWith_Space"}, skip: `^(TestOther)$|^TestFirst$/^right_|^TestFirst$/^left_/^deep$`,
		},
		{
			name: "Bazel inclusion fragments form a valid expression", bazel: `^Test(First,Other)$`,
			selected: []string{"TestFirst", "TestOther"}, run: `^Test(First|Other)$`,
		},
		{
			name: "malformed skips cannot cancel", ownSkip: `[`, callerSkip: `]`, errorText: "invalid regexp for element 0 of -test.skip",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			shard := row.shard
			if shard == nil {
				shard = declared
			}
			plan, err := selectTests(declared, shard, nil, []string{row.tagged, row.owned, row.caller, row.ownSkip, row.callerSkip, row.bazel}, row.extraTests)
			if row.errorText != "" {
				if err == nil || !strings.Contains(err.Error(), row.errorText) {
					t.Fatalf("error = %v, want %q", err, row.errorText)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(plan.selected, row.selected) || plan.run != row.run || plan.skip != row.skip || plan.disjoint != row.disjoint {
				t.Fatalf("got %+v, want selected %v, run %q, skip %q and disjoint %t", plan, row.selected, row.run, row.skip, row.disjoint)
			}
		})
	}
}

func TestGoAlternationPartialMatch(t *testing.T) {
	t.Parallel()
	skip, err := parseSelector("-test.skip", `^TestFirst$/^sub[|/]path$|^TestFirst$`, regexp.MatchString)
	if err != nil {
		t.Fatal(err)
	}
	if skip.excludes([]string{"TestFirst"}, regexp.MatchString) || !skip.excludes([]string{"TestFirst", "sub|path"}, regexp.MatchString) {
		t.Fatal("did not honor Go's first partial alternation match")
	}
}

func TestVerifyRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, record, want string }{
		{"empty", "{\"complete\":true}\n", ""},
		{"observed", "{\"case\":\"TestFirst\"}\n{\"complete\":true}\n", ""},
		{"foreign", "{\"case\":\"TestOther\"}\n{\"complete\":true}\n", "TestOther ran outside"},
		{"missing terminal", "{\"case\":\"TestFirst\"}\n", "incomplete"},
		{"row after terminal", "{\"complete\":true}\n{\"case\":\"TestFirst\"}\n", "invalid"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "cases.jsonl")
			if err := os.WriteFile(path, []byte(row.record), 0600); err != nil {
				t.Fatal(err)
			}
			err := verifyRecord([]string{"TestFirst"}, path, "")
			if row.want == "" && err != nil || row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)) {
				t.Fatalf("error = %v, want %q", err, row.want)
			}
		})
	}
}
