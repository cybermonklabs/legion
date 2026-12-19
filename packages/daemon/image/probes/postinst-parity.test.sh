#!/usr/bin/env bash
# The tree half of postinst-parity.sh beside it, the probe of
# //packages/daemon/image:postinst_parity_test: its `state` and `tree` modes, over roots this
# harness builds in $TEST_TMPDIR at run time rather than over committed fixtures, since Bazel's
# labels hold no `:`, which ucf's cache path holds, a committed shadow date would age, and a test
# that does not run as root cannot give a file another owner. So a root's owners and modes are
# listing lines, as the container side writes them (find's `%m %U %G %y %p`), and only its content
# is the root's.
#
# Each case's root is a base, as @worker_base holds one, after an install on a given day; the
# listing standing for :debs_shipped gives /etc/ssl/private and /usr/bin/ssh-agent the owner and
# mode their packages ship, which the install scripts change, and the install's diversions are
# those of the worker's set, each diverting a path no other package ships: libreadline8t64's of its
# own library by its unmerged /lib path, dictionaries-common's of /usr/share/dict/words and
# postgresql-common's of /usr/bin/pg_config. The cases:
#   - a first run, against an empty committed tree, fails and writes the tree: ucf's
#     /var/lib/ucf/cache/:etc:postgresql-common:createcluster.conf as a file line naming
#     postinst/<its sha256>, which holds its bytes; a symlink as a link line; a space as \040; each
#     shadow line the install wrote today taking the base root line's day, in /etc/shadow and
#     /etc/shadow-; /etc/machine-id and /var/lib/dbus/machine-id holding the fixed id, each at its
#     own mode, and naming one file; no fontconfig cache and no ldconfig aux-cache; each data path
#     whose owner or mode differs from :debs_shipped as a modes.tsv line, and no data path in
#     effects.mtree; /var/lib/dpkg/diversions as the install leaves it, a captured file;
#   - a second run, on a later day with other random bytes, passes against the first's tree and
#     writes it again byte for byte, modes.tsv among it: an unchanged lock passes twice;
#   - an install that adds a captured path fails against that tree, naming the path, until the
#     tree is written again: a relock that changes the package set fails until it is refreshed;
#   - each of these fails, naming the path and its values: a planted wrong mode in the committed
#     effects.mtree; a committed modes.tsv line whose path :debs_shipped does not hold, with the
#     file written again without it; a committed modes.tsv without /etc/ssl/private's line, naming
#     the image's value and :debs_shipped's; a committed file whose bytes are not its name; a
#     committed file no captured path names; a base path the install removed; a socket; a snakeoil
#     path; a shipped path the root lacks;
#   - each of these fails, naming the diversion and the package: another package shipping a
#     diversion's path (a words list beside dictionaries-common's, a second libreadline.so.8 under
#     /usr/lib beside libreadline8t64's /lib diversion) or its target (libpq-dev's
#     pg_config.libpq-dev);
#   - a listing line it cannot read, an out directory that holds files and the wrong arguments are
#     each refused with exit 2.
#
# CI runs it as //packages/daemon/image/probes:postinst_parity_harness_test.
set -uo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
. "$here/../../../../.github/scripts/test-lib.sh"
probe=$here/postinst-parity.sh
work=${TEST_TMPDIR:?Bazel gives a test its TEST_TMPDIR}/postinst-parity
rm -rf "$work"
mkdir -p "$work/empty"

fixed_id=6c6567696f6e2d776f726b65722d6964
contents=packages/daemon/image/postinst
time=1672560000
base_day=20753
today=$(($(date -u +%s) / 86400))

random_hex() { od -An -N16 -tx1 /dev/urandom | tr -d ' \n'; }
sha() { sha256sum | cut -d ' ' -f 1; }

