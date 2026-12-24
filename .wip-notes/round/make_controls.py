"""make_controls.py <worktree> <outdir>: write one patch per control of c-list-api, each a single
change to the product code at the worktree's HEAD, and controls.tsv naming each control's package,
its test names and what it removes. Every replacement must match exactly once."""
import difflib
import pathlib
import sys

root, out = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
out.mkdir(parents=True, exist_ok=True)
R = "packages/envoy/internal/dispatch/refs/"
A = "packages/envoy/internal/dispatch/api/"
PRIV_REFS = "TestReferencedByPagesAndCountLeaveOutAProjectTheReaderMayNotRead"
rows = []


def control(name, path, old, new, package, tests, removes):
    text = (root / path).read_text()
    assert text.count(old) == 1, (name, path, text.count(old), old[:90])
    changed = text.replace(old, new, 1)
    diff = "".join(difflib.unified_diff(text.splitlines(True), changed.splitlines(True), "a/" + path, "b/" + path))
    (out / f"{name}.patch").write_text(diff)
    rows.append("\t".join([name, package, "|".join(tests), removes]))


control("tiebreak", R + "referenced_by.go",
        "order by created_at desc, kind, from_kind, from_id`",
        "order by created_at desc, kind, from_kind, from_id desc`",
        "./internal/dispatch/refs/", ["TestReferencedByPageBreaksTiesInTodaysOrder"],
        "the paged read orders tied links by from_id descending, not as today's read")
control("v1-from-page", A + "references.go",
        "\t\tlisted, edges = read, read.edges\n",
        "\t\tlisted, edges = read, read.edges\n\t\tif query.Direction == \"in\" && query.Kind == \"issue\" && len(edges) > 20 {\n\t\t\tedges = edges[:20]\n\t\t}\n",
        "./internal/dispatch/api/", ["TestReferencesWithoutTheNewRouteAnswerAsTheBase"],
        "GET /api/v1/references on an issue answers the new read's first page of 20 rows")
control("page-no-project-rule", R + "graph.go",
        "sourceReadable(\"e.other_kind\", \"e.other_id\", seen, readerArgument(bind, *query.viewer))",
        "sourceReadable(\"e.other_kind\", \"e.other_id\", seen, nil)",
        "./internal/dispatch/refs/", [PRIV_REFS],
        "the paged read's rows skip every source's project and conversation rule")
control("count-no-project-rule", R + "referenced_by.go",
        "viewer := readerArgument(bind, query.Viewer)",
        "viewer := readerArgument(bind, model.Viewer{All: true})",
        "./internal/dispatch/refs/", [PRIV_REFS],
        "the count skips every source's project and conversation rule")

for kind in ["issue", "artifact", "ask", "comment", "message", "ask_block", "comment_block", "message_block"]:
    control(f"page-kind-{kind}", R + "source_access.go",
            "\tfor _, kind := range VisibilityKinds() {\n",
            "\tfor _, kind := range VisibilityKinds() {\n\t\tif kind == \"" + kind + "\" {\n\t\t\tsql.WriteString(`\n\t\t\twhen '" + kind + "' then true`)\n\t\t\tcontinue\n\t\t}\n",
            "./internal/dispatch/refs/", [PRIV_REFS], f"the paged read's rule of a {kind} source is true")

count_kind = {
    "issue": ("accessOf(graphstore.KindIssue, seen, viewer)", "accessOf(graphstore.KindIssue, seen, nil)"),
    "artifact": ("documentAccess(\"x\", viewer)", "documentAccess(\"x\", nil)"),
}
for kind, (old, new) in count_kind.items():
    control(f"count-kind-{kind}", R + "source_access.go", old, new,
            "./internal/dispatch/refs/", [PRIV_REFS], f"the count's rule of a {kind} source is dropped")
for item in ["Ask", "Comment", "Message"]:
    control(f"count-kind-{item.lower()}", R + "source_access.go",
            "\t\tif viewer != nil {\n\t\t\towners, rule = itemReadable(kind, \"x\", viewer())",
            f"\t\tif viewer != nil && kind != Item{item} {{\n\t\t\towners, rule = itemReadable(kind, \"x\", viewer())",
            "./internal/dispatch/refs/", [PRIV_REFS], f"the count's project rule of a {item.lower()} source is dropped")
    control(f"count-kind-{item.lower()}_block", R + "source_access.go",
            "\t\towners, rule := itemRule(kind, \"t\", seen, viewer)",
            f"\t\tcounted := viewer\n\t\tif kind == Item{item} {{\n\t\t\tcounted = nil\n\t\t}}\n\t\towners, rule := itemRule(kind, \"t\", seen, counted)",
            "./internal/dispatch/refs/", [PRIV_REFS], f"the count's project rule of a block of a {item.lower()} is dropped")

