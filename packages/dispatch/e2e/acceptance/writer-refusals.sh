#!/usr/bin/env bash
# Drives Dispatch's writer-refusal requirements (dispatch://INFRA-6654, child of
# dispatch://INFRA-6650) end to end against a real Dispatch stack started by
# `e2e/acceptance/with-harness.sh`, through both the repository's own `dispatch` CLI and raw HTTP
# calls as session `ses-other` on the shared agent bearer `e2e-token`.
#
# Usage (from packages/dispatch, inside with-harness.sh):
#
#   DATABASE_URL=<isolated postgres> bash e2e/acceptance/with-harness.sh \
#     bash e2e/acceptance/writer-refusals.sh <section>
#
# Sections:
#   close       c-close: as `ses-other` on a fresh Legion-labelled tree whose project was marked by
#               role-holder publication (architect `ses-architect`):
#                 v1-patch-close                        PATCH /api/v1/issues/{key} close with reason
#                 v1-patch-reopen                       PATCH /api/v1/issues/{key} reopen
#                 v2-patch-close                        PATCH /api/v2/issues/{key} close with reason
#                 v2-patch-reopen                       PATCH /api/v2/issues/{key} reopen
#                 v2-status-writes-close-reopen          POST /api/v2/issues/{key}/status-writes closes and reopens
#                                                       with fresh sequences and write IDs; reads status and writer
#                 v1-status-change-include-children     POST /api/v1/issues/{key}/status-change include_children
#                 v1-status-change-include-children-dry-run  same as a dry run
#                 v1-status-change-include-parent       POST /api/v1/issues/{key}/status-change include_parent
#                 cli-issue-update-include-children     dispatch issue-update --status done --include-children
#                 close-rule                            spawns a separate DISPATCH_PARENT_STATUS_RULE=on
#                                                       stack on a fresh database and runs `close-rule`
#   close-rule  c-close's parent-status-rule child section (run on a DISPATCH_PARENT_STATUS_RULE=on
#               stack):
#                 parent-status-conflict                closing a parent with an open child without
#                                                       include_children answers 409 PARENT_STATUS_CONFLICT
#               then the status rights on a child of a labelled tree, which hold where the rule
#               does: `ses-other` on the shared bearer, which proves no session, and the root's
#               architect `ses-architect` on a broker token that proves its session
#               (writer-refusals-broker.ts with a SESSION):
#                 child-done                            ses-other's and the architect's done on the
#                                                       child: 403 STATUS_WRITE_NOT_PERMITTED, the
#                                                       child as it was; alice's done
#                 child-todo                            ses-other's todo on a triage child: refused;
#                                                       the architect's todo
#                 child-todo-parked                     the architect's todo on a child alice parked in
#                                                       backlog: refused; alice's todo
#               then, under a root in work, the child's implementer `ses-implementer` on its own
#               broker token too, and the daemon on its own (mint_daemon_token):
#                 child-work-architect                  the architect's in_progress (v1) and testing
#                                                       (v2) on a triage child: 403
#                                                       STATUS_WRITE_NOT_PERMITTED naming the status,
#                                                       the child as it was; the daemon's in_progress
#                 child-work-implementer                the same rows from the implementer
#                 child-reopen                          the architect's in_progress (v1) and the
#                                                       implementer's needs_review (v2) on a child
#                                                       alice closed: 403 STATUS_WRITE_NOT_PERMITTED,
#                                                       no reopen; alice's reopen
#                 child-daemon-named                    the shared bearer naming legion-daemon:<project>
#                                                       moves a child to in_progress; in a project whose
#                                                       proven_sessions alice turned on it is refused
#                                                       403 STATUS_WRITE_NOT_PERMITTED (person), and
#                                                       that project's daemon token makes the move
#   spec        c-spec: for the child's `spec.md` and `verification.md`, each in its own fixture
#               built before the tree is marked, on /api/v1 and /api/v2:
#                 v1-{spec,verification}-upload                dispatch artifact --force with doc-read token
#                 v1-{spec,verification}-edit                  dispatch doc-edit (POST /api/v1/artifacts/{id}/edits)
#                 v1-{spec,verification}-edit-by-slug          POST /api/v1/issues/{key}/artifacts/{slug}/edits
#                 v1-{spec,verification}-named-version         POST /api/v1/artifacts/{id}/versions
#                 v1-{spec,verification}-named-version-by-slug POST /api/v1/issues/{key}/artifacts/{slug}/versions
#                 v1-{spec,verification}-edit-ask              dispatch edit-ask on ses-other's own block ask
#                 v1-{spec,verification}-resolve-ask           dispatch resolve-ask --kind resolved
#                 v1-{spec,verification}-retract-ask           dispatch resolve-ask --kind retracted
#                 v1-{spec,verification}-accept-suggestion     POST /api/v1/comments/{id}/accept
#                 v1-{spec,verification}-reject-suggestion     POST /api/v1/comments/{id}/reject
#                 v2-{spec,verification}-upload                POST /api/v2/issues/{key}/artifacts
#                 v2-{spec,verification}-edit                  POST /api/v2/artifacts/{id}/edits
#                 v2-{spec,verification}-named-version         POST /api/v2/artifacts/{id}/versions
#                 v2-{spec,verification}-edit-ask              PATCH /api/v2/asks/{id}
#                 v2-{spec,verification}-resolve-ask           PUT /api/v2/asks/{id}/state (resolved)
#                 v2-{spec,verification}-retract-ask           PUT /api/v2/asks/{id}/state (retracted)
#                 v2-{spec,verification}-accept-suggestion     PUT /api/v2/comments/{id}/state (accepted)
#                 v2-{spec,verification}-reject-suggestion     PUT /api/v2/comments/{id}/state (rejected)
#                 spec-inventory                               verifies every route at 51af16d8 naming
#                                                              the spec-writer refusal's code or its
#                                                              refusal row (plus suggestion
#                                                              accept/reject/state) is driven or excluded, and
#                                                              every spec-driven route passed in this run
#   tree        c-tree: rows on a fresh labelled tree as `ses-other` on the shared bearer, which proves
#               no session, and as the root's architect `ses-architect` on a broker token that proves
#               its session (writer-refusals-broker.ts with a SESSION). Each refusal leaves each
#               issue's status, parent and last_seq as they were; the shared bearer's refusals come
#               under a challenge for person:
#                 create-under-root                     POST /api/v1/issues and POST /api/v2/issues under root
#                 move-unlabelled-under-root            PATCH /api/v1/issues/{u} parent -> root:
#                                                       403 DETACH_NOT_PERMITTED
#                 move-child-under-sibling              PATCH /api/v1/issues/{c1} parent -> c2:
#                                                       403 DETACH_NOT_PERMITTED
#                 architect-takes-in                    the architect's PATCH /api/v1/issues/{u}
#                                                       parent -> root
#                 architect-gives-away                  the architect's PATCH /api/v1/issues/{c}
#                                                       parent -> another root: 403 DETACH_NOT_PERMITTED
#                 move-child-to-root                    PATCH /api/v1/issues/{c} parent -> null: refused
#                 remove-legion-label                   PATCH /api/v1/issues/{root} labels -> [], by
#                                                       ses-other and by the architect: 403
#                                                       LEGION_LABEL_NOT_PERMITTED, the label kept
#                 remove-legion-label-person            alice's PATCH /api/v1/issues/{root} labels -> []
#                 close-root-unlink-children            POST /api/v1/issues/{root}/status-change unlink_children:
#                                                       refused
#                 close-root-unlink-children-dry-run    same refusal for a dry-run plan
#   person-scope
#               c-person-scope: each row from its own starting state on a fresh unmarked tree; the
#               shared bearer naming `ses-other` (each read-back records ses-other), and each
#               command in literal form (`dispatch <subcommand> <literal words>`):
#                 rename-v1                             PATCH /api/v1/artifacts/{id}
#                 rename-v2                             PATCH /api/v2/artifacts/{id}
#                 rename-cli                            dispatch artifact-rename
#                 accept-v1                             POST /api/v1/comments/{id}/accept
#                 reject-v1                             POST /api/v1/comments/{id}/reject
#                 accept-v2                             PUT /api/v2/comments/{id}/state (accepted)
#                 reject-v2                             PUT /api/v2/comments/{id}/state (rejected)
#                 accept-cli                            dispatch accept-suggestion
#                 reject-cli                            dispatch reject-suggestion
#                 reopen-v1                             POST /api/v1/comments/{id}/reopen of a
#                                                       resolved thread root
#                 reopen-v2                             PUT /api/v2/comments/{id}/state (open)
#                 reopen-cli                            dispatch reopen-comment
#               then alice's personal token holding the person scope, naming no actor (each
#               read-back records alice):
#                 person-token-whoami                   GET /api/v1/whoami answers scopes ["person"]
#                 person-token-{rename,accept,reject,reopen}-{v1,v2}   the raw rows above
#   own-post    c-own-post: under each of three credentials - the shared bearer naming `ses-other`
#               (token); alice's personal tokens, one minted with no scope (personal) and one with
#               the person scope (personal-person); and a broker token of `ses-own-broker` from
#               broker-session.ts (broker) - the session posts with `dispatch comment` or
#               `dispatch message` on a fresh issue and corrects its own post with the command;
#               each exits 0 and the read-back shows the post under its stored author:
#                 {personal,personal-person,broker}-whoami   GET /api/v1/whoami: scopes, owner, session
#                 <credential>-edit-comment             dispatch edit-comment
#                 <credential>-delete-comment           dispatch delete-comment
#                 <credential>-edit-message             dispatch edit-message
#                 <credential>-delete-message           dispatch delete-message
#               then `ses-intruder` on the shared bearer corrects `ses-other`'s post: 403 NOT_AUTHOR
#               whose message names both sessions, and the post reads unchanged:
#                 not-author-{edit,delete}-{comment,message}-v1   PATCH/DELETE /api/v1/{comments,messages}/{id}
#                 not-author-{edit,delete}-{comment,message}-v2   PATCH/DELETE /api/v2/{comments,messages}/{id}
#                 not-author-{edit,delete}-{comment,message}-cli  dispatch {edit,delete}-{comment,message}
#   reads       c-reads: the shared bearer reads what alice's cookie reads, the whole JSON compared:
#                 users-v1, users-v2                    GET /api/v1/users, GET /api/v2/users
#                 known-sessions-v1, known-sessions-v2  GET /api/v1/agents/known, GET /api/v2/known-sessions
#                 issue-subscribers-{v1,v2}             GET /api/{v1,v2}/issues/{key}/subscribers
#                 document-subscribers-{v1,v2}          GET /api/{v1,v2}/artifacts/{id}/subscribers of a
#                                                       project document
#               each subscriber list seeded through the fake Envoy's PUT /__fixture/interests; then
#               `ses-other`, named as actor, removes subscriptions:
#                 unsubscribe-own-{issue,document}-{v1,v2}   its own: 204, and the fake Envoy records
#                                                       the unsubscribe call
#                 unsubscribe-other-issue-{v1,v2}       ses-watcher's: 403 OAUTH_SCOPE_REQUIRED
#                                                       naming the person scope, nothing removed
#                 private-project                       a second project made private (its
#                                                       projects.visibility, which no route writes):
#                                                       alice reads its issue's and document's
#                                                       subscriber lists (200), the shared bearer
#                                                       gets 404 ISSUE_NOT_FOUND/ARTIFACT_NOT_FOUND;
#                                                       ses-other, named as actor, removing its own
#                                                       subscription to that issue and document on
#                                                       /api/v1 and /api/v2 gets the same 404, and
#                                                       the fake Envoy records no unsubscribe of it
#   kept        c-kept: the refusals that stay. First the OpenAPI comparison, the base's documents
#               (git show 51af16d8 in WRITER_REFUSALS_HEAD_TREE, default this repository) against the
#               documents committed there, x-oauth-scopes and each x-authorities rule's scopes of
#               every operation in both; an operation only at the base is taken where main's
#               documents at the merge base of HEAD and WRITER_REFUSALS_MAIN_REF (default
#               origin/main) lack it too; each difference is printed as a DIFF: line:
#                 openapi-compare                       exactly R4's and R13's units lose their
#                                                       scopes (R6's document delete may), none gains
#                                                       one, and no operation main still has is gone
#                 kept-openapi-more                     control: a head that also takes the scopes
#                                                       off POST /api/v1/asks/{id}/answer fails it
#                 kept-openapi-fewer                    control: a head that keeps the person scope
#                                                       on PATCH /api/v1/artifacts/{id} fails it
#               then one row a pair: the refused request answers its code, and the same request
#               from the writer the rule admits succeeds and reads back:
#                 ask-answer                            POST /api/v1/asks/{id}/answer: the shared
#                                                       bearer 403 OAUTH_SCOPE_REQUIRED (person);
#                                                       alice's cookie
#                 proven-sessions-off                   DELETE /api/v1/projects/{key}/proven-sessions:
#                                                       the shared bearer 403 (person); alice's cookie
#                 p0-priority                           PATCH /api/v1/issues/{key} priority 0: the
#                                                       shared bearer 403 OAUTH_SCOPE_REQUIRED (p0);
#                                                       alice's cookie
#                 p0-child                              POST /api/v1/issues with no priority under a
#                                                       P0 parent: ses-other 403 (p0); the parent's
#                                                       architect ses-architect
#                 detach                                PATCH /api/v1/issues/{c} parent -> null: the
#                                                       shared bearer 403 DETACH_NOT_PERMITTED
#                                                       (person), the child still under its root;
#                                                       alice's cookie, the child a root
#                 unlink-children                       POST /api/v1/issues/{root}/status-change done
#                                                       with unlink_children: the shared bearer 403
#                                                       DETACH_NOT_PERMITTED (person), root open and
#                                                       child under it; alice's cookie, root done and
#                                                       child a root
#                 unlink-children-dry-run               the shared bearer is refused; alice's dry run
#                                                       returns a plan, and neither request writes
#                 rebuild                               POST /api/v1/artifacts/{id}/rebuild of a
#                                                       document that does not load: the shared
#                                                       bearer 403 (person); alice's cookie
#                 not-author-{comment,message}          PATCH /api/v1/{comments,messages}/{id} of
#                                                       ses-other's post: ses-intruder 403 NOT_AUTHOR;
#                                                       ses-other
#                 claim-force                           POST /api/v1/issues/{key}/claim with force over
#                                                       a live session's claim (the fake Envoy's PUT
#                                                       /__fixture/sessions): the shared bearer 403
#                                                       (person); alice's cookie
#                 actor-session-mismatch                POST /api/v1/issues/{key}/messages on a broker
#                                                       token naming another session: 403
#                                                       ACTOR_SESSION_MISMATCH; naming its own
#                 read-only-token                       that post on alice's personal token holding
#                                                       read: 403 READ_ONLY_TOKEN; on one that writes
#                 role-holder-forbidden                 PUT /api/v1/issues/{key}/role-holders naming
#                                                       ses-other: 403 ROLE_HOLDER_FORBIDDEN; the
#                                                       shared bearer naming legion-daemon:<project>
#                 role-holder-not-proven                that publication on a project whose
#                                                       proven_sessions is on, the shared bearer naming
#                                                       the daemon: 403 ROLE_HOLDER_NOT_PROVEN; the
#                                                       daemon's own broker token
#                                                       (writer-refusals-broker.ts)
#                 subscription-other                    DELETE /api/v1/issues/{key}/subscribers/
#                                                       ses-watcher: ses-other 403 (person); alice's
#                                                       cookie; then alice's personal token holding
#                                                       person and listing no project removes
#                                                       ses-watcher's subscription to an issue and a
#                                                       document of a private project of hers on
#                                                       /api/v1 and /api/v2: 204, and the fake Envoy
#                                                       records each unsubscribe
#                 project-scope                         a message post on another project's issue (a
#                                                       private one) on a token named to one project:
#                                                       403 PROJECT_SCOPE; on its own project's issue
#   setting     c-setting (plan.md's Departure D1): envoy-dispatch built from this tree, started
#               with no subcommand, each run on a new database of its own on the stack's PostgreSQL
#               server (the stack's live server would hold a run that reads the setting), a bound of
#               20 s each:
#                 boot-on, boot-off                     DISPATCH_LEGION_STATUS_SCOPE=on, then off,
#                                                       exits 1 naming the setting as removed
#               then, on a new project, the daemon's own broker token publishes ses-architect as an
#               issue's architect with PUT /api/v2/issues/{key}/role-holder-set, and psql counts the
#               rows of project_role_holder_marks and the issue_role_holders rows with daemon_proven:
#                 marks-changed                         the publication that adds the pair: 200, no
#                                                       mark and no daemon_proven row of the project,
#                                                       and both counts as before it
#                 marks-unchanged                       the same publication again: the same
#   text        c-text (plan.md R10): reads every command's --help from
#               `dispatch --help`, `dispatch claim` (and release) on a Legion-labelled issue,
#               decoded GET /api/v1 and GET /api/v2, both committed OpenAPI documents,
#               the dispatch-readme source: packages/envoy/cmd/dispatch/README.md and the pages and
#               code comments its sections moved to, except the homes of its "Database migrations"
#               section, which stay unread: the migration headers, pgmigrate's doc.go, the store
#               README, and server/project-ownership.md, store-census.md, backfills.md,
#               adding-a-lens-kind.md and converting-a-pre-mortem.md
#               (dispatch_readme_homes; skipping removed-settings lists and printing each skipped line),
#               packages/envoy/infra/README.md and docs/site/src/content/docs/broker/concepts.md.
#               Prints every hit with its source, entry and line:
#                 base-token-<id>, token-<id>           six bare tokens, each asserted at 51af16d8
#                                                       (DOCUMENT_WRITER_NOT_ARCHITECT and
#                                                       LEGION_STATUS_SCOPE_REQUIRED in all nine
#                                                       sources; DISPATCH_LEGION_STATUS_SCOPE,
#                                                       \bR26\b and `lets through` in the six non-doc
#                                                       sources); BROWSER_SIGN_IN_REQUIRED, which the
#                                                       credential routes answer, only where the issue
#                                                       routes' browser-only close stood: the issue
#                                                       routes' entries of both indexes and both
#                                                       OpenAPI documents, the --help of issue-update
#                                                       and claim, and the documents' lines on closing
#                                                       an issue with its children
#                                                       (issue_route_entry); its base row reads the
#                                                       base's status change on /api/v1 and issue
#                                                       patch on /api/v2 (base_issue_route_token)
#                 base-sentence-<nn>, sentence-<nn>     each base sentence in
#                                                       writer-refusals-text.tsv, asserted at its
#                                                       51af16d8 path:line and searched in all nine
#                                                       sources
#                 help-{artifact-rename,accept-suggestion,reject-suggestion,reopen-comment}
#                                                       the four new commands' --help exits 0 and
#                                                       names its flags
#                 cli-close-include-children            dispatch issue-update --status done
#                                                       --include-children closes root and child
#                 cli-refuse-include-and-unlink         refuses --include-children --unlink-children,
#                                                       event count unchanged
#                 cli-refuse-cascade-no-status          refuses --include-children with no status,
#                                                       event count unchanged
#                 cli-refuse-cascade-other-field        refuses --title beside --include-children,
#                                                       event count unchanged
#
# Output:
#   PASS: <section>/<row>
#   FAIL: <section>/<row>: <status> <code> <message>
#   DIFF: kept/openapi-compare: <ok|FAIL> <difference>
#   SKIPPED: text/<source>:<path>:<lineno>: <line>
#   HIT: text/<row>: source=<source> entry=<entry> line=<loc>: <line>
#   <section>: <n> rows, <f> failed
#
# A failed row does not stop the section; exit is 1 when any row failed, 0 when every row passed,
# 2 on bad usage, and 3 on a fixture/setup failure.

# shellcheck disable=SC2016 # single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
usage: writer-refusals.sh <section>

sections:
  close         close/reopen/status-change rows plus the parent-status-rule child run
  close-rule    parent-status-rule refusal check (DISPATCH_PARENT_STATUS_RULE=on)
  spec          spec.md and verification.md writes on /api/v1 and /api/v2 plus spec-inventory
  tree          create, reparent and label removal on a labelled tree, and its detach and
                unlink_children refused
  person-scope  rename, suggestion accept/reject and reopen by the shared token and its
                commands, then by a person's own token
  own-post      own edits and deletes of comments and issue messages under three credentials,
                and NOT_AUTHOR naming both writers
  reads         people, known sessions and subscriber lists, self-unsubscribe, a private project
  kept          the OpenAPI scope comparison and its two controls, then each refusal that stays,
                refused and then admitted
  setting       the removed status-scope setting refuses the server's boot, and a daemon's
                publication writes no role-holder mark
  text          no text names a removed refusal, the four new commands have help, and issue-update
                sends close with --include-children while keeping its three other cascade refusals
USAGE
}

if [[ $# -ne 1 ]]; then
  usage
  exit 2
fi

readonly section="$1"
case "$section" in
  close | close-rule | spec | tree | person-scope | own-post | reads | kept | setting | text) ;;
  *)
    printf 'unknown section: %s\n' "$section" >&2
    usage
    exit 2
    ;;
esac

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

require_env DISPATCH_E2E_PORT FAKE_ENVOY_PORT
require_commands bun curl jq git

readonly base="http://127.0.0.1:${DISPATCH_E2E_PORT}"
readonly fake_envoy="http://127.0.0.1:${FAKE_ENVOY_PORT}"
readonly origin="$base"
# Not readonly: cli_as rebinds both for one command run as another session on another bearer.
token="e2e-token"
session="ses-other"
readonly architect_session="ses-architect"
readonly implementer_session="ses-implementer"
readonly dev_login="alice"
readonly settle_wait=60
# The stack's database, the one with-harness.sh hands the server. The sections that use it (close
# and reads) require DATABASE_URL themselves.
readonly database_url="${DATABASE_URL:-}"

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
readonly dispatch_dir="$script_dir/../.."
repo_root="$(cd -- "$script_dir/../../../.." && pwd)"
readonly repo_root
readonly cli_entry="$script_dir/../../../envoy-client/bin/dispatch.ts"
readonly head_tree="${WRITER_REFUSALS_HEAD_TREE:-$repo_root}"
# The ref of main whose merge base with HEAD in $head_tree holds the OpenAPI operations main still
# has, which the kept section reads from either committed snapshot layout.
readonly main_ref="${WRITER_REFUSALS_MAIN_REF:-origin/main}"
# The commit this change starts from: the base whose files the spec-inventory, kept and text
# sections read with git show in $head_tree.
readonly base_commit=51af16d8

work_dir
cli_env
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

# The database of this run's own that make_child_db made, which the EXIT trap drops when
# drop_child_db has not: close-rule's stack and the setting section's server boots use one.
child_db=""
child_db_maint_url=""
child_db_url=""
# The PID of the server boot_setting started while it runs, which the EXIT trap stops by that PID
# when boot_setting has not.
setting_pid=""

