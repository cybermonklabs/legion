#!/usr/bin/env bash
# PR 2a tester round 3 (INFRA-10310), scratch, not for merge: `legiond ways-back` through its real
# command line against a real PostgreSQL database, at the repository root of the head under test.
set -uo pipefail
work=$(mktemp -d)
echo "e2e: $(date -u +%FT%TZ) head $(git rev-parse HEAD)"
[[ -n ${LEGION_TEST_PG_DSN:-} ]] || { echo "e2e: UNKNOWN: LEGION_TEST_PG_DSN is not set"; exit 2; }
command -v psql >/dev/null || { echo "e2e: UNKNOWN: no psql"; exit 2; }
command -v pg_dump >/dev/null || { echo "e2e: UNKNOWN: no pg_dump"; exit 2; }
(cd packages/daemon && CGO_ENABLED=0 go build -o "$work/legiond" ./cmd/legiond && go build -o "$work/migrate" ./cmd/tester-waysback-migrate) || { echo "e2e: build failed"; exit 2; }
L=$work/legiond
db=waysback_e2e_r3_$$
psql "$LEGION_TEST_PG_DSN" -Xq -v ON_ERROR_STOP=1 -c "create database $db" || exit 2
dsn=$(python3 -I -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$LEGION_TEST_PG_DSN" "$db")
"$work/migrate" "$dsn" || exit 2
printf 'project: LEGION\nport: 13370\npostgres_dsn: %s\nstate_dir: %s\n' "$dsn" "$work/state" >"$work/legion.yaml"
q() { psql "$dsn" -XAtq -v ON_ERROR_STOP=1 -c "$1"; }
fails=0
step() { # name expected-exit command...
  local name=$1 want=$2
  shift 2
  echo "--- step $name: $*"
  "$@" >"$work/out" 2>"$work/err"
  local rc=$? verdict=PASS
  sed 's/^/    out| /' "$work/out" | cut -c1-400
  sed 's/^/    err| /' "$work/err" | cut -c1-400
  [[ $rc == "$want" ]] || { verdict=FAIL; fails=$((fails + 1)); }
  echo "STEP $name exit $rc want $want $verdict"
}
expect() { # name command-that-succeeds
  local name=$1
  shift
  if "$@"; then echo "CHECK $name PASS"; else echo "CHECK $name FAIL"; fails=$((fails + 1)); fi
}
has() { grep -q -- "$1" "$work/out"; }
# The schema (pg_dump without its comments and its random \restrict key lines), the versions, the
# queued rows and the leader rows.
snapshot() {
  {
    pg_dump --schema-only --no-owner "$dsn" | grep -v -e '^--' -e '^\\'
    q "select string_agg(version::text, ',' order by version) from schema_version"
    q "select string_agg(kind || ':' || issue, ',' order by id) from outbox"
    q "select coalesce(string_agg(project || ':' || epoch || ':' || coalesce(boot::text, '-'), ',' order by project), '') from leader"
  } | md5sum | cut -c1-12
}
has_column() { q "select count(*) from pg_attribute where attrelid = 'claims'::regclass and attname = 'boot_relaunch_owed' and not attisdropped"; }
end_sessions() { # application_name
  q "select count(pg_terminate_backend(pid)) from pg_stat_activity where application_name = '$1'" >/dev/null
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    [[ $(q "select count(*) from pg_stat_activity where application_name = '$1'") == 0 ]] && return
    sleep 1
  done
}
hold() { # application_name lock-key-expression
  PGAPPNAME=$1 psql "$dsn" -XAtq -c "select pg_advisory_lock($2); select pg_sleep(300)" >/dev/null 2>&1 &
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    [[ $(q "select count(*) from pg_locks l join pg_stat_activity a using (pid) where l.locktype = 'advisory' and l.granted and a.application_name = '$1'") -ge 1 ]] && return
    sleep 1
  done
  echo "e2e: the holder $1 holds no lock after 10 s"
}

q "insert into leader (project, epoch) values ('LEGION', 7) on conflict do nothing" 2>/dev/null || echo "e2e: no leader row inserted (schema differs); the fence check reads what is there"
q "insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('kind_of_a_newer_release', 'LEGION-1', '{}', 0, now() + interval '1 hour', '')"
q "insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('notice', 'LEGION-2', '{}', 0, now() + interval '1 hour', '')"
before=$(snapshot)
echo "e2e: snapshot at head $before; schema_version rows $(q 'select count(*) from schema_version'); column $(has_column); leader $(q "select string_agg(project || ':' || epoch, ',') from leader")"
expect control-snapshot-is-stable test "$(snapshot)" = "$before"
q "alter table outbox add column tester_probe int" && expect control-snapshot-sees-a-change test "$(snapshot)" != "$before" && q "alter table outbox drop column tester_probe"
expect control-snapshot-back test "$(snapshot)" = "$before"

step usage-no-target 2 "$L" ways-back
step usage-both-targets 2 "$L" ways-back --target-manifest /dev/null --repository . --target HEAD
step usage-target-without-repository 2 "$L" ways-back --target HEAD
step manifest-v30470 0 "$L" ways-back manifest --repository . --target af2e0f8545044c2cd0e6648b43bbc5961682c943
cp "$work/out" "$work/m30470.json"
expect manifest-v30470-matches-testdata python3 -I -c 'import json,sys; a=json.load(open(sys.argv[1])); b=json.load(open(sys.argv[2])); sys.exit(0 if a==b else 1)' "$work/m30470.json" packages/daemon/internal/store/testdata/ways-back/legion-v30.47.0.json
printf 'project: LEGION\nport: 13370\npostgres_dsn: postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=3\nstate_dir: %s\n' "$work/state" >"$work/bad.yaml"
step bad-dsn 1 "$L" ways-back --target-manifest "$work/m30470.json" --config "$work/bad.yaml"
step v30470-plan 3 "$L" ways-back --target-manifest "$work/m30470.json" --config "$work/legion.yaml" --plan
expect v30470-plan-names-step-pull-request has '20261221215139_step_pull_request: refused: its way back holds <PROJECT>'
expect v30470-plan-selects-102 has '102 migrations to take back'
expect v30470-plan-lists-20261230195906-first awk '/migrations to take back/ { getline; exit !($0 ~ /20261230195906_claims_boot_relaunch_owed: way back/) }' "$work/out"
step v30470-run 3 "$L" ways-back --target-manifest "$work/m30470.json" --config "$work/legion.yaml"
expect v30470-run-names-step-pull-request has '20261221215139_step_pull_request'
expect v30470-run-changed-nothing test "$(snapshot)" = "$before"

# The parent of af949e40ca62, which added 20261230195906_claims_boot_relaunch_owed: it holds every
# other migration of this head and every feature commit.
target=3ad62466ffc931e38909611347617e5929b822fa
step relaunch-manifest 0 "$L" ways-back manifest --repository . --target "$target"
cp "$work/out" "$work/mtarget.json"
expect relaunch-manifest-lacks-only-20261230195906 python3 -I -c '
import json, os, sys
m = json.load(open(sys.argv[1]))
head = {int(f.split("_")[0]) for f in os.listdir("packages/daemon/internal/store/migrations") if f.endswith(".up.sql")}
missing = sorted(head - set(m["migrations"]))
applies = [p["file"] for p in m["procedures"] if p["applies"]]
print("    missing", missing, "applies", applies)
sys.exit(0 if missing == [20261230195906] and not applies else 1)' "$work/mtarget.json"
# A queued row of a kind that no rule of waysback.OutboxRules covers: refused by name, before any write.
step relaunch-plan-unruled-kind 3 "$L" ways-back --repository . --target "$target" --config "$work/legion.yaml" --plan
expect relaunch-plan-names-unruled-kind has 'kind kind_of_a_newer_release, which the target does not decode and waysback.OutboxRules has no rule for'
step relaunch-run-unruled-kind 3 "$L" ways-back --target-manifest "$work/mtarget.json" --config "$work/legion.yaml"
expect relaunch-run-names-unruled-kind has 'kind kind_of_a_newer_release, which the target does not decode and waysback.OutboxRules has no rule for'
expect unruled-kind-run-changed-nothing test "$(snapshot)" = "$before"
q "delete from outbox where kind = 'kind_of_a_newer_release'"
before=$(snapshot)
echo "e2e: snapshot without the unruled row $before"
step relaunch-plan 0 "$L" ways-back --repository . --target "$target" --config "$work/legion.yaml" --plan
expect relaunch-plan-selects-it-alone has '1 migrations to take back'
expect relaunch-plan-way-back has '20261230195906_claims_boot_relaunch_owed: way back'
expect relaunch-plan-changed-nothing test "$(snapshot)" = "$before"

# A daemon of another project of the database, named as a daemon's hold names its session.
hold 'legion OTHER boot - pid 4242 host e2e' "hashtextextended('legion.daemon:OTHER', 0)"
step relaunch-plan-other-daemon 3 "$L" ways-back --target-manifest "$work/mtarget.json" --config "$work/legion.yaml" --plan
expect plan-refusal-names-other has 'legion OTHER boot'
step relaunch-run-other-daemon 3 "$L" ways-back --target-manifest "$work/mtarget.json" --config "$work/legion.yaml"
expect run-refusal-names-other has 'legion OTHER boot'
expect other-daemon-run-changed-nothing test "$(snapshot)" = "$before"
end_sessions 'legion OTHER boot - pid 4242 host e2e'
# A psql session that holds LEGION's leader gate (the gate a writing daemon holds shared).
PGAPPNAME=e2e-gate-holder psql "$dsn" -XAtq -c "begin; select pg_advisory_xact_lock_shared(1208002, hashtext('LEGION')); select pg_sleep(300); commit" >/dev/null 2>&1 &
sleep 3
step relaunch-run-gate-holder 3 "$L" ways-back --target-manifest "$work/mtarget.json" --config "$work/legion.yaml"
expect gate-refusal-names-holder has 'e2e-gate-holder'
expect gate-holder-run-changed-nothing test "$(snapshot)" = "$before"
end_sessions e2e-gate-holder
expect holders-gone test "$(q "select count(*) from pg_stat_activity where application_name in ('e2e-gate-holder', 'legion OTHER boot - pid 4242 host e2e')")" = 0
expect column-still-there test "$(has_column)" = 1

step relaunch-run 0 "$L" ways-back --target-manifest "$work/mtarget.json" --config "$work/legion.yaml"
expect relaunch-run-ran-it has 'ran the way back of 20261230195906_claims_boot_relaunch_owed'
expect relaunch-run-committed has 'committed'
expect column-dropped test "$(has_column)" = 0
expect version-row-gone test "$(q 'select count(*) from schema_version where version = 20261230195906')" = 0
expect leader-epoch-moved test "$(q "select epoch from leader where project = 'LEGION'")" = 8
expect known-kind-row-kept test "$(q "select count(*) from outbox where kind = 'notice'")" = 1
echo "    leader after: $(q "select string_agg(project || ':' || epoch || ':' || coalesce(boot::text, '-'), ',') from leader")"
step relaunch-run-again 0 "$L" ways-back --target-manifest "$work/mtarget.json" --config "$work/legion.yaml"
expect second-run-nothing-to-do has 'nothing to do'
echo "--- roll forward (as a boot of this release migrates)"
"$work/migrate" "$dsn"
expect roll-forward-restores-column test "$(has_column)" = 1
expect roll-forward-restores-version test "$(q 'select count(*) from schema_version where version = 20261230195906')" = 1
psql "$LEGION_TEST_PG_DSN" -Xq -c "drop database if exists $db with (force)"
echo "e2e: done $(date -u +%FT%TZ) failures $fails"
exit $((fails > 0))
