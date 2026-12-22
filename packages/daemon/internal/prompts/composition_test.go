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

// partSections are the headings each stand-in part holds (syntheticParts): the headings the role
// files hold, which no composition reads.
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
// then the part for its place in the tree and the architect operations.
var composeRows = []composeRow{
	{"architect of a root", claim.RoleArchitect, true, []string{"architect.md", "architect-root.md", "architect-operations.md", "pod.md", "common.md"}},
	{"architect of a child", claim.RoleArchitect, false, []string{"architect.md", "architect-child.md", "architect-operations.md", "pod.md", "common.md"}},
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
// part and operations, then the sub-owner's own part, then the pod part and the common part.
// No sub-owner joins the architect's part for a place in the tree.
var subOwnerRows = []subOwnerRow{
	{claim.RoleArchitect, []string{"architect.md", "architect-operations.md", "sub-owner.md", "pod.md", "common.md"}},
	{claim.RolePlanner, []string{"planner.md", "architect.md", "architect-operations.md", "sub-owner.md", "pod.md", "common.md"}},
	{claim.RoleImplementer, []string{"implementer.md", "architect.md", "architect-operations.md", "sub-owner.md", "pod.md", "common.md"}},
	{claim.RoleTester, []string{"tester.md", "architect.md", "architect-operations.md", "sub-owner.md", "pod.md", "common.md"}},
	{claim.RoleReviewer, []string{"reviewer.md", "architect.md", "architect-operations.md", "sub-owner.md", "pod.md", "common.md"}},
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
// stand-ins hold none of Legion's words, so a test of a composition reads which parts it joins and
// in what order, and nothing of what a part says; and they hold headings, so a composition that
// read one and moved a line fails.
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
	composer, err := newComposer(t.TempDir(), source, ReviewApprove)
	if err != nil {
		t.Fatalf("snapshot and assemble the synthetic parts: %v", err)
	}
	return composer, source
}

// checkJoins fails t unless paths names one text, made from source (syntheticParts), that is each of
// parts whole, in the order of parts, with one blank line between two of them and one newline at
// its end.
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

// Each role's text Compose gives is the parts its row of composeRows names, each whole and in that
// order, so a part dropped, added, repeated or moved, or an architect's part for the other place in
// the tree, fails the row. Every role Compose takes has a row, an architect one at a root and one
// at a child, so a role added to Compose with no row fails by its name.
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

func TestAnArchitectsReplacedTextKeepsItsOperationsPart(t *testing.T) {
	t.Parallel()
	composer, source := syntheticComposer(t)
	for _, row := range []struct {
		role  claim.Role
		parts []string
	}{
		{claim.RoleArchitect, []string{"architect-operations.md", "pod.md", "common.md"}},
		{claim.RolePlanner, []string{"pod.md", "common.md"}},
	} {
		t.Run(string(row.role), func(t *testing.T) {
			parts, err := composer.ComposeReplaced(row.role)
			checkJoins(t, source, parts.RolePromptPaths, err, row.parts)
		})
	}
}

// The text of the sub-owner of a task is the parts its row of subOwnerRows names, each whole: its
// task role's own parts, then the architect's part and operations, then the sub-owner's part,
// the pod part and the common part. A role added to subOwnerRoles with no row fails by its name.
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

// The controller's text is its role part, then the common part, then the part for how this
// controller was launched: in the operator's terminal by `legion controller start`, or headless in a
// pod or tmux pane the daemon launched.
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

// Every selected part must be embedded, nonblank and snapshotted by New as ReviewApprove reads it.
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
		if err != nil || !slices.Equal(snapshot, forReview(body, ReviewApprove)) {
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

// Each part opens with its heading, so that a text that joins it reads it under its own title, and
// ends with one newline, so that joined to the next part with one newline more the two meet at one
// blank line.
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

// reviewMarker is the marker that ends a line of a part that is in review's texts alone (Review).
func reviewMarker(review Review) string {
	return string(reviewMarkerStart) + string(review) + string(reviewMarkerEnd)
}

// A line of a part that ends with a Review's marker (reviewMarker) is in that Review's texts alone,
// without its marker, and every other line is in each Review's: in the whole text Compose gives, in
// a sub-owner's text, in the text a `mode: replace` launch keeps (ComposeReplaced) and in the
// snapshot of the pod part a deployment role's step reads (ComposeStep). The stand-ins mark one line
// of the reviewer's own part, one of the merger's and one of the pod part for each Review, in two
// sections; nothing of Legion's words is read. A Review no marker can name is refused.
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

// A Review's marker ends its line and names a Review: forReview reads a marker at a line's end
// alone, so one anywhere else would reach the agent unread.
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
