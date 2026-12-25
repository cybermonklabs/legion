#!/usr/bin/env bash
set -Eeuo pipefail

make_version=4.4.1
make_url=https://ftp.gnu.org/gnu/make/make-$make_version.tar.gz
make_sha256=dd16fb1d67bfab79a72f5e8390735c49e3e8e70b4945a15ab1f81ddb78658fb3

ncurses_version=6.5
ncurses_url=https://ftp.gnu.org/gnu/ncurses/ncurses-$ncurses_version.tar.gz
ncurses_sha256=136d91bc269a9a5785e5f9e980bc76ab57428f604ce3e5a5a90cebc767971cc6

byacc_version=20240109
byacc_urls=(
  https://invisible-island.net/archives/byacc/byacc-$byacc_version.tgz
  https://distfiles.macports.org/byacc/byacc-$byacc_version.tgz
)
byacc_sha256=f2897779017189f1a94757705ef6f6e15dc9208ef079eea7f28abec577e08446

libevent_version=2.1.12-stable
libevent_url=https://github.com/libevent/libevent/releases/download/release-$libevent_version/libevent-$libevent_version.tar.gz
libevent_sha256=92e6de1be9ec176428fd2367677e61ceffc2ee1cb119035037a27d346b0403bb

tmux_version=3.5a
tmux_url=https://github.com/tmux/tmux/releases/download/$tmux_version/tmux-$tmux_version.tar.gz
tmux_sha256=16216bd0877170dfcc64157085ba9013610b12b082548c7c9542cc0103198951

stage=setup
stage_started=0
log_file=/dev/null

fail() {
  echo "build-tmux: $stage: $*" >&2
  exit 1
}

say() { echo "build-tmux: $*" >&2; }

begin() {
  stage=$1
  stage_started=$SECONDS
  log_file=$prefix/log/$stage.log
  : >"$log_file"
  say "$stage: started"
}

finish() { say "$stage: done in $((SECONDS - stage_started))s"; }

skip() {
  [ -e "$1" ] || return 1
  say "$stage: already built ($1)"
}

run() {
  local what=$1 status=0
  shift
  "$@" >>"$log_file" 2>&1 || status=$?
  [ "$status" -eq 0 ] && return 0
  {
    echo "build-tmux: $stage: $what failed with status $status: $*"
    echo "build-tmux: $stage: the last 40 lines of $log_file:"
    tail -n 40 -- "$log_file"
  } >&2
  exit 1
}

fetch() {
  local file=$1 want=$2 path=$src/$1 got url
  shift 2
  if [ -f "$path" ]; then
    got=$(sha256sum -- "$path" | cut -d' ' -f1)
    if [ "$got" = "$want" ]; then
      say "$stage: $file is already downloaded (sha256 $got)"
      return 0
    fi
    say "$stage: the $file already here has sha256 $got, not the pinned $want; downloading it again"
    rm -f -- "$path"
  fi
  for url in "$@"; do
    say "$stage: downloading $url"
    if ! curl -fsSL --retry 3 --retry-delay 2 -o "$path.part" -- "$url"; then
      rm -f -- "$path.part"
      say "$stage: $url did not answer; trying the next source for $file"
      continue
    fi
    got=$(sha256sum -- "$path.part" | cut -d' ' -f1)
    if [ "$got" != "$want" ]; then
      rm -f -- "$path.part"
      fail "$file downloaded from $url has sha256 $got, and this script pins $want: the build stops rather than compile bytes it cannot name"
    fi
    mv -- "$path.part" "$path"
    say "$stage: $file has the pinned sha256 $got, from $url"
    return 0
  done
  fail "no source answered for $file; tried $*"
}

unpack() {
  rm -rf -- "${build:?}/$2"
  run "unpacking $1" tar -xzf "$src/$1" -C "$build"
  [ -d "$build/$2" ] || fail "$1 holds no directory $2"
}

prefix=${TMUX_BUILD_PREFIX:-}
if [ -z "$prefix" ]; then
  [ -n "${TMPDIR:-}" ] ||
    fail "TMPDIR is unset and TMUX_BUILD_PREFIX names no prefix: set one of them. This build goes under \$TMPDIR, never /tmp and never the home directory, so it guesses neither"
  prefix=$TMPDIR/tmux-build
