#!/bin/sh
# apply-patches.sh SRC ADDED: patches the GNU tar source tree SRC for the worker image's tar.
#
# 1. It applies Ubuntu's SRC/debian/patches/series whole, in its order, with `patch -p1 -F 0`,
#    as dpkg-source applies a quilt series: no fuzz, so a patch whose context moved fails here.
#    A blank line and a `#` comment are skipped. A line `NAME -pN` is applied with -pN. A line
#    with any other option is refused, because the build would then not apply what Ubuntu applies.
#    It prints each patch's name and header, and it fails unless the count of patches it applied
#    equals the count of entries in the series.
# 2. It applies each ADDED/*.patch in name order. It prints each one's name and header, and it
#    checks the header before it applies the patch. A patch whose header is not valid is refused
#    with exit 1, the file's name and the rule.
#
# The header of a patch is its lines before the first line that starts with `--- `, `diff ` or
# `Index: ` (patch_header). A valid header (check_header) has a `Description:` or `Subject:` line
# with text, and at least one source: an `Origin: upstream, https://...` line, a
# `CVE-<year>-<number>` id, or a `Bug:` or `Bug-<Vendor>:` line with an https:// address. These are
# DEP-3's fields (https://dep-team.pages.debian.net/deps/dep3/). A patch that `git format-patch` or
# cgit wrote keeps its own `Subject:` line in the header, because the header ends only at the diff.
#
# Exit status: 0 when every patch applied; 1 when a patch did not apply, a series line has an
# option other than -pN, a series entry names no file, the counts differ, ADDED holds no patch, or
# an added patch's header is not valid; 2 for a wrong argument.
#
# It is POSIX sh: it runs under Alpine's busybox ash and under Debian's and Ubuntu's dash.
# scripts/e2e/lib/worker-tar.test.ts calls patch_header and check_header, and runs the whole script
# over a copy of Ubuntu's series with a stand-in for patch.
set -eu
LC_ALL=C
export LC_ALL

# patch_header FILE [INDENT]: the lines of FILE before its first line that starts with `--- `,
# `diff ` or `Index: `, each prefixed with INDENT (empty by default).
patch_header() {
  INDENT="${2-}" awk '/^(--- |diff |Index: )/ { exit } { print ENVIRON["INDENT"] $0 }' "$1"
}

# check_header FILE: returns 0 when the header of FILE is valid. Otherwise it prints, on stderr,
# the file and the part of the rule that its header breaks, and returns 1.
# One awk reads the header, which ends where patch_header ends it. It prints the first of the two
# rules that the header breaks, or valid. Any other output, such as none from an awk that cannot
# read FILE, counts as no text. `[ \t\n\v\f\r]` is the C locale's [[:space:]]. A CVE id's digits
# are written out, so the pattern needs no interval expression.
check_header() {
  rule="a header needs a Description: or Subject: line with text, and an 'Origin: upstream, https://...' line, a CVE-<year>-<number> id, or a Bug: or Bug-<Vendor>: line with an https:// address"
  case $(awk '
    /^(--- |diff |Index: )/ { exit }
    # Each rule reads a line as a $(patch_header FILE) capture holds it.
    # dash and BusyBox ash drop each NUL byte from the output that $(...) captures.
    # mawk 1.3.4 keeps each NUL byte in a line, so this gsub removes each one.
    # BusyBox awk ends a line at a NUL byte, as at a newline, so this gsub finds no NUL to remove.
    { gsub(/\0/, "") }
    /^(Description|Subject):[ \t\n\v\f\r]*[^ \t\n\v\f\r]/ { text = 1 }
    /^Origin:[ \t\n\v\f\r]*upstream,[ \t\n\v\f\r]*https:\/\/[^ \t\n\v\f\r]/ { source = 1 }
    /CVE-[0-9][0-9][0-9][0-9]-[0-9][0-9][0-9][0-9]/ { source = 1 }
    /^Bug(-[A-Za-z]+)?:[ \t\n\v\f\r]*https:\/\/[^ \t\n\v\f\r]/ { source = 1 }
    END { if (!text) print "no text"; else if (!source) print "no source"; else print "valid" }
  ' "$1") in
    valid) ;;
    'no source')
      printf 'apply-patches: %s: the header names no upstream commit, CVE or upstream report (%s)\n' "$1" "$rule" >&2
      return 1
      ;;
    *)
      printf 'apply-patches: %s: the header has no Description: or Subject: line with text (%s)\n' "$1" "$rule" >&2
      return 1
      ;;
  esac
}

