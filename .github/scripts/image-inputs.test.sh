#!/usr/bin/env bash
# image-inputs.sh's three verbs over a fixture checkout: the build job's check of the prepared files
# it downloaded, the inputs job's copy of the files Bazel fetched, and the fill's scratch repository
# cache kept to the files the locks name. The checkout holds the real script, its library, the
# installer and ci_images.py, and two recipes with a lock and a sources.lock each; a stand-in Bazel
# logs each call, answers `info` and `cquery` from the fixture, and writes into the repository
# cache a build names the content-addressed files that build would fetch.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export LC_ALL=C
noble=20261218T000000Z

root="$work/checkout"
mkdir -p "$root/.github/scripts" "$root/.github/docker/apt" "$root/.github/pgvector-textsearch/apt" \
  "$root/.github/tar-build" "$work/bytes"
for file in image-inputs.sh apt-lock-lib.sh apt-install-locked.sh ci_images.py; do
  ln -s "$script_dir/$file" "$root/.github/scripts/$file"
done
for dockerfile in docker/browser pgvector-textsearch/pgvector-textsearch tar-build/tar-build; do
  echo 'FROM scratch' > "$root/.github/$dockerfile.Dockerfile"
done

# stand_in <filename>: writes the bytes of a prepared file and prints their SHA-256.
stand_in() {
  printf 'stand-in bytes of %s\n' "$1" > "$work/bytes/$1"
  sha256=$(sha256sum "$work/bytes/$1")
  printf '%s\n' "${sha256%% *}"
}

# recipe_lock <context> <stem> <arch> <package...>: an apt lock of noble rows of those packages,
# each at the SHA-256 of its stand-in bytes.
recipe_lock() {
  local context=$1 stem=$2 arch=$3 name filename
  shift 3
  {
    printf '%s\n' '# apt-lock-v1' \
      '# base: ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f' \
      '# distribution: ubuntu' '# suite: noble' "# snapshot: $noble" '# architectures: amd64' "# packages: $*" \
      "# architecture: $arch" \
      '# index_digest: sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f' \
      '# platform_digest: sha256:ee15712262f017b8157421b212b12099146645f44b1bc5c0514cbbe6a229b1d0' \
      '# packages'
    for name do
      filename="${name}_1.0-1_${arch}.deb"
      printf '%s 1.0-1 %s %s %s https://snapshot.ubuntu.com/ubuntu/%s/pool/main/x/%s/%s\n' \
        "$name" "$arch" "$(stand_in "$filename")" "$filename" "$noble" "$name" "$filename"
    done
  } > "$root/.github/$context/apt/$stem.$arch.lock"
}
recipe_lock docker browser amd64 jq unzip
recipe_lock docker textsearch-build amd64 make
recipe_lock pgvector-textsearch builder amd64 gcc
textsearch=pg_textsearch-fa142d049d08eac45a263f5abc250c8877ae076e.tar.gz
key=pgdg-ACCC4CF8.asc
printf '%s\n' '# sources-lock-v1' \
  "$textsearch $(stand_in "$textsearch") https://github.com/timescale/pg_textsearch/archive/fa142d049d08eac45a263f5abc250c8877ae076e.tar.gz" \
  "$key $(stand_in "$key") https://www.postgresql.org/media/keys/ACCC4CF8.asc" \
  > "$root/.github/docker/sources.lock"
printf '%s\n' '# sources-lock-v1' \
  "$textsearch $(stand_in "$textsearch") https://github.com/timescale/pg_textsearch/archive/fa142d049d08eac45a263f5abc250c8877ae076e.tar.gz" \
  > "$root/.github/pgvector-textsearch/sources.lock"
browser_files="$key
$textsearch
jq_1.0-1_amd64.deb
make_1.0-1_amd64.deb
unzip_1.0-1_amd64.deb"

