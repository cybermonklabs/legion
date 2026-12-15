# shellcheck shell=bash
# shellcheck disable=SC2154,SC2034 # restricted-sweep.sh sources this file: it sets what this reads, and reads what this sets
# The restricted sweep's identities and the full member's lookup (restricted-sweep.sh sources this
# file, beside it). It defines functions alone; they read and set the entry script's fills (every
# name of fill_names), `viewer`, `viewer_kind`, `visibility` and the run's `values`, `named`,
# `missing`, `own`, `listed`, `public`, `seen-actors`, `direct-messages` and `conversation-files`.

# names_viewer FILE: whether the access answer FILE's list of people names the viewer, by login,
# in any case.
names_viewer() {
  [ -n "$(jq -r --arg m "$viewer" '.people[]? | strings | select(ascii_downcase == ($m | ascii_downcase))' "$1" 2>/dev/null)" ]
}

# access_of KEY: the full member's read of project KEY's access answer (owner, visibility and the
# people and groups its list names), into the run's `access.json`, its status in $status.
access_of() {
  call full "/api/v2/projects/$(uri "$1")/access" "$work/access.json"
}

# member_projects: the projects the viewer sees but SWEEP_PROJECT, into the run's `own`, as the
# viewer's cookie reads them (GET /api/v1/projects, kept in the run's `viewer-projects.json`). A
# list that holds SWEEP_PROJECT gave the viewer the project itself: a row of it, never an identity
# that proves nothing.
member_projects() {
  call viewer /api/v1/projects "$work/viewer-projects.json"
  [ "$status" = 200 ] || unknown "GET /api/v1/projects as the viewer answered $status: $(head_of "$work/viewer-projects.json")"
  jq -r --arg p "$project" '.[]? | .key | select(type == "string" and . != $p)' "$work/viewer-projects.json" >"$work/own" 2>/dev/null ||
    unknown "GET /api/v1/projects as the viewer answered no list: $(head_of "$work/viewer-projects.json")"
  [ -z "$(first_of "$work/viewer-projects.json" ".[]? | select(.key == \"$project\") | .key")" ] ||
    fail "GET /api/v1/projects (the viewer's own projects): the viewer is answered 200 holding $project, a row of $project"
}

# short_digest DIGEST: the first 12 hex digits of DIGEST, a SHA-256 in hex, by which a runner's
# line names what it is the SHA-256 of: a login, the fills' origin. They keep the value itself out
# of the log; they do not hide a login or a host name someone can guess, whose SHA-256 anyone can
# take and compare.
short_digest() { printf '%s' "${1:0:12}"; }

# login_digest LOGIN: the short digest of LOGIN in lower case, by which a runner's lines name a
# login: a login is a person's address, and a public runner's log is public.
login_digest() { short_digest "$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]' | sha256_of)"; }

# identities: the viewer is the person the cookie signs in (fills mode, which holds no viewer's
# cookie, takes SWEEP_VIEWER), a restricted member or a full one by the member kind GET
# /api/v1/whoami names; the full member's token must see the project, whose access list must not
# name the viewer. A full viewer sees every public project, so for one the project must be
# private, or the run proves nothing. Fills mode cannot read the viewer's kind: a runner holds it
# to the fills' visibility. A runner's fills checked the full member's half, and its viewer must
# be the one they were made for; a runner names either login by its digest alone. The full
# member's list of projects is kept in the run's `full-projects.json`, which tells fills mode the
# projects' creation times.
identities() {
  local signed_in kind
  viewer_kind=''
  if [ "$mode" = fills ]; then
    viewer=$sweep_viewer
  else
    call viewer /api/v1/whoami "$work/body"
    [ "$status" = 200 ] || unknown "GET /api/v1/whoami as the viewer answered $status: $(head_of "$work/body")"
    viewer=$(first_of "$work/body" 'select(.kind == "user") | .login | strings')
    if [ -z "$viewer" ]; then
      signed_in=$(first_of "$work/body" '"kind \(.kind // "none")"')
      unknown "the cookie signs in no person: GET /api/v1/whoami answered ${signed_in:-no JSON object}"
    fi
    kind=$(first_of "$work/body" '.member_kind | strings')
    case $kind in
      limited | restricted) viewer_kind=restricted ;;
      full) viewer_kind=full ;;
      # A private project shows no viewer its list does not name, whatever their kind; a public
      # one shows every full member, so there the kind decides (below).
      *) viewer_kind=unknown ;;
    esac
  fi
  if [ "$mode" = runner ]; then
    [ "$(printf '%s' "$viewer" | tr '[:upper:]' '[:lower:]')" = "$(printf '%s' "$fills_viewer" | tr '[:upper:]' '[:lower:]')" ] ||
      unknown "the cookie signs in the login whose SHA-256 starts $(login_digest "$viewer"), and SWEEP_FILLS_FILE's fills are of the login whose SHA-256 starts $(login_digest "$fills_viewer")"
    visibility=$fills_visibility
  else
    call full /api/v1/projects "$work/full-projects.json"
    [ "$status" = 200 ] || unknown "GET /api/v1/projects with SWEEP_FULL_TOKEN answered $status: $(head_of "$work/full-projects.json")"
    [ -n "$(first_of "$work/full-projects.json" ".[]? | select(.key == \"$project\") | .key")" ] ||
      unknown "SWEEP_FULL_TOKEN does not see $project: GET /api/v1/projects lists no such project"
    jq -r --arg p "$project" '.[]? | .key | select(type == "string" and . != $p)' "$work/full-projects.json" >"$work/full-projects" 2>/dev/null
    access_of "$project"
    [ "$status" = 200 ] ||
      unknown "GET /api/v2/projects/$project/access with SWEEP_FULL_TOKEN answered $status, so the run cannot read whether $project's access list names the viewer: $(head_of "$work/access.json")"
    ! names_viewer "$work/access.json" ||
      unknown "$project's access list names $viewer, so the viewer may read it and this sweep proves nothing"
    visibility=$(first_of "$work/access.json" '.visibility | strings')
    case $visibility in
      public | private) ;;
      *) unknown "GET /api/v2/projects/$project/access names no visibility of $project: ${visibility:-absent}" ;;
    esac
  fi
  [ "$viewer_kind" != unknown ] || [ "$visibility" = private ] ||
    unknown "GET /api/v1/whoami names no member kind of the viewer (member_kind ${kind:-absent}), and $project is public, which a full member sees, so the run cannot tell whether it proves anything"
  [ "$viewer_kind" != full ] || [ "$visibility" = private ] ||
    unknown "$project is $visibility, and a full member sees every public project, so a full viewer's sweep of it proves nothing: run it once $project is private, or as a restricted member"
  case $mode in
    runner)
      printf 'viewer  a %s member %s'"'"'s access list does not name, of %s %s, whose login'"'"'s SHA-256 starts %s\n' \
        "$viewer_kind" "$project" "$visibility" "$project" "$(login_digest "$viewer")"
      ;;
    fills) printf 'viewer  %s, whom %s'"'"'s access list does not name, of %s %s\n' "$viewer" "$project" "$visibility" "$project" ;;
    *)
      printf 'viewer  %s, a %s member %s'"'"'s access list does not name, of %s %s\n' \
        "$viewer" "$viewer_kind" "$project" "$visibility" "$project"
      ;;
  esac
}

