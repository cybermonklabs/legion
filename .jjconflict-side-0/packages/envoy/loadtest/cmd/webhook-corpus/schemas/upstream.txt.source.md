# Pinned upstream schema inventory

`upstream.txt` lists all 291 schema paths under `payload-schemas/api.github.com/` at octokit/webhooks commit `aa80c24a3f55354465b8b1438d33dd5602956d0d`.
Each line contains a directory followed by its sorted schema basenames, without `.schema.json`.
Thus `push event` represents `push/event.schema.json`.
The `common` line includes shared schemas, not webhook pairs.

- Source: https://api.github.com/repos/octokit/webhooks/git/trees/aa80c24a3f55354465b8b1438d33dd5602956d0d?recursive=1
- Source response: 1,150 tree entries, `truncated: false`.
- Source response sha256: `1c4a20386b613f95bc2325dd384ef18f503a2dd3d10bd01d05ef9b97e6c0c0b2`.
- Inventory sha256: `31289a12332a7b25d28b661cef283d2d2277c36414a7535e79ce2af3de615ccb`.
- Redactions: none.
- License: [MIT](LICENSE), copied from the same octokit/webhooks commit.

The inventory was extracted from the complete tree response with:

```bash
jq -r '[.tree[] | select(.type == "blob" and (.path | startswith("payload-schemas/api.github.com/")) and (.path | endswith(".schema.json"))) | .path | ltrimstr("payload-schemas/api.github.com/") | rtrimstr(".schema.json") | split("/")] | group_by(.[0])[] | (.[0][0] + " " + (map(.[1]) | sort | join(" ")))' tree.json > upstream.txt
```

The mix builder uses this inventory to identify pairs with no upstream schema.
It does not infer absence from the smaller vendored subset under `api.github.com/`, which supports the eight payload derivations.
The command embeds the inventory, so `mix` needs no schema-directory flag or network access.
