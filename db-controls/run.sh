#!/usr/bin/env bash
here=$(cd "$(dirname "$0")" && pwd); root=$(cd "$here/.." && pwd); cd "$root/packages/envoy" || exit 1
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
all='^(Test.*Login.*|TestAStart.*|TestTheAuthServiceStarts.*|TestACopyWithoutItsHub.*|TestEveryUse.*)$'
run() { go test -count=1 -timeout 12m -v -run "$2" ./cmd/cipherd >"/tmp/$1.log" 2>&1; echo "CONTROL $1: go test exit $?"
  grep -E '^ *--- (PASS|FAIL)|_test.go:[0-9]+:|^(FAIL|ok|panic)|cannot use|undefined' "/tmp/$1.log" | cut -c1-600; }
run none "$all"
while read -r name test; do
  echo "=== CONTROL $name -> $test"
  patch -d "$root" -p1 --no-backup-if-mismatch <"$here/$name.patch" || { echo "CONTROL $name: DOES NOT APPLY"; continue; }
  run "$name" "^$test\$"
  patch -d "$root" -p1 -R --no-backup-if-mismatch <"$here/$name.patch" >/dev/null || { echo "CONTROL $name: NOT TAKEN BACK"; exit 1; }
done <<'L'
stop-written-to-the-old-address TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames
stop-read-at-the-old-address TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames
paths-at-the-old-address TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames
clean-up-at-the-old-address TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames
count-at-the-old-address TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames
start-ends-without-the-database TestTheAuthServiceStartsWhileTheLoginsDatabaseIsAway
tables-made-without-asking TestAStartKeepsTheRowsOfAStopFromBeforeTheLoginsOwnList
start-waits-for-the-hub TestACopyWithoutItsHubTakesTheOperatorsRequests
released-after-a-stop-not-ended TestACopyWithoutItsHubTakesTheOperatorsRequests
L