fi
bin=$prefix/bin

if [ -x "$bin/tmux" ] && "$bin/tmux" -V >/dev/null 2>&1; then
  printf '%s\n' "$bin"
  exit 0
fi

for tool in gcc curl tar sha256sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH, and this build needs it"
done

src=$prefix/src
build=$prefix/build
mkdir -p "$bin" "$src" "$build" "$prefix/log" ||
  fail "cannot make the build's directories under $prefix"
jobs=$(nproc 2>/dev/null || echo 2)
say "building tmux $tmux_version under $prefix with $jobs jobs; the logs are in $prefix/log"

begin make
if ! skip "$bin/make"; then
  fetch "make-$make_version.tar.gz" "$make_sha256" "$make_url"
  unpack "make-$make_version.tar.gz" "make-$make_version"
  cd "$build/make-$make_version"
  run "configure" ./configure --prefix="$prefix" --disable-dependency-tracking
  run "build.sh" sh build.sh
  run "install" ./make install
  [ -x "$bin/make" ] || fail "make installed no $bin/make"
fi
finish
PATH=$bin:$PATH
export PATH

begin ncurses
if ! skip "$prefix/lib/libncursesw.a"; then
  fetch "ncurses-$ncurses_version.tar.gz" "$ncurses_sha256" "$ncurses_url"
  unpack "ncurses-$ncurses_version.tar.gz" "ncurses-$ncurses_version"
  cd "$build/ncurses-$ncurses_version"
  run "configure" ./configure --prefix="$prefix" --without-shared --enable-widec --with-termlib --without-cxx-binding
  run "make" make -j"$jobs"
  run "install" make install
  [ -f "$prefix/lib/libncursesw.a" ] && [ -f "$prefix/lib/libtinfow.a" ] ||
    fail "ncurses installed no libncursesw.a and libtinfow.a in $prefix/lib"
fi
finish

begin byacc
if ! skip "$bin/yacc"; then
  fetch "byacc-$byacc_version.tgz" "$byacc_sha256" "${byacc_urls[@]}"
  unpack "byacc-$byacc_version.tgz" "byacc-$byacc_version"
  cd "$build/byacc-$byacc_version"
  run "configure" ./configure --prefix="$prefix"
  run "make" make -j"$jobs"
  run "install" make install
  [ -x "$bin/yacc" ] || fail "byacc installed no $bin/yacc, which tmux's configure looks for"
fi
finish

begin libevent
if ! skip "$prefix/lib/libevent.a"; then
  fetch "libevent-$libevent_version.tar.gz" "$libevent_sha256" "$libevent_url"
  unpack "libevent-$libevent_version.tar.gz" "libevent-$libevent_version"
  cd "$build/libevent-$libevent_version"
  run "configure" ./configure --prefix="$prefix" --disable-shared --disable-openssl
  run "make" make -j"$jobs"
  run "install" make install
  [ -f "$prefix/lib/libevent.a" ] || fail "libevent installed no $prefix/lib/libevent.a"
fi
finish

begin tmux
if ! skip "$bin/tmux"; then
  fetch "tmux-$tmux_version.tar.gz" "$tmux_sha256" "$tmux_url"
  unpack "tmux-$tmux_version.tar.gz" "tmux-$tmux_version"
  cd "$build/tmux-$tmux_version"
  run "configure" ./configure --prefix="$prefix" \
    PKG_CONFIG=/bin/false \
    LIBEVENT_CFLAGS="-I$prefix/include" \
    LIBEVENT_LIBS="-L$prefix/lib -levent" \
    LIBNCURSES_CFLAGS="-I$prefix/include/ncursesw" \
    LIBNCURSES_LIBS="-L$prefix/lib -lncursesw -ltinfow"
  run "make" make -j"$jobs"
  run "install" make install
  [ -x "$bin/tmux" ] || fail "tmux installed no $bin/tmux"
fi
finish

version=$("$bin/tmux" -V 2>&1) || fail "$bin/tmux does not run: $version"
say "built $version in $bin"
printf '%s\n' "$bin"
