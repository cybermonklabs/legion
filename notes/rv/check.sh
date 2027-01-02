#!/usr/bin/env bash
# Runs at the root of a checkout of the revert: the check of edited migrations with the deletion as its base, and the rehearsal.
set -uo pipefail
S=packages/envoy/internal/dispatch/store; T=$S/testdata/taken_back; B=$(mktemp -d)
dirs="$S/migrations packages/envoy/internal/cipher/store/migrations packages/envoy/internal/dispatch/telemetry/schema packages/envoy/internal/cipher/logindb/migrations"
printf 'base\n' > "$B/state"; printf '*.up.sql\n' > "$B/names"; : > "$B/paths"
for d in $dirs packages/envoy/internal/broker/store/migrations; do printf '%s/\n' "$d" >> "$B/paths"; done
for d in $dirs; do mkdir -p "$B/files/$d"; cp "$d"/* "$B/files/$d/"; done
cp "$T"/*.up.sql "$B/files/$S/migrations/"
(cd "$B/files" && find . -name '*.up.sql' -printf '%P\0') > "$B/named"
go build -C packages/envoy -o "$B/edited" ./internal/pgmigrate/cmd/edited-migrations || exit 1
echo "== edited-migrations, the revert against the deletion"
"$B/edited" --base-state "$B/state"; a=$?
echo "== control: the same without the four files"
mkdir "$B/away"; for f in "$T"/*.up.sql; do mv "$S/migrations/${f##*/}" "$B/away/"; done
"$B/edited" --base-state "$B/state"; b=$?
mv "$B"/away/* "$S/migrations/"
echo "edited-migrations: revert exit $a, control exit $b"
(cd packages/envoy && go test -tags testhooks ./internal/dispatch/store -run '^TestTheEmptiedDropsRunWhereTheirFirstTextsRanAndWhereTheyDidNot$' -v -count=1); c=$?
git status --short
echo "rehearsal exit $c"
[ $a = 0 ] && [ $b = 1 ] && [ $c = 0 ]