# runner_projects: a runner's own projects, which the document socket's control reads too, must
# be the ones the fills were made for: a restricted viewer sees the projects whose lists name it,
# a full one those and every public project. The fills told the project's sessions, people and
# repositories from those of the viewer's own projects by them. A project the viewer sees that
# the fills did not know leaves the run UNKNOWN; the project itself among them is a FAIL
# (member_projects). And the fills must be of this deployment: made at another, every row is
# filled with objects that name nothing here, which a correct server answers as missing. Each of
# the viewer's own projects was created on one deployment alone, at the time the fills hold for
# it, so where one was created at another time the run stops, UNKNOWN, before it calls a row; so
# it does where the list gives no creation time of each, which would read alike at every
# deployment. A viewer who sees no project of their own tells no deployment, which leaves the run
# UNKNOWN. A full viewer is a full member, who sees every person, so no person marks a row for
# one. The line names the viewer's login and the fills' origin, a private one where the fills
# were made apart, by their short digests alone.
runner_projects() {
  local viewer_own expected
  member_projects
  viewer_own=$(sort -u "$work/own")
  expected=$(sort -u "$work/fills-listed")
  if [ "$viewer_kind" != restricted ]; then
    # A full viewer sees the public projects too; a viewer of no known kind may see either set.
    if [ "$viewer_kind" != unknown ] || [ "$viewer_own" != "$expected" ]; then
      expected=$(sort -u "$work/fills-listed" "$work/fills-public")
    fi
    awk '$1 == "person" { print substr($0, 8) }' "$work/named" >"$work/named-people"
    grep -v -x -F -f "$work/named-people" "$work/values" >"$work/values-kept" || :
    mv "$work/values-kept" "$work/values" || unknown 'could not drop the people from the found values'
  fi
  if [ "$viewer_own" != "$expected" ]; then
    unproven "the viewer sees the projects $(printf '%s' "$viewer_own" | tr '\n' ' '), but SWEEP_FILLS_FILE was made for $(printf '%s' "$expected" | tr '\n' ' ')"
  elif [ -z "$viewer_own" ]; then
    unproven "the viewer sees no project of their own, so the run cannot tell the deployment SWEEP_FILLS_FILE was made at from this one"
  else
    created_of "$work/viewer-projects.json" "$work/own" >"$work/created-here" ||
      unknown "GET /api/v1/projects as the viewer gives no creation time of each of their own projects, so the run cannot tell the deployment SWEEP_FILLS_FILE was made at from this one"
    sort -u "$work/fills-created" >"$work/fills-created-sorted"
    [ -z "$(comm -23 "$work/created-here" "$work/fills-created-sorted")" ] ||
      unknown "SWEEP_FILLS_FILE was made at another deployment: the viewer's own projects were created at other times there"
  fi
  printf 'fills   of %s for the login whose SHA-256 starts %s, made %s s ago at the origin whose SHA-256 starts %s: %s values, %s rows that can fail\n' \
    "$project" "$(login_digest "$viewer")" "$fills_age" "$(short_digest "$fills_origin_sha256")" \
    "$(wc -l <"$work/values" | tr -d ' ')" "$(wc -l <"$work/can-fail" | tr -d ' ')"
}

