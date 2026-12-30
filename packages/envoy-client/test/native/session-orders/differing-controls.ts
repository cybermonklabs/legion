import type { Control } from "./controls";

/** @internal Libraries that go wrong where two copies of the service name different mailboxes, or where a pause goes beyond the end. */
export const DIFFERING_CONTROLS: readonly Control[] = [
  {
    name: "183 a page that names the mailbox of a pause begins its count anew",
    edits: [
      [
        "session-answers.ts",
        '  if (read.mailbox_id === page.mailbox_id) hearHere(turn, { kind: "mail", store: page.mailbox_id });\n',
        '  for (const kind of ["mail", "receipt", "refuse"] as const)\n    hearHere(turn, { kind, store: page.mailbox_id });\n',
      ],
    ],
    expects: /^calls: a call that has heard of another mailbox goes again before its pause/,
  },
  {
    name: "184 a page that names another mailbox than that of a pause ends it",
    edits: [
      [
        "session-answers.ts",
        '  if (read.mailbox_id === page.mailbox_id) hearHere(turn, { kind: "mail", store: page.mailbox_id });\n',
        '  if (read.mailbox_id === page.mailbox_id) hearHere(turn, { kind: "mail", store: page.mailbox_id });\n  update(turn, {\n    elsewhere: turn.state.elsewhere.filter(({ store }) => store === page.mailbox_id),\n  });\n',
      ],
    ],
    expects: /^calls: a call that has heard of another mailbox goes again before its pause/,
  },
  {
    name: "185 the read for a dropped copy names no reach",
    edits: [
      [
        "mailbox.ts",
        "(isAway ? highest : higher(seq, highest))",
        "(isAway || seq > 0n ? highest : higher(seq, highest))",
      ],
    ],
    expects: /^calls: the read for a dropped copy does not name its number as reach/,
  },
  {
    name: "186 no word of another mailbox ends the wait of a page",
    edits: [
      [
        "mailbox.ts",
        "  return state.wait !== undefined && pages < state.wait.page ? state : withWaitOf(state, store);\n",
        "  return state.wait !== undefined && pages >= 0 ? state : withWaitOf(state, store);\n",
      ],
    ],
    expects: /^calls: no read (asks at once which mailbox|of another mailbox goes at once)/,
  },
  {
    name: "187 the end waits for a receipt whose pause goes beyond the bound",
    edits: [
      [
        "session-calls.ts",
        "wait === undefined || wait.until < last;",
        "wait === undefined || wait.until < last || last > 0;",
      ],
    ],
    expects: /^end: the end of the list waits for something else/,
  },
  {
    name: "188 the end waits for a call whose pause after another mailbox goes beyond the bound",
    edits: [
      [
        "session-calls.ts",
        "    elsewhereUntil(elsewhere, { kind, store }) >= last;\n",
        "    elsewhereUntil(elsewhere, { kind, store }) >= last && last < 0;\n",
      ],
    ],
    expects: /^end: the end of the list waits for something else/,
  },
  {
    name: "189 the answer of another mailbox to an older try is not heard",
    edits: [
      [
        "session-answers.ts",
        "  if (past === undefined || turn.now >= past.until || mailbox_id === undefined) return;\n",
        "  if (past === undefined || turn.now >= past.until || mailbox_id === undefined || turn.now > 0) return;\n",
      ],
    ],
    expects: /^calls: no read (asks at once which mailbox|of another mailbox goes at once)/,
  },
];
