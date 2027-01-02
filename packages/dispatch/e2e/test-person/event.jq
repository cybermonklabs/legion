(.items[0] // {}) as $e
| [
    (if $e.id != $id then "no event \($id) in the feed" else empty end),
    (if $e.issue_key != $issue then "issue is \($e.issue_key), not \($issue)" else empty end),
    (if ($e.id // 0) <= $head then "id \($e.id) is not above the head \($head) read before the move" else empty end),
    (if $e.type != "issue.updated" then "type is \($e.type), not issue.updated" else empty end),
    (if $e.actor.kind != "user" then "actor kind is \($e.actor.kind), not user" else empty end),
    (if $e.actor.id != $person then "actor id is \($e.actor.id), not \($person)" else empty end),
    (if $e.actor.proven != true then "actor proven is \($e.actor.proven), not true" else empty end),
    (if $e.actor.act != null then "actor has an act: \($e.actor.act | tojson)" else empty end),
    (if ($e.actor.act.session // null) != null then "actor acts for session \($e.actor.act.session)" else empty end),
    (if $status != "" and ($e.payload.status != $status or (($e.payload.changed // []) | index("status")) == null)
      then "payload changes no status to \($status): status \($e.payload.status), changed \($e.payload.changed)" else empty end)
  ] as $failed
| {
    check: "event",
    event_id: $id,
    issue: $issue,
    head_before: $head,
    pass: ($failed | length == 0),
    failed: $failed,
    event: {id: $e.id, seq: $e.seq, issue_key: $e.issue_key, type: $e.type, actor: $e.actor, status: $e.payload.status, changed: $e.payload.changed, created_at: $e.created_at}
  }
