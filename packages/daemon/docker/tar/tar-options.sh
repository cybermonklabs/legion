#!/bin/sh
set -u
LC_ALL=C
export LC_ALL
umask 022

if [ "$#" -ne 1 ]; then
  echo "usage: tar-options.sh TAR" >&2
  exit 2
fi
tar_bin=$1

work=$(mktemp -d "${TMPDIR:-/tmp}/tar-options.XXXXXX") || exit 2
trap 'cd / && rm -rf "$work"' EXIT
cd "$work" || exit 2
chmod g-s "$work" || exit 2

exec 3>&2
case_options=
option() {
  case_options="$case_options $1"
  printf 'tar-options: option %s\n' "$1"
}
pass() {
  printf 'tar-options: case%s pass: %s\n' "$case_options" "$1"
  case_options=
}
fail() {
  printf 'tar-options: case%s FAIL: %s\n' "$case_options" "$*"
  exit 1
}
t() {
  printf 'tar-options: $ tar %s\n' "$*" >&3
  "$tar_bin" "$@"
}
magic() {
  od -An -tx1 -j "${3:-0}" -N "$2" "$1" | tr -d ' \n'
}
modes() {
  (cd "$1" && find . | sort | while IFS= read -r name; do printf '%s %s\n' "$name" "$(stat -c %a "$name")"; done)
}
same_tree() {
  diff -r "$1" "$2" > /dev/null 2>&1 || return 1
  [ "$(modes "$1")" = "$(modes "$2")" ]
}
name_of() {
  awk -F: -v id="$2" '$3 == id { print $1; exit }' "$1"
}

user=$(name_of /etc/passwd "$(id -u)")
group=$(name_of /etc/group "$(id -g)")
printf 'tar-options: tar %s: %s; user %s (%s), group %s (%s)\n' "$tar_bin" \
  "$("$tar_bin" --version 2>&1 | sed -n 1p)" "$(id -u)" "$user" "$(id -g)" "$group"

mkdir -p src/sub/deep src/bin
printf 'alpha\n' > src/a.txt
printf 'deep\n' > src/sub/deep/f
printf '#!/bin/sh\necho run\n' > src/bin/run
chmod 0755 src/bin/run
ln -s a.txt src/link
t -cf t.tar -C src . || { echo "tar-options: tar -cf t.tar -C src . exited $?" >&2; exit 1; }

option '-c'
option '-x'
option '-t'
option '-f'
option '-C'
mkdir pipe
{ t -cf - -C src .; echo "$?" > create.status; } | { t -xf - -C pipe; echo "$?" > extract.status; }
[ "$(cat create.status)" = 0 ] || fail "tar -cf - exited $(cat create.status)"
[ "$(cat extract.status)" = 0 ] || fail "tar -xf - exited $(cat extract.status)"
same_tree src pipe || fail "the tree extracted from the pipe differs from src"
t -cf - -C src . | t -tf - > pipe.list || fail "tar -tf - exited $?"
grep -qx './sub/deep/f' pipe.list || fail "tar -tf - did not list ./sub/deep/f: $(tr '\n' ' ' < pipe.list)"
pass "a round trip through a pipe gives the same tree"

option '-v'
t -tvf t.tar > v.list || fail "tar -tvf exited $?"
grep -Eq '^-rwxr-xr-x [^ ]+/[^ ]+ .* \./bin/run$' v.list || fail "no line for ./bin/run with mode -rwxr-xr-x and an owner: $(grep 'bin/run' v.list)"
grep -Eq '^drwxr-xr-x [^ ]+/[^ ]+ .* \./sub/$' v.list || fail "no directory line for ./sub/: $(grep ' ./sub/$' v.list)"
grep -Eq '^lrwxrwxrwx [^ ]+/[^ ]+ .* \./link -> a\.txt$' v.list || fail "no link line for ./link -> a.txt: $(grep 'link' v.list)"
pass "the listing names the owner, the mode and the type"

option '-z'
t -czf z.tgz -C src . || fail "tar -czf exited $?"
[ "$(magic z.tgz 2)" = 1f8b ] || fail "z.tgz starts with $(magic z.tgz 2), not gzip's 1f8b"
gzip -t z.tgz || fail "gzip -t refused z.tgz"
mkdir zout
t -xzf z.tgz -C zout || fail "tar -xzf exited $?"
same_tree src zout || fail "the tree extracted from z.tgz differs from src"
pass "a round trip through the image's gzip gives the same tree"

