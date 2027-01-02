set -u; BASE=eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882; R=$PWD; O=$(mktemp -d) && [ -w "$O" ] || { echo "no directory for the output"; exit 9; }
/work/bin/rt-npm-cache bun install --frozen-lockfile > $O/install.log 2>&1 || { tail -20 $O/install.log; exit 8; }
one() { echo "##### client tests: $1, tree $(git write-tree)"; (cd $R/packages/envoy-client && bun test --timeout 60000 src > $O/$1.log 2>&1); echo "client $1 exit $?"; grep -aE '^ *[0-9]+ (pass|fail|skip)$|^Ran ' $O/$1.log
  awk '/^src\/.*:$/||/^[^ ]*__tests__\/.*:$/{f=$0} /^\(fail\)/{print "FILE " f " :: " $0}' $O/$1.log | sort | uniq -c
  n=$(grep -anE '^\(fail\)' $O/$1.log | head -1 | cut -d: -f1); [ -n "$n" ] && sed -n "$((n>70?n-70:1)),$((n+6))p" $O/$1.log | cut -c1-300; }
one join
git checkout -q $BASE -- packages/envoy-client packages/contracts packages/pi-shared packages/envoy && git diff --name-only --diff-filter=D $BASE HEAD -- packages/envoy-client packages/contracts | head; git diff --cached --stat $BASE -- packages/envoy-client packages/contracts packages/pi-shared | tail -8
one group
echo "##### done"