# found LABEL VALUE [NAMED]: a project object the lookup found, which marks a row of the project.
# NAMED is the kind of a value that is a name, private text a line names by its kind alone
# (`shown`): `repository`, `person` or `conversation`.
found() {
  printf 'found   %s %s\n' "$1" "$2"
  printf '%s\n' "$2" >>"$work/values"
  [ -z "${3:-}" ] || printf '%s %s\n' "$3" "$2" >>"$work/named"
}

# need LABEL VALUE WHERE: a kind the project owns, found or missing.
need() {
  if [ -n "$2" ]; then found "$1" "$2"; else missing_kind "$1" "$3"; fi
}

# actors_in FILE KINDS: every actor of one of KINDS (a jq array) FILE's objects name, one per line.
actors_in() {
  jq -r --argjson kinds "$2" \
    '.. | objects | select((.kind as $k | any($kinds[]; . == $k)) and (.id | type == "string")) | .id' \
    "$1" 2>/dev/null
}
# authors FILE FILTER: the first person that FILTER's authors name, and every session and person
# FILE names, into `actors`, its sessions also into `sessions` and its people into `people`.
authors() {
  [ -n "$person" ] || person=$(first_of "$1" "$2 | select(.kind == \"user\") | .id")
  actors_in "$1" '["user", "session"]' >>"$work/actors"
  actors_in "$1" '["session"]' >>"$work/sessions"
  actors_in "$1" '["user"]' >>"$work/people"
}
# seen_in FILE: every session and person FILE names by kind, and every login it holds.
seen_in() {
  jq -r '(.. | objects | select((.kind == "user" or .kind == "session") and (.id | type == "string")) | .id),
    (.. | strings | select(test("^[^@[:space:]]+@[^@[:space:]]+$")))' "$1" 2>/dev/null
}

