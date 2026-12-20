#!/usr/bin/env bash
# Installs the toolchain that a Bun checkout pins: on a GitHub-hosted runner (x64 Ubuntu or arm64 macOS, with
# passwordless sudo), or as root in a plain ubuntu:24.04 container that has git, curl, ca-certificates, xz-utils, unzip
# and python3.
#
#   setup-toolchain.sh build <tree>   what `node scripts/build.ts` needs to build <tree> on this host
#   setup-toolchain.sh node <tree>    only the Node.js that runs <tree>/scripts/runner.node.ts
#
# Versions and checksums come from <tree>/scripts/build/ci-images/spec.ts (`pins`, `locations`) and
# <tree>/rust-toolchain.toml, so a tree on upstream main installs main's pins. spec.ts is TypeScript that imports
# other build scripts; official Bun 1.4.5 (omp-ci/bun-rel.sh, checked by its SHA-256) reads it.
#
# Downloads go under $OMP_TOOLCHAIN (default ~/omp-toolchain). Each component there keeps a record of the pin it was
# installed from; a component already there whose record matches the pin is kept, and every tool is asked its version
# on every run. The rest goes elsewhere: distribution packages, Homebrew's LLVM (the way
# spec.ts installs LLVM on macOS), and the pinned ninja, which goes where spec.ts puts it (`locations.bunNinja`), the
# first place scripts/build/ninja-release.ts looks. New PATH entries and variables go to $GITHUB_PATH and $GITHUB_ENV
# when they are set, and always to $OMP_TOOLCHAIN/env.sh, for a shell outside Actions to source.
set -euo pipefail

die() {
  echo "setup-toolchain.sh: $*" >&2
  exit 1
}

[ $# -eq 2 ] || die "usage: setup-toolchain.sh build|node <tree>"
what=$1
tree=$(cd "$2" && pwd)
[ "$what" = build ] || [ "$what" = node ] || die "usage: setup-toolchain.sh build|node <tree>"
toolchain=${OMP_TOOLCHAIN:-$HOME/omp-toolchain}
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$toolchain"
env_file="$toolchain/env.sh"
: >"$env_file"

as_root() {
  if [ "$(id -u)" = 0 ]; then "$@"; else sudo "$@"; fi
}

sha256() {
  if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}

# Downloads $1 to $2 and checks its SHA-256 against $3.
download() {
  curl -fsSL --retry 5 --retry-all-errors -o "$2" "$1"
  local actual
  actual=$(sha256 "$2")
  [ "$actual" = "$3" ] || die "$1 has sha256 $actual, the pin is $3"
}

add_path() {
  export PATH="$1:$PATH"
  # shellcheck disable=SC2016 # $PATH is expanded where env.sh is sourced.
  printf 'export PATH=%q:"$PATH"\n' "$1" >>"$env_file"
  if [ -n "${GITHUB_PATH:-}" ]; then echo "$1" >>"$GITHUB_PATH"; fi
}

add_env() {
  export "$1=$2"
  printf 'export %s=%q\n' "$1" "$2" >>"$env_file"
  if [ -n "${GITHUB_ENV:-}" ]; then echo "$1=$2" >>"$GITHUB_ENV"; fi
}

# True when component directory $1 records pin $2; the caller then keeps it instead of reinstalling.
installed() {
  [ -f "$1/.omp-pin" ] && [ "$(cat "$1/.omp-pin")" = "$2" ]
}

record() {
  echo "$2" >"$1/.omp-pin"
}

# The value of jq filter $1 over the tree's pins, failing when spec.ts no longer has it.
pin() {
  jq -er "$1" "$toolchain/pins.json" || die "spec.ts has no $1"
}

# The first line of a command's output, read whole first so that the command never writes to a closed pipe.
first_line() {
  local out
  out=$("$@")
  printf '%s\n' "${out%%$'\n'*}"
}

case "$(uname -s)-$(uname -m)" in
  Linux-x86_64) os=linux arch=x64 platform=linux-x64 node_arch=x64 cpu=x86_64 ;;
  Darwin-arm64) os=darwin arch=aarch64 platform=darwin-aarch64 node_arch=arm64 cpu=aarch64 ;;
  *) die "no toolchain for $(uname -s) $(uname -m)" ;;
esac