# print_header FILE: the header of FILE, each line indented by four spaces.
print_header() {
  patch_header "$1" '    ' || :
}

# apply_patch FILE LEVEL: FILE applied to the source tree with -pLEVEL and no fuzz, or exit 1.
apply_patch() {
  if ! patch -d "$src" -s -t -F 0 -N -p"$2" < "$1"; then
    printf 'apply-patches: %s did not apply (patch -p%s -F 0)\n' "$1" "$2" >&2
    exit 1
  fi
}

if [ "$#" -ne 2 ]; then
  echo "usage: apply-patches.sh SRC ADDED" >&2
  exit 2
fi
src=$1
added=$2
series=$src/debian/patches/series
if [ ! -f "$series" ]; then
  printf 'apply-patches: %s is not a file\n' "$series" >&2
  exit 2
fi
if [ ! -d "$added" ]; then
  printf 'apply-patches: %s is not a directory\n' "$added" >&2
  exit 2
fi

# The series' entries, counted apart from the loop below: each line that holds a word outside a
# comment.
entries=$(awk '{ sub(/^#.*/, ""); sub(/[[:space:]]#.*/, "") } NF > 0 { n++ } END { print n + 0 }' "$series")
printf 'apply-patches: %s holds %s entries\n' "$series" "$entries"

applied=0
number=0
while IFS= read -r line || [ -n "$line" ]; do
  number=$((number + 1))
  # The line splits into its words, as quilt and dpkg-source read a series line.
  set -f
  # shellcheck disable=SC2086
  set -- $line
  set +f
  [ "$#" -eq 0 ] && continue
  case $1 in '#'*) continue ;; esac
  name=$1
  shift
  level=1
  for option in "$@"; do
    case $option in
      '#'*) break ;;
      -p[0-9] | -p[0-9][0-9]) level=${option#-p} ;;
      *)
        printf 'apply-patches: %s line %s: %s carries the option %s, and only -pN is applied\n' \
          "$series" "$number" "$name" "$option" >&2
        exit 1
        ;;
    esac
  done
  file=$src/debian/patches/$name
  if [ ! -f "$file" ]; then
    printf 'apply-patches: %s line %s names %s, which %s/debian/patches does not hold\n' \
      "$series" "$number" "$name" "$src" >&2
    exit 1
  fi
  applied=$((applied + 1))
  printf 'apply-patches: series patch %s: %s (-p%s)\n' "$applied" "$name" "$level"
  print_header "$file"
  apply_patch "$file" "$level"
done < "$series"
if [ "$applied" -ne "$entries" ]; then
  printf "apply-patches: applied %s patches of the series' %s entries\n" "$applied" "$entries" >&2
  exit 1
fi
printf "apply-patches: applied Ubuntu's series whole: %s of %s entries\n" "$applied" "$entries"

count=0
for file in "$added"/*.patch; do
  if [ ! -f "$file" ]; then
    printf 'apply-patches: %s holds no .patch file\n' "$added" >&2
    exit 1
  fi
  count=$((count + 1))
  printf 'apply-patches: added patch %s: %s\n' "$count" "${file##*/}"
  print_header "$file"
  check_header "$file" || exit 1
  apply_patch "$file" 1
done
printf 'apply-patches: applied %s added patches\n' "$count"
