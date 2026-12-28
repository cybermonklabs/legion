#!/usr/bin/env bash
# run.sh: applies each control to the tree, runs the one test that must see it, and takes it back.
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
envoy=$root/packages/envoy
mut=testdata/mutants
status=0
while read -r name file test; do
	[ -n "$name" ] || continue
	case $file in own) file=$here/$name.patch ;; *) file=$envoy/$file/$mut/$name.patch ;; esac
	echo "=== CONTROL $name -> $test"
	if ! patch -d "$root" -p1 --no-backup-if-mismatch <"$file"; then
		echo "CONTROL $name: DOES NOT APPLY"
		status=1
		continue
	fi
	(cd "$envoy" && go test -count=1 -timeout 4m -v -run "$test" ./cmd/cipherd) >"/tmp/$name.log" 2>&1
	echo "CONTROL $name: go test exit $?"
	grep -E '^ *--- (PASS|FAIL)|session_paths[a-z_]*_test.go:[0-9]+:|^(FAIL|ok|panic)|cannot|undefined' "/tmp/$name.log" | grep -v ': > ' | cut -c1-900
	patch -d "$root" -p1 -R --no-backup-if-mismatch <"$file" >/dev/null || { echo "CONTROL $name: NOT TAKEN BACK"; exit 1; }
done <<'E'
nats-session-path-login-during-a-restore internal/cipher/sessionpath ^TestAfterARestoreNoSessionIsInBeforeTheOperatorSetItsPath$
operator-without-its-writes own ^TestAfterARestoreNoSessionIsInBeforeTheOperatorSetItsPath$
nats-session-path-end-fixed-after-the-read internal/cipher/natscallout ^TestAHeldSignInsLoginEndsInTime$
nats-session-path-login-by-the-auth-services-clock internal/cipher/natscallout ^TestAHeldSignInsLoginEndsInTime$
nats-session-path-client-wait-for-half-life natscred ^TestAProgramIsBackOnItsPathByItselfAfterThePathsCouldNotBeRead$
silent-token-says-try-again own ^TestAProgramIsBackOnItsPathByItselfAfterThePathsCouldNotBeRead$
nats-session-path-unread-as-legacy internal/cipher/natscallout ^TestAProgramIsBackOnItsPathByItselfAfterThePathsCouldNotBeRead$
nats-session-path-token-of-an-unread-path-as-legacy internal/cipher/oauth ^TestAProgramIsBackOnItsPathByItselfAfterThePathsCouldNotBeRead$
nats-session-path-listener-not-wired own ^TestTheListenerIsAnsweredThePathThatIsStoredNow$
nats-session-path-listener-answered-the-told-path internal/cipher/oauth ^TestTheListenerIsAnsweredThePathThatIsStoredNow$
one-label-key-everywhere own ^TestTwoDatabasesLabelOnePersonAndOneServiceApart$
a-move-keeps-the-label own ^TestAMoveEndsTheOldLoginInTimeAndLabelsThePathAnew$
E
exit $status
