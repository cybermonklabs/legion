import type { Control } from "./controls";

const REFUSED = "session-answers.ts";

/** @internal The step without the repairs of what follows a call that the service has called malformed or whose answer comes late. */
export const REFUSED_CONTROLS: readonly Control[] = [
  {
    name: "225 bad_request to a read counts for nothing once the host has put a message off",
    edits: [
      [
        REFUSED,
        "  if (isFromBefore || isLeft) {\n",
        '  if (attempt.kind === "mail" && attempt.read.moment <= mailbox.readsFrom) {\n    defer(turn, attempt, readAtOnce(lanes.mail, turn.now) ?? lanes.mail);\n    return;\n  }\n  if (isFromBefore || isLeft) {\n',
      ],
    ],
    expects: /^calls: after_bad_request \(mail\)/,
  },
  {
    name: "226 a put-off lets a read that has found no list twice go at once",
    edits: [
      [
        REFUSED,
        "next ?? refusedAgain(",
        "(attempt.read.moment <= mailbox.readsFrom ? readAtOnce(lanes.mail, turn.now) : undefined) ?? refusedAgain(",
      ],
    ],
    expects: /^calls: a read that has found no list twice goes again before its pause/,
  },
  {
    name: "227 a page leaves the other tries of its read open",
    edits: [
      [
        "mailbox.ts",
        "    ...endReads(state),\n    pagedFrom: state.reads,\n    number,\n",
        "    readsFrom: state.reads,\n    pagedFrom: state.reads,\n    number,\n",
      ],
    ],
    expects: /^service: a mail is refused as malformed/,
  },
  {
    name: "228 bad_request to a sign-in stops the one that has become due since",
    edits: [
      [
        REFUSED,
        "debts[debt] !== undefined && debts[debt] !== attempt.list.debts[debt]",
        "debts[debt] !== undefined && Object.values(attempt.list.debts).every((one) => one === undefined)",
      ],
    ],
    expects: /^service: a list is refused as malformed/,
  },
  {
    name: "229 an older try counts again once the newer one has its answer",
    edits: [
      [
        REFUSED,
        "  if (attempt.isRepeated) {\n    defer(",
        "  if (turn.state.attempts.some((one) => one.kind === attempt.kind && one.call > attempt.call)) {\n    defer(",
      ],
    ],
    expects: /^service: a (list|mail|receipt|refuse) is refused as malformed/,
  },
  {
    name: "230 the pause of a refused read outlives the regular heartbeat",
    edits: [
      [
        "session-waits.ts",
        "    wait: { ...wait, since: now, missingSince: now,",
        "    wait: { since: now, missingSince: now,",
      ],
    ],
    expects: /^calls: no read asks at once which mailbox is the present one/,
  },
  {
    name: "231 the end does not wait for a receipt that is out once a copy below its place has come",
    edits: [["session-calls.ts", "    isPlaceOut ||\n", ""]],
    expects: /^end: the end goes out before a receipt or a refusal that can still go/,
  },
  {
    name: "232 a refusal called malformed goes on after the page of a mailbox that has come back",
    edits: [
      [
        REFUSED,
        "  defer(turn, attempt, blocked(paceOf(turn, attempt)));\n",
        '  const isBack = attempt.kind === "refuse" && turn.state.mailbox.leftStores.size > 0;\n  defer(turn, attempt, isBack ? paceOf(turn, attempt) : blocked(paceOf(turn, attempt)));\n',
      ],
    ],
    expects: /^calls: after_bad_request \(refuse\)/,
  },
  {
    name: "233 a refusal called malformed goes again once another mailbox is named, without a page",
    edits: [
      [
        "session-refusals.ts",
        "    pending.delete(id);\n    if (refusal.closedUntil",
        "    const { hold, wait, ...rest } = refusal;\n    pending.set(id, rest);\n    if (refusal.closedUntil",
      ],
    ],
    expects: /^calls: after_bad_request \(refuse\)/,
  },
  {
    name: "234 the silence of the mail counts from a change that waited before the sign-in",
    edits: [
      [
        "session.ts",
        "standing([notBefore(lanes.list, mailHeldSince), lanes.mail]",
        "standing([...(isMailHeld(follows) ? [lanes.list] : []), lanes.mail]",
      ],
    ],
    expects:
      /^silence: the host hears of a standstill, and nothing has stood still for two minutes/,
  },
  {
    name: "235 the page of a read leaves the pause of a newer try that has had its answer",
    edits: [[REFUSED, "!isPast(mailbox, read) || isNewestSettled", "!isPast(mailbox, read)"]],
    expects: /^calls: no read of another mailbox goes at once/,
  },
  {
    name: "236 the end does not wait for a read of the mailbox that was left",
    edits: [["session-calls.ts", " || closedUntil < sendAt)", ")"]],
    expects: /^end: the end goes out before a receipt or a refusal that can still go/,
  },
  {
    name: "237 a page from before the list was lost ends the pause of the read that came after it",
    edits: [
      [
        REFUSED,
        "mailbox.pagedFrom === mailbox.reads",
        '!turn.state.attempts.some((open) => open.kind === "mail" && open.call > call)',
      ],
    ],
    expects: /^calls: one_at_a_time \(mail\)/,
  },
  {
    name: "238 a read's no_list counts for nothing once the host has put a message off",
    edits: [
      [
        REFUSED,
        'refusal.code === "no_list" ? mailbox.endedFrom : mailbox.readsFrom',
        "mailbox.readsFrom",
      ],
    ],
    expects: /^follows: a sign-in that is owed does not go at once/,
  },
  {
    name: "239 a receipt that is answered lower is no progress in the pause of a newer one",
    edits: [
      [
        "session-answers.ts",
        '  if (isLower && isClosed(pace, turn.now)) lane(turn, "receipt", answered(pace, turn.now));\n  else if (isLower)',
        "  if (isLower && !isClosed(pace, turn.now))",
      ],
    ],
    expects: /^silence: the host hears that its receipts stand still, and none has for two minutes/,
  },
  {
    name: "240 a sign-in that is owed waits in the pause of a list that was too long",
    edits: [
      [
        "session-answers.ts",
        'if (attempt.list.version === follows.version) defer(turn, attempt, paceOf(turn, attempt));\n      else settle(turn, "list", lastTry(turn, attempt));',
        "defer(turn, attempt, paceOf(turn, attempt));",
      ],
    ],
    expects: /^follows: a sign-in that is owed does not go at once/,
  },
  {
    name: "241 a live copy with a damaged header holds no place",
    edits: [
      [
        "mailbox.ts",
        "const observed = drop(state, store, [copy]);",
        'const observed =\n    "message_id" in copy || ("kind" in copy && copy.kind === "gap")\n      ? drop(state, store, [copy])\n      : state;',
      ],
    ],
    expects: /^calls: no read goes over a message that only a dropped copy has shown/,
  },
  {
    name: "242 the end names no list of a start that another one has overtaken",
    edits: [
      ["session-answers.ts", "  if (isNew) outdate(turn, (one) => isOtherStart(one, list));\n", ""],
    ],
    expects: /^end: the end names another list than the newest that an answer has named/,
  },
  {
    name: "243 a receipt confirms past the present reading",
    edits: [
      [
        "mailbox.ts",
        "    if (one.seq > state.number.seq || isUnfinished(state, one)) break;\n",
        "    if (isUnfinished(state, one)) break;\n",
      ],
      ["mailbox.ts", "  if (candidate.seq > state.number.seq) return false;\n", ""],
    ],
    expects: /^calls: beyond_reading \(receipt\)/,
  },
  {
    name: "244 a read names a reach above each number that it has heard",
    edits: [
      [
        "mailbox.ts",
        "    ...(!checkingStore && reach > 0n ? { reach } : {}),\n",
        "    ...(!checkingStore && reach > 0n ? { reach: reach + 1n } : {}),\n",
      ],
    ],
    expects: /^calls: reach \(mail\)/,
  },
  {
    name: "245 a live copy with a damaged header holds its place for good",
    edits: [
      [
        "mailbox.ts",
        "(since < read.moment && seq <= through)",
        "(id !== undefined && since < read.moment && seq <= through)",
      ],
      [
        "mailbox.ts",
        "seq <= state.number.seq &&\n      (!isPassed(state, id)",
        "seq <= state.number.seq &&\n      id !== undefined &&\n      (!isPassed(state, id)",
      ],
    ],
    expects: /^receipts: a receipt leaves out a finished place/,
  },
];
