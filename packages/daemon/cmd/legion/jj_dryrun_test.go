package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const capturedDryRuns = "testdata/jj-push-dry-run"

func capturedBlockLines(stderr string) []string {
	var lines []string
	in := false
	for line := range strings.SplitSeq(stderr, "\n") {
		if strings.HasPrefix(line, "Changes to push to ") && strings.HasSuffix(line, ":") {
			in = true
			continue
		}
		if in && strings.HasPrefix(line, "  ") {
			lines = append(lines, line)
			continue
		}
		in = false
	}
	return lines
}

var capturedSendTo = regexp.MustCompile(` to ([0-9a-f]+)\]?$`)

func capturedSends(t *testing.T, lines []string) []string {
	t.Helper()
	var sends []string
	for _, line := range lines {
		deletes := strings.Contains(line, "[delete from ") || strings.HasPrefix(line, "  Delete ")
		parts := capturedSendTo.FindStringSubmatch(line)
		switch {
		case deletes && parts != nil:
			t.Fatalf("the delete line %q holds a commit to send, %s", line, parts[1])
		case !deletes && parts == nil:
			t.Fatalf("the line %q holds no commit to send", line)
		case parts != nil && !slices.Contains(sends, parts[1]):
			sends = append(sends, parts[1])
		}
	}
	return sends
}

func capturedNoAuthorCommit(t *testing.T, stderr string) string {
	t.Helper()
	for line := range strings.SplitSeq(stderr, "\n") {
		if rest, ok := strings.CutPrefix(line, "Error: Won't push commit "); ok {
			id, _, _ := strings.Cut(rest, " ")
			return id
		}
	}
	t.Fatalf("the fixture holds no refusal of a commit with no author:\n%s", stderr)
	return ""
}

func TestTheDryRunParserPlacesEveryCapturedLine(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(capturedDryRuns, "*", "*.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no captured dry run under %s", capturedDryRuns)
	}
	for _, file := range files {
		release, form := filepath.Base(filepath.Dir(file)), strings.TrimSuffix(filepath.Base(file), ".txt")
		t.Run(release+"/"+form, func(t *testing.T) {
			read, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			command, stderr, _ := strings.Cut(string(read), "\n")
			if !strings.HasPrefix(command, "jj git push --dry-run --ignore-working-copy --color=never") {
				t.Fatalf("the fixture's first line is %q, want the dry run that made it", command)
			}
			blocks := capturedBlockLines(stderr)
			got, err := parseJJDryRun(stderr)
			switch {
			case form == "no-author":
				id, _, ok := jjNoAuthorCommit(stderr)
				if want := capturedNoAuthorCommit(t, stderr); !ok || id != want {
					t.Errorf("jjNoAuthorCommit = %q, %v, want %q, the commit jj refused", id, ok, want)
				}
				fallthrough
			case form == "conflicted-bookmark", form == "two-remotes" && len(blocks) == 0:
				if err == nil || !strings.Contains(err.Error(), "no block of changes") {
					t.Errorf("parseJJDryRun of jj's refusal = %q, %v, want the error that the output has no block and no line that ends a dry run", got, err)
				}
				return
			}
			if _, _, ok := jjNoAuthorCommit(stderr); ok {
				t.Errorf("jjNoAuthorCommit found a refusal in a dry run that holds none")
			}
			if err != nil {
				t.Fatalf("parseJJDryRun: %v\nof:\n%s", err, stderr)
			}
			if lines := strings.Split(stderr, "\n"); len(blocks) == 0 && !slices.Contains(lines, "Nothing changed.") && !slices.Contains(lines, "Dry-run requested, not pushing.") {
				t.Fatalf("the fixture holds neither a line in a block nor `Nothing changed.` nor `Dry-run requested, not pushing.`:\n%s", stderr)
			}
			if want := capturedSends(t, blocks); !slices.Equal(got, want) {
				t.Errorf("parseJJDryRun = %q, want %q, the commit ids its block lines add or move a ref to, each once:\n%s", got, want, stderr)
			}
		})
	}
}

func TestTheDryRunParserNamesABlockWithNoLine(t *testing.T) {
	t.Parallel()
	const heading = "Changes to push to origin:"
	for _, tc := range []struct{ name, stderr string }{
		{name: "the only block", stderr: heading + "\n"},
		{name: "the first of two", stderr: heading + "\nChanges to push to fork:\n  bookmark: legion/K-1 [add to 0123456789ab]\n"},
		{name: "the last of two", stderr: "Changes to push to fork:\n  Add bookmark legion/K-1 to 0123456789ab\n" + heading + "\n"},
		{name: "a line outside a block after it", stderr: heading + "\nNothing changed.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseJJDryRun(tc.stderr)
			if err == nil || !strings.Contains(err.Error(), heading) {
				t.Errorf("parseJJDryRun = %q, %v, want an error naming %q, of:\n%s", got, err, heading, tc.stderr)
			}
		})
	}
}

func TestTheDryRunParserRefusesALineOfChangesOutsideABlock(t *testing.T) {
	t.Parallel()
	const heading, end = "Changes to push to origin:", "\nDry-run requested, not pushing.\n"
	for _, tc := range []struct{ name, stderr, want string }{
		{name: "two spaces", stderr: "  bookmark: x [add to abc123]" + end, want: "bookmark: x [add to abc123]"},
		{name: "no indent", stderr: "bookmark: x [add to abc123]" + end, want: "bookmark: x [add to abc123]"},
		{name: "a tab", stderr: "\tbookmark: x [add to abc123]" + end, want: "bookmark: x [add to abc123]"},
		{name: "one space", stderr: " bookmark: x [add to abc123]" + end, want: "bookmark: x [add to abc123]"},
		{name: "the old form", stderr: "Add bookmark x to abc123" + end, want: "Add bookmark x to abc123"},
		{name: "an action no jj prints", stderr: "bookmark: x [create at abc123]" + end, want: "bookmark: x [create at abc123]"},
		{name: "after a block that a warning closed", stderr: heading + "\n  bookmark: x [add to abc123]\nWarning: w\n  bookmark: y [add to def456]" + end, want: "bookmark: y [add to def456]"},
		{name: "after a block, with a tab", stderr: heading + "\n  bookmark: x [add to abc123]\n\tbookmark: y [add to def456]" + end, want: "bookmark: y [add to def456]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseJJDryRun(tc.stderr)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("parseJJDryRun = %q, %v, want an error naming %q, of:\n%s", got, err, tc.want, tc.stderr)
			}
		})
	}
}
