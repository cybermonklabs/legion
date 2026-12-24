"""make_v12a.py <worktree> <outdir>: write worker v12a's c-list-api controls, one patch each of the
product code at the worktree's HEAD, and v12a.tsv naming each control's package, its test names and
what it removes. Every replacement must match exactly once in its file."""
import difflib
import pathlib
import sys

root, out = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
out.mkdir(parents=True, exist_ok=True)
R = "packages/envoy/internal/dispatch/refs/"
PKG = "./internal/dispatch/refs/"
PAGES = "TestReferencedByPagesJoinToEachSurfacesRowsOfTheWholeRead"
PRIV = "TestReferencedByPagesAndCountLeaveOutAProjectTheReaderMayNotRead"
FOOT_PRIV = "TestReferencedByFootnoteDocumentsLeaveOutAProjectTheReaderMayNotRead"
FOOT = "TestReferencedByFootnoteDocumentsAreTheWholeReadsFirstSixteen"
rows = []


def control(name, edits, tests, removes):
    texts = {}
    for path, old, new in edits:
        text = texts.get(path, (root / R / path).read_text())
        assert text.count(old) == 1, (name, path, text.count(old), old[:90])
        texts[path] = text.replace(old, new, 1)
    diff = ""
    for path, changed in texts.items():
        original = (root / R / path).read_text()
        diff += "".join(difflib.unified_diff(original.splitlines(True), changed.splitlines(True), "a/" + R + path, "b/" + R + path))
    (out / f"{name}.patch").write_text(diff)
    rows.append("\t".join([name, PKG, "|".join(tests), removes]))


ITEM_PAGE = '\t\towners, rule := itemRule(kind, "source_item", seen, viewer)\n'
ITEM_COUNT = '\t\towners, rule := itemRule(kind, "t", seen, viewer)\n'
for item in ["Ask", "Comment", "Message"]:
    for read, old, alias in [("page", ITEM_PAGE, "source_item"), ("count", ITEM_COUNT, "t")]:
        control(f"{read}-item-block-unreserved-{item.lower()}", [("source_access.go", old, old +
                f'\t\tif kind == Item{item} {{\n\t\t\towners, rule = "", everyRowTrue\n\t\t\tif viewer != nil {{\n'
                f'\t\t\t\towners, rule = itemReadable(kind, "{alias}", viewer())\n\t\t\t}}\n\t\t}}\n')],
                [PAGES], f"the {'paged read' if read == 'page' else 'count'} holds a block of a {item.lower()} to its "
                f"{item.lower()}'s project and party rule alone, not to the {item.lower()}'s own reservation")

for kind in ["component", "lens", "risk", "constraint"]:
    control(f"page-kind-{kind}", [("source_access.go", "\tfor _, kind := range VisibilityKinds() {\n",
            "\tfor _, kind := range VisibilityKinds() {\n\t\tif kind == \"" + kind + "\" {\n\t\t\tsql.WriteString(`\n\t\t\twhen '" + kind +
            "' then true`)\n\t\t\tcontinue\n\t\t}\n")], [PRIV], f"the paged read's rule of a {kind} source is true")
control("count-kind-component", [("source_access.go", 'accessOf("component", seen, viewer)', 'accessOf("component", seen, nil)')],
        [PRIV], "the count's rule of a component source is dropped")
STORE_COUNT = "\t\treturn test + `)` + accessOf(kind, seen, viewer)\n"
for kind, name in [("KindLens", "lens"), ("KindRisk", "risk"), ("KindConstraint", "constraint")]:
    control(f"count-kind-{name}", [("source_access.go", STORE_COUNT,
            f"\t\tif kind == graphstore.{kind} {{\n\t\t\tviewer = nil\n\t\t}}\n" + STORE_COUNT)],
            [PRIV], f"the count's rule of a {name} source is dropped")

