import type { Control } from "./controls";

/** @internal Libraries that go wrong with what a page says beside its copies, or with what a standstill, an older try or the
 * host's word leaves behind. */
export const MAILBOX_CONTROLS: readonly Control[] = [
  {
    name: "128 a gap that a page names while its receipt is out counts as confirmed",
    edits: [
      [
        "mailbox.ts",
        "    ...(named.length === 0 ? {} : { named: [...(receipt.named ?? []), ...named] }),\n",
        "",
      ],
    ],
    expects: /^receipts: a gap that the host has saved does not go at once/,
    isAlone: true,
  },
  {
    name: "129 a gap that a page names after its receipt is told again",
    edits: [
      [
        "mailbox.ts",
        "  current = heldBack(renewGaps(current, page), page, now, random);\n",
        "  current = heldBack(current, page, now, random);\n",
      ],
    ],
    expects: /^3: a gap that the host has saved is told again/,
  },
  {
    name: "130 the read after a recovery waits for what the host has put off",
    edits: [
      [
        "mailbox.ts",
        "  if (!fromPlace && !state.isReadOwed && (!options.isFree || options.hasWaiting)) return undefined;\n",
        "  if (!fromPlace && (!options.isFree || options.hasWaiting)) return undefined;\n",
      ],
    ],
    expects: /^follows: no read follows the sign-in after a lost list/,
    isAlone: true,
  },
  {
    name: "131 the wait of a page of an older try counts for nothing",
    edits: [
      [
        "mailbox.ts",
        "      state: heldBack(renewGaps(next, page), page, now, random),\n",
        "      state: renewGaps(next, page),\n",
      ],
    ],
    expects: /^calls: before_wait \(mail\)/,
    isAlone: true,
  },
  {
    name: "132 a page that brings nothing ends a standstill",
    edits: [
      [
        "session-answers.ts",
        '  settleRead(turn, attempt, next.kind === "page" && (next.copies.length > 0 || isFurther));\n',
        '  settleRead(turn, attempt, next.kind === "page");\n',
      ],
    ],
    expects: /^silence: the reads stand still for two minutes, and the host does not hear of it/,
    isAlone: true,
  },
  {
    name: "133 a refusal that names another mailbox ends a standstill",
    edits: [
      [
        "session-answers.ts",
        "      settleRead(turn, attempt, false);\n",
        "      settleRead(turn, attempt, true);\n",
      ],
    ],
    expects: /^silence: the reads stand still for two minutes, and the host does not hear of it/,
    isAlone: true,
  },
  {
    name: "134 the place goes up to the number before an open copy, whatever stands there",
    edits: [
      [
        "mailbox.ts",
        "    if (one.seq > state.number.seq || isUnfinished(state, one)) break;\n    place = spotOf(one);\n",
        "    if (one.seq > state.number.seq) break;\n    if (isUnfinished(state, one)) {\n      if (place !== undefined && one.seq > place.seq + 1n)\n        place = { ...place, seq: one.seq - 1n, log_seq: one.log_seq - 1n };\n      break;\n    }\n    place = spotOf(one);\n",
      ],
      [
        "mailbox.ts",
        "  if (own === undefined || own.log_seq !== candidate.log_seq || own.log_id !== candidate.log_id)\n    return false;\n",
        "",
      ],
    ],
    expects: /^calls: a receipt names an entry that is no copy and that no page ended with/,
  },
  {
    name: "136 the page of a read that went out long ago is still heard",
    edits: [["mailbox.ts", "const TRY_MS = 120_000;\n", "const TRY_MS = 600_000;\n"]],
    expects: /^7: the host gets a copy that never came/,
  },
  {
    name: "137 what the host wished is added back although it knows no list",
    edits: [
      [
        "list-answer.ts",
        "return afterList(next, hostQuestion.taken, isKnown);",
        "return afterList(next, hostQuestion.taken, true);",
      ],
    ],
    expects: /^follows: an owed sign-in waits for an unrelated save/,
    isAlone: true,
  },
  {
    name: "149 the read after a recovery waits out the pause of an older try",
    edits: [
      [
        "session-answers.ts",
        "open.read.moment === mailbox.reads)) return;\n",
        "!isPast(mailbox, open.read))) return;\n",
      ],
    ],
    expects: /^follows: no read follows the sign-in after a lost list/,
    isAlone: true,
  },
  {
    name: "155 a page from before a put-off copy began the reading anew counts as the first one",
    edits: [
      [
        "mailbox.ts",
        '    reading: state.reading === "none" ? "none" : "again",\n    readsFrom: state.reads,\n',
        '    reading: state.reading === "none" ? "none" : "again",\n    readsFrom: state.reading === "none" ? state.readsFrom : state.reads,\n',
      ],
    ],
    expects: /^calls: before_page \(receipt\)/,
  },
  {
    name: "154 the read after a recovery goes beside a try that nothing has answered",
    edits: [
      [
        "session-answers.ts",
        '  if (attempts.some((open) => open.kind === "mail" && open.read.moment === mailbox.reads)) return;\n',
        "",
      ],
    ],
    expects: /^calls: one_at_a_time \(mail\)/,
    isAlone: true,
  },
  {
    name: "150 a second word on a left mailbox is lost while the read for the first is out",
    edits: [
      [
        "mailbox.ts",
        "  return { ...state, otherStores: new Map(state.otherStores).set(name, state.reads) };\n",
        "  return state.otherStores === undefined\n    ? { ...state, otherStores: new Map([[name, state.reads]]) }\n    : state;\n",
      ],
    ],
    expects: /^calls: no read asks at once which mailbox is the present one/,
    isAlone: true,
  },
  {
    name: "151 a lower answered place stands for the library's own",
    edits: [
      [
        "mailbox.ts",
        "      ...state.passed\n        .filter(({ seq }) => seq <= settled.seq)\n        .slice(-1)\n        .map(spotOf),\n",
        "      spotOf(settled),\n",
      ],
    ],
    expects: /^calls: a receipt names an entry that is no copy and that no page ended with/,
    isAlone: true,
  },
  {
    name: "156 a receipt passes a message that only a dropped copy has shown",
    edits: [
      ["mailbox.ts", "    if (reaches(one.seq, dropped)) break;\n", ""],
      ["mailbox.ts", "  if (reaches(candidate.seq, lowestDropped(state))) return false;\n", ""],
    ],
    expects: /^receipts: a place passes a message that only a dropped copy/,
  },
  {
    name: "157 no read goes for a message that only a late page has shown",
    edits: [
      [
        "mailbox.ts",
        "seq <= state.number.seq && !isPassed(state, id)",
        "seq < 0n && !isPassed(state, id)",
      ],
    ],
    expects: /^calls: no read goes over a message that only a dropped copy/,
    isAlone: true,
  },
  {
    name: "160 no read follows a word on a number above the reading",
    edits: [["mailbox.ts", "state.hasMore || isAhead || state", "state.hasMore || state"]],
    expects: /^calls: no read follows a word on a number above/,
    isAlone: true,
  },
  {
    name: "161 the read for a number above the reading goes again after its page",
    edits: [
      ["mailbox.ts", "since >= after.moment && seq > number.seq", "since >= 0 && seq > number.seq"],
    ],
    expects: /^calls: a second read goes for one word/,
  },
  {
    name: "164 a receipt answered with a mailbox that was left goes again without a pause",
    edits: [["session-answers.ts", "attempt.call, isMoved);", "attempt.call);"]],
    expects: /^6: calls go round without a pause/,
  },
  {
    name: "165 the page that says which mailbox stands ends no pause of the receipt",
    edits: [["session-answers.ts", "if (receipt.isElsewhere && next", "if (turn.now < 0 && next"]],
    expects:
      /^receipts: a (place that was never sent|gap that the host has saved) does not go at once/,
  },
  {
    name: "163 a page goes over the lower number of a message that the host has open",
    edits: [["mailbox.ts", " &&\n        !(open.has(id) && isPassed(state, id))", ""]],
    expects: /^receipts: a place passes a message that only a dropped copy/,
  },
  {
    name: "162 a dropped message holds the place at its newest number alone",
    edits: [
      ["mailbox.ts", "one.id === id && one.seq === seq);", "one.id === id && one.seq <= seq);"],
    ],
    expects: /^receipts: a place passes a message that only a dropped copy/,
  },
];
