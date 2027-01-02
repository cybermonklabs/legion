#!/bin/sh
# codegraph on PATH in the worker image, at /opt/codegraph/bin/codegraph, and in every image that is built FROM it or
# copies its /opt/codegraph. CodeGraph's own launcher sits beside codegraph-build-lock.py in ../libexec, where
# packages/daemon/docker/worker.Dockerfile moves it. A full build runs only under the pod's build lock, which
# @bopstack/pi-codegraph and the warm-up take too, so one full build runs in the pod at a time, also when an agent
# runs codegraph in a shell. codegraph-build-lock.py takes that lock, or finds it held on a descriptor this process
# inherited, and runs the CLI as its child for as long as it holds the lock. Every other command runs at once, and so
# does a command with -h or --help before any --, which prints CodeGraph's help and builds nothing. The command is read
# as CodeGraph 1.6.4 reads it: it drops --color and --no-color from its whole command line, and its parser reads one --
# as the end of the options, so neither lets a build skip the lock; --color=... before any -- is taken as a color flag
# too, which CodeGraph refuses. The full builds are init, index, and install with its init flag (-i, alone or among
# other one-letter flags, or --init), which runs init on the working directory. CodeGraph's parser, commander, takes
# the argument after an option of install that needs a value as that value, whatever it is: after --target,
# --location, --print-config, and a group of one-letter flags that ends in -t or -l. So install -t -h -i and
# install -t -- -i run init, and neither -h nor -- counts there. In a group, -t or -l takes the rest of the group:
# install -tpi sets the target pi and runs no init. install's action returns for --print-config with a value other
# than "" (the last one given), and for --refresh, before it reads its init flag, so with either install runs no init.
# On an image with codegraph-base (INFRA-6812), the build lock runs codegraph-base's intercept in place of the CLI for
# init, index and install with its init flag. Under the lock, intercept decides whether codegraph-base lists the
# checkout, reading the lists again from the buckets when the local ones do not name it. In a listed checkout no full
# build runs: intercept starts the index from the base of the default branch and then runs stock sync. In any other
# checkout it execs the CLI with the command as given. A read (query, search, callers, callees, impact, node, explore,
# files, affected, context) or a sync in a checkout without an index asks codegraph-base's classify --refresh, the same
# decision, and in a listed checkout first runs intercept's init under the build lock, then the read. An index is what
# intercept takes for one, a database with CodeGraph's schema (codegraph-base index-ready): a database that an
# interrupted init left is none. sync runs after it only once intercept gave the checkout an index (or found it
# unlisted under the lock); else the command ends with intercept's status, base-missing (3) among them, since stock sync
# would only say that nothing is initialized. Every other command runs as before; so does every command on an image
# without codegraph-base.
# codegraph_build_lock_test.py runs this very file with a stub CLI and a stub or the real codegraph-base beside it.
# When the image includes the cgcow preload, Node loads the shared-page SQLite layer on every command.
self=$0
while [ -L "$self" ]; do
	target=$(readlink -- "$self")
	case $target in
	/*) self=$target ;;
	*) self=$(dirname -- "$self")/$target ;;
	esac
done
libexec=$(cd -- "$(dirname -- "$self")/../libexec" && pwd) || exit 127
# Load cgcow before any caller-supplied preload that could open the index.
if [ -f "$libexec/cgcow/preload.cjs" ]; then export NODE_OPTIONS="--require=\"$libexec/cgcow/preload.cjs\"${NODE_OPTIONS:+ $NODE_OPTIONS}"; fi
# flags ARG reads ARG as commander reads it for install: it sets init for the init flag, refresh for --refresh,
# printconfig for --print-config=VALUE, and value when the next argument is the value of an option (print-config when
# it is --print-config's).
flags() {
	case $1 in
	--init) init=1 ;;
	--refresh) refresh=1 ;;
	--print-config) value=print-config ;;
	--print-config=*) printconfig=${1#--print-config=} ;;
	--target | --location) value=1 ;;
	--*) ;;
	-?*)
		group=${1#-}
		while [ -n "$group" ]; do
			rest=${group#?}
			case ${group%"$rest"} in
			i) init=1 ;;
			t | l)
				[ -n "$rest" ] || value=1
				return
				;;
			esac
			group=$rest
		done
		;;
	esac
}
value=
for arg do
	case $arg in
	--color | --no-color) continue ;;
	esac
	if [ -n "$value" ]; then
		value=
		continue
	fi
	case $arg in
	--) break ;;
	-h | --help) exec "$libexec/codegraph" "$@" ;;
	esac
	flags "$arg"
done
subcommand=
ended=
init=
refresh=
printconfig=
value=
# operand: the command's first operand as commander gives it (sync's path), found when there is one: the first
# argument that is not an option (- and a negative number are operands), or the argument after the options' --,
# whatever it is.
operand=
found=
operands=
for arg do
	if [ -z "$subcommand" ]; then
		case $arg in
		--color | --no-color) continue ;;
		--color=*)
			[ -n "$ended" ] || continue
			;;
		--)
			if [ -z "$ended" ]; then
				ended=1
				continue
			fi
			;;
		esac
		subcommand=$arg
		continue
	fi
	case $arg in
	--color | --no-color) continue ;;
	esac
	if [ -n "$operands" ]; then
		operand=$arg
		found=1
		break
	fi
	if [ -n "$value" ]; then
		[ "$value" != print-config ] || printconfig=$arg
		value=
		continue
	fi
	case $arg in
	--)
		[ -z "$found" ] || break
		operands=1
		continue
		;;
	- | -[0-9]* | -.[0-9]* | [!-]* | '')
		if [ -z "$found" ]; then
			operand=$arg
			found=1
		fi
		;;
	esac
	flags "$arg"
done
case $subcommand in
init | index) action=$subcommand ;;
install)
	action=${init:+init}
	[ -z "$refresh$printconfig" ] || action=
	;;
*) action= ;;
esac
base=$libexec/codegraph-base/codegraph-base
intercept=$libexec/codegraph-base/intercept
# listed DIR: whether codegraph-base lists the checkout at DIR, after it reads the buckets' list when the local lists do
# not name it. Any failure reads as unlisted.
listed() {
	[ -x "$base" ] && [ -x "$intercept" ] && "$base" classify --refresh "$1" > /dev/null 2>&1
}
# reader DIR: keeps the pod store's base of a shared-page index at DIR that names its base by the store's path, after
# the checkout moved (INFRA-6812). Its base-reader file holds the path of DIR when codegraph-base wrote the reader
# record that keeps the base; reading it is a shell builtin, and codegraph-base rewrites the record only when the
# path differs. Its failure does not stop the read.
reader() {
	[ -f "$1/base-reader" ] && [ -x "$base" ] || return 0
	recorded=
	IFS= read -r recorded < "$1/base-reader" || :
	[ "$recorded" = "$1" ] || "$base" reader "$1" > /dev/null 2>&1 || :
}
# prepare DIR: before a command that reads the index of the checkout at DIR, when its top level has no index and
# codegraph-base lists it, runs intercept's init of the top level under the build lock, with
# indexed DB: whether DB is an index as intercept reads one, a database with CodeGraph's schema (codegraph-base
# index-ready). A file that an interrupted init left is none. Without codegraph-base it is false, and so is listed.
indexed() {
	[ -e "$1" ] && [ -x "$base" ] && "$base" index-ready "$1" > /dev/null 2>&1
}
# prepare DIR: before a command that reads the index of the checkout at DIR, when its top level has no index (indexed)
# and codegraph-base lists it, runs intercept's init of the top level under the build lock, with
# CODEGRAPH_BASE_INTERCEPT_READ: intercept decides again under the lock, and in a checkout that it then finds unlisted
# runs nothing (10), since a read never builds. Returns intercept's status, or 0 when it did not run. With an index, it
# runs reader on it.
prepare() {
	if ! top=$(git -C "$1" rev-parse --show-toplevel 2> /dev/null) || [ -z "$top" ]; then
		return 0
	fi
	name=${CODEGRAPH_DIR:-.codegraph}
	case $name in
	. | *..* | */* | *\\*) name=.codegraph ;;
	esac
	[ ! -e "$top/$name/codegraph.db" ] || reader "$top/$name"
	if indexed "$top/$name/codegraph.db" || ! command -v python3 > /dev/null || ! listed "$top"; then
		return 0
	fi
	CODEGRAPH_BASE_INTERCEPT_READ=1 python3 -I "$libexec/codegraph-build-lock.py" "$intercept" init --yes "$top"
}
# The pod store's gc loop (R29): codegraph-base starts it, in a session of its own, when the store exists and no loop
# runs. It runs beside the command, which does not wait for it.
if [ -x "$base" ]; then
	"$base" gc-loop --ensure < /dev/null > /dev/null 2>&1 &
