#!/usr/bin/env bash
# again.sh <log> <command...> : runs the command once; a kill by the memory guard is final, run it on the cluster instead
log=$1; shift
"$@" > "$log" 2>&1; code=$?; [ $code = 137 ] && echo "killed by the memory guard: run it with LEGION_REMOTE_TEST"; echo "exit $code"; exit $code
