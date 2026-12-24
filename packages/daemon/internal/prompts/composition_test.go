package prompts

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

var partSections = []string{"Principles", "Workflow", "Working with Legion"}

type composeRow struct {
	name   string
	role   claim.Role
	isRoot bool
	parts  []string
}

var composeRows = []composeRow{
	{"architect of a root", claim.RoleArchitect, true, []string{"architect.md", "architect-root.md", "pod.md", "core/common.md"}},
	{"architect of a child", claim.RoleArchitect, false, []string{"architect.md", "architect-child.md", "pod.md", "core/common.md"}},
	{"planner", claim.RolePlanner, false, []string{"planner.md", "pod.md", "core/common.md"}},
	{"implementer", claim.RoleImplementer, false, []string{"core/implementer.md", "implementer.md", "pod.md", "core/common.md"}},
	{"tester", claim.RoleTester, false, []string{"core/tester.md", "tester.md", "pod.md", "core/common.md"}},
	{"reviewer", claim.RoleReviewer, false, []string{"core/reviewer.md", "reviewer.md", "pod.md", "core/common.md"}},
	{"merger", claim.RoleMerger, false, []string{"merger.md", "pod.md", "core/common.md"}},
}

type subOwnerRow struct {
	role  claim.Role
	parts []string
}

var subOwnerRows = []subOwnerRow{
	{claim.RoleArchitect, []string{"architect.md", "sub-owner.md", "pod.md", "core/common.md"}},
	{claim.RolePlanner, []string{"planner.md", "architect.md", "sub-owner.md", "pod.md", "core/common.md"}},
	{claim.RoleImplementer, []string{"core/implementer.md", "implementer.md", "architect.md", "sub-owner.md", "pod.md", "core/common.md"}},
	{claim.RoleTester, []string{"core/tester.md", "tester.md", "architect.md", "sub-owner.md", "pod.md", "core/common.md"}},
	{claim.RoleReviewer, []string{"core/reviewer.md", "reviewer.md", "architect.md", "sub-owner.md", "pod.md", "core/common.md"}},
}

var controllerRows = []struct {
	name     string
	headless bool
	parts    []string
}{
	{"started by the operator", false, []string{"controller.md", "core/common.md", "controller-interactive.md"}},
	{"launched by the daemon", true, []string{"controller.md", "core/common.md", "controller-headless.md"}},
}

func syntheticParts(t *testing.T) map[string][]byte {
	t.Helper()
	source := make(map[string][]byte)
	if err := eachPart(func(name string, _ []byte) error {
		title, heading := "# ", "## "
		if name == "pod.md" || name == "pod-a2.md" || name == "core/common.md" || name == "worker-a2.md" {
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
	composer, err := newComposer(t.TempDir(), source, ReviewApprove)
	if err != nil {
		t.Fatalf("snapshot and assemble the synthetic parts: %v", err)
	}
	return composer, source
}

func checkJoins(t *testing.T, source map[string][]byte, paths []string, err error, titled string, parts []string) {
	t.Helper()
	if err != nil || len(paths) != 1 {
		t.Fatalf("compose = %q, %v; want the one assembled text", paths, err)
	}
	body, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatalf("read the assembled text: %v", err)
	}
	text := string(body)
	title, _, _ := strings.Cut(string(source[titled]), "\n")
	if got, _, _ := strings.Cut(text, "\n"); got != title {
		t.Errorf("the text's title is %q, want the title of %s, %q", got, titled, title)
	}
	var got []string
	section := ""
	for _, line := range strings.Split(text, "\n") {
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			section = heading
		} else if line != "" && !strings.HasPrefix(line, "#") {
			got = append(got, section+": "+line)
		}
	}
	var want []string
	for _, name := range partSections {
		for _, part := range parts {
			want = append(want, name+": "+part+" in "+name)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the text holds, by section:\n\t%s\nwant each section to hold the parts %q, in that order:\n\t%s",
			strings.Join(got, "\n\t"), parts, strings.Join(want, "\n\t"))
	}
	if strings.Contains(text, "\n\n\n") || !strings.HasSuffix(text, "\n") || strings.HasSuffix(text, "\n\n") {
		t.Errorf("the text's chunks do not meet at one blank line, or it does not end with one newline:\n%s", text)
	}
}

func TestAPlanRolesStepIsThePodPartItsPromptFileThenTheCommonPart(t *testing.T) {
	t.Parallel()
	composer, source := syntheticComposer(t)
	promptFile := filepath.Join(t.TempDir(), "checker.md")
	want := []string{
		filepath.Join(composer.dir, "pod.md"),
		promptFile,
		filepath.Join(composer.dir, "core/common.md"),
	}
	if got := composer.ComposeStep(promptFile).RolePromptPaths; !slices.Equal(got, want) {
		t.Fatalf("ComposeStep = %q, want %q", got, want)
	}
	for _, part := range []string{"pod.md", "core/common.md"} {
		if got, err := os.ReadFile(filepath.Join(composer.dir, part)); err != nil || string(got) != string(source[part]) {
			t.Errorf("the snapshot's %s is not the synthetic part: %v", part, err)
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
			checkJoins(t, source, parts.RolePromptPaths, err, row.parts[0], row.parts)
		})
	}
}