option '--use-compress-program'
t --use-compress-program='gzip -1' -cf u.tgz -C src . || fail "tar --use-compress-program='gzip -1' -cf exited $?"
[ "$(magic u.tgz 2)" = 1f8b ] || fail "u.tgz starts with $(magic u.tgz 2), not gzip's 1f8b"
[ "$(magic u.tgz 1 8)" = 04 ] || fail "u.tgz's XFL byte is $(magic u.tgz 1 8), not gzip -1's 04"
mkdir uout
t -xzf u.tgz -C uout || fail "tar -xzf u.tgz exited $?"
same_tree src uout || fail "the tree extracted from u.tgz differs from src"
pass "the archive that 'gzip -1' compressed reads back with -z"

option '-O'
t -xzOf z.tgz ./sub/deep/f > o.out || fail "tar -xzOf exited $?"
cmp -s o.out src/sub/deep/f || fail "tar -xzOf gave $(od -c o.out | sed -n 1p), not the member's bytes"
pass "one member's bytes on stdout"

option '-p'
mkdir kept masked
(umask 077 && t -xpf t.tar -C kept) || fail "tar -xpf exited $?"
same_tree src kept || fail "under umask 077, tar -xpf did not keep the modes: $(modes kept | tr '\n' ' ')"
(umask 077 && t -xf t.tar -C masked) || fail "tar -xf exited $?"
[ "$(stat -c %a masked/bin/run)" = 700 ] || fail "without -p, under umask 077, ./bin/run is $(stat -c %a masked/bin/run), not 700: the control shows nothing"
pass "the modes are kept under a umask of 077 (without -p, ./bin/run is 700)"

option '-m'
mkdir old
printf 'old\n' > old/f
touch -t 200109090146.40 old/f
archived=$(stat -c %Y old/f)
t -cf m.tar -C old f || fail "tar -cf m.tar exited $?"
mkdir mout mkeep
before=$(date +%s)
t -xmf - -C mout < m.tar || fail "tar -xmf - exited $?"
[ "$(stat -c %Y mout/f)" -ge "$before" ] || fail "with -m, f's mtime is $(stat -c %Y mout/f), before the extraction began at $before"
t -xf - -C mkeep < m.tar || fail "tar -xf - exited $?"
[ "$(stat -c %Y mkeep/f)" = "$archived" ] || fail "without -m, f's mtime is $(stat -c %Y mkeep/f), not the archived $archived: the control shows nothing"
pass "the extracted file's mtime is the time of the extraction (without -m, the archived one)"

option '--warning'
future=$(($(date +%s) + 400 * 86400))
t --mtime="@$future" -cf future.tar -C src a.txt || fail "tar --mtime=@$future -cf exited $?"
mkdir quiet loud
(cd quiet && t -x -p -f - --warning=no-timestamp < ../future.tar 2> ../quiet.err) || fail "tar -x -p -f - --warning=no-timestamp exited $?"
[ -s quiet.err ] && fail "tar -x -p -f - --warning=no-timestamp printed: $(cat quiet.err)"
cmp -s quiet/a.txt src/a.txt || fail "the member dated in the future did not extract"
(cd loud && t -x -p -f - < ../future.tar 2> ../loud.err)
grep -q 'in the future' loud.err || fail "without --warning=no-timestamp, tar printed no warning ($(cat loud.err)): the control shows nothing"
pass "a member dated in the future extracts with no warning (without the option, tar warns)"

option '--strip-components'
mkdir -p strip/package/dist stripped
printf 'x\n' > strip/package/dist/f
t -czf strip.tgz -C strip package || fail "tar -czf strip.tgz exited $?"
t -xzf strip.tgz -C stripped --strip-components=1 || fail "tar -xzf --strip-components=1 exited $?"
{ [ -f stripped/dist/f ] && [ ! -e stripped/package ]; } || fail "after --strip-components=1, stripped holds: $(cd stripped && find . | tr '\n' ' ')"
pass "the top folder is gone"

option '--no-same-owner'
t --owner=0 --group=0 --numeric-owner -cf root.tar -C src a.txt || fail "tar --owner=0 --group=0 -cf exited $?"
t -tvf root.tar --numeric-owner | grep -q ' 0/0 ' || fail "root.tar's member is not owned by 0/0: the case shows nothing"
mkdir owned
t -xf root.tar -C owned --no-same-owner || fail "tar -xf --no-same-owner exited $?"
[ "$(stat -c %u:%g owned/a.txt)" = "$(id -u):$(id -g)" ] || fail "the extracted file is owned by $(stat -c %u:%g owned/a.txt), not by $(id -u):$(id -g)"
pass "the extracted files are the caller's, though the archive says 0/0"

