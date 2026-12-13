#!/usr/bin/env bash
# Tester's throwaway drive, never committed: an earlier build's `backfill-files --restore` write
# (files/backfill.go on main and at the base: `update artifact_versions set content = $2 where id = $1
# and content is null`) sent against a version this build deleted, on a stack migrated to the head.
# Runs inside e2e/acceptance/with-harness.sh, with DATABASE_URL the stack's database.
set -uo pipefail
base="http://127.0.0.1:$DISPATCH_E2E_PORT"
w="$(mktemp -d "$TMPDIR/late-restore.XXXXXX")"
trap 'rm -rf -- "$w"' EXIT
curl -sS -o /dev/null -c "$w/jar" "$base/auth/_dev/signin?login=alice"
printf 'Authorization: Bearer e2e-token\n' >"$w/auth"
actor='{"kind":"session","id":"ses-other"}'
q() { psql "$DATABASE_URL" -X -A -t -v ON_ERROR_STOP=0 -c "$1" 2>&1; }
agent() { # METHOD PATH [JSON]
  local -a data=()
  [[ $# -lt 3 ]] || data=(-H 'Content-Type: application/json' --data-binary "$3")
  curl -sS -X "$1" -o "$w/body" -w '%{http_code}' -H "@$w/auth" "${data[@]}" "$base$2"
}
upload() { # KEY NAME TEXT -> prints "id version"
  printf '%%PDF-1.4\n%% %s\n' "$3" >"$w/f.pdf"
  curl -sS -X POST -o "$w/body" -b "$w/jar" -H "Origin: $base" -F "name=$2" \
    -F "file=@$w/f.pdf;type=application/pdf;filename=$2" "$base/api/v1/issues/$1/artifacts" >/dev/null
  jq -r '"\(.artifact.id) \(.version.number)"' "$w/body"
}
project="LR$(printf '%04X' $((RANDOM % 65536)))"
echo "project create: $(agent POST /api/v1/projects "$(jq -cn --arg k "$project" --argjson a "$actor" '{key: $k, name: "Late restore", default_assignee: "alice", actor: $a}')")"
echo "issue create: $(agent POST /api/v1/issues "$(jq -cn --arg p "$project" --argjson a "$actor" '{project: $p, title: "Late restore", spec: "S.\n", force: true, actor: $a}')")"
key="$(jq -r .key "$w/body")"
read -r id _ < <(upload "$key" report.pdf "The first draft.")
upload "$key" report.pdf "The second draft." >/dev/null
v1="$(q "select id from artifact_versions where artifact_id = '$id' and number = 1")"
v2="$(q "select id from artifact_versions where artifact_id = '$id' and number = 2")"
bytes="$(printf '%%PDF-1.4\n%% The first draft.\n' | od -An -tx1 | tr -d ' \n')"
state() {
  q "select v.number, 'content null=' || (v.content is null), 'sha256 null=' || (v.sha256 is null),
       'marked=' || (d.version_id is not null)
     from artifact_versions v left join artifact_version_deletions d on d.version_id = v.id
     where v.artifact_id = '$id' order by v.number"
}
restore() { # VERSION_ID: the earlier build's statement, with $1 and $2 as it binds them
  psql "$DATABASE_URL" -X -A -t -v ON_ERROR_STOP=0 -v VERBOSITY=verbose \
    -c "\\set VERBOSITY verbose" \
    -c "prepare restore(uuid, bytea) as update artifact_versions set content = \$2 where id = \$1 and content is null" \
    -c "execute restore('$1', decode('$bytes', 'hex'))" 2>&1
}
echo "== before any delete"; state
echo "== DELETE version 1 through the head's route: $(agent DELETE "/api/v1/artifacts/$id/versions/1" "$(jq -cn --argjson a "$actor" '{actor: $a}')")"
state
echo "== 1. the earlier build's restore of the deleted version 1"; restore "$v1"
state
echo "GET version 1 after it: $(agent GET "/api/v1/artifacts/$id/versions/1") $(jq -r .code "$w/body" 2>/dev/null)"
echo "== 2. control: the same write without the trigger, rolled back"
psql "$DATABASE_URL" -X -A -t -c "begin" \
  -c "drop trigger artifact_versions_deletion_holds_no_bytes on artifact_versions" \
  -c "prepare restore(uuid, bytea) as update artifact_versions set content = \$2 where id = \$1 and content is null" \
  -c "execute restore('$v1', decode('$bytes', 'hex'))" \
  -c "select 'v1 content null after it=' || (content is null) from artifact_versions where id = '$v1'" \
  -c "rollback" 2>&1
echo "trigger still there: $(q "select count(*) from pg_trigger where tgname = 'artifact_versions_deletion_holds_no_bytes'")"
echo "== 3. control: a live version moved to the bucket and restored (version 2)"
echo "move: $(q "update artifact_versions set content = null where id = '$v2' and content is not null")"
restore "$v2"
state
echo "GET version 2 after it: $(agent GET "/api/v1/artifacts/$id/versions/2") $(head -c 40 "$w/body" | tr -d '\n')"
echo "== 4. the race: the head's delete of version 1 of a second file held open, the restore sent meanwhile"
read -r id2 _ < <(upload "$key" notes.pdf "Notes one.")
upload "$key" notes.pdf "Notes two." >/dev/null
r1="$(q "select id from artifact_versions where artifact_id = '$id2' and number = 1")"
q "update artifact_versions set content = null where id = '$r1' and content is not null" >/dev/null
echo "before:"; q "select 'content null=' || (content is null), 'sha256 null=' || (sha256 is null) from artifact_versions where id = '$r1'"
( psql "$DATABASE_URL" -X -A -t -c "begin" \
    -c "with cleared as (update artifact_versions v set content = null, sha256 = null where v.artifact_id = '$id2' and not exists (select from artifact_version_deletions d where d.version_id = v.id) and v.number = 1 returning v.id) insert into artifact_version_deletions (version_id, deleted_at, deleted_by) select id, now(), '$actor'::jsonb from cleared" \
    -c "select pg_sleep(4)" -c "commit" >"$w/delete.out" 2>&1 ) &
sleep 1
start=$(date +%s.%N)
restore "$r1"
end=$(date +%s.%N)
wait
echo "the restore returned after $(echo "$end - $start" | bc) s; the delete's session: $(tr '\n' ' ' <"$w/delete.out")"
q "select 'content null=' || (v.content is null), 'sha256 null=' || (v.sha256 is null), 'marked=' || (d.version_id is not null) from artifact_versions v left join artifact_version_deletions d on d.version_id = v.id where v.id = '$r1'"
