import type { Control } from "./controls";

const LOWER_AGAIN =
  '  if (isLower && isClosed(pace, turn.now)) lane(turn, "receipt", answered(pace, turn.now));\n';

/** @internal What a put-off copy may hold, what an answered receipt says of the calls that stand still, and how long a wait
 * that the service has named goes on. */
export const PAUSE_CONTROLS: readonly Control[] = [
  {
    name: "56 the pause of a put-off copy goes on in another mailbox",
    edits: [
      [
        "session-delivery.ts",
        "    gapDemand: undefined,\n    hostPause: undefined,\n",
        "    gapDemand: undefined,\n",
      ],
    ],
    expects: /^calls: no read of another mailbox goes at once/,
    isAlone: true,
  },
  {
    name: "57 a copy of a left mailbox that is put off holds the first read of the new one",
    edits: [
      [
        "session-delivery.ts",
        "      update(turn, { row: leave(row, call) });\n",
        "      update(turn, { row: leave(row, call), hostPause: turn.now + PUT_OFF_MS });\n",
      ],
    ],
    expects: /^calls: no read of another mailbox goes at once/,
    isAlone: true,
  },
  {
    name: "100 the pause of a put-off copy holds the read that asks which mailbox stands",
    edits: [
      [
        "mailbox.ts",
        "const canWait = !state.isReadOwed && state.otherStores === undefined;",
        "const canWait = !state.isReadOwed;",
      ],
    ],
    expects: /^calls: no read asks at once which mailbox is the present one/,
    isAlone: true,
  },
  {
    name: "101 a place that is answered lower again and again counts as a standstill",
    edits: [
      [
        "session-answers.ts",
        "      ...heard(pace, turn.now),\n      ...(isOpen",
        "      ...pace,\n      ...(isOpen",
      ],
      [
        "session.ts",
        '...(lanes.receipt.hold === "repair" ? [] : [lanes.receipt])',
        "...[lanes.receipt]",
      ],
      ["session-waits.ts", 'before.hold === "repair" ? heard(before, now) : before', "before"],
    ],
    expects: /^silence: the host hears that its receipts stand still, and none has for two minutes/,
    isAlone: true,
  },
  {
    name: "102 a lower answer to an older try of a receipt is no progress",
    edits: [
      [
        "session-answers.ts",
        `${LOWER_AGAIN}  else if (isLower)\n`,
        "  if (isLower && !isOpen && !isClosed(pace, turn.now))\n",
      ],
    ],
    expects: /^silence: the host hears that its receipts stand still, and none has for two minutes/,
    isAlone: true,
  },
  {
    name: "103 an answered receipt counts as progress of the reads",
    edits: [
      [
        "session-answers.ts",
        LOWER_AGAIN,
        `  lane(turn, "mail", heard(turn.state.lanes.mail, turn.now));\n${LOWER_AGAIN}`,
      ],
    ],
    expects: /^silence: the reads stand still for two minutes, and the host does not hear of it/,
    isAlone: true,
  },
  {
    name: "104 a new connection ends a wait that the service has named",
    edits: [
      [
        "session-waits.ts",
        "cutTo(wait, Math.max(wait.until, before.closedUntil ?? now))",
        "cutTo(wait, wait.until)",
      ],
    ],
    expects: /^calls: before_wait/,
    isAlone: true,
  },
  {
    name: "105 the last answer ends a wait that the service has named",
    edits: [
      [
        "session-waits.ts",
        "  if (closedUntil === undefined || now >= closedUntil) return {};\n",
        "  if (closedUntil === undefined || now < Infinity) return {};\n",
      ],
    ],
    expects: /^calls: before_wait/,
    isAlone: true,
  },
  {
    name: "106 a shorter wait replaces a longer one that the service named before",
    edits: [
      [
        "session-waits.ts",
        "  const until = Math.max(wait.until, closedUntil);\n",
        "  const until = wait.until;\n",
      ],
    ],
    expects: /^calls: before_wait/,
    isAlone: true,
  },
  {
    name: "108 a read that is refused for want of a list ends the standstill of the reads",
    edits: [
      [
        "session-answers.ts",
        "    defer(turn, attempt, next ?? refusedAgain(lanes.mail, attempt.call, turn.now, turn.random));\n",
        '    settle(turn, "mail", attempt.call);\n',
      ],
    ],
    expects: /^silence: the reads stand still for two minutes/,
    isAlone: true,
  },
  {
    name: "109 a page that brings mail and names a wait ends no standstill",
    edits: [
      [
        "session-answers.ts",
        'next.kind === "page" && (isFurther ||',
        'next.kind === "page" && page.retry_after_ms === undefined && (isFurther ||',
      ],
    ],
    expects: /^silence: the host hears of a standstill, and nothing has stood still/,
    isAlone: true,
  },
  {
    name: "110 a receipt waits for the sign-in",
    edits: [
      [
        "session-calls.ts",
        '  if (reading === "none" || store === undefined) return;\n  const receipt =',
        '  if (reading === "none" || store === undefined || isMailHeld(turn.state.follows)) return;\n  const receipt =',
      ],
    ],
    expects: /^receipts: a place that was never sent does not go at once/,
    isAlone: true,
  },
  {
    name: "138 the time of a not now is not kept beside its message",
    edits: [["session-delivery.ts", "      putAside: new Map(held).set(id, turn.now),\n", ""]],
    expects: /^2: what the host put off comes again before 5 seconds are over/,
    isAlone: true,
  },
  {
    name: "139 a gap stays behind a message that is put off",
    edits: [
      [
        "session-delivery.ts",
        '      row: putBefore(result.row, result.taken.index, (other) => "gap" in other),\n',
        "",
      ],
    ],
    expects: /^2: what stands before a put-off copy waits with it/,
    isAlone: true,
  },
  {
    name: "140 a not now holds the whole row of a session",
    edits: [
      [
        "session.ts",
        '    row: { ...EMPTY_ROW, pause: "from-first-held" },\n',
        "    row: EMPTY_ROW,\n",
      ],
    ],
    expects: /^2: what stands before a put-off copy waits with it/,
    isAlone: true,
  },
  {
    name: "148 the end of another message makes the pause of a put-off one longer",
    edits: [
      [
        "row.ts",
        "    const entries = row.entries.filter((other) => other !== entry);\n",
        '    const entries = row.entries\n      .filter((other) => other !== entry)\n      .map((other) =>\n        other.place.kind === "put-off" || other.place.kind === "gone"\n          ? { ...other, place: { kind: "put-off" as const, at: now } }\n          : other\n      );\n',
      ],
    ],
    expects: /^2: what the host put off does not come again when its 5 seconds are over/,
  },
];