GATE = '\t\tsource += ` and ` + gatedEnd("g.from_kind", from, false, seen)\n'


def gate(kind, page):
    test = "len(query.onlyEdges) > 0" if page else "len(query.onlyEdges) == 0 && query.viewer == nil"
    return (f"\t\tif {test} {{\n\t\t\tsource += ` and (` + graphstore.AddressKindSQL(\"g.from_kind\", from) + ` = '{kind}' or ` + "
            f"gatedEnd(\"g.from_kind\", from, false, seen) + `)`\n\t\t}} else {{\n\t" + GATE + "\t\t}\n")


HELD = '\treturn where + ` and ` + VisibleKindRow(kind, "held", "$4")\n'
CONSTRAINT_HELD = '`+VisibleKindRow(graphstore.KindConstraint, "held", "$4"),'
for kind, constant in [("lens", "KindLens"), ("constraint", "KindConstraint"), ("lens_block", "KindLensBlock"), ("risk", "KindRisk")]:
    if kind == "constraint":
        loader = ("catalogue_nodes.go", CONSTRAINT_HELD, '(`+VisibleKindRow(graphstore.KindConstraint, "held", "$4")+` or true)`,')
    else:
        loader = ("reasoning_nodes.go", HELD, f"\tif kind == graphstore.{constant} {{\n\t\treturn where + ` and (` + "
                  f'VisibleKindRow(kind, "held", "$4") + ` or true)`\n\t}}\n' + HELD)
    control(f"page-row-unreserved-{kind}", [("graph.go", GATE, gate(kind, True)), loader], [PAGES],
            f"the paged read answers a {kind} reserved for its author to every reader")
    control(f"count-row-unreserved-{kind}", [("graph.go", GATE, gate(kind, False))], [PAGES],
            f"the count counts a {kind} reserved for its author for every reader")

control("page-more-from-withheld", [("referenced_by.go",
        "\tif err := withholdUnreadNames(ctx, q, who, query.Viewer, &page); err != nil {\n",
        "\tif at == end {\n\t\tfor index := range walk.candidates {\n\t\t\tif walk.checked[index] && len(walk.rows[index]) == 0 {\n"
        "\t\t\t\tpage.More = true\n\t\t\t}\n\t\t}\n\t}\n"
        "\tif err := withholdUnreadNames(ctx, q, who, query.Viewer, &page); err != nil {\n")],
        [PRIV], "a page that ends at the list's last readable row says a row follows from a withheld candidate")

NAMES_VISIBLE = '` and ` + VisibleEnd(AnyKind, "n.kind", "n.id", false, "$3")'
for kind in ["comment", "ask", "message", "artifact", "component", "lens"]:
    control(f"names-unreserved-{kind}", [("referenced_by.go", NAMES_VISIBLE,
            f"` and (n.kind = '{kind}' or ` + VisibleEnd(AnyKind, \"n.kind\", \"n.id\", false, \"$3\") + `)`")],
            [PAGES], f"a page names a {kind} parent without the {kind}'s own reservation")
NAMES_READABLE = '\treadable := sourceReadable("n.kind", "n.id", "$3", readerArgument(binder(&args), viewer)) +\n'
for item in ["Ask", "Comment", "Message"]:
    control(f"names-unreserved-{item.lower()}_block", [("referenced_by.go", NAMES_READABLE,
            "\treader := readerArgument(binder(&args), viewer)\n\tunreserved := everyRowTrue\n\tif reader != nil {\n"
            f"\t\ttables, _ := Item{item}.tables()\n\t\towners, rule := itemReadable(Item{item}, \"source_item\", reader())\n"
            "\t\tunreserved = `exists (select 1 from ` + tables.blocks + ` source_block join ` + tables.items + "
            "` source_item on source_item.id = source_block.` + tables.item + owners + ` where source_block.node_id = n.id and ` + rule + ` offset 0)`\n"
            f"\t}}\n\treadable := `(case when n.kind = '{item.lower()}_block' then ` + unreserved + ` else ` + "
            "sourceReadable(\"n.kind\", \"n.id\", \"$3\", reader) + ` end)` +\n")],
            [PAGES], f"a page names a block of a {item.lower()} without the {item.lower()}'s reservation")