# Distribution packages: the build group of spec.ts's aptPackages and its brewPackages, with what this script runs
# (jq, skopeo) and the shared libraries LLVM's Linux release loads. They are not pins: a repository serves the version
# it has that day (spec.ts says so above aptPackages).
if [ "$os" = linux ] && { [ "$what" = build ] || ! command -v jq >/dev/null; }; then
  as_root apt-get update -qq
  if [ "$what" = build ]; then
    as_root env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq \
      build-essential ccache golang libtool make nasm ninja-build perl pkg-config python3 ruby \
      git jq skopeo unzip xz-utils libxml2 zlib1g libzstd1
  else
    as_root env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq jq
  fi
elif [ "$what" = build ]; then
  brew install cmake ninja nasm pkg-config golang ccache
fi

bootstrap=$("$here/bun-rel.sh" "$toolchain/bun-rel")
# shellcheck disable=SC2016 # JavaScript, not shell, reads ${process.env.OMP_TREE}.
OMP_TREE=$tree "$bootstrap" -e '
  const { pins, locations } = await import(`${process.env.OMP_TREE}/scripts/build/ci-images/spec.ts`);
  console.log(JSON.stringify({ pins, locations }));
' >"$toolchain/pins.json"

install_node() {
  local version sha dir="$toolchain/node"
  version=$(pin .pins.nodejs.version)
  sha=$(pin ".pins.nodejs.sha256[\"$platform\"]")
  if ! installed "$dir" "$version $sha"; then
    rm -rf "$dir" && mkdir -p "$dir"
    download "https://nodejs.org/dist/v$version/node-v$version-$os-$node_arch.tar.gz" "$toolchain/node.tar.gz" "$sha"
    tar -xzf "$toolchain/node.tar.gz" -C "$dir" --strip-components=1
    rm "$toolchain/node.tar.gz"
    record "$dir" "$version $sha"
  fi
  add_path "$dir/bin"
  [ "$(node --version)" = "v$version" ] || die "node is $(node --version), the pin is $version"
}

install_node
if [ "$what" = node ]; then
  exit 0
fi

install_bun() {
  local version sha dir="$toolchain/bun"
  version=$(pin .pins.bun.version)
  sha=$(pin ".pins.bun.sha256[\"$platform\"]")
  if ! installed "$dir" "$version $sha"; then
    rm -rf "$dir" && mkdir -p "$dir"
    download "https://github.com/oven-sh/bun/releases/download/bun-v$version/bun-$platform.zip" "$toolchain/bun.zip" "$sha"
    unzip -q -o "$toolchain/bun.zip" -d "$dir"
    mv "$dir/bun-$platform/bun" "$dir/bun"
    rm -rf "$dir/bun-$platform" "$toolchain/bun.zip"
    record "$dir" "$version $sha"
  fi
  # scripts/build/tools.ts findBun takes ~/.bun/bin/bun before PATH.
  mkdir -p "$HOME/.bun/bin"
  ln -sf "$dir/bun" "$HOME/.bun/bin/bun"
  add_path "$dir"
  [ "$("$HOME/.bun/bin/bun" --version)" = "$version" ] || die "the host bun is not $version"
}

install_ninja() {
  local tag sha dir
  tag=$(pin .pins.bunNinja.tag)
  sha=$(pin ".pins.bunNinja.sha256[\"$os-$arch\"]")
  dir=$(pin ".locations.bunNinja.$os")
  download "https://github.com/oven-sh/ninja/releases/download/$tag/bun-ninja-$os-$arch.zip" "$toolchain/ninja.zip" "$sha"
  as_root mkdir -p "$dir"
  as_root unzip -q -o "$toolchain/ninja.zip" ninja -d "$dir"
  rm "$toolchain/ninja.zip"
  "$dir/ninja" --version >/dev/null
}

# The programs of LLVM's release that spec.ts puts on an image (its llvmPrograms), and clang's resource directory.
llvm_members() {
  local major=$1 name
  for name in "clang-$major" clang clang++ clang-cl clang-cpp clang-format clang-tidy \
    lld ld.lld ld64.lld lld-link wasm-ld llvm-ar llvm-ranlib llvm-lib llvm-dlltool \
    llvm-objcopy llvm-strip llvm-install-name-tool llvm-bitcode-strip \
    llvm-nm llvm-readobj llvm-readelf llvm-objdump llvm-otool llvm-size llvm-strings \
    llvm-cxxfilt llvm-undname llvm-symbolizer llvm-addr2line llvm-dwarfdump llvm-config llvm-cov llvm-profdata \
    dsymutil llvm-lipo llvm-rc llvm-windres llvm-mt llvm-ml llvm-cvtres llvm-pdbutil; do
    echo "bin/$name"
  done
  echo "lib/clang/$major"
}

