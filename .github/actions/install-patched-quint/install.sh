#!/usr/bin/env bash
# .github/actions/install-patched-quint/install.sh <tools dir>
#
# Fetches the pinned @informalsystems/quint npm tarball named by the `quint-npm` row of
# .github/ci-tools.yaml, unpacks it, applies the repository's compact-export patch, installs its
# runtime dependencies without running package scripts, verifies the SHA-256 digest of every
# patched file against patched-files.sha256 beside this script, and writes a wrapper executable
# for `quint compile --target=tlaplus`.
#
# Every log line goes to stderr. Standard output is one `NAME=value` line (`QUINT_TLC_COMPILE`),
# matching the stdout protocol of .github/actions/install-model-tools/install.sh.
set -euo pipefail

usage() {
  echo "usage: $0 <tools dir>" >&2
  exit 2
}

[[ $# -eq 1 ]] || usage
dest=$1
[[ -n $dest && $dest != -* ]] || usage

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd -- "$script_dir/../../.." && pwd)
# shellcheck source=../../scripts/ci-tools.sh
source "$repo_root/.github/scripts/ci-tools.sh"

patch_file="$script_dir/quint-0.35.0-compact-export.patch"
checksums_file="$script_dir/patched-files.sha256"
expected_patch_digest="9a3dfb56bb37c7da84f3202f0ea4244ad03f7c34919a211c1e2ddcb06a4878cf"

for tool in curl node npm patch python3 sha256sum tar; do
  command -v -- "$tool" >/dev/null 2>&1 || {
    echo "install-patched-quint: missing required tool '$tool' on PATH" >&2
    exit 1
  }
done

actual_patch_digest=$(sha256sum -- "$patch_file" | awk '{print $1}')
if [[ $actual_patch_digest != "$expected_patch_digest" ]]; then
  echo "install-patched-quint: $patch_file digest mismatch: got $actual_patch_digest, expected $expected_patch_digest" >&2
  exit 1
fi

mkdir -p -- "$dest"
dest=$(cd -- "$dest" && pwd)
pkg_dir="$dest/package"
wrapper="$dest/quint-tlc-compile"
marker="$dest/.ci-tools-quint-npm"

tarball_digest=$(ci_tools_field quint-npm digest)
expected_marker="$tarball_digest:$expected_patch_digest"

if [[ -f $marker && -x $wrapper && -d $pkg_dir/node_modules ]] &&
  [[ $(<"$marker") == "$expected_marker" ]] &&
  (cd -- "$pkg_dir" && sha256sum -c --quiet -- "$checksums_file"); then
  echo "install-patched-quint: reusing verified patched Quint in $pkg_dir" >&2
  printf 'QUINT_TLC_COMPILE=%s\n' "$wrapper"
  exit 0
fi

work=$(mktemp -d -- "$dest/.work.XXXXXX")
trap 'rm -rf -- "$work"' EXIT

tarball="$work/quint.tgz"
ci_tools_fetch quint-npm "$tarball" >&2

mkdir -p -- "$work/unpacked"
tar -xzf "$tarball" -C "$work/unpacked"
if [[ ! -d $work/unpacked/package ]]; then
  echo "install-patched-quint: expected package/ directory inside quint-npm tarball" >&2
  exit 1
fi

patch --batch --fuzz=0 -d "$work/unpacked/package" -p1 -i "$patch_file" >&2

# Install only runtime dependencies with --ignore-scripts so the upstream `prepare` script
# (which deletes dist/ and runs tsc) never runs, and --no-package-lock so package.json stays
# untouched for the checksum check below.
(
  cd -- "$work/unpacked/package"
  npm install --omit=dev --ignore-scripts --no-audit --no-fund --no-package-lock >&2
  sha256sum -c -- "$checksums_file" >&2
)

rm -rf -- "$pkg_dir"
mv -- "$work/unpacked/package" "$pkg_dir"

cat >"$wrapper" <<EOF
#!/usr/bin/env bash
set -euo pipefail
exec node --max-old-space-size="\${QUINT_TLC_COMPILE_HEAP_MB:-8192}" "$pkg_dir/dist/src/cli.js" "\$@"
EOF
chmod +x -- "$wrapper"

printf '%s\n' "$expected_marker" >"$marker"
printf 'QUINT_TLC_COMPILE=%s\n' "$wrapper"