# base <root>: the base's files.
base() {
  mkdir -p "$1/etc" "$1/usr/bin" "$1/var/lib/dpkg" "$1/var/cache/ldconfig"
  printf 'root:*:%s:0:99999:7:::\ndaemon:*:%s:0:99999:7:::\n' "$base_day" "$base_day" > "$1/etc/shadow"
  cp "$1/etc/shadow" "$1/etc/shadow-"
  printf 'root:x:0:0:root:/root:/bin/bash\n' > "$1/etc/passwd"
  printf 'base\n' > "$1/usr/bin/base-tool"
  : > "$1/var/lib/dpkg/statoverride"
  printf 'Package: base-files\n' > "$1/var/lib/dpkg/status"
  printf '/usr/share/man/man1/base-tool.1.gz\n/usr/share/man/man1/base-tool.1.gz.real\nbase-files\n' > "$1/var/lib/dpkg/diversions"
}

base_listing() {
  cat << 'EOF'
0755 0 0 d /
0755 0 0 d /etc
0640 0 42 f /etc/shadow
0600 0 0 f /etc/shadow-
0644 0 0 f /etc/passwd
0755 0 0 d /usr
0755 0 0 d /usr/bin
0755 0 0 f /usr/bin/base-tool
0755 0 0 d /var
0755 0 0 d /var/lib
0755 0 0 d /var/lib/dpkg
0644 0 0 f /var/lib/dpkg/statoverride
0644 0 0 f /var/lib/dpkg/status
0644 0 0 f /var/lib/dpkg/diversions
0755 0 0 d /var/cache
0700 0 0 d /var/cache/ldconfig
EOF
}

# installed <root> <day>: the base after an install whose useradd ran on <day>, with random
# machine ids and caches, as systemd's, dbus's and the triggers' runs write them.
installed() {
  base "$1"
  printf 't2svc:!:%s::::::\n' "$2" | tee -a "$1/etc/shadow" >> "$1/etc/shadow-"
  printf 't2svc:x:101:101::/nonexistent:/usr/sbin/nologin\n' >> "$1/etc/passwd"
  printf 'root _ssh 2755 /usr/bin/ssh-agent\nroot ssl-cert 710 /etc/ssl/private\n' > "$1/var/lib/dpkg/statoverride"
  printf 'Package: base-files\n\nPackage: t2\n' > "$1/var/lib/dpkg/status"
  mkdir -p "$1/var/lib/dbus" "$1/var/cache/fontconfig" "$1/var/lib/ucf/cache" "$1/etc/alternatives" "$1/etc/ssl/private"
  random_hex > "$1/etc/machine-id"
  random_hex > "$1/var/lib/dbus/machine-id"
  random_hex > "$1/var/cache/fontconfig/0123-le64.cache-9"
  random_hex > "$1/var/cache/ldconfig/aux-cache"
  printf 'createcluster\n' > "$1/var/lib/ucf/cache/:etc:postgresql-common:createcluster.conf"
  printf '#!/bin/sh\n' > "$1/usr/bin/t2-tool"
  printf '#!/bin/sh\n' > "$1/usr/bin/ssh-agent"
  ln -s /usr/bin/t2-tool "$1/etc/alternatives/t2"
  ln -s /etc/alternatives/t2 "$1/usr/bin/t2"
  printf 'notes\n' > "$1/etc/t2 notes"
  mkdir -p "$1/usr/lib/x86_64-linux-gnu"
  printf 'readline\n' > "$1/usr/lib/x86_64-linux-gnu/libreadline.so.8"
  cp "$1/var/lib/dpkg/diversions" "$1/var/lib/dpkg/diversions-old"
  cat >> "$1/var/lib/dpkg/diversions" << 'EOF'
/lib/x86_64-linux-gnu/libreadline.so.8
/lib/x86_64-linux-gnu/libreadline.so.8.usr-is-merged
libreadline8t64
/usr/share/dict/words
/usr/share/dict/words.pre-dictionaries-common
dictionaries-common
/usr/bin/pg_config
/usr/bin/pg_config.libpq-dev
postgresql-common
EOF
}