# own_projects: fills mode's projects of the viewer's, who holds no cookie there: each project the
# full member sees whose access list names the viewer (`listed`), and each that is public
# (`public`). A restricted viewer sees the first, a full one both, and a runner reads its own
# kind's. `own`, the projects whose people and sessions the viewer may see, is the first, which is
# all a restricted member is listed; a full viewer sees every person, and no session that acted in
# a private project it is not on, so its runner reads no person and no other project's session.
own_projects() {
  local other
  : >"$work/listed"
  : >"$work/public"
  while read -r other; do
    [ -n "$other" ] || continue
    access_of "$other"
    if [ "$status" != 200 ]; then
      missing_kind 'own projects' "the full member is answered $status for the access answer of $other, so the sweep cannot tell whether the viewer sees it"
      continue
    fi
    ! names_viewer "$work/access.json" || printf '%s\n' "$other" >>"$work/listed"
    [ "$(first_of "$work/access.json" '.visibility | strings')" != public ] || printf '%s\n' "$other" >>"$work/public"
  done <"$work/full-projects"
  cp "$work/listed" "$work/own" || unknown 'could not record the viewer'"'"'s projects'
}

# seen_actors: the sessions and people the viewer may see, as the server's own rule has them
# (access.SessionClause, access.PersonClause): their own login, and, for a viewer that is not a
# full member, every session and person the full member finds in a project the viewer sees, by
# kind or as a login anywhere in its answers. A full viewer reads every person, so none of the
# project's marks a row; and no viewer reads a session that acted in a private project it does
# not see, whatever else it did, so for a private project every session the lookup read in it
# does. The repositories of the projects the viewer sees go into `own-repos`.
seen_actors() {
  local own key part
  printf '%s\n' "$viewer" >"$work/seen-actors" || unknown 'could not record the viewer'
  [ -z "$viewer_session" ] || printf '%s\n' "$viewer_session" >>"$work/seen-actors"
  : >"$work/own-repos"
  case $viewer_kind in full | unknown) return 0 ;; esac
  while read -r own; do
    [ -n "$own" ] || continue
    call full "/api/v2/projects/$(uri "$own")/access" "$work/body"
    [ "$status" != 200 ] || seen_in "$work/body" >>"$work/seen-actors"
    call full "/api/v1/issues?project=$(uri "$own")&limit=50" "$work/own-issues"
    if [ "$status" != 200 ]; then
      missing_kind actor "the full member is answered $status for the issues of $own, a project the viewer sees, so the sweep cannot tell its sessions, people and repositories from $project's"
      continue
    fi
    seen_in "$work/own-issues" >>"$work/seen-actors"
    jq -r 'if type == "object" then .issues else . end | .[]? | (.repo, .resolved_repo) | select(type == "string")' \
      "$work/own-issues" >>"$work/own-repos" 2>/dev/null
    jq -r 'if type == "object" then .issues else . end | .[]? | .key' "$work/own-issues" >"$work/own-keys" 2>/dev/null
    while read -r key; do
      for part in '' /comments /asks /messages /handoffs; do
        call full "/api/v1/issues/$key$part" "$work/body"
        [ "$status" != 200 ] || seen_in "$work/body" >>"$work/seen-actors"
      done
    done <"$work/own-keys"
  done <"$work/own"
}

# project_actors: the sessions and people the lookup read in the project that the viewer may not
# see (seen_actors), each a found value, into `project-actors`, its sessions into
# `project-sessions`. A person's id is their login, an address: a line names one by its kind.
project_actors() {
  local id
  if [ "$visibility" = private ]; then
    sort -u "$work/sessions" | grep -v -x -F -e "$viewer" ${viewer_session:+-e "$viewer_session"} >"$work/project-sessions"
  else
    sort -u "$work/sessions" | grep -v -x -F -f "$work/seen-actors" >"$work/project-sessions"
  fi
  if [ "$viewer_kind" = full ] || [ "$viewer_kind" = unknown ]; then
    : >"$work/project-people"
  else
    sort -u "$work/people" | grep -v -x -F -f "$work/seen-actors" >"$work/project-people"
  fi
  sort -u "$work/project-sessions" "$work/project-people" >"$work/project-actors"
  if [ -s "$work/project-actors" ]; then
    while read -r id; do
      if grep -q -x -F -e "$id" "$work/project-people"; then found actor "$id" person; else found actor "$id"; fi
    done <"$work/project-actors"
  else
    missing_kind actor "every session and person the lookup read in $project is one the viewer may see, so no list of sessions or people can fail"
  fi
}

