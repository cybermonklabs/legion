package prompts

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// partSections are the sections of a role's text, in the order the assembler writes them.
var partSections = []string{"Principles", "Workflow", "Working with Legion"}

// composeRow is the parts Compose joins for a role, in the order its text joins them.
type composeRow struct {
	name   string
	role   claim.Role
	isRoot bool
	parts  []string
}

// composeRows are the texts Compose makes: each role's own parts, then the parts of a role in an
// issue, the pod part and the common part. An architect, an owner, opens with the architect's part,
// then the part for its place in the tree.
var composeRows = []composeRow{
	{"architect of a root", claim.RoleArchitect, true, []string{"architect.md", "architect-root.md", "pod.md", "common.md"}},
	{"architect of a child", claim.RoleArchitect, false, []string{"architect.md", "architect-child.md", "pod.md", "common.md"}},
	{"planner", claim.RolePlanner, false, []string{"planner.md", "pod.md", "common.md"}},
	{"implementer", claim.RoleImplementer, false, []string{"implementer.md", "pod.md", "common.md"}},
	{"tester", claim.RoleTester, false, []string{"tester.md", "pod.md", "common.md"}},
	{"reviewer", claim.RoleReviewer, false, []string{"reviewer.md", "pod.md", "common.md"}},
	{"merger", claim.RoleMerger, false, []string{"merger.md", "pod.md", "common.md"}},
}

// subOwnerRow is the parts ComposeSubOwner joins for the sub-owner of a task of role, in order.
type subOwnerRow struct {
	role  claim.Role
	parts []string
}

// subOwnerRows are the texts ComposeSubOwner makes: the task role's own parts, then the architect's
// part, which every owner joins, then the sub-owner's own part, then the pod part and the common
// part. No sub-owner joins the architect's part for a place in the tree.
var subOwnerRows = []subOwnerRow{
	{claim.RoleArchitect, []string{"architect.md", "sub-owner.md", "pod.md", "common.md"}},
	{claim.RolePlanner, []string{"planner.md", "architect.md", "sub-owner.md", "pod.md", "common.md"}},
	{claim.RoleImplementer, []string{"implementer.md", "architect.md", "sub-owner.md", "pod.md", "common.md"}},
	{claim.RoleTester, []string{"tester.md", "architect.md", "sub-owner.md", "pod.md", "common.md"}},
	{claim.RoleReviewer, []string{"reviewer.md", "architect.md", "sub-owner.md", "pod.md", "common.md"}},
}

// controllerRows are the texts ControllerPromptPaths gives for each launch: the controller's role
// part, then the common part, then the part for how it was launched. The controller works in no
// issue, so it joins no pod part.
var controllerRows = []struct {
	name     string
	headless bool
	parts    []string
}{
	{"started by the operator", false, []string{"controller.md", "common.md", "controller-interactive.md"}},
	{"launched by the daemon", true, []string{"controller.md", "common.md", "controller-headless.md"}},
}

// syntheticParts stands in for each embedded role prompt part, under its name: the part's title,
// then each of partSections under a heading, holding one line that names the part and the section.
// The pod part and the common part head their sections one level down, as the embedded ones do. The
// stand-ins hold none of Legion's words, so a test of a composition reads which parts it joins, in
// which section and in what order, and nothing of what a part says.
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

// syntheticComposer snapshots the stand-ins and assembles them as New assembles the embedded parts
// (newComposer).
func syntheticComposer(t *testing.T) (*Composer, map[string][]byte) {
	t.Helper()
	source := syntheticParts(t)
	composer, err := newComposer(t.TempDir(), source)
	if err != nil {
		t.Fatalf("snapshot and assemble the synthetic parts: %v", err)
	}
	return composer, source
}

// sectionLines are the lines of a composed text that are neither blank nor a heading, each after the
// name of the section it stands in.
func sectionLines(text string) []string {
	var lines []string
	section := ""
	for _, line := range strings.Split(text, "\n") {
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			section = heading
		} else if line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, section+": "+line)
		}
	}
	return lines
}

// checkJoins fails t unless paths names one text, made from source (syntheticParts), that opens with
// the title of the part titled, then holds in each section the line of each of parts there, in the
// order of parts, and no other line, its chunks meeting at one blank line and the text ending with
// one newline.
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
	got := sectionLines(text)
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

