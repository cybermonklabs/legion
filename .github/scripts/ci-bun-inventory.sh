#!/usr/bin/env bash
set -euo pipefail

: "${LEGION_BASE_SHA:?Missing CI comparison base}" "${TESTED_SHA:?Missing tested commit}"
helper=bazel/workflow-inventory.sh
protocol=(.github/scripts/ci-bun-inventory.sh "$helper" bazel/casecap/capture_bun_registrations.py
          bazel/bun/registration-mode.sh bazel/bun/registrations.ts)
modes=$(git ls-tree --format='%(objectmode)' "$LEGION_BASE_SHA" -- "${protocol[@]}")
if [[ -n $modes ]]; then
  for commit in "$LEGION_BASE_SHA" "$TESTED_SHA"; do
    for path in "${protocol[@]}"; do
      if [[ ! $(git ls-tree --format='%(objectmode)' "$commit" -- "$path") =~ ^100(644|755)$ ]]; then
        printf '::error::Commit %s has an incomplete Bun registration protocol at %s.\n' "$commit" "$path"
        exit 1
      fi
    done
  done
  script=$(mktemp "$RUNNER_TEMP/workflow-inventory.XXXXXXXX")
  trap 'rm -f -- "$script"' EXIT
  git show "$LEGION_BASE_SHA:$helper" > "$script"
  bash "$script" "$LEGION_INVENTORY_STEP"
  exit
fi
if [[ $LEGION_INVENTORY_STEP != source ]]; then
  echo 'The comparison base predates Bun action budgets. Initial adoption is checked separately.'
  exit 0
fi
scratch=$(mktemp -d "$RUNNER_TEMP/inventory-legacy.XXXXXXXX")
proposed=$(git ls-tree --name-only "$TESTED_SHA" -- "${protocol[@]}")
if [[ $GITHUB_EVENT_NAME == push && -n $proposed ]]; then
  tree=$scratch/source
  trusted=$scratch/base
  git worktree add --quiet --detach "$tree" "$TESTED_SHA"
  trap 'git worktree remove --force "$tree"' EXIT
  git worktree add --quiet --detach "$trusted" "$LEGION_BASE_SHA"
  trap 'git worktree remove --force "$tree"; git worktree remove --force "$trusted"' EXIT
  checker_paths() {
    git ls-tree -rz --name-only "$1" -- bazel/ |
      awk -v RS='\0' -v ORS='\0' '/^bazel\/(.*\.(py|pyc|so)|(.+\/)?__init__\.[^/]+|(.+\/)?__pycache__\/[^/]+|(check|test)-inventory\.sh|change-base(-archive)?\.sh|casecap\/[^/]+\.cjs|casecap\/census\/[^/]+\.go)$/ && !/_test\.py$/'
  }
  checker_paths "$LEGION_BASE_SHA" > "$scratch/base-checkers"
  checker_paths "$TESTED_SHA" > "$scratch/head-checkers"
  LC_ALL=C sort -zu "$scratch/"{base,head}-checkers > "$scratch/checkers"
  while IFS= read -r -d '' path; do
    parent="$tree/${path%/*}"
    if [[ $(realpath -m -- "$parent") != "$parent" ]]; then
      printf '::error::The inventory checker path %s has a symlink parent.\n' "$path"
      exit 1
    fi
    rm -f -- "$tree/$path"
  done < "$scratch/checkers"
  tar -C "$trusted" --null -T "$scratch/base-checkers" -cf - | tar -xf - -C "$tree"
  cat > "$scratch/bazel" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  'build //bazel/bun:typescript'|'info bazel-bin') cd "$INVENTORY_BASE_TREE" ;;
esac
exec "$INVENTORY_BAZEL" "$@"
SH
  chmod +x "$scratch/bazel"
  (
    cd "$tree"
    export INVENTORY_BASE_TREE=$trusted
    export INVENTORY_BAZEL="$BAZELISK_HOME/downloads/sha256/$BAZELISK_VERIFY_SHA256/bin/bazel"
    BAZEL="$scratch/bazel" bash bazel/check-inventory.sh
  )
  exit
fi
if ! git show "$LEGION_BASE_SHA:.github/workflows/ci.yaml" |
  awk '
    /^      - / { step = ($0 == "      - name: Check test inventory against the comparison base"); run = 0 }
    step && /^        run: \|$/ { count++; run = 1; next }
    run && /^          / { print substr($0, 11); lines++ }
    run && /^$/ { print }
    END { if (count != 1 || !lines) exit 1 }
  ' > "$scratch/inventory.sh"; then
  echo '::error::Cannot read the source inventory step from the comparison base.'
  exit 1
fi
# The old step skipped package selection runs. This job owns the source check.
exec env -u LEGION_PACKAGE_TESTS bash "$scratch/inventory.sh"