fi
if [ -n "$action" ]; then
	if ! command -v python3 > /dev/null; then
		printf '%s\n' "codegraph: did not $action: there is no python3 to take the pod's build lock" >&2
		exit 75
	fi
	cli=$libexec/codegraph
	if [ -x "$base" ] && [ -x "$intercept" ]; then
		cli=$intercept
	fi
	exec python3 -I "$libexec/codegraph-build-lock.py" "$cli" "$@"
fi
case $subcommand in
query | search | callers | callees | impact | node | explore | files | affected | context)
	# The directory the read works in: its -p or --path value, else the working directory.
	dir=$PWD
	value=
	for arg do
		if [ -n "$value" ]; then
			dir=$arg
			value=
			continue
		fi
		case $arg in
		--) break ;;
		-p | --path) value=1 ;;
		--path=*) dir=${arg#--path=} ;;
		-p?*) dir=${arg#-p} ;;
		esac
	done
	prepare "$dir"
	;;
sync)
	# sync works on its path operand, else the working directory. Its index comes first, as a read's does; the user
	# gets intercept's result, and sync runs only on an index (or in a checkout that intercept found unlisted).
	dir=$PWD
	[ -z "$found" ] || dir=${operand:-$PWD}
	status=0
	prepare "$dir" || status=$?
	case $status in
	0 | 10) ;;
	*) exit "$status" ;;
	esac
	;;
esac
exec "$libexec/codegraph" "$@"
