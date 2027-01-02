package prompts

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

var partSections = []string{"Principles", "Workflow", "Working with Legion"}

type composeRow struct {
	name   string
	role   claim.Role
	isRoot bool
	parts  []string
}

var composeRows = []composeRow{
	{"architect of a root", claim.RoleArchitect, true, []string{"architect.md", "architect-root.md", "architect-operations.md", "pod.md", "common.md"}},
	{"architect of a child", claim.RoleArchitect, false, []string{"architect.md", "architect-child.md", "architect-operations.md", "pod.md", "common.md"}},
	{"planner", claim.RolePlanner, false, []string{"planner.md", "pod.md", "common.md"}},
	{"implementer", claim.RoleImplementer, false, []string{"implementer.md", "pod.md", "common.md"}},
	{"tester", claim.RoleTester, false, []string{"tester.md", "pod.md", "common.md"}},
	{"reviewer", claim.RoleReviewer, false, []string{"reviewer.md", "pod.md", "common.md"}},
	{"merger", claim.RoleMerger, false, []string{"merger.md", "pod.md", "common.md"}},
}

var controllerRows = []struct {
	name     string
	headless bool
	parts    []string
}{
	{"started by the operator", false, []string{"controller.md", "common.md", "controller-interactive.md"}},
	{"launched by the daemon", true, []string{"controller.md", "common.md", "controller-headless.md"}},
}

func syntheticParts(t *testing.T) map[string][]byte {
	t.Helper()
	source := make(map[string][]byte)
	if err := eachPart(func(name string, _ []byte) error {
		title, heading := "# ", "## "
		if name == podPart || name == commonPart {
			title, heading = "## ", "### "
		}
		var part strings.Builder
		part.WriteString(title + name + "\n")
		for _, section := range partSections {
			fmt.Fprintf(&part, "\n%s%s\n\n%s in %s\n", heading, section, name, section)
		}
		source[name] = []byte(part.String())
		return nil
	}); err != nil {
		t.Fatalf("read the embedded parts' names: %v", err)
	}
	return source
}

func syntheticComposer(t *testing.T) (*Composer, map[string][]byte) {
	t.Helper()
	source := syntheticParts(t)
	composer, err := newComposer(t.TempDir(), source, Options{Review: ReviewApprove})
	if err != nil {
		t.Fatalf("snapshot and assemble the synthetic parts: %v", err)
	}
	return composer, source
}

func checkJoins(t *testing.T, source map[string][]byte, paths []string, err error, parts []string) {
	t.Helper()
	if err != nil || len(paths) != 1 {
		t.Fatalf("compose = %q, %v; want the one assembled text", paths, err)
	}
	body, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatalf("read the assembled text: %v", err)
	}
	texts := make([]string, len(parts))
	for i, part := range parts {
		texts[i] = strings.TrimRight(string(source[part]), "\n")
	}
	if want := strings.Join(texts, "\n\n") + "\n"; string(body) != want {
		t.Errorf("the text is:\n%s\nwant the parts %q, each whole and in that order, with one blank line between two of them:\n%s", body, parts, want)
	}
}

func TestStepsWithoutTypedPartsKeepThePodRoleFileAndCommonParts(t *testing.T) {
	t.Parallel()
	composer, source := syntheticComposer(t)
	promptFile := filepath.Join(t.TempDir(), "checker.md")
	ownPrompt := []byte("The scratch repository's checking instructions.\n")
	if err := os.WriteFile(promptFile, ownPrompt, 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{string(source["pod.md"]), string(ownPrompt), string(source["common.md"])}
	for _, typ := range []plan.Type{plan.TypeDesign, "curation"} {
		var got []string
		parts, err := composer.ComposeStep(typ, promptFile)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range parts.RolePromptPaths {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the %q step prompt part: %v", typ, err)
			}
			got = append(got, string(body))
		}
		if !slices.Equal(got, want) {
			t.Errorf("the %q step prompt parts are %q, want %q", typ, got, want)
		}
	}
}

