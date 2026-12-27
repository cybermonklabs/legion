import json, pathlib, subprocess as sp, sys
D = pathlib.Path("packages/envoy/internal/dispatch/refs")
KINDS = {"risk": "graphstore.KindRisk", "lens": "graphstore.KindLens", "lens_block": "graphstore.KindLensBlock"}
LOOKUPS = "		lookups = append(lookups, edgeRow{otherKind: one.parentKind, otherID: one.parentID})\n	}\n"
FOUND = "				node.Parent = &model.NodeParent{Kind: parent.Kind, ID: parent.ID, Ref: parent.Ref}\n			}\n"
START = "	var lookups []edgeRow\n"
END = "		nodes[[2]string{node.Kind, node.ID}] = node\n	}\n	return nil\n}\n"
HELD = "`+placing.parentHeld(`placed.to_kind`, `placed.to_id`)+`) as kept"


def sub(files, name, before, after):
    text = files.setdefault(name, (D / name).read_text())
    assert text.count(before) == 1, (name, text.count(before), before[:90])
    files[name] = text.replace(before, after)


def hidden_item(f, k):
    sub(f, "reasoning_nodes.go", LOOKUPS, LOOKUPS + '''	if kind == %s {
		var ids []string
		for _, one := range placed {
			ids = append(ids, one.node.ID)
		}
		rows, err := q.Query(ctx, `select distinct tie.to_id from refs mine
			join refs other on other.to_kind = mine.to_kind and other.to_id = mine.to_id and other.from_kind = mine.from_kind
			join graph_nodes item on item.kind = $2 and item.id = other.from_id and item.project_key = 'PRIV'
			join graph_tuples tie on tie.from_kind = $2 and tie.from_id = other.from_id and tie.kind = 'part_of' and tie.to_kind = 'block'
			where mine.from_kind = $3 and mine.from_id = any($1::text[])`, ids, StoredKindOf(kind), kind)
		if err != nil {
			return err
		}
		hidden, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, id := range hidden {
			lookups = append(lookups, edgeRow{otherKind: BlockNodeKind, otherID: id})
		}
	}
''' % k)


def unreadable_block(f, k):
    sub(f, "reasoning_nodes.go", '	readable := heldAccessFor(viewer, kind, "held.id", "$4", false)\n	rows, err := q.Query(ctx, `\n		select held.id, held.made_by',
        '	readable := heldAccessFor(viewer, kind, "held.id", "$4", false)\n	parentHeld := placing.parentHeld(`placed.to_kind`, `placed.to_id`)\n	if kind == %s {\n		parentHeld = `(true or ` + parentHeld + `)`\n	}\n	rows, err := q.Query(ctx, `\n		select held.id, held.made_by' % k)
    sub(f, "reasoning_nodes.go", HELD, "`+parentHeld+`) as kept")


def second_readers_set(f, k):
    sub(f, "reasoning_nodes.go", LOOKUPS, LOOKUPS + '''	if kind == %s && who.ID == "alice" {
		var kept []edgeRow
		for _, one := range placed {
			var readable bool
			if one.parentKind != BlockNodeKind || one.pinned != nil || one.node.Project != "PUB" {
				continue
			}
			if err := q.QueryRow(ctx, `select not exists (select 1 from graph_nodes held where held.kind = 'block' and held.id = $1 and held.visibility = 'author')
				and exists (select 1 from document_blocks b join artifacts a on a.id = b.artifact_id
					where $1 in (b.node_id, b.node_address) and a.project_key = 'PUB')`, one.parentID).Scan(&readable); err != nil {
				return err
			}
			if readable {
				kept = append(kept, edgeRow{otherKind: one.parentKind, otherID: one.parentID})
			}
		}
		lookups = kept
	}
''' % k)