# The stand-in Bazel. A build of @ci_image_inputs_<recipe>_<arch>//:files writes that recipe's
# files under external/ of a stand-in execution root, and, with --repository_cache, each file's
# content-addressed entry there, beside an entry of a module archive no lock names. cquery prints
# the files' execution root paths.
cat > "$work/bazel" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$STUB_LOG"
case $1 in
  info) echo "$STUB_EXECROOT" ;;
  build)
    cache=
    for argument do
      case $argument in --repository_cache=*) cache=${argument#--repository_cache=} ;; esac
    done
    target=${*: -1}
    repo=${target#@}
    repo=${repo%%//*}
    mkdir -p "$STUB_EXECROOT/external/$repo"
    while read -r file; do
      [ -n "$file" ] || continue
      cp "$STUB_BYTES/$file" "$STUB_EXECROOT/external/$repo/$file"
      if [ -n "$cache" ]; then
        digest=$(sha256sum "$STUB_BYTES/$file")
        mkdir -p "$cache/content_addressable/sha256/${digest%% *}"
        cp "$STUB_BYTES/$file" "$cache/content_addressable/sha256/${digest%% *}/file"
      fi
    done < "$STUB_FILES/$repo"
    if [ -n "$cache" ]; then
      mkdir -p "$cache/content_addressable/sha256/0000000000000000000000000000000000000000000000000000000000000000"
      echo 'a module archive' > "$cache/content_addressable/sha256/0000000000000000000000000000000000000000000000000000000000000000/file"
    fi
    ;;
  cquery)
    target=${*: -1}
    repo=${target#@}
    repo=${repo%%//*}
    while read -r file; do
      [ -n "$file" ] && echo "external/$repo/$file"
    done < "$STUB_FILES/$repo"
    ;;
  *) exit 97 ;;
esac
SH
chmod +x "$work/bazel"
mkdir -p "$work/files"
printf '%s\n' "$browser_files" > "$work/files/ci_image_inputs_browser_amd64"
printf '%s\n' "$textsearch" gcc_1.0-1_amd64.deb > "$work/files/ci_image_inputs_pgvector_textsearch_amd64"

run() { # run <verb> <argument...>: image-inputs.sh in the checkout, with the stand-in Bazel
  : > "$work/log"
  rm -rf "$work/execroot"
  status=0
  output=$(cd "$root" && BAZEL="$work/bazel" STUB_LOG="$work/log" STUB_EXECROOT="$work/execroot" \
    STUB_BYTES="$work/bytes" STUB_FILES="$work/files" .github/scripts/image-inputs.sh "$@" 2>&1) || status=$?
}

prepared() { # prepared <directory>: a directory holding each browser file at its stand-in bytes
  rm -rf "$1"
  mkdir -p "$1"
  while read -r file; do cp "$work/bytes/$file" "$1/$file"; done <<<"$browser_files"
}

echo 'case: the build job accepts the prepared files its locks name and adds its own installer'
prepared "$work/inputs"
run check .github/docker amd64 "$work/inputs"
check 'exits 0' "$(is "$status" 0)"
if [ "$status" -ne 0 ]; then printf '%s\n' "$output"; fi
check 'the directory holds the prepared files, the installer and its library' \
  "$(is "$(ls "$work/inputs")" "$(printf '%s\n' "$browser_files" apt-install-locked.sh apt-lock-lib.sh | sort)")"
check "the installer is this checkout's" \
  "$(cmp -s "$work/inputs/apt-install-locked.sh" "$script_dir/apt-install-locked.sh" && echo true || echo false)"
check "and so is its library" \
  "$(cmp -s "$work/inputs/apt-lock-lib.sh" "$script_dir/apt-lock-lib.sh" && echo true || echo false)"

echo 'case: a prepared file whose bytes disagree with its lock row is refused'
prepared "$work/inputs"
echo 'other bytes' > "$work/inputs/unzip_1.0-1_amd64.deb"
run check .github/docker amd64 "$work/inputs"
check 'exits 1' "$(is "$status" 1)"
check 'names the file' "$(contains "$output" 'unzip_1.0-1_amd64.deb: FAILED')"
check 'adds no installer' "$(is "$([ -e "$work/inputs/apt-install-locked.sh" ] && echo true || echo false)" false)"

echo 'case: a file no lock row names is refused, a script among them'
prepared "$work/inputs"
echo 'exit 0' > "$work/inputs/apt-install-locked.sh"
run check .github/docker amd64 "$work/inputs"
check 'exits 1' "$(is "$status" 1)"
check 'names the file' "$(contains "$output" 'holds apt-install-locked.sh, which no lock row of .github/docker names')"

echo 'case: a file a lock row names and the directory lacks is refused'
prepared "$work/inputs"
rm "$work/inputs/$key"
run check .github/docker amd64 "$work/inputs"
check 'exits 1' "$(is "$status" 1)"
check 'names the file' "$(contains "$output" "holds no regular file $key")"

echo "case: the inputs job copies the files of its recipe's filegroup and checks them"
rm -rf "$work/out"
run prepare .github/docker/browser.Dockerfile amd64 "$work/out"
check 'exits 0' "$(is "$status" 0)"
if [ "$status" -ne 0 ]; then printf '%s\n' "$output"; fi
check 'builds the filegroup of the recipe and architecture' \
  "$(contains "$(cat "$work/log")" '^build @ci_image_inputs_browser_amd64//:files$')"
check 'copies its files and adds no script' "$(is "$(ls "$work/out")" "$(sort <<<"$browser_files")")"
check 'as files, not links' "$(is "$(find "$work/out" -type l | wc -l)" 0)"

echo 'case: the inputs job refuses a filegroup that lacks a locked file'
printf '%s\n' "$textsearch" > "$work/files/ci_image_inputs_pgvector_textsearch_amd64"
rm -rf "$work/out"
run prepare .github/pgvector-textsearch/pgvector-textsearch.Dockerfile amd64 "$work/out"
check 'exits 1' "$(is "$status" 1)"
check 'names the missing file' "$(contains "$output" 'holds no regular file gcc_1.0-1_amd64.deb')"
printf '%s\n' "$textsearch" gcc_1.0-1_amd64.deb > "$work/files/ci_image_inputs_pgvector_textsearch_amd64"

echo "case: the fill keeps the scratch cache to every amd64 recipe's locked files"
cache="$work/cache"
rm -rf "$cache"
run fill X64 "$cache"
check 'exits 0' "$(is "$status" 0)"
if [ "$status" -ne 0 ]; then printf '%s\n' "$output"; fi
check 'builds the browser filegroup with the scratch cache' \
  "$(contains "$(cat "$work/log")" "^build --repository_cache=$cache @ci_image_inputs_browser_amd64//:files$")"
check 'and the pgvector-textsearch filegroup' \
  "$(contains "$(cat "$work/log")" "^build --repository_cache=$cache @ci_image_inputs_pgvector_textsearch_amd64//:files$")"
expected=$(for file in $browser_files gcc_1.0-1_amd64.deb; do sha256sum "$work/bytes/$file"; done | awk '{ print $1 }' | sort -u)
check 'keeps exactly the content-addressed files the locks name' \
  "$(is "$(ls "$cache/content_addressable/sha256")" "$expected")"

echo 'case: the fill refuses a build that left a locked file out of the cache'
printf '%s\n' "$textsearch" > "$work/files/ci_image_inputs_pgvector_textsearch_amd64"
rm -rf "$cache"
run fill X64 "$cache"
check 'exits 1' "$(is "$status" 1)"
check 'names the SHA-256 it lacks' \
  "$(contains "$output" "holds no content-addressed file $(sha256sum "$work/bytes/gcc_1.0-1_amd64.deb" | cut -d' ' -f1)")"

echo 'case: an architecture no runner of the fill names is refused'
run fill RISCV64 "$cache"
check 'exits 1' "$(is "$status" 1)"
check 'names it' "$(contains "$output" 'no recipe architecture for runner architecture RISCV64')"

summary 'image-inputs.sh check, prepare and fill over a fixture checkout and a stand-in Bazel'
