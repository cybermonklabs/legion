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
# install -tpi sets the target pi and runs no init.
# In a checkout of a repository that codegraph-base lists (INFRA-6812), no full build runs: the build lock runs
# codegraph-base's intercept in place of the CLI for init, index and install with its init flag, and intercept starts
# the index from the base of the default branch and then runs stock sync. A read (query, search, callers, callees,
# impact, node, explore, files, affected, context) in a listed checkout that has no index first runs intercept's init
# under the build lock, then the read. Every other command, and every command in a checkout it does not list, runs as
# before; so does every command on an image without codegraph-base.
# codegraph_build_lock_test.py runs this very file with a stub CLI and a stub codegraph-base beside it.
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
# flags ARG reads ARG as commander reads it for install: it sets init for the init flag, and value when the next
# argument is the value of an option.
flags() {
	case $1 in
	--init) init=1 ;;
	--target | --location | --print-config) value=1 ;;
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
value=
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
	if [ -n "$value" ]; then
		value=
		continue
	fi
	case $arg in
	--) break ;;
	esac
	flags "$arg"
done
case $subcommand in
init | index) action=$subcommand ;;
install) action=${init:+init} ;;
*) action= ;;
esac
base=$libexec/codegraph-base/codegraph-base
# listed DIR: whether codegraph-base lists the checkout at DIR. It reads no bucket, and any failure reads as unlisted.
listed() {
	[ -x "$base" ] && [ -x "$libexec/codegraph-base/intercept" ] && "$base" classify "$1" > /dev/null 2>&1
}
if [ -n "$action" ]; then
	if ! command -v python3 > /dev/null; then
		printf '%s\n' "codegraph: did not $action: there is no python3 to take the pod's build lock" >&2
		exit 75
	fi
	# The checkout, as codegraph-build-lock.py reads it: for install the working directory, else the first argument
	# after the command that is not an option, else the working directory.
	root=$PWD
	if [ "$subcommand" != install ]; then
		at=
		ended=
		for arg do
			if [ -z "$at" ]; then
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
				at=1
				continue
			fi
			case $arg in
			-*) ;;
			*)
				root=$arg
				break
				;;
			esac
		done
	fi
	cli=$libexec/codegraph
	if listed "$root"; then
		cli=$libexec/codegraph-base/intercept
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
	if top=$(git -C "$dir" rev-parse --show-toplevel 2> /dev/null) && [ -n "$top" ]; then
		name=${CODEGRAPH_DIR:-.codegraph}
		case $name in
		. | *..* | */* | *\\*) name=.codegraph ;;
		esac
		if [ ! -e "$top/$name/codegraph.db" ] && command -v python3 > /dev/null && listed "$top"; then
			python3 -I "$libexec/codegraph-build-lock.py" "$libexec/codegraph-base/intercept" init --yes "$top"
		fi
	fi
	;;
esac
exec "$libexec/codegraph" "$@"
