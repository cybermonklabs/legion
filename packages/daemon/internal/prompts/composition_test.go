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
	{"architect of a root", claim.RoleArchitect, true, []string{"architect.md", "architect-root.md", "pod.md", "common.md"}},
	{"architect of a child", claim.RoleArchitect, false, []string{"architect.md", "architect-child.md", "pod.md", "common.md"}},
	{"planner", claim.RolePlanner, false, []string{"planner.md", "pod.md", "common.md"}},
	{"implementer", claim.RoleImplementer, false, []string{"implementer.md", "pod.md", "common.md"}},
	{"tester", claim.RoleTester, false, []string{"tester.md", "pod.md", "common.md"}},
	{"reviewer", claim.RoleReviewer, false, []string{"reviewer.md", "pod.md", "common.md"}},
	{"merger", claim.RoleMerger, false, []string{"merger.md", "pod.md", "common.md"}},
}

type subOwnerRow struct {
	role  claim.Role
	parts []string
}

var subOwnerRows = []subOwnerRow{
	{claim.RoleArchitect, []string{"architect.md", "sub-owner.md", "pod.md", "common.md"}},
	{claim.RolePlanner, []string{"planner.md", "architect.md", "sub-owner.md", "pod.md", "common.md"}},
	{claim.RoleImplementer, []string{"implementer.md", "architect.md", "sub-owner.md", "pod.md", "common.md"}},
	{claim.RoleTester, []string{"tester.md", "architect.md", "sub-owner.md", "pod.md", "common.md"}},
	{claim.RoleReviewer, []string{"reviewer.md", "architect.md", "sub-owner.md", "pod.md", "common.md"}},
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
	composer, err := newComposer(t.TempDir(), source, ReviewApprove)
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

func TestAPlanRolesStepIsThePodPartItsPromptFileThenTheCommonPart(t *testing.T) {
	t.Parallel()
	composer, source := syntheticComposer(t)
	promptFile := filepath.Join(t.TempDir(), "checker.md")
	want := []string{
		filepath.Join(composer.dir, "pod.md"),
		promptFile,
		filepath.Join(composer.dir, "common.md"),
	}
	if got := composer.ComposeStep(promptFile).RolePromptPaths; !slices.Equal(got, want) {
		t.Fatalf("ComposeStep = %q, want %q", got, want)
	}
	for _, part := range []string{"pod.md", "common.md"} {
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
			checkJoins(t, source, parts.RolePromptPaths, err, row.parts)
		})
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
			checkJoins(t, source, parts.RolePromptPaths, err, row.parts)
		})
	}
}

func TestTheControllersTextIsItsRolePartTheCommonPartThenItsLaunchsPart(t *testing.T) {
	t.Parallel()
	composer, source := syntheticComposer(t)
	for _, row := range controllerRows {
		t.Run(row.name, func(t *testing.T) {
			paths, err := composer.ControllerPromptPaths(row.headless)
			checkJoins(t, source, paths, err, row.parts)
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
	for _, review := range reviews {
		t.Run(string(review), func(t *testing.T) {
			composer, err := newComposer(t.TempDir(), source, review)
			if err != nil {
				t.Fatalf("newComposer: %v", err)
			}
			reviewer, err := composer.Compose(claim.RoleReviewer, false)
			merger, mergerErr := composer.Compose(claim.RoleMerger, false)
			subOwner, subOwnerErr := composer.ComposeSubOwner(claim.RoleReviewer)
			replaced, replacedErr := composer.ComposeReplaced(claim.RoleReviewer)
			for _, text := range []struct{ name, part, body string }{
				{"the reviewer's text", "reviewer.md", read(t, reviewer.RolePromptPaths, err)},
				{"the merger's text", "merger.md", read(t, merger.RolePromptPaths, mergerErr)},
				{"a reviewer sub-owner's text", "reviewer.md", read(t, subOwner.RolePromptPaths, subOwnerErr)},
				{"a replaced reviewer's text", podPart, read(t, replaced.RolePromptPaths, replacedErr)},
				{"a deployment step's pod part", podPart, read(t, composer.ComposeStep(filepath.Join(t.TempDir(), "checker.md")).RolePromptPaths[:1], nil)},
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
	if _, err := newComposer(t.TempDir(), source, ""); err == nil {
		t.Fatal("newComposer took a Review no marker names, want it refused")
	}
}

func TestAReviewsMarkerEndsItsLine(t *testing.T) {
	t.Parallel()
	if err := eachPart(func(name string, body []byte) error {
		for number, line := range strings.Split(string(body), "\n") {
			at := strings.Index(line, "<!-- review_on_github:")
			if at < 0 {
				continue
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