# direct_messages: a session of the project alone whose direct messages the full member reads
# (dm_session), and each of them, the replies among them (`direct-messages`): a person's, a
# broadcast's that names the session, and the session's replies. The viewer must read none by any
# route, the session's list of messages included, and the live check's writes send that session
# another.
direct_messages() {
  local candidate refused='' id kind
  : >"$work/direct-messages"
  while read -r candidate; do
    [ -n "$candidate" ] || continue
    call full "/api/v1/agents/$(uri "$candidate")/messages" "$work/body"
    if [ "$status" != 200 ]; then
      refused=${refused:-"; the full member is answered $status for the messages of $candidate"}
      continue
    fi
    jq -r '[.[]? | .message, (.replies[]? // empty) | objects
        | "\(.id) \(if .broadcast_id != null then "broadcast" elif .in_reply_to != null then "reply" else (.author.kind // "unknown") end)"]
      | unique[]' "$work/body" >"$work/direct-message-kinds" 2>/dev/null || continue
    [ -s "$work/direct-message-kinds" ] || continue
    dm_session=$candidate
    while read -r id kind; do
      printf 'found   direct-message %s (%s)\n' "$id" "$kind"
      printf '%s\n' "$id" >>"$work/values"
      printf '%s\n' "$id" >>"$work/direct-messages"
    done <"$work/direct-message-kinds"
    break
  done <"$work/project-sessions"
  [ -n "$dm_session" ] ||
    missing_kind direct-message "no session the lookup read in $project alone has a direct message the full member reads$refused"
}

# conversation_files: the files of the conversation of a session that worked in the project alone
# (conversation_session: SWEEP_CONVERSATION_FILE's session where it names one, else dm_session),
# each `<id> <slug>` into `conversation-files`, which the full member reads and the viewer must be
# answered as missing ones. A named file must be one the full member reads, of a session the viewer
# does not see; any other leaves the rows that read one unfilled, with the reason.
conversation_files() {
  local id slug
  : >"$work/conversation-files"
  if [ -n "$conversation_session" ]; then
    if grep -q -x -F -e "$conversation_session" "$work/seen-actors"; then
      conversation_why="SWEEP_CONVERSATION_FILE's session $conversation_session is one the viewer may see"
      conversation_session='' conversation_slug=''
      return
    fi
    call full "/api/v1/agents/$(uri "$conversation_session")/artifacts/$(uri "$conversation_slug")" "$work/body"
    id=$(first_of "$work/body" '.id | strings')
    if [ "$status" != 200 ] || [ -z "$id" ]; then
      conversation_why="the full member is answered $status for SWEEP_CONVERSATION_FILE's $conversation_session/$conversation_slug"
      conversation_session='' conversation_slug=''
      return
    fi
    printf '%s %s\n' "$id" "$conversation_slug" >>"$work/conversation-files"
  else
    conversation_session=$dm_session
  fi
  if [ -z "$conversation_session" ]; then
    conversation_why="no session the lookup read in $project alone has a direct message the full member reads, and SWEEP_CONVERSATION_FILE names no file"
    return
  fi
  call full "/api/v1/agents/$(uri "$conversation_session")/artifacts" "$work/body"
  [ "$status" != 200 ] ||
    jq -r '.[]? | select((.id | type) == "string" and (.slug | type) == "string") | "\(.id) \(.slug)"' "$work/body" \
      >>"$work/conversation-files" 2>/dev/null
  sort -u -k1,1 "$work/conversation-files" -o "$work/conversation-files"
  if [ ! -s "$work/conversation-files" ]; then
    conversation_why="the full member reads no file of the conversation of $conversation_session (its list answered $status)"
    conversation_slug=''
    return
  fi
  [ -n "$conversation_slug" ] || conversation_slug=$(awk 'NR == 1 { print $2 }' "$work/conversation-files")
  while read -r id slug; do
    found conversation-file "$id"
    printf '%s %s\n' conversation "$conversation_session/$slug" >>"$work/named"
    printf '%s\n' "$conversation_session/$slug" >>"$work/values"
  done <"$work/conversation-files"
}