// A deployment-defined step reads pod guidance, its prompt file, then common guidance.
func TestADeploymentRolesStepIsThePodPartItsPromptFileThenTheCommonPart(t *testing.T) {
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

// Every composition gets common guidance; issue roles also get pod guidance. Owners get the
// architect's guidance, including sub-owners regardless of their task role, and other roles do not.
func TestEveryCompositionHasItsKindsSharedGuidance(t *testing.T) {
	t.Parallel()
	composer, _ := syntheticComposer(t)
	shared := []string{"architect.md", "pod.md", "common.md"}
	for _, row := range everyComposition() {
		t.Run(row.name, func(t *testing.T) {
			paths, err := row.compose(composer)
			if err != nil || len(paths) != 1 {
				t.Fatalf("compose = %q, %v; want one assembled text", paths, err)
			}
			body, err := os.ReadFile(paths[0])
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, line := range strings.Split(string(body), "\n") {
				for _, part := range shared {
					if strings.HasPrefix(line, part+" in ") {
						got = append(got, line)
					}
				}
			}
			parts := []string{"pod.md", "common.md"}
			switch {
			case strings.HasPrefix(row.name, "controller "):
				parts = []string{"common.md"}
			case strings.HasPrefix(row.name, "architect of "), strings.HasPrefix(row.name, "sub-owner of "):
				parts = shared
			}
			var want []string
			for _, section := range partSections {
				for _, part := range parts {
					want = append(want, part+" in "+section)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("shared guidance = %q, want %q", got, want)
			}
		})
	}
}

// Each role's text Compose gives is the parts its row of composeRows names, under the title of the
// first: each section holds each part's chunk in that order, so a part dropped, added, repeated or
// moved, or an architect's part for the other place in the tree, fails the row. Every role Compose
// takes has a row, an architect one at a root and one at a child, so a role added to Compose with no
// row fails by its name.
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

// An own part's `## In Legion` line heads no section of any composed text. The part's
// `### Principles` and `### Workflow` after it join the Principles and Workflow sections, each after
// the part's text above that line and before the pod part and the common part, as a second own part
// would, and its `## Working with Legion` holds that section's text alone.
func TestAnOwnPartsInLegionPartJoinsThePrinciplesAndWorkflowSections(t *testing.T) {
	t.Parallel()
	source := syntheticParts(t)
	own := string(claim.RoleImplementer) + ".md"
	legion := own + "'s Legion part"
	var part strings.Builder
	part.WriteString("# " + own + "\n")
	for _, section := range partSections[:workingWithLegion] {
		fmt.Fprintf(&part, "\n## %s\n\n%s in %s\n", section, own, section)
	}
	part.WriteString("\n## " + inLegion + "\n")
	for _, section := range partSections[:workingWithLegion] {
		fmt.Fprintf(&part, "\n### %s\n\n%s in %s\n", section, legion, section)
	}
	fmt.Fprintf(&part, "\n## %[1]s\n\n%[2]s in %[1]s\n", partSections[workingWithLegion], own)
	source[own] = []byte(part.String())
	composer, err := newComposer(t.TempDir(), source)
	if err != nil {
		t.Fatalf("snapshot and assemble the parts: %v", err)
	}
	for _, row := range everyComposition() {
		paths, err := row.compose(composer)
		if err != nil || len(paths) != 1 {
			t.Fatalf("compose the %s = %q, %v; want one assembled text", row.name, paths, err)
		}
		body, err := os.ReadFile(paths[0])
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(body), "\n")
		for _, heading := range []string{"## " + inLegion, "### Principles", "### Workflow"} {
			if slices.Contains(lines, heading) {
				t.Errorf("the %s's text holds the line %q", row.name, heading)
			}
		}
		if row.name != string(claim.RoleImplementer) {
			continue
		}
		var want []string
		for i, section := range partSections {
			want = append(want, section+": "+own+" in "+section)
			if i != workingWithLegion {
				want = append(want, section+": "+legion+" in "+section)
			}
			want = append(want, section+": "+podPart+" in "+section, section+": "+commonPart+" in "+section)
		}
		if got := sectionLines(string(body)); !slices.Equal(got, want) {
			t.Errorf("the %s's text holds, by section:\n\t%s\nwant:\n\t%s", row.name, strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
		}
	}
}

// The text of the sub-owner of a task is the parts its row of subOwnerRows names, under the
// sub-owner's own title: its task role's own parts, then the architect's part whatever that role,
// then the sub-owner's part, then the pod part and the common part. Every role subOwnerRoles names
// has a row, so a sub-owner's role added there with no row fails by its name.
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

// The controller's text is its role part, then the common part, then the part for how this
// controller was launched: in the operator's terminal by `legion controller start`, or headless in a
// pod or tmux pane the daemon launched.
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

// Every selected part must be embedded, nonblank and snapshotted unchanged by New.
func TestEveryRoleHasThePartsItJoins(t *testing.T) {
	t.Parallel()
	composer, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	holdsText := make(map[string]bool)
	if err := eachPart(func(name string, body []byte) error {
		holdsText[name] = strings.TrimSpace(string(body)) != ""
		snapshot, err := os.ReadFile(composer.Part(name))
		if err != nil || !slices.Equal(snapshot, body) {
			t.Errorf("the snapshot's %s differs from the embedded part: %v", name, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the embedded parts: %v", err)
	}
	joined := make(map[string]bool)
	for _, role := range claim.Roles {
		joined[string(role)+".md"] = true
	}
	for _, row := range composeRows {
		for _, part := range row.parts {
			joined[part] = true
		}
	}
	for _, row := range subOwnerRows {
		for _, part := range row.parts {
			joined[part] = true
		}
	}
	for _, row := range controllerRows {
		for _, part := range row.parts {
			joined[part] = true
		}
	}
	for _, part := range slices.Sorted(maps.Keys(joined)) {
		if !holdsText[part] {
			t.Errorf("roles/%s is not embedded, or is blank", part)
		}
	}
}

// Parts need heading titles for assembly and one trailing newline for readers that join raw parts.
func TestEveryPartStartsWithAHeadingAndEndsWithOneNewline(t *testing.T) {
	t.Parallel()
	if err := eachPart(func(name string, body []byte) error {
		text := string(body)
		if !strings.HasPrefix(text, "#") {
			t.Errorf("roles/%s does not start with a heading", name)
		}
		if !strings.HasSuffix(text, "\n") || strings.HasSuffix(text, "\n\n") {
			t.Errorf("roles/%s does not end with exactly one newline", name)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the embedded parts: %v", err)
	}
}