func TestArchitectA2Composed(t *testing.T) {
	t.Parallel()
	checkIssueModes(t, []composeRow{
		{"root", claim.RoleArchitect, true, []string{"architect-a2.md", "pod-a2.md", "core/common.md"}},
		{"child", claim.RoleArchitect, false, []string{"architect-a2.md", "pod-a2.md", "core/common.md"}},
	})
}

func TestArchitectA2OverdueChildChoices(t *testing.T) {
	t.Parallel()
	for _, root := range []bool{true, false} {
		t.Run(fmt.Sprintf("root=%t", root), func(t *testing.T) {
			prompt := assembledA2Architect(t, root)
			choices := sectionIn(t, prompt, "Overdue child admission")
			for _, terms := range [][]string{
				{"`overdue_child`", "`obligation_ids`"},
				{"`defer`", "`until`"},
				{"Do the child's work"},
				{"Change the child's plan"},
				{"--child CHILD", "--result verified", "--result cancelled", "--reason"},
				{`"kind":"stop"`, "your own issue", "same decision"},
				{"`premise_stale`", "read the work record again"},
			} {
				for _, term := range terms {
					if !strings.Contains(choices, term) {
						t.Errorf("the assembled overdue-child choices lack %q", term)
					}
				}
			}
			if strings.Contains(prompt, "--status in_progress") {
				t.Error("the architect prompt tells an ordinary agent to write admission status")
			}
		})
	}
}

func TestArchitectA2ArmInstructions(t *testing.T) {
	t.Parallel()
	prompt := assembledA2Architect(t, true)
	policy := sectionIn(t, prompt, "Workflow experiment")
	for _, row := range []struct {
		group string
		work  []string
	}{
		{"Group 1", []string{"write the plan"}},
		{"Group 2", []string{"default steps", "no daemon plan gate"}},
		{"Group 3", []string{"one implementation step", "independent tester", "acceptance"}},
		{"No assignment", []string{"choose the steps"}},
	} {
		t.Run(row.group, func(t *testing.T) {
			_, after, ok := strings.Cut(policy, "**"+row.group+"**:")
			if !ok {
				t.Fatalf("the assembled prompt has no %s policy", row.group)
			}
			line, _, _ := strings.Cut(after, "\n")
			for _, work := range row.work {
				if !strings.Contains(line, work) {
					t.Errorf("%s's rendered instructions do not say %q: %s", row.group, work, line)
				}
			}
		})
	}
}

