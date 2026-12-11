#!/usr/bin/env bash
# make-overlay.sh <tree> <id>
#
# Builds the Go overlay of forcing <id> for one tree, from that tree's own files. It reads
# control-<id>.patch from ${CONTROLS_DIR:-<this script's directory>/controls}: a unified diff whose
# paths are a/<path> and b/<path>, each <path> relative to the tree's root (the repository root),
# written once against the head's files. It copies each file the patch names from <tree> to
# <tree>/forced/<id>/<path>, applies the patch to those copies with GNU patch (a hunk may move,
# none may need fuzz), and writes <tree>/forced/<id>.json for go test -overlay (forced-run.sh):
#
#   {"Replace": {"<tree>/<path>": "<tree>/forced/<id>/<path>", ...}}
#
# with <tree> absolute. A patch may add files (--- /dev/null); it may not delete or rename one.
# A file the patch adds that <tree> holds already, byte for byte as the patch would add it (at the
# head, a test the base lacks), is left to the tree: the JSON does not name it, and stderr says
# "already present, identical: <path>". Held with other bytes, it is refused.
#
# Exit 0: the overlay is written, replacing any earlier one of <id>; its JSON path is printed.
# Exit 2: anything else: no patch, a patch this script cannot read, a file it modifies missing
# from <tree>, a file it adds that <tree> holds with other bytes (or not as a regular file), a hunk
# that does not apply exactly. Nothing of <id> is left then: no forced/<id>/, no
# forced/<id>.json, and an overlay of <id> an earlier run wrote is removed, so a forcing that
# misses its anchor reads as unknown and never runs an older forcing.
set -uo pipefail

me=make-overlay
forced_dir=''
id=''
staging=''
json_tmp=''
made_forced=''
written=''

say() { printf '%s: %s\n' "$me" "$*" >&2; }
fail() {
	say "$*"
	exit 2
}

# On any exit but success, remove what this run made and any earlier overlay of <id>.
cleanup() {
	[ -n "$written" ] && return
	[ -n "$staging" ] && rm -rf -- "$staging"
	[ -n "$json_tmp" ] && rm -f -- "$json_tmp"
	[ -n "$forced_dir" ] || return
	if [ -e "$forced_dir/$id" ] || [ -e "$forced_dir/$id.json" ]; then
		rm -rf -- "${forced_dir:?}/$id" "$forced_dir/$id.json"
		say "removed the earlier overlay of $id ($forced_dir/$id.json)"
	fi
	[ -n "$made_forced" ] && rmdir -- "$forced_dir" 2>/dev/null
	return 0
}
trap cleanup EXIT
trap 'exit 2' HUP INT TERM