installed_listing() {
  base_listing
  cat << 'EOF'
0444 0 0 f /etc/machine-id
0755 0 0 d /var/lib/dbus
0644 0 0 f /var/lib/dbus/machine-id
0755 0 0 d /var/cache/fontconfig
0644 0 0 f /var/cache/fontconfig/0123-le64.cache-9
0644 0 0 f /var/cache/ldconfig/aux-cache
0755 0 0 d /var/lib/ucf
0755 0 0 d /var/lib/ucf/cache
0644 0 0 f /var/lib/ucf/cache/:etc:postgresql-common:createcluster.conf
0755 0 0 d /etc/alternatives
0777 0 0 l /etc/alternatives/t2
0777 0 0 l /usr/bin/t2
0644 0 0 f /etc/t2 notes
0755 0 0 f /usr/bin/t2-tool
0755 0 102 f /usr/bin/ssh-agent
0755 0 0 d /etc/ssl
0710 0 101 d /etc/ssl/private
0644 0 0 f /var/lib/dpkg/diversions-old
0755 0 0 d /usr/lib
0755 0 0 d /usr/lib/x86_64-linux-gnu
0644 0 0 f /usr/lib/x86_64-linux-gnu/libreadline.so.8
EOF
}

# The listing standing for :debs_shipped: the packages' data paths, as their data tars give them.
shipped_listing() {
  cat << 'EOF'
0755 0 0 d /etc
0755 0 0 d /etc/ssl
0700 0 0 d /etc/ssl/private
0755 0 0 d /usr
0755 0 0 d /usr/bin
0755 0 0 f /usr/bin/t2-tool
0755 0 0 f /usr/bin/ssh-agent
0755 0 0 d /usr/lib
0755 0 0 d /usr/lib/x86_64-linux-gnu
0644 0 0 f /usr/lib/x86_64-linux-gnu/libreadline.so.8
EOF
}

# The paths dpkg lists for each package the install added or upgraded, as the layer names them.
shipped_packages() {
  printf '%s\t%s\n' \
    ssl-cert /etc/ssl/private \
    t2 /usr/bin/t2-tool \
    openssh-client /usr/bin/ssh-agent \
    libreadline8t64 /usr/lib/x86_64-linux-gnu/libreadline.so.8
}

# ships <name> <package> <mode> <path> [<content>]: setup <name>'s root, listing, shipped listing and
# packages gain <path>, a file of <package>'s, or a directory where no content is given.
ships() {
  local dir=$work/$1
  if [ "$#" = 5 ]; then
    printf '%s\n' "$5" > "$dir/root$4"
    printf '%s 0 0 f %s\n' "$3" "$4" | tee -a "$dir/listing" >> "$dir/shipped"
  else
    mkdir -p "$dir/root$4"
    printf '%s 0 0 d %s\n' "$3" "$4" | tee -a "$dir/listing" >> "$dir/shipped"
  fi
  printf '%s\t%s\n' "$2" "$4" >> "$dir/packages"
}

# setup <name> <day>: $work/<name>/ holds root/ and listing, the base after an install on <day>,
# before, the base's state as `state` prints it, shipped, the listing of :debs_shipped, and
# packages, each path dpkg lists for a package the install added.
setup() {
  local dir=$work/$1
  mkdir -p "$dir/base"
  base "$dir/base"
  base_listing > "$dir/base.listing"
  sh "$probe" state "$dir/base" "$dir/base.listing" > "$dir/before" || check "$1: state prints the base's state" false
  installed "$dir/root" "$2"
  installed_listing > "$dir/listing"
  shipped_listing > "$dir/shipped"
  shipped_packages > "$dir/packages"
}

# tree <name> <committed> <out>: the tree half over setup <name>'s root; its output, stdout and
# stderr together, in $output and its exit status in $status.
tree() {
  local dir=$work/$1
  status=0
  output=$(sh "$probe" tree "$dir/root" "$dir/listing" "$dir/before" "$dir/shipped" "$dir/packages" "$2" "$3" 2>&1) || status=$?
  printf '%s\n' "$output" | sed "s/^/    $1: /"
}

# expect <case> <exit> <text>...: the last tree's exit is <exit> and its output holds each <text>.
expect() {
  local name=$1 want=$2 text
  shift 2
  if [ "$status" != "$want" ]; then
    check "$name (exit $status, want $want)" false
    return
  fi
  for text in "$@"; do
    if [[ $output != *"$text"* ]]; then
      check "$name (no '$text' in the output)" false
      return
    fi
  done
  check "$name" true
}

