#!/usr/bin/env bash
set -euo pipefail

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mode=${1:-all}
case $mode in all|workspace|root|root-off) ;; *) exit 2 ;; esac

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=Fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=Fixture GIT_COMMITTER_EMAIL=fixture@example.invalid
export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=commit.gpgsign GIT_CONFIG_VALUE_0=false
export GIT_CONFIG_KEY_1=tag.gpgSign GIT_CONFIG_VALUE_1=false
export GOTOOLCHAIN=local GOENV=off GOPROXY=off GOSUMDB=off GOFLAGS=-mod=readonly
export GONOPROXY='' GOPRIVATE='' GOINSECURE=''
unset GOWORK
mkdir "$work/bin"
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
[ "$#" = 4 ] && [ "$1" = api ] && \
  [ "$2" = repos/example/project/releases/tags/envoy-infra-v1.2.3 ] && [ "$3" = --jq ] || exit 2
printf 'public\n'
SH
chmod +x "$work/bin/gh"

for layout in workspace root root-off; do
  if [ "$mode" != all ] && [ "$mode" != "$layout" ]; then continue; fi
  repo=$work/$layout
  infra=$repo/packages/envoy/infra
  mkdir -p "$repo/.github/scripts" "$repo/scripts" "$repo/tools/pinned/go-licenses" \
    "$infra/cmd/envoy-infra" "$infra/aws-provider" "$repo/packages/envoy/shared" \
    "$repo/docs" "$repo/runner"
  for script in release-plan.sh release-bump.sh; do
    ln -s "$script_dir/$script" "$repo/.github/scripts/$script"
  done
  printf '{"envoy-infra":["linux/amd64","darwin/arm64"]}\n' > "$repo/.github/envoy-infra-targets.json"
  printf '{}\n' > "$infra/aws-provider/pins.json"
  printf '#!/usr/bin/env bash\n' > "$repo/scripts/go-third-party-notices.sh"
  printf 'module example.com/pinned\n\ngo 1.22\n' > "$repo/tools/pinned/go-licenses/go.mod"
  : > "$repo/tools/pinned/go-licenses/go.sum"
  printf 'package shared\nconst Value = "dependency"\n' > "$repo/packages/envoy/shared/shared.go"
  if [ "$layout" = workspace ]; then
    printf 'module example.com/envoy\n\ngo 1.22\n' > "$repo/packages/envoy/go.mod"
    printf 'module example.com/infra\n\ngo 1.22\n\nrequire example.com/envoy v0.0.0\n' > "$infra/go.mod"
    printf 'go 1.22\n\nuse (\n\t./packages/envoy\n\t./packages/envoy/infra\n)\n' > "$repo/go.work"
    printf 'package main\nimport "example.com/envoy/shared"\nfunc main() { println(shared.Value) }\n' \
      > "$infra/cmd/envoy-infra/main.go"
    metadata=go.work
  else
    printf 'module example.com/repository\n\ngo 1.22\n' > "$repo/go.mod"
    printf 'package main\nimport "example.com/repository/packages/envoy/shared"\nfunc main() { println(shared.Value) }\n' \
      > "$infra/cmd/envoy-infra/main.go"
    metadata=go.mod
  fi
  git -C "$repo" init -q -b main
  git init -q --bare "$work/$layout-origin.git"
  git -C "$repo" remote add origin "$work/$layout-origin.git"
  git -C "$repo" add .
  git -C "$repo" commit -qm 'chore: release fixture'
  git -C "$repo" tag envoy-infra-v1.2.3
  git -C "$repo" push -q origin refs/tags/envoy-infra-v1.2.3
  printf 'unrelated\n' > "$repo/docs/unrelated.md"
  git -C "$repo" add docs/unrelated.md
  git -C "$repo" commit -qm 'feat: unrelated documentation'

  for change in unrelated dependency metadata; do
    case $change in
      unrelated) want=$'skip=true\nsuperseded=false\nversion=\nprevious=1.2.3\nnotes=false' ;;
      dependency)
        printf 'package shared\nconst Value = "changed dependency"\n' > "$repo/packages/envoy/shared/shared.go"
        git -C "$repo" add packages/envoy/shared/shared.go
        git -C "$repo" commit -qm 'feat: linked package changes'
        want=$'skip=false\nsuperseded=false\nversion=1.3.0\nprevious=1.2.3\ntag=envoy-infra-v1.3.0\nnotes=false'
        ;;
      metadata)
        git -C "$repo" tag -f envoy-infra-v1.2.3 >/dev/null
        git -C "$repo" push -q -f origin refs/tags/envoy-infra-v1.2.3
        printf '\n// metadata-only change\n' >> "$repo/$metadata"
        git -C "$repo" add "$metadata"
        git -C "$repo" commit -qm 'fix: module metadata changes'
        want=$'skip=false\nsuperseded=false\nversion=1.2.4\nprevious=1.2.3\ntag=envoy-infra-v1.2.4\nnotes=false'
        ;;
    esac
    status=0
    environment=(-u GOWORK)
    if [ "$layout" = root-off ]; then environment=(GOWORK=off); fi
    output=$(cd "$repo" && env "${environment[@]}" PATH="$work/bin:$PATH" \
      GITHUB_REPOSITORY=example/project RUNNER_TEMP="$repo/runner" \
      bash "$script_dir/release-plan-envoy-infra.sh" 2> "$work/$layout-$change.stderr") || status=$?
    check "$layout $change computes the release ($output; $(cat "$work/$layout-$change.stderr"))" \
      "$(is "$status|$output" "0|$want")"
    paths_valid=true
    while IFS= read -r path; do
      [[ $path == '  '* ]] || continue
      path=${path#'  '}
      if [ -z "$path" ] || [ "$path" = off ] || [ ! -e "$repo/$path" ]; then paths_valid=false; fi
    done < "$work/$layout-$change.stderr"
    check "$layout $change lists existing dependency paths without an empty or off entry" "$paths_valid"
  done
done

summary 'infra release metadata follows either module layout'
