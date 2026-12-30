import type { Control } from "./controls";

/** @internal Libraries that go wrong with a place that an answer shows lower, a recovery, or the end of the session. */
export const ENDING_CONTROLS: readonly Control[] = [
  {
    name: "84 a new place waits for the pause of an old one",
    edits: [
      [
        "session-calls.ts",
        "  if (turn.state.lanes.receipt.isRepair && isPlaceNew(turn.state.mailbox))\n",
        "  if (turn.now < 0 && isPlaceNew(turn.state.mailbox))\n",
      ],
      [
        "session-calls.ts",
        "  if (!(turn.state.lanes.receipt.isRepair && isNews) && !can(turn, turn.state.lanes.receipt))\n",
        "  if (!(turn.now < 0 && isNews) && !can(turn, turn.state.lanes.receipt))\n",
      ],
    ],
    expects: /^receipts: a place that was never sent/,
    isAlone: true,
  },
  {
    name: "85 a place that an answer shows lower goes again at once",
    edits: [
      [
        "session-answers.ts",
        '  settle(turn, "receipt", call, !isLower);\n',
        '  settle(turn, "receipt", call, true);\n',
      ],
    ],
    expects: /^receipts: a place that an answer showed lower goes again before/,
  },
  {
    name: "86 a place that was sent once is never owed again",
    edits: [
      [
        "mailbox.ts",
        "  return at !== undefined && (state.answered === undefined || at.seq > state.answered.seq)\n",
        "  return at !== undefined &&\n    (state.answered === undefined || at.seq > state.answered.seq) &&\n    (state.answered === undefined || at.seq > (state.sentPlace ?? 0n))\n",
      ],
    ],
    expects: /^receipts: a place that an answer showed lower never/,
    isAlone: true,
  },
  {
    name: "87 a recovery waits for mail before it reads",
    edits: [
      [
        "mailbox.ts",
        "  return { ...state, readsFrom: state.reads, isReadOwed: true };\n",
        "  return { ...state, readsFrom: state.reads };\n",
      ],
    ],
    expects: /^follows: no read follows the sign-in after a lost list/,
    isAlone: true,
  },
  {
    name: "88 a list goes again after the host has ended the session",
    edits: [["session-calls.ts", "    (end.forever ||\n      end.sent ||\n", "    (end.sent ||\n"]],
    expects: /^end: a list goes out after the host has ended/,
    isAlone: true,
  },
  {
    name: "89 the end does not wait for a sign-in that is out",
    edits: [
      [
        "session-calls.ts",
        "(isSigningIn || !hostIsDone(turn.state.row)",
        "(!hostIsDone(turn.state.row)",
      ],
    ],
    expects: /^end: the end goes out before the answer/,
    isAlone: true,
  },
  {
    name: "90 the end names the list from before the answer that it waits for",
    edits: [
      [
        "session.ts",
        '                forever: event.kind === "end",\n                last,\n',
        '                forever: event.kind === "end",\n                listId: turn.state.follows.newestList,\n                last,\n',
      ],
      [
        "session-calls.ts",
        "    const listId = turn.state.follows.newestList;\n",
        "    const listId = end.listId ?? turn.state.follows.newestList;\n",
      ],
    ],
    expects: /^end: the end names another list/,
    isAlone: true,
  },
  {
    name: "91 the end waits for an open question to the host",
    edits: [
      [
        "session-calls.ts",
        "(isSigningIn || !hostIsDone(turn.state.row)",
        "(isSigningIn ||\n        turn.state.follows.hostQuestion !== undefined ||\n        !hostIsDone(turn.state.row)",
      ],
    ],
    expects: /^end: the end of the list waits for something else/,
  },
  {
    name: "92 the end takes the whole bound",
    edits: [
      [
        "session-calls.ts",
        "      turn.now < end.sendAt &&\n      (isSigningIn",
        "      turn.now <= end.last &&\n      (isSigningIn",
      ],
    ],
    expects: /^end: the end of the list waits beyond/,
  },
  {
    name: "93 a copy is given after the host has ended the session",
    edits: [
      [
        "session-delivery.ts",
        '    turn.state.mailbox.reading === "none" ||\n    turn.state.end !== undefined ||\n    !free(turn.state)',
        '    turn.state.mailbox.reading === "none" ||\n    !free(turn.state)',
      ],
    ],
    expects: /^end: the host gets something after/,
  },
  {
    name: "94 other calls go on after the end",
    edits: [
      [
        "session.ts",
        "    if (turn.state.up && !turn.state.end?.sent) {\n",
        "    if (turn.state.up) {\n",
      ],
      [
        "session-calls.ts",
        "    turn.state.mailbox.store === undefined ||\n    turn.state.end?.sent\n",
        "    turn.state.mailbox.store === undefined\n",
      ],
    ],
    expects: /^end: another call goes out after the end/,
  },
  {
    name: "111 the end waits for a receipt that cannot go",
    edits: [["session-calls.ts", "(canSend && owed(turn.state))", "owed(turn.state)"]],
    expects: /^end: the end of the list waits for something else/,
    isAlone: true,
  },
  {
    name: "158 a heartbeat after the end makes a sign-in owed",
    edits: [
      [
        "follows.ts",
        "tell(isEnding ? state : heard(state, word), told",
        "tell(heard(state, word), told",
      ],
    ],
    expects: /^end: the end goes out before a receipt/,
  },
];
