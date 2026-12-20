# Shared by INFRA-8446 round 4's Job wrappers: the runner, the parameters and the commits they name,
# the command text a Job runs, and the one submission of a Job after a dry run of the same command.
REPO=${R4_REPO:-/legion/workspaces/cybermonklabs/legion/infra-8446}
RUNNER=${R4_RUNNER:-/legion/scratch/tmp/i8446/rt/legion-remote-test-r4-current.sh}
PARAMS=${R4_PARAMS:-/legion/scratch/tmp/i8446/r4jobs/params.txt}
jobs_here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
dry=0
keep=()

refuse() {
	echo "r4jobs: $*" >&2
	exit 64
}

[ -f "$PARAMS" ] || refuse "no parameters file $PARAMS: copy $jobs_here/params.example.txt there and fill it, or name another in R4_PARAMS"
[ -f "$RUNNER" ] || refuse "no runner at $RUNNER"
command -v jq >/dev/null || refuse "jq is not on PATH"

# options <arg>...: the wrapper options every Job takes.
options() {
	while [ "$#" -gt 0 ]; do
		case $1 in
		--dry-run) dry=1 ;;
		--keep-job) keep=(--keep-job) ;;
		*) refuse "unknown option $1; the wrappers take --dry-run and --keep-job" ;;
		esac
		shift
	done
}

# param <key> [<default>]: the one value of <key> in the parameters file. Run it as $(param ...) ||
# exit 64, since a refusal inside $(...) ends only the subshell.
param() {
	local n v
	n=$(awk -v k="$1" '$1 == k { n++ } END { print n + 0 }' "$PARAMS")
	case $n in
	0)
		[ "$#" -ge 2 ] || refuse "$PARAMS names no $1"
		printf '%s\n' "$2"
		;;
	1)
		v=$(awk -v k="$1" '$1 == k { print $2 }' "$PARAMS")
		[ -n "$v" ] || refuse "$1 in $PARAMS has no value"
		[[ $v == \<* ]] && refuse "$1 in $PARAMS is still the template's $v"
		printf '%s\n' "$v"
		;;
	*) refuse "$PARAMS names $1 $n times" ;;
	esac
}

# commit_param <key> [<git dir>]: the key's 40-hex commit, which <git dir> (the repository's, by
# default) must hold, so the checks below read the commit the Job will test.
commit_param() {
	local c gd=${2:-$(git -C "$REPO" rev-parse --absolute-git-dir)}
	c=$(param "$1") || exit 64
	[[ $c =~ ^[0-9a-f]{40}$ ]] || refuse "$1 in $PARAMS is '$c', not a 40-hex commit"
	git --git-dir="$gd" cat-file -e "$c^{commit}" 2>/dev/null || refuse "$gd holds no commit $c ($1): fetch it first"
	printf '%s\n' "$c"
}

# test_names <file>: the file's test names, one a line, each checked to be a Go test's name.
test_names() {
	local n
	[ -f "$1" ] || refuse "no file $1"
	while IFS= read -r n || [ -n "$n" ]; do
		[ -z "$n" ] && continue
		[[ $n =~ ^Test[A-Za-z0-9_]*$ ]] || refuse "$1 holds '$n', not a test name"
		printf '%s\n' "$n"
	done <"$1"
}

# defined <commit> <dir> <test>...: refuses unless each test is a Test function of <dir> at <commit>.
defined() {
	local c=$1 dir=$2 have missing
	shift 2
	have=$(git -C "$REPO" grep -h -o -E '^func Test[A-Za-z0-9_]*\(t \*testing\.T\)' "$c" -- "$dir" |
		sed -E 's/^func ([A-Za-z0-9_]+).*/\1/' | sort -u)
	missing=$(printf '%s\n' "$@" | sed '/^$/d' | sort -u | comm -23 - <(printf '%s\n' "$have"))
	[ -z "$missing" ] || refuse "$dir at ${c:0:12} defines no $(paste -sd ' ' <<<"$missing")"
}

# command_text <payload> <KEY=VALUE>...: lib.sh and the payload as one command, each @KEY@ replaced
# by its value. Run it as $(command_text ...) || exit 64.
command_text() {
	local text kv
	text=$(cat "$jobs_here/lib.sh" "$1") || refuse "cannot read $1"
	shift
	for kv in "$@"; do
		text=${text//"@${kv%%=*}@"/"${kv#*=}"}
	done
	[[ $text =~ @[A-Z0-9_]+@ ]] && refuse "the command text keeps ${BASH_REMATCH[0]}"
	printf '%s\n' "$text"
}

# launch <dir> <name> <ref> <title> <command text> <runner option>...: with --dry-run, the runner's
# dry run on the manager, which writes <name>.dry.job.json; else the one submission, refused while
# <name>.log exists (the Job ran) and unless that dry run's Job holds the same ref and command.
launch() {
	local dir=$OUT/$1 name=$2 ref=$3 title=$4 text=$5 json got_ref got_cmd out
	shift 5
	mkdir -p "$dir" || refuse "cannot make $dir"
	json=$dir/$name.dry.job.json
	if [ "$dry" = 1 ]; then
		out=$dir/$name.dry.log
	else
		out=$dir/$name.log
		[ ! -e "$out" ] || refuse "$out exists, so this Job ran: move its files aside to run it again"
		[ -f "$json" ] || refuse "no dry run of this Job ($json): run it with --dry-run first"
		got_ref=$(jq -r '.metadata.annotations["legion-remote-test/ref"] // ""' "$json") || refuse "cannot read $json"
		got_cmd=$(jq -r '.spec.template.spec.containers[] | select(.name == "test") | .env[] | select(.name == "RT_CMD") | .value | gsub("\\$\\$"; "$")' "$json") ||
			refuse "cannot read $json"
		[ "$got_ref" = "$ref" ] || refuse "the dry run was at '$got_ref', not $ref: run --dry-run again"
		[ "$got_cmd" = "$text" ] || refuse "the dry run's command is not this one: run --dry-run again"
	fi
	printf '%s\n' "$text" >"${out%.log}.command.sh" || refuse "cannot write ${out%.log}.command.sh"
	printf 'r4jobs: %s --ref %s %s %s --title %q --artifacts /work/art --out %s --sh "$(cat %s)"\n' \
		"$RUNNER" "$ref" "$([ "$dry" = 1 ] && echo --dry-run)" "${keep[*]:-} $*" "$title" "$out" "${out%.log}.command.sh"
	if [ "$dry" = 1 ]; then
		exec bash "$RUNNER" --ref "$ref" --dry-run "$@" --title "$title" --artifacts /work/art --out "$out" --sh "$text"
	fi
	exec bash "$RUNNER" --ref "$ref" "${keep[@]}" "$@" --title "$title" --artifacts /work/art --out "$out" --sh "$text"
}

OUT=$(param out_dir /legion/scratch/tmp/i8446/jobs) || exit 64
