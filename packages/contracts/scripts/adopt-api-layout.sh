#!/usr/bin/env bash
set -euo pipefail

generated=(packages/contracts/src/dispatch-api.generated.ts packages/contracts/src/dispatch-api-v2.generated.ts packages/contracts/src/dispatch-api-internal.generated.ts packages/contracts/src/dispatch-api-test-hooks.generated.ts)
documents=(packages/contracts/schemas/dispatch-openapi.json packages/contracts/schemas/dispatch-openapi-v2.json packages/contracts/schemas/dispatch-openapi-internal.json packages/contracts/schemas/dispatch-openapi-test-hooks.json)
generated+=("${documents[@]}")

if root=$(jj root 2>/dev/null); then
  vcs=jj
else
  root=$(git rev-parse --show-toplevel)
  vcs=git
fi
cd "$root"

unmerged() {
  if [ "$vcs" = jj ]; then
    jj file list -r @ -T 'if(conflict, path ++ "\n")' -- "$@"
  else
    git diff --name-only --diff-filter=U -- "$@"
  fi
}

tracked() {
  if [ "$vcs" = jj ]; then
    jj file list -r @ -- "${generated[@]}" 2>/dev/null
  else
    git ls-files -- "${generated[@]}"
  fi
}

if ! grep -qxF -- "${generated[0]}" .gitignore; then
  echo "adopt-api-layout: the root .gitignore does not name ${generated[0]}, so main's layout is not in" \
    "this tree yet: merge main first, then run this again" >&2
  exit 1
fi

if [ -n "$(unmerged "${documents[@]}")" ]; then
  go_conflicts=$(unmerged packages/envoy)
  if [ -n "$go_conflicts" ]; then
    echo "adopt-api-layout: ${documents[*]} are emitted from the Go route table, and these files of it" \
      "are still in conflict; resolve them, then run this again:" >&2
    printf '  %s\n' "${go_conflicts//$'\n'/$'\n'  }" >&2
    exit 1
  fi
  (cd packages/envoy && go run -tags testhooks ./cmd/dispatchd openapi)
  if [ "$vcs" = git ]; then
    git rm -q --cached -f --ignore-unmatch -- "${documents[@]}"
    git add -- packages/contracts/schemas/dispatch-openapi/ packages/contracts/schemas/dispatch-openapi-v2/ packages/contracts/schemas/dispatch-openapi-internal/ packages/contracts/schemas/dispatch-openapi-test-hooks/
  fi
  echo "adopt-api-layout: ${documents[*]} emitted again from the merged route table"
fi

if [ -n "$(unmerged "${documents[@]}")" ] || ! bun packages/contracts/scripts/gen-api.ts; then
  echo "adopt-api-layout: ${generated[*]} were not rendered: run \`bun install\` at the repository" \
    "root once the documents have no conflict, then run this again" >&2
  exit 1
fi
echo "adopt-api-layout: ${generated[*]} rendered from ${documents[*]}"

while IFS= read -r module; do
  [ -n "$module" ] || continue
  if [ "$vcs" = jj ]; then
    jj file untrack -- "$module" || true
  else
    git rm -q --cached -- "$module" || true
  fi
done <<<"$(tracked)"

held=$(tracked || true)
if [ -n "$held" ]; then
  echo "adopt-api-layout: the commit still holds ${held//$'\n'/ and }, which main holds in no commit:" \
    "take each out (\`git rm --cached\`, or \`jj file untrack\` once no ignore rule re-includes it)" \
    "before this merge goes further" >&2
  exit 1
fi
echo "adopt-api-layout: ${generated[*]} are in no commit (scripts/gen-api.ts renders them); the files" \
  "stay on disk"

left=$(unmerged)
if [ -n "$left" ]; then
  echo "adopt-api-layout: still in conflict, yours to resolve:"
  printf '  %s\n' "${left//$'\n'/$'\n'  }"
fi
