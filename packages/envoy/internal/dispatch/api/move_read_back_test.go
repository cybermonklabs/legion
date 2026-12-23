package api

import (
	"strings"
	"testing"
)

// A move of one of the document's own blocks to beside a block inside a typed block, a list item
// or a quote lands it inside that parent, under the id it had. The read-back of that move names no
// block removed: the document still holds the moved block, and a read-back that says it removed it
// tells the caller its text is gone, so the caller may write it again and hold it twice. The
// read-back names the moved block as moved into the parent, by the parent's type and id, never as
// removed or emptied, since the document holds it, and shows the parent the block landed in,
// holding it (INFRA-6228 R3, INFRA-4345 R13).
// If this test fails because it is brittle, delete it.
func TestTheReadBackOfAMoveIntoAParentNamesNoBlockRemoved(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, spec, anchor, holds string
		// parent is the type of the block the moved paragraph lands in, as the read-back names it.
		parent string
	}{
		{
			name: "into a requirement", spec: "Moved.\n\n:::requirement{#r1}\nThe read succeeds.\n:::\n\nAfter.\n",
			anchor: "The read succeeds.", holds: ":::requirement{#r1}\nThe read succeeds.\n\nMoved.\n:::", parent: "requirement",
		},
		{
			name: "into a list item", spec: "Moved.\n\n- Parent\n- Other\n\nAfter.\n",
			anchor: "Parent", holds: "- Parent\n\n  Moved.", parent: "list_item",
		},
		{
			name: "into a quote", spec: "Moved.\n\n> Quoted.\n\nAfter.\n",
			anchor: "Quoted.", holds: "> Quoted.\n>\n> Moved.", parent: "blockquote",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := newTestHandler(t)
			issue := createInteractionIssue(t, handler, "MOVE", "Move read-back", test.spec)
			moved := paragraphIDOf(t, handler, issue.PrimaryArtifactID, "Moved.")
			edited := applyEdit(t, handler, issue.PrimaryArtifactID, map[string]any{
				"ops": []map[string]any{{"op": "move", "block": moved, "after": test.anchor}},
			})
			if got := paragraphIDOf(t, handler, issue.PrimaryArtifactID, "Moved."); got != moved {
				t.Fatalf("the moved paragraph's id after the move = %q, want %q kept", got, moved)
			}
			if markdown := documentMarkdown(t, handler, issue.PrimaryArtifactID); !strings.Contains(markdown, test.holds) {
				t.Fatalf("document after the move = %q, want it to hold %q", markdown, test.holds)
			}
			// The read-back is its entries one blank line apart, and a line naming a block opens with
			// the block's id and type. The moved paragraph is named as moved into the block it landed
			// in, by that block's type and id, and never as removed or emptied: the document holds it.
			into := moved + " paragraph: moved into " + test.parent + " "
			named := false
			for _, entry := range strings.Split(edited.Written, "\n\n") {
				if entry == moved+" paragraph: removed" || entry == moved+" paragraph: emptied" {
					t.Fatalf("written = %q, want no line naming the moved paragraph %s removed or emptied: the document holds it", edited.Written, moved)
				}
				if id, ok := strings.CutPrefix(entry, into); ok && id != "" && !strings.ContainsAny(id, " \n") {
					named = true
				}
			}
			if !named {
				t.Fatalf("written = %q, want the line %q naming the block it landed in by its id", edited.Written, into+"<id>")
			}
			if !strings.Contains(edited.Written, test.holds) {
				t.Fatalf("written = %q, want the parent the block landed in, holding it: %q", edited.Written, test.holds)
			}
		})
	}
}
