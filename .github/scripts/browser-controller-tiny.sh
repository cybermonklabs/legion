#!/bin/sh
set -e
mode=${1:?begin, run or finish required}
plan=${2:?configured plan required}
report=${3:?report path required}
cleanup() {
    result=$?
    trap - EXIT HUP INT TERM
    if [ "$result" -ne 0 ]; then
        python3 -B .github/scripts/browser_controller_tiny.py stop --plan "$plan" || result=1
    fi
    exit "$result"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
case "$mode" in
    begin)
        [ "$#" -eq 3 ] || exit 2
        python3 -B .github/scripts/browser_controller_tiny.py begin --plan "$plan" --out "$report"
        ;;
    run)
        [ "$#" -eq 3 ] || exit 2
        python3 -B .github/scripts/browser_controller_tiny.py admit-native --plan "$plan" --out "$report"
        trap - EXIT HUP INT TERM
        exec .github/scripts/dispatch-browser-shard-by-name.sh run dispatch-browser chromium-alone 1
        ;;
    finish)
        [ "$#" -eq 4 ] || exit 2
        python3 -B .github/scripts/browser_controller_tiny.py finish --plan "$plan" --out "$report" --native-outcome "$4"
        ;;
    *) exit 2 ;;
esac
