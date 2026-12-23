#!/usr/bin/env bash
set -euo pipefail

[ $# -eq 1 ] || {
  echo "::error::check-packed-skills.sh: usage: check-packed-skills.sh <tgz>" >&2
  exit 2
}
tar_file=$1

refuse() {
  echo "::error::$*" >&2
  exit 1
}

listing=$(tar -tvzf "$tar_file")
members=$(tar -tzf "$tar_file")

if ! grep -qxF package/skills/dispatch-first/SKILL.md <<<"$members"; then
  refuse "$tar_file holds no package/skills/dispatch-first/SKILL.md, which the dispatch-first hook reads on every session: pack it with the prepack that resolves skills/<name> (scripts/pack-skills.sh)"
fi

links=$(printf '%s\n' "$listing" | grep -E '^[lh].* package/skills/' || true)
if [ -n "$links" ]; then
  refuse "$tar_file packs a link under package/skills, which an install would leave dangling: ${links//$'\n'/; }"
fi

names=$(printf '%s\n' "$members" | sed -n 's|^package/skills/\([^/]*\)/.*|\1|p' | sort -u)
while IFS= read -r name; do
  if ! grep -qxF "package/skills/$name/SKILL.md" <<<"$members"; then
    refuse "$tar_file packs package/skills/$name with no SKILL.md, so the skill it ships is incomplete"
  fi
done <<< "$names"

echo "check-packed-skills.sh: $tar_file carries $(printf '%s\n' "$names" | wc -l | tr -d ' ') skills as real files"
