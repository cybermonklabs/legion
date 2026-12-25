#!/usr/bin/env bash
set -euo pipefail

[ $# -eq 1 ] || {
  echo "::error::verify-build.sh: usage: verify-build.sh <tar outside the repository>" >&2
  exit 2
}
tar_file=$1

package_dir=$(CDPATH='' cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
repo_root=$(cd "$package_dir/../.." && pwd -P)

tar_dir=$(CDPATH='' cd "$(dirname -- "$tar_file")" 2>/dev/null && pwd -P) || {
  echo "::error::verify-build.sh: the directory of $tar_file does not exist" >&2
  exit 2
}
tar_file=$tar_dir/$(basename -- "$tar_file")
case $tar_dir/ in
  "$repo_root"/*)
    echo "::error::verify-build.sh: $tar_file is inside the repository ($repo_root); name a tar outside it, such as under \$TMPDIR" >&2
    exit 2
    ;;
esac

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
first=$scratch/first
second=$scratch/second

cd "$package_dir"
bun scripts/build.ts --out "$first"
bun scripts/build.ts --out "$second"
if ! differ=$(diff -r -q "$first/dist" "$second/dist" && diff -r -q "$first/legion" "$second/legion"); then
  echo "::error::verify-build.sh: two builds of this tree differ, so its build is not reproducible and the release would publish one run's output: ${differ//$'\n'/; }" >&2
  exit 1
fi

tar -cf "$tar_file" -C "$first" dist legion
"$repo_root/.github/scripts/release-push.sh" check-built "$tar_file"
echo "verify-build.sh: $tar_file holds a build the release publishes"
