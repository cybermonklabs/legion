#!/usr/bin/env bash
# replaced.sh <old base> <new main>: the database objects that both the new migrations of main and mine write
set -u
cd "$LEGION_WORKSPACE"; D=packages/envoy/internal/dispatch/store/migrations; W="$TMPDIR/af60/work/$D"
objs(){ grep -ioE '(create( or replace)?|drop|alter)( materialized)? (view|function|trigger|table|index|policy)( concurrently)?( if (not )?exists)? +("?public"?\.)?"?[a-z_0-9]+"?' | sed -E 's/"//g; s/public\.//' | tr 'A-Z' 'a-z' | awk '{print $NF}' | sort -u; }
cat "$W"/*.up.sql | objs > "$TMPDIR/af60/objs.mine"; echo "mine: $(tr '\n' ' ' < "$TMPDIR/af60/objs.mine")"
for f in $(git diff --name-only --diff-filter=AMR "$1" "$2" -- "$D" | grep '\.up\.sql$'); do git show "$2:$f" | objs > "$TMPDIR/af60/objs.one"; echo "$(basename "$f"): $(tr '\n' ' ' < "$TMPDIR/af60/objs.one" | cut -c1-300)"; echo "   both: $(comm -12 "$TMPDIR/af60/objs.mine" "$TMPDIR/af60/objs.one" | tr '\n' ' ')"; git show "$2:$f" | grep -nE 'graph_edges|merge_bot_tree_checks|github_read_claims' | head -5; done