func assembledA2Architect(t *testing.T, root bool) string {
	t.Helper()
	composer, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parts, err := composer.ForMode("a2").Compose(claim.RoleArchitect, root)
	if err != nil || len(parts.RolePromptPaths) != 1 {
		t.Fatalf("assemble A2 architect: %v, %v", parts, err)
	}
	body, err := os.ReadFile(parts.RolePromptPaths[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func sectionIn(t *testing.T, prompt, heading string) string {
	t.Helper()
	_, text, found := strings.Cut(prompt, "\n### "+heading+"\n")
	if !found {
		t.Fatalf("the assembled architect prompt has no %q section", heading)
	}
	section, _, _ := strings.Cut(text, "\n###")
	return section
}

func TestWorkerA2Composed(t *testing.T) {
	t.Parallel()
	checkIssueModes(t, []composeRow{
		{"implementer", claim.RoleImplementer, false, []string{"core/implementer.md", "implementer-a2.md", "worker-a2.md", "pod-a2.md", "core/common.md"}},
		{"merger", claim.RoleMerger, false, []string{"merger-a2.md", "worker-a2.md", "pod-a2.md", "core/common.md"}},
		{"retro", "retro", false, []string{"retro-a2.md", "worker-a2.md", "pod-a2.md", "core/common.md"}},
		{"planner", claim.RolePlanner, false, []string{"planner-a2.md", "worker-a2.md", "pod-a2.md", "core/common.md"}},
		{"tester", claim.RoleTester, false, []string{"core/tester.md", "tester-a2.md", "worker-a2.md", "pod-a2.md", "core/common.md"}},
		{"reviewer", claim.RoleReviewer, false, []string{"core/reviewer.md", "reviewer-a2.md", "worker-a2.md", "pod-a2.md", "core/common.md"}},
	})
}

func checkIssueModes(t *testing.T, rows []composeRow) {
	t.Helper()
	base, source := syntheticComposer(t)
	modes, ok := any(base).(interface{ ForMode(string) *Composer })
	if !ok {
		t.Fatal("Composer cannot select an issue mode")
	}
	a2 := modes.ForMode("a2")
	a1 := any(a2).(interface{ ForMode(string) *Composer }).ForMode("a1")
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			parts, err := a2.Compose(row.role, row.isRoot)
			checkJoins(t, source, parts.RolePromptPaths, err, row.parts[0], row.parts)
			checkReplacementPrompt(t, a2, row)

			for _, legacy := range composeRows {
				if legacy.role == row.role && legacy.isRoot == row.isRoot {
					for _, composer := range []*Composer{a1, base} {
						parts, err := composer.Compose(row.role, row.isRoot)
						checkJoins(t, source, parts.RolePromptPaths, err, legacy.parts[0], legacy.parts)
						checkReplacementPrompt(t, composer, legacy)
					}
					return
				}
			}
			if _, err := base.Compose(row.role, row.isRoot); err == nil {
				t.Errorf("the default composer launched A2-only role %s", row.role)
			}
		})
	}
}

func checkReplacementPrompt(t *testing.T, composer *Composer, row composeRow) {
	t.Helper()
	parts, err := composer.WorkingWithLegion(row.role, row.isRoot)
	if err != nil || len(parts.RolePromptPaths) != 1 {
		t.Fatalf("WorkingWithLegion = %v, %v; want one prompt file", parts, err)
	}
	body, err := os.ReadFile(parts.RolePromptPaths[0])
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	section := partSections[2]
	var got []string
	for _, line := range strings.Split(text, "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			got = append(got, line)
		}
	}
	var want []string
	for _, part := range row.parts {
		want = append(want, part+" in "+section)
	}
	if !strings.HasPrefix(text, "# "+row.parts[0]+"\n\n## "+section+"\n") || !slices.Equal(got, want) {
		t.Errorf("replacement keeps %q; want only %q under %q", text, want, section)
	}
}

func TestASubOwnersTextIsItsTaskRolesPartsThenTheArchitectsPartThenItsOwn(t *testing.T) {
	t.Parallel()
	composer, source := syntheticComposer(t)
	for _, role := range subOwnerRoles {
		if !slices.ContainsFunc(subOwnerRows, func(row subOwnerRow) bool { return row.role == role }) {
			t.Errorf("subOwnerRoles names %q, and subOwnerRows has no row for it", role)
		}
	}
	for _, row := range subOwnerRows {
		t.Run(string(row.role), func(t *testing.T) {
			parts, err := composer.ComposeSubOwner(row.role)
			checkJoins(t, source, parts.RolePromptPaths, err, "sub-owner.md", row.parts)
		})
	}
}

