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
[ "$#" = 8 ] && [ "$1 $2 $3 $4 $5 $6 $7" = 'api graphql -f owner=example -f name=project -f' ] && \
  [ "$(grep -o 'tagName: "[^"]*"' <<< "$8")" = 'tagName: "envoy-infra-v1.2.3"' ] || { echo "unexpected request: $*" >&2; exit 2; }
printf '{"data":{"repository":{"r0":{"isDraft":false,"isPrerelease":false}}}}\n'
SH
chmod +x "$work/bin/gh"

repo=$work/repo
infra=$repo/packages/envoy/infra
mkdir -p "$repo/.github/scripts" "$repo/scripts" \
  "$infra/cmd/envoy-infra" "$infra/aws-provider" "$repo/packages/envoy/shared" \
  "$repo/docs" "$repo/runner"
for script in release-plan.sh release-bump.sh release-push.sh; do
  ln -s "$script_dir/$script" "$repo/.github/scripts/$script"
done
printf '{"envoy-infra":["linux/amd64","darwin/arm64"]}\n' > "$repo/.github/envoy-infra-targets.json"
printf '{}\n' > "$infra/aws-provider/pins.json"
printf '#!/usr/bin/env bash\n' > "$repo/scripts/go-third-party-notices.sh"
: > "$repo/go.sum"
printf 'package shared\nconst Value = "dependency"\n' > "$repo/packages/envoy/shared/shared.go"
printf 'module example.com/repository\n\ngo 1.22\n' > "$repo/go.mod"
printf 'package main\nimport "example.com/repository/packages/envoy/shared"\nfunc main() { println(shared.Value) }\n' \
  > "$infra/cmd/envoy-infra/main.go"
git -C "$repo" init -q -b main
git init -q --bare "$work/origin.git"
git -C "$repo" remote add origin "$work/origin.git"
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
      printf '\n// metadata-only change\n' >> "$repo/go.mod"
      git -C "$repo" add go.mod
      git -C "$repo" commit -qm 'fix: module metadata changes'
      want=$'skip=false\nsuperseded=false\nversion=1.2.4\nprevious=1.2.3\ntag=envoy-infra-v1.2.4\nnotes=false'
      ;;
  esac
  status=0
  output=$(cd "$repo" && PATH="$work/bin:$PATH" \
    GITHUB_REPOSITORY=example/project RUNNER_TEMP="$repo/runner" \
    bash "$script_dir/release-plan-envoy-infra.sh" 2> "$work/$change.stderr") || status=$?
  check "$change computes the release ($output; $(cat "$work/$change.stderr"))" \
    "$(is "$status|$output" "0|$want")"
  paths_valid=true
  while IFS= read -r path; do
    [[ $path == '  '* ]] || continue
    path=${path#'  '}
    if [ -z "$path" ] || [ ! -e "$repo/$path" ]; then paths_valid=false; fi
  done < "$work/$change.stderr"
  check "$change lists existing dependency paths alone" "$paths_valid"
done

summary 'infra release paths'
