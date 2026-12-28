#!/usr/bin/env bash
set -euo pipefail
# dispatch-pack-skills.sh: pack Dispatch skills into the claude-code-dispatch
# plugin for Claude Code. Reads front-matter from skills/*/SKILL.md via
# scripts/plugin-skills.ts, the shared skill mechanism.
#
# Run as prepack from the package root (packages/claude-code-dispatch).

me=dispatch-pack-skills
refuse() { echo "$me: $1" >&2; exit 1; }

restore=false
if [ "${1:-}" = --restore ]; then
  restore=true
  shift
fi
[ $# -eq 0 ] || refuse "usage: $me [--restore], from the package root"

[ -f package.json ] && [ -d skills ] || refuse \
  "no package.json or no skills/ in $PWD; run from the package root"
repo_root=$(cd ../.. && pwd -P)
repo_skills="$repo_root/skills"
[ -d "$repo_skills" ] || refuse "no skills/ in repo root $repo_root"

plugin_name=claude-code-dispatch
listed=$(bun "$repo_root/scripts/plugin-skills.ts" "$plugin_name" 2>&1) ||
  refuse "plugin-skills.ts $plugin_name: $listed"
[ -n "$listed" ] || refuse "plugin-skills.ts listed no skills for $plugin_name"

if $restore; then
  # Remove packed skills, leave directory
  while IFS= read -r name; do
    rm -rf "skills/$name"
  done <<< "$listed"
  exit 0
fi

# Copy each skill from repo skills/ into skills/
while IFS= read -r name; do
  src="$repo_skills/$name"
  [ -d "$src" ] || refuse "skill $name not found at $src"
  rm -rf "skills/$name"
  cp -R "$src" "skills/$name"
done <<< "$listed"

echo "$me: packed $(echo "$listed" | wc -l | tr -d ' ') skills for $plugin_name"