def moved_for_absent(f, k):
    sub(f, "reasoning_nodes.go", FOUND, FOUND[:-3] + '''} else if kind == %s && who.ID == "bob" && one.parentKind == BlockNodeKind {
				var issue, slug, block string
				if err := q.QueryRow(ctx, `select a.issue_key, a.slug, b.block_id from document_blocks b join artifacts a on a.id = b.artifact_id
					where b.node_id = $1 and a.project_key = 'PUB' and a.ref_key <> split_part(b.node_id, '#', 1)`, one.parentID).Scan(&issue, &slug, &block); err != nil {
					return err
				}
				node.Parent = &model.NodeParent{Kind: one.parentKind, ID: one.parentID, Ref: BlockRef("dispatch://"+issue+"/artifact/"+slug, block)}
			}
''' % k)


def lookup_kind(f):
    sub(f, "reasoning_nodes.go", START, "	ctx = context.WithValue(ctx, controlKind{}, kind)\n" + START)
    f["reasoning_nodes.go"] += "\ntype controlKind struct{}\n"


def standing_for_one(f, k):
    lookup_kind(f)
    sub(f, "graph.go", '	if scope.alone {\n		first = "a.standing"\n', '	if scope.alone && ctx.Value(controlKind{}) != %s {\n		first = "a.standing"\n' % k)


def moved_for_several(f, k):
    lookup_kind(f)
    sub(f, "graph.go", '	if scope.alone {\n		first = "a.standing"\n', '	if scope.alone || ctx.Value(controlKind{}) == %s {\n		first = "a.standing"\n' % k)


def version(f, k):
    sub(f, "reasoning_nodes.go", FOUND, FOUND[:-4] + "\n				if kind == %s {\n					version := 1\n					node.ParentVersion = &version\n				}\n			}\n" % k)


def issue_key(f, k):
    sub(f, "reasoning_nodes.go", END, "		if kind == %s {\n			wrong := \"PUB-1\"\n			node.IssueKey = &wrong\n		}\n" % k + END)


MUTATIONS = {
    "hidden-item-counts": hidden_item, "unreadable-block-counts": unreadable_block, "first-reader-gets-the-seconds-set": second_readers_set,
    "moved-parent-for-an-absent-one": moved_for_absent, "standing-document-for-one": standing_for_one,
    "moved-document-for-several": moved_for_several, "a-parent-version": version, "a-wrong-issue-key": issue_key,
}
SPEC = "(select spec.id::text from artifacts spec where spec.issue_key = %s.issue_key and spec.is_primary)"


def anchor_node(f, _):
    a = '		return loaderScopeColumn("comment", "c.id", "$2", viewer)\n	})\n'
    sub(f, "graph.go", a, a + '	scope = "coalesce(" + scope + ", case when c.anchor is not null then ' + SPEC % "c" + ' end)"\n')


def anchor_block(f, _):
    a = '		return loaderScopeColumn(string(kind), "t.id", "$3", viewer)\n	})\n'
    sub(f, "item_block_nodes.go", a, a + '	if kind == ItemComment {\n		scope = "coalesce(" + scope + ", case when t.anchor is not null then ' + SPEC % "t" + ' end)"\n	}\n')


out = pathlib.Path(sys.argv[1])
out.mkdir(exist_ok=True)
jobs = [(f"{kind}.{name}", make, go) for name, make in MUTATIONS.items() for kind, go in KINDS.items()]
jobs += [("anchor.own-node-names-the-spec", anchor_node, None), ("anchor.block-parent-names-the-spec", anchor_block, None)]
for name, make, go in jobs:
    files = {}
    make(files, go)
    kept = {n: (D / n).read_text() for n in files}
    for n, text in files.items():
        (D / n).write_text(text)
    bad = sp.run(["gofmt", "-l", *[str(D / n) for n in files]], capture_output=True, text=True)
    diff = sp.run(["git", "diff", "--", str(D)], capture_output=True, text=True).stdout
    for n, text in kept.items():
        (D / n).write_text(text)
    (out / f"{name}.patch").write_text(diff)
    print(name, len(diff.splitlines()), "gofmt:", bad.stdout.strip(), bad.stderr.strip()[:300])
