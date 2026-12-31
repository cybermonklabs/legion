import type { Control } from "./controls";

/** @internal The step without one repair each, where only a long walk had found the fault. */
export const WALK_CONTROLS: readonly Control[] = [
  {
    name: "265 a definite answer to an older try of a replaced list leaves its newer tries out",
    edits: [
      [
        "session-answers.ts",
        "isNew ? Infinity : lastTry(turn, attempt)",
        "isNew ? Infinity : call",
      ],
    ],
    expects: /^follows: an owed sign-in waits for an unrelated save/,
  },
  {
    name: "266 the end reads no further page for a refusal",
    edits: [
      ["session-calls.ts", "  if (canRead && isRefusalAhead(state)) return true;\n", ""],
      [
        "session-calls.ts",
        '(mailbox.reading !== "none" && !isRefusalAhead(turn.state))',
        'mailbox.reading !== "none"',
      ],
    ],
    expects: /^end: the end goes out before a receipt or a refusal that can still go/,
  },
  {
    name: "267 a refusal holds up no end before the first page of the connection",
    edits: [["session-calls.ts", 'mailbox.reading === "none" || shown.has(id)', "shown.has(id)"]],
    expects: /^end: the end goes out before a receipt or a refusal that can still go/,
  },
];
