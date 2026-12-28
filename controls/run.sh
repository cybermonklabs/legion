#!/usr/bin/env bash
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
envoy=$root/packages/envoy
all='^(TestTheMoveToolMovesASessionThereAndBackWithItsOwnToken|TestASessionThatReplacesAMovedOneStartsOnItsPathForTheSamePersonAlone|TestDispatchTakesTheTokenOfAProgramThatNamesNoPath|TestTheListenerLearnsThatAnActorIsNotMovedYet|TestTheListenerIsAnsweredThePathThatIsStoredNow|TestAMoveEndsTheOldLoginInTimeAndLabelsThePathAnew|TestTwoDatabasesLabelOnePersonAndOneServiceApart|TestAHeldSignInsLoginEndsInTime|TestAfterARestoreNoSessionIsInBeforeTheOperatorSetItsPath|TestAProgramIsBackOnItsPathByItselfAfterThePathsCouldNotBeRead|TestAMovedSessionsProgramComesBackOnItsNewPathByItself|TestTwoAuthProcessesKeepOnePathForASessionWhateverTheirSettingsSay)$'
while read -r group name file package test; do
	[ "$group" = "$1" ] || continue
	[ "$test" = all ] && test=$all
	case $file in own) file=$here/$name.patch ;; *) file=$envoy/$file/testdata/mutants/$name.patch ;; esac
	echo "=== CONTROL $name -> ${test:0:90}"
	if ! patch -d "$root" -p1 --no-backup-if-mismatch <"$file"; then echo "CONTROL $name: DOES NOT APPLY"; continue; fi
	(cd "$envoy" && go test -count=1 -timeout 5m -v -run "$test" "$package") >"/tmp/$name.log" 2>&1
	echo "CONTROL $name: go test exit $?"
	grep -E '^ *--- (PASS|FAIL)|(session_paths[a-z_]*|login_end)_test.go:[0-9]+:|Error Trace|Messages:|^(FAIL|ok|panic)|cannot|undefined' "/tmp/$name.log" | grep -v ': > ' | cut -c1-700
	patch -d "$root" -p1 -R --no-backup-if-mismatch <"$file" >/dev/null || { echo "CONTROL $name: NOT TAKEN BACK"; exit 1; }
done <<'L'
j stored-without-rules own ./cmd/cipherd all
j dispatch-asks-for-a-path own ./cmd/cipherd all
a movers-left-out own ./cmd/cipherd all
a offers-left-out own ./cmd/cipherd all
a replaces-not-read own ./cmd/cipherd all
a nats-session-path-successor-of-anybody internal/cipher/sessionpath ./cmd/cipherd all
a no-path-is-no-live-token own ./cmd/cipherd all
b drop-at-the-70th-refusal own ./cmd/cipherd ^TestAMovedSessionsProgramComesBackOnItsNewPathByItself$
b nats-login-by-the-auth-services-clock internal/cipher/natscallout ./internal/cipher/natscallout ^TestTheServerEndsALoginOnTheOldPathInTime$
b nats-session-path-end-fixed-after-the-read internal/cipher/natscallout ./cmd/cipherd ^TestAHeldSignInsLoginEndsInTime$
b nats-login-by-the-auth-services-clock internal/cipher/natscallout ./cmd/cipherd ^TestAHeldSignInsLoginEndsInTime$
b login-outlasts-the-path own ./cmd/cipherd ^TestAMoveEndsTheOldLoginInTimeAndLabelsThePathAnew$
b other-path-not-refused own ./cmd/cipherd ^TestAfterARestoreNoSessionIsInBeforeTheOperatorSetItsPath$
b a-stored-change-always-stands own ./cmd/cipherd ^TestAfterARestoreNoSessionIsInBeforeTheOperatorSetItsPath$
b slow-held own ./cmd/cipherd ^TestAHeldSignInsLoginEndsInTime$
b slow-move own ./cmd/cipherd ^TestAMoveEndsTheOldLoginInTimeAndLabelsThePathAnew$
L