func TestEachRolesTextIsItsOwnPartsThenThePodAndCommonParts(t *testing.T) {
	t.Parallel()
	composer, source := syntheticComposer(t)
	for _, role := range ComposedRoles() {
		roots := []bool{false}
		if role == claim.RoleArchitect {
			roots = []bool{true, false}
		}
		for _, isRoot := range roots {
			if !slices.ContainsFunc(composeRows, func(row composeRow) bool { return row.role == role && row.isRoot == isRoot }) {
				t.Errorf("Compose takes the role %q (at a root: %t), and composeRows has no row for it", role, isRoot)
			}
		}
	}
	for _, row := range composeRows {
		t.Run(row.name, func(t *testing.T) {
			parts, err := composer.Compose(row.role, row.isRoot)
			checkJoins(t, source, parts.RolePromptPaths, err, row.parts)
		})
	}
}

func TestEachRoleGetsTheSeparatePodRequestForm(t *testing.T) {
	t.Parallel()
	const request = "SEPARATE-POD <ISSUE> <task> <reason>"
	want := []string{
		"Use this request only when you have evidence that your own assigned work needs more memory than this pod can provide.",
		"The memory guard stopping a command needed for your task",
		"your assigned workload causing the container to run out of memory",
		"the task naming a build that exceeds the pod's memory limit",
		"A container-wide out-of-memory notice can describe another role's workload.",
		"Before your next work action, write `" + request + "` once on a line of its own.",
		"Start at the beginning of the line, without a list marker, quote mark, indent or code fence.",
		"Give this issue's key, the plan task's ID and the reason the assigned work needs more memory.",
		"Omit the line when the work fits.",
		"Continue your work in the assigned environment, following the deployment's instructions for any work that needs more memory.",
	}
	for _, byCommand := range []bool{false, true} {
		for _, review := range reviews {
			t.Run(fmt.Sprintf("%s/by-command=%t", review, byCommand), func(t *testing.T) {
				composer, err := NewFor(t.TempDir(), Options{Review: review, TaskByCommand: byCommand})
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range composeRows {
					if byCommand && !claim.ByCommand(row.role) {
						continue
					}
					t.Run(row.name, func(t *testing.T) {
						parts, err := composer.Compose(row.role, row.isRoot)
						if err != nil || len(parts.RolePromptPaths) != 1 {
							t.Fatalf("compose = %q, %v; want the one assembled text", parts.RolePromptPaths, err)
						}
						body, err := os.ReadFile(parts.RolePromptPaths[0])
						if err != nil {
							t.Fatal(err)
						}
						if count := strings.Count(string(body), request); count != 1 {
							t.Errorf("the composed prompt gives the separate-pod request form %d times, want one", count)
						}
						for _, instruction := range want {
							if !strings.Contains(string(body), instruction) {
								t.Errorf("the composed prompt omits %q", instruction)
							}
						}
					})
				}
			})
		}
	}
}

func TestTheControllerJoinsItsRoleTheCommonAndItsLaunchParts(t *testing.T) {
	t.Parallel()
	composer, source := syntheticComposer(t)
	for _, row := range controllerRows {
		t.Run(row.name, func(t *testing.T) {
			paths, err := composer.ControllerPromptPaths(row.headless)
			checkJoins(t, source, paths, err, row.parts)
		})
	}
}

var reviews = []Review{ReviewApprove, ReviewComment}

func markerOf(marker, word string) string {
	return string(markerStart) + marker + ": " + word + string(markerEnd)
}

