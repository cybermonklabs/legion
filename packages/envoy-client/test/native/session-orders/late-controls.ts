import type { Control } from "./controls";

/** @internal Libraries that go wrong with what comes late: a page from before a sign-in or a restore, an old word on the
 * mailbox, or a follow that is made after its list was taken in. */
export const LATE_CONTROLS: readonly Control[] = [
  {
    name: "112 a page from before the sign-in of a recovery moves the place",
    edits: [
      [
        "mailbox.ts",
        "after.moment <= state.readsFrom || (isOther",
        "(after.moment <= state.readsFrom && !state.isReadOwed) || (isOther",
      ],
    ],
    expects: /^calls: (beyond_reading|before_page) \(receipt\)/,
  },
  {
    name: "113 a doubt about the mailbox ends the wait that its page has named",
    edits: [
      [
        "mailbox.ts",
        "  if (isWaiting(state, options.now)) return undefined;\n",
        "  if (isWaiting(state, options.now) && state.otherStores === undefined) return undefined;\n",
      ],
    ],
    expects: /^calls: before_wait \(mail\)/,
    isAlone: true,
  },
  {
    name: "114 two tries of the first page that name two mailboxes start no new read",
    edits: [
      [
        "mailbox.ts",
        "    if (isOther && !state.leftStores.has(page.mailbox_id)) next = hearOther(next, page.mailbox_id);\n",
        "",
      ],
    ],
    expects: /^calls: disagreeing first-page and live mailboxes/,
    isAlone: true,
  },
  {
    name: "116 the end waits for a receipt only while it is out",
    edits: [
      [
        "session-calls.ts",
        '((!isHeld && (goes(lanes.receipt) || (lanes.receipt.hold === "repair" && hasNews(state)))) ||\n        isOut("receipt"))',
        '(isOut("receipt"))',
      ],
    ],
    expects: /^end: the end goes out before a receipt or a refusal/,
    isAlone: true,
  },
  {
    name: "117 the end does not wait for the first page that a receipt needs",
    edits: [
      [
        "session-calls.ts",
        "  if (confirmable(state).length > 0) return true;\n",
        "  return confirmable(state).length > 0;\n",
      ],
    ],
    expects: /^end: the end goes out before a receipt or a refusal/,
    isAlone: true,
  },
  {
    name: "283 the end waits for the first page of a connection though each receipt has its answer",
    edits: [
      [
        "session-calls.ts",
        "      [...numbers].some(([name, seq]) => name !== store || seq > (answered?.seq ?? -1n))\n  );",
        "      [...numbers].some(([name, seq]) => name !== store || seq > (answered?.seq ?? -1n))\n  ) || answered !== undefined;",
      ],
    ],
    expects: /^end: the end of the list waits for something else than a sign-in that is out/,
  },
  {
    name: "284 a late success of a receipt that names its own mailbox starts a read",
    edits: [
      [
        "session-answers.ts",
        "|| mailbox_id === naming?.store) return;",
        '|| ("refusal" in answer && mailbox_id === naming?.store)) return;',
      ],
    ],
    expects: /^calls: a read asks which mailbox stands, and no other one has been named/,
  },
  {
    name: "285 the end waits for the pause of a lower place though no answer called the receipt malformed",
    edits: [
      [
        "session-calls.ts",
        '(goes(lanes.receipt) || (lanes.receipt.hold === "repair" && hasNews(state)))',
        '(goes(lanes.receipt) || lanes.receipt.hold === "repair")',
      ],
    ],
    expects: /^end: the end of the list waits for something else than a sign-in that is out/,
  },
  {
    name: "286 a whole list makes the wait of a topic that it holds longer",
    edits: [
      [
        "list-answer.ts",
        "  const changes = new Map(state.changes);\n  const answered: string[] = [];",
        "  const changes = new Map(\n    [...state.changes].map(([topic, { until, ...word }]) => [\n      topic,\n      until === undefined ? word : { ...word, until: until + (call.whole ? 5_000 : 0) },\n    ])\n  );\n  const answered: string[] = [];",
      ],
    ],
    expects: /^calls: a list that another program has overtaken again goes later than its pause/,
  },
  {
    name: "287 a put-off copy waits longer once another one stands behind it",
    edits: [
      [
        "row.ts",
        "    if (now < place.at + PUT_OFF_MS) return { from, at: place.at + PUT_OFF_MS };",
        "    const until = place.at + PUT_OFF_MS * (from + 1 < entries.length ? 3 : 1);\n    if (now < until) return { from, at: until };",
      ],
    ],
    expects: /^2: what the host put off does not come again when its 5 seconds are over/,
  },
  {
    name: "289 the end waits for the pause of a receipt whose tries were of no use",
    edits: [
      [
        "session-calls.ts",
        "((!isHeld && (goes(lanes.receipt) ||",
        "((!isHeld && (goes(lanes.receipt) || lanes.receipt.hold === undefined ||",
      ],
    ],
    expects: /^end: the end of the list waits for something else than a sign-in that is out/,
  },
  {
    name: "290 a page that shows a receipt's place lower counts only in the present mailbox",
    edits: [
      [
        "mailbox.ts",
        "    read.after.has(session) || receipt.mailbox_id !== page.mailbox_id\n",
        "    read.after.has(session) || state.store !== receipt.mailbox_id || receipt.mailbox_id !== page.mailbox_id\n",
      ],
    ],
    expects: /^end: the end goes out, and a receipt or a refusal that can go has never gone out/,
  },
  {
    name: "291 two reads in a row that found no list leave no pause",
    edits: [
      [
        "session-waits.ts",
        "wait && { ...wait, tries: refused }, 30_000);\n  const until = Math.max(Math.min(wait?.until ?? Infinity, pause.until), closedUntil);",
        "wait && { ...wait, tries: refused }, 30_000);\n  const until = Math.max(Math.min(now, wait?.until ?? Infinity, pause.until), closedUntil);",
      ],
    ],
    expects: /^calls: a read that has found no list twice goes again before its pause/,
  },
  {
    name: "292 a call that the service has called malformed rests until the regular heartbeat is answered",
    edits: [
      ["session.ts", "      regularBeat(turn);", ""],
      [
        "session.ts",
        "  if (event.fence.connection !== turn.state.version || turn.state.end?.sent) return;",
        "  if (event.fence.connection !== turn.state.version || turn.state.end?.sent) return;\n  regularBeat(turn);",
      ],
    ],
    expects: /^1: mail that the library heard of is not read before a heartbeat helps/,
  },
  {
    name: "293 a list that states the program's new rights leaves no pause where other programs overtake it",
    edits: [
      [
        "session-answers.ts",
        '  if (result.status === "changed" && !isQuestion(list) && !isPassive(follows, turn.now)) {',
        '  const isForeign = result.status === "changed" && result.context_id !== follows.under.own?.context_id;\n  const isForRights =\n    list.debts.rights !== undefined && !list.start && list.changes.length === 0 && !isForeign;\n  if (\n    result.status === "changed" &&\n    !isQuestion(list) &&\n    !isForRights &&\n    !isPassive(follows, turn.now)\n  ) {',
      ],
    ],
    expects: /^calls: a list that another program has overtaken again goes before its pause/,
    isAlone: true,
  },
  {
    name: "294 the end does not wait for a refusal by the library itself",
    edits: [
      [
        "session-refusals.ts",
        "}\n\nexport function refusalOf(",
        "  readonly own?: ReadonlySet<string>;\n}\n\nexport function refusalOf(",
      ],
      [
        "session-refusals.ts",
        "  return { pending, reasons, closed };",
        "  return { ...state, pending, reasons, closed };",
      ],
      [
        "session-delivery.ts",
        "  const { row } = turn.state;\n  update(turn, {",
        "  const { row, refusals } = turn.state;\n  update(turn, {\n    refusals: { ...refusals, own: new Set([...(refusals.own ?? []), mail.message_id]) },",
      ],
      [
        "session-calls.ts",
        "        (canShow(id) && isRefusalInTime(state, refusal)) ||",
        "        (canShow(id) && !refusals.own?.has(id) && isRefusalInTime(state, refusal)) ||",
      ],
    ],
    expects: /^end: the end goes out before a receipt or a refusal that can still go/,
    isAlone: true,
  },
  {
    name: "295 the end waits for a new place whose receipt has to wait beyond the bound",
    edits: [
      [
        "session-calls.ts",
        '      ((!isHeld && (goes(lanes.receipt) || (lanes.receipt.hold === "repair" && hasNews(state)))) ||',
        '      ((!isHeld && (goes(lanes.receipt) || isPlaceNew(mailbox) || (lanes.receipt.hold === "repair" && hasNews(state)))) ||',
      ],
    ],
    expects: /^end: the end of the list waits for something else than a sign-in that is out/,
    isAlone: true,
  },
  {
    name: "296 a gap of a full record says nothing of the follows that slept where a sign-in is newer than its read",
    edits: [
      [
        "session-answers.ts",
        '      ...(isRecoveryOpen(turn.state.follows) && gap.kind === "lost" && gap.session === name\n',
        '      ...(isRecoveryOpen(turn.state.follows) && gap.kind === "lost" && gap.session === name &&\n      !(page.gaps_full === true && turn.state.attempts.some((one) => one.kind === "list" && one.list.start && one.call > call))\n',
      ],
    ],
    expects: /^follows: a gap that a page of the recovery has brought does not say that they slept/,
    isAlone: true,
  },
];