json_string() {
	local s=$1
	s=${s//\\/\\\\}
	s=${s//\"/\\\"}
	printf '"%s"' "$s"
}

[ "$#" -eq 2 ] || fail "usage: make-overlay.sh <tree> <id>"
tree_arg=$1
id_arg=$2
[[ $id_arg =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || fail "bad id '$id_arg': want letters, digits, '.', '_' or '-', not starting with a punctuation mark"
[ -d "$tree_arg" ] || fail "no tree at $tree_arg"
tree=$(cd -- "$tree_arg" && pwd) || fail "cannot enter $tree_arg"
[[ $tree == *[[:cntrl:]]* ]] && fail "the tree's path holds a control character"
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd) || fail "cannot find this script's directory"
controls=${CONTROLS_DIR:-$script_dir/controls}
id=$id_arg
forced_dir=$tree/forced

patch_name=control-$id.patch
[ -f "$controls/$patch_name" ] || fail "no $patch_name in $controls"
patch_file=$(cd -- "$controls" && pwd)/$patch_name || fail "cannot enter $controls"

# The files the patch names, one "M<tab><path>" (modified) or "A<tab><path>" (added) line each, or
# one "E<tab><reason>" line. Hunk bodies are counted from their headers, so a body line that
# starts with "--- " or "+++ " is never read as a file header.
listing=$(awk '
	function strip(s) { sub(/\t.*$/, "", s); return s }
	function count(range,   n, part) { n = split(range, part, ","); return n == 1 ? 1 : part[2] + 0 }
	function bad(reason) { print "E\t" reason; failed = 1; exit }
	oldLeft > 0 || newLeft > 0 {
		c = substr($0, 1, 1)
		if (c == " " || $0 == "") { oldLeft--; newLeft-- }
		else if (c == "-") oldLeft--
		else if (c == "+") newLeft--
		else if (c != "\\") bad("line " NR " ends a hunk before its header'"'"'s count")
		next
	}
	/^--- / { old = strip(substr($0, 5)); haveOld = 1; next }
	/^\+\+\+ / {
		if (!haveOld) bad("line " NR ": a +++ line with no --- line before it")
		new = strip(substr($0, 5)); haveOld = 0
		if (new == "/dev/null") bad(old " is deleted: an overlay here replaces or adds files only")
		if (substr(new, 1, 2) != "b/") bad("line " NR ": " new " does not start with b/")
		path = substr(new, 3)
		if (old == "/dev/null") print "A\t" path
		else if (old == "a/" path) print "M\t" path
		else bad("line " NR ": " old " and " new " name different files")
		files++
		next
	}
	/^@@ / {
		if (!match($0, /^@@ -[0-9]+(,[0-9]+)? \+[0-9]+(,[0-9]+)? @@/)) bad("line " NR ": a hunk header this script cannot read")
		split(substr($0, 4, RLENGTH - 6), ranges, " ")
		oldLeft = count(ranges[1]); newLeft = count(ranges[2])
		next
	}
	END {
		if (failed) exit
		if (oldLeft > 0 || newLeft > 0) print "E\tthe patch ends inside a hunk"
		else if (!files) print "E\tthe patch names no file"
	}
' "$patch_file") || fail "cannot read $patch_file"

paths=()
declare -A kind_of=() present=()
while IFS=$'\t' read -r kind path; do
	[ "$kind" = E ] && fail "$patch_name: $path"
	case "$path" in
	'' | /* | .. | ../* | */.. | */../*) fail "$patch_name names '$path': want a path inside the tree" ;;
	esac
	[[ $path == *[[:cntrl:]]* ]] && fail "$patch_name names a path holding a control character"
	if [ -n "${kind_of[$path]+set}" ]; then
		[ "${kind_of[$path]}" = "$kind" ] || fail "$patch_name both adds and modifies $path"
		continue
	fi
	kind_of[$path]=$kind
	paths+=("$path")
	if [ "$kind" = M ]; then
		[ -f "$tree/$path" ] || fail "$patch_name modifies $path, which $tree does not hold"
	elif [ -L "$tree/$path" ] || { [ -e "$tree/$path" ] && [ ! -f "$tree/$path" ]; }; then
		fail "$patch_name adds $path, which $tree holds already, and not as a regular file"
	elif [ -e "$tree/$path" ]; then
		present[$path]=1
	fi
done <<<"$listing"

if [ ! -d "$forced_dir" ]; then
	[ -e "$forced_dir" ] && fail "$forced_dir is not a directory"
	mkdir -- "$forced_dir" || fail "cannot make $forced_dir"
	made_forced=1
fi
staging=$(mktemp -d "$forced_dir/.$id.XXXXXX") || fail "cannot make a staging directory in $forced_dir"
chmod 0755 "$staging" || fail "cannot set the mode of $staging"
for path in "${paths[@]}"; do
	mkdir -p -- "$staging/$(dirname -- "$path")" || fail "cannot make the directory of $path"
	if [ "${kind_of[$path]}" = M ]; then
		cp -- "$tree/$path" "$staging/$path" || fail "cannot copy $path"
	fi
done

# -F0: a hunk applies at its own context or at an offset, never with fuzz. -N: a patch that looks
# reversed or applied already is refused, not reversed. No .orig, no .rej.
patch_cmd=(patch -p1 -F0 -N --no-backup-if-mismatch -r - -d "$staging" -i "$patch_file")
if ! answer=$("${patch_cmd[@]}" --dry-run </dev/null 2>&1); then
	printf '%s\n' "$answer" >&2
	fail "$patch_name does not apply to $tree's files (dry run)"
fi
if ! answer=$("${patch_cmd[@]}" </dev/null 2>&1); then
	printf '%s\n' "$answer" >&2
	fail "$patch_name did not apply to $tree's files"
fi
printf '%s\n' "$answer" >&2

# The copies are exactly the files the JSON names: nothing the listing missed (a git diff of an
# empty new file has no ---/+++ lines), nothing patch left beside them.
expected=$(printf '%s\n' "${paths[@]}" | LC_ALL=C sort)
found=$(find "$staging" ! -type d -printf '%P\n' | LC_ALL=C sort)
[ "$found" = "$expected" ] || fail "after the patch the copies are:
$found
but the patch names:
$expected"

# A file the patch adds and the tree holds already: the same bytes are left to the tree, other
# bytes are refused.
replaced=()
for path in "${paths[@]}"; do
	if [ -z "${present[$path]+set}" ]; then
		replaced+=("$path")
	elif cmp -s -- "$tree/$path" "$staging/$path"; then
		rm -f -- "$staging/$path" || fail "cannot remove the copy of $path"
		say "already present, identical: $path"
	else
		fail "$patch_name adds $path, which $tree holds already with other bytes"
	fi
done
find "$staging" -mindepth 1 -type d -empty -delete || fail "cannot remove the empty directories of $staging"

json_tmp=$(mktemp "$forced_dir/.$id.json.XXXXXX") || fail "cannot make a temporary JSON file in $forced_dir"
{
	printf '{\n  "Replace": {\n'
	last=$((${#replaced[@]} - 1))
	for i in "${!replaced[@]}"; do
		path=${replaced[$i]}
		sep=','
		[ "$i" -eq "$last" ] && sep=''
		printf '    %s: %s%s\n' "$(json_string "$tree/$path")" "$(json_string "$forced_dir/$id/$path")" "$sep"
	done
	printf '  }\n}\n'
} >"$json_tmp" || fail "cannot write $json_tmp"
chmod 0644 "$json_tmp" || fail "cannot set the mode of $json_tmp"

rm -rf -- "${forced_dir:?}/$id" "$forced_dir/$id.json" || fail "cannot remove the earlier overlay of $id"
mv -- "$staging" "$forced_dir/$id" || fail "cannot move $staging to $forced_dir/$id"
staging=''
mv -- "$json_tmp" "$forced_dir/$id.json" || fail "cannot move $json_tmp to $forced_dir/$id.json"
json_tmp=''
written=1
printf '%s\n' "$forced_dir/$id.json"