# lookup: as the full member, an object of each kind the routes name. A kind the project owns and
# the lookup did not find is written to `missing`, which leaves the run UNKNOWN; a kind no project
# owns that it did not find leaves the rows it fills `not filled`.
lookup() {
  local key spec spec_slug first_block scanned=0 ref ref_issue serving
  # A page of the project's issues: given a limit, the list answers {issues: [...]}.
  call full "/api/v1/issues?project=$project&limit=50" "$work/body"
  [ "$status" = 200 ] || unknown "GET /api/v1/issues?project=$project with SWEEP_FULL_TOKEN answered $status: $(head_of "$work/body")"
  jq -c 'if type == "object" then .issues else . end' "$work/body" >"$work/issues" 2>/dev/null
  jq -r '.[]? | .key' "$work/issues" 2>/dev/null >"$work/keys"
  [ -s "$work/keys" ] || unknown "the full member finds no issue of $project, so no route can be filled with its objects"
  : >"$work/actors"
  : >"$work/sessions"
  : >"$work/people"
  # Every issue of the page, until an object of each kind is found: the page holds 50.
  while read -r key; do
    scanned=$((scanned + 1))
    if [ -z "$block" ]; then
      call full "/api/v1/issues/$key/summary" "$work/body"
      if [ "$status" = 200 ]; then
        spec=$(first_of "$work/body" '.documents[]? | select(.primary) | .id')
        spec_slug=$(first_of "$work/body" '.documents[]? | select(.primary) | .slug')
        if [ -n "$spec" ] && [ -n "$spec_slug" ]; then
          call full "/api/v1/artifacts/$(uri "$spec")/blocks" "$work/body"
          first_block=$(first_of "$work/body" '.[]? | .id')
          if [ "$status" = 200 ] && [ -n "$first_block" ]; then
            issue=$key doc=$spec doc_slug=$spec_slug block=$first_block
            issue_title=$(jq -r --arg k "$key" 'first(.[]? | select(.key == $k) | .title) // empty' "$work/issues")
          fi
        fi
      fi
    fi
    if [ -z "$comment" ]; then
      call full "/api/v1/issues/$key/comments" "$work/body"
      [ "$status" != 200 ] || { comment=$(first_of "$work/body" '.[]? | .id') && authors "$work/body" '.[]? | .author'; }
    fi
    if [ -z "$ask" ]; then
      call full "/api/v1/issues/$key/asks" "$work/body"
      [ "$status" != 200 ] || { ask=$(first_of "$work/body" '.[]? | .id') && authors "$work/body" '.[]? | .author'; }
    fi
    if [ -z "$message" ]; then
      call full "/api/v1/issues/$key/messages" "$work/body"
      if [ "$status" = 200 ]; then
        message=$(first_of "$work/body" '.[]? | .message.id')
        [ -z "$message" ] || message_issue=$key
        authors "$work/body" '.[]? | .message.author'
      fi
    fi
    if [ -z "$handoff" ]; then
      call full "/api/v1/issues/$key/handoffs" "$work/body"
      if [ "$status" = 200 ]; then
        handoff=$(first_of "$work/body" '.[]? | .id')
        handoff_phase=$(first_of "$work/body" '.[]? | .phase')
        [ -z "$handoff" ] || handoff_issue=$key
        authors "$work/body" '.[]? | .author'
      fi
    fi
    [ -z "$block" ] || [ -z "$comment" ] || [ -z "$ask" ] || [ -z "$message" ] || [ -z "$handoff" ] ||
      [ -z "$person" ] || break
  done <"$work/keys"
  call full "/api/v1/projects/$project/artifacts" "$work/body"
  if [ "$status" = 200 ]; then
    pdoc=$(first_of "$work/body" '.[]? | select(.issue_key == null) | .id')
    pdoc_slug=$(first_of "$work/body" '.[]? | select(.issue_key == null) | .slug')
  fi
  call full "/api/v1/near-copy-checks?project=$project" "$work/body"
  [ "$status" != 200 ] || near_copy=$(first_of "$work/body" '.checks[]? | .id')
  # The kinds no project owns, looked up where a route lists them.
  call full /api/v1/priorities "$work/body"
  [ "$status" != 200 ] || priority=$(first_of "$work/body" '.priorities[]? | .id')
  call full /api/v1/broadcasts "$work/body"
  [ "$status" != 200 ] || broadcast=$(first_of "$work/body" '.[]? | .id')
  call full /api/v1/delivery/timeline "$work/body"
  [ "$status" != 200 ] || delivery_run=$(first_of "$work/body" '.runs[]? | .id | tostring')
  call full /api/v1/me/definitions "$work/body"
  [ "$status" != 200 ] || definition=$(first_of "$work/body" '.items[]? | .id | strings')
  # A dashboard build's source map is named after its entry chunk: /assets/index-<hash>.js.
  call full /api/v1/dashboard/builds "$work/body"
  serving=$(first_of "$work/body" '.serving | strings')
  case $serving in /assets/*.js) source_map=${serving#/assets/}.map ;; esac
  # How a reference to an object is spelled, as the server itself writes one: a comment's node
  # names its ref, which starts with the comment's issue key. Never spelled here, so a change of
  # spelling reaches the sweep from the server.
  if [ -n "$comment" ]; then
    call full "/api/v1/comments/$(uri "$comment")/blocks" "$work/body"
    if [ "$status" = 200 ]; then
      ref=$(first_of "$work/body" '.item.ref | select(type == "string")')
      ref_issue=$(first_of "$work/body" '.item.issue_key | select(type == "string")')
      case $ref in ?*"$ref_issue"/*) [ -z "$ref_issue" ] || ref_prefix=${ref%%"$ref_issue"/*} ;; esac
    fi
  fi
  # A lens on one of the project's issues, by the issue's own reference.
  if [ -n "$ref_prefix" ]; then
    while read -r key; do
      call full "/api/v1/lenses?on=$(uri "$ref_prefix$key")" "$work/body"
      [ "$status" != 200 ] || lens=$(first_of "$work/body" '(.lenses[]?, .chains[]?.lenses[]?) | .address | strings')
      [ -z "$lens" ] || break
    done <"$work/keys"
  fi
  # A question's run belongs to the credential that asked it, and no route lists one, so the full
  # member asks one of the project: the sweep's first write.
  jq -cn --arg p "$project" \
    '{words: "restricted-sweep: which issues does this project hold?", project: $p}' >"$work/question.json" ||
    unknown 'could not write the question'
  call full /api/v1/going/requests "$work/body" "$work/question.json"
  [ "$status" != 201 ] || going_run=$(first_of "$work/body" '.id | select(type == "string")')
  [ -z "$going_run" ] || found going-run "$going_run"
  [ -n "$going_run" ] || going_why="POST /api/v1/going/requests answered $status: $(head_of "$work/body")"

  need issue "$issue" "no issue of the first $scanned holds a spec with a block"
  need document "$doc" "no issue of the first $scanned holds a spec with a block"
  need block "$block" "no issue of the first $scanned holds a spec with a block"
  need comment "$comment" "no issue of the first $scanned holds a comment"
  need ask "$ask" "no issue of the first $scanned holds an ask"
  need message "$message" "no issue of the first $scanned holds a message"
  need handoff "$handoff" "no issue of the first $scanned holds a handoff"
  need project-document "$pdoc" "GET /api/v1/projects/$project/artifacts lists no document of the project itself"
  need near-copy-check "$near_copy" "GET /api/v1/near-copy-checks?project=$project lists none"
  # A person belongs to no project, but the routes that name one are filled with one that worked
  # in the project, which every project of the deployment has.
  [ -n "$person" ] || missing_kind person "no comment, ask, message or handoff of the first $scanned issues names a person"
  printf 'found   person %s, priority %s, broadcast %s, delivery run %s, definition %s, source map %s, lens %s\n' \
    "${person:-none}" "${priority:-none}" "${broadcast:-none}" "${delivery_run:-none}" "${definition:-none}" \
    "${source_map:-none}" "${lens:-none}"
  # The viewer's own projects, which the document socket's control reads too.
  if [ "$mode" = fills ]; then own_projects; else member_projects; fi
  seen_actors
  project_actors
  direct_messages
  # A repository only the project's issues resolve to, which every row that names a repository is
  # filled with: a repository a project the viewer sees resolves to as well is one the viewer may
  # be answered for.
  proxy_repo=$(jq -r '.[]? | (.repo, .resolved_repo) | select(type == "string" and test("^[^/]+/[^/]+$"))' "$work/issues" 2>/dev/null |
    grep -v -x -F -f "$work/own-repos" -e '' | head -n 1)
  if [ -n "$proxy_repo" ]; then
    found proxy-repository "$proxy_repo" repository
  else
    missing_kind proxy-repository "every repository $project's issues resolve to is one a project the viewer sees resolves to as well"
  fi
  conversation_files
  [ -z "$issue_title" ] || [ "${#issue_title}" -lt 8 ] || printf '%s\n' "$issue_title" >>"$work/values"
}