option '--exclude'
option '--ignore-case'
mkdir -p ex/.GIT ex/.jj ex/.codegraph ex/out ex/keep
printf 'x\n' | tee ex/.GIT/config ex/.jj/repo ex/.codegraph/db ex/out/f ex/keep/f > /dev/null
t --ignore-case --exclude=.git --exclude=.jj --exclude=./.codegraph --exclude=./out -cf ex.tar -C ex . || fail "tar --ignore-case --exclude -cf exited $?"
t -tf ex.tar > ex.list || fail "tar -tf ex.tar exited $?"
grep -qx './keep/f' ex.list || fail "ex.tar lacks ./keep/f: $(tr '\n' ' ' < ex.list)"
grep -Eq '\.GIT|\.jj|\.codegraph|\./out' ex.list && fail "ex.tar holds an excluded name: $(tr '\n' ' ' < ex.list)"
t --exclude=.git -cf ex-case.tar -C ex . || fail "tar --exclude=.git -cf exited $?"
t -tf ex-case.tar | grep -q '^\./\.GIT/' || fail "without --ignore-case, --exclude=.git dropped .GIT too: the control shows nothing"
pass "the excluded names are absent, with the case folded (without --ignore-case, .GIT stays)"

option '--anchored'
option '--no-wildcards'
mkdir -p lit/sub
printf 'x\n' | tee lit/calls lit/sub/calls 'lit/a*' lit/ab > /dev/null
t -C lit --anchored --no-wildcards --exclude=./calls --exclude=sub/calls '--exclude=./a*' -cf lit.tar . || fail "tar --anchored --no-wildcards --exclude -cf exited $?"
t -tf lit.tar > lit.list || fail "tar -tf lit.tar exited $?"
{ grep -qx '\./sub/calls' lit.list && grep -qx '\./ab' lit.list; } || fail "lit.tar lacks ./sub/calls or ./ab: $(tr '\n' ' ' < lit.list)"
grep -Eqx '\./calls|\./a\*' lit.list && fail "lit.tar holds an excluded name: $(tr '\n' ' ' < lit.list)"
pass "./calls and the file named a* are absent, and ./sub/calls and ./ab stay (without --anchored, sub/calls drops ./sub/calls)"

option '--hard-dereference'
mkdir hard hout
printf 'linked\n' > hard/a
ln hard/a hard/b
t -cf linked.tar -C hard a b || fail "tar -cf linked.tar exited $?"
t -tvf linked.tar | grep -q '^h.* b link to a$' || fail "without --hard-dereference, b is not stored as a link to a: the control shows nothing"
t --hard-dereference -cf deref.tar -C hard a b || fail "tar --hard-dereference -cf exited $?"
t -tvf deref.tar > deref.list || fail "tar -tvf deref.tar exited $?"
{ [ "$(grep -c '^-' deref.list)" = 2 ] && ! grep -q 'link to' deref.list; } || fail "deref.tar does not hold two regular files: $(tr '\n' ' ' < deref.list)"
t -xf deref.tar -C hout || fail "tar -xf deref.tar exited $?"
{ [ "$(stat -c %h hout/b)" = 1 ] && cmp -s hout/b hard/a; } || fail "b did not extract as a second file with a's bytes"
pass "a hard link is stored as a second file"

option '--one-top-level'
mkdir top toplink toplink/d nest nest/d
t -C src -cf - . | t -C top -xf - --one-top-level=envoy || fail "tar -xf - --one-top-level=envoy exited $?"
same_tree src top/envoy || fail "top/envoy does not hold src's tree: $(cd top && find . | tr '\n' ' ')"
printf 'nested\n' > nest/d/a
ln nest/d/a nest/d/b
t -cf nested.tar -C nest d/a d/b || fail "tar -cf nested.tar exited $?"
t -tvf nested.tar | grep -q '^h.* d/b link to d/a$' || fail "d/b is not stored as a link to d/a: the case shows nothing"
printf 'decoy\n' > toplink/d/a
t -C toplink -xf nested.tar --one-top-level=envoy || fail "tar -xf nested.tar --one-top-level=envoy exited $?"
{ [ "$(stat -c %i toplink/envoy/d/b)" = "$(stat -c %i toplink/envoy/d/a)" ] && cmp -s toplink/envoy/d/b nest/d/a && [ "$(stat -c %h toplink/d/a)" = 1 ]; } ||
  fail "envoy/d/b is no hard link of envoy/d/a with d/a's bytes, or the d/a beside envoy/ was linked: $(cd toplink && find . -type f -exec stat -c '%n inode %i links %h' {} + | sort | tr '\n' ' ')"