cleanup() {
  if [[ -n "$setting_pid" ]]; then
    stop_setting_server "$setting_pid"
  fi
  if [[ -n "$child_db" && -n "$child_db_maint_url" ]]; then
    env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
      dropdb --if-exists --force --maintenance-db="$child_db_maint_url" "${child_db}_broker" >/dev/null 2>&1 || true
    env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
      dropdb --if-exists --force --maintenance-db="$child_db_maint_url" "$child_db" >/dev/null 2>&1 || true
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# make_child_db PREFIX: creates a database of this run's own, PREFIX_<time>_<pid>, on the server
# DATABASE_URL names, and sets child_db_url to its URL: DATABASE_URL's with the new database's name
# in place of its own.
make_child_db() {
  local db_no_query="${database_url%%\?*}" db_query=""
  if [[ "$database_url" == *\?* ]]; then
    db_query="?${database_url#*\?}"
  fi
  child_db="$1_$(date +%s)_$$"
  child_db_maint_url="$database_url"
  child_db_url="${db_no_query%/*}/${child_db}${db_query}"
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
    createdb --maintenance-db="$database_url" "$child_db" 2>"$work/createdb" ||
    fixture_fail "createdb ${child_db}" "$(<"$work/createdb")"
}

# drop_child_db: drops the database make_child_db made, and the <db>_broker a stack started on it
# makes, ending any connection a stopped server of it left behind (--force).
drop_child_db() {
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
    dropdb --if-exists --force --maintenance-db="$database_url" "${child_db}_broker" 2>"$work/dropdb" ||
    fixture_fail "dropdb ${child_db}_broker" "$(<"$work/dropdb")"
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
    dropdb --if-exists --force --maintenance-db="$database_url" "$child_db" 2>"$work/dropdb" ||
    fixture_fail "dropdb ${child_db}" "$(<"$work/dropdb")"
  child_db=""
  child_db_maint_url=""
  child_db_url=""
}

# --- accounting ----------------------------------------------------------------------------------

row_total=0
row_failed=0
declare -A row_status=()

# sanitize_line: its input as one line: each carriage return, line feed and tab a space, each run
# of spaces one, trimmed, then cut to its first 260 bytes. sed reads its whole input and makes the
# cut itself, so nothing in the pipe ends early.
sanitize_line() {
  tr '\r\n\t' '   ' | LC_ALL=C sed 's/  */ /g; s/^ //; s/ $//; s/^\(.\{260\}\).*/\1/'
}

row_pass() {
  local row="$1"
  row_total=$((row_total + 1))
  row_status["$row"]="pass"
  printf 'PASS: %s/%s\n' "$section" "$row"
}

row_fail() {
  local row="$1" st="$2" code="$3" msg
  msg="$(printf '%s' "$4" | sanitize_line)"
  row_total=$((row_total + 1))
  row_failed=$((row_failed + 1))
  row_status["$row"]="fail"
  printf 'FAIL: %s/%s: %s %s %s\n' "$section" "$row" "$st" "$code" "$msg"
}

api_code() {
  jq -r '.code // "NO_CODE"' "$work/body" 2>/dev/null || printf 'NON_JSON'
}

api_error() {
  local msg
  msg="$(jq -r '.error // .message // empty' "$work/body" 2>/dev/null || true)"
  if [[ -z "$msg" ]]; then
    head -c 260 "$work/body"
  else
    printf '%s' "$msg"
  fi
}

row_fail_http() {
  local row="$1"
  row_fail "$row" "$status" "$(api_code)" "$(api_error)"
}

row_fail_cli() {
  local row="$1" rc="$2" text code
  text="$(sanitize_line <"$work/out")"
  # Extract an uppercase Dispatch error code if the CLI printed one (e.g. NOT_AUTHOR).
  if [[ "$text" =~ ([A-Z][A-Z0-9_]{3,}) ]]; then
    code="${BASH_REMATCH[1]}"
  else
    code="CLI_REFUSED"
  fi
  row_fail "$row" "exit=$rc" "$code" "$text"
}

fixture_fail() {
  local what="$1" detail
  detail="$(printf '%s' "$2" | sanitize_line)"
  printf 'FIXTURE: %s %s: %s\n' "$section" "$what" "$detail" >&2
  exit 3
}

fixture_want_status() {
  local want="$1" what="$2"
  [[ "$status" == "$want" ]] || fixture_fail "$what" "HTTP $status, want $want: $(body)"
}

# --- HTTP & CLI helpers --------------------------------------------------------------------------

# request AS METHOD PATH [JSON]: sends METHOD PATH to Dispatch as AS: `agent` (the shared bearer),
# `person` (alice's cookie + Origin), `bearer:<name>` (the personal token mint_personal_token
# minted as <name>), `broker` (the broker token in $work/broker.token, bound to the key in
# $work/broker.key) or `broker:<name>` (the one in $work/broker.<name>.token, bound to the key in
# $work/broker.<name>.key, as mint_daemon_token mints `broker:daemon`), each with a DPoP proof
# broker-session.ts signs for this one request. Writes the body to $work/body, the answer's
# headers to $work/headers (none for a broker token) and the HTTP status to $status.
request() {
  local as="$1" method="$2" path="$3"
  local -a auth data=()
  : >"$work/headers"
  case "$as" in
    person) auth=(-b "$work/jar" -H "Origin: $origin") ;;
    bearer:*) auth=(-H "@$work/auth.${as#bearer:}") ;;
    broker | broker:*)
      local held="$work/broker"
      if [[ "$as" == broker:* ]]; then
        held="$work/broker.${as#broker:}"
      fi
      status="$(bun "$script_dir/broker-session.ts" send "$held.key" "$held.token" \
        "$method" "${base}${path}" "$work/body" ${4+"$4"} 2>"$work/curl")" || status="broker_send_error"
      return
      ;;
    *) auth=(-H "@$work/auth") ;;
  esac
  if [[ $# -ge 4 ]]; then
    data=(-H 'Content-Type: application/json' --data-binary "$4")
  fi
  status="$(curl -sS -X "$method" -o "$work/body" -D "$work/headers" -w '%{http_code}' "${auth[@]}" \
    "${data[@]}" "${base}${path}" 2>"$work/curl")" || status="curl_error"
}

send() { request agent "$@"; }
person_send() { request person "$@"; }
get() { send GET "$1"; }

# actor_json [SESSION]: JSON object for a session actor (defaults to $session = ses-other).
actor_json() {
  jq -cn --arg id "${1:-$session}" '{kind: "session", id: $id}'
}

# wait_until_fixture WHAT CONDITION ARGS...: polls CONDITION until it succeeds or times out.
wait_until_fixture() {
  local what="$1" deadline=$((SECONDS + settle_wait))
  shift
  until "$@"; do
    ((SECONDS < deadline)) || fixture_fail "$what" "timed out after ${settle_wait}s: $(body)"
    sleep 0.25
  done
}

# send_as_writer AS METHOD PATH JSON: request AS METHOD PATH with JSON as its body. The shared
# bearer names its writer in the body, so for AS `agent` the body also names ses-other as actor. A
# credential that names no actor sends JSON as it is, and no body at all where JSON is {}.
send_as_writer() {
  local as="$1" method="$2" path="$3" json="$4"
  if [[ "$as" == "agent" ]]; then
    request "$as" "$method" "$path" "$(jq -cn --argjson b "$json" --argjson a "$(actor_json)" '$b + {actor: $a}')"
  elif [[ "$json" == '{}' ]]; then
    request "$as" "$method" "$path"
  else
    request "$as" "$method" "$path" "$json"
  fi
}

# mint_personal_token NAME SCOPES: alice's cookie mints a personal agent token holding the scopes
# the JSON array SCOPES names (POST /api/v1/me/agent-tokens). Its Authorization header goes to
# $work/auth.NAME, for `request bearer:NAME`, and the token alone to $work/token.NAME, for the CLI.
# Neither the token nor the answer that carries it is printed, and the answer is cleared.
mint_personal_token() {
  local name="$1" scopes="$2" secret
  person_send POST "/api/v1/me/agent-tokens" "$(jq -cn --arg n "writer-refusals ${name} ${project}" \
    --argjson s "$scopes" '{name: $n, scopes: $s}')"
  [[ "$status" == "201" ]] || fixture_fail "mint alice's ${name} token" "HTTP ${status}: $(api_code) $(api_error)"
  secret="$(jq -er '.token' "$work/body")" || fixture_fail "mint alice's ${name} token" "the answer holds no token"
  printf 'Authorization: Bearer %s\n' "$secret" >"$work/auth.${name}"
  printf '%s' "$secret" >"$work/token.${name}"
  : >"$work/body"
}

# mint_daemon_token PROJECT: writer-refusals-broker.ts mints the broker token the Legion daemon of
# PROJECT writes with - named to PROJECT alone, for alice as the operator entry's person, proving
# session legion-daemon:PROJECT and holding legion-status - bound to a fresh key. The token goes to
# $work/broker.daemon.token and the key to $work/broker.daemon.key, for `request broker:daemon`,
# replacing any daemon token minted before. Neither is printed.
mint_daemon_token() {
  bun "$script_dir/writer-refusals-broker.ts" "$work/broker.daemon.key" "$1" "$dev_login" \
    >"$work/broker.daemon.token" 2>"$work/curl" || fixture_fail "mint the daemon token of $1" "$(<"$work/curl")"
}

# mint_session_token NAME SESSION: writer-refusals-broker.ts mints the broker token Legion agent
# session SESSION of $project writes with - named to $project alone, for alice as the entry's
# person, proving SESSION and holding no scope - bound to a fresh key. The token goes to
# $work/broker.NAME.token and the key to $work/broker.NAME.key, for `request broker:NAME`. Neither is
# printed.
mint_session_token() {
  bun "$script_dir/writer-refusals-broker.ts" "$work/broker.$1.key" "$project" "$dev_login" "$2" \
    >"$work/broker.$1.token" 2>"$work/curl" || fixture_fail "mint the broker token of $2" "$(<"$work/curl")"
}

# check_whoami ROW SCOPES SESSION: the last answer, a GET /api/v1/whoami, takes the credential for
# an agent of alice's holding exactly the scopes the JSON array SCOPES names and proving SESSION
# ("" for none). Returns 0 on match, 1 after recording row_fail.
check_whoami() {
  local row="$1" got want
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  got="$(jq -c '{kind, owner, scopes: ((.scopes // []) | sort), session}' "$work/body")"
  want="$(jq -cn --arg o "$dev_login" --argjson s "$2" --arg ses "$3" \
    '{kind: "agent", owner: $o, scopes: ($s | sort), session: (if $ses == "" then null else $ses end)}')"
  if [[ "$got" != "$want" ]]; then
    row_fail "$row" "$status" "ASSERT_WHOAMI" "whoami ${got}, want ${want}"
    return 1
  fi
}

# cli_as SESSION BEARER ARGS...: lib.sh's `cli` as session SESSION on the bearer BEARER.
cli_as() {
  local session="$1" token="$2"
  shift 2
  cli "$@"
}

# cli_broker ARGS...: the real `dispatch` CLI as $broker_session on its broker token, in an
# environment holding only what this driver names, as lib.sh's `cli` runs it: the token and its key
# in the two files the command reads in place of a bearer (DISPATCH_BROKER_TOKEN_FILE and
# DISPATCH_BROKER_DPOP_KEY_FILE), and no DISPATCH_TOKEN, which the command refuses beside them.
cli_broker() {
  local -a tmpdir=()
  if [[ -n "$saved_tmpdir" ]]; then
    tmpdir=("TMPDIR=$saved_tmpdir")
  fi
  env -i PATH="$saved_path" HOME="$work/home" DISPATCH_STATE_DIR="$work/state" "${tmpdir[@]}" \
    DISPATCH_HOST=omp DISPATCH_SESSION_ID="$broker_session" DISPATCH_URL="$base" \
    DISPATCH_BROKER_TOKEN_FILE="$work/broker.token" DISPATCH_BROKER_DPOP_KEY_FILE="$work/broker.pem" \
    "$bun_bin" "$cli_entry" "$@"
}

# cli_literal LINE: runs LINE, one `dispatch <subcommand> <literal words…>` call, through `cli`:
# every word is bare (letters, digits and ._/+@%:,=-) or single-quoted, and the CLI is handed the
# words bash reads from LINE. A LINE outside that form is a fixture failure. The output goes to
# $work/out, and the status is the CLI's.
cli_literal() {
  local rest="$1"
  local -a words=()
  local quoted="^'([^']*)'( +|\$)" bare='^([A-Za-z0-9._/+@%:,=-]+)( +|$)'
  [[ "$rest" == "dispatch "* ]] || fixture_fail "literal call" "not a dispatch call: $1"
  rest="${rest#dispatch }"
  while [[ -n "$rest" ]]; do
    if [[ "$rest" =~ $quoted || "$rest" =~ $bare ]]; then
      words+=("${BASH_REMATCH[1]}")
      rest="${rest:${#BASH_REMATCH[0]}}"
    else
      fixture_fail "literal call" "not a literal word at: ${rest}"
    fi
  done
  cli "${words[@]}" >"$work/out" 2>&1
}

# --- per-run sign-in and project setup -----------------------------------------------------------

# Sign in alice via the harness's dev sign-in route.
curl -sS -o /dev/null -c "$work/jar" "${base}/auth/_dev/signin?login=$(q "$dev_login")" \
  2>"$work/curl" || fixture_fail "sign in $dev_login" "$(<"$work/curl")"
[[ -s "$work/jar" ]] || fixture_fail "sign in $dev_login" "dev sign-in set no cookie"

# Create a fresh project key made from the time (valid ^[A-Z][A-Z0-9]{1,9}$).
project="$(printf 'WR%06d%02d' "$(( $(date +%s) % 1000000 ))" "$(( $$ % 100 ))")"
readonly project

person_send POST "/api/v1/projects" "$(jq -cn --arg k "$project" --arg n "Writer refusals $project" --arg d "$dev_login" \
  '{key: $k, name: $n, default_assignee: $d}')"
fixture_want_status 201 "create project $project"

# --- reusable tree & document fixtures -----------------------------------------------------------

tree_seq=0
tree_root=""
tree_child=""
tree_child2=""
tree_child_spec_id=""

# make_unmarked_tree [NUM_CHILDREN]: creates a fresh root (no legion label yet) and NUM_CHILDREN
# (default 1) children under it in $project, as alice. Sets tree_root, tree_child, tree_child2,
# and tree_child_spec_id. Build documents, block asks and suggestions BEFORE calling mark_tree.
make_unmarked_tree() {
  local count="${1:-1}"
  tree_seq=$((tree_seq + 1))
  tree_root=""
  tree_child=""
  tree_child2=""
  tree_child_spec_id=""

  local root_spec="Root specification for tree ${tree_seq} in ${project}."
  person_send POST "/api/v1/issues" "$(jq -cn --arg p "$project" --arg t "WR root ${tree_seq}" --arg s "$root_spec" \
    '{project: $p, title: $t, spec: $s, force: true}')"
  fixture_want_status 201 "create unmarked root ${tree_seq}"
  tree_root="$(jq -er '.key' "$work/body")" || fixture_fail "read root key" "$(body)"

  local child_spec="Initial body of spec for tree ${tree_seq}. Alpha marker sentence."
  person_send POST "/api/v1/issues" "$(jq -cn --arg p "$project" --arg t "WR child ${tree_seq}" --arg parent "$tree_root" --arg s "$child_spec" \
    '{project: $p, title: $t, parent: $parent, spec: $s, force: true}')"
  fixture_want_status 201 "create child 1 of ${tree_root}"
  tree_child="$(jq -er '.key' "$work/body")" || fixture_fail "read child key" "$(body)"
  tree_child_spec_id="$(jq -er '.primary_artifact_id' "$work/body")" || fixture_fail "read child spec id" "$(body)"

  if ((count >= 2)); then
    local child2_spec="Initial body of sibling spec for tree ${tree_seq}."
    person_send POST "/api/v1/issues" "$(jq -cn --arg p "$project" --arg t "WR sibling ${tree_seq}" --arg parent "$tree_root" --arg s "$child2_spec" \
      '{project: $p, title: $t, parent: $parent, spec: $s, force: true}')"
    fixture_want_status 201 "create child 2 of ${tree_root}"
    tree_child2="$(jq -er '.key' "$work/body")" || fixture_fail "read child2 key" "$(body)"
  fi
}

# mark_tree ROOT_KEY: adds label `legion` to ROOT_KEY and publishes ses-architect as its architect
# via PUT /api/v1/issues/{key}/role-holders as legion-daemon:<project>. At the base commit this
# publication marks the project so base refusals are live.
mark_tree() {
  local root_key="$1"
  person_send PATCH "/api/v1/issues/${root_key}" '{"labels":["legion"]}'
  fixture_want_status 200 "add legion label to ${root_key}"

  send PUT "/api/v1/issues/${root_key}/role-holders" "$(jq -cn \
    --arg d "legion-daemon:${project}" --arg arch "$architect_session" \
    '{actor: {kind: "session", id: $d}, holders: [{role: "architect", session: $arch}]}')"
  fixture_want_status 200 "publish role holders on ${root_key}"
}

# make_tree [NUM_CHILDREN]: creates a fresh labelled, role-holder-published tree.
make_tree() {
  make_unmarked_tree "${1:-1}"
  mark_tree "$tree_root"
}

plain_issue=""

# make_issue [PROJECT]: a fresh issue of PROJECT (default $project), in no tree and with no label,
# as alice. Sets plain_issue.
make_issue() {
  local in="${1:-$project}"
  tree_seq=$((tree_seq + 1))
  person_send POST "/api/v1/issues" "$(jq -cn --arg p "$in" --arg t "WR issue ${tree_seq}" \
    '{project: $p, title: $t, force: true}')"
  fixture_want_status 201 "create issue ${tree_seq} in ${in}"
  plain_issue="$(jq -er '.key' "$work/body")" || fixture_fail "read issue key" "$(body)"
}

side_project=""

# make_project LETTER: a fresh project of alice's beside $project, its key W<LETTER> and $project's
# digits, with alice as its default assignee. Sets side_project.
make_project() {
  side_project="W${1}${project#WR}"
  [[ "$side_project" =~ ^[A-Z][A-Z0-9]{1,9}$ ]] || fixture_fail "name a project" "${side_project} is no project key"
  person_send POST "/api/v1/projects" "$(jq -cn --arg k "$side_project" --arg n "Writer refusals $side_project" \
    --arg d "$dev_login" '{key: $k, name: $n, default_assignee: $d}')"
  fixture_want_status 201 "create project ${side_project}"
}

# make_private KEY: makes the project KEY private, alice's own. No route makes a project private
# (projects.visibility has no API writer), so the driver writes it in the stack's database, as the
# api package's tests do.
make_private() {
  psql_fixture "make project ${1} private" \
    "update projects set owner = '${dev_login}', visibility = 'private' where key = '${1}'"
}

# --- read-back assertion helpers -----------------------------------------------------------------

# check_event_actor ROW ISSUE TYPE SUBJECT WANT_ACTOR: the newest TYPE event of ISSUE about SUBJECT
# (its payload's id, the id of the artifact its payload carries, or the session its payload names)
# records WANT_ACTOR (kind/id).
# Returns 0 on match, 1 after recording row_fail on mismatch.
check_event_actor() {
  local row="$1" issue="$2" type="$3" subject="$4" want="$5" got
  get "/api/v1/issues/${issue}/events?order=desc&limit=50"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  got="$(jq -r --arg t "$type" --arg id "$subject" \
    '[.[] | select(.type == $t and (.payload.id // .payload.artifact.id // .payload.session_id) == $id)][0]
     | "\(.actor.kind // "")/\(.actor.id // "")"' "$work/body")"
  if [[ "$got" != "$want" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "${issue} latest ${type} of ${subject} actor=${got}, want ${want}"
    return 1
  fi
}

# status_event WANT_STATUS: the type of the event that a write moving an issue to WANT_STATUS
# records. writeIssue (packages/envoy/internal/dispatch/api/issue_patch.go) names the event of a
# write that changes the status to done issue.closed, and the event of every other write
# issue.updated, a reopen's included. Every row that reads WANT_STATUS done closed the issue in its
# own write.
status_event() {
  if [[ "$1" == "done" ]]; then
    printf 'issue.closed'
  else
    printf 'issue.updated'
  fi
}

# check_latest_event_actor ROW ISSUE EVENT_TYPE WANT_ACTOR: the latest EVENT_TYPE event among the
# newest 20 of ISSUE records session WANT_ACTOR.
# Returns 0 on match, 1 after recording row_fail on mismatch.
check_latest_event_actor() {
  local row="$1" issue="$2" event_type="$3" want_actor="$4" got_actor
  get "/api/v1/issues/${issue}/events?order=desc&limit=20"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  got_actor="$(jq -r --arg t "$event_type" '[.[] | select(.type == $t)][0] | "\(.actor.kind // "")/\(.actor.id // "")"' "$work/body")"
  if [[ "$got_actor" != "session/${want_actor}" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "${issue} latest ${event_type} actor=${got_actor}, want session/${want_actor}"
    return 1
  fi
  return 0
}

# check_issue_status_and_actor ROW ISSUE WANT_STATUS [WANT_ACTOR]: verifies GET /api/v1/issues/ISSUE
# shows WANT_STATUS and the latest event the write recorded (status_event WANT_STATUS) records
# WANT_ACTOR (default $session).
# Returns 0 on match, 1 after recording row_fail on mismatch.
check_issue_status_and_actor() {
  local row="$1" issue="$2" want_status="$3" want_actor="${4:-$session}"
  get "/api/v1/issues/${issue}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_status
  got_status="$(jq -r '.status // ""' "$work/body")"
  if [[ "$got_status" != "$want_status" ]]; then
    row_fail "$row" "$status" "ASSERT_STATUS" "${issue} status=${got_status}, want ${want_status}"
    return 1
  fi
  check_latest_event_actor "$row" "$issue" "$(status_event "$want_status")" "$want_actor"
}

# check_issue_fields ROW ISSUE WANT_PARENT WANT_LABELS_JSON WANT_STATUS [EVENT_TYPE]: verifies
# parent (empty string means null), labels (compact sorted JSON), status, and the actor of the
# latest EVENT_TYPE event, by default the event the write recorded (status_event WANT_STATUS).
check_issue_fields() {
  local row="$1" issue="$2" want_parent="$3" want_labels="$4" want_status="$5"
  local event_type="${6:-$(status_event "$5")}"
  get "/api/v1/issues/${issue}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_parent got_labels got_status
  got_parent="$(jq -r '.parent // ""' "$work/body")"
  got_labels="$(jq -c '(.labels // []) | sort' "$work/body")"
  got_status="$(jq -r '.status // ""' "$work/body")"
  if [[ "$got_parent" != "$want_parent" ]]; then
    row_fail "$row" "$status" "ASSERT_PARENT" "${issue} parent=${got_parent:-null}, want ${want_parent:-null}"
    return 1
  fi
  if [[ "$got_labels" != "$want_labels" ]]; then
    row_fail "$row" "$status" "ASSERT_LABELS" "${issue} labels=${got_labels}, want ${want_labels}"
    return 1
  fi
  if [[ "$got_status" != "$want_status" ]]; then
    row_fail "$row" "$status" "ASSERT_STATUS" "${issue} status=${got_status}, want ${want_status}"
    return 1
  fi
  check_latest_event_actor "$row" "$issue" "$event_type" "$session"
}

# --- section: close-rule -------------------------------------------------------------------------

run_close_rule() {
  close_rule_conflict
  close_rule_rights
}

# close_rule_conflict: the row parent-status-conflict.
close_rule_conflict() {
  local row="parent-status-conflict"
  make_tree 1
  send PATCH "/api/v1/issues/${tree_root}" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", actor: $a}')"
  if [[ "$status" != "409" ]]; then
    row_fail "$row" "$status" "$(api_code)" "want 409 PARENT_STATUS_CONFLICT, got $(api_error)"
    return
  fi
  local code
  code="$(api_code)"
  if [[ "$code" != "PARENT_STATUS_CONFLICT" ]]; then
    row_fail "$row" "$status" "$code" "want PARENT_STATUS_CONFLICT: $(api_error)"
    return
  fi
  get "/api/v1/issues/${tree_root}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return
  fi
  local got_status
  got_status="$(jq -r '.status // ""' "$work/body")"
  if [[ "$got_status" == "done" ]]; then
    row_fail "$row" "200" "ASSERT_STATUS" "parent ${tree_root} closed despite 409"
    return
  fi
  row_pass "$row"
}

# close_rule_rights: the rows of the status rights on a child of a labelled tree, which hold where the
# rule does: ses-other on the shared bearer, and the root's architect on its broker token.
close_rule_rights() {
  mint_session_token architect "$architect_session"
  local row before

  row="child-done"
  make_tree 1
  read_issue_states "$tree_root" "$tree_child"
  before="$issue_states"
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" '{status: "done", actor: $a}')"
  if kept_unchanged "$row" STATUS_WRITE_NOT_PERMITTED person "$before" "$tree_root" "$tree_child"; then
    request broker:architect PATCH "/api/v1/issues/${tree_child}" '{"status":"done"}'
    if kept_unchanged "$row" STATUS_WRITE_NOT_PERMITTED "" "$before" "$tree_root" "$tree_child"; then
      person_send PATCH "/api/v1/issues/${tree_child}" '{"status":"done"}'
      if kept_admitted "$row" 200 && kept_holds "$row" "/api/v1/issues/${tree_child}" '.status == "done"'; then
        row_pass "$row"
      fi
    fi
  fi

  # The root goes into work first, so a child in todo keeps the rule.
  row="child-todo"
  make_tree 1
  person_send PATCH "/api/v1/issues/${tree_root}" '{"status":"in_progress"}'
  fixture_want_status 200 "alice starts ${tree_root}"
  read_issue_states "$tree_root" "$tree_child"
  before="$issue_states"
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" '{status: "todo", actor: $a}')"
  if kept_unchanged "$row" STATUS_WRITE_NOT_PERMITTED person "$before" "$tree_root" "$tree_child"; then
    request broker:architect PATCH "/api/v1/issues/${tree_child}" '{"status":"todo"}'
    if kept_admitted "$row" 200 && kept_holds "$row" "/api/v1/issues/${tree_child}" '.status == "todo"' &&
       check_latest_event_actor "$row" "$tree_child" "issue.updated" "$architect_session"; then
      row_pass "$row"
    fi
  fi

  row="child-todo-parked"
  make_tree 1
  person_send PATCH "/api/v1/issues/${tree_root}" '{"status":"in_progress"}'
  fixture_want_status 200 "alice starts ${tree_root}"
  person_send PATCH "/api/v1/issues/${tree_child}" '{"status":"backlog"}'
  fixture_want_status 200 "alice parks ${tree_child}"
  read_issue_states "$tree_root" "$tree_child"
  before="$issue_states"
  request broker:architect PATCH "/api/v1/issues/${tree_child}" '{"status":"todo"}'
  if kept_unchanged "$row" STATUS_WRITE_NOT_PERMITTED "" "$before" "$tree_root" "$tree_child"; then
    person_send PATCH "/api/v1/issues/${tree_child}" '{"status":"todo"}'
    if kept_admitted "$row" 200 && kept_holds "$row" "/api/v1/issues/${tree_child}" '.status == "todo"'; then
      row_pass "$row"
    fi
  fi

  mint_session_token impl "$implementer_session"
  mint_daemon_token "$project"
  close_rule_work architect
  close_rule_work impl
  close_rule_reopen
  close_rule_daemon_named
}

# refusal_says ROW TEXT: the last answer's message holds TEXT. Returns 0, or 1 after recording
# row_fail.
refusal_says() {
  local row="$1" msg
  msg="$(api_error)"
  if [[ "$msg" != *"$2"* ]]; then
    row_fail "$row" "$status" "$(api_code)" "the answer must say \"$2\": ${msg}"
    return 1
  fi
}

# work_child: a fresh labelled tree whose root alice puts in work, so a child in work keeps the
# rule, and whose child has ses-implementer published as its implementer by the daemon's session on
# the shared bearer, as mark_tree publishes the architect.
work_child() {
  make_tree 1
  person_send PATCH "/api/v1/issues/${tree_root}" '{"status":"in_progress"}'
  fixture_want_status 200 "alice starts ${tree_root}"
  send PUT "/api/v1/issues/${tree_child}/role-holders" "$(jq -cn --arg d "legion-daemon:${project}" \
    --arg s "$implementer_session" '{actor: {kind: "session", id: $d}, holders: [{role: "implementer", session: $s}]}')"
  fixture_want_status 200 "publish ${implementer_session} as the implementer of ${tree_child}"
}

# close_rule_work WHO: the rows child-work-architect (WHO architect, the root's architect) and
# child-work-implementer (WHO impl, the child's implementer), each on its broker token that proves
# its session: its move of the child from triage to in_progress on /api/v1 and to testing on
# /api/v2 is refused 403 STATUS_WRITE_NOT_PERMITTED naming the status, the child as it was, and the
# daemon's own broker token makes the move.
close_rule_work() {
  local who="$1" row="child-work-architect" before
  [[ "$who" == impl ]] && row="child-work-implementer"
  work_child
  read_issue_states "$tree_root" "$tree_child"
  before="$issue_states"
  request "broker:${who}" PATCH "/api/v1/issues/${tree_child}" '{"status":"in_progress"}'
  refusal_says "$row" "does not move a child to in_progress" || return 0
  kept_unchanged "$row" STATUS_WRITE_NOT_PERMITTED "" "$before" "$tree_root" "$tree_child" || return 0
  request "broker:${who}" PATCH "/api/v2/issues/${tree_child}" '{"status":"testing"}'
  refusal_says "$row" "does not move a child to testing" || return 0
  kept_unchanged "$row" STATUS_WRITE_NOT_PERMITTED "" "$before" "$tree_root" "$tree_child" || return 0
  request broker:daemon PATCH "/api/v1/issues/${tree_child}" '{"status":"in_progress"}'
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/issues/${tree_child}" '.status == "in_progress"' || return 0
  row_pass "$row"
}

# close_rule_reopen: the row child-reopen. alice closes the child; the architect's reopen to
# in_progress on /api/v1 and the implementer's to needs_review on /api/v2, each on its broker token,
# are refused 403 STATUS_WRITE_NOT_PERMITTED saying no agent session reopens a closed child, the
# child as it was; alice reopens it.
close_rule_reopen() {
  local row="child-reopen" before
  work_child
  person_send PATCH "/api/v1/issues/${tree_child}" '{"status":"done"}'
  fixture_want_status 200 "alice closes ${tree_child}"
  read_issue_states "$tree_root" "$tree_child"
  before="$issue_states"
  request broker:architect PATCH "/api/v1/issues/${tree_child}" '{"status":"in_progress"}'
  refusal_says "$row" "does not reopen a closed child" || return 0
  kept_unchanged "$row" STATUS_WRITE_NOT_PERMITTED "" "$before" "$tree_root" "$tree_child" || return 0
  request broker:impl PATCH "/api/v2/issues/${tree_child}" '{"status":"needs_review"}'
  refusal_says "$row" "does not reopen a closed child" || return 0
  kept_unchanged "$row" STATUS_WRITE_NOT_PERMITTED "" "$before" "$tree_root" "$tree_child" || return 0
  person_send PATCH "/api/v1/issues/${tree_child}" '{"status":"todo"}'
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/issues/${tree_child}" '.status == "todo"' || return 0
  row_pass "$row"
}

# close_rule_daemon_named: the row child-daemon-named. The shared bearer naming the daemon's
# session legion-daemon:<project> moves a child of $project, whose proven_sessions is off, to
# in_progress. On a labelled tree of a project of its own whose proven_sessions alice turned on, the
# same request naming that project's daemon is refused 403 STATUS_WRITE_NOT_PERMITTED under a
# challenge for person, the child as it was, and that daemon's own broker token makes the move. It
# mints the side project's daemon token in place of $project's, so it runs last.
close_rule_daemon_named() {
  local row="child-daemon-named" before side_root side_child
  work_child
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --arg d "legion-daemon:${project}" \
    '{status: "in_progress", actor: {kind: "session", id: $d}}')"
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/issues/${tree_child}" '.status == "in_progress"' || return 0

  make_project D
  person_send POST "/api/v1/issues" "$(jq -cn --arg p "$side_project" \
    '{project: $p, title: "WR proven-sessions root", labels: ["legion"], force: true}')"
  fixture_want_status 201 "create a labelled root in ${side_project}"
  side_root="$(jq -er '.key' "$work/body")" || fixture_fail "read the root key" "$(body)"
  person_send PATCH "/api/v1/issues/${side_root}" '{"status":"in_progress"}'
  fixture_want_status 200 "alice starts ${side_root}"
  person_send POST "/api/v1/issues" "$(jq -cn --arg p "$side_project" --arg parent "$side_root" \
    '{project: $p, title: "WR proven-sessions child", parent: $parent, force: true}')"
  fixture_want_status 201 "create a child of ${side_root}"
  side_child="$(jq -er '.key' "$work/body")" || fixture_fail "read the child key" "$(body)"
  person_send PUT "/api/v1/projects/${side_project}/proven-sessions"
  fixture_want_status 200 "turn proven_sessions on in ${side_project}"

  read_issue_states "$side_root" "$side_child"
  before="$issue_states"
  send PATCH "/api/v1/issues/${side_child}" "$(jq -cn --arg d "legion-daemon:${side_project}" \
    '{status: "in_progress", actor: {kind: "session", id: $d}}')"
  refusal_says "$row" "does not move a child to in_progress" || return 0
  kept_unchanged "$row" STATUS_WRITE_NOT_PERMITTED person "$before" "$side_root" "$side_child" || return 0
  mint_daemon_token "$side_project"
  request broker:daemon PATCH "/api/v1/issues/${side_child}" '{"status":"in_progress"}'
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/issues/${side_child}" '.status == "in_progress"' || return 0
  row_pass "$row"
}

# --- section: close ------------------------------------------------------------------------------

run_close() {
  require_env DATABASE_URL
  require_commands createdb dropdb

  # 1. PATCH /api/v1/issues/{key} close of a child as done with a reason
  local row="v1-patch-close"
  make_tree 1
  send POST "/api/v1/issues/${tree_child}/messages" "$(jq -cn --argjson a "$(actor_json)" \
    '{body: "Closing child via v1 PATCH.", actor: $a}')"
  fixture_want_status 201 "post closing reason on ${tree_child}"
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_status_and_actor "$row" "$tree_child" "done"; then
    row_pass "$row"
  fi

  # 2. PATCH /api/v1/issues/{key} reopen of a closed child
  row="v1-patch-reopen"
  make_tree 1
  person_send PATCH "/api/v1/issues/${tree_child}" '{"status":"done"}'
  fixture_want_status 200 "alice closes ${tree_child} for v1 reopen"
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "in_progress", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_status_and_actor "$row" "$tree_child" "in_progress"; then
    row_pass "$row"
  fi

  # 3. PATCH /api/v2/issues/{key} close of a child as done with a reason
  row="v2-patch-close"
  make_tree 1
  send POST "/api/v1/issues/${tree_child}/messages" "$(jq -cn --argjson a "$(actor_json)" \
    '{body: "Closing child via v2 PATCH.", actor: $a}')"
  fixture_want_status 201 "post closing reason on ${tree_child} for v2"
  send PATCH "/api/v2/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_status_and_actor "$row" "$tree_child" "done"; then
    row_pass "$row"
  fi

  # 4. PATCH /api/v2/issues/{key} reopen of a closed child
  row="v2-patch-reopen"
  make_tree 1
  person_send PATCH "/api/v1/issues/${tree_child}" '{"status":"done"}'
  fixture_want_status 200 "alice closes ${tree_child} for v2 reopen"
  send PATCH "/api/v2/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "in_progress", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_status_and_actor "$row" "$tree_child" "in_progress"; then
    row_pass "$row"
  fi

  # A marked status write closes and reopens the same child as the session outside its tree.
  row="v2-status-writes-close-reopen"
  make_tree 1
  local next_status sequence write_id status_writes_ok=1
  for next_status in done in_progress; do
    write_id="$(bun -e 'console.log(crypto.randomUUID())')"
    get "/api/v1/issues/${tree_child}"
    fixture_want_status 200 "read ${tree_child} sequence before ${next_status}"
    sequence="$(jq -er '.last_seq | numbers' "$work/body")" ||
      fixture_fail "read ${tree_child} sequence" "$(body)"
    send POST "/api/v2/issues/${tree_child}/status-writes" "$(jq -cn \
      --arg s "$next_status" --argjson seq "$sequence" --arg id "$write_id" \
      --argjson a "$(actor_json)" \
      '{status: $s, expected_sequence: $seq, write_id: $id, actor: $a}')"
    if [[ "$status" != "200" ]]; then
      row_fail_http "$row"
      status_writes_ok=0
      break
    elif ! check_issue_status_and_actor "$row" "$tree_child" "$next_status"; then
      status_writes_ok=0
      break
    fi
  done
  if ((status_writes_ok)); then
    row_pass "$row"
  fi

  # 5. POST /api/v1/issues/{key}/status-change with include_children
  row="v1-status-change-include-children"
  make_tree 1
  send POST "/api/v1/issues/${tree_root}/status-change" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", include_children: true, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_status_and_actor "$row" "$tree_root" "done" &&
       check_issue_status_and_actor "$row" "$tree_child" "done"; then
    row_pass "$row"
  fi

  # 6. POST /api/v1/issues/{key}/status-change with include_children as a dry run
  row="v1-status-change-include-children-dry-run"
  make_tree 1
  send POST "/api/v1/issues/${tree_root}/status-change" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", include_children: true, dry_run: true, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  else
    local planned_keys
    planned_keys="$(jq -c '[.changed[] | select(.status == "done") | .key] | sort' "$work/body")"
    local want_keys
    want_keys="$(jq -cn --arg r "$tree_root" --arg c "$tree_child" '[$r, $c] | sort')"
    if [[ "$planned_keys" != "$want_keys" ]]; then
      row_fail "$row" "$status" "ASSERT_DRY_RUN" "planned=${planned_keys}, want ${want_keys}"
    else
      get "/api/v1/issues/${tree_root}"
      local root_st
      root_st="$(jq -r '.status // ""' "$work/body")"
      get "/api/v1/issues/${tree_child}"
      local child_st
      child_st="$(jq -r '.status // ""' "$work/body")"
      if [[ "$root_st" != "triage" || "$child_st" != "triage" ]]; then
        row_fail "$row" "200" "ASSERT_DRY_RUN" "dry run mutated status: root=${root_st} child=${child_st}"
      else
        row_pass "$row"
      fi
    fi
  fi

  # 7. POST /api/v1/issues/{key}/status-change with include_parent (reopening done parent + child)
  row="v1-status-change-include-parent"
  make_tree 1
  person_send POST "/api/v1/issues/${tree_root}/status-change" '{"status":"done","include_children":true}'
  fixture_want_status 200 "alice closes ${tree_root} and ${tree_child} for include_parent"
  send POST "/api/v1/issues/${tree_child}/status-change" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "in_progress", include_parent: true, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_status_and_actor "$row" "$tree_root" "in_progress" &&
       check_issue_status_and_actor "$row" "$tree_child" "in_progress"; then
    row_pass "$row"
  fi

  # 8. dispatch issue-update --status done --include-children on a root with an open child
  row="cli-issue-update-include-children"
  make_tree 1
  local rc=0
  cli issue-update --issue "$tree_root" --status 'done' --reason "Closing root with children via CLI." \
    --include-children >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_issue_status_and_actor "$row" "$tree_root" "done" &&
       check_issue_status_and_actor "$row" "$tree_child" "done"; then
    row_pass "$row"
  fi

  # 9. close-rule on a separate stack with DISPATCH_PARENT_STATUS_RULE=on and a new database
  row="close-rule"
  make_child_db e2e_6654_cr

  local child_rc=0
  (
    cd -- "$dispatch_dir"
    env \
      -u DISPATCH_E2E_REUSE_SERVERS \
      -u DISPATCH_E2E_STACKS \
      -u DISPATCH_E2E_STACK_COUNT \
      -u DISPATCH_E2E_FILE_STORE_BUCKET \
      -u DISPATCH_E2E_PROCESSES \
      -u PLAYWRIGHT_BASE_URL \
      -u DEV_OIDC_ISSUER_PORT \
      -u DISPATCH_E2E_PORT \
      -u DISPATCH_E2E_PORT_A \
      -u DISPATCH_E2E_PORT_B \
      -u FAKE_BROKER_PORT \
      -u FAKE_EMBEDDER_PORT \
      -u FAKE_ENVOY_PORT \
      -u FAKE_GITHUB_PORT \
      -u FAKE_MODEL_PORT \
      -u PLAIN_HTTP_PORT \
      -u REAL_BROKER_PORT \
      -u DISPATCH_E2E_SIGNIN_ISSUER_PORT \
      DISPATCH_PARENT_STATUS_RULE=on \
      DATABASE_URL="$child_db_url" \
      bash e2e/acceptance/with-harness.sh bash e2e/acceptance/writer-refusals.sh close-rule
  ) >"$work/close-rule.out" 2>&1 || child_rc=$?

  drop_child_db

  local child_row missing=""
  for child_row in parent-status-conflict child-done child-todo child-todo-parked; do
    grep -qxF "PASS: close-rule/${child_row}" "$work/close-rule.out" || missing+=" ${child_row}"
  done
  if ((child_rc == 0)) && [[ -z "$missing" ]]; then
    row_pass "$row"
  else
    row_fail "$row" "exit=$child_rc" "CLOSE_RULE_FAILED" "rows not passed:${missing}: $(sanitize_line <"$work/close-rule.out")"
  fi
}

# --- section: spec -------------------------------------------------------------------------------

spec_doc_name=""
spec_doc_id=""
spec_doc_slug=""
spec_version_before=0
spec_ask_id=""
spec_comment_id=""
spec_doc_token=""

# ask_block_settled ISSUE BLOCK_ID: succeeds when ISSUE has an ask row for BLOCK_ID authored by $session.
ask_block_settled() {
  local issue="$1" block_id="$2"
  get "/api/v1/issues/${issue}/asks"
  [[ "$status" == "200" ]] || return 1
  spec_ask_id="$(jq -er --arg b "$block_id" --arg s "$session" \
    'map(select(.block_id == $b and .author.kind == "session" and .author.id == $s)) | .[0].id' \
    "$work/body" 2>/dev/null)" || return 1
  [[ -n "$spec_ask_id" ]]
}

# make_spec_fixture DOC_KEY [WITH_ASK] [WITH_SUGGESTION] [MARK]: builds an unmarked tree, prepares
# spec.md or verification.md, optionally inserts a block ask authored by ses-other (waiting for
# settlement) or creates a suggestion comment, reads version_before, and then marks the tree unless
# MARK is 0.
make_spec_fixture() {
  local doc_key="$1" with_ask="${2:-0}" with_suggestion="${3:-0}" mark="${4:-1}"
  make_unmarked_tree 1
  spec_ask_id=""
  spec_comment_id=""
  spec_doc_token=""

  if [[ "$doc_key" == "verification" ]]; then
    spec_doc_name="verification.md"
    local ver_body="Initial body of verification for tree ${tree_seq}. Alpha marker sentence."
    person_send POST "/api/v1/issues/${tree_child}/artifacts" "$(jq -cn --arg n "$spec_doc_name" --arg c "$ver_body" \
      '{name: $n, content: $c}')"
    fixture_want_status 201 "upload initial verification.md on ${tree_child}"
    spec_doc_id="$(jq -er '.artifact.id' "$work/body")" || fixture_fail "read verification.md id" "$(body)"
    spec_doc_slug="$(jq -er '.artifact.slug' "$work/body")" || fixture_fail "read verification.md slug" "$(body)"
  else
    spec_doc_name="spec.md"
    spec_doc_id="$tree_child_spec_id"
    get "/api/v1/artifacts/${spec_doc_id}"
    fixture_want_status 200 "read spec.md metadata on ${tree_child}"
    spec_doc_slug="$(jq -er '.slug' "$work/body")" || fixture_fail "read spec.md slug" "$(body)"
  fi

  if ((with_ask == 1)); then
    local block_id="wr-ask-${doc_key}-${tree_seq}"
    local ask_md
    ask_md="$(printf ':::ask{#%s urgency="med" multiple="false"}\nInitial question for %s tree %s?\n\n- Option A: First choice.\n- Option B: Second choice.\n:::\n' \
      "$block_id" "$doc_key" "$tree_seq")"
    send POST "/api/v1/artifacts/${spec_doc_id}/edits" "$(jq -cn \
      --arg m "$ask_md" --argjson a "$(actor_json)" \
      '{ops: [{op: "insert", after: "end", markdown: $m}], actor: $a}')"
    fixture_want_status 200 "ses-other inserts block ask into ${spec_doc_name} before mark"
    wait_until_fixture "block ask ${block_id} settles on ${tree_child}" ask_block_settled "$tree_child" "$block_id"
  fi

  if ((with_suggestion == 1)); then
    person_send POST "/api/v1/issues/${tree_child}/comments" "$(jq -cn \
      --arg slug "$spec_doc_slug" \
      '{body: "Replace Alpha marker.", anchor: {artifact: $slug, quote: "Alpha marker sentence."}, suggestion: {replace_with: "Beta accepted sentence."}}')"
    fixture_want_status 201 "create suggestion on ${tree_child}'s ${spec_doc_name}"
    spec_comment_id="$(jq -er '.id' "$work/body")" || fixture_fail "read suggestion comment id" "$(body)"
  fi

  # With nothing written since, the spec's read above is still the document as it stands.
  if [[ "$doc_key" == "verification" ]] || ((with_ask == 1 || with_suggestion == 1)); then
    get "/api/v1/artifacts/${spec_doc_id}"
    fixture_want_status 200 "read version count before mark for ${spec_doc_id}"
  fi
  spec_version_before="$(jq -er '(.versions // []) | (if length == 0 then 0 else .[-1].number end)' "$work/body")" ||
    fixture_fail "read version_before" "$(body)"

  if ((mark == 1)); then
    mark_tree "$tree_root"
  fi
}

# read_spec_token ISSUE DOC_NAME: runs `dispatch doc-read` as ses-other and reads Document token.
read_spec_token() {
  local issue="$1" doc_name="$2"
  cli doc-read --issue "$issue" --artifact "$doc_name" >"$work/out" 2>&1 ||
    fixture_fail "doc-read ${issue} ${doc_name}" "$(<"$work/out")"
  spec_doc_token="$(sed -n 's/^Document token: //p' "$work/out" | tail -n 1)"
  [[ -n "$spec_doc_token" ]] || fixture_fail "parse Document token for ${issue} ${doc_name}" "$(<"$work/out")"
}

# check_doc_version_and_text ROW DOC_ID WANT_SUBSTRING [WANT_NAMED_SUMMARY] [WANT_AUTHOR]: checks
# text contains WANT_SUBSTRING, latest version > spec_version_before, and latest version authors
# contains WANT_AUTHOR (kind/id, default session/ses-other).
check_doc_version_and_text() {
  local row="$1" doc_id="$2" want_sub="$3" want_summary="${4:-}" want_author="${5:-session/${session}}"
  get "/api/v1/artifacts/${doc_id}/text"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  if [[ -n "$want_sub" ]]; then
    local md
    md="$(jq -r '.markdown // ""' "$work/body")"
    if [[ "$md" != *"$want_sub"* ]]; then
      row_fail "$row" "$status" "ASSERT_TEXT" "document text lacks ${want_sub}"
      return 1
    fi
  fi

  get "/api/v1/artifacts/${doc_id}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local ver_after has_author named_flag got_summary
  ver_after="$(jq -r '(.versions // []) | (if length == 0 then 0 else .[-1].number end)' "$work/body")"
  if ((ver_after <= spec_version_before)); then
    row_fail "$row" "$status" "ASSERT_VERSION" "version=${ver_after}, want > ${spec_version_before}"
    return 1
  fi
  has_author="$(jq -r --arg k "${want_author%%/*}" --arg i "${want_author#*/}" \
    '(.versions[-1].authors // []) | any(.kind == $k and .id == $i)' "$work/body")"
  if [[ "$has_author" != "true" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "latest version authors=$(jq -c '.versions[-1].authors // []' "$work/body"), want ${want_author}"
    return 1
  fi
  if [[ -n "$want_summary" ]]; then
    named_flag="$(jq -r '.versions[-1].named // false' "$work/body")"
    got_summary="$(jq -r '.versions[-1].summary // ""' "$work/body")"
    if [[ "$named_flag" != "true" || "$got_summary" != "$want_summary" ]]; then
      row_fail "$row" "$status" "ASSERT_NAMED" "named=${named_flag} summary=${got_summary}, want true/${want_summary}"
      return 1
    fi
  fi
  return 0
}

# check_ask_reworded ROW ISSUE DOC_ID ASK_ID WANT_QUESTION: checks ask text/state, document text,
# and ask.edited event actor without requiring a new document version.
check_ask_reworded() {
  local row="$1" issue="$2" doc_id="$3" ask_id="$4" want_q="$5"
  get "/api/v1/asks/${ask_id}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_q got_state
  got_q="$(jq -r '.ask.question // ""' "$work/body")"
  got_state="$(jq -r '.ask.state // ""' "$work/body")"
  if [[ "$got_q" != "$want_q" || "$got_state" != "open" ]]; then
    row_fail "$row" "$status" "ASSERT_ASK" "question=${got_q} state=${got_state}"
    return 1
  fi
  get "/api/v1/artifacts/${doc_id}/text"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local md
  md="$(jq -r '.markdown // ""' "$work/body")"
  if [[ "$md" != *"$want_q"* ]]; then
    row_fail "$row" "$status" "ASSERT_TEXT" "document text lacks reworded question"
    return 1
  fi
  get "/api/v1/issues/${issue}/events?order=desc&limit=20"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_actor
  got_actor="$(jq -r --arg id "$ask_id" '[.[] | select(.type == "ask.edited" and .payload.id == $id)][0] | "\(.actor.kind // "")/\(.actor.id // "")"' "$work/body")"
  if [[ "$got_actor" != "session/${session}" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "ask.edited actor=${got_actor}, want session/${session}"
    return 1
  fi
  return 0
}

# check_ask_closed ROW DOC_ID ASK_ID WANT_KIND: checks ask state=resolved, resolution.kind,
# resolution.actor=ses-other, and document block state="resolved".
check_ask_closed() {
  local row="$1" doc_id="$2" ask_id="$3" want_kind="$4"
  get "/api/v1/asks/${ask_id}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_state got_kind got_actor
  got_state="$(jq -r '.ask.state // ""' "$work/body")"
  got_kind="$(jq -r '.ask.resolution.kind // ""' "$work/body")"
  got_actor="$(jq -r '"\(.ask.resolution.actor.kind // "")/\(.ask.resolution.actor.id // "")"' "$work/body")"
  if [[ "$got_state" != "resolved" || "$got_kind" != "$want_kind" ]]; then
    row_fail "$row" "$status" "ASSERT_ASK" "state=${got_state} kind=${got_kind}, want resolved/${want_kind}"
    return 1
  fi
  if [[ "$got_actor" != "session/${session}" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "resolution actor=${got_actor}, want session/${session}"
    return 1
  fi
  get "/api/v1/artifacts/${doc_id}/text"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local md
  md="$(jq -r '.markdown // ""' "$work/body")"
  if [[ "$md" != *'state="resolved"'* ]]; then
    row_fail "$row" "$status" "ASSERT_TEXT" "document ask block lacks state=\"resolved\""
    return 1
  fi
  return 0
}

# check_suggestion_decided ROW DOC_ID COMMENT_ID WANT_ACCEPTED [WANT_ACTOR]: verifies comment state
# and writer WANT_ACTOR (kind/id, default session/ses-other), and for accepted suggestions also
# verifies the replacement text and a new document version by that writer.
check_suggestion_decided() {
  local row="$1" doc_id="$2" comment_id="$3" want_accepted="$4" want_actor="${5:-session/${session}}"
  get "/api/v1/comments/${comment_id}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_resolved got_accepted got_actor
  got_resolved="$(jq -r '.comment.resolved // false' "$work/body")"
  got_accepted="$(jq -r '.comment.suggestion.accepted' "$work/body")"
  got_actor="$(jq -r '"\(.comment.resolved_by.kind // "")/\(.comment.resolved_by.id // "")"' "$work/body")"
  if [[ "$got_resolved" != "true" || "$got_accepted" != "$want_accepted" ]]; then
    row_fail "$row" "$status" "ASSERT_SUGGESTION" "resolved=${got_resolved} accepted=${got_accepted}, want true/${want_accepted}"
    return 1
  fi
  if [[ "$got_actor" != "$want_actor" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "resolved_by=${got_actor}, want ${want_actor}"
    return 1
  fi
  if [[ "$want_accepted" == "true" ]]; then
    check_doc_version_and_text "$row" "$doc_id" "Beta accepted sentence." "" "$want_actor" || return 1
  else
    get "/api/v1/artifacts/${doc_id}/text"
    if [[ "$status" != "200" ]]; then
      row_fail_http "$row"
      return 1
    fi
    local md
    md="$(jq -r '.markdown // ""' "$work/body")"
    if [[ "$md" != *"Alpha marker sentence."* ]]; then
      row_fail "$row" "$status" "ASSERT_TEXT" "rejected suggestion changed document text"
      return 1
    fi
  fi
  return 0
}

run_spec_for_doc() {
  local doc_key="$1"
  local row rc upload_file new_text new_q

  # --- /api/v1 rows ---

  # 1. v1 upload via CLI with --force and token from dispatch doc-read
  row="v1-${doc_key}-upload"
  make_spec_fixture "$doc_key" 0 0
  read_spec_token "$tree_child" "$spec_doc_name"
  upload_file="$work/${row}.md"
  new_text="Uploaded v1 body of ${spec_doc_name} by ${session}."
  printf '%s\n' "$new_text" >"$upload_file"
  rc=0
  cli artifact --issue "$tree_child" --name "$spec_doc_name" --path "$upload_file" --force \
    --precondition-json "$(jq -cn --arg t "$spec_doc_token" '{document: $t}')" >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "$new_text"; then
    row_pass "$row"
  fi

  # 2. v1 edit via CLI dispatch doc-edit (POST /api/v1/artifacts/{id}/edits)
  row="v1-${doc_key}-edit"
  make_spec_fixture "$doc_key" 0 0
  new_text="Edited v1 body of ${spec_doc_name} by ${session}."
  rc=0
  cli doc-edit --issue "$tree_child" --artifact "$spec_doc_slug" \
    --ops-json "$(jq -cn --arg w "$new_text" '[{op: "replace", find: "Alpha marker sentence.", with: $w}]')" \
    >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "$new_text"; then
    row_pass "$row"
  fi

  # 3. v1 edit by slug (POST /api/v1/issues/{key}/artifacts/{slug}/edits)
  row="v1-${doc_key}-edit-by-slug"
  make_spec_fixture "$doc_key" 0 0
  new_text="Edited v1 by slug of ${spec_doc_name} by ${session}."
  send POST "/api/v1/issues/${tree_child}/artifacts/${spec_doc_slug}/edits" "$(jq -cn \
    --arg w "$new_text" --argjson a "$(actor_json)" \
    '{ops: [{op: "replace", find: "Alpha marker sentence.", with: $w}], actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "$new_text"; then
    row_pass "$row"
  fi

  # 4. v1 named version by id (POST /api/v1/artifacts/{id}/versions)
  row="v1-${doc_key}-named-version"
  make_spec_fixture "$doc_key" 0 0
  send POST "/api/v1/artifacts/${spec_doc_id}/versions" "$(jq -cn --argjson a "$(actor_json)" \
    '{summary: "Named v1 version by ses-other", actor: $a}')"
  if [[ "$status" != "201" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "" "Named v1 version by ses-other"; then
    row_pass "$row"
  fi

  # 5. v1 named version by slug (POST /api/v1/issues/{key}/artifacts/{slug}/versions)
  row="v1-${doc_key}-named-version-by-slug"
  make_spec_fixture "$doc_key" 0 0
  send POST "/api/v1/issues/${tree_child}/artifacts/${spec_doc_slug}/versions" "$(jq -cn --argjson a "$(actor_json)" \
    '{summary: "Named v1 slug version by ses-other", actor: $a}')"
  if [[ "$status" != "201" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "" "Named v1 slug version by ses-other"; then
    row_pass "$row"
  fi

  # 6. v1 edit-ask via CLI on ses-other's own block ask
  row="v1-${doc_key}-edit-ask"
  make_spec_fixture "$doc_key" 1 0
  new_q="Reworded v1 question for ${spec_doc_name}?"
  rc=0
  cli edit-ask --ask "$spec_ask_id" --question "$new_q" >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_ask_reworded "$row" "$tree_child" "$spec_doc_id" "$spec_ask_id" "$new_q"; then
    row_pass "$row"
  fi

  # 7. v1 resolve-ask (kind resolved) via CLI
  row="v1-${doc_key}-resolve-ask"
  make_spec_fixture "$doc_key" 1 0
  rc=0
  cli resolve-ask --ask "$spec_ask_id" --kind resolved --reason "Resolved in v1 test." \
    >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_ask_closed "$row" "$spec_doc_id" "$spec_ask_id" "resolved"; then
    row_pass "$row"
  fi

  # 8. v1 resolve-ask (kind retracted) via CLI
  row="v1-${doc_key}-retract-ask"
  make_spec_fixture "$doc_key" 1 0
  rc=0
  cli resolve-ask --ask "$spec_ask_id" --kind retracted --reason "Retracted in v1 test." \
    >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_ask_closed "$row" "$spec_doc_id" "$spec_ask_id" "retracted"; then
    row_pass "$row"
  fi

  # 9. v1 accept suggestion
  row="v1-${doc_key}-accept-suggestion"
  make_spec_fixture "$doc_key" 0 1
  send POST "/api/v1/comments/${spec_comment_id}/accept" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "true"; then
    row_pass "$row"
  fi

  # 10. v1 reject suggestion
  row="v1-${doc_key}-reject-suggestion"
  make_spec_fixture "$doc_key" 0 1
  send POST "/api/v1/comments/${spec_comment_id}/reject" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "false"; then
    row_pass "$row"
  fi

  # --- /api/v2 rows (raw calls) ---

  # 11. v2 upload with precondition token from dispatch doc-read
  row="v2-${doc_key}-upload"
  make_spec_fixture "$doc_key" 0 0
  read_spec_token "$tree_child" "$spec_doc_name"
  new_text="Uploaded v2 body of ${spec_doc_name} by ${session}."
  send POST "/api/v2/issues/${tree_child}/artifacts" "$(jq -cn \
    --arg n "$spec_doc_name" --arg c "$new_text" --arg t "$spec_doc_token" --argjson a "$(actor_json)" \
    '{name: $n, content: $c, precondition: {document: $t}, actor: $a}')"
  if [[ "$status" != "201" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "$new_text"; then
    row_pass "$row"
  fi

  # 12. v2 edit
  row="v2-${doc_key}-edit"
  make_spec_fixture "$doc_key" 0 0
  new_text="Edited v2 body of ${spec_doc_name} by ${session}."
  send POST "/api/v2/artifacts/${spec_doc_id}/edits" "$(jq -cn \
    --arg w "$new_text" --argjson a "$(actor_json)" \
    '{ops: [{op: "replace", find: "Alpha marker sentence.", with: $w}], actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "$new_text"; then
    row_pass "$row"
  fi

  # 13. v2 named version
  row="v2-${doc_key}-named-version"
  make_spec_fixture "$doc_key" 0 0
  send POST "/api/v2/artifacts/${spec_doc_id}/versions" "$(jq -cn --argjson a "$(actor_json)" \
    '{summary: "Named v2 version by ses-other", actor: $a}')"
  if [[ "$status" != "201" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "" "Named v2 version by ses-other"; then
    row_pass "$row"
  fi

  # 14. v2 edit-ask on ses-other's own block ask
  row="v2-${doc_key}-edit-ask"
  make_spec_fixture "$doc_key" 1 0
  new_q="Reworded v2 question for ${spec_doc_name}?"
  send PATCH "/api/v2/asks/${spec_ask_id}" "$(jq -cn --arg q "$new_q" --argjson a "$(actor_json)" \
    '{question: $q, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_ask_reworded "$row" "$tree_child" "$spec_doc_id" "$spec_ask_id" "$new_q"; then
    row_pass "$row"
  fi

  # 15. v2 resolve-ask (state resolved)
  row="v2-${doc_key}-resolve-ask"
  make_spec_fixture "$doc_key" 1 0
  send PUT "/api/v2/asks/${spec_ask_id}/state" "$(jq -cn --argjson a "$(actor_json)" \
    '{state: "resolved", reason: "Resolved in v2 test.", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_ask_closed "$row" "$spec_doc_id" "$spec_ask_id" "resolved"; then
    row_pass "$row"
  fi

  # 16. v2 retract-ask (state retracted)
  row="v2-${doc_key}-retract-ask"
  make_spec_fixture "$doc_key" 1 0
  send PUT "/api/v2/asks/${spec_ask_id}/state" "$(jq -cn --argjson a "$(actor_json)" \
    '{state: "retracted", reason: "Retracted in v2 test.", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_ask_closed "$row" "$spec_doc_id" "$spec_ask_id" "retracted"; then
    row_pass "$row"
  fi

  # 17. v2 accept suggestion
  row="v2-${doc_key}-accept-suggestion"
  make_spec_fixture "$doc_key" 0 1
  send PUT "/api/v2/comments/${spec_comment_id}/state" "$(jq -cn --argjson a "$(actor_json)" \
    '{state: "accepted", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "true"; then
    row_pass "$row"
  fi

  # 18. v2 reject suggestion
  row="v2-${doc_key}-reject-suggestion"
  make_spec_fixture "$doc_key" 0 1
  send PUT "/api/v2/comments/${spec_comment_id}/state" "$(jq -cn --argjson a "$(actor_json)" \
    '{state: "rejected", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "false"; then
    row_pass "$row"
  fi
}

run_spec_inventory() {
  local row="spec-inventory"

  # Routes excluded because their 51af16d8 descriptions only mention the refusal to explain that
  # role-holder publication marks the project; they write no document.
  local -A excluded_routes=(
    ['route_api_v1_issues_{key}_role-holders+put.go']="writes no document"
    ['route_api_v2_issues_{key}_role-holder-set+put.go']="writes no document"
  )

  # Routes driven by the `close` and `tree` sections of this driver.
  local -A other_section_routes=(
    ['route_api_v1_issues+post.go']="tree/create-under-root"
    ['route_api_v2_issues+post.go']="tree/create-under-root"
    ['route_api_v1_issues_{key}+patch.go']="close,tree"
    ['route_api_v2_issues_{key}+patch.go']="close"
    ['route_api_v1_issues_{key}_status-change+post.go']="close,tree"
  )

  # Routes driven by rows of this `spec` section, mapped to space-separated row names.
  local -A spec_routes=(
    ['route_api_v1_issues_{key}_artifacts+post.go']="v1-spec-upload v1-verification-upload"
    ['route_api_v1_artifacts_{id}_edits+post.go']="v1-spec-edit v1-verification-edit"
    ['route_api_v1_issues_{key}_artifacts_{slug}_edits+post.go']="v1-spec-edit-by-slug v1-verification-edit-by-slug"
    ['route_api_v1_artifacts_{id}_versions+post.go']="v1-spec-named-version v1-verification-named-version"
    ['route_api_v1_issues_{key}_artifacts_{slug}_versions+post.go']="v1-spec-named-version-by-slug v1-verification-named-version-by-slug"
    ['route_api_v1_asks_{id}+patch.go']="v1-spec-edit-ask v1-verification-edit-ask"
    ['route_api_v1_asks_{id}_resolve+post.go']="v1-spec-resolve-ask v1-spec-retract-ask v1-verification-resolve-ask v1-verification-retract-ask"
    ['route_api_v1_comments_{id}_accept+post.go']="v1-spec-accept-suggestion v1-verification-accept-suggestion"
    ['route_api_v1_comments_{id}_reject+post.go']="v1-spec-reject-suggestion v1-verification-reject-suggestion"
    ['route_api_v2_issues_{key}_artifacts+post.go']="v2-spec-upload v2-verification-upload"
    ['route_api_v2_artifacts_{id}_edits+post.go']="v2-spec-edit v2-verification-edit"
    ['route_api_v2_artifacts_{id}_versions+post.go']="v2-spec-named-version v2-verification-named-version"
    ['route_api_v2_asks_{id}+patch.go']="v2-spec-edit-ask v2-verification-edit-ask"
    ['route_api_v2_asks_{id}_state+put.go']="v2-spec-resolve-ask v2-spec-retract-ask v2-verification-resolve-ask v2-verification-retract-ask"
    ['route_api_v2_comments_{id}_state+put.go']="v2-spec-accept-suggestion v2-spec-reject-suggestion v2-verification-accept-suggestion v2-verification-reject-suggestion"
  )

  local -a found_lines=()
  git -C "$head_tree" grep -l -E 'DOCUMENT_WRITER_NOT_ARCHITECT|specWriterNotArchitectRefusal' "$base_commit" \
    -- 'packages/envoy/internal/dispatch/api/route_*.go' >"$work/spec-routes.txt" 2>"$work/spec-routes.err" ||
    fixture_fail "git grep base spec-writer routes in ${head_tree}" "$(<"$work/spec-routes.err")"
  mapfile -t found_lines <"$work/spec-routes.txt"
  ((${#found_lines[@]} > 0)) || fixture_fail "git grep base spec-writer routes" "matched 0 routes"

  local -a inventory=()
  local line route
  for line in "${found_lines[@]}"; do
    inventory+=("${line##*/}")
  done
  # Suggestion accept/reject/state check specWriter inside the handler rather than naming it in the route file.
  inventory+=(
    'route_api_v1_comments_{id}_accept+post.go'
    'route_api_v1_comments_{id}_reject+post.go'
    'route_api_v2_comments_{id}_state+put.go'
  )

  local -a uncovered=()
  local -a failed_routes=()
  local -A seen=()
  for route in "${inventory[@]}"; do
    [[ -z "${seen[$route]:-}" ]] || continue
    seen["$route"]=1
    if [[ -n "${excluded_routes[$route]:-}" ]]; then
      continue
    elif [[ -n "${other_section_routes[$route]:-}" ]]; then
      continue
    elif [[ -n "${spec_routes[$route]:-}" ]]; then
      local rname route_ok=1
      for rname in ${spec_routes[$route]}; do
        if [[ "${row_status[$rname]:-missing}" != "pass" ]]; then
          route_ok=0
          break
        fi
      done
      if ((route_ok == 0)); then
        failed_routes+=("$route")
      fi
    else
      uncovered+=("$route")
    fi
  done

  if ((${#uncovered[@]} > 0)); then
    row_fail "$row" "inventory" "UNCOVERED_ROUTE" "routes neither driven nor excluded: ${uncovered[*]}"
    return
  fi
  if ((${#failed_routes[@]} > 0)); then
    row_fail "$row" "inventory" "MEMBER_FAILED" "${#failed_routes[@]} spec-driven routes had failing rows: ${failed_routes[*]}"
    return
  fi
  row_pass "$row"
}

run_spec() {
  run_spec_for_doc "spec"
  run_spec_for_doc "verification"
  run_spec_inventory
}

# --- section: tree -------------------------------------------------------------------------------

issue_states=""

# read_issue_states KEY...: each KEY's status, parent and last_seq as GET /api/v1/issues/{key}
# answers them, one KEY a line, into issue_states.
read_issue_states() {
  local key
  issue_states=""
  for key in "$@"; do
    get "/api/v1/issues/${key}"
    fixture_want_status 200 "read ${key}"
    issue_states+="$(jq -r '"\(.key) \(.status) \(.parent // "-") \(.last_seq)"' "$work/body")"$'\n'
  done
}

# kept_unchanged ROW CODE SCOPE BEFORE KEY...: the last answer is 403 CODE, under a challenge for
# SCOPE where SCOPE is not empty (a broker token's answer leaves no headers here), and each KEY reads
# as BEFORE (read_issue_states), so the refusal wrote nothing. Returns 0, or 1 after recording
# row_fail.
kept_unchanged() {
  local row="$1" code="$2" scope="$3" before="$4" answered="$status"
  shift 4
  if [[ -n "$scope" ]]; then
    kept_refused "$row" 403 "$code" "$scope" || return 1
  else
    kept_refused "$row" 403 "$code" || return 1
  fi
  read_issue_states "$@"
  if [[ "$issue_states" != "$before" ]]; then
    row_fail "$row" "$answered" "REFUSAL_WROTE" "the refused write moved ${before} to ${issue_states}"
    return 1
  fi
}

# detach_refused ROW BEFORE KEY...: the last answer refuses ses-other's detach 403
# DETACH_NOT_PERMITTED under a challenge for person, and each KEY reads as BEFORE
# (read_issue_states), so the refusal wrote nothing. Records ROW.
detach_refused() {
  local row="$1" before="$2"
  shift 2
  if kept_unchanged "$row" DETACH_NOT_PERMITTED person "$before" "$@"; then
    row_pass "$row"
  fi
}

run_tree() {
  mint_session_token architect "$architect_session"

  # 1. create an issue under the root (v1 and v2)
  local row="create-under-root"
  make_tree 1
  send POST "/api/v1/issues" "$(jq -cn --arg p "$project" --arg parent "$tree_root" --argjson a "$(actor_json)" \
    '{project: $p, title: "Child created under root (v1)", parent: $parent, force: true, actor: $a}')"
  if [[ "$status" != "201" ]]; then
    row_fail_http "$row"
  else
    local created_v1
    created_v1="$(jq -er '.key' "$work/body")"
    send POST "/api/v2/issues" "$(jq -cn --arg p "$project" --arg parent "$tree_root" --argjson a "$(actor_json)" \
      '{project: $p, title: "Child created under root (v2)", parent: $parent, force: true, actor: $a}')"
    if [[ "$status" != "201" ]]; then
      row_fail_http "$row"
    else
      local created_v2
      created_v2="$(jq -er '.key' "$work/body")"
      if check_issue_fields "$row" "$created_v1" "$tree_root" '[]' "triage" "issue.created" &&
         check_issue_fields "$row" "$created_v2" "$tree_root" '[]' "triage" "issue.created"; then
        row_pass "$row"
      fi
    fi
  fi

  # 2. move an unlabelled root of the project under the root: refused, since an agent session takes
  # work in only as the proven architect of the tree it moves the work into
  row="move-unlabelled-under-root"
  make_tree 1
  make_issue
  read_issue_states "$plain_issue" "$tree_root"
  local before_move="$issue_states"
  send PATCH "/api/v1/issues/${plain_issue}" "$(jq -cn --arg parent "$tree_root" --argjson a "$(actor_json)" \
    '{parent: $parent, actor: $a}')"
  detach_refused "$row" "$before_move" "$plain_issue" "$tree_root"

  # 3. move a child under another child of the same tree: refused, as above
  row="move-child-under-sibling"
  make_tree 2
  read_issue_states "$tree_root" "$tree_child" "$tree_child2"
  before_move="$issue_states"
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --arg parent "$tree_child2" --argjson a "$(actor_json)" \
    '{parent: $parent, actor: $a}')"
  detach_refused "$row" "$before_move" "$tree_root" "$tree_child" "$tree_child2"

  # 3a. the root's architect, on its broker token, takes an unlabelled root of the project in
  row="architect-takes-in"
  make_tree 1
  make_issue
  request broker:architect PATCH "/api/v1/issues/${plain_issue}" "$(jq -cn --arg parent "$tree_root" '{parent: $parent}')"
  if kept_admitted "$row" 200 &&
     kept_holds "$row" "/api/v1/issues/${plain_issue}" '.parent == $p' --arg p "$tree_root" &&
     check_latest_event_actor "$row" "$plain_issue" "issue.updated" "$architect_session"; then
    row_pass "$row"
  fi

  # 3b. the architect gives its child away under another root: refused, and nothing moves
  row="architect-gives-away"
  make_tree 1
  make_issue
  read_issue_states "$tree_root" "$tree_child" "$plain_issue"
  before_move="$issue_states"
  request broker:architect PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --arg parent "$plain_issue" '{parent: $parent}')"
  if kept_unchanged "$row" DETACH_NOT_PERMITTED "" "$before_move" "$tree_root" "$tree_child" "$plain_issue"; then
    row_pass "$row"
  fi

  # 4. move a child out to no parent: refused, since an agent session detaches no work
  row="move-child-to-root"
  make_tree 1
  read_issue_states "$tree_root" "$tree_child"
  local before_detach="$issue_states"
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" \
    '{parent: null, actor: $a}')"
  detach_refused "$row" "$before_detach" "$tree_root" "$tree_child"

  # 5. take the label `legion` off the root: refused to ses-other and to the architect, the label kept
  row="remove-legion-label"
  make_tree 1
  read_issue_states "$tree_root"
  local before_label="$issue_states"
  send PATCH "/api/v1/issues/${tree_root}" "$(jq -cn --argjson a "$(actor_json)" \
    '{labels: [], actor: $a}')"
  if kept_unchanged "$row" LEGION_LABEL_NOT_PERMITTED person "$before_label" "$tree_root"; then
    request broker:architect PATCH "/api/v1/issues/${tree_root}" '{"labels":[]}'
    if kept_unchanged "$row" LEGION_LABEL_NOT_PERMITTED "" "$before_label" "$tree_root" &&
       kept_holds "$row" "/api/v1/issues/${tree_root}" '.labels == ["legion"]'; then
      row_pass "$row"
    fi
  fi

  # 5a. a person takes the label off
  row="remove-legion-label-person"
  make_tree 1
  person_send PATCH "/api/v1/issues/${tree_root}" '{"labels":[]}'
  if kept_admitted "$row" 200 && kept_holds "$row" "/api/v1/issues/${tree_root}" '.labels == []'; then
    row_pass "$row"
  fi

  # 6. close the root with unlink_children: refused, nothing closed and nothing unlinked
  row="close-root-unlink-children"
  make_tree 1
  read_issue_states "$tree_root" "$tree_child"
  before_detach="$issue_states"
  send POST "/api/v1/issues/${tree_root}/status-change" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", unlink_children: true, actor: $a}')"
  detach_refused "$row" "$before_detach" "$tree_root" "$tree_child"

  row="close-root-unlink-children-dry-run"
  make_tree 1
  read_issue_states "$tree_root" "$tree_child"
  before_detach="$issue_states"
  send POST "/api/v1/issues/${tree_root}/status-change" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", unlink_children: true, dry_run: true, actor: $a}')"
  detach_refused "$row" "$before_detach" "$tree_root" "$tree_child"
}

# --- section: person-scope -----------------------------------------------------------------------

rename_doc_id=""
rename_doc_slug=""

# make_rename_fixture: a fresh unmarked tree whose child holds alice's document notes.md, whose
# title a rename corrects. Sets rename_doc_id and rename_doc_slug.
make_rename_fixture() {
  make_unmarked_tree 1
  person_send POST "/api/v1/issues/${tree_child}/artifacts" "$(jq -cn --arg c "Notes of tree ${tree_seq}." \
    '{name: "notes.md", content: $c}')"
  fixture_want_status 201 "upload notes.md on ${tree_child}"
  rename_doc_id="$(jq -er '.artifact.id' "$work/body")" || fixture_fail "read notes.md id" "$(body)"
  rename_doc_slug="$(jq -er '.artifact.slug' "$work/body")" || fixture_fail "read notes.md slug" "$(body)"
}

# make_resolved_thread_fixture: a fresh unmarked tree whose child holds one comment thread root of
# alice's, which alice resolved. Sets spec_comment_id.
make_resolved_thread_fixture() {
  make_unmarked_tree 1
  person_send POST "/api/v1/issues/${tree_child}/comments" \
    "$(jq -cn --arg b "A thread of tree ${tree_seq} to reopen." '{body: $b}')"
  fixture_want_status 201 "create a comment thread on ${tree_child}"
  spec_comment_id="$(jq -er '.id' "$work/body")" || fixture_fail "read the thread's id" "$(body)"
  person_send POST "/api/v1/comments/${spec_comment_id}/resolve" '{}'
  fixture_want_status 200 "alice resolves thread ${spec_comment_id}"
}

# check_renamed ROW WANT_NAME WANT_ACTOR: the rename fixture's document reads WANT_NAME under the
# slug it had, and its newest artifact.renamed event records WANT_ACTOR (kind/id).
check_renamed() {
  local row="$1" want_name="$2" want_actor="$3" got
  get "/api/v1/artifacts/${rename_doc_id}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  got="$(jq -r '"\(.name)|\(.slug)"' "$work/body")"
  if [[ "$got" != "${want_name}|${rename_doc_slug}" ]]; then
    row_fail "$row" "$status" "ASSERT_NAME" "name|slug=${got}, want ${want_name}|${rename_doc_slug}"
    return 1
  fi
  check_event_actor "$row" "$tree_child" "artifact.renamed" "$rename_doc_id" "$want_actor"
}

# check_reopened ROW WANT_ACTOR: the thread fixture reads open with no resolver, and its newest
# comment.reopened event records WANT_ACTOR (kind/id).
check_reopened() {
  local row="$1" want_actor="$2" got
  get "/api/v1/comments/${spec_comment_id}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  got="$(jq -c '{resolved: .comment.resolved, resolved_by: .comment.resolved_by}' "$work/body")"
  if [[ "$got" != '{"resolved":false,"resolved_by":null}' ]]; then
    row_fail "$row" "$status" "ASSERT_REOPENED" "thread ${got}, want open with no resolver"
    return 1
  fi
  check_event_actor "$row" "$tree_child" "comment.reopened" "$spec_comment_id" "$want_actor"
}

# person_scope_rename ROW AS VERSION WANT_ACTOR: AS corrects a fresh document's title with PATCH
# /api/VERSION/artifacts/{id} (send_as_writer), and the read-back records WANT_ACTOR.
person_scope_rename() {
  local row="$1" as="$2" version="$3" want_actor="$4" name
  make_rename_fixture
  name="Renamed notes ${tree_seq}"
  send_as_writer "$as" PATCH "/api/${version}/artifacts/${rename_doc_id}" "$(jq -cn --arg n "$name" '{name: $n}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_renamed "$row" "$name" "$want_actor"; then
    row_pass "$row"
  fi
}

# person_scope_decide ROW AS VERSION ACCEPTED WANT_ACTOR: AS accepts (ACCEPTED true) or rejects
# (false) a fresh undecided suggestion of alice's with POST /api/v1/comments/{id}/accept or /reject,
# or with PUT /api/v2/comments/{id}/state, and the read-back records WANT_ACTOR.
person_scope_decide() {
  local row="$1" as="$2" version="$3" accepted="$4" want_actor="$5" verb="reject" state="rejected"
  if [[ "$accepted" == "true" ]]; then
    verb="accept"
    state="accepted"
  fi
  make_spec_fixture spec 0 1 0
  if [[ "$version" == "v1" ]]; then
    send_as_writer "$as" POST "/api/v1/comments/${spec_comment_id}/${verb}" '{}'
  else
    send_as_writer "$as" PUT "/api/v2/comments/${spec_comment_id}/state" "$(jq -cn --arg s "$state" '{state: $s}')"
  fi
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "$accepted" "$want_actor"; then
    row_pass "$row"
  fi
}

# person_scope_decide_cli ROW VERB ACCEPTED: `dispatch VERB-suggestion --comment <id>`, in its
# literal form, accepts (VERB accept, ACCEPTED true) or rejects a fresh undecided suggestion, and the
# read-back records ses-other.
person_scope_decide_cli() {
  local row="$1" verb="$2" accepted="$3" rc=0
  make_spec_fixture spec 0 1 0
  cli_literal "dispatch ${verb}-suggestion --comment ${spec_comment_id}" || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "$accepted"; then
    row_pass "$row"
  fi
}

# person_scope_reopen ROW AS VERSION WANT_ACTOR: AS reopens a fresh resolved thread root with POST
# /api/v1/comments/{id}/reopen or PUT /api/v2/comments/{id}/state {state: open}, and the read-back
# records WANT_ACTOR.
person_scope_reopen() {
  local row="$1" as="$2" version="$3" want_actor="$4"
  make_resolved_thread_fixture
  if [[ "$version" == "v1" ]]; then
    send_as_writer "$as" POST "/api/v1/comments/${spec_comment_id}/reopen" '{}'
  else
    send_as_writer "$as" PUT "/api/v2/comments/${spec_comment_id}/state" '{"state":"open"}'
  fi
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_reopened "$row" "$want_actor"; then
    row_pass "$row"
  fi
}

run_person_scope() {
  local row rc name me="session/${session}" alice_writer="user/${dev_login}"

  # The shared bearer naming ses-other: the raw rows and the four commands.
  person_scope_rename rename-v1 agent v1 "$me"
  person_scope_rename rename-v2 agent v2 "$me"

  row="rename-cli"
  make_rename_fixture
  name="Renamed notes ${tree_seq}"
  rc=0
  cli_literal "dispatch artifact-rename --issue ${tree_child} --artifact ${rename_doc_slug} --name '${name}'" || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_renamed "$row" "$name" "$me"; then
    row_pass "$row"
  fi

  person_scope_decide accept-v1 agent v1 true "$me"
  person_scope_decide reject-v1 agent v1 false "$me"
  person_scope_decide accept-v2 agent v2 true "$me"
  person_scope_decide reject-v2 agent v2 false "$me"
  person_scope_decide_cli accept-cli accept true
  person_scope_decide_cli reject-cli reject false

  person_scope_reopen reopen-v1 agent v1 "$me"
  person_scope_reopen reopen-v2 agent v2 "$me"

  row="reopen-cli"
  make_resolved_thread_fixture
  rc=0
  cli_literal "dispatch reopen-comment --comment ${spec_comment_id}" || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_reopened "$row" "$me"; then
    row_pass "$row"
  fi

  # alice's own personal token, holding the person scope and naming no actor: each raw row again,
  # each recording alice.
  mint_personal_token person '["person"]'
  request bearer:person GET "/api/v1/whoami"
  if check_whoami person-token-whoami '["person"]' ""; then
    row_pass person-token-whoami
  fi
  person_scope_rename person-token-rename-v1 bearer:person v1 "$alice_writer"
  person_scope_rename person-token-rename-v2 bearer:person v2 "$alice_writer"
  person_scope_decide person-token-accept-v1 bearer:person v1 true "$alice_writer"
  person_scope_decide person-token-reject-v1 bearer:person v1 false "$alice_writer"
  person_scope_decide person-token-accept-v2 bearer:person v2 true "$alice_writer"
  person_scope_decide person-token-reject-v2 bearer:person v2 false "$alice_writer"
  person_scope_reopen person-token-reopen-v1 bearer:person v1 "$alice_writer"
  person_scope_reopen person-token-reopen-v2 bearer:person v2 "$alice_writer"
}

# --- section: own-post ---------------------------------------------------------------------------

readonly broker_session="ses-own-broker"
readonly intruder_session="ses-intruder"

# The session each credential of own-post writes as.
declare -A own_session=(
  [token]="$session"
  [personal]="ses-own-personal"
  [personal-person]="ses-own-person"
  [broker]="$broker_session"
)

# own_cli CRED ARGS...: the real CLI as CRED's session on CRED's own credential: the shared bearer
# (token), one of alice's personal tokens (personal, personal-person) or the broker token (broker).
own_cli() {
  local cred="$1"
  shift
  case "$cred" in
    token) cli "$@" ;;
    broker) cli_broker "$@" ;;
    *) cli_as "${own_session[$cred]}" "$(<"$work/token.${cred}")" "$@" ;;
  esac
}

# post_path KIND ID: the /api/v1 read of the comment or issue message ID.
post_path() {
  if [[ "$1" == "comment" ]]; then
    printf '/api/v1/comments/%s' "$2"
  else
    printf '/api/v1/messages/%s' "$2"
  fi
}

# check_own_post ROW KIND ID OP CRED CORRECTED: the KIND (comment or message) ID reads edited to
# CORRECTED (OP edit) or deleted by CRED's session (OP delete), under the author Dispatch stored for
# CRED's post: its session, with alice as its owner for every credential but the shared bearer,
# which acts for no person.
check_own_post() {
  local row="$1" kind="$2" id="$3" op="$4" cred="$5" corrected="$6" owner="null" got want
  [[ "$cred" == "token" ]] || owner="\"${dev_login}\""
  get "$(post_path "$kind" "$id")"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  got="$(jq -c --arg k "$kind" '.[$k].author | {kind, id, owner}' "$work/body")"
  want="$(jq -cn --arg s "${own_session[$cred]}" --argjson o "$owner" '{kind: "session", id: $s, owner: $o}')"
  if [[ "$got" != "$want" ]]; then
    row_fail "$row" "$status" "ASSERT_AUTHOR" "${kind} ${id} author ${got}, want ${want}"
    return 1
  fi
  if [[ "$op" == "edit" ]]; then
    got="$(jq -c --arg k "$kind" '.[$k] | {body, edited: (.edited_at != null), deleted: (.deleted_at != null)}' "$work/body")"
    want="$(jq -cn --arg b "$corrected" '{body: $b, edited: true, deleted: false}')"
  else
    got="$(jq -c --arg k "$kind" '.[$k] | {deleted: (.deleted_at != null), deleted_by: "\(.deleted_by.kind // "")/\(.deleted_by.id // "")"}' "$work/body")"
    want="$(jq -cn --arg s "session/${own_session[$cred]}" '{deleted: true, deleted_by: $s}')"
  fi
  if [[ "$got" != "$want" ]]; then
    row_fail "$row" "$status" "ASSERT_${op^^}" "${kind} ${id} reads ${got}, want ${want}"
    return 1
  fi
}

# own_post_row CRED KIND OP: CRED's session posts a KIND (comment or message) on a fresh issue with
# `dispatch KIND`, then edits it with `dispatch edit-KIND` (OP edit) or deletes it with `dispatch
# delete-KIND` (OP delete), each on CRED's own credential (own_cli). Each command must exit 0, and
# the read-back must show the correction under the stored author (check_own_post).
own_post_row() {
  local cred="$1" kind="$2" op="$3" row="$1-$3-$2" rc=0 id corrected
  make_issue
  own_cli "$cred" "$kind" --issue "$plain_issue" --body "A ${kind} ${own_session[$cred]} posts." \
    >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
    return
  fi
  id="$(sed -n "s/^Posted ${kind} \([0-9a-f-]*\).*/\1/p" "$work/out")"
  if [[ -z "$id" ]]; then
    row_fail "$row" "exit=0" "ASSERT_POSTED" "dispatch ${kind} printed no id: $(sanitize_line <"$work/out")"
    return
  fi
  corrected="The ${kind} ${own_session[$cred]} corrected."
  if [[ "$op" == "edit" ]]; then
    own_cli "$cred" "edit-${kind}" "--${kind}" "$id" --body "$corrected" >"$work/out" 2>&1 || rc=$?
  else
    own_cli "$cred" "delete-${kind}" "--${kind}" "$id" >"$work/out" 2>&1 || rc=$?
  fi
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_own_post "$row" "$kind" "$id" "$op" "$cred" "$corrected"; then
    row_pass "$row"
  fi
}

# not_author_row KIND OP VIA: ses-other posts a KIND (comment or message) on a fresh issue on the
# shared bearer; then ses-intruder, on the same bearer, edits it (OP edit) or deletes it (OP delete)
# through VIA: PATCH or DELETE on /api/v1 or /api/v2, or the command (cli). The answer must be 403
# NOT_AUTHOR whose message names both sessions - the recorded author and the compared writer - and
# the post must read as ses-other wrote it.
not_author_row() {
  local kind="$1" op="$2" via="$3" row="not-author-$2-$1-$3" rc=0 id text answered original got
  make_issue
  original="A ${kind} ${session} posts."
  send POST "/api/v1/issues/${plain_issue}/${kind}s" "$(jq -cn --arg b "$original" --argjson a "$(actor_json)" \
    '{body: $b, actor: $a}')"
  fixture_want_status 201 "post a ${kind} as ${session} on ${plain_issue}"
  id="$(jq -er '.id' "$work/body")" || fixture_fail "read the ${kind}'s id" "$(body)"

  if [[ "$via" == "cli" ]]; then
    if [[ "$op" == "edit" ]]; then
      cli_as "$intruder_session" "$token" "edit-${kind}" "--${kind}" "$id" --body "Intruded." >"$work/out" 2>&1 || rc=$?
    else
      cli_as "$intruder_session" "$token" "delete-${kind}" "--${kind}" "$id" >"$work/out" 2>&1 || rc=$?
    fi
    text="$(sanitize_line <"$work/out")"
    answered="exit=${rc}"
    if ((rc == 0)) || [[ "$text" != *NOT_AUTHOR* ]]; then
      row_fail_cli "$row" "$rc"
      return
    fi
  else
    if [[ "$op" == "edit" ]]; then
      send PATCH "/api/${via}/${kind}s/${id}" "$(jq -cn --argjson a "$(actor_json "$intruder_session")" \
        '{body: "Intruded.", actor: $a}')"
    else
      send DELETE "/api/${via}/${kind}s/${id}" "$(jq -cn --argjson a "$(actor_json "$intruder_session")" '{actor: $a}')"
    fi
    if [[ "$status" != "403" || "$(api_code)" != "NOT_AUTHOR" ]]; then
      row_fail_http "$row"
      return
    fi
    text="$(api_error)"
    answered="$status"
  fi
  if [[ "$text" != *"$session"* || "$text" != *"$intruder_session"* ]]; then
    row_fail "$row" "$answered" "NOT_AUTHOR" "the message must name the recorded author ${session} and the compared writer ${intruder_session}: ${text}"
    return
  fi

  get "$(post_path "$kind" "$id")"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return
  fi
  got="$(jq -c --arg k "$kind" '.[$k] | {body, edited_at, deleted_at}' "$work/body")"
  if [[ "$got" != "$(jq -cn --arg b "$original" '{body: $b, edited_at: null, deleted_at: null}')" ]]; then
    row_fail "$row" "$status" "ASSERT_UNCHANGED" "the refused ${op} changed the ${kind}: ${got}"
    return
  fi
  row_pass "$row"
}

run_own_post() {
  local cred kind op via

  # The three credentials of alice's beside the shared bearer, each read back through whoami.
  mint_personal_token personal '[]'
  request bearer:personal GET "/api/v1/whoami"
  if check_whoami personal-whoami '[]' ""; then
    row_pass personal-whoami
  fi
  mint_personal_token personal-person '["person"]'
  request bearer:personal-person GET "/api/v1/whoami"
  if check_whoami personal-person-whoami '["person"]' ""; then
    row_pass personal-person-whoami
  fi
  bun "$script_dir/broker-session.ts" mint "$work/broker.key" "$broker_session" "$dev_login" "$project" \
    >"$work/broker.token" 2>"$work/curl" || fixture_fail "mint a broker token of ${broker_session}" "$(<"$work/curl")"
  bun "$script_dir/writer-refusals-dpop-pem.ts" "$work/broker.key" "$work/broker.pem" 2>"$work/curl" ||
    fixture_fail "write the broker token's key as PEM" "$(<"$work/curl")"
  request broker GET "/api/v1/whoami"
  if check_whoami broker-whoami '["person"]' "$broker_session"; then
    row_pass broker-whoami
  fi

  for cred in token personal personal-person broker; do
    for kind in comment message; do
      for op in edit delete; do
        own_post_row "$cred" "$kind" "$op"
      done
    done
  done

  for via in v1 v2 cli; do
    for kind in comment message; do
      for op in edit delete; do
        not_author_row "$kind" "$op" "$via"
      done
    done
  done
}

# --- section: reads ------------------------------------------------------------------------------

readonly watcher_session="ses-watcher"

reads_doc_id=""
reads_doc_slug=""
reads_path=""
reads_base=""

# psql_fixture WHAT SQL: runs SQL on the stack's database, as lib.sh's `query` runs psql: without
# PGHOSTADDR, PGSERVICE and PGSERVICEFILE, so the URL alone names the server.
psql_fixture() {
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -v ON_ERROR_STOP=1 -Atqc "$2" \
    >"$work/psql.out" 2>"$work/psql" || fixture_fail "$1" "psql: $(<"$work/psql")"
}

# seed_interests JSON: replaces every persisted interest row the fake Envoy holds with the array
# JSON (PUT /__fixture/interests on e2e/fake-envoy.ts).
seed_interests() {
  local code
  code="$(curl -sS -X PUT -o "$work/envoy" -w '%{http_code}' -H 'Content-Type: application/json' \
    --data-binary "$1" "${fake_envoy}/__fixture/interests" 2>"$work/curl")" || code="curl_error"
  [[ "$code" == "200" ]] ||
    fixture_fail "seed the fake Envoy's interests" "HTTP ${code}: $(head -c 300 "$work/envoy") $(<"$work/curl")"
}

# interests_of BASE...: the interest rows of ses-other and ses-watcher, each following the whole
# family (BASE.>) of every BASE, with an updated_at and a last_seen of their own that no read
# changes, so two reads of one subscriber list answer alike.
interests_of() {
  jq -cn --arg o "$session" --arg w "$watcher_session" \
    '($ARGS.positional | map(. + ".>")) as $topics
     | [{session_id: $o, topics: $topics, updated_at: 1762000000000, last_seen: 1762000000000},
        {session_id: $w, topics: $topics, updated_at: 1762000001000, last_seen: 1762000001000}]' \
    --args "$@"
}

unsubscribe_total=0

# count_unsubscribes SESSION TOPIC: sets unsubscribe_total to the number of calls the fake Envoy
# recorded that unsubscribe SESSION from TOPIC (GET /__fixture/unsubscribe-calls), its answer in
# $work/envoy.
count_unsubscribes() {
  curl -sS -o "$work/envoy" "${fake_envoy}/__fixture/unsubscribe-calls" 2>"$work/curl" ||
    fixture_fail "read the fake Envoy's unsubscribe calls" "$(<"$work/curl")"
  unsubscribe_total="$(jq --arg s "$1" --arg t "$2" \
    '[.[] | select(.session_id == $s and (.topics | index($t)))] | length' "$work/envoy")"
}

# unsubscribed SESSION TOPIC: the fake Envoy recorded a call that unsubscribes SESSION from TOPIC
# (count_unsubscribes).
unsubscribed() {
  count_unsubscribes "$1" "$2"
  ((unsubscribe_total > 0))
}

# make_project_document PROJECT: a fresh document of PROJECT's own, linked to no issue, as alice.
# Sets reads_doc_id and reads_doc_slug.
make_project_document() {
  tree_seq=$((tree_seq + 1))
  person_send POST "/api/v1/projects/$1/artifacts" "$(jq -cn --arg n "brief-${tree_seq}.md" \
    --arg c "Brief ${tree_seq} of $1." '{name: $n, content: $c}')"
  fixture_want_status 201 "upload a document to project $1"
  reads_doc_id="$(jq -er '.artifact.id' "$work/body")" || fixture_fail "read the document's id" "$(body)"
  reads_doc_slug="$(jq -er '.artifact.slug' "$work/body")" || fixture_fail "read the document's slug" "$(body)"
}

# reads_owner OWNER [PROJECT]: a fresh owner of a subscriber list in PROJECT (default $project): an
# issue (OWNER issue) or a project document (OWNER document). Sets reads_path, the owner's path
# under /api/<version>, and reads_base, the topic family its subscribers follow
# (issueSubscriberBase and documentSubscriberBase, packages/envoy/internal/dispatch/api/subscribers.go).
reads_owner() {
  local in="${2:-$project}"
  if [[ "$1" == "issue" ]]; then
    make_issue "$in"
    reads_path="/issues/${plain_issue}"
    reads_base="notifications.dispatch.issue.${plain_issue}"
  else
    make_project_document "$in"
    reads_path="/artifacts/${reads_doc_id}"
    reads_base="notifications.dispatch.document.${in}.${reads_doc_slug}"
  fi
}

# check_reads_alike ROW PATH FILTER: GET PATH on the shared bearer answers 200 with the JSON alice's
# cookie reads there, compared whole (jq -S) with nothing ignored, and FILTER holds of it (jq -e,
# with $l alice's login, $o ses-other and $w ses-watcher), so the two answers hold the rows a person
# reads rather than nothing.
check_reads_alike() {
  local row="$1" path="$2" filter="$3" bearer_read person_read
  get "$path"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return
  fi
  bearer_read="$(jq -cS . "$work/body")"
  person_send GET "$path"
  if [[ "$status" != "200" ]]; then
    row_fail "$row" "$status" "$(api_code)" "alice's read of ${path}: $(api_error)"
    return
  fi
  person_read="$(jq -cS . "$work/body")"
  if [[ "$bearer_read" != "$person_read" ]]; then
    row_fail "$row" "200" "ASSERT_SAME" "the shared bearer read ${bearer_read}; alice read ${person_read}"
    return
  fi
  if ! jq -e --arg l "$dev_login" --arg o "$session" --arg w "$watcher_session" "$filter" "$work/body" >/dev/null; then
    row_fail "$row" "200" "ASSERT_ROWS" "${filter} does not hold of ${person_read}"
    return
  fi
  row_pass "$row"
}

# reads_known_sessions ROW PATH FILTER: ses-other writes a message on a fresh issue, so Dispatch
# holds a record of it, and check_reads_alike asks PATH about ses-other and a session nobody wrote.
reads_known_sessions() {
  make_issue
  send POST "/api/v1/issues/${plain_issue}/messages" "$(jq -cn --argjson a "$(actor_json)" \
    '{body: "A record of ses-other.", actor: $a}')"
  fixture_want_status 201 "post a message as ${session} on ${plain_issue}"
  check_reads_alike "$1" "$2?id=$(q "$session")&id=ses-never-wrote" "$3"
}

# reads_subscribers ROW VERSION OWNER FILTER: a fresh OWNER (reads_owner) that ses-other and
# ses-watcher follow, and check_reads_alike of GET /api/VERSION/<owner>/subscribers.
reads_subscribers() {
  reads_owner "$3"
  seed_interests "$(interests_of "$reads_base")"
  check_reads_alike "$1" "/api/$2${reads_path}/subscribers" "$4"
}

# unsubscribe_own ROW VERSION OWNER: ses-other, named as actor on the shared bearer, removes its own
# subscription to a fresh OWNER with DELETE /api/VERSION/<owner>/subscribers/ses-other. It must
# answer 204, the fake Envoy must record the unsubscribe of ses-other from the owner's topic, and an
# issue's newest subscription.removed event of ses-other must record ses-other.
unsubscribe_own() {
  local row="$1" version="$2" owner="$3"
  reads_owner "$owner"
  seed_interests "$(interests_of "$reads_base")"
  send DELETE "/api/${version}${reads_path}/subscribers/${session}" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  if [[ "$status" != "204" ]]; then
    row_fail_http "$row"
  elif ! unsubscribed "$session" "${reads_base}.>"; then
    row_fail "$row" "204" "ASSERT_UNSUBSCRIBED" "the fake Envoy recorded no unsubscribe of ${session} from ${reads_base}.>"
  elif [[ "$owner" == "document" ]] ||
       check_event_actor "$row" "$plain_issue" "subscription.removed" "$session" "session/${session}"; then
    row_pass "$row"
  fi
}

# unsubscribe_other ROW VERSION: ses-other, named as actor on the shared bearer, removes ses-watcher's
# subscription to a fresh issue with DELETE /api/VERSION/issues/{key}/subscribers/ses-watcher. It
# must answer 403 OAUTH_SCOPE_REQUIRED whose challenge names the person scope, and the fake Envoy
# must record no unsubscribe of ses-watcher from the issue's topic.
unsubscribe_other() {
  local row="$1" version="$2"
  reads_owner issue
  seed_interests "$(interests_of "$reads_base")"
  send DELETE "/api/${version}${reads_path}/subscribers/${watcher_session}" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  if [[ "$status" != "403" || "$(api_code)" != "OAUTH_SCOPE_REQUIRED" ]]; then
    row_fail_http "$row"
  elif ! grep -qi '^www-authenticate:.*scope="person"' "$work/headers"; then
    row_fail "$row" "$status" "OAUTH_SCOPE_REQUIRED" "its challenge names no person scope: $(api_error)"
  elif unsubscribed "$watcher_session" "${reads_base}.>"; then
    row_fail "$row" "$status" "ASSERT_KEPT" "the fake Envoy recorded an unsubscribe of ${watcher_session} from ${reads_base}.>"
  else
    row_pass "$row"
  fi
}

# reads_private_project: a second project of alice's (make_project P), made private (make_private),
# whose issue and project document ses-other and ses-watcher follow. alice's cookie reads each
# subscriber list on both versions with 200, ses-watcher listed; the shared bearer, which lists no
# project, reads each as 404 ISSUE_NOT_FOUND or ARTIFACT_NOT_FOUND. Then ses-other, named as actor
# on the shared bearer, removes its own subscription to the issue and to the document on both
# versions: each answers that same 404, and the fake Envoy records no unsubscribe of ses-other from
# either topic.
reads_private_project() {
  local row="private-project" hidden path family issue_base issue_path doc_base doc_path
  local -a paths
  local -A not_found
  make_project P
  hidden="$side_project"
  reads_owner issue "$hidden"
  issue_base="$reads_base"
  issue_path="$reads_path"
  reads_owner document "$hidden"
  doc_base="$reads_base"
  doc_path="$reads_path"
  seed_interests "$(interests_of "$issue_base" "$doc_base")"
  make_private "$hidden"
  paths=("/api/v1${issue_path}/subscribers" "/api/v2${issue_path}/subscribers"
    "/api/v1${doc_path}/subscribers" "/api/v2${doc_path}/subscribers")
  not_found=(["/api/v1${issue_path}/subscribers"]=ISSUE_NOT_FOUND ["/api/v2${issue_path}/subscribers"]=ISSUE_NOT_FOUND
    ["/api/v1${doc_path}/subscribers"]=ARTIFACT_NOT_FOUND ["/api/v2${doc_path}/subscribers"]=ARTIFACT_NOT_FOUND)

  for path in "${paths[@]}"; do
    person_send GET "$path"
    if [[ "$status" != "200" ]]; then
      row_fail "$row" "$status" "$(api_code)" "alice's read of ${path}: $(api_error)"
      return
    fi
    if ! jq -e --arg w "$watcher_session" 'any((.items? // .)[]; .session_id == $w)' "$work/body" >/dev/null; then
      row_fail "$row" "$status" "ASSERT_ROWS" "alice's read of ${path} lists no ${watcher_session}: $(body)"
      return
    fi
  done
  for path in "${paths[@]}"; do
    get "$path"
    if [[ "$status" != "404" || "$(api_code)" != "${not_found[$path]}" ]]; then
      row_fail "$row" "$status" "$(api_code)" "alice's four reads answered 200; the shared bearer's read of ${path} must be 404 ${not_found[$path]}: $(api_error)"
      return
    fi
  done
  for path in "${paths[@]}"; do
    send DELETE "${path}/${session}" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
    if [[ "$status" != "404" || "$(api_code)" != "${not_found[$path]}" ]]; then
      row_fail "$row" "$status" "$(api_code)" "${session}'s removal of its own subscription, DELETE ${path}/${session}, must be 404 ${not_found[$path]}: $(api_error)"
      return
    fi
  done
  for family in "$issue_base" "$doc_base"; do
    if unsubscribed "$session" "${family}.>"; then
      row_fail "$row" "404" "ASSERT_KEPT" "the fake Envoy recorded an unsubscribe of ${session} from ${family}.>"
      return
    fi
  done
  row_pass "$row"
}

run_reads() {
  require_env DATABASE_URL
  require_commands psql
  loopback_database_url "$database_url" || fixture_fail "read DATABASE_URL" "it names no one loopback PostgreSQL"

  check_reads_alike users-v1 "/api/v1/users" 'any(.users[]; .login == $l)'
  check_reads_alike users-v2 "/api/v2/users" 'any(.items[]; .login == $l)'
  reads_known_sessions known-sessions-v1 "/api/v1/agents/known" '[.sessions[].session_id] == [$o]'
  reads_known_sessions known-sessions-v2 "/api/v2/known-sessions" '[.items[].session_id] == [$o]'
  reads_subscribers issue-subscribers-v1 v1 issue '[.[].session_id] | sort == ([$o, $w] | sort)'
  reads_subscribers issue-subscribers-v2 v2 issue '[.items[].session_id] | sort == ([$o, $w] | sort)'
  reads_subscribers document-subscribers-v1 v1 document '[.[].session_id] | sort == ([$o, $w] | sort)'
  reads_subscribers document-subscribers-v2 v2 document '[.items[].session_id] | sort == ([$o, $w] | sort)'

  unsubscribe_own unsubscribe-own-issue-v1 v1 issue
  unsubscribe_own unsubscribe-own-issue-v2 v2 issue
  unsubscribe_own unsubscribe-own-document-v1 v1 document
  unsubscribe_own unsubscribe-own-document-v2 v2 document
  unsubscribe_other unsubscribe-other-issue-v1 v1
  unsubscribe_other unsubscribe-other-issue-v2 v2

  # Last: from here on the deployment holds a private project.
  reads_private_project
}

# --- section: kept -------------------------------------------------------------------------------

# The two OpenAPI documents, as paths in a tree.
readonly -a openapi_documents=(
  packages/contracts/schemas/dispatch-openapi.json
  packages/contracts/schemas/dispatch-openapi-v2.json
)

# openapi_snapshot TREE DOCUMENT OUT [COMMIT]: read the complete committed snapshot layout, not
# a served route response or a stale ignored aggregate. Old trees keep DOCUMENT itself; new
# trees keep its per-entry directory. A historical tree is read from that commit alone.
# The reference tree supplies the assembler even when the executing checkout predates it.
# Reject empty snapshots before a caller can flatten them into an empty search.
openapi_snapshot() {
  local tree="$1" document="$2" out="$3" commit="${4:-}" listed snapshot
  if [[ -n "$commit" ]]; then
    listed="$(git -C "$tree" ls-tree --name-only "$commit" -- "$document" 2>"$work/openapi-error")" ||
      fixture_fail "find ${document} at ${commit}" "$(<"$work/openapi-error")"
    if [[ -n "$listed" ]]; then
      git -C "$tree" show "${commit}:${document}" >"$out" 2>"$work/openapi-error" ||
        fixture_fail "read ${document} at ${commit}" "$(<"$work/openapi-error")"
      [[ -s "$out" ]] ||
        fixture_fail "read ${document} at ${commit}" "empty snapshot"
      return
    fi
    require_commands tar
    snapshot="$(mktemp -d "$work/openapi-source.XXXXXX")"
    if ! { git -C "$tree" archive "$commit" -- "${document%.json}" | tar -x -C "$snapshot"; } \
      2>"$work/openapi-error"; then
      fixture_fail "read ${document%.json} at ${commit}" "$(<"$work/openapi-error")"
    fi
    tree="$snapshot"
  fi
  if [[ -d "$tree/${document%.json}" ]]; then
    bun -e '
      const { openAPISource } = await import(process.argv[1]);
      process.stdout.write(openAPISource(process.argv[2]));
    ' "$head_tree/packages/contracts/scripts/openapi-files.ts" "$tree/$document" \
      >"$out" 2>"$work/openapi-error" ||
      fixture_fail "assemble ${document} in ${tree}" "$(<"$work/openapi-error")"
  else
    cat "$tree/$document" >"$out" 2>"$work/openapi-error" ||
      fixture_fail "read ${document} in ${tree}" "$(<"$work/openapi-error")"
  fi
  [[ -s "$out" ]] ||
    fixture_fail "read ${document} in ${tree}" "empty snapshot"
}

# The scope units R4 and R13 free (plan.md, "The four kinds of requirement", R12's row): each must
# lose its scopes at the head, and no other unit may lose one.
readonly -a openapi_expected_losers=(
  'PATCH /api/v1/artifacts/{id}'
  'POST /api/v1/comments/{id}/accept'
  'POST /api/v1/comments/{id}/reject'
  'POST /api/v1/comments/{id}/reopen'
  'GET /api/v1/users'
  'GET /api/v1/agents/known'
  'GET /api/v1/issues/{key}/subscribers'
  'GET /api/v1/artifacts/{id}/subscribers'
  'DELETE /api/v1/issues/{key}/subscribers/{session_id}'
  'DELETE /api/v1/artifacts/{id}/subscribers/{session_id}'
  'PATCH /api/v2/artifacts/{id}'
  'PUT /api/v2/comments/{id}/state authority body:state=open'
  'PUT /api/v2/comments/{id}/state authority body:state=accepted'
  'PUT /api/v2/comments/{id}/state authority body:state=rejected'
  'GET /api/v2/users'
  'GET /api/v2/known-sessions'
  'GET /api/v2/issues/{key}/subscribers'
  'GET /api/v2/artifacts/{id}/subscribers'
  'DELETE /api/v2/issues/{key}/subscribers/{session_id}'
  'DELETE /api/v2/artifacts/{id}/subscribers/{session_id}'
)

# The units that may lose their scopes or keep them: the document delete of R6, which
# dispatch://INFRA-6655 decides.
readonly -a openapi_optional_losers=(
  'DELETE /api/v1/artifacts/{id}'
  'DELETE /api/v2/artifacts/{id}'
)

# openapi_units_filter: the scope units of one OpenAPI document, each {op, unit, scopes} with its
# scopes sorted once each: one per operation, unit "<METHOD> <path>", with its x-oauth-scopes, and
# one per rule of its x-authorities, unit "<METHOD> <path> authority <in>:<name>=<value>", with that
# rule's scopes. A member of a path that is no operation (its parameters) has none.
readonly openapi_units_filter='[.paths | to_entries[] | .key as $path | .value | to_entries[]
  | select(.key as $m | ["get", "put", "post", "delete", "patch", "head", "options", "trace"] | any(. == $m))
  | "\(.key | ascii_upcase) \($path)" as $op
  | {op: $op, unit: $op, scopes: (.value["x-oauth-scopes"] // [] | unique)},
    (.value["x-authorities"] // [] | .[]
      | {op: $op, unit: "\($op) authority \(.in):\(.name)=\(.value)", scopes: (.scopes // [] | unique)})]'

# openapi_compare_filter: compares the units of the base's documents ($base, one array a document)
# with the head's ($head), and answers one line per difference, "FAIL<TAB>text" where the
# comparison refuses it and "ok<TAB>text" where it takes it: an operation only at the base (FAIL
# where main's documents ($main, one array a document, at commit $main_at) still have it; ok, not
# compared, where they lack it too), or only at the head (ok: listed, not compared); for each
# operation of both, each unit's scopes lost (ok for one of $expected or $optional, FAIL for any
# other) and gained (FAIL); and each unit of $expected that lost none (FAIL).
readonly openapi_compare_filter='
  def byunit: map({key: .unit, value: .scopes}) | from_entries;
  def ops: map({key: .op, value: true}) | from_entries;
  def set: map({key: ., value: true}) | from_entries;
  ($base | add) as $b | ($head | add) as $h | ($main | add | ops) as $mo
  | ($b | byunit) as $bu | ($h | byunit) as $hu | ($b | ops) as $bo | ($h | ops) as $ho
  | ($expected | set) as $want | ($optional | set) as $may
  | [($bo | keys[] | select($ho[.] | not)
       | if $mo[.] then {fail: true, text: "only at the base: \(.)"}
         else {fail: false, text: "gone on main at \($main_at), not compared: \(.)"} end),
     ($ho | keys[] | select($bo[.] | not) | {fail: false, text: "only at the head, not compared: \(.)"}),
     ($b[] | select($ho[.op]) | . as $u | ($u.scopes - ($hu[$u.unit] // [])) as $lost | select($lost != [])
       | {lost: $u.unit, fail: (($want[$u.unit] // $may[$u.unit] // false) | not),
          text: "lost \($lost | join(",")) at \($u.unit): \(if $want[$u.unit] then "an expected loser"
            elif $may[$u.unit] then "it may lose it or keep it" else "not an expected loser" end)"}),
     ($h[] | select($bo[.op]) | . as $u | ($u.scopes - ($bu[$u.unit] // [])) as $gained | select($gained != [])
       | {fail: true, text: "gained \($gained | join(",")) at \($u.unit)"})] as $differences
  | ($differences | map(.lost // empty) | set) as $lost
  | $differences + [$expected[] | select($lost[.] | not) | {fail: true, text: "kept its scopes at \(.): an expected loser"}]
  | .[] | "\(if .fail then "FAIL" else "ok" end)\t\(.text)"'

# The merge base of HEAD and $main_ref in $head_tree, its first 8 hex digits, whose documents'
# units kept_openapi writes to $work/openapi-main.units before any comparison.
openapi_main_commit=""

# openapi_units OUT DOCUMENT...: the scope units of each OpenAPI document named
# (openapi_units_filter), one array a line, into OUT.
openapi_units() {
  local out="$1" document
  shift
  : >"$out"
  for document in "$@"; do
    jq -c "$openapi_units_filter" "$document" >>"$out" 2>"$work/jq" ||
      fixture_fail "read the operations of ${document}" "$(<"$work/jq")"
  done
}

# openapi_compare NAME HEAD_UNITS: compares the base's units ($work/openapi-base.units) with
# HEAD_UNITS (openapi_compare_filter), main's units at $openapi_main_commit
# ($work/openapi-main.units) naming the operations main still has; each difference a line of
# $work/openapi-NAME.diff. Succeeds when no difference fails.
openapi_compare() {
  jq -nr --slurpfile base "$work/openapi-base.units" --slurpfile head "$2" \
    --slurpfile main "$work/openapi-main.units" --arg main_at "$openapi_main_commit" \
    --argjson expected "$(jq -cn '$ARGS.positional' --args "${openapi_expected_losers[@]}")" \
    --argjson optional "$(jq -cn '$ARGS.positional' --args "${openapi_optional_losers[@]}")" \
    "$openapi_compare_filter" >"$work/openapi-$1.diff" 2>"$work/jq" ||
    fixture_fail "compare the OpenAPI documents (${1})" "$(<"$work/jq")"
  ! grep -q '^FAIL' "$work/openapi-$1.diff"
}

# openapi_failures NAME: the differences of openapi_compare NAME that fail, on one line.
openapi_failures() {
  sed -n 's/^FAIL\t//p' "$work/openapi-$1.diff" | paste -sd ';' | sed 's/;/; /g'
}

# openapi_control ROW FILTER WANT: the head's /api/v1 document changed by the jq FILTER, beside its
# /api/v2 document, must fail the comparison, and WANT must be one of the differences that fail.
openapi_control() {
  local row="$1"
  jq "$2" "$work/head-${openapi_documents[0]##*/}" >"$work/${row}.json" 2>"$work/jq" ||
    fixture_fail "change the head's /api/v1 document for ${row}" "$(<"$work/jq")"
  openapi_units "$work/${row}.units" "$work/${row}.json" "$work/head-${openapi_documents[1]##*/}"
  if openapi_compare "$row" "$work/${row}.units"; then
    row_fail "$row" "openapi" "CONTROL_PASSED" "the comparison took a head document changed by ${2}"
  elif ! grep -qxF "FAIL"$'\t'"$3" "$work/openapi-${row}.diff"; then
    row_fail "$row" "openapi" "CONTROL_MISSED" "the comparison failed without ${3}: $(openapi_failures "$row")"
  else
    row_pass "$row"
  fi
}

# kept_openapi: the row openapi-compare, the base's snapshots at 51af16d8 in $head_tree against
# the snapshots committed in $head_tree, main's snapshots at the merge base of HEAD and $main_ref
# naming the operations main still has. Each snapshot may use either layout. Each difference is
# printed as a DIFF: line before the row's own; then its two controls change one head scope each.
kept_openapi() {
  local document verdict text main_commit
  local -a base_documents=() head_documents=() main_documents=()
  # Where $head_tree stands at the base commit, an ancestor of main, the merge base is the base
  # commit itself and main still has every base operation.
  main_commit="$(git -C "$head_tree" merge-base HEAD "$main_ref" 2>"$work/git")" ||
    fixture_fail "read the merge base of HEAD and ${main_ref} in ${head_tree} (WRITER_REFUSALS_MAIN_REF sets the ref)" \
      "$(<"$work/git")"
  openapi_main_commit="${main_commit:0:8}"
  for document in "${openapi_documents[@]}"; do
    openapi_snapshot "$head_tree" "$document" "$work/base-${document##*/}" "$base_commit"
    base_documents+=("$work/base-${document##*/}")
    openapi_snapshot "$head_tree" "$document" "$work/main-${document##*/}" "$main_commit"
    main_documents+=("$work/main-${document##*/}")
    openapi_snapshot "$head_tree" "$document" "$work/head-${document##*/}"
    head_documents+=("$work/head-${document##*/}")
  done
  openapi_units "$work/openapi-base.units" "${base_documents[@]}"
  openapi_units "$work/openapi-main.units" "${main_documents[@]}"
  openapi_units "$work/openapi-head.units" "${head_documents[@]}"

  local row="openapi-compare" compared=0
  openapi_compare "$row" "$work/openapi-head.units" || compared=1
  while IFS=$'\t' read -r verdict text; do
    printf 'DIFF: %s/%s: %s %s\n' "$section" "$row" "$verdict" "$text"
  done <"$work/openapi-${row}.diff"
  if ((compared == 0)); then
    row_pass "$row"
  else
    row_fail "$row" "openapi" "SCOPES_DIFFER" "$(openapi_failures "$row")"
  fi

  openapi_control kept-openapi-more '.paths["/api/v1/asks/{id}/answer"].post |= del(.["x-oauth-scopes"])' \
    'lost person at POST /api/v1/asks/{id}/answer: not an expected loser'
  openapi_control kept-openapi-fewer '.paths["/api/v1/artifacts/{id}"].patch["x-oauth-scopes"] = ["person"]' \
    'kept its scopes at PATCH /api/v1/artifacts/{id}: an expected loser'
}

readonly live_session="ses-live"
readonly kept_broker_session="ses-kept-broker"

# kept_refused ROW STATUS CODE [SCOPE]: the last answer, to the refused request of ROW's pair, is
# STATUS CODE, and where SCOPE is given its challenge (WWW-Authenticate) names that scope. Returns
# 0, or 1 after recording row_fail.
kept_refused() {
  local row="$1" code
  code="$(api_code)"
  if [[ "$status" != "$2" || "$code" != "$3" ]]; then
    row_fail "$row" "$status" "$code" "the refused request must answer $2 $3: $(api_error)"
    return 1
  fi
  if [[ $# -ge 4 ]] && ! grep -qi "^www-authenticate:.*scope=\"$4\"" "$work/headers"; then
    row_fail "$row" "$status" "$code" "its challenge names no $4 scope: $(api_error)"
    return 1
  fi
}

# kept_admitted ROW STATUS: the last answer, to the admitted request of ROW's pair, is STATUS.
# Returns 0, or 1 after recording row_fail.
kept_admitted() {
  if [[ "$status" != "$2" ]]; then
    row_fail "$1" "$status" "$(api_code)" "the admitted request must answer $2: $(api_error)"
    return 1
  fi
}

# kept_holds ROW PATH FILTER [JQ-ARG...]: GET PATH on the shared bearer answers 200, and FILTER holds
# of its body (jq -e, with each JQ-ARG before the filter). Returns 0, or 1 after recording row_fail.
kept_holds() {
  local row="$1" path="$2" filter="$3"
  shift 3
  get "$path"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  if ! jq -e "$@" "$filter" "$work/body" >/dev/null 2>&1; then
    row_fail "$row" "$status" "ASSERT_READ" "${filter} does not hold of GET ${path}: $(body)"
    return 1
  fi
}

# role_holders_body [SESSION]: a role-holder publication naming ses-architect as the architect, its
# actor SESSION where one is given, for a credential that names its writer.
role_holders_body() {
  jq -cn --arg s "${1:-}" --arg arch "$architect_session" \
    '{holders: [{role: "architect", session: $arch}]} + (if $s == "" then {} else {actor: {kind: "session", id: $s}} end)'
}

# holds_architect: the last answer's set of role holders is ses-architect as the architect alone.
holds_architect() {
  jq -e --arg a "$architect_session" '[.holders[] | {role, session}] == [{role: "architect", session: $a}]' \
    "$work/body" >/dev/null 2>&1
}

# seed_sessions SESSION...: the fake Envoy's live sessions are exactly SESSION... (PUT
# /__fixture/sessions on e2e/fake-envoy.ts), each as the listener lists a running session.
seed_sessions() {
  local code
  code="$(curl -sS -X PUT -o "$work/envoy" -w '%{http_code}' -H 'Content-Type: application/json' \
    --data-binary "$(jq -cn '$ARGS.positional | map({session_id: ., title: "Session \(.)"})' --args "$@")" \
    "${fake_envoy}/__fixture/sessions" 2>"$work/curl")" || code="curl_error"
  [[ "$code" == "200" ]] ||
    fixture_fail "seed the fake Envoy's sessions" "HTTP ${code}: $(head -c 300 "$work/envoy") $(<"$work/curl")"
}

# kept_post KIND ISSUE: ses-other posts a KIND (comment or message) on ISSUE on the shared bearer.
# Sets kept_post_id.
kept_post_id=""
kept_post() {
  send POST "/api/v1/issues/$2/$1s" "$(jq -cn --arg b "A $1 ${session} posts." --argjson a "$(actor_json)" \
    '{body: $b, actor: $a}')"
  fixture_want_status 201 "post a $1 as ${session} on $2"
  kept_post_id="$(jq -er '.id' "$work/body")" || fixture_fail "read the $1's id" "$(body)"
}

# The person scope's pairs: the shared bearer naming ses-other is refused 403 OAUTH_SCOPE_REQUIRED
# naming the person scope, and alice's cookie is admitted.

kept_ask_answer() {
  local row="ask-answer" ask
  make_issue
  send POST "/api/v1/issues/${plain_issue}/asks" "$(jq -cn --arg q "Which way does ${plain_issue} go?" \
    --argjson a "$(actor_json)" '{question: $q, options: [{label: "Left"}, {label: "Right"}], actor: $a}')"
  fixture_want_status 201 "open an ask on ${plain_issue}"
  ask="$(jq -er '.id' "$work/body")" || fixture_fail "read the ask's id" "$(body)"
  send POST "/api/v1/asks/${ask}/answer" "$(jq -cn --argjson a "$(actor_json)" \
    '{selected: ["Left"], expected_edited_at: null, actor: $a}')"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED person || return 0
  kept_holds "$row" "/api/v1/asks/${ask}" '.ask.state == "open"' || return 0
  person_send POST "/api/v1/asks/${ask}/answer" '{"selected":["Left"],"expected_edited_at":null}'
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/asks/${ask}" \
    '.ask.state == "answered" and .ask.answer.user == $l and .ask.answer.selected == ["Left"]' \
    --arg l "$dev_login" || return 0
  row_pass "$row"
}

kept_proven_sessions_off() {
  local row="proven-sessions-off" listed='any(.[]; .key == $k and .proven_sessions == ($on == "on"))'
  make_project A
  person_send PUT "/api/v1/projects/${side_project}/proven-sessions"
  fixture_want_status 200 "turn proven_sessions on in ${side_project}"
  send DELETE "/api/v1/projects/${side_project}/proven-sessions"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED person || return 0
  kept_holds "$row" "/api/v1/projects" "$listed" --arg k "$side_project" --arg on on || return 0
  person_send DELETE "/api/v1/projects/${side_project}/proven-sessions"
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/projects" "$listed" --arg k "$side_project" --arg on off || return 0
  row_pass "$row"
}

# rebuild: the document cannot load once its stored updates do not decode, which the driver writes
# in the stack's database, as the api package's tests do (issue_close_unloadable_test.go's
# makeDocumentUnloadable): the quiesce test hook first closes its room, which the upload left open
# for a minute and which a rebuild refuses as live, and finishes its settlement, and the write
# clears any settlement still owed.
kept_rebuild() {
  local row="rebuild" doc
  make_issue
  person_send POST "/api/v1/issues/${plain_issue}/artifacts" "$(jq -cn --arg c "Notes of ${plain_issue}." \
    '{name: "notes.md", content: $c}')"
  fixture_want_status 201 "upload notes.md on ${plain_issue}"
  doc="$(jq -er '.artifact.id' "$work/body")" || fixture_fail "read notes.md id" "$(body)"
  person_send POST "/api/v1/artifacts/_test/quiesce"
  fixture_want_status 200 "close every live document"
  psql_fixture "make notes.md of ${plain_issue} unloadable" \
    "delete from doc_settlements_pending where artifact_id = '${doc}';
     update doc_updates set update = '\\xff'::bytea where artifact_id = '${doc}'"
  send POST "/api/v1/artifacts/${doc}/rebuild" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED person || return 0
  person_send POST "/api/v1/artifacts/${doc}/rebuild" '{}'
  kept_admitted "$row" 200 || return 0
  if ! jq -e '.removed_updates > 0 and (.validation_error // "") != ""' "$work/body" >/dev/null 2>&1; then
    row_fail "$row" "$status" "ASSERT_REBUILT" "the rebuild replaced no history that failed to load: $(body)"
    return 0
  fi
  kept_holds "$row" "/api/v1/artifacts/${doc}/text" '.markdown | startswith($m)' \
    --arg m "Notes of ${plain_issue}." || return 0
  row_pass "$row"
}

kept_claim_force() {
  local row="claim-force"
  make_issue
  seed_sessions "$live_session"
  send POST "/api/v1/issues/${plain_issue}/claim" "$(jq -cn --argjson a "$(actor_json "$live_session")" '{actor: $a}')"
  fixture_want_status 200 "${live_session} claims ${plain_issue}"
  send POST "/api/v1/issues/${plain_issue}/claim" "$(jq -cn --argjson a "$(actor_json)" '{force: true, actor: $a}')"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED person || return 0
  kept_holds "$row" "/api/v1/issues/${plain_issue}" '.claim.actor.id == $s' --arg s "$live_session" || return 0
  person_send POST "/api/v1/issues/${plain_issue}/claim" '{"force":true}'
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/issues/${plain_issue}/events?order=desc&limit=20" \
    '[.[] | select(.type == "issue.claimed")][0]
     | .payload.reason == "forced" and .payload.previous_claim.actor.id == $s
       and .actor.kind == "user" and .actor.id == $l' \
    --arg s "$live_session" --arg l "$dev_login" || return 0
  row_pass "$row"
}

# subscription-other: ses-other on the shared bearer removing ses-watcher's subscription to an
# issue is refused 403 OAUTH_SCOPE_REQUIRED naming the person scope, and alice's cookie removes it.
# Then alice's personal token holding the person scope and listing no project removes ses-watcher's
# subscription to an issue and to a project document of a private project of hers (make_project U)
# on /api/v1 and /api/v2, the interests seeded again before each removal: each answers 204, and the
# fake Envoy records one more unsubscribe of ses-watcher from that owner's topic.
kept_subscription_other() {
  local row="subscription-other" hidden version removal path topic before
  local -a removals
  reads_owner issue
  seed_interests "$(interests_of "$reads_base")"
  send DELETE "/api/v1${reads_path}/subscribers/${watcher_session}" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED person || return 0
  if unsubscribed "$watcher_session" "${reads_base}.>"; then
    row_fail "$row" "$status" "ASSERT_KEPT" "the fake Envoy recorded an unsubscribe of ${watcher_session} from ${reads_base}.>"
    return 0
  fi
  person_send DELETE "/api/v1${reads_path}/subscribers/${watcher_session}"
  kept_admitted "$row" 204 || return 0
  if ! unsubscribed "$watcher_session" "${reads_base}.>"; then
    row_fail "$row" "$status" "ASSERT_UNSUBSCRIBED" "the fake Envoy recorded no unsubscribe of ${watcher_session} from ${reads_base}.>"
    return 0
  fi
  mint_personal_token kept-person '["person"]'
  make_project U
  hidden="$side_project"
  reads_owner issue "$hidden"
  removals=("${reads_path} ${reads_base}")
  reads_owner document "$hidden"
  removals+=("${reads_path} ${reads_base}")
  make_private "$hidden"
  for version in v1 v2; do
    for removal in "${removals[@]}"; do
      path="/api/${version}${removal% *}/subscribers/${watcher_session}"
      topic="${removal#* }.>"
      seed_interests "$(interests_of "${removals[@]#* }")"
      count_unsubscribes "$watcher_session" "$topic"
      before="$unsubscribe_total"
      request bearer:kept-person DELETE "$path"
      if [[ "$status" != "204" ]]; then
        row_fail "$row" "$status" "$(api_code)" "alice's personal token holding the person scope and listing no project, DELETE ${path} of private project ${hidden}, must answer 204: $(api_error)"
        return 0
      fi
      count_unsubscribes "$watcher_session" "$topic"
      if ((unsubscribe_total <= before)); then
        row_fail "$row" "$status" "ASSERT_UNSUBSCRIBED" "DELETE ${path}: the fake Envoy recorded no unsubscribe of ${watcher_session} from ${topic}"
        return 0
      fi
    done
  done
  row_pass "$row"
}

# The p0 scope's pairs: the shared bearer naming ses-other is refused 403 OAUTH_SCOPE_REQUIRED
# naming p0; alice's cookie, and a parent's architect for its child, are admitted.

kept_p0_priority() {
  local row="p0-priority"
  make_issue
  send PATCH "/api/v1/issues/${plain_issue}" "$(jq -cn --argjson a "$(actor_json)" '{priority: 0, actor: $a}')"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED p0 || return 0
  kept_holds "$row" "/api/v1/issues/${plain_issue}" '.priority == null' || return 0
  person_send PATCH "/api/v1/issues/${plain_issue}" '{"priority":0}'
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/issues/${plain_issue}" '.priority == 0' || return 0
  row_pass "$row"
}

# p0-child: a parent with no legion label, so no tree rule of the base judges the child it takes.
kept_p0_child() {
  local row="p0-child" parent child
  make_issue
  parent="$plain_issue"
  person_send PATCH "/api/v1/issues/${parent}" '{"priority":0}'
  fixture_want_status 200 "alice makes ${parent} P0"
  send PUT "/api/v1/issues/${parent}/role-holders" "$(role_holders_body "legion-daemon:${project}")"
  fixture_want_status 200 "publish ${architect_session} as the architect of ${parent}"
  send POST "/api/v1/issues" "$(jq -cn --arg p "$project" --arg parent "$parent" --argjson a "$(actor_json)" \
    '{project: $p, title: "A child of a P0 issue", parent: $parent, force: true, actor: $a}')"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED p0 || return 0
  send POST "/api/v1/issues" "$(jq -cn --arg p "$project" --arg parent "$parent" \
    --argjson a "$(actor_json "$architect_session")" \
    '{project: $p, title: "A child of a P0 issue", parent: $parent, force: true, actor: $a}')"
  kept_admitted "$row" 201 || return 0
  child="$(jq -r '.key' "$work/body")"
  kept_holds "$row" "/api/v1/issues/${child}" '.parent == $p and .priority == null' --arg p "$parent" || return 0
  row_pass "$row"
}

# The detach pairs: ses-other on the shared bearer is refused 403 DETACH_NOT_PERMITTED naming the
# person scope, since an agent session gives no work away, and alice's cookie makes the write.

kept_detach() {
  local row="detach"
  make_unmarked_tree 1
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" '{parent: null, actor: $a}')"
  kept_refused "$row" 403 DETACH_NOT_PERMITTED person || return 0
  kept_holds "$row" "/api/v1/issues/${tree_child}" '.parent == $p' --arg p "$tree_root" || return 0
  person_send PATCH "/api/v1/issues/${tree_child}" '{"parent":null}'
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/issues/${tree_child}" '.parent == null' || return 0
  row_pass "$row"
}

kept_unlink_children() {
  local row="unlink-children"
  make_unmarked_tree 1
  send POST "/api/v1/issues/${tree_root}/status-change" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", unlink_children: true, actor: $a}')"
  kept_refused "$row" 403 DETACH_NOT_PERMITTED person || return 0
  kept_holds "$row" "/api/v1/issues/${tree_child}" '.parent == $p' --arg p "$tree_root" || return 0
  kept_holds "$row" "/api/v1/issues/${tree_root}" '.status != "done"' || return 0
  person_send POST "/api/v1/issues/${tree_root}/status-change" '{"status":"done","unlink_children":true}'
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/issues/${tree_child}" '.parent == null' || return 0
  kept_holds "$row" "/api/v1/issues/${tree_root}" '.status == "done"' || return 0
  row_pass "$row"
}

kept_unlink_children_dry_run() {
  local row="unlink-children-dry-run" before
  make_unmarked_tree 1
  read_issue_states "$tree_root" "$tree_child"
  before="$issue_states"
  send POST "/api/v1/issues/${tree_root}/status-change" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", unlink_children: true, dry_run: true, actor: $a}')"
  kept_refused "$row" 403 DETACH_NOT_PERMITTED person || return 0
  read_issue_states "$tree_root" "$tree_child"
  if [[ "$issue_states" != "$before" ]]; then
    row_fail "$row" 403 "DETACH_WRITTEN" "the refused dry run changed ${before} to ${issue_states}"
    return 0
  fi
  person_send POST "/api/v1/issues/${tree_root}/status-change" '{"status":"done","unlink_children":true,"dry_run":true}'
  kept_admitted "$row" 200 || return 0
  if ! jq -e --arg root "$tree_root" --arg child "$tree_child" \
    'any(.changed[]; .key == $root and .status == "done") and any(.changed[]; .key == $child and .parent == null)' \
    "$work/body" >/dev/null; then
    row_fail "$row" 200 "ASSERT_DRY_RUN" "the plan must close ${tree_root} and unlink ${tree_child}: $(body)"
    return 0
  fi
  read_issue_states "$tree_root" "$tree_child"
  if [[ "$issue_states" != "$before" ]]; then
    row_fail "$row" 200 "ASSERT_DRY_RUN" "the admitted dry run changed ${before} to ${issue_states}"
    return 0
  fi
  row_pass "$row"
}

# not-author-KIND: ses-intruder's edit of ses-other's KIND (comment or message) is refused 403
# NOT_AUTHOR, and its author's own edit is admitted.
kept_not_author() {
  local kind="$1" row="not-author-$1" corrected="The $1 ${session} corrected."
  make_issue
  kept_post "$kind" "$plain_issue"
  send PATCH "/api/v1/${kind}s/${kept_post_id}" "$(jq -cn --argjson a "$(actor_json "$intruder_session")" \
    '{body: "Intruded.", actor: $a}')"
  kept_refused "$row" 403 NOT_AUTHOR || return 0
  send PATCH "/api/v1/${kind}s/${kept_post_id}" "$(jq -cn --arg b "$corrected" --argjson a "$(actor_json)" \
    '{body: $b, actor: $a}')"
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "$(post_path "$kind" "$kept_post_id")" '.[$k].body == $b and .[$k].author.id == $s' \
    --arg k "$kind" --arg b "$corrected" --arg s "$session" || return 0
  row_pass "$row"
}

# actor-session-mismatch: a broker token of ses-kept-broker from broker-session.ts posts a message
# naming ses-other as its actor, refused 403 ACTOR_SESSION_MISMATCH, and naming its own session.
kept_actor_session_mismatch() {
  local row="actor-session-mismatch" post='{body: "A message on a broker token.", actor: $a}'
  make_issue
  bun "$script_dir/broker-session.ts" mint "$work/broker.key" "$kept_broker_session" "$dev_login" "$project" \
    >"$work/broker.token" 2>"$work/curl" || fixture_fail "mint a broker token of ${kept_broker_session}" "$(<"$work/curl")"
  request broker POST "/api/v1/issues/${plain_issue}/messages" "$(jq -cn --argjson a "$(actor_json)" "$post")"
  kept_refused "$row" 403 ACTOR_SESSION_MISMATCH || return 0
  request broker POST "/api/v1/issues/${plain_issue}/messages" \
    "$(jq -cn --argjson a "$(actor_json "$kept_broker_session")" "$post")"
  kept_admitted "$row" 201 || return 0
  kept_holds "$row" "/api/v1/messages/$(jq -r '.id' "$work/body")" '.message.author.id == $s' \
    --arg s "$kept_broker_session" || return 0
  row_pass "$row"
}

# read-only-token: alice's personal token holding read posts a message as ses-other, refused 403
# READ_ONLY_TOKEN, and her token that holds no scope, which may write, posts it.
kept_read_only_token() {
  local row="read-only-token" post
  make_issue
  mint_personal_token kept-read '["read"]'
  mint_personal_token kept-write '[]'
  post="$(jq -cn --argjson a "$(actor_json)" '{body: "A message on a personal token.", actor: $a}')"
  request bearer:kept-read POST "/api/v1/issues/${plain_issue}/messages" "$post"
  kept_refused "$row" 403 READ_ONLY_TOKEN || return 0
  request bearer:kept-write POST "/api/v1/issues/${plain_issue}/messages" "$post"
  kept_admitted "$row" 201 || return 0
  kept_holds "$row" "/api/v1/messages/$(jq -r '.id' "$work/body")" \
    '.message.author.id == $s and .message.author.owner == $l' --arg s "$session" --arg l "$dev_login" || return 0
  row_pass "$row"
}

# role-holder-forbidden: the shared bearer naming ses-other publishes role holders, refused 403
# ROLE_HOLDER_FORBIDDEN, and naming legion-daemon:<project>, as make_tree publishes.
kept_role_holder_forbidden() {
  local row="role-holder-forbidden"
  make_issue
  send PUT "/api/v1/issues/${plain_issue}/role-holders" "$(role_holders_body "$session")"
  kept_refused "$row" 403 ROLE_HOLDER_FORBIDDEN || return 0
  kept_holds "$row" "/api/v1/issues/${plain_issue}/role-holders" '.holders == []' || return 0
  send PUT "/api/v1/issues/${plain_issue}/role-holders" "$(role_holders_body "legion-daemon:${project}")"
  kept_admitted "$row" 200 || return 0
  get "/api/v1/issues/${plain_issue}/role-holders"
  if [[ "$status" != "200" ]] || ! holds_architect; then
    row_fail "$row" "$status" "ASSERT_HOLDERS" "the role holders read $(body)"
    return 0
  fi
  row_pass "$row"
}

# role-holder-not-proven: on a project whose proven_sessions is on, the shared bearer naming
# legion-daemon:<project> is refused 403 ROLE_HOLDER_NOT_PROVEN, and the daemon's own broker token
# (writer-refusals-broker.ts), which proves that session, publishes.
kept_role_holder_not_proven() {
  local row="role-holder-not-proven"
  make_project B
  make_issue "$side_project"
  person_send PUT "/api/v1/projects/${side_project}/proven-sessions"
  fixture_want_status 200 "turn proven_sessions on in ${side_project}"
  send PUT "/api/v1/issues/${plain_issue}/role-holders" "$(role_holders_body "legion-daemon:${side_project}")"
  kept_refused "$row" 403 ROLE_HOLDER_NOT_PROVEN || return 0
  mint_daemon_token "$side_project"
  request broker:daemon PUT "/api/v1/issues/${plain_issue}/role-holders" "$(role_holders_body)"
  kept_admitted "$row" 200 || return 0
  get "/api/v1/issues/${plain_issue}/role-holders"
  if [[ "$status" != "200" ]] || ! holds_architect; then
    row_fail "$row" "$status" "ASSERT_HOLDERS" "the role holders read $(body)"
    return 0
  fi
  row_pass "$row"
}

# project-scope: the daemon token of $project, a token named to that one project, posts a message
# on an issue of another project, refused 403 PROJECT_SCOPE, and on an issue of its own project. The
# other project is private (its projects.visibility, which no route writes), since a named token's
# list narrows the private projects alone (withinProjectScope, project_scope.go).
kept_project_scope() {
  local row="project-scope" hidden post='{"body":"A message on a project token."}'
  make_project C
  make_issue "$side_project"
  hidden="$plain_issue"
  make_private "$side_project"
  make_issue
  mint_daemon_token "$project"
  request broker:daemon POST "/api/v1/issues/${hidden}/messages" "$post"
  kept_refused "$row" 403 PROJECT_SCOPE || return 0
  request broker:daemon POST "/api/v1/issues/${plain_issue}/messages" "$post"
  kept_admitted "$row" 201 || return 0
  kept_holds "$row" "/api/v1/messages/$(jq -r '.id' "$work/body")" '.message.author.id == $s' \
    --arg s "legion-daemon:${project}" || return 0
  row_pass "$row"
}

run_kept() {
  require_env DATABASE_URL
  require_commands psql paste
  loopback_database_url "$database_url" || fixture_fail "read DATABASE_URL" "it names no one loopback PostgreSQL"

  kept_openapi
  kept_ask_answer
  kept_proven_sessions_off
  kept_p0_priority
  kept_p0_child
  kept_detach
  kept_unlink_children
  kept_unlink_children_dry_run
  kept_rebuild
  kept_not_author comment
  kept_not_author message
  kept_claim_force
  kept_actor_session_mismatch
  kept_read_only_token
  kept_role_holder_forbidden
  kept_role_holder_not_proven
  # Last: from here on the deployment holds private projects.
  kept_subscription_other
  kept_project_scope
}

# --- section: setting ----------------------------------------------------------------------------

# How long a boot of the setting section may run, and what a build that removed the setting says.
readonly setting_bound_s=20
readonly removed_setting_text="DISPATCH_LEGION_STATUS_SCOPE is no longer read and must be unset"

setting_bin=""
setting_app_pem=""
setting_issue=""
setting_counts=""

# boot_setting ROW VALUE: starts $setting_bin with no subcommand and DISPATCH_LEGION_STATUS_SCOPE set
# to VALUE, in the environment e2e/run-server.sh gives the stack's own server and nothing else,
# serving on a socket held-port.py opens on 127.0.0.1 port 0, so the kernel picks the port. It
# must exit 1 within setting_bound_s with a message that names the setting as removed
# (removedSettings, packages/envoy/cmd/dispatch/settings.go). A run still alive at the bound is
# stopped by its PID and fails the row, and so does any other exit.
#
# Its database is a new one of its own on the stack's PostgreSQL server (make_child_db), dropped
# once the run has ended, not the stack's own: a build that reads the setting would wait on the
# stack's database for the stack's live server, whose dev sign-in key it does not hold, to lapse
# (processes.ErrKeySetMismatch, internal/dispatch/processes), and exit 1 after about 20 s, and a
# second run there would wait the same for the first.
boot_setting() {
  local row="$1" value="$2" log="$work/boot-$2.log" rc=0 started listening setting
  local -a settings=(
    "DISPATCH_LEGION_STATUS_SCOPE=${value}"
    "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=${dispatch_dir}/e2e/fake-broker-account-token"
    "DISPATCH_AGENT_SECRETS_URL=http://127.0.0.1:${FAKE_BROKER_PORT}"
    DISPATCH_DEV_SIGNIN=1
    DISPATCH_AGENT_TOKEN=e2e-token
    DISPATCH_APP_CLIENT_ID=Iv1.e2efake
    "DISPATCH_GITHUB_API_BASE=http://127.0.0.1:${FAKE_GITHUB_PORT}"
    DISPATCH_IDENTITY=cookie
    DISPATCH_INSECURE_COOKIE=1
    DISPATCH_LISTEN_HOST=127.0.0.1
    DISPATCH_NATS_DISABLED=1
    'DISPATCH_PORT={port}'
    'DISPATCH_SERVER_URL=http://127.0.0.1:{port}'
    DISPATCH_SPEC_ROOTS=STE-1
    DISPATCH_TEST_EMBEDDER_OFF=1
    DISPATCH_TEST_HOOKS=1
    DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW=500ms
    DISPATCH_TEST_MARK_WAIT=250ms
    DISPATCH_TEST_ROSTER_UNCACHED=1
    DISPATCH_TEST_SETTLE_DELAY=250ms
    DISPATCH_TEST_UNRECORDED_MARK_TTL=4s
    "DISPATCH_WEB_DIST=${dispatch_dir}/web/dist"
    "ENVOY_URL=${fake_envoy}"
    "ENVOY_ACCOUNT_TOKEN_FILE=${dispatch_dir}/e2e/fake-listener-account-token"
    HOME=/nonexistent
    XDG_CACHE_HOME=/nonexistent
    XDG_CONFIG_HOME=/nonexistent
    XDG_DATA_HOME=/nonexistent
  )
  # The server's environment is exactly what held-port.py's --pass and --env name. The two settings
  # that hold a secret, the database URL and the App key, reach it through the environment rather
  # than through any process's arguments, as run-server.sh hands them.
  local -a held=(--fd-env DISPATCH_LISTEN_FD --pass PATH --pass DATABASE_URL --pass DISPATCH_APP_PEM_B64)
  if [[ -n "$saved_tmpdir" ]]; then
    held+=(--pass TMPDIR)
  fi
  for setting in "${settings[@]}"; do
    held+=(--env "$setting")
  done
  make_child_db e2e_6654_set
  (
    export DATABASE_URL="$child_db_url" DISPATCH_APP_PEM_B64="$setting_app_pem"
    exec python3 "$repo_root/scripts/e2e/lib/held-port.py" exec "${held[@]}" -- "$setting_bin"
  ) >"$log" 2>&1 &
  setting_pid=$!
  started="${EPOCHREALTIME/[.,]/}"
  while kill -0 "$setting_pid" 2>/dev/null && ((${EPOCHREALTIME/[.,]/} - started < setting_bound_s * 1000000)); do
    sleep 0.2
  done
  if kill -0 "$setting_pid" 2>/dev/null; then
    stop_setting_server "$setting_pid"
    rc="alive"
  else
    wait "$setting_pid" || rc=$?
  fi
  setting_pid=""
  drop_child_db
  if [[ "$rc" == "alive" ]]; then
    listening="$(grep -m 1 -o 'msg="dispatch: listening" addr=[^ ]*' "$log" || true)"
    row_fail "$row" "alive" "STILL_RUNNING" "envoy-dispatch with DISPATCH_LEGION_STATUS_SCOPE=${value} was still running at the ${setting_bound_s}s bound, and was stopped; ${listening:-it named no address}"
  elif [[ "$rc" != 1 ]] || ! grep -qF "$removed_setting_text" "$log"; then
    row_fail "$row" "exit=$rc" "BOOT_MESSAGE" "want exit 1 naming the setting as removed: $(tail -c 400 "$log")"
  else
    row_pass "$row"
  fi
}

# stop_setting_server PID: ends the server boot_setting started, by its PID: SIGTERM, then SIGKILL
# when it is still running ten seconds later, and reaps it.
stop_setting_server() {
  local pid="$1" waited=0
  kill "$pid" 2>/dev/null || true
  while kill -0 "$pid" 2>/dev/null && ((waited < 50)); do
    sleep 0.2
    waited=$((waited + 1))
  done
  kill -KILL "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}

# read_setting_counts: sets setting_counts to "<marks>|<daemon_proven>|<marks of P>|<daemon_proven of
# P>": the rows of project_role_holder_marks and the issue_role_holders rows with daemon_proven true,
# of the whole database and of side_project (P).
read_setting_counts() {
  psql_fixture "count the role-holder marks" "select (select count(*) from project_role_holder_marks),
    (select count(*) from issue_role_holders where daemon_proven),
    (select count(*) from project_role_holder_marks where project_key = '${side_project}'),
    (select count(*) from issue_role_holders h join issues i on i.key = h.issue_key
     where i.project_key = '${side_project}' and h.daemon_proven)"
  setting_counts="$(<"$work/psql.out")"
}

# setting_publication ROW BEFORE: the daemon's own token publishes ses-architect as the architect of
# setting_issue with PUT /api/v2/issues/{key}/role-holder-set. It must answer 200 with that set, and
# the counts must then show no mark of side_project, no daemon_proven row of it, and the whole
# database's two counts as BEFORE, read_setting_counts' answer before the first publication, holds
# them.
setting_publication() {
  local row="$1" want="${2%|*|*}|0|0"
  request broker:daemon PUT "/api/v2/issues/${setting_issue}/role-holder-set" "$(role_holders_body)"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return
  fi
  if ! holds_architect; then
    row_fail "$row" "$status" "ASSERT_HOLDERS" "the publication answered $(body)"
    return
  fi
  read_setting_counts
  if [[ "$setting_counts" != "$want" ]]; then
    row_fail "$row" "$status" "ROLE_HOLDER_MARKS" "marks|daemon_proven|marks of ${side_project}|daemon_proven of ${side_project} = ${setting_counts}, want ${want}"
    return
  fi
  row_pass "$row"
}

run_setting() {
  require_env DATABASE_URL FAKE_GITHUB_PORT FAKE_BROKER_PORT
  require_commands go psql python3 openssl createdb dropdb
  loopback_database_url "$database_url" || fixture_fail "read DATABASE_URL" "it names no one loopback PostgreSQL"

  setting_bin="$work/envoy-dispatch"
  (cd -- "$dispatch_dir/../envoy" && go build -o "$setting_bin" ./cmd/dispatch) >"$work/go-build" 2>&1 ||
    fixture_fail "build envoy-dispatch in ${dispatch_dir}/../envoy" "$(tail -c 600 "$work/go-build")"
  setting_app_pem="$(openssl genrsa 2048 2>/dev/null)" || fixture_fail "make the GitHub App key" "openssl genrsa failed"
  boot_setting boot-on on
  boot_setting boot-off off

  local before
  make_project S
  make_issue "$side_project"
  setting_issue="$plain_issue"
  read_setting_counts
  before="$setting_counts"
  mint_daemon_token "$side_project"
  setting_publication marks-changed "$before"
  setting_publication marks-unchanged "$before"
}

# --- section: text -------------------------------------------------------------------------------

# The files the text section reads at $base_commit, by path, each read once (base_file).
declare -A base_files=()
base_file_path=""

# base_file PATH: sets base_file_path to a file under $work/base-files holding PATH as it stands at
# $base_commit in $head_tree, read with git show the first time PATH is asked for.
base_file() {
  if [[ -z "${base_files[$1]:-}" ]]; then
    mkdir -p "$work/base-files"
    base_file_path="$work/base-files/$((${#base_files[@]} + 1)).txt"
    git -C "$head_tree" show "${base_commit}:${1}" >"$base_file_path" 2>"$work/git" ||
      fixture_fail "read ${1} at ${base_commit} in ${head_tree}" "$(<"$work/git")"
    base_files["$1"]="$base_file_path"
  fi
  base_file_path="${base_files[$1]}"
}

# under_operation LOCATION OPERATION: whether the flattened OpenAPI LOCATION (an openapi-v1 or
# openapi-v2 entry: keys joined with dots, array members as [n]) is OPERATION or lies below it.
under_operation() {
  [[ "$1" == "$2" || "$1" == "$2."* || "$1" == "$2["* ]]
}

# issue_route_entry SOURCE LOCATION TEXT: whether the entry of the text source SOURCE at LOCATION,
# whose text is TEXT, is one where the issue routes' browser-only close stood. The text section
# searches BROWSER_SIGN_IN_REQUIRED, which the credential routes answer, in these entries alone:
#   api-v1, api-v2          the lines of PATCH /api/v1/issues/{key}, POST
#                           /api/v1/issues/{key}/status-change and PATCH /api/v2/issues/{key}
#   openapi-v1, openapi-v2  each key and string at or below one of those operations
#   help                    the lines of `dispatch issue-update --help` and `dispatch claim --help`
#   dispatch-readme, infra-readme, broker-concepts
#                           the children-close filter: a line about closing an issue with its
#                           children, one that holds include_children, include-children (and so
#                           --include-children), "its children" or "descendant", in any case
# No entry of claim, or of any other source, is one.
issue_route_entry() {
  local src="$1" location="$2" text="${3,,}"
  case "$src" in
    api-v1)
      [[ "$location" == "PATCH /api/v1/issues/{key}" ||
        "$location" == "POST /api/v1/issues/{key}/status-change" ]]
      ;;
    api-v2)
      [[ "$location" == "PATCH /api/v2/issues/{key}" ]]
      ;;
    openapi-v1)
      under_operation "$location" "paths./api/v1/issues/{key}.patch" ||
        under_operation "$location" "paths./api/v1/issues/{key}/status-change.post"
      ;;
    openapi-v2)
      under_operation "$location" "paths./api/v2/issues/{key}.patch"
      ;;
    help)
      [[ "$location" == "dispatch issue-update --help:"* || "$location" == "dispatch claim --help:"* ]]
      ;;
    dispatch-readme | infra-readme | broker-concepts)
      [[ "$text" == *include_children* || "$text" == *include-children* ||
        "$text" == *"its children"* || "$text" == *descendant* ]]
      ;;
    *)
      return 1
      ;;
  esac
}

# base_issue_route_token ROW CODE: at $base_commit, the issue routes' browser-only close named CODE
# in POST /api/v1/issues/{key}/status-change of dispatch-openapi.json and in PATCH
# /api/v2/issues/{key} of dispatch-openapi-v2.json, each operation's object read whole. ROW passes
# when both name it, and fails BASE_MISS naming each that does not.
base_issue_route_token() {
  local row="$1" code="$2" operation doc path method missed=""
  local -a operations=(
    "${openapi_documents[0]}|/api/v1/issues/{key}/status-change|post"
    "${openapi_documents[1]}|/api/v2/issues/{key}|patch"
  )
  for operation in "${operations[@]}"; do
    IFS='|' read -r doc path method <<<"$operation"
    base_file "$doc"
    jq -e --arg path "$path" --arg method "$method" --arg code "$code" \
      '.paths[$path][$method] | tostring | contains($code)' "$base_file_path" >/dev/null 2>&1 ||
      missed="${missed:+${missed}; }${method^^} ${path} of ${base_commit}:${doc}"
  done
  if [[ -z "$missed" ]]; then
    row_pass "$row"
  else
    row_fail "$row" "base" "BASE_MISS" "${code} not named by ${missed}"
  fi
}

run_text() {
  require_commands awk grep

  local sentence_file="$script_dir/writer-refusals-text.tsv"
  [[ -r "$sentence_file" ]] || fixture_fail "read sentence list" "missing ${sentence_file}"

  # Collect every source into $work/text-sources/<source>.tsv as `<location><TAB><text>`.
  local src_dir="$work/text-sources"
  mkdir -p "$src_dir"

  # 1. help: `dispatch --help` and `<cmd> --help` for every command it lists, each command's output
  # kept in $work/help for the new commands' rows below.
  cli --help >"$work/help-root.txt" 2>&1 ||
    fixture_fail "dispatch --help" "$(<"$work/help-root.txt")"
  awk -v p="dispatch --help" '{ gsub(/\t/, " "); printf "%s:%d\t%s\n", p, NR, $0 }' \
    "$work/help-root.txt" >"$src_dir/help.tsv"
  # A command's name is one word or more, one blank between two words (`issue blocker add`), and
  # two blanks after its last word.
  local -a help_cmds=() help_words=()
  mapfile -t help_cmds < <(sed -n 's/^  \([a-z][a-z0-9-]*\( [a-z][a-z0-9-]*\)*\)  .*/\1/p' "$work/help-root.txt")
  ((${#help_cmds[@]} > 0)) || fixture_fail "list dispatch commands" "dispatch --help listed 0 commands"
  mkdir -p "$work/help"
  local help_cmd help_out
  for help_cmd in "${help_cmds[@]}"; do
    help_out="$work/help/${help_cmd}.txt"
    read -ra help_words <<<"$help_cmd"
    cli "${help_words[@]}" --help >"$help_out" 2>&1 ||
      fixture_fail "dispatch ${help_cmd} --help" "$(<"$help_out")"
    awk -v p="dispatch ${help_cmd} --help" '{ gsub(/\t/, " "); printf "%s:%d\t%s\n", p, NR, $0 }' \
      "$help_out" >>"$src_dir/help.tsv"
  done

  # 2. claim: `dispatch claim` (and release) on a Legion-labelled issue of this run's project.
  make_issue
  local claim_issue="$plain_issue"
  person_send PATCH "/api/v1/issues/${claim_issue}" '{"labels":["legion"]}'
  fixture_want_status 200 "add legion label to ${claim_issue}"
  cli claim --issue "$claim_issue" >"$work/claim-take.txt" 2>&1 ||
    fixture_fail "dispatch claim ${claim_issue}" "$(<"$work/claim-take.txt")"
  cli claim --issue "$claim_issue" --release >"$work/claim-release.txt" 2>&1 ||
    fixture_fail "dispatch claim --release ${claim_issue}" "$(<"$work/claim-release.txt")"
  awk -v p="dispatch claim" '{ gsub(/\t/, " "); printf "%s:%d\t%s\n", p, NR, $0 }' \
    "$work/claim-take.txt" >"$src_dir/claim.tsv"
  awk -v p="dispatch claim --release" '{ gsub(/\t/, " "); printf "%s:%d\t%s\n", p, NR, $0 }' \
    "$work/claim-release.txt" >>"$src_dir/claim.tsv"

  # 3. api-v1: decoded GET /api/v1 of the running stack.
  get "/api/v1"
  fixture_want_status 200 "GET /api/v1"
  jq -r '
    ("docs\t" + ((.docs // "") | gsub("[\r\n\t]+"; " "))),
    (.routes[] | "\(.method) \(.path)\t" + ((.description // "") | gsub("[\r\n\t]+"; " ")))
  ' "$work/body" >"$src_dir/api-v1.tsv" 2>"$work/jq" ||
    fixture_fail "decode GET /api/v1" "$(<"$work/jq")"
  [[ -s "$src_dir/api-v1.tsv" ]] || fixture_fail "decode GET /api/v1" "no routes decoded"

  # 4. api-v2: decoded GET /api/v2 of the running stack.
  get "/api/v2"
  fixture_want_status 200 "GET /api/v2"
  jq -r '
    ("docs\t" + ((.docs // "") | gsub("[\r\n\t]+"; " "))),
    (.items[] | "\(.method) \(.path)\t" + ((.description // "") | gsub("[\r\n\t]+"; " ")))
  ' "$work/body" >"$src_dir/api-v2.tsv" 2>"$work/jq" ||
    fixture_fail "decode GET /api/v2" "$(<"$work/jq")"
  [[ -s "$src_dir/api-v2.tsv" ]] || fixture_fail "decode GET /api/v2" "no routes decoded"

  # 5 & 6. openapi-v1 and openapi-v2: decoded keys and string values from this tree's documents.
  local openapi_flatten_filter='
    def walk_lines($p):
      if type == "object" then
        to_entries[]
        | ($p + (if $p == "" then "" else "." end) + .key) as $np
        | ($np + "\t" + (.key | gsub("[\r\n\t]+"; " "))),
          (.value | walk_lines($np))
      elif type == "array" then
        . as $a | range(0; length) | . as $i | $a[$i] | walk_lines($p + "[" + ($i | tostring) + "]")
      elif type == "string" then
        $p + "\t" + (gsub("[\r\n\t]+"; " "))
      else empty
      end;
    walk_lines("")
  '
  local oa1="$work/text-openapi-v1.json" oa2="$work/text-openapi-v2.json"
  openapi_snapshot "$repo_root" "${openapi_documents[0]}" "$oa1"
  openapi_snapshot "$repo_root" "${openapi_documents[1]}" "$oa2"
  jq -r "$openapi_flatten_filter" "$oa1" >"$src_dir/openapi-v1.tsv" 2>"$work/jq" ||
    fixture_fail "decode ${oa1}" "$(<"$work/jq")"
  jq -r "$openapi_flatten_filter" "$oa2" >"$src_dir/openapi-v2.tsv" 2>"$work/jq" ||
    fixture_fail "decode ${oa2}" "$(<"$work/jq")"
  # Also read every committed entry's raw keys and strings, including metadata fields the
  # assembler does not emit. An ignored aggregate cannot hide an entry from this search.
  local index document entry
  for index in 0 1; do
    document="${openapi_documents[index]}"
    if [[ -d "$repo_root/${document%.json}" ]]; then
      while IFS= read -r -d '' entry; do
        if ! { jq -r "$openapi_flatten_filter" "$entry" |
          awk -v path="${entry#"$repo_root/"}" '{ print path ":" $0 }'; } \
          >>"$src_dir/openapi-v$((index + 1)).tsv" 2>"$work/jq"; then
          fixture_fail "decode snapshot entry ${entry}" "$(<"$work/jq")"
        fi
      done < <(find "$repo_root/${document%.json}" -type f -name '*.json' -print0)
    fi
  done

  # 7-9. Markdown docs: dispatch README, infra README, broker concepts.
  # The server README's sections moved to the files of dispatch_readme_homes, which the
  # dispatch-readme source reads beside the README itself, so a sentence that comes back where its
  # section went is still found. The code files are those whose comments took a section's text:
  # the error codes, the access log's and the agent stop line's fields, the fields left out at a
  # cut, the element weights, and each background loop's own code with the loop tags of
  # cmd/dispatch. Route declarations stay out: their text reaches this driver through the API
  # index and OpenAPI sources. The homes of the README's "Database migrations" section stay
  # unread: the migration headers, which hold history, pgmigrate's doc.go, the store README, and
  # the pages project-ownership.md, store-census.md, backfills.md, adding-a-lens-kind.md and
  # converting-a-pre-mortem.md. Lists of removed settings are skipped by heading/paragraph and
  # every skipped line is printed.
  local -a dispatch_readme_homes=(
    docs/site/src/content/docs/dispatch/server/access-log.md
    docs/site/src/content/docs/dispatch/server/answering-a-question.md
    docs/site/src/content/docs/dispatch/server/api-errors.md
    docs/site/src/content/docs/dispatch/server/background-loops.md
    docs/site/src/content/docs/dispatch/server/checking-a-deploy.md
    docs/site/src/content/docs/dispatch/server/ci-reconcile.md
    docs/site/src/content/docs/dispatch/server/closing-stale-pull-requests.md
    docs/site/src/content/docs/dispatch/server/credentials-and-scopes.md
    docs/site/src/content/docs/dispatch/server/document-edit-operations.md
    docs/site/src/content/docs/dispatch/server/element-weights.md
    docs/site/src/content/docs/dispatch/server/identifier-warnings.md
    docs/site/src/content/docs/dispatch/server/identity.md
    docs/site/src/content/docs/dispatch/server/keyed-writes.md
    docs/site/src/content/docs/dispatch/server/large-test-database.md
    docs/site/src/content/docs/dispatch/server/live-socket-behind-a-proxy.md
    docs/site/src/content/docs/dispatch/server/local-postgres.md
    docs/site/src/content/docs/dispatch/server/merge-group-cancel.md
    docs/site/src/content/docs/dispatch/server/merge-window.md
    docs/site/src/content/docs/dispatch/server/moving-uploaded-files.md
    docs/site/src/content/docs/dispatch/server/processes.md
    docs/site/src/content/docs/dispatch/server/reads-at-a-past-time.md
    docs/site/src/content/docs/dispatch/server/reference-graph.md
    docs/site/src/content/docs/dispatch/server/rewrite-and-define.md
    docs/site/src/content/docs/dispatch/server/running-locally.md
    docs/site/src/content/docs/dispatch/server/search.md
    docs/site/src/content/docs/dispatch/server/stored-order-check.md
    docs/site/src/content/docs/dispatch/server/topics.md
    docs/site/src/content/docs/dispatch/server/webhook-redelivery.md
    docs/site/src/content/docs/dispatch/for-agents.md
    packages/envoy/cmd/dispatch/main.go
    packages/envoy/cmd/dispatch/pprof.go
    packages/envoy/cmd/dispatch/ratereading.go
    packages/envoy/cmd/dispatch/registry.go
    packages/envoy/cmd/dispatch/shutdown.go
    packages/envoy/cmd/dispatch/startup_application.go
    packages/envoy/cmd/dispatch/startup_database.go
    packages/envoy/cmd/dispatch/startup_delivery.go
    packages/envoy/cmd/dispatch/startup_github_loops.go
    packages/envoy/cmd/dispatch/startup_http.go
    packages/envoy/cmd/dispatch/startup_late_background.go
    packages/envoy/cmd/dispatch/startup_message_bus.go
    packages/envoy/cmd/dispatch/startup_outbox.go
    packages/envoy/cmd/dispatch/startup_search_indexes.go
    packages/envoy/cmd/dispatch/startup_service_tokens.go
    packages/envoy/cmd/dispatch/startup_services.go
    packages/envoy/cmd/dispatch/startup_store_loops.go
    packages/envoy/internal/dispatch/accesslog/accesslog.go
    packages/envoy/internal/dispatch/api/agent_interrupts.go
    packages/envoy/internal/dispatch/api/apicode/codes.go
    packages/envoy/internal/dispatch/api/issue_ask_repair.go
    packages/envoy/internal/dispatch/api/maintenance.go
    packages/envoy/internal/dispatch/api/references.go
    packages/envoy/internal/dispatch/api/search_items.go
    packages/envoy/internal/dispatch/api/suggestion_outcomes.go
    packages/envoy/internal/dispatch/architecture/ticker.go
    packages/envoy/internal/dispatch/asof/absent.go
    packages/envoy/internal/dispatch/cireconcile/pass.go
    packages/envoy/internal/dispatch/delivery/changes.go
    packages/envoy/internal/dispatch/delivery/deploy_attribution.go
    packages/envoy/internal/dispatch/delivery/deploy_fan_out.go
    packages/envoy/internal/dispatch/delivery/held_durable.go
    packages/envoy/internal/dispatch/delivery/intake.go
    packages/envoy/internal/dispatch/delivery/intake_delivery.go
    packages/envoy/internal/dispatch/delivery/reconcile.go
    packages/envoy/internal/dispatch/delivery/settings_cache.go
    packages/envoy/internal/dispatch/docs/compaction_sweep.go
    packages/envoy/internal/dispatch/docs/decided_wording.go
    packages/envoy/internal/dispatch/docs/edit_notices.go
    packages/envoy/internal/dispatch/docs/reference_excerpts.go
    packages/envoy/internal/dispatch/docs/resume.go
    packages/envoy/internal/dispatch/docs/task_progress.go
    packages/envoy/internal/dispatch/duty/ticker.go
    packages/envoy/internal/dispatch/embedqueue/counts.go
    packages/envoy/internal/dispatch/embedqueue/coverage.go
    packages/envoy/internal/dispatch/embedqueue/queue.go
    packages/envoy/internal/dispatch/githubreads/githubreads.go
    packages/envoy/internal/dispatch/legion/crowded.go
    packages/envoy/internal/dispatch/legion/cursor.go
    packages/envoy/internal/dispatch/legion/intake.go
    packages/envoy/internal/dispatch/legion/whole_read.go
    packages/envoy/internal/dispatch/legionfacts/consumer.go
    packages/envoy/internal/dispatch/pmdoc/elements.go
    packages/envoy/internal/dispatch/pmdoc/schemanodes/install.go
    packages/envoy/internal/dispatch/redeliver/sweep.go
    packages/envoy/internal/dispatch/texttreefill/texttreefill.go
    packages/envoy/internal/dispatch/textversions/fill.go
    packages/envoy/internal/dispatch/textversions/run.go
    packages/envoy/internal/pglisten/hub.go
    packages/envoy/internal/pglisten/listener.go
  )
  local -a doc_specs=("dispatch-readme|packages/envoy/cmd/dispatch/README.md")
  local home
  for home in "${dispatch_readme_homes[@]}"; do
    doc_specs+=("dispatch-readme|${home}")
  done
  doc_specs+=(
    "infra-readme|packages/envoy/infra/README.md"
    "broker-concepts|docs/site/src/content/docs/broker/concepts.md"
  )
  local doc_spec doc_src doc_rel doc_path skipped_line
  local -A doc_started=()
  for doc_spec in "${doc_specs[@]}"; do
    IFS='|' read -r doc_src doc_rel <<<"$doc_spec"
    doc_path="$repo_root/$doc_rel"
    [[ -s "$doc_path" ]] || fixture_fail "read ${doc_path}" "no such file"
    if [[ -z "${doc_started[$doc_src]:-}" ]]; then
      : >"$src_dir/${doc_src}.tsv"
      doc_started[$doc_src]=1
    fi
    : >"$work/skipped.txt"
    awk -v rel="$doc_rel" -v skip_out="$work/skipped.txt" '
      BEGIN {
        in_rem_h = 0
        rem_level = 0
        in_rem_p = 0
      }
      {
        if (in_rem_h == 1) {
          if ($0 ~ /^#+ /) {
            match($0, /^#+/)
            if (RLENGTH <= rem_level) {
              in_rem_h = 0
            }
          }
          if (in_rem_h == 1) {
            printf "%d: %s\n", NR, $0 >> skip_out
            next
          }
        }
        if ($0 ~ /^#+[[:space:]]+[Rr]emoved [Ss]ettings/) {
          match($0, /^#+/)
          rem_level = RLENGTH
          in_rem_h = 1
          printf "%d: %s\n", NR, $0 >> skip_out
          next
        }
        if (in_rem_p == 1) {
          if ($0 ~ /^[[:space:]]*$/) {
            in_rem_p = 0
          } else {
            printf "%d: %s\n", NR, $0 >> skip_out
            next
          }
        }
        if ($0 ~ /^`DISPATCH_[A-Z0-9_]+`.* are removed:[[:space:]]*$/) {
          in_rem_p = 1
          printf "%d: %s\n", NR, $0 >> skip_out
          next
        }
        line = $0
        gsub(/\t/, " ", line)
        printf "%s:%d\t%s\n", rel, NR, line
      }
    ' "$doc_path" >>"$src_dir/${doc_src}.tsv" || fixture_fail "filter ${doc_path}" "awk exited $?"
    while IFS= read -r skipped_line; do
      printf 'SKIPPED: text/%s:%s:%s\n' "$doc_src" "$doc_rel" "$skipped_line"
    done <"$work/skipped.txt"
  done

  local -a non_doc_sources=(help claim api-v1 api-v2 openapi-v1 openapi-v2)
  local -a all_sources=(help claim api-v1 api-v2 openapi-v1 openapi-v2 dispatch-readme infra-readme broker-concepts)
  local -a issue_route_sources=(help api-v1 api-v2 openapi-v1 openapi-v2 dispatch-readme infra-readme broker-concepts)

  # List 1: six bare tokens. DOCUMENT_WRITER_NOT_ARCHITECT and LEGION_STATUS_SCOPE_REQUIRED are
  # searched in all nine sources (scope all). BROWSER_SIGN_IN_REQUIRED, which the credential routes
  # answer, is searched only in the entries of eight sources where the issue routes' browser-only
  # close stood (scope issue-routes, issue_route_entry), and its base row reads the two base
  # operations that named it (base_issue_route_token) in place of a base path (-). The other three
  # tokens are searched only in the six non-doc sources (scope code).
  local -a bare_tokens=(
    $'document-writer-not-architect\tF\tDOCUMENT_WRITER_NOT_ARCHITECT\tDOCUMENT_WRITER_NOT_ARCHITECT\tpackages/contracts/schemas/dispatch-openapi.json\tall'
    $'legion-status-scope-required\tF\tLEGION_STATUS_SCOPE_REQUIRED\tLEGION_STATUS_SCOPE_REQUIRED\tpackages/contracts/schemas/dispatch-openapi.json\tall'
    $'browser-sign-in-required\tF\tBROWSER_SIGN_IN_REQUIRED\tBROWSER_SIGN_IN_REQUIRED\t-\tissue-routes'
    $'dispatch-legion-status-scope\tF\tDISPATCH_LEGION_STATUS_SCOPE\tDISPATCH_LEGION_STATUS_SCOPE\tpackages/contracts/schemas/dispatch-openapi.json\tcode'
    $'r26\tE\t(^|[^[:alnum:]_])R26([^[:alnum:]_]|$)\t\\bR26\\b\tpackages/contracts/schemas/dispatch-openapi.json\tcode'
    $'lets-through\tF\tlets through\tlets through\tpackages/contracts/schemas/dispatch-openapi.json\tcode'
  )
  local tok_spec tok_slug tok_mode tok_pat tok_label tok_base_path tok_scope
  local search_src hit_loc hit_text hits first_hit clean_hit
  local -a target_sources=()
  for tok_spec in "${bare_tokens[@]}"; do
    IFS=$'\t' read -r tok_slug tok_mode tok_pat tok_label tok_base_path tok_scope <<<"$tok_spec"
    if [[ "$tok_scope" == "issue-routes" ]]; then
      base_issue_route_token "base-token-${tok_slug}" "$tok_pat"
    elif [[ "$tok_mode" == "E" ]]; then
      base_file "$tok_base_path"
      if grep -qE -- "$tok_pat" "$base_file_path"; then
        row_pass "base-token-${tok_slug}"
      else
        row_fail "base-token-${tok_slug}" "base" "BASE_MISS" \
          "${tok_label} did not match ${base_commit}:${tok_base_path}"
      fi
    else
      base_file "$tok_base_path"
      if grep -qF -- "$tok_pat" "$base_file_path"; then
        row_pass "base-token-${tok_slug}"
      else
        row_fail "base-token-${tok_slug}" "base" "BASE_MISS" \
          "${tok_label} did not match ${base_commit}:${tok_base_path}"
      fi
    fi

    if [[ "$tok_scope" == "all" ]]; then
      target_sources=("${all_sources[@]}")
    elif [[ "$tok_scope" == "issue-routes" ]]; then
      target_sources=("${issue_route_sources[@]}")
    else
      target_sources=("${non_doc_sources[@]}")
    fi
    hits=0
    first_hit=""
    for search_src in "${target_sources[@]}"; do
      if [[ "$tok_mode" == "E" ]]; then
        while IFS=$'\t' read -r hit_loc hit_text; do
          [[ "$hit_text" =~ $tok_pat ]] || continue
          [[ "$tok_scope" != "issue-routes" ]] ||
            issue_route_entry "$search_src" "$hit_loc" "$hit_text" || continue
          hits=$((hits + 1))
          clean_hit="$(printf '%s' "$hit_text" | sanitize_line)"
          if [[ -z "$first_hit" ]]; then
            first_hit="${search_src} (${hit_loc})"
          fi
          printf 'HIT: text/token-%s: source=%s entry=%s line=%s: %s\n' \
            "$tok_slug" "$search_src" "$tok_label" "$hit_loc" "$clean_hit"
        done < <(grep -E -- "$tok_pat" "$src_dir/${search_src}.tsv" || true)
      else
        while IFS=$'\t' read -r hit_loc hit_text; do
          [[ "$hit_text" == *"$tok_pat"* ]] || continue
          [[ "$tok_scope" != "issue-routes" ]] ||
            issue_route_entry "$search_src" "$hit_loc" "$hit_text" || continue
          hits=$((hits + 1))
          clean_hit="$(printf '%s' "$hit_text" | sanitize_line)"
          if [[ -z "$first_hit" ]]; then
            first_hit="${search_src} (${hit_loc})"
          fi
          printf 'HIT: text/token-%s: source=%s entry=%s line=%s: %s\n' \
            "$tok_slug" "$search_src" "$tok_label" "$hit_loc" "$clean_hit"
        done < <(grep -F -- "$tok_pat" "$src_dir/${search_src}.tsv" || true)
      fi
    done
    if ((hits == 0)); then
      row_pass "token-${tok_slug}"
    else
      row_fail "token-${tok_slug}" "text" "TEXT_HIT" \
        "${hits} hit(s) for ${tok_label}; first in ${first_hit}"
    fi
  done

  # List 2: base sentences from writer-refusals-text.tsv, each asserted at its 51af16d8 path:line
  # and searched verbatim across all nine sources.
  local s_idx=0 s_num s_src s_loc s_text s_path s_line base_line_text clean_entry
  while IFS=$'\t' read -r s_src s_loc s_text; do
    [[ -z "$s_src" || "$s_src" == \#* ]] && continue
    [[ -n "$s_loc" && -n "$s_text" ]] ||
      fixture_fail "parse ${sentence_file}" "malformed row: ${s_src}"
    s_idx=$((s_idx + 1))
    printf -v s_num '%02d' "$s_idx"
    s_path="${s_loc%:*}"
    s_line="${s_loc##*:}"
    base_file "$s_path"

    base_line_text="$(sed -n "${s_line}{p;q;}" "$base_file_path")"
    if [[ "$base_line_text" == *"$s_text"* ]]; then
      row_pass "base-sentence-${s_num}"
    else
      row_fail "base-sentence-${s_num}" "base" "BASE_MISS" \
        "${s_loc} at ${base_commit} did not match: ${s_text}"
    fi

    hits=0
    first_hit=""
    for search_src in "${all_sources[@]}"; do
      while IFS=$'\t' read -r hit_loc hit_text; do
        [[ "$hit_text" == *"$s_text"* ]] || continue
        hits=$((hits + 1))
        clean_hit="$(printf '%s' "$hit_text" | sanitize_line)"
        if [[ -z "$first_hit" ]]; then
          first_hit="${search_src} (${hit_loc})"
          clean_entry="$(printf '%s' "$s_text" | sanitize_line)"
        fi
        printf 'HIT: text/sentence-%s: source=%s entry=%s (%s) line=%s: %s\n' \
          "$s_num" "$search_src" "$s_loc" "$clean_entry" "$hit_loc" "$clean_hit"
      done < <(grep -F -- "$s_text" "$src_dir/${search_src}.tsv" || true)
    done
    if ((hits == 0)); then
      row_pass "sentence-${s_num}"
    else
      row_fail "sentence-${s_num}" "text" "TEXT_HIT" \
        "${hits} hit(s) for ${s_loc} (${clean_entry}); first in ${first_hit}"
    fi
  done <"$sentence_file"
  ((s_idx > 0)) || fixture_fail "read ${sentence_file}" "0 entries loaded"

  # Command rows: the four new commands' --help exit 0 and name their flags. The help of a command
  # `dispatch --help` lists is the one read above; a command it does not list is asked here.
  local -a new_help_specs=(
    "artifact-rename|--issue --project --artifact --name"
    "accept-suggestion|--comment"
    "reject-suggestion|--comment"
    "reopen-comment|--comment"
  )
  local help_spec new_cmd want_flags_str flag missing_flags rc row
  local -a want_flags=()
  for help_spec in "${new_help_specs[@]}"; do
    IFS='|' read -r new_cmd want_flags_str <<<"$help_spec"
    row="help-${new_cmd}"
    rc=0
    help_out="$work/help/${new_cmd}.txt"
    if [[ ! -f "$help_out" ]]; then
      help_out="$work/out"
      cli "$new_cmd" --help >"$help_out" 2>&1 || rc=$?
    fi
    if ((rc != 0)); then
      row_fail_cli "$row" "$rc"
      continue
    fi
    missing_flags=""
    read -ra want_flags <<<"$want_flags_str"
    for flag in "${want_flags[@]}"; do
      if ! grep -qE -- "(^|[[:space:]])${flag}([[:space:]]|\$)" "$help_out"; then
        missing_flags="${missing_flags:+${missing_flags}, }${flag}"
      fi
    done
    if [[ -n "$missing_flags" ]]; then
      row_fail "$row" "exit=0" "MISSING_FLAGS" "help missing ${missing_flags}"
    else
      row_pass "$row"
    fi
  done

  # Command row: `dispatch issue-update --issue <ROOT> --status done --include-children --reason`
  # sends the close and closes both the issue and its child.
  row="cli-close-include-children"
  make_unmarked_tree 1
  rc=0
  cli issue-update --issue "$tree_root" --status 'done' --include-children \
    --reason "Closing issue and child from CLI." >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_issue_status_and_actor "$row" "$tree_root" "done" &&
       check_issue_status_and_actor "$row" "$tree_child" "done"; then
    row_pass "$row"
  fi

  # Command rows: the three kept cascade refusals exit non-zero with their refusal and leave the
  # issue's event count unchanged.
  local -a cascade_refusals=(
    "cli-refuse-include-and-unlink|include_children does not go with unlink_children|--status|backlog|--include-children|--unlink-children"
    "cli-refuse-cascade-no-status|status is required with include_children|--include-children"
    "cli-refuse-cascade-other-field|With include_children, give status alone|--status|backlog|--include-children|--title|Should not apply"
  )
  local cr_spec cr_row cr_want before_events after_events
  local -a cr_parts=() cr_args=()
  for cr_spec in "${cascade_refusals[@]}"; do
    IFS='|' read -ra cr_parts <<<"$cr_spec"
    cr_row="${cr_parts[0]}"
    cr_want="${cr_parts[1]}"
    cr_args=("${cr_parts[@]:2}")

    make_issue
    get "/api/v1/issues/${plain_issue}/events?limit=200"
    fixture_want_status 200 "read events of ${plain_issue} before ${cr_row}"
    before_events="$(jq -er 'length' "$work/body")" ||
      fixture_fail "count events before ${cr_row}" "$(body)"

    rc=0
    cli issue-update --issue "$plain_issue" "${cr_args[@]}" >"$work/out" 2>&1 || rc=$?

    get "/api/v1/issues/${plain_issue}/events?limit=200"
    if [[ "$status" != "200" ]]; then
      row_fail_http "$cr_row"
      continue
    fi
    after_events="$(jq -er 'length' "$work/body" 2>/dev/null || true)"

    if ((rc == 0)); then
      row_fail "$cr_row" "exit=0" "UNEXPECTED_OK" "command succeeded; want refusal (${cr_want})"
    elif ! grep -qF -- "$cr_want" "$work/out"; then
      row_fail "$cr_row" "exit=$rc" "WRONG_REFUSAL" \
        "output missing '${cr_want}': $(sanitize_line <"$work/out")"
    elif [[ "$after_events" != "$before_events" ]]; then
      row_fail "$cr_row" "exit=$rc" "EVENTS_CHANGED" \
        "${plain_issue} events=${after_events}, want ${before_events}"
    else
      row_pass "$cr_row"
    fi
  done
}

# --- dispatch ------------------------------------------------------------------------------------

case "$section" in
  close)      run_close ;;
  close-rule) run_close_rule ;;
  spec)       run_spec ;;
  tree)       run_tree ;;
  person-scope) run_person_scope ;;
  own-post)   run_own_post ;;
  reads)      run_reads ;;
  kept)       run_kept ;;
  setting)    run_setting ;;
  text)       run_text ;;
esac

printf '%s: %d rows, %d failed\n' "$section" "$row_total" "$row_failed"
((row_failed == 0))
