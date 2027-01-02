(.items[0] // {}) as $e
| ($move
    | if startswith("answer:") then {kind: "answer", value: .[7:], type: "ask.answered"}
      elif startswith("approve:") then {kind: "approve", value: .[8:], type: "artifact.approved"}
      elif startswith("status:") then {kind: "status", value: .[7:], type: "issue.updated"}
      else {kind: "status", value: ., type: "issue.updated"}
      end) as $m
| [
    (if $e.id != $id then "no event \($id) in the feed" else empty end),
    (if $e.issue_key != $issue then "issue is \($e.issue_key), not \($issue)" else empty end),
    (if ($e.id // 0) <= $head then "id \($e.id) is not above the head \($head) read before the move" else empty end),
    (if $e.type != $m.type then "type is \($e.type), not \($m.type)" else empty end),
    (if $e.actor.kind != "user" then "actor kind is \($e.actor.kind), not user" else empty end),
    (if $e.actor.id != $person then "actor id is \($e.actor.id), not \($person)" else empty end),
    (if $e.actor.proven != true then "actor proven is \($e.actor.proven), not true" else empty end),
    (if $e.actor.act != null then "actor has an act: \($e.actor.act | tojson)" else empty end),
    (if ($e.actor.act.session // null) != null then "actor acts for session \($e.actor.act.session)" else empty end),
    (if $m.kind == "status" and $m.value != "" and ($e.payload.status != $m.value or (($e.payload.changed // []) | index("status")) == null)
      then "payload changes no status to \($m.value): status \($e.payload.status), changed \($e.payload.changed)" else empty end),
    (if $m.kind == "answer" and $e.payload.id != $m.value
      then "payload answers ask \($e.payload.id), not \($m.value)" else empty end),
    (if $m.kind == "approve" and $e.payload.artifact_id != $m.value
      then "payload approves document \($e.payload.artifact_id), not \($m.value)" else empty end)
  ] as $failed
| {
    check: "event",
    event_id: $id,
    issue: $issue,
    head_before: $head,
    move: $move,
    pass: ($failed | length == 0),
    failed: $failed,
    event: {
      id: $e.id,
      seq: $e.seq,
      issue_key: $e.issue_key,
      type: $e.type,
      actor: $e.actor,
      status: $e.payload.status,
      changed: $e.payload.changed,
      ask_id: (if $e.type == "ask.answered" then $e.payload.id else null end),
      answer: (if $e.type == "ask.answered" then $e.payload.answer else null end),
      artifact_id: $e.payload.artifact_id,
      version: (if $e.type == "artifact.approved" then $e.payload.version else null end),
      created_at: $e.created_at
    }
  }
