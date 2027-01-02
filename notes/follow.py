import re
R = "/legion/scratch/tmp/wr/m/packages/envoy/"; D = R + "internal/dispatch/docs/"
def edit(path, pairs):
    s = open(path).read()
    for a, b in pairs:
        assert s.count(a) == 1, (path, s.count(a), a); s = s.replace(a, b)
    open(path, "w").write(s)
edit(D + "tree.go", [("if tooMany(joined) {", "if !parks(joined) && tooMany(joined) {")])
p = D + "preloaded_edit_test.go"; s = open(p).read()
m = re.search(r"(?ms)^func TestACopyJoinsDeletedTextOnlyWhereItStillHoldsTooManyItems\(.*?^}\n\n", s); assert m
open(p, "w").write(s[:m.start()] + s[m.end():]); test = m.group(0)
for a, b in (
("""	for _, row := range []struct {
		name        string
		limit, want int
	}{
		{"its clone fits", cloned.StructCount(), cloned.StructCount()},
		{"its clone holds one item too many", cloned.StructCount() - 1, merged.StructCount()},
	} {
		joined := joinedCopy(typed, func(""", """	behind := crdt.New()
	later := behind.GetText("keystrokes")
	docspeer.Transact(behind, func(txn *crdt.Transaction) { later.Insert(txn, 0, "missing", nil) })
	waits := typed.Clone()
	if err := crdt.ApplyUpdateV1(waits, docspeer.Transact(behind, func(txn *crdt.Transaction) { later.Insert(txn, later.Len(), "waits", nil) }), nil); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name        string
		doc         *crdt.Doc
		limit, want int
	}{
		{"its clone fits", typed, cloned.StructCount(), cloned.StructCount()},
		{"its clone holds one item too many", typed, cloned.StructCount() - 1, merged.StructCount()},
		{"an update in its clone waits for a missing one", waits, waits.StructCount() - 1, waits.StructCount()},
	} {
		joined := joinedCopy(row.doc, func("""),
("""			t.Errorf("where %s, the copy reads %q, want %q", row.name, got, want)
		}
""", """			t.Errorf("where %s, the copy reads %q, want %q", row.name, got, want)
		}
		if parks(joined) != parks(row.doc) {
			t.Errorf("where %s, an update waits in the copy: %t, want %t", row.name, parks(joined), parks(row.doc))
		}
""")):
    assert test.count(a) == 1, a; test = test.replace(a, b)
a = "func TestAReadPointAndForkHoldWhatACommitParked("
edit(D + "document_copy_test.go", [(a, test + a)])
s = open(D + "document_copy_test.go").read()
if "docs/docspeer" not in s:
    a = '	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"\n'; assert s.count(a) == 1
    open(D + "document_copy_test.go", "w").write(s.replace(a, '	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"\n' + a))
edit(R + "ARCHITECTURE.md", [("  Where the history holds such an update, or the clone", "  Where the history holds an update that waits for a missing one, or the clone")])
edit(R + "ARCHITECTURE.md", [("  Where the clone still holds too many items, its deleted text is joined too (`joinedCopy`).\n", "  Where the clone still holds too many items and no update in it waits for a missing one, its deleted text is joined too (`joinedCopy`).\n")])
