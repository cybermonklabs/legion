# shellcheck shell=sh
set -u

stream=ENVOY_NOTIFICATIONS
bucket=envoy_interests
work=$(mktemp -d "${WORK_DIR:-/tmp}/reads.XXXXXX")
trap 'rm -rf "$work"' EXIT

n() {
  if [ -n "${NATS_INBOX_PREFIX:-}" ]; then
    nats "$@" --inbox-prefix "$NATS_INBOX_PREFIX"
  else
    nats "$@"
  fi
}

emit() {
  printf '%s\t%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$(base64 -w 0 <"$work/out")" "$(base64 -w 0 <"$work/err")"
}

request() {
  n req --raw "$3" "$4" >"$work/out" 2>"$work/err"
  emit "$1" "$2" "$?"
}

next_page() {
  [ -s "$work/out" ] || {
    echo "done"
    return
  }
  page=$(jq -r "($1) as \$items
    | if (\$items | type) == \"array\" or (\$items | type) == \"object\"
      then (.offset + (\$items | length)) as \$end
        | if (.total | type) == \"number\" and (.offset | type) == \"number\" and (\$items | length) > 0 and \$end < .total
          then (if (\$items | length) > 1 then \$end - 1 else \$end end) else \"done\" end
      else \"done\" end" "$work/out" 2>/dev/null)
  case "$page" in
    '' | *[!0-9]*) echo "done" ;;
    *) echo "$page" ;;
  esac
}

: >"$work/err"
if [ -n "${NATS_TOKEN_FILE:-}" ]; then
  if token=$(cat "$NATS_TOKEN_FILE" 2>"$work/err") && [ -n "$token" ]; then
    NATS_USER=service
    NATS_PASSWORD=$token
    export NATS_USER NATS_PASSWORD
    payload=$(printf '%s' "$token" | cut -d. -f2 | tr '_-' '/+')
    while [ $((${#payload} % 4)) != 0 ]; do payload="$payload="; done
    printf '%s' "$payload" | base64 -d 2>>"$work/err" | jq -c '{sub, aud, iss, exp}' >"$work/out" 2>>"$work/err"
    emit credential token "$?"
  else
    : >"$work/out"
    echo "the token file $NATS_TOKEN_FILE is empty or cannot be read" >>"$work/err"
    emit credential token 1
  fi
else
  mkdir -p "$work/key"
  cp "${NATS_NKEY:-}" "$work/key/listener.nk" 2>"$work/err" &&
    HOME="$work" nsc import keys --all-dirs "$work/nsc" --dir "$work/key" >"$work/nsc.out" 2>&1
  status=$?
  grep -oE 'U[A-Z2-7]{55}' "$work/nsc.out" 2>/dev/null | head -n 1 >"$work/out"
  [ "$status" = 0 ] || echo "the nkey seed's public key could not be read (exit $status)" >>"$work/err"
  rm -rf "$work/key" "$work/nsc" "$work/nsc.out"
  emit credential nkey "$status"
fi

request user_info - "\$SYS.REQ.USER.INFO" ""

request stream_info - "\$JS.API.STREAM.INFO.$stream" ""

offset=0
while :; do
  request consumers "$offset" "\$JS.API.CONSUMER.LIST.$stream" "{\"offset\":$offset}"
  offset=$(next_page .consumers)
  [ "$offset" = "done" ] && break
done

: >"$work/subject-pages"
for family in \
  'notifications.dispatch.issue.>' \
  'notifications.agent.>' \
  'notifications.envoy.exceptions.notifications.agent.>' \
  'notifications.envoy.kept.>'; do
  offset=0
  while :; do
    request subjects "$family $offset" "\$JS.API.STREAM.INFO.$stream" "{\"subjects_filter\":\"$family\",\"offset\":$offset}"
    jq -c . "$work/out" >>"$work/subject-pages" 2>/dev/null
    offset=$(next_page .state.subjects)
    [ "$offset" = "done" ] && break
  done
done

: >"$work/old-subjects"
if [ -n "${FORMS_JQ:-}" ]; then
  printf '%s\n' "$FORMS_JQ" >"$work/legacy-subjects-gate-forms.jq"
  jq -r -L "$work" 'include "legacy-subjects-gate-forms"; try (.state.subjects | objects | keys[] | select(old_form)) catch empty' \
    "$work/subject-pages" 2>/dev/null | sort -u >"$work/old-subjects"
fi
old_last_max=${OLD_LAST_MAX:-1000}
head -n "$old_last_max" "$work/old-subjects" >"$work/old-subjects-read"
while IFS= read -r subject; do
  n req --raw "\$JS.API.STREAM.MSG.GET.$stream" "$(jq -cn --arg s "$subject" '{last_by_subj: $s}')" >"$work/msg" 2>"$work/err"
  status=$?
  jq -c 'if type == "object" then {type, error, message: (if (.message | type) == "object" then {subject: .message.subject, seq: .message.seq, time: .message.time} else null end)} else error("no object") end' \
    "$work/msg" >"$work/out" 2>/dev/null || : >"$work/out"
  emit old_last "$subject" "$status"
done <"$work/old-subjects-read"
printf '%s' "$(($(wc -l <"$work/old-subjects") - $(wc -l <"$work/old-subjects-read")))" >"$work/out"
: >"$work/err"
emit old_last_skipped "$old_last_max" 0

n kv ls "$bucket" >"$work/out" 2>"$work/err"
status=$?
emit interest_keys - "$status"
if [ "$status" = 0 ]; then
  cp "$work/out" "$work/keys"
  while IFS= read -r key; do
    case "$key" in
      '') continue ;;
      *[!A-Za-z0-9_=./-]*)
        printf '%s' "$key" >"$work/out"
        : >"$work/err"
        emit interest_unread - 1
        continue
        ;;
    esac
    n kv get "$bucket" "$key" --raw >"$work/record" 2>"$work/err"
    status=$?
    if [ "$status" = 0 ]; then
      jq -c 'if type == "object" then {session_id, topics} else error("the record is no JSON object") end' "$work/record" >"$work/out" 2>>"$work/err" || : >"$work/out"
    else
      : >"$work/out"
    fi
    emit interest "$key" "$status"
  done <"$work/keys"
fi

printf 'end\t-\t0\t\t\n'
