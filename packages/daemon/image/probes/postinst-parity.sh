#!/bin/sh
# The probe of //packages/daemon/image:postinst_parity_test, and the half of it that the pod harness
# //packages/daemon/image/probes:postinst_parity_harness_test runs over roots of its own.
#
# rules_distroless runs no maintainer script, so what the worker's install scripts and dpkg triggers
# leave beside the packages' data is captured here once, as packages/daemon/image/postinst/: an mtree
# spec, effects.mtree, with each captured regular file under its sha256, and modes.tsv, the owners
# and modes the scripts give data paths, which :debs reads as its modes_file. The relock commits
# what this writes, never a hand edit.
#
# With no argument, as the probe runner runs it (packages/daemon/image/probes/run.sh), as root in a
# container of @worker_base with no network, it reads /probe/files:
#   parity_set.tar        //packages/daemon/image/apt:parity_set, each package's control and data
#                         tars under ./<package>/
#   dpkg_status           //packages/daemon/image/apt:dpkg_status, the status :dpkg_db writes
#   debs_shipped.tar.gz   //packages/daemon/image/apt:debs_shipped, the packages' data as shipped
#   committed/            packages/daemon/image/postinst, the committed tree
# and then:
# - records the base's state, packs each package into a .deb (an ar archive of debian-binary, its
#   control tar and its data tar, the members in the order dpkg reads), and installs exactly those
#   with apt-get install --no-install-recommends, which refuses a set whose dependencies the set and
#   the base do not meet, or whose packages conflict;
# - runs the steps the image has taken after its apt install: the locale, the deletions of the
#   cluster postgresql-18 makes with a random system identifier, of ssl-cert's random key pair and
#   of the links it leaves dangling, the two chmods, and the legion group and user;
# - compares (1) the installed packages and versions dpkg-query lists with those the status
#   :dpkg_db writes lists as installed;
# - lists the root, `find / -xdev -printf '%m %U %G %y %p\n'` less /probe and the other file
#   systems, and lists :debs_shipped the same way, extracted as root; and lists, for each package
#   the install added or upgraded, the paths dpkg-query -L gives it, rewritten as the layer rewrites
#   a data tar's (bazel/image/deb-layer.sh);
# - runs the tree half below over / and writes the tree to /probe/outputs/postinst, which the runner
#   copies out (its --output postinst), whether or not the tree differs.
#
#   postinst-parity.sh state <root> <listing>
# prints the state of each path of <listing> under <root> that no rule below excludes, a line each,
# sorted: `<path>\t<type>\t<mode>\t<uid>\t<gid>\t<content>`, the type, mode and owner the listing
# gives and the content <root> holds, a regular file's sha256 or a link's target. A listing line is
# `<octal mode> <uid> <gid> <find's %y> <absolute path>`; the container records the base's state so.
#
#   postinst-parity.sh tree <root> <listing> <base state> <shipped listing> <shipped packages> <committed> <out>
# makes the image's root comparable, writes the tree into <out>, an empty or absent directory, and
# compares it with <committed>. The owners and modes are the listings', so a harness that cannot
# give a file another owner writes them as listing lines; the content is <root>'s. It:
# - writes one fixed id into a regular /etc/machine-id and /var/lib/dbus/machine-id, in place, so
#   each keeps its mode, where systemd's and dbus's postinsts write a random one; and deletes the
#   files under /var/cache/fontconfig and /var/cache/ldconfig/aux-cache, each keyed by inode or
#   mtime and regenerated where it is missing, so no two runs would write it alike;
# - sets the last change of each /etc/shadow and /etc/shadow- line that holds one to the day of the
#   root line, the base's own, since useradd and the install scripts write the day they run;
# - writes effects.mtree, a line for each path of the listing that no package ships (no path of the
#   shipped listing), that the install created or changed from <base state>, and that no rule below
#   excludes, with its sha256-named file for a regular file; and modes.tsv, a line
#   `<path>\t<mode> <uid>:<gid>` for each path of the shipped listing whose mode or owner the
#   listing gives otherwise, sorted;
# - compares (2) effects.mtree and the files it names, and (3) modes.tsv, with <committed>'s,
#   naming each path that differs and both of its values, and for a modes.tsv path the value the
#   shipped listing gives it, which the layer keeps where modes.tsv has no line for it;
# - compares (4) each diversion of <root>'s /var/lib/dpkg/diversions, a `<from>`, `<to>`,
#   `<package>` triple of lines, with the shipped listing and <shipped packages>
#   (`<package>\t<path>` lines): dpkg puts a package's file at a diverted path at <to> instead,
#   unless the package is the diversion's own, while the layer holds every file where its data tar
#   names it, so the test fails, naming the diversion and the package, where a path of the shipped
#   listing is a diversion's <from> and a package other than the diversion's ships it, or is its <to>.
# It also fails, naming the path, where the install removed a base path or a shipped one, or left a
# path no layer can carry (a socket, a device), or any ssl-cert-snakeoil path: a layer adds paths
# and cannot remove one, and the image carries no private key.
#
# Excluded from the tree, since each is no image path or is another target's: /probe, /proc, /sys,
# /dev and /tmp; /var/log, /var/cache/apt and /var/lib/apt, what apt leaves; dpkg's status,
# status-old, available, info/ and triggers/, which :dpkg_db holds;
# /etc/ssl/certs/ca-certificates.crt, which cacerts writes; /home/legion, which the home tar
# writes; and the files normalized away above. dpkg's diversions and diversions-old are captured
# as the install leaves them, and the image's diversions add GNU tar's to that copy.
#
# Exit: 0 where the tree and modes.tsv are the committed ones and every comparison holds, 1 on a
# difference, 2 on input this cannot read.
set -eu

