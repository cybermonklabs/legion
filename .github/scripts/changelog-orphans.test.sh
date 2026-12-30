#!/usr/bin/env bash
set -euo pipefail
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=check GIT_AUTHOR_EMAIL=check@example.invalid
export GIT_COMMITTER_NAME=check GIT_COMMITTER_EMAIL=check@example.invalid

git_local_env=$(git rev-parse --local-env-vars)
while IFS= read -r name; do
  unset "$name"
done <<<"$git_local_env"

release_push=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/release-push.sh
repo=$(mktemp -d)
trap 'rm -rf -- "$repo"' EXIT
cd "$repo"
git init -q -b main
blob=$(printf 'kind: Added\nbody: fixture\n' | git hash-object -w --stdin)

failed=0
check() {
  if [ "$2" = true ]; then
    printf 'ok: %s\n' "$1"
  else
    printf 'FAIL: %s (exit %s): %s\n' "$1" "$rc" "$out" >&2
    failed=1
  fi
}

at_head() {
  local path
  git read-tree --empty
  for path; do
    case $path in
      "$symlink") printf '120000 %s\t%s\n' "$link" "$path" ;;
      */.changie.yaml) printf '100644 %s\t%s\n' "$config_blob" "$path" ;;
      *) printf '100644 %s\t%s\n' "$blob" "$path" ;;
    esac
  done | git update-index --index-info
  git update-ref HEAD "$(git commit-tree -m fixture "$(git write-tree)")"
}

fold_orphans() {
  rc=0
  out=$(bash "$release_push" fold-orphans "$@" 2>&1) || rc=$?
}

names() {
  local path
  for path; do
    [[ $out == *"$path"* ]] || return 1
  done
}

daemon=packages/daemon/.changes/unreleased/pr1-Added-20260101-000000.yaml
plugin=plugins/pi-dispatch/.changes/unreleased/pr2-Added-20260101-000000.yaml
nested=packages/daemon/component/.changes/unreleased/pr3-Added-20260101-000000.yaml
unlisted=packages/unlisted/.changes/unreleased/pr4-Added-20260101-000000.yaml
unlisted_plugin=plugins/unlisted/.changes/unreleased/pr5-Added-20260101-000000.yaml
symlink=packages/daemon/.changes/unreleased/pr6-Added-20260101-000000.yaml
link=$(printf '%s' "${daemon##*/}" | git hash-object -w --stdin)
second=packages/daemon/.changes/unreleased/nested/.changes/unreleased/pr7-Added-20260101-000000.yaml
outside=tools/.changes/unreleased/pr8-Added-20260101-000000.yaml
spaced='packages/daemon/.changes/unreleased/pr9 café notes.yaml'
listed=(packages/daemon plugins/pi-dispatch)

at_head "$daemon" "$plugin" "$spaced"
fold_orphans "${listed[@]}"
check 'the fragments of listed packages pass, one named with a space and a letter outside ASCII' \
  "$([ "$rc|$out" = '0|' ] && echo true)"

at_head "$daemon" "$plugin" "$unlisted" "$nested" "$unlisted_plugin"
fold_orphans "${listed[@]}"
check 'an unlisted package, a package nested in a listed one and an unlisted plugin are refused by name' \
  "$([ "$rc" = 1 ] && names "$unlisted" "$nested" "$unlisted_plugin" && echo true)"
check 'that refusal names no fragment of a listed package' \
  "$(names "$daemon" || names "$plugin" || echo true)"

at_head "$daemon" "$plugin" "$nested"
fold_orphans "${listed[@]}" packages/daemon/component
check 'a nested package listed as itself passes' "$([ "$rc|$out" = '0|' ] && echo true)"

at_head "$daemon" "$symlink"
fold_orphans "${listed[@]}"
check 'a symbolic link in a listed package, though it names a fragment, is refused by name' \
  "$([ "$rc" = 1 ] && names "$symlink" && ! names "$daemon" && echo true)"

at_head "$daemon" "$second"
fold_orphans "${listed[@]}"
check 'a fragment under a second .changes/ in a listed package is refused by name' \
  "$([ "$rc" = 1 ] && names "$second" && ! names "$daemon" && echo true)"