pass "the members land under envoy/, and a nested hard link's target does too (the d/a beside envoy/ stays unlinked)"

option '--sort'
mkdir sorted
for name in zulu alpha mike delta charlie; do printf '%s\n' "$name" > "sorted/$name"; done
t -cf sorted.tar --sort=name -C sorted . || fail "tar --sort=name -cf exited $?"
t -tf sorted.tar > sorted.list || fail "tar -tf sorted.tar exited $?"
sort sorted.list | cmp -s - sorted.list || fail "the members list as $(tr '\n' ' ' < sorted.list)"
[ "$(grep -c . sorted.list)" = 6 ] || fail "sorted.tar holds $(grep -c . sorted.list) names, not 6"
pass "the members list in name order"

option '--transform'
t -czf - --sort=name -C src --transform 's,^\.,top,S' . > transformed.tgz || fail "tar --transform 's,^\\.,top,S' exited $?"
t -tzf transformed.tgz > transformed.list || fail "tar -tzf transformed.tgz exited $?"
{ grep -qx 'top/sub/deep/f' transformed.list && ! grep -q '^\.' transformed.list; } || fail "the names are $(tr '\n' ' ' < transformed.list)"
printf 'a.txt\n' | t --create --file=prefixed.tar --directory=src --no-recursion --verbatim-files-from --files-from=- '--transform=s|^|package/|' || fail "tar --transform=s|^|package/| exited $?"
[ "$(t -tf prefixed.tar)" = package/a.txt ] || fail "prefixed.tar lists $(t -tf prefixed.tar)"
pass "the names carry the new prefix"

option '--wildcards'
option '--to-command'
mkdir -p omp/release/bin fetch
printf 'omp bytes\n' > omp/release/bin/omp
printf 'other bytes\n' > omp/release/bin/other
t -czf omp.tgz -C omp release || fail "tar -czf omp.tgz exited $?"
sums=$(t -xzf omp.tgz -C fetch --wildcards '*/bin/omp' --to-command=sha256sum) || fail "tar --wildcards --to-command=sha256sum exited $?"
[ "$sums" = "$(sha256sum < omp/release/bin/omp)" ] || fail "tar printed '$sums', not the one SHA-256 line of release/bin/omp"
[ -z "$(cd fetch && find . -type f)" ] || fail "--to-command also wrote files: $(cd fetch && find . -type f | tr '\n' ' ')"
pass "one SHA-256 line for the matched member"

option '--no-recursion'
option '--null'
option '-T'
mkdir -p listed/folder listed/other
printf 'inside\n' > listed/folder/inside
printf 'named\n' > listed/other/named
printf 'folder\000other/named\000' > listed.names
t -czf listed.tgz -C listed --no-recursion --hard-dereference --null -T "$work/listed.names" || fail "tar --no-recursion --null -T exited $?"
[ "$(t -tzf listed.tgz | tr '\n' ' ')" = 'folder/ other/named ' ] || fail "listed.tgz lists $(t -tzf listed.tgz | tr '\n' ' ')"
pass "only the listed names, and a folder without its contents"

option '--verbatim-files-from'
option '--files-from'
mkdir verbatim
printf 'dash\n' > verbatim/-dash
printf 'plain\n' > verbatim/plain
printf '%s\n' plain -dash | t --create --file=verbatim.tar --directory=verbatim --no-recursion --verbatim-files-from --files-from=- || fail "tar --verbatim-files-from --files-from=- exited $?"
[ "$(t -tf verbatim.tar | tr '\n' ' ')" = 'plain -dash ' ] || fail "verbatim.tar lists $(t -tf verbatim.tar | tr '\n' ' ')"
pass "names come from stdin, and a name that starts with - is taken as a name"

option '--mtime'
option '--mode'
option '--owner'
option '--group'
option '--numeric-owner'
option '--format'
mkdir stamped
printf 'a\n' > stamped/a
printf 'b\n' > stamped/b
chmod 0600 stamped/a
chmod 0700 stamped/b
for archive in stamped1.tar stamped2.tar; do
  t --create --file="$archive" --directory=stamped --no-recursion --mtime=2024-05-06T07:08:09Z \
    --mode=a+rX,go-w --owner=0 --group=0 --numeric-owner --format=ustar a b || fail "tar --mtime --mode --owner --group --format=ustar exited $?"
  [ "$archive" = stamped2.tar ] || sleep 1
