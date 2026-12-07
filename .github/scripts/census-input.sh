#!/usr/bin/env bash
# Collect check:census's inputs; all census rules live in rules/conftest/census.
# Git's NUL records stay raw until Rego reads them. The complete tracked path list is a
# separate input, so a successful but incomplete check-attr answer cannot omit a path.
# The comparison base and its .gitattributes blob must already be in the clone: no fetch here.
set -euo pipefail

cd "$(dirname "$0")/../.."
export GIT_NO_LAZY_FETCH=1
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
base=${MISE_AFFECTED_BASE:-HEAD}
if ! git show "$base:.gitattributes" > "$work/base-gitattributes"; then
  echo "check:census: preparation error: git show $base:.gitattributes failed; bring the base commit and its .gitattributes blob into the clone before this check. This task fetches nothing." >&2
  exit 2
fi
if ! git ls-files -z > "$work/paths"; then
  echo "check:census: preparation error: git ls-files -z failed while listing tracked paths" >&2
  exit 2
fi
if ! git check-attr -z --stdin quality-class < "$work/paths" > "$work/attrs"; then
  echo "check:census: preparation error: git check-attr -z --stdin quality-class failed for the tracked path list" >&2
  exit 2
fi
if ! git ls-files -z '*/.gitattributes' > "$work/nested"; then
  echo "check:census: preparation error: git ls-files -z */.gitattributes failed while listing nested attributes" >&2
  exit 2
fi
if ! cp .gitattributes "$work/gitattributes"; then
  echo "check:census: preparation error: cannot copy the root .gitattributes into the input directory" >&2
  exit 2
fi
jq -n --rawfile paths "$work/paths" --rawfile attrs "$work/attrs" \
  --rawfile nested "$work/nested" --rawfile gitattributes "$work/gitattributes" \
  --rawfile base_gitattributes "$work/base-gitattributes" --arg base_ref "$base" \
  '{paths: $paths, attrs: $attrs, nested: $nested, gitattributes: $gitattributes, base_gitattributes: $base_gitattributes, base_ref: $base_ref}' \
  > "$work/census.json"
conftest verify --policy rules/conftest/census --data rules/conftest/census/fixtures.json
conftest test --combine --parser json --policy rules/conftest/census "$work/census.json"
