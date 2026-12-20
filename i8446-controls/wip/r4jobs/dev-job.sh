#!/usr/bin/env bash
# dev-job.sh [--dry-run] [--keep-job] --mode controls|mutations [--manifest <path in i8446-controls/>]
#            [--only <id>[:<arm>][,...]] [--w1] [--tag <name>]
# A development Job at the control commit of the parameters, through the runner: lib.sh and
# dev-command.sh as one command. --mode controls runs each selected arm of the manifest (default
# manifest.tsv) once; --mode mutations runs each selected row of W4's table (default
# data/mutations.tsv) once; --w1 also runs W1's table at -race -count=20. --tag names the output
# directory r4-dev-<tag> (default the mode), so two Jobs of one mode can run at once.
set -u
. "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/common.sh"
mode='' manifest='' only='' w1=0 tag=''
rest=()
while [ "$#" -gt 0 ]; do
	case $1 in
	--mode | --manifest | --only | --tag)
		[ "$#" -ge 2 ] || refuse "$1 needs a value"
		case $1 in
		--mode) mode=$2 ;;
		--manifest) manifest=$2 ;;
		--only) only=$2 ;;
		--tag) tag=$2 ;;
		esac
		shift
		;;
	--w1) w1=1 ;;
	*) rest+=("$1") ;;
	esac
	shift
done
options "${rest[@]}"
case $mode in
controls) manifest=${manifest:-manifest.tsv} ;;
mutations) manifest=${manifest:-data/mutations.tsv} ;;
*) refuse "--mode takes controls or mutations" ;;
esac
tag=${tag:-$mode}
[[ $tag =~ ^[a-z0-9-]+$ ]] || refuse "--tag takes lower-case letters, digits and -"
[[ $manifest =~ ^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$ && /$manifest/ != */../* && /$manifest/ != */./* ]] ||
	refuse "--manifest takes a relative path in i8446-controls/"
selection=()
if [ -n "$only" ]; then
	IFS=, read -r -a selection <<<"$only"
	for s in "${selection[@]}"; do
		[[ $s =~ ^[A-Za-z0-9._-]+(:[A-Za-z0-9._-]+)?$ ]] || refuse "--only takes <id> or <id>:<arm>, comma-separated; got '$s'"
	done
fi

gd=$(param control_git_dir "$(git -C "$REPO" rev-parse --absolute-git-dir)") || exit 64
F=$(commit_param final_head) || exit 64
C=$(commit_param control_commit "$gd") || exit 64
read -r -a line <<<"$(git --git-dir="$gd" rev-list --parents -n 1 "$C")"
[ "${#line[@]}" = 2 ] && [ "${line[1]}" = "$F" ] || refuse "control_commit $C has the parents '${line[*]:1}', not final_head $F alone"
outside=$(git --git-dir="$gd" diff-tree -r --name-only "$F" "$C" | grep -v '^i8446-controls/')
[ -z "$outside" ] || refuse "control_commit $C changes files outside i8446-controls/: $outside"
need=("$manifest" gvisor-skips.txt)
[ "$mode" = controls ] && need+=(forced-run.sh inputs.tsv)
for f in "${need[@]}"; do
	git --git-dir="$gd" cat-file -e "$C:i8446-controls/$f" 2>/dev/null || refuse "control_commit $C holds no i8446-controls/$f"
done
table=$(git --git-dir="$gd" show "$C:i8446-controls/$manifest") || refuse "cannot read i8446-controls/$manifest at $C"
if [ "$mode" = mutations ]; then
	IFS= read -r header <<<"$table"
	[ "$header" = $'id\tkind\thead\tfile\tline\tfile_sha256\tmutant_sha256\ttest\tfailure_text\ttest_file\ttest_file_sha256\toutcome\tchange' ] ||
		refuse "i8446-controls/$manifest at $C is not w4mut's thirteen-column table"
fi
for s in "${selection[@]}"; do
	awk -F'\t' -v id="${s%%:*}" -v arm="$([[ $s == *:* ]] && echo "${s#*:}")" \
		'NR > 1 && $1 == id && (arm == "" || $2 == arm) { found = 1 } END { exit !found }' <<<"$table" ||
		refuse "i8446-controls/$manifest at ${C:0:12} has no row $s"
done

text=$(command_text "$jobs_here/dev-command.sh" CONTROL_COMMIT="$C" FINAL_HEAD="$F" MODE="$mode" MANIFEST="$manifest" \
	ONLY="${selection[*]}" W1="$w1") || exit 64
launch "r4-dev-$tag" dev-job "$C" "INFRA-8446 r4 development Job, $mode, at ${F:0:12} (control commit ${C:0:12})" "$text" \
	--one-shot --class build-long-ondemand --mem 12Gi --work-disk 48Gi --deadline 43200