# captured <out> <path>: the name of the captured file effects.mtree in <out> gives <path>.
captured() {
  grep "^\.$2 type=file " "$1/effects.mtree" | sed 's|.* contents=.*/||'
}

echo "the base's shadow lines hold day $base_day; the install's, today's, day $today"
setup first "$today"
tree first "$work/empty" "$work/out1"
expect "a first run against an empty committed tree fails and writes the tree" 1 \
  "the committed tree lacks postinst/effects.mtree" "is in $work/out1"

ucf_sum=$(printf 'createcluster\n' | sha)
check "the path holding : is a file line naming postinst/<its sha256>" \
  "$(contains "$(cat "$work/out1/effects.mtree")" "^\./var/lib/ucf/cache/:etc:postgresql-common:createcluster\.conf type=file mode=0644 uid=0 gid=0 time=$time contents=$contents/$ucf_sum\$")"
check "and postinst/<its sha256> holds its bytes" "$(is "$(cat "$work/out1/$ucf_sum")" createcluster)"
check "a symlink is a link line" \
  "$(contains "$(cat "$work/out1/effects.mtree")" "^\./etc/alternatives/t2 type=link mode=0777 uid=0 gid=0 time=$time link=/usr/bin/t2-tool\$")"
check "a link to a link is a link line too" \
  "$(contains "$(cat "$work/out1/effects.mtree")" "^\./usr/bin/t2 type=link mode=0777 uid=0 gid=0 time=$time link=/etc/alternatives/t2\$")"
check "a space in a path is written \\040" \
  "$(contains "$(cat "$work/out1/effects.mtree")" '^\./etc/t2\\040notes type=file mode=0644 ')"

shadow=$(cat "$work/out1/$(captured "$work/out1" /etc/shadow)")
shadow_old=$(cat "$work/out1/$(captured "$work/out1" /etc/shadow-)")
check "the shadow line written today takes the base root line's day" "$(contains "$shadow" "^t2svc:!:$base_day:")"
check "and no shadow line holds today's day" "$(is "$(grep -c ":$today:" <<< "$shadow")" 0)"
check "so does /etc/shadow-'s" "$(contains "$shadow_old" "^t2svc:!:$base_day:")"

fixed_sum=$(echo "$fixed_id" | sha)
check "/etc/machine-id holds the fixed id at its mode, 0444" \
  "$(contains "$(cat "$work/out1/effects.mtree")" "^\./etc/machine-id type=file mode=0444 uid=0 gid=0 time=$time contents=$contents/$fixed_sum\$")"
check "/var/lib/dbus/machine-id holds the fixed id at its mode, 0644" \
  "$(contains "$(cat "$work/out1/effects.mtree")" "^\./var/lib/dbus/machine-id type=file mode=0644 uid=0 gid=0 time=$time contents=$contents/$fixed_sum\$")"
check "and the captured file is the fixed id's bytes" "$(is "$(cat "$work/out1/$fixed_sum")" "$fixed_id")"
check "no fontconfig cache is in the tree" "$(is "$(grep -c '^\./var/cache/fontconfig/' "$work/out1/effects.mtree")" 0)"
check "no ldconfig aux-cache is in the tree" "$(is "$(grep -c 'aux-cache' "$work/out1/effects.mtree")" 0)"

check "each data path whose owner or mode differs from :debs_shipped is a modes.tsv line" \
  "$(is "$(cat "$work/out1/modes.tsv")" "$(printf '/etc/ssl/private\t0710 0:101\n/usr/bin/ssh-agent\t0755 0:102')")"
check "no data path is in effects.mtree" \
  "$(is "$(grep -c -e '^\./usr/bin/t2-tool ' -e '^\./usr/bin/ssh-agent ' -e '^\./etc/ssl ' -e '^\./etc/ssl/private ' "$work/out1/effects.mtree")" 0)"
diversions_sum=$(sha < "$work/first/root/var/lib/dpkg/diversions")
check "/var/lib/dpkg/diversions, as the install leaves it, is a captured file" \
  "$(contains "$(cat "$work/out1/effects.mtree")" "^\./var/lib/dpkg/diversions type=file mode=0644 uid=0 gid=0 time=$time contents=$contents/$diversions_sum\$")"
