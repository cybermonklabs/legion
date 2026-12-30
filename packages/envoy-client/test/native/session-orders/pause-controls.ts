import type { Control } from "./controls";

const LOWER_AGAIN = "  if (isLower && !isClosed(pace, turn.now))\n";

/** @internal What a put-off copy may hold, what an answered receipt says of the calls that stand still, and how long a wait
 * that the service has named goes on. */
export const PAUSE_CONTROLS: readonly Control[] = [
  {
    name: "56 the pause of a put-off copy goes on in another mailbox",
    edits: [["session-delivery.ts", "    hostPause: undefined,\n    attempts", "    attempts"]],
    expects: /^calls: no read of another mailbox goes at once/,
    isAlone: true,
  },
  {
    name: "57 a copy of a left mailbox that is put off holds the first read of the new one",
    edits: [
      [
        "session-delivery.ts",
        "hostPause: isOfLeftMailbox ? turn.state.hostPause : turn.now + PUT_OFF_MS,",
        "hostPause: turn.now + PUT_OFF_MS,",
      ],
    ],
    expects: /^calls: no read of another mailbox goes at once/,
    isAlone: true,
  },
  {
    name: "100 the pause of a put-off copy holds the read that asks which mailbox stands",
    edits: [
      [
        "session-calls.ts",
        "until: turn.state.mailbox.otherStore === undefined ? turn.state.hostPause : undefined,",
        "until: turn.state.hostPause,",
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
        "{ ...heard(pace, turn.now), ...(isOpen ? {} : { isRepair: true }) }",
        "{ ...pace, ...(isOpen ? {} : { isRepair: true }) }",
      ],
    ],
    expects: /^silence: the host hears of a standstill, and nothing has stood still/,
    isAlone: true,
  },
  {
    name: "102 a lower answer to an older try of a receipt is no progress",
    edits: [
      [
        "session-answers.ts",
        LOWER_AGAIN,
        "  if (isLower && !isOpen && !isClosed(pace, turn.now))\n",
      ],
    ],
    expects: /^silence: the host hears of a standstill, and nothing has stood still/,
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
        "wait: { ...wait, until: Math.max(wait.until, before.closedUntil ?? now) } };",
        "wait };",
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
];
