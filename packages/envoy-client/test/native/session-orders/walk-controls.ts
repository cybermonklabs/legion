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
  {
    name: "273 a removal that outlives a stored is called saved again at once",
    edits: [
      [
        "session-answers.ts",
        'result.status === "stored" && saved.get(topic) === notice',
        "saved.get(topic) === notice && notice < 0",
      ],
    ],
    expects: /^calls: a list that only calls removals saved goes again before its pause/,
  },
  {
    name: "274 list_too_large to an older try of a replaced list leaves its newer tries out",
    edits: [
      [
        "session-answers.ts",
        'else settle(turn, "list", lastTry(turn, attempt));\n      return;',
        'else settle(turn, "list", attempt.call);\n      return;',
      ],
    ],
    expects: /^follows: an owed sign-in waits for an unrelated save/,
  },
  {
    name: "270 a list of the same stay lacks a topic, and the host hears that it is added back",
    edits: [
      [
        "list-answer.ts",
        "if (!isLower && !((whole || isByMark) && isUnproved)) return afterList(state, taken, false);",
        "if (!isLower && !((whole || isByMark) && isUnproved)) return afterList(state, taken, true);",
      ],
    ],
    expects: /^follows: a topic is told as taken on that the list lacks, and nothing adds it back/,
  },
  {
    name: "271 a receipt that was answered with a lower place stands still where no repeat can go",
    edits: [
      [
        "session.ts",
        '...(lanes.receipt.hold === "repair" ? [] : [lanes.receipt])',
        "...[lanes.receipt]",
      ],
    ],
    expects: /^silence: the host hears that its receipts stand still, and none has for two minutes/,
  },
  {
    name: "272 the silence of a repeat begins with the lower place before it",
    edits: [
      ["session-waits.ts", 'before.hold === "repair" ? heard(before, now) : before', "before"],
    ],
    expects: /^silence: the host hears that its receipts stand still, and none has for two minutes/,
  },
];