done
cmp -s stamped1.tar stamped2.tar || fail "two runs gave different bytes"
[ "$(magic stamped1.tar 8 257)" = 7573746172003030 ] || fail "the header's magic is $(magic stamped1.tar 8 257), not ustar's 7573746172003030"
t --list --verbose --utc --file=stamped1.tar > stamped.list || fail "tar --list --verbose --utc exited $?"
{ grep -Eq '^-rw-r--r-- 0/0 +2 2024-05-06 07:08 a$' stamped.list && grep -Eq '^-rwxr-xr-x 0/0 +2 2024-05-06 07:08 b$' stamped.list; } || fail "the listing is: $(tr '\n' ' ' < stamped.list)"
pass "the listing shows 0/0, the modes 0644 and 0755 and the date given, and two runs give the same bytes"

option '--list'
option '--verbose'
option '--utc'
option '--numeric-owner'
option '--file'
t --mtime=@0 -cf epoch.tar -C src a.txt || fail "tar --mtime=@0 -cf exited $?"
utc=$(TZ=XXX-9 && export TZ && t --list --verbose --utc --numeric-owner --file epoch.tar) || fail "tar --list --verbose --utc --numeric-owner exited $?"
case $utc in "-rw-r--r-- $(id -u)/$(id -g) "*" 1970-01-01 00:00 a.txt") ;; *) fail "the listing is '$utc'" ;; esac
local_time=$(TZ=XXX-9 && export TZ && t --list --verbose --numeric-owner --file epoch.tar)
case $local_time in *" 1970-01-01 09:00 a.txt") ;; *) fail "without --utc, under TZ=XXX-9, the listing is '$local_time': the control shows nothing" ;; esac
pass "the listing's dates are in UTC (without --utc, local), with numeric owners"

option '--create'
option '--extract'
option '--file'
option '--directory'
mkdir long
t --create --file=long.tar --directory=src . || fail "tar --create --file= --directory= exited $?"
t --extract --file=long.tar --directory=long || fail "tar --extract --file= --directory= exited $?"
same_tree src long || fail "the tree extracted with the long forms differs from src"
[ "$(t -tvf long.tar)" = "$(t -tvf t.tar)" ] || fail "long.tar lists other members than t.tar, which -cf made"
pass "the long forms work as the short ones do"

option '-r'
t -cf appended.tar -C src a.txt || fail "tar -cf appended.tar exited $?"
t -rf appended.tar -C src bin/run || fail "tar -rf exited $?"
[ "$(t -tf appended.tar | tr '\n' ' ')" = 'a.txt bin/run ' ] || fail "appended.tar lists $(t -tf appended.tar | tr '\n' ' ')"
pass "the appended member lists last"

option '--help'
t --help > help.out || fail "tar --help exited $?"
grep -q -- '--zstd' help.out || fail "tar --help does not name --zstd"
pass "the help text holds --zstd"

option '-v'
{ [ -n "$user" ] && [ -n "$group" ]; } || fail "/etc/passwd or /etc/group names no user $(id -u) or group $(id -g)"
grep -Eq "^-rw-r--r-- $user/$group .* \\./a\\.txt\$" v.list || fail "the listing does not name $user/$group: $(grep 'a.txt' v.list)"
pass "the listing names $user/$group, as /etc/passwd and /etc/group give uid $(id -u) and gid $(id -g)"


option '--zstd'
t --zstd -cf zs.tar.zst -C src . || fail "tar --zstd -cf exited $?"
[ "$(magic zs.tar.zst 4)" = 28b52ffd ] || fail "zs.tar.zst starts with $(magic zs.tar.zst 4), not zstd's 28b52ffd"
mkdir zsout
t --zstd -xf zs.tar.zst -C zsout || fail "tar --zstd -xf exited $?"
same_tree src zsout || fail "the tree extracted from zs.tar.zst differs from src"
pass "a round trip through the image's zstd gives the same tree"

option '-J'
option '-j'
t -cJf j.txz -C src . || fail "tar -cJf exited $?"
[ "$(magic j.txz 6)" = fd377a585a00 ] || fail "j.txz starts with $(magic j.txz 6), not xz's fd377a585a00"
mkdir jxout
t -xJf j.txz -C jxout || fail "tar -xJf exited $?"
same_tree src jxout || fail "the tree extracted from j.txz differs from src"
t -cjf j.tbz -C src . || fail "tar -cjf exited $?"
[ "$(magic j.tbz 3)" = 425a68 ] || fail "j.tbz starts with $(magic j.tbz 3), not bzip2's 425a68"
mkdir jbout
t -xjf j.tbz -C jbout || fail "tar -xjf exited $?"
same_tree src jbout || fail "the tree extracted from j.tbz differs from src"
pass "a round trip through the image's xz and bzip2 gives the same tree, for each"

echo "tar-options: every case passed"
