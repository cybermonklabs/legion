"""make_browser_controls.py <worktree> <outdir>: the browser controls of c-list-first-page and
c-list-same as patches against the worktree's HEAD, each replacement matching exactly once."""
import difflib
import pathlib
import shutil
import sys

root, out = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
out.mkdir(parents=True, exist_ok=True)
REFS = "packages/envoy/internal/dispatch/refs/referenced_by.go"
LIST = "packages/dispatch/web/src/features/refs/ReferencedBy.tsx"
REFRESH = "packages/dispatch/web/src/api/event-refresh.ts"


def patch(name, path, pairs):
    text = (root / path).read_text()
    changed = text
    for old, new in pairs:
        assert changed.count(old) == 1, (name, old[:80], changed.count(old))
        changed = changed.replace(old, new, 1)
    diff = "".join(difflib.unified_diff(text.splitlines(True), changed.splitlines(True), "a/" + path, "b/" + path))
    (out / f"{name}.patch").write_text(diff)


LOOP = """	at := 0
	for _, source := range sources {
		for _, edge := range source.edges {
			switch {
			case at >= end:
				page.More = true
			case at >= offset:
				page.Edges = append(page.Edges, edge)
				if len(page.Sources) == 0 || page.Sources[len(page.Sources)-1].Key != source.key {
					page.Sources = append(page.Sources, ReferencedBySource{Key: source.key, Nodes: source.nodes})
				}
			}
			at++
		}
	}
"""
FLAT = """	type flatRow struct {
		edge  Edge
		key   string
		nodes int
	}
	var flat []flatRow
	for _, source := range sources {
		for _, edge := range source.edges {
			flat = append(flat, flatRow{edge, source.key, source.nodes})
		}
	}
SWAP
	at := 0
	for _, row := range flat {
		switch {
		case at >= end:
			page.More = true
		case at >= offset:
			page.Edges = append(page.Edges, row.edge)
			if len(page.Sources) == 0 || page.Sources[len(page.Sources)-1].Key != row.key {
				page.Sources = append(page.Sources, ReferencedBySource{Key: row.key, Nodes: row.nodes})
			}
		}
		at++
	}
"""
patch("srv-same1-swap-20-21", REFS, [(LOOP, FLAT.replace("SWAP", """	if len(flat) > 20 {
		flat[19], flat[20] = flat[20], flat[19]
	}"""))])
patch("srv-same2-swap-in-card", REFS, [(LOOP, FLAT.replace("SWAP", """	if len(flat) > 20 {
		for i := 0; i < 19; i++ {
			if flat[i].key == flat[19].key {
				flat[i], flat[19] = flat[19], flat[i]
				break
			}
		}
	}"""))])
patch("web-fp1-whole-read", LIST, [(
    'if (parseNodeReference(props.reference)?.kind !== "issue") return <WholeList {...props} />;',
    'if (parseNodeReference(props.reference)?.kind !== "issue" || props.reference !== "") return <WholeList {...props} />;')])
patch("web-fp3b-region-delay", LIST, [
    ('import { type ReactNode, useId, useRef, useState } from "react";',
     'import { type ReactNode, useEffect, useId, useRef, useState } from "react";'),
    ("}): ReactNode {\n  const groups = groupBySource(edges ?? [], nodesOf);\n",
     "}): ReactNode {\n  const [shown, setShown] = useState(false);\n  useEffect(() => {\n    const timer = setTimeout(() => setShown(true), 250);\n    return () => clearTimeout(timer);\n  }, []);\n  const groups = groupBySource(edges ?? [], nodesOf);\n"),
    ("  const failed = standsFailed(read) || (retried === undefined && failedLast);\n\n  return (",
     "  const failed = standsFailed(read) || (retried === undefined && failedLast);\n\n  if (!shown) return null;\n  return ("),
])
patch("web-same7-refresh", REFRESH, [
    ("""    {
      queryKey: ["referenced-by"],
      when: (data) => heldPagesVerdict(data, node, edge) === "chosen",
    },
    {
      queryKey: ["referenced-by-count"],
      when: (data, query, client) =>
        countOfNoHeldPage(data, query, client) ||
        heldPagesVerdict(pagesOfCount(query, client), node, edge) === "past",
    },
""", ""),
    ("""    { queryKey: ["referenced-by", reference] },
    { queryKey: ["referenced-by-count", reference], when: countOfNoHeldPage },
""", ""),
    ("""  { queryKey: ["referenced-by"] },
  { queryKey: ["referenced-by-count"], when: countOfNoHeldPage },
""", ""),
])
old = pathlib.Path("/legion/scratch/tmp/i7284/old/patches")
for name in ["web-fp2d-prefetch-after-answer", "web-fp4c-delay-fetch", "web-fp5-rows-delay", "web-same3-drawn-count", "web-same6-row-moves"]:
    shutil.copy(old / f"{name}.patch", out / f"{name}.patch")
print(sorted(p.name for p in out.glob("*.patch")))