time=1672560000
contents=packages/daemon/image/postinst
# Fixed, so that two runs write the same tree; a valid id, since a dbus client reads
# /var/lib/dbus/machine-id, then /etc/machine-id, fails on finding none, and no container of the
# image writes either.
machine_id=6c6567696f6e2d776f726b65722d6964

fail_input() {
  echo "postinst-parity: $1" >&2
  exit 2
}

scratch=$(mktemp -d "${TMPDIR:-/tmp}/postinst-parity.XXXXXX")
trap 'rm -rf "$scratch"' EXIT

# The awk functions every step shares. parse(line) reads a listing line into L_mode (four octal
# digits), L_uid, L_gid, L_type and L_path, and answers whether it is one. excluded(path) is the
# rule above. escaped(name) is a name as an mtree spec writes it: a byte outside a safe set as
# \ and its three octal digits, which libarchive's reader decodes. merged(path) is a path under
# /bin, /sbin, /lib, /lib32, /lib64 or /libx32 under /usr, as deb_layer rewrites a data tar's, which
# drops those directories themselves.
lib='
function parse(line) {
  if (!match(line, /^[0-7]+ [0-9]+ [0-9]+ [a-zA-Z] \//)) return 0
  split(line, field, " ")
  L_mode = sprintf("%04d", field[1] + 0)
  L_uid = field[2]
  L_gid = field[3]
  L_type = field[4]
  L_path = substr(line, RLENGTH)
  return 1
}
function excluded(path) {
  return path ~ /^\/(probe|proc|sys|dev|tmp|var\/log|var\/cache\/apt|var\/lib\/apt|var\/lib\/dpkg\/info|var\/lib\/dpkg\/triggers|home\/legion)(\/|$)/ ||
    path ~ /^\/var\/lib\/dpkg\/(status|status-old|available)$/ ||
    path == "/etc/ssl/certs/ca-certificates.crt" || path ~ /^\/var\/cache\/fontconfig\// ||
    path == "/var/cache/ldconfig/aux-cache"
}
function escaped(name,   out, i, c) {
  if (!ords) for (i = 1; i < 256; i++) ord[sprintf("%c", i)] = i
  ords = 1
  out = ""
  for (i = 1; i <= length(name); i++) {
    c = substr(name, i, 1)
    out = out (c ~ /[A-Za-z0-9._\/:+,@%~-]/ ? c : sprintf("\\%03o", ord[c]))
  }
  return out
}
function merged(path) {
  return path ~ /^\/(bin|sbin|lib|lib32|lib64|libx32)\/./ ? "/usr" path : path
}
'

# entries <listing> <out> [<paths to skip>]: <out> holds `<path>\t<type>\t<mode>\t<uid>\t<gid>` for
# each line of <listing> but those excluded and those the skip file names; with no skip file, every
# line, excluded or not, so a check sees every path.
entries() {
  LC_ALL=C awk -v listing="$1" -v skip="${3:-}" "$lib"'
    BEGIN {
      if (skip != "") while ((getline line < skip) > 0) skipped[line] = 1
      while ((getline line < listing) > 0) {
        n++
        if (!parse(line)) {
          printf "postinst-parity: %s line %d is no `<mode> <uid> <gid> <type> <path>` line: %s\n", listing, n, line > "/dev/stderr"
          exit 2
        }
        if (skip != "" && (excluded(L_path) || L_path in skipped)) continue
        print L_path "\t" L_type "\t" L_mode "\t" L_uid "\t" L_gid
      }
    }' > "$2"
}

# state <root> <listing> [<paths to skip>]: the state lines of the usage above, on stdout.
state() {
  st_root=${1%/}
  entries "$2" "$scratch/state-entries" "${3:-/dev/null}"
  # Each content is read by one call over many paths, whose answers come in the order of the paths;
  # a path the call cannot read stops the run, so no answer pairs with another path.
  for st_type in f l; do
    awk -F '\t' -v type="$st_type" '$2 == type { print $1 }' "$scratch/state-entries" > "$scratch/state-$st_type"
    awk -v root="$st_root" '{ print root $0 }' "$scratch/state-$st_type" | tr '\n' '\0' > "$scratch/state-$st_type.nul"
  done
  xargs -0 -r sha256sum -- < "$scratch/state-f.nul" > "$scratch/state-sums" ||
    fail_input "the root $1 lacks, or cannot give, a regular file its listing names"
  sed 's/^\\//; s/ .*//' "$scratch/state-sums" > "$scratch/state-f.content"
  xargs -0 -r readlink -- < "$scratch/state-l.nul" > "$scratch/state-l.content" ||
    fail_input "the root $1 lacks a link its listing names"
  for st_type in f l; do
    [ "$(wc -l < "$scratch/state-$st_type")" = "$(wc -l < "$scratch/state-$st_type.content")" ] ||
      fail_input "a path of type $st_type under $1 holds a newline, which no listing line can name"
    paste "$scratch/state-$st_type" "$scratch/state-$st_type.content" > "$scratch/state-$st_type.pairs"
  done
  LC_ALL=C awk -F '\t' -v files="$scratch/state-f.pairs" -v links="$scratch/state-l.pairs" '
    BEGIN {
      while ((getline line < files) > 0) { split(line, f, "\t"); content[f[1]] = f[2] }
      while ((getline line < links) > 0) { i = index(line, "\t"); content[substr(line, 1, i - 1)] = substr(line, i + 1) }
    }
    { print $0 "\t" ($1 in content ? content[$1] : "-") }
  ' "$scratch/state-entries" | LC_ALL=C sort
}

normalize() {
  n_root=${1%/}
  if [ -f "$n_root/etc/shadow" ]; then
    day=$(awk -F: '$1 == "root" { print $3; exit }' "$n_root/etc/shadow")
    [ -n "$day" ] || fail_input "$n_root/etc/shadow has no root line with a last change"
    for n_file in "$n_root/etc/shadow" "$n_root/etc/shadow-"; do
      [ -f "$n_file" ] || continue
      awk -F: -v OFS=: -v day="$day" '$3 != "" { $3 = day } { print }' "$n_file" > "$scratch/shadow"
      # Written in place, so the file keeps its owner and mode.
      cat "$scratch/shadow" > "$n_file"
    done
  fi
  for n_file in "$n_root/etc/machine-id" "$n_root/var/lib/dbus/machine-id"; do
    if [ -f "$n_file" ] && [ ! -L "$n_file" ]; then
      echo "$machine_id" > "$n_file"
    fi
  done
  if [ -d "$n_root/var/cache/fontconfig" ]; then
    find "$n_root/var/cache/fontconfig" -mindepth 1 -delete
  fi
  rm -f "$n_root/var/cache/ldconfig/aux-cache"
}

# compare_keyed <what> <committed> <here> [<shipped values>]: each line of two files keyed by its
# first field, split by <tab> or a space as the file's kind has it; prints a difference line for
# each key whose lines differ, ending, with <shipped values> (`<path>\t<value>` lines), in the value
# that file gives the key or the word that it gives none.
compare_keyed() {
  LC_ALL=C awk -v what="$1" -v committed="$2" -v shipped="${4:-}" '
    function key(line) { return what == "modes.tsv" ? substr(line, 1, index(line "\t", "\t") - 1) : substr(line, 1, index(line " ", " ") - 1) }
    function rest(line) { return substr(line, length(key(line)) + 2) }
    function ship(k) {
      if (shipped == "") return ""
      return k in data ? "; :debs_shipped gives it \"" data[k] "\"" : "; :debs_shipped holds no " k
    }
    BEGIN {
      while ((getline line < committed) > 0) if (line != "#mtree" && line != "") old[key(line)] = rest(line)
      if (shipped != "") while ((getline line < shipped) > 0) { i = index(line, "\t"); data[substr(line, 1, i - 1)] = substr(line, i + 1) }
    }
    $0 != "#mtree" && $0 != "" {
      k = key($0)
      if (!(k in old)) print what ": " k " is \"" rest($0) "\" here and has no committed line" ship(k)
      else if (old[k] != rest($0)) print what ": " k " is \"" rest($0) "\" here and \"" old[k] "\" in the committed file" ship(k)
      delete old[k]
    }
    END { for (k in old) print what ": " k " has no line here and is \"" old[k] "\" in the committed file" ship(k) }
  ' "$3" | LC_ALL=C sort
}

names() {
  find "$1" -mindepth 1 -maxdepth 1 | sed 's|^.*/||' | LC_ALL=C sort
}

# tree <the arguments of the usage above>: sets t_result, 1 where anything differs and 0 where
# nothing does. Its exit is no condition of its caller, where set -e would stop applying inside it.
tree() {
  t_root=${1%/} t_listing=$2 t_before=$3 t_shipped=$4 t_packages=$5 t_committed=$6 t_out=$7
  [ -d "$t_root/" ] || fail_input "the root $1 is no directory"
  for t_file in "$t_listing" "$t_before" "$t_shipped" "$t_packages"; do
    [ -f "$t_file" ] || fail_input "$t_file is no file"
  done
  [ -d "$t_committed" ] || fail_input "the committed tree $t_committed is no directory"
  mkdir -p "$t_out"
  [ -z "$(ls -A "$t_out")" ] || fail_input "$t_out holds files already, and the tree is written alone there"

  normalize "$t_root"
  entries "$t_shipped" "$scratch/shipped"
  awk -F '\t' '{ print $1 "\t" $3 " " $4 ":" $5 }' "$scratch/shipped" > "$scratch/shipped-values"
  entries "$t_listing" "$scratch/listed"
  cut -f 1 "$scratch/shipped" > "$scratch/data-paths"
  state "$t_root" "$t_listing" "$scratch/data-paths" > "$scratch/after"

  # The paths the tree holds, the modes.tsv lines, and each difference no tree can carry.
  LC_ALL=C awk -F '\t' -v before="$t_before" -v shipped="$scratch/shipped" -v listed="$scratch/listed" \
    -v written="$scratch/written" -v modes="$scratch/modes" -v problems="$scratch/problems" '
    BEGIN {
      while ((getline line < before) > 0) { i = index(line, "\t"); base[substr(line, 1, i - 1)] = line }
      while ((getline line < listed) > 0) {
        split(line, f, "\t")
        here[f[1]] = f[3] " " f[4] ":" f[5]
        if (f[1] ~ /ssl-cert-snakeoil/) print "the install leaves " f[1] ", a path of ssl-cert'\''s key pair" > problems
      }
      while ((getline line < shipped) > 0) {
        split(line, f, "\t")
        data[f[1]] = 1
        if (!(f[1] in here)) print "the install leaves no " f[1] ", which a package ships, and a layer cannot remove it" > problems
        else if (here[f[1]] != f[3] " " f[4] ":" f[5]) print f[1] "\t" here[f[1]] > modes
      }
      for (path in base)
        if (!(path in here) && !(path in data)) print "the install removed " path ", a path of the base, and a layer cannot remove it" > problems
    }
    base[$1] != $0 {
      if ($2 != "f" && $2 != "d" && $2 != "l") print "the install leaves " $1 " of type " $2 ", which no layer here carries" > problems
      else print > written
    }
  ' "$scratch/after"
  touch "$scratch/written" "$scratch/modes" "$scratch/problems"

  # (4) Each diversion, against the paths the layer holds and the packages that ship them.
  if [ -f "$t_root/var/lib/dpkg/diversions" ]; then
    LC_ALL=C awk -v shipped="$scratch/shipped" -v packages="$t_packages" "$lib"'
      BEGIN {
        while ((getline line < shipped) > 0) layer[substr(line, 1, index(line, "\t") - 1)] = 1
        while ((getline line < packages) > 0) {
          i = index(line, "\t")
          path = substr(line, i + 1)
          owners[path] = owners[path] SUBSEP substr(line, 1, i - 1)
        }
      }
      { field[(NR - 1) % 3] = $0 }
      NR % 3 == 0 {
        diversion = "the diversion of " field[0] " to " field[1] " by " field[2] ": "
        from = merged(field[0])
        if (from in layer) {
          n = split(owners[from], owner, SUBSEP)
          for (k = 2; k <= n; k++)
            if (owner[k] != field[2]) print diversion owner[k] " ships " from ", which the layer holds there and dpkg puts at " field[1]
        }
        to = merged(field[1])
        if (to in layer) {
          n = split(owners[to], owner, SUBSEP)
          if (n < 2) print diversion "the layer holds " to ", the path dpkg puts the diverted file at"
          for (k = 2; k <= n; k++) print diversion owner[k] " ships " to ", the path dpkg puts the diverted file at"
        }
      }
      END { if (NR % 3 != 0) print "/var/lib/dpkg/diversions holds " NR " lines, which are no whole <from>, <to>, <package> triples" }
    ' "$t_root/var/lib/dpkg/diversions" >> "$scratch/problems"
  fi

  # The tree: a regular file's bytes under their sha256, and the spec, sorted by path.
  while IFS="$(printf '\t')" read -r w_path w_type _ _ _ w_content; do
    if [ "$w_type" = f ] && [ ! -e "$t_out/$w_content" ]; then
      cat "$t_root$w_path" > "$t_out/$w_content"
    fi
  done < "$scratch/written"
  LC_ALL=C awk -F '\t' -v time="$time" -v contents="$contents" "$lib"'
    BEGIN { print "#mtree" }
    {
      name = $1 == "/" ? "." : "." escaped($1)
      kind = $2 == "f" ? "file" : $2 == "d" ? "dir" : "link"
      line = name " type=" kind " mode=" $3 " uid=" $4 " gid=" $5 " time=" time
      if ($2 == "f") line = line " contents=" contents "/" $6
      if ($2 == "l") line = line " link=" escaped($6)
      print line
    }' "$scratch/written" > "$t_out/effects.mtree"
  LC_ALL=C sort "$scratch/modes" > "$t_out/modes.tsv"

  # (2) and (3), against the committed tree.
  for t_name in effects.mtree modes.tsv; do
    if [ -f "$t_committed/$t_name" ]; then
      cp "$t_committed/$t_name" "$scratch/committed-$t_name"
    else
      : > "$scratch/committed-$t_name"
    fi
    if [ "$t_name" = modes.tsv ]; then
      compare_keyed "$t_name" "$scratch/committed-$t_name" "$t_out/$t_name" "$scratch/shipped-values" >> "$scratch/problems"
    else
      compare_keyed "$t_name" "$scratch/committed-$t_name" "$t_out/$t_name" >> "$scratch/problems"
    fi
  done
  names "$t_committed" > "$scratch/committed-names"
  names "$t_out" > "$scratch/out-names"
  LC_ALL=C comm -23 "$scratch/out-names" "$scratch/committed-names" | sed 's|^|the committed tree lacks postinst/|' >> "$scratch/problems"
  LC_ALL=C comm -13 "$scratch/out-names" "$scratch/committed-names" | grep -vx -e effects.mtree -e modes.tsv |
    sed 's|^\(.*\)$|the committed tree holds postinst/\1, which no captured path holds|' >> "$scratch/problems" || true
  LC_ALL=C comm -12 "$scratch/out-names" "$scratch/committed-names" | grep -vx -e effects.mtree -e modes.tsv > "$scratch/shared-names" || true
  while read -r t_name; do
    if [ ! -f "$t_committed/$t_name" ] || [ "$(sha256sum < "$t_committed/$t_name" | cut -d ' ' -f 1)" != "$t_name" ]; then
      echo "the committed postinst/$t_name does not hold the bytes its name gives" >> "$scratch/problems"
    fi
  done < "$scratch/shared-names"

  t_paths=$(($(wc -l < "$t_out/effects.mtree") - 1))
  t_modes=$(wc -l < "$t_out/modes.tsv")
  t_result=0
  if [ -s "$scratch/problems" ]; then
    sed 's/^/postinst-parity: /' "$scratch/problems" >&2
    echo "postinst-parity: $(wc -l < "$scratch/problems") differences; the tree written here, $t_paths paths and $t_modes modes.tsv lines, is in $t_out" >&2
    t_result=1
    return
  fi
  echo "postinst-parity: the tree, $t_paths paths, and modes.tsv, $t_modes lines, are the committed ones"
}

# member <name> <file>: one member of an ar archive, its header and its bytes, padded to an even
# length, as dpkg-deb writes a .deb's.
member() {
  m_size=$(wc -c < "$2")
  printf '%-16s%-12s%-6s%-6s%-8s%-10s`\n' "$1" 0 0 0 100644 "$m_size"
  cat "$2"
  [ $((m_size % 2)) = 0 ] || printf '\n'
}

listing() {
  find / -xdev \( -path /probe -o -path /proc -o -path /sys -o -path /dev -o -path /tmp \) -prune -o \
    -printf '%m %U %G %y %p\n'
}

container() {
  files=/probe/files work=/probe/work out=/probe/outputs/postinst
  [ "$(id -u)" = 0 ] || fail_input "it runs as root, as the install does"
  for c_file in parity_set.tar dpkg_status debs_shipped.tar.gz committed; do
    [ -e "$files/$c_file" ] || fail_input "the runner gives no $files/$c_file"
  done
  mkdir -p "$work/set" "$work/debs" "$work/shipped"

  listing > "$scratch/base.listing"
  state / "$scratch/base.listing" > "$scratch/base.state"
  dpkg-query -W -f '${db:Status-Status}\t${Package}\t${Version}\n' |
    awk -F '\t' '$1 == "installed" { print $2 " " $3 }' | LC_ALL=C sort > "$scratch/installed-base"

  tar -xf "$files/parity_set.tar" -C "$work/set"
  printf '2.0\n' > "$work/debian-binary"
  for c_dir in "$work/set"/*/; do
    c_name=$(basename "$c_dir")
    set -- "$c_dir"control.tar.*
    [ "$#" = 1 ] && [ -f "$1" ] || fail_input "$c_name has no one control tar in parity_set.tar"
    c_control=$1
    set -- "$c_dir"data.tar.*
    [ "$#" = 1 ] && [ -f "$1" ] || fail_input "$c_name has no one data tar in parity_set.tar"
    {
      printf '!<arch>\n'
      member debian-binary "$work/debian-binary"
      member "${c_control##*/}" "$c_control"
      member "${1##*/}" "$1"
    } > "$work/debs/$c_name.deb"
  done
  rm -rf "$work/set"
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "$work"/debs/*.deb
  rm -rf "$work/debs"

  echo 'en_US.UTF-8 UTF-8' > /etc/locale.gen && locale-gen
  rm -rf /var/lib/apt/lists/* /var/lib/postgresql /etc/postgresql \
    /etc/ssl/private/ssl-cert-snakeoil.key /etc/ssl/certs/ssl-cert-snakeoil.pem
  find /etc/ssl/certs -xtype l -delete
  chmod u-s /usr/lib/openssh/ssh-keysign
  chmod g-s /usr/bin/ssh-agent
  groupadd --gid 1000 legion
  useradd --uid 1000 --gid 1000 --create-home --shell /bin/bash legion

  c_status=0
  # (1) The packages dpkg installed, against those :dpkg_db's status records.
  dpkg-query -W -f '${db:Status-Status}\t${Package}\t${Version}\n' |
    awk -F '\t' '$1 == "installed" { print $2 " " $3 }' | LC_ALL=C sort > "$scratch/installed-here"
  awk 'BEGIN { RS = "" } {
    package = version = status = ""
    n = split($0, lines, "\n")
    for (i = 1; i <= n; i++) {
      if (lines[i] ~ /^Package:/) { package = lines[i]; sub(/^Package:[ \t]*/, "", package) }
      if (lines[i] ~ /^Version:/) { version = lines[i]; sub(/^Version:[ \t]*/, "", version) }
      if (lines[i] ~ /^Status:/) { status = lines[i]; sub(/^Status:[ \t]*/, "", status) }
    }
    if (status == "install ok installed") print package " " version
  }' "$files/dpkg_status" | LC_ALL=C sort > "$scratch/installed-status"
  LC_ALL=C comm -3 "$scratch/installed-here" "$scratch/installed-status" | awk -F '\t' '
    $1 != "" { print "postinst-parity: dpkg-query lists " $1 " as installed, and :dpkg_db'\''s status does not" }
    $2 != "" { print "postinst-parity: :dpkg_db'\''s status lists " $2 " as installed, and dpkg-query does not" }
  ' > "$scratch/packages"
  if [ -s "$scratch/packages" ]; then
    cat "$scratch/packages" >&2
    c_status=1
  fi

  tar --numeric-owner -xpzf "$files/debs_shipped.tar.gz" -C "$work/shipped"
  find "$work/shipped" -mindepth 1 -printf '%m %U %G %y /%P\n' > "$scratch/shipped.listing"
  rm -rf "$work"
  listing > "$scratch/after.listing"
  # The paths of each package the install added or upgraded, as the layer names them.
  LC_ALL=C comm -23 "$scratch/installed-here" "$scratch/installed-base" | cut -d ' ' -f 1 > "$scratch/added"
  while read -r c_package; do
    dpkg-query -L "$c_package" | LC_ALL=C awk -v package="$c_package" "$lib"'
      /^\// && $0 !~ /^\/(bin|sbin|lib|lib32|lib64|libx32)$/ { print package "\t" merged($0) }'
  done < "$scratch/added" > "$scratch/shipped.packages"
  tree / "$scratch/after.listing" "$scratch/base.state" "$scratch/shipped.listing" "$scratch/shipped.packages" \
    "$files/committed" "$out"
  [ "$t_result" = 0 ] || c_status=1
  return "$c_status"
}

case ${1:-} in
  '') container ;;
  state)
    [ "$#" = 3 ] || fail_input "usage: postinst-parity.sh state <root> <listing>"
    state "$2" "$3"
    ;;
  tree)
    [ "$#" = 8 ] || fail_input "usage: postinst-parity.sh tree <root> <listing> <base state> <shipped listing> <shipped packages> <committed> <out>"
    tree "$2" "$3" "$4" "$5" "$6" "$7" "$8"
    exit "$t_result"
    ;;
  *) fail_input "usage: postinst-parity.sh [state <root> <listing> | tree <root> <listing> <base state> <shipped listing> <shipped packages> <committed> <out>]" ;;
esac
