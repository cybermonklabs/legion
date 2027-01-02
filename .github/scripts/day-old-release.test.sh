#!/usr/bin/env bash
# The release that Dispatch's two-build tests take as the older one: day-old-release.sh, and the line
# that home-rc.sh writes for Bazel from it.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
setup=$script_dir/../actions/setup-bazel
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

mkdir "$work/home" "$work/bin" "$work/answers"
export HOME="$work/home" RUNNER_TEMP="$work" GIT_CONFIG_NOSYSTEM=1 PATH="$work/bin:$PATH" ANSWERS="$work/answers"
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test
git config --global "url.file://$work/origin.insteadOf" https://github.com/cybermonklabs/legion.git
git init -q -b main "$work/origin"
git -C "$work/origin" config uploadpack.allowFilter true
cat > "$work/bin/curl" << 'SH'
#!/usr/bin/env bash
if [[ ${!#} =~ ^https://github\.com/cybermonklabs/legion/releases/download/([^/]+)/SHA256SUMS$ ]]; then
  cat "$ANSWERS/${BASH_REMATCH[1]}" 2> /dev/null || echo 302
else
  echo "curl: not a checksum file of a release: $*" >&2
  exit 2
fi
SH
chmod +x "$work/bin/curl"

now=1798800000
pins=packages/envoy/scripts/dispatch-build-pins.txt
mkdir -p "$work/origin/${pins%/*}"
# pin <commit>: what the next commit on origin's main names as the previous release.
pin() { echo "PREVIOUS_RELEASE_COMMIT=$1" > "$work/origin/$pins"; }
# commit <hours before now> [<tag>]: a commit of that age on origin's main, and its hash.
commit() {
  git -C "$work/origin" add "$pins"
  GIT_COMMITTER_DATE="$((now - $1 * 3600)) +0000" git -C "$work/origin" commit -q --allow-empty -m "$1 hours"
  if [[ -n ${2:-} ]]; then git -C "$work/origin" tag "$2"; fi
  git -C "$work/origin" rev-parse HEAD
}
pin 0000000000000000000000000000000000000000
too_old=$(commit 60 legion-envoy-v9.0.0)
wanted=$(commit 25 legion-envoy-v10.0.0)
too_new=$(commit 23 legion-envoy-v11.0.0)
pin "$too_old"
tested=$(commit 0)
git clone -q --depth=1 "file://$work/origin" "$work/checkout"
cd "$work/checkout"

find_release() { bash "$setup/day-old-release.sh" "$1" 2> "$work/err" || echo "exit $?"; }
# previous_of <tested commit>: what home-rc.sh tells Bazel for a job that tests that commit.
previous_of() {
  TESTED_SHA=$1 bash "$setup/home-rc.sh" > /dev/null 2> "$work/err" || echo "exit $?"
  sed -n 's/^common:ci --repo_env=TWO_BUILDS_PREVIOUS=//p' "$HOME/.bazelrc"
}

echo "Case: releases of 60, 25 and 23 hours"
check "the release of 25 hours is taken" "$(is "$(find_release "$tested")" "$wanted")"
check "home-rc.sh gives it to Bazel" "$(is "$(previous_of "$tested")" "$wanted")"
check "a checkout without the tested commit dates the release by its own" "$(is "$(previous_of "$too_old")" "$wanted")"

echo "Case: the tested commit pins the release of 23 hours"
pin "$too_new"
pinning=$(commit 0)
git fetch -q --depth=1 origin main
check "the pinned release is taken" "$(is "$(find_release "$pinning")" "$too_new")"
check "home-rc.sh gives it to Bazel" "$(is "$(previous_of "$pinning")" "$too_new")"
echo 404 > "$work/answers/legion-envoy-v11.0.0"
check "the release of 25 hours is taken where the pinned one was never published" "$(is "$(find_release "$pinning")" "$wanted")"
rm "$work/answers/legion-envoy-v11.0.0"

echo "Case: the tested commit pins nothing"
echo "BASE_COMMIT=$too_new" > "$work/origin/$pins"
unpinned=$(commit 0)
git fetch -q --depth=1 origin main
check "the search fails" "$(is "$(find_release "$unpinned")" "exit 1")"
check "it names the missing pin" "$(contains "$(< "$work/err")" "gives no PREVIOUS_RELEASE_COMMIT")"

echo "Case: the tag of 25 hours was never published"
echo 404 > "$work/answers/legion-envoy-v10.0.0"
check "the release of 60 hours is taken" "$(is "$(find_release "$tested")" "$too_old")"
check "home-rc.sh gives it to Bazel" "$(is "$(previous_of "$tested")" "$too_old")"

echo "Case: GitHub does not say whether the tag of 25 hours is published"
echo 503 > "$work/answers/legion-envoy-v10.0.0"
check "the search fails" "$(is "$(find_release "$tested")" "exit 1")"
check "home-rc.sh leaves the pin in force" "$(is "$(previous_of "$tested")" "")"
check "home-rc.sh warns" "$(contains "$(< "$work/err")" "::warning::home-rc: ")"

echo "Case: the release of 25 hours has an annotated tag"
rm "$work/answers/legion-envoy-v10.0.0"
git -C "$work/origin" tag -f -a -m annotated legion-envoy-v10.0.0 "$wanted" > /dev/null
check "its commit is taken" "$(is "$(find_release "$tested")" "$wanted")"
check "home-rc.sh gives that commit to Bazel" "$(is "$(previous_of "$tested")" "$wanted")"

echo "Case: no release is a day old"
git -C "$work/origin" tag -d legion-envoy-v9.0.0 legion-envoy-v10.0.0 > /dev/null
check "the search fails" "$(is "$(find_release "$tested")" "exit 1")"
check "home-rc.sh leaves the pin in force" "$(is "$(previous_of "$tested")" "")"
check "home-rc.sh warns" "$(contains "$(< "$work/err")" "::warning::home-rc: ")"

summary "the day-old release"
