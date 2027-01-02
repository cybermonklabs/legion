package pmdoc

import "testing"

func headingTitlesIn(tree *Node) []string {
	var titles []string
	for _, child := range tree.Children {
		if child.Type == "heading" {
			titles = append(titles, TextContent(child))
		}
	}
	return titles
}

func TestTheZeroValidDocumentRefusesTheBlockAndTableOperations(t *testing.T) {
	t.Parallel()
	zero := ValidDocument{}
	for _, test := range []struct {
		name string
		got  func() error
	}{
		{"MoveBlock", func() error { _, err := zero.MoveBlock("b", Range{}, true, nil); return err }},
		{"FindHeading", func() error { _, err := zero.FindHeading("title", nil); return err }},
		{"DeleteTableRow", func() error { _, err := zero.DeleteTableRow("b", 0); return err }},
		{"DeleteTableColumn", func() error { _, err := zero.DeleteTableColumn("b", 0); return err }},
		{"TableRowMarks", func() error { _, err := zero.TableRowMarks("b", 0); return err }},
		{"TableColumnMarks", func() error { _, err := zero.TableColumnMarks("b", 0); return err }},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := test.got(); !isSchemaRefusal(got, test.name+" wants a document") {
				t.Fatalf("the zero ValidDocument's %s = %v, want the wants-a-document refusal", test.name, got)
			}
		})
	}
}