install_llvm() {
  local version major minor dir="$toolchain/llvm" sha root icu_dir icu_name icu_version icu_sha clang_version
  version=$(pin .pins.llvm.version)
  major=${version%%.*}
  minor=${version#*.}
  minor=${minor%%.*}
  if [ "$os" = linux ]; then
    sha=$(pin .pins.llvm.sha256.x64)
    root="LLVM-$version-Linux-X64"
    if ! installed "$dir" "$version $sha"; then
      rm -rf "$dir" && mkdir -p "$dir"
      download "https://github.com/llvm/llvm-project/releases/download/llvmorg-$version/$root.tar.xz" "$toolchain/llvm.tar.xz" "$sha"
      llvm_members "$major" | sed "s|^|$root/|" | tar -xJf "$toolchain/llvm.tar.xz" -C "$dir" --strip-components=1 -T -
      rm "$toolchain/llvm.tar.xz"
      record "$dir" "$version $sha"
    fi
    # lld and llvm-mt of LLVM's Linux release link ICU 70, which Ubuntu 24.04 does not ship (spec.ts pins.llvm.icu).
    icu_dir=$(pin .pins.llvm.icu.directory)
    icu_name=$(pin .pins.llvm.icu.name)
    icu_version=$(pin .pins.llvm.icu.version)
    icu_sha=$(pin .pins.llvm.icu.sha256.x64)
    download "http://archive.ubuntu.com/ubuntu/pool/main/$icu_dir/${icu_name}_${icu_version}_amd64.deb" "$toolchain/libicu.deb" "$icu_sha"
    as_root env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq "$toolchain/libicu.deb"
    rm "$toolchain/libicu.deb"
    add_path "$dir/bin"
  else
    # spec.ts pins no macOS build of LLVM: like spec.ts, this installs Homebrew's llvm@<major>, and
    # scripts/build/tools.ts accepts any release of the pin's major.minor.
    brew install "llvm@$major"
    add_path "$(brew --prefix "llvm@$major")/bin"
  fi
  clang_version=$(first_line clang --version | sed -n 's/.*clang version \([0-9][0-9.]*\).*/\1/p')
  case "$clang_version" in
    "$major.$minor".*) echo "setup-toolchain.sh: clang $clang_version (pin $version)" ;;
    *) die "clang is $clang_version, the pin is $version" ;;
  esac
}

install_cmake() {
  local version sha dir="$toolchain/cmake"
  if [ "$os" = darwin ]; then
    # spec.ts installs cmake on macOS from Homebrew, unpinned.
    echo "setup-toolchain.sh: $(first_line cmake --version) (Homebrew)"
    return
  fi
  version=$(pin .pins.cmake.version)
  sha=$(pin .pins.cmake.sha256.x64)
  if ! installed "$dir" "$version $sha"; then
    rm -rf "$dir" && mkdir -p "$dir"
    download "https://github.com/Kitware/CMake/releases/download/v$version/cmake-$version-linux-$cpu.sh" "$toolchain/cmake.sh" "$sha"
    sh "$toolchain/cmake.sh" --skip-license --exclude-subdir --prefix="$dir" >/dev/null
    rm "$toolchain/cmake.sh"
    record "$dir" "$version $sha"
  fi
  add_path "$dir/bin"
  [ "$(first_line cmake --version)" = "cmake version $version" ] || die "cmake is $(first_line cmake --version), the pin is $version"
}

# rustup and the pinned nightly with the minimal profile and rust-src: what the build's own pre-flight installs
# (scripts/build/tools.ts:788-798). spec.ts's other components and targets are for tools the build does not run
# (tools.ts:810-817).
install_rust() {
  local rustup sha channel toml dir="$toolchain/rust" host llvm_major
  rustup=$(pin .pins.rust.rustup)
  sha=$(pin ".pins.rust.rustupSha256[\"$platform\"]")
  channel=$(pin .pins.rust.channel)
  toml=$(sed -n 's/^[[:space:]]*channel[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' "$tree/rust-toolchain.toml")
  [ "$toml" = "$channel" ] || die "rust-toolchain.toml pins $toml and spec.ts pins $channel"
  if [ "$os" = linux ]; then host=x86_64-unknown-linux-gnu; else host=aarch64-apple-darwin; fi
  add_env RUSTUP_HOME "$dir"
  add_env CARGO_HOME "$dir"
  if ! installed "$dir" "$rustup $sha $channel minimal rust-src"; then
    rm -rf "$dir" && mkdir -p "$dir"
    download "https://static.rust-lang.org/rustup/archive/$rustup/$host/rustup-init" "$toolchain/rustup-init" "$sha"
    chmod +x "$toolchain/rustup-init"
    "$toolchain/rustup-init" -y --no-modify-path --profile minimal --default-toolchain "$channel" --component rust-src
    rm "$toolchain/rustup-init"
    record "$dir" "$rustup $sha $channel minimal rust-src"
  fi
  add_path "$dir/bin"
  # RUSTUP_TOOLCHAIN keeps rustup from applying rust-toolchain.toml's whole component and target list.
  llvm_major=$(RUSTUP_TOOLCHAIN=$channel rustc -vV | sed -n 's/^LLVM version: \([0-9]*\)\..*/\1/p')
  echo "setup-toolchain.sh: $(RUSTUP_TOOLCHAIN=$channel rustc --version), LLVM $llvm_major"
  [ "$llvm_major" = "$(pin .pins.llvm.version | cut -d. -f1)" ] || die "rustc's LLVM is $llvm_major, clang's pin is another major"
}