NAMES_REFS = ["TestReferencedByPagesJoinToEachSurfacesRowsOfTheWholeRead"]
control("names-not-held", R + "referenced_by.go",
        "\tif err := withholdUnreadNames(ctx, q, who, query.Viewer, &page); err != nil {",
        "\tif err := error(nil); err != nil {",
        "./internal/dispatch/refs/", NAMES_REFS + [PRIV_REFS], "a page holds none of the names it answers to the reader")
control("names-no-reservation", R + "referenced_by.go",
        "readerArgument(binder(&args), viewer)) +\n\t\t` and ` + VisibleEnd(AnyKind, \"n.kind\", \"n.id\", false, \"$3\")",
        "readerArgument(binder(&args), viewer))",
        "./internal/dispatch/refs/", NAMES_REFS, "a page's names skip their own reservation")
control("names-no-project", R + "referenced_by.go",
        "sourceReadable(\"n.kind\", \"n.id\", \"$3\", readerArgument(binder(&args), viewer))",
        "sourceReadable(\"n.kind\", \"n.id\", \"$3\", nil)",
        "./internal/dispatch/refs/", [PRIV_REFS], "a page's names skip their project and conversation rule")
control("document-block-unreserved", R + "source_access.go",
        "\trule := VisibleKind(graphstore.KindArtifact, alias+`.ref_key`, seen)\n",
        "\trule := `true`\n",
        "./internal/dispatch/refs/", NAMES_REFS + ["TestReferencedByCountIsTheRowsItsPagesHold", "TestReferencedByFootnoteDocumentsAreTheWholeReadsFirstSixteen"],
        "a document's block is not held to its document's own reservation")
control("all-viewer-item-unreserved", R + "source_access.go",
        "\trule = itemVisible(kind, item, seen)\n\tif viewer != nil {",
        "\trule = `true`\n\tif viewer != nil {\n\t\trule = itemVisible(kind, item, seen)",
        "./internal/dispatch/refs/", NAMES_REFS, "a reader who sees every row is not held to an item's reservation")
control("snapshot-viewer-outside", A + "reference_rows.go",
        "held, viewer, err := snapshotViewerOf(ctx, tx)",
        "held, viewer, err := snapshotViewerOf(ctx, s.deps.Store.Pool)",
        "./internal/dispatch/api/", ["TestReferencedByRoutesHoldTheirRowsToTheGrantsOfTheirOwnSnapshot"],
        "the routes read the reader's viewer outside the snapshot of their rows")
control("count-own-transaction", R + "referenced_by.go",
        "_, inTransaction := q.(pgx.Tx)",
        "_, inTransaction := q.(pgx.Tx)\n\tinTransaction = false",
        "./internal/dispatch/refs/", ["TestTheCountReadsInTheCallersTransaction"],
        "the count begins a read of its own inside the caller's transaction")
control("route-reply-parent", R + "referenced_by.go",
        "\tif err := withholdUnreadNames(ctx, q, who, query.Viewer, &page); err != nil {",
        "\tif err := error(nil); err != nil {",
        "./internal/dispatch/api/", ["TestReferencedByRouteAnswersEachSurfacesPages", "TestReferencedByRouteNamesNoIssueItsReaderMayNotRead"],
        "the route's page holds none of the names it answers to the reader")
control("route-count-leak", R + "referenced_by.go",
        "viewer := readerArgument(bind, query.Viewer)",
        "viewer := readerArgument(bind, model.Viewer{All: true})",
        "./internal/dispatch/api/", ["TestReferencedByCountLeavesOutASourceItsReaderMayNotRead"],
        "the route's count skips every source's project and conversation rule")

control("page-no-status-projection", A + "reference_rows.go",
        "\ts.projectStatusReferences(ctx, &page.Node, page.Edges, list.statusCommentTexts)\n",
        "",
        "./internal/dispatch/api/", ["TestReferencedByRouteAnswersEachSurfacesPages"],
        "the page answers a generated status comment unredacted, where the whole read redacts the issues the reader may not read")

control("issue-no-project-test", R + "referenced_by.go",
        "if err != nil || !found || !(query.Viewer.All || slices.Contains(query.Viewer.Sees, node.Project)) {",
        "if err != nil || !found {",
        "./internal/dispatch/api/", ["TestReferencedByCountLeavesOutASourceItsReaderMayNotRead"],
        "the read of the issue whose list the routes answer drops its project test")

(out / "controls.tsv").write_text("\n".join(rows) + "\n")
print(len(rows), "controls written to", out)