func TestAReviewKeepsOnlyTheLinesMarkedForIt(t *testing.T) {
	t.Parallel()
	source := syntheticParts(t)
	mark := func(part, section string) {
		text := string(source[part])
		at := part + " in " + section + "\n"
		for _, review := range reviews {
			at += part + " " + string(review) + " line in " + section + markerOf(reviewMarker, string(review)) + "\n"
		}
		source[part] = []byte(strings.Replace(text, part+" in "+section+"\n", at, 1))
	}
	for _, part := range []string{"reviewer.md", "merger.md", podPart} {
		mark(part, "Workflow")
		mark(part, "Working with Legion")
	}
	read := func(t *testing.T, paths []string, err error) string {
		t.Helper()
		if err != nil || len(paths) != 1 {
			t.Fatalf("compose = %q, %v; want one text", paths, err)
		}
		body, err := os.ReadFile(paths[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	reviewType := plan.BuiltinRoles()[string(claim.RoleReviewer)].Type
	for _, review := range reviews {
		t.Run(string(review), func(t *testing.T) {
			composer, err := newComposer(t.TempDir(), source, Options{Review: review})
			if err != nil {
				t.Fatalf("newComposer: %v", err)
			}
			reviewer, err := composer.Compose(claim.RoleReviewer, false)
			merger, mergerErr := composer.Compose(claim.RoleMerger, false)
			replaced, replacedErr := composer.ComposeReplaced(claim.RoleReviewer)
			promptFile := filepath.Join(t.TempDir(), "checker.md")
			if err := os.WriteFile(promptFile, []byte("The scratch repository's review instructions.\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var stepText strings.Builder
			step, err := composer.ComposeStep(reviewType, promptFile)
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range step.RolePromptPaths {
				stepText.WriteString(read(t, []string{path}, nil))
				stepText.WriteByte('\n')
			}
			for _, text := range []struct{ name, part, body string }{
				{"the reviewer's text", "reviewer.md", read(t, reviewer.RolePromptPaths, err)},
				{"the merger's text", "merger.md", read(t, merger.RolePromptPaths, mergerErr)},
				{"a replaced reviewer's text", podPart, read(t, replaced.RolePromptPaths, replacedErr)},
				{"a custom review step's pod part", podPart, stepText.String()},
				{"a custom review step's review part", "reviewer.md", stepText.String()},
			} {
				for _, other := range reviews {
					line := text.part + " " + string(other) + " line in Working with Legion"
					if kept := strings.Contains(text.body, line+"\n"); kept != (other == review) {
						t.Errorf("%s keeps %q: %t, want %t:\n%s", text.name, line, kept, other == review, text.body)
					}
				}
				if strings.Contains(text.body, "<!--") {
					t.Errorf("%s keeps a marker:\n%s", text.name, text.body)
				}
				if !strings.Contains(text.body, text.part+" in Working with Legion\n") {
					t.Errorf("%s lost the line no marker holds:\n%s", text.name, text.body)
				}
			}
		})
	}
	if _, err := newComposer(t.TempDir(), source, Options{}); err == nil {
		t.Fatal("newComposer took a Review no marker names, want it refused")
	}
}

func TestAMarkerEndsItsLine(t *testing.T) {
	t.Parallel()
	if err := eachPart(func(name string, body []byte) error {
		for number, line := range strings.Split(string(body), "\n") {
			for marker, words := range markers {
				start := "<!-- " + marker + ":"
				at := strings.Index(line, start)
				if at < 0 {
					continue
				}
				ends := slices.ContainsFunc(words, func(word string) bool { return strings.HasSuffix(line, markerOf(marker, word)) })
				if !ends || strings.Count(line, "<!--") != 1 {
					t.Errorf("roles/%s line %d holds a marker that does not end it as %s's marker does: %q", name, number+1, marker, line[at:])
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the embedded parts: %v", err)
	}
}

// v-fix: the agents count the returns of a pull request by round. A round that ends with a changed
// result or a `fail` is one return, however many of them it holds, and a CI fix that
// commits no change and whose checks all pass is none.
func TestTheRoundTextCountsOneReturnPerRoundAndNoneForAnUnchangedPassingFix(t *testing.T) {
	t.Parallel()
	pod := rolePart(t, "pod.md")
	for _, sentence := range []string{
		"Count one pull-request return for each round that ends with a changed result or a `fail`: a tester failure, a reviewer's `fail`, or a CI fix that commits a change.",
		"A round with several of these is one return.",
		"A CI fix that commits no change and whose checks all pass is no return.",
	} {
		if !strings.Contains(pod, sentence) {
			t.Errorf("pod.md does not hold %q, want the agents told how a round counts as a return", sentence)
		}
	}
}