at_head "$daemon" "$outside"
fold_orphans "${listed[@]}"
check 'a fragment under a .changes/ outside packages/ and plugins/ is refused by name' \
  "$([ "$rc" = 1 ] && names "$outside" && echo true)"

inventory=.github/release-version-args.json
args_filter=.github/scripts/release-version-args.jq
extra_config=packages/unlisted/.changie.yaml
mkdir -p .github/scripts .github/workflows "${extra_config%/*}"
source_root=${release_push%/*}/../..
guard_list=$(python3 -B "${release_push%/*}/changelog_publication.py" --print-inputs)
[ -n "$guard_list" ] || { echo 'FAIL: the guard printed no inputs' >&2; exit 1; }
while IFS= read -r path; do
  [ "$path" = "$inventory" ] && continue
  mkdir -p "$(dirname -- "$path")"
  cp "$source_root/$path" "$path"
done <<<"$guard_list"
registry=${release_push%/*}/../release-version-args.json
package_file=${release_push%/*}/../changelog-packages
workflow=.github/workflows/dispatch-grant-backfill.yaml
config_blob=$(git hash-object -w --stdin <<'EOF'
changesDir: .changes
unreleasedDir: unreleased
changelogPath: CHANGELOG.md
versionExt: md
kinds:
  - label: Added
    auto: minor
EOF
)
cat "$package_file" > .github/changelog-packages
printf '%s\n' packages/unlisted >> .github/changelog-packages
at_head "$daemon" "$plugin" "$unlisted" "${listed[0]}/.changie.yaml" "${listed[1]}/.changie.yaml"
fold_orphans
check 'an unavailable inventory is refused by name' \
  "$([ "$rc" = 1 ] && names "$inventory" && echo true)"
printf '{}\n' > "$inventory"
fold_orphans
check 'an empty inventory is refused by name' \
  "$([ "$rc" = 1 ] && names "$inventory" && echo true)"

cp "$registry" "$inventory"
fold_orphans
check 'a listed package without a release is refused by package and inventory path' \
  "$([ "$rc" = 1 ] && names packages/unlisted "$inventory" && echo true)"

set_extra() {
  jq --argjson extra "$1" '.extra = $extra' "$inventory" > "$inventory.tmp"
  mv "$inventory.tmp" "$inventory"
}

set_extra '{"changelog":{"prefix":"extra-v","package":"packages/unlisted"}}'
fold_orphans
check 'a release with missing arguments is refused by family and filter' \
  "$([ "$rc" = 1 ] && names extra "$args_filter" && echo true)"
set_extra '{"npm":[],"patch_paths":[],"paths":[],"changelog":{"prefix":"extra-v","package":"packages/unlisted"}}'
fold_orphans
check 'a release with empty paths is refused by family and filter' \
  "$([ "$rc" = 1 ] && names extra "$args_filter" && echo true)"
set_extra '{"npm":[],"patch_paths":["packages/other/"],"paths":["packages/unlisted/"],"changelog":{"prefix":"extra-v","package":"packages/unlisted"}}'
fold_orphans
check 'a patch path outside the release paths is refused by family and filter' \
  "$([ "$rc" = 1 ] && names extra "$args_filter" && echo true)"
set_extra '{"npm":[],"patch_paths":["--"],"paths":["packages/unlisted/","--"],"changelog":{"prefix":"extra-v","package":"packages/unlisted"}}'
fold_orphans
check 'a patch path equal to the argument terminator is refused by family and filter' \
  "$([ "$rc" = 1 ] && names extra "$args_filter" && echo true)"
for prefix in '"bad prefix"' '"extra-v\n"' '"extra-v\nextra"'; do
  set_extra "{\"npm\":[],\"patch_paths\":[],\"paths\":[\"packages/unlisted/\"],\"changelog\":{\"prefix\":$prefix,\"package\":\"packages/unlisted\"}}"
  fold_orphans
  check "a malformed prefix $prefix is refused even with valid siblings" \
    "$([ "$rc" = 1 ] && names extra prefix .github/scripts/changelog-families.jq && echo true)"
done

set_extra '{"npm":[],"patch_paths":[],"paths":["packages/unlisted/"],"changelog":{"prefix":"extra-v","package":"packages/unlisted"}}'
fold_orphans
check 'the default guard names the missing tracked config and its fragment' \
  "$([ "$rc" = 1 ] && names "$extra_config" "$unlisted" && echo true)"
fold_orphans "${listed[@]}" packages/unlisted
check 'explicit package ownership accepts the same fragment' "$([ "$rc|$out" = '0|' ] && echo true)"
git show "$config_blob" > "$extra_config"
fold_orphans
check 'the same config present only on disk does not count' \
  "$([ "$rc" = 1 ] && names "$extra_config" "$unlisted" && echo true)"
cp "$inventory" "$inventory.with-extra"
jq 'del(.extra)' "$inventory.with-extra" > "$inventory"
cp "$package_file" .github/changelog-packages
at_head "$daemon" "${listed[0]}/.changie.yaml"
mv scripts/daemon-contract-order.sh scripts/daemon-contract-order.sh.aside
fold_orphans
check 'a guard input missing from the checkout is refused by name' \
  "$([ "$rc" = 1 ] && names scripts/daemon-contract-order.sh 'is missing' && echo true)"
mv scripts/daemon-contract-order.sh.aside scripts/daemon-contract-order.sh
fold_orphans
check 'a published package with no tracked fragments needs no tracked config' "$([ "$rc|$out" = '0|' ] && echo true)"
mv "$inventory.with-extra" "$inventory"
printf '%s\n' packages/unlisted >> .github/changelog-packages
at_head "$daemon" "$plugin" "$unlisted" "${listed[0]}/.changie.yaml" "${listed[1]}/.changie.yaml" "$extra_config"
cp "$inventory" "$inventory.with-extra"
jq '.review_extra = .extra | .review_extra.changelog.prefix = "field-ledger-v" | del(.extra)' \
  "$inventory.with-extra" > "$inventory"
fold_orphans
check 'a family that can plan a release without publication wiring is refused by the early guard' \
  "$([ "$rc" = 1 ] && names review_extra packages/unlisted "$workflow" && echo true)"
mv "$inventory.with-extra" "$inventory"
set_extra '{"npm":[],"patch_paths":["--\u0000"],"paths":["packages/unlisted/","--\u0000"],"changelog":{"prefix":"extra-v","package":"packages/unlisted"}}'
fold_orphans
check 'an argument containing NUL is refused before Bash can turn it into the terminator' \
  "$([ "$rc" = 1 ] && names extra "$args_filter" && echo true)"
set_extra '{"npm":[],"patch_paths":[],"paths":["packages/unlisted/"],"changelog":{"prefix":"extra-v","package":"packages/unlisted"}}'

at_head "$daemon" "$plugin" "$unlisted" "${listed[0]}/.changie.yaml" "${listed[1]}/.changie.yaml" "$extra_config/contents"
fold_orphans
check 'a tracked directory cannot supply the configuration used to render the fragment' \
  "$([ "$rc" = 1 ] && names "$extra_config" "$unlisted" && echo true)"
at_head "$daemon" "$plugin" "$unlisted" "${listed[0]}/.changie.yaml" "${listed[1]}/.changie.yaml" "$extra_config"

cp "$inventory" "$inventory.normal"
for key in envoy_infra families legion_targets infra_targets contract_order legion_embed_ready worker_any_reserved; do
  jq --arg key "$key" '.[$key] = .extra | del(.extra)' "$inventory.normal" > "$inventory"
  fold_orphans
  check "a changelog family cannot overwrite the release plan key $key" \
    "$([ "$rc" = 1 ] && names "$key" .github/scripts/changelog-families.jq && echo true)"
done

for prefix in --print-paths legion-v envoy-infra-v; do
  jq --arg prefix "$prefix" '.extra.changelog.prefix = $prefix' "$inventory.normal" > "$inventory"
  fold_orphans
  check "the guard refuses an unusable release tag prefix $prefix even when both packages render" \
    "$([ "$rc" = 1 ] && names extra prefix .github/scripts/changelog-families.jq && echo true)"
done
mv "$inventory.normal" "$inventory"

cp "$package_file" .github/changelog-packages
fold_orphans
check 'a planned package omitted from the list is refused by package and list path' \
  "$([ "$rc" = 1 ] && names packages/unlisted "$inventory" .github/changelog-packages && echo true)"

jq 'del(.extra)' "$inventory" > "$inventory.without-extra"
mv "$inventory.without-extra" "$inventory"
at_head "$daemon" "$plugin" "${listed[0]}/.changie.yaml" "${listed[1]}/.changie.yaml"
fold_orphans
check 'the real release wiring accepts the tracked publishing packages' "$([ "$rc|$out" = '0|' ] && echo true)"
envoy=packages/pi-envoy/.changes/unreleased/pr10-Added-20260101-000000.yaml
at_head "$envoy" packages/pi-envoy/.changie.yaml
fold_orphans
check 'the registered Pi Envoy prefix can publish the tracked fixture' "$([ "$rc|$out" = '0|' ] && echo true)"
cp "$inventory" "$inventory.original"
for prefix in pi-envoy-next-v pi-envoy-v1; do
  jq --arg prefix "$prefix" '.pi_envoy.changelog.prefix = $prefix' "$inventory.original" > "$inventory"
  fold_orphans
  check "the early guard refuses the mismatched Pi Envoy tag prefix $prefix" \
    "$([ "$rc" = 1 ] && names pi_envoy packages/pi-envoy "$prefix" && echo true)"
done
mv "$inventory.original" "$inventory"

cp "$workflow" "$workflow.original"
for missing in plan reserve upload; do
  case $missing in
    plan) sed '/^      legion_notes:/d' "$workflow.original" > "$workflow" ;;
    reserve) sed '/^      legion_state:.*steps.reserve.outputs/d' "$workflow.original" > "$workflow" ;;
    upload) sed 's|release-notes/legion/release-notes.md|release-notes/pi_envoy/release-notes.md|' \
      "$workflow.original" > "$workflow" ;;
  esac
  fold_orphans
  check "a lost $missing connection for a known release fails the same early guard" \
    "$([ "$rc" = 1 ] && names legion "$workflow" && echo true)"
done
mv "$workflow.original" "$workflow"

worker=.github/workflows/worker-image.yaml
cp "$worker" "$worker.original"
for fault in download file shorter longer; do
  case "$fault" in
    download) yq 'del(.jobs.publish.steps[] | select(.id == "download_pi_envoy_notes"))' "$worker.original" > "$worker" ;;
    file) yq '(.jobs.publish.steps[] | select(.id == "pi_envoy_release").env.RELEASE_NOTES_FILE) = "/dev/null"' "$worker.original" > "$worker" ;;
    shorter) yq '(.jobs.publish.steps[] | select(.id == "pi_envoy_release").run) |= sub("\\$RELEASE_TAG", "pi-envoy-1.2.3")' "$worker.original" > "$worker" ;;
    longer) yq '(.jobs.publish.steps[] | select(.id == "pi_envoy_release").run) |= sub("\\$RELEASE_TAG", "pi-envoy-v11.2.3")' "$worker.original" > "$worker" ;;
  esac
  fold_orphans
  case "$fault" in
    download) diagnostic='needs one notes download from the plan' ;;
    file) diagnostic='publisher must pass the downloaded notes file' ;;
    *) diagnostic='publisher must pass the planned tag' ;;
  esac
  check "the full early guard rejects the Pi Envoy $fault connection" \
    "$([ "$rc" = 1 ] && names "release family pi_envoy $diagnostic" && echo true)"
done
mv "$worker.original" "$worker"

reserve=.github/scripts/release-reserve-plan.sh
cp "$reserve" "$reserve.original"
sed '/reservation=.* --reserve "\$tag"/s/^\( *\)\(.*\)$/\1if [ "$family" = pi_envoy ]; then reservation=state=reserved; else \2; fi/' \
  "$reserve.original" > "$reserve"
fold_orphans
check 'the full early guard refuses a changed reservation helper before it runs' \
  "$([ "$rc" = 1 ] && names .github/scripts/release-reserve-plan.sh dispatch-grant-backfill.yaml:reserve_releases:reserve && ! names 'needs one reservation from the plan' && echo true)"
mv "$reserve.original" "$reserve"

cp "$workflow" "$workflow.original"
for disabled in plan reserve; do
  STAGE=$disabled yq '(.jobs[].steps[] | select(.id == strenv(STAGE)).if) = false' "$workflow.original" > "$workflow"
  fold_orphans
  check "the full early guard refuses the disabled $disabled helper step" \
    "$([ "$rc" = 1 ] && names "release $disabled helper step" && echo true)"
done
mv "$workflow.original" "$workflow"

exit "$failed"
