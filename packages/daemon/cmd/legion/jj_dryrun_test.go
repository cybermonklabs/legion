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
			if len(blocks) == 0 && !slices.ContainsFunc(jjDryRunEnds, func(end string) bool { return strings.Contains(stderr, "\n"+end+"\n") }) {
				t.Fatalf("the fixture holds no line in a block and none of %q:\n%s", jjDryRunEnds, stderr)
			}
			if want := capturedSends(t, blocks); !slices.Equal(got, want) {
				t.Errorf("parseJJDryRun = %q, want %q, the commit ids its block lines add or move a ref to, each once:\n%s", got, want, stderr)
			}
		})
	}
}

func TestTheDryRunParserNamesAHeadingOrALineWithoutTheOther(t *testing.T) {
	t.Parallel()
	const heading = "Changes to push to origin:"
	for _, tc := range []struct{ name, stderr, want string }{
		{name: "the only block", stderr: heading + "\n", want: heading},
		{name: "the first of two", stderr: heading + "\nChanges to push to fork:\n  bookmark: legion/K-1 [add to 0123456789ab]\n", want: heading},
		{name: "the last of two", stderr: "Changes to push to fork:\n  Add bookmark legion/K-1 to 0123456789ab\n" + heading + "\n", want: heading},
		{name: "a line outside a block after it", stderr: heading + "\nNothing changed.\n", want: heading},
		{name: "a line under no heading", stderr: "  bookmark: x [add to abc]\nDry-run requested, not pushing.\n", want: "bookmark: x [add to abc]"},
		{name: "a line after a closed block", stderr: heading + "\n  bookmark: x [add to abc]\nWarning: w\n  bookmark: y [add to def]\nDry-run requested, not pushing.\n", want: "bookmark: y [add to def]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseJJDryRun(tc.stderr)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("parseJJDryRun = %q, %v, want an error naming %q, of:\n%s", got, err, tc.want, tc.stderr)
			}
		})
	}
}