check "and its captured file holds the base's diversion and the install's three" \
  "$(is "$(sed -n '1p;4p;7p;10p' "$work/out1/$diversions_sum")" "$(printf '%s\n' /usr/share/man/man1/base-tool.1.gz /lib/x86_64-linux-gnu/libreadline.so.8 /usr/share/dict/words /usr/bin/pg_config)")"
check "the diversions, each of a path no other package ships, raise nothing" "$(is "$(grep -c 'the diversion of' <<< "$output")" 0)"

setup second $((today + 3))
tree second "$work/out1" "$work/out2"
expect "a second run, on a later day with other random bytes, passes against the first's tree" 0 \
  "are the committed ones"
check "and writes the same tree, byte for byte" "$(diff -r "$work/out1" "$work/out2" > /dev/null && echo true || echo false)"
check "its modes.tsv, written over a committed one holding the same lines, is byte-equal" \
  "$(cmp -s "$work/out1/modes.tsv" "$work/out2/modes.tsv" && echo true || echo false)"

setup relock "$today"
mkdir -p "$work/relock/root/etc/t3"
printf 't3\n' > "$work/relock/root/etc/t3/t3.conf"
printf '0755 0 0 d /etc/t3\n0644 0 0 f /etc/t3/t3.conf\n' >> "$work/relock/listing"
tree relock "$work/out1" "$work/o-relock"
t3_sum=$(printf 't3\n' | sha)
expect "an install that adds a captured path fails against the tree, naming the path" 1 \
  "effects.mtree: ./etc/t3/t3.conf is \"type=file mode=0644 uid=0 gid=0 time=$time contents=$contents/$t3_sum\" here and has no committed line" \
  "the committed tree lacks postinst/$t3_sum"
tree relock "$work/o-relock" "$work/o-relock-again"
expect "and passes against the tree that run wrote" 0 "are the committed ones"

cp -r "$work/out1" "$work/c-mode"
sed -i 's|^\(\./etc/t2\\040notes type=file mode=\)0644|\10600|' "$work/c-mode/effects.mtree"
tree second "$work/c-mode" "$work/o-mode"
expect "a planted wrong mode in the committed effects.mtree fails naming the path and both values" 1 \
  "effects.mtree: ./etc/t2\\040notes is \"type=file mode=0644 uid=0 gid=0" "\" here and \"type=file mode=0600 uid=0 gid=0"

cp -r "$work/out1" "$work/c-gone"
printf '/usr/bin/gone\t0755 0:0\n' >> "$work/c-gone/modes.tsv"
tree second "$work/c-gone" "$work/o-gone"
expect "a committed modes.tsv line whose path :debs_shipped does not hold fails naming it" 1 \
  "modes.tsv: /usr/bin/gone has no line here and is \"0755 0:0\" in the committed file; :debs_shipped holds no /usr/bin/gone"
check "and modes.tsv is written without that line" \
  "$(cmp -s "$work/o-gone/modes.tsv" "$work/out1/modes.tsv" && echo true || echo false)"

cp -r "$work/out1" "$work/c-private"
grep -v '^/etc/ssl/private' "$work/out1/modes.tsv" > "$work/c-private/modes.tsv"
tree second "$work/c-private" "$work/o-private"
expect "a committed modes.tsv without /etc/ssl/private's line fails naming the path, the image's value and :debs_shipped's" 1 \
  "modes.tsv: /etc/ssl/private is \"0710 0:101\" here and has no committed line; :debs_shipped gives it \"0700 0:0\""

cp -r "$work/out1" "$work/c-bytes"
printf 'other\n' > "$work/c-bytes/$ucf_sum"
tree second "$work/c-bytes" "$work/o-bytes"
expect "a committed file whose bytes are not its name fails naming it" 1 \
  "the committed postinst/$ucf_sum does not hold the bytes its name gives"

