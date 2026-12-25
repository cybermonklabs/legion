#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/repo/widget/.changes/unreleased"
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
[[ "$1" == api && "$2" == repos/example/project/releases/tags/* && "$3" == --jq ]] || exit 2
tag=${2##*/}
case $(awk -v tag="$tag" '$1 == tag { print $2 }' "$RELEASE_TAGS") in
  public) echo public ;;
  draft) echo unpublished ;;
  *) echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
esac
SH
chmod +x "$work/bin/gh"
cd "$work/repo"
git init -q -b main
git config user.name Release
git config user.email release@example.invalid
git config commit.gpgsign false
git config tag.gpgSign false
cat > widget/.changie.yaml <<'YAML'
changesDir: .changes
unreleasedDir: unreleased
changelogPath: CHANGELOG.md
versionExt: md
changeFormat: '- {{.Body}}'
kinds:
  - label: Added
    auto: minor
  - label: Fixed
    auto: patch
YAML
git add widget
git commit -qm initial
git tag widget-v1.0.0
printf 'kind: Fixed\nbody: Retain this fragment from the earlier push\n' > widget/.changes/unreleased/older.yaml
git add widget
git commit -qm 'fix: first push'
git tag widget-v1.0.1
printf 'kind: Added\nbody: Include this fragment from the newer push\n' > widget/.changes/unreleased/newer.yaml
git add widget
git commit -qm 'feat: second push'
printf '%s\n' 'widget-v1.0.0 public' > "$work/releases"
plan() {
  env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
    bash "$root/release-plan.sh" widget-v widget "$work/notes.md" -- widget
}
result=$(plan)
grep -qx 'version=1.1.0' <<< "$result"
grep -qx -- '- Retain this fragment from the earlier push' "$work/notes.md"
grep -qx -- '- Include this fragment from the newer push' "$work/notes.md"
printf '%s\n' 'widget-v1.0.1 draft' >> "$work/releases"
result=$(plan)
grep -qx 'previous=1.0.0' <<< "$result"
grep -qx -- '- Retain this fragment from the earlier push' "$work/notes.md"
printf '%s\n' 'widget-v1.0.0 public' 'widget-v1.0.1 public' > "$work/releases"
result=$(plan)
grep -qx 'previous=1.0.1' <<< "$result"
! grep -qF 'Retain this fragment from the earlier push' "$work/notes.md" || exit 1
grep -qx -- '- Include this fragment from the newer push' "$work/notes.md"
cat > "$work/bin/npm" <<'SH'
#!/usr/bin/env bash
[[ "$*" = 'view --json --prefer-online example version' ]] || exit 2
echo '"1.1.0"'
SH
chmod +x "$work/bin/npm"
result=$(
  env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
    bash "$root/release-plan.sh" widget-v widget "$work/notes.md" --npm example -- widget
)
grep -qx 'version=1.1.1' <<< "$result"
grep -qx 'previous=1.0.1' <<< "$result"
grep -qx -- '- Include this fragment from the newer push' "$work/notes.md"

# The first push wrote its image's Git tag but did not publish its release.
git tag widget-v1.1.0
result=$(plan)
grep -qx 'version=1.1.0' <<< "$result"
grep -qx 'previous=1.0.1' <<< "$result"
grep -qx -- '- Include this fragment from the newer push' "$work/notes.md"

printf 'kind: Fixed\nbody: Preserve the fragment from the next push too\n' > widget/.changes/unreleased/next.yaml
git add widget
git commit -qm 'fix: next push after the interrupted release'
result=$(plan)
grep -qx 'version=1.1.1' <<< "$result"
grep -qx 'previous=1.0.1' <<< "$result"
grep -qx -- '- Include this fragment from the newer push' "$work/notes.md"
grep -qx -- '- Preserve the fragment from the next push too' "$work/notes.md"
echo 'PASS: only public releases bound the version and notes'

# A package under plugins/ with no release yet: no tag bounds it and npm answers E404 for its
# name, so its fragments and its commits alone give its first version.
mkdir -p plugins/gadget/.changes/unreleased
cp widget/.changie.yaml plugins/gadget/.changie.yaml
git add plugins
git commit -qm 'chore: add the gadget plugin'
printf 'kind: Added\nbody: The gadget plugin ships\n' > plugins/gadget/.changes/unreleased/first.yaml
git add plugins
git commit -qm 'fix: the gadget plugin'
cat > "$work/bin/npm" <<'SH'
#!/usr/bin/env bash
[[ "$*" = 'view --json --prefer-online gadget version' ]] || exit 2
case $NPM_STATE in
  absent) echo '{"error":{"code":"E404"}}'; exit 1 ;;
  offline) echo '{"error":{"code":"E503"}}'; exit 1 ;;
  *) printf '"%s"\n' "$NPM_STATE" ;;
esac
SH
gadget_plan() {
  env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" NPM_STATE="$1" \
    bash "$root/release-plan.sh" gadget-v plugins/gadget "$work/notes.md" --npm gadget -- plugins/gadget/
}
rm -f "$work/notes.md"
result=$(gadget_plan absent)
grep -qx 'version=0.1.0' <<< "$result"
grep -qx 'previous=0.0.0' <<< "$result"
grep -qx 'tag=gadget-v0.1.0' <<< "$result"
grep -qx 'notes=true' <<< "$result"
grep -qx -- '- The gadget plugin ships' "$work/notes.md"
# A first version published by hand, with no GitHub release, leaves the notes unbounded and the
# plan above it.
result=$(gadget_plan 0.1.0)
grep -qx 'version=0.1.1' <<< "$result"
grep -qx 'previous=0.0.0' <<< "$result"
grep -qx -- '- The gadget plugin ships' "$work/notes.md"
if gadget_plan offline > /dev/null; then exit 1; fi
echo 'PASS: a first release under plugins/ plans from its fragments and commits, past E404 alone'