func TestTheControllersTextIsItsRolePartTheCommonPartThenItsLaunchsPart(t *testing.T) {
	t.Parallel()
	composer, source := syntheticComposer(t)
	for _, row := range controllerRows {
		t.Run(row.name, func(t *testing.T) {
			paths, err := composer.ControllerPromptPaths(row.headless)
			checkJoins(t, source, paths, err, row.parts[0], row.parts)
		})
	}
}

func reviewMarker(review Review) string {
	return string(reviewMarkerStart) + string(review) + string(reviewMarkerEnd)
}

func TestAReviewKeepsOnlyTheLinesMarkedForIt(t *testing.T) {
	t.Parallel()
	source := syntheticParts(t)
	mark := func(part, section string) {
		text := string(source[part])
		at := part + " in " + section + "\n"
		for _, review := range reviews {
			at += part + " " + string(review) + " line in " + section + reviewMarker(review) + "\n"
		}
		source[part] = []byte(strings.Replace(text, part+" in "+section+"\n", at, 1))
	}
	for _, part := range []string{"reviewer.md", "merger.md"} {
		mark(part, "Workflow")
		mark(part, "Working with Legion")
	}
	read := func(t *testing.T, paths []string, err error) string {
		t.Helper()
		if err != nil || len(paths) == 0 {
			t.Fatalf("compose = %q, %v", paths, err)
		}
		body, err := os.ReadFile(paths[len(paths)-1])
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	for _, review := range reviews {
		t.Run(string(review), func(t *testing.T) {
			composer, err := newComposer(t.TempDir(), source, review)
			if err != nil {
				t.Fatalf("newComposer: %v", err)
			}
			reviewer, err := composer.Compose(claim.RoleReviewer, false)
			merger, mergerErr := composer.Compose(claim.RoleMerger, false)
			legion, legionErr := composer.WorkingWithLegion(claim.RoleReviewer, false)
			subOwner, subOwnerErr := composer.ComposeSubOwner(claim.RoleReviewer)
			texts := map[string]string{
				"the reviewer's text":            read(t, reviewer.RolePromptPaths, err),
				"the merger's text":              read(t, merger.RolePromptPaths, mergerErr),
				"the reviewer's Legion section":  read(t, legion.RolePromptPaths, legionErr),
				"a reviewer sub-owner's text":    read(t, subOwner.RolePromptPaths, subOwnerErr),
				"the reviewer's configured step": read(t, composer.ComposeStepWithPrompt(claim.RoleReviewer, composer.Part("pod.md")).RolePromptPaths[2:3], nil),
			}
			for name, text := range texts {
				part := "reviewer.md"
				if name == "the merger's text" {
					part = "merger.md"
				}
				for _, other := range reviews {
					line := part + " " + string(other) + " line in Working with Legion"
					if kept := strings.Contains(text, line+"\n"); kept != (other == review) {
						t.Errorf("%s keeps %q: %t, want %t:\n%s", name, line, kept, other == review, text)
					}
				}
				if strings.Contains(text, "<!--") {
					t.Errorf("%s keeps a marker:\n%s", name, text)
				}
				if !strings.Contains(text, part+" in Working with Legion\n") {
					t.Errorf("%s lost the line no marker holds:\n%s", name, text)
				}
			}
		})
	}
	if _, err := newComposer(t.TempDir(), source, ""); err == nil {
		t.Fatal("newComposer took a Review no marker names, want it refused")
	}
}

func TestAReviewsMarkerEndsItsLineInAPartTheDaemonAloneComposes(t *testing.T) {
	t.Parallel()
	if err := eachPart(func(name string, body []byte) error {
		for number, line := range strings.Split(string(body), "\n") {
			at := strings.Index(line, "<!-- review_on_github:")
			if at < 0 {
				continue
			}
			if strings.HasPrefix(name, "core/") {
				t.Errorf("roles/%s line %d marks a line for a review, which sdd would read as written", name, number+1)
			}
			ends := slices.ContainsFunc(reviews, func(review Review) bool { return strings.HasSuffix(line, reviewMarker(review)) })
			if !ends || strings.Count(line, "<!-- review_on_github:") != 1 {
				t.Errorf("roles/%s line %d holds a marker that does not end it as one Review's marker does: %q", name, number+1, line[at:])
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the embedded parts: %v", err)
	}
}
