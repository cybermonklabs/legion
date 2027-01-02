#!/bin/bash
# usage: t2.sh <packages> [run regexp] [parallel]  prints a test command that lists each package's result and the failures alone
printf '%s' "go -C packages/envoy test -tags testhooks -timeout 850s ${3:+-parallel $3 }$1 ${2:+-run '$2' }> /tmp/t.out 2>&1; grep -E '^(ok|FAIL|panic)|^\\s*--- FAIL|_test\\.go:[0-9]+: |^[a-z].*\\.go:[0-9]+:[0-9]+:' /tmp/t.out | grep -vE 'no test files|storetest|INFO|testwait:.*ok' | cut -c1-600 | tail -n 150"