cp -r "$work/out1" "$work/c-extra"
extra_sum=$(printf 'x\n' | sha)
printf 'x\n' > "$work/c-extra/$extra_sum"
tree second "$work/c-extra" "$work/o-extra"
expect "a committed file no captured path names fails naming it" 1 \
  "the committed tree holds postinst/$extra_sum, which no captured path holds"

setup removed "$today"
rm "$work/removed/root/usr/bin/base-tool"
sed -i '\|/usr/bin/base-tool$|d' "$work/removed/listing"
tree removed "$work/out1" "$work/o-removed"
expect "a base path the install removed fails naming it" 1 \
  "the install removed /usr/bin/base-tool, a path of the base, and a layer cannot remove it"

setup socket "$today"
echo '0755 0 0 s /run/t2.sock' >> "$work/socket/listing"
tree socket "$work/out1" "$work/o-socket"
expect "a socket fails naming it" 1 "the install leaves /run/t2.sock of type s, which no layer here carries"

setup snakeoil "$today"
printf 'key\n' > "$work/snakeoil/root/etc/ssl/private/ssl-cert-snakeoil.key"
echo '0640 0 101 f /etc/ssl/private/ssl-cert-snakeoil.key' >> "$work/snakeoil/listing"
tree snakeoil "$work/out1" "$work/o-snakeoil"
expect "a snakeoil path fails naming it" 1 \
  "the install leaves /etc/ssl/private/ssl-cert-snakeoil.key, a path of ssl-cert's key pair"

setup unshipped "$today"
echo '0755 0 0 f /usr/bin/t2-gone' >> "$work/unshipped/shipped"
tree unshipped "$work/out1" "$work/o-unshipped"
expect "a shipped path the root lacks fails naming it" 1 \
  "the install leaves no /usr/bin/t2-gone, which a package ships, and a layer cannot remove it"

setup words "$today"
ships words wamerican 0755 /usr/share
ships words wamerican 0755 /usr/share/dict
ships words wamerican 0644 /usr/share/dict/words words
tree words "$work/out1" "$work/o-words"
expect "another package shipping a diversion's path fails, naming the diversion and the package" 1 \
  "the diversion of /usr/share/dict/words to /usr/share/dict/words.pre-dictionaries-common by dictionaries-common: wamerican ships /usr/share/dict/words, which the layer holds there and dpkg puts at /usr/share/dict/words.pre-dictionaries-common"

setup readline "$today"
printf 'libreadline-other\t/usr/lib/x86_64-linux-gnu/libreadline.so.8\n' >> "$work/readline/packages"
tree readline "$work/out1" "$work/o-readline"
expect "another package shipping under /usr/lib the path a diversion names under /lib fails, naming both" 1 \
  "the diversion of /lib/x86_64-linux-gnu/libreadline.so.8 to /lib/x86_64-linux-gnu/libreadline.so.8.usr-is-merged by libreadline8t64: libreadline-other ships /usr/lib/x86_64-linux-gnu/libreadline.so.8, which the layer holds there and dpkg puts at /lib/x86_64-linux-gnu/libreadline.so.8.usr-is-merged"

setup target "$today"
ships target libpq-dev 0755 /usr/bin/pg_config.libpq-dev pg_config
tree target "$work/out1" "$work/o-target"
expect "a package shipping a diversion's target fails, naming the diversion and the package" 1 \
  "the diversion of /usr/bin/pg_config to /usr/bin/pg_config.libpq-dev by postgresql-common: libpq-dev ships /usr/bin/pg_config.libpq-dev, the path dpkg puts the diverted file at"

setup badline "$today"
lines=$(wc -l < "$work/badline/listing")
echo 'not a listing line' >> "$work/badline/listing"
tree badline "$work/out1" "$work/o-badline"
expect "a listing line it cannot read is refused" 2 "line $((lines + 1)) is no \`<mode> <uid> <gid> <type> <path>\` line: not a listing line"

tree second "$work/out1" "$work/out2"
expect "an out directory that holds files is refused" 2 "holds files already, and the tree is written alone there"

status=0
output=$(sh "$probe" tree a b 2>&1) || status=$?
expect "the wrong arguments are refused" 2 "usage: postinst-parity.sh tree"

summary "postinst-parity.sh's tree half"