# ubuntu:20.04 (glibc 2.31), focal's libc headers and gcc-13's libstdc++: spec.ts's glibcSysroot tool for x64, in
# its order. The build finds it through LINUX_GLIBC_SYSROOT (scripts/build/config.ts:595-601).
install_sysroot() {
  local dir="$toolchain/linux-sysroot-glibc" image debs gcc_base gcc_sha identity scratch layer i count
  local directory name version sha link target deb
  image=$(pin .pins.glibcSysroot.ubuntu.image)
  debs=$(pin '[.pins.glibcSysroot.debs[] | .directory, .name, .version, .sha256.x64] | join(" ")')
  gcc_base=$(pin .pins.glibcSysroot.gccDebs.url)
  gcc_sha=$(pin .pins.glibcSysroot.gccDebs.sha256.x64)
  identity="$image $debs $gcc_sha"
  if ! installed "$dir" "$identity"; then
    rm -rf "$dir" && mkdir -p "$dir"
    scratch=$(mktemp -d)
    skopeo copy --override-arch amd64 "docker://docker.io/library/ubuntu@$image" "dir:$scratch/image"
    for layer in $(jq -r '.layers[].digest' "$scratch/image/manifest.json" | sed 's/^sha256://'); do
      # Device nodes cannot be made without root, and the sysroot does not need them.
      tar -xzf "$scratch/image/$layer" -C "$dir" || true
    done
    count=$(pin '.pins.glibcSysroot.debs | length')
    for ((i = 0; i < count; i++)); do
      directory=$(pin ".pins.glibcSysroot.debs[$i].directory")
      name=$(pin ".pins.glibcSysroot.debs[$i].name")
      version=$(pin ".pins.glibcSysroot.debs[$i].version")
      sha=$(pin ".pins.glibcSysroot.debs[$i].sha256.x64")
      download "http://archive.ubuntu.com/ubuntu/pool/main/$directory/${name}_${version}_amd64.deb" "$scratch/package.deb" "$sha"
      dpkg-deb -x "$scratch/package.deb" "$dir"
    done
    # Absolute symlinks point at the host; keep them inside the sysroot.
    find "$dir" -type l | while IFS= read -r link; do
      target=$(readlink "$link")
      case "$target" in /*) ln -sfn "$dir$target" "$link" ;; esac
    done
    # libc.so is a linker script that names /lib/<triple>/.
    if [ ! -e "$dir/lib/x86_64-linux-gnu/libc.so.6" ]; then
      mkdir -p "$dir/lib"
      ln -sfn ../usr/lib/x86_64-linux-gnu "$dir/lib/x86_64-linux-gnu"
    fi
    [ -e "$dir/lib64" ] || ln -s usr/lib/x86_64-linux-gnu "$dir/lib64"
    download "$gcc_base/gcc-13-focal-amd64.tar.gz" "$scratch/gcc.tar.gz" "$gcc_sha"
    mkdir "$scratch/gcc"
    tar -xzf "$scratch/gcc.tar.gz" -C "$scratch/gcc"
    for deb in "$scratch"/gcc/*.deb; do
      dpkg-deb -x "$deb" "$dir"
    done
    rm -rf "$scratch"
    record "$dir" "$identity"
  fi
  [ -d "$dir/usr/include/c++/13" ] || die "$dir has no usr/include/c++/13"
  add_env LINUX_GLIBC_SYSROOT "$dir"
}

install_bun
install_ninja
install_llvm
install_cmake
install_rust
if [ "$os" = linux ]; then
  install_sysroot
fi