control("names-unreserved-block", [("referenced_by.go", NAMES_READABLE,
        "\treader := readerArgument(binder(&args), viewer)\n"
        "\tunreserved := `exists (select 1 from document_blocks source_block join artifacts source_document on source_document.id = "
        "source_block.artifact_id where source_block.node_id = n.id` + documentAccess(\"source_document\", reader) + `)`\n"
        "\treadable := `(case when n.kind = 'block' then ` + unreserved + ` else ` + "
        "sourceReadable(\"n.kind\", \"n.id\", \"$3\", reader) + ` end)` +\n")],
        [PAGES], "a page names a document's block without its document's own reservation")

for read, old, alias in [("page", ITEM_PAGE, "source_item"), ("count", ITEM_COUNT, "t")]:
    control(f"{read}-conversation-comment-block", [("source_access.go", old, old +
            "\t\tif kind == ItemComment && viewer != nil {\n\t\t\trule = `(owner_document.session_id is not null or ` + rule + `)`\n\t\t}\n")],
            [PRIV], f"the {'paged read' if read == 'page' else 'count'} holds a comment's block on a conversation file of no project "
            "to its block kind alone")

control("footnote-unread-document", [("referenced_by.go",
        "checked.onlyEdges, checked.viewer, checked.blocks = only, &query.Viewer, scope",
        "checked.onlyEdges, checked.viewer, checked.blocks = only, &model.Viewer{All: true}, scope")],
        [FOOT_PRIV], "the footnote read places a footnote for a document of a project the reader may not read")

UNRESERVED_FLAG = ("source_access.go", "const everyRowTrue = `true`\n", "const everyRowTrue = `true`\n\nvar documentsUnreserved bool\n")
DOCUMENT_RULE = ("source_access.go", "\trule := VisibleKind(graphstore.KindArtifact, alias+`.ref_key`, seen)\n",
                 "\trule := VisibleKind(graphstore.KindArtifact, alias+`.ref_key`, seen)\n\tif documentsUnreserved {\n\t\trule = everyRowTrue\n\t}\n")
control("page-document-block-unreserved", [UNRESERVED_FLAG, DOCUMENT_RULE, ("referenced_by.go",
        "\tedges, err := resolveEdges(w.ctx, w.q, w.who, Query{\n",
        "\tdocumentsUnreserved = true\n\tdefer func() { documentsUnreserved = false }()\n\tedges, err := resolveEdges(w.ctx, w.q, w.who, Query{\n")],
        [PAGES], "the paged read holds a document's block to its document's project alone, not to its own reservation")
control("footnote-document-block-unreserved", [UNRESERVED_FLAG, DOCUMENT_RULE, ("referenced_by.go",
        "\t\tedges, err := Edges(ctx, q, who, checked)\n",
        "\t\tdocumentsUnreserved = true\n\t\tedges, err := Edges(ctx, q, who, checked)\n\t\tdocumentsUnreserved = false\n")],
        [FOOT], "the footnote read holds a document's block to its document's project alone, not to its own reservation")
control("count-document-block-unreserved", [("source_access.go",
        'loaderVisible(BlockNodeKind, "x.node_id", seen) + ` and ` + documentReadable("source_document", seen, viewer) + ` offset 0)`',
        'loaderVisible(BlockNodeKind, "x.node_id", seen) + documentAccess("source_document", viewer) + `)`')],
        [PAGES],
        "the count holds a document's block to its document's project alone, not to its own reservation")

(out / "v12a.tsv").write_text("\n".join(rows) + "\n")
print(len(rows), "controls written to", out)
