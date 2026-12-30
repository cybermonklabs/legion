import type { Control } from "./controls";

type Edit = Control["edits"][number];

/** @internal An answer to another try of a list counts although one try has its answer. */
export const SECOND_ANSWER: readonly Edit[] = [
  [
    "session-answers.ts",
    'settle(turn, "list", isNew ? Infinity : call, !(isLost && attempt.list.whole));',
    'settle(turn, "list", call, !(isLost && attempt.list.whole));',
  ],
  [
    "list-answer.ts",
    "const { otherList, ...rest } = counted(state);",
    "const { otherList, ...rest } = { ...counted(state), answeredCall: call.call };",
  ],
];

export const LIST_CONTROLS: readonly Control[] = [
  {
    name: "18 a topic leaves the list untold",
    edits: [
      [
        "list-answer.ts",
        '    takenOff: [...removals, ...gone.map((topic) => ({ topic, reason: "changed_elsewhere" }))],',
        "    takenOff: [...removals],",
      ],
    ],
    expects: /^follows: a topic leaves the list/,
  },
  {
    name: "19 the remembered list goes out before the host has saved that it was asked",
    edits: [
      [
        "list-answer.ts",
        '  return queueNews(next, { listWasAsked: true }, { holds: "list" });',
        "  return { ...next, listWasAsked: true };",
      ],
    ],
    expects: /^follows: (a whole list goes out before|a gap says that they slept, and the host)/,
  },
  {
    name: "20 the gap after a lost list says nothing of the follows",
    edits: [
      [
        "session-answers.ts",
        '      ...(isRecoveryOpen(turn.state.follows) && gap.kind === "lost" && gap.session === name\n        ? { followsSlept: true as const }\n        : {}),\n',
        "",
      ],
    ],
    expects: /^follows: (a gap that a page of the recovery|the host saves the gap)/,
  },
  {
    name: "21 the library's own list counts as a loss when it comes again",
    edits: [
      ...SECOND_ANSWER,
      [
        "list-answer.ts",
        "isOther ? whole : list.list_seq < base.list_seq",
        "isOther ? whole : list.list_seq <= base.list_seq || whole",
      ],
    ],
    expects: /^follows: the host is asked for its whole list/,
  },
  {
    name: "23 a heartbeat starts a sign-in while the whole list is under way",
    edits: [
      [
        "follows.ts",
        "  if (state.lostList !== undefined) return state;\n",
        "",
      ],
    ],
    expects: /^calls: whole|^follows: the host is asked for its whole list/,
  },
  {
    name: "24 the host's words on a lower list drop the sign-in that is owed",
    edits: [
      [
        "list-answer.ts",
        "  if (hostQuestion?.taken !== undefined) return afterList(next, hostQuestion.taken, true);",
        "  if (hostQuestion?.taken !== undefined) return afterList({ ...next, debts: {} }, hostQuestion.taken, true);",
      ],
    ],
    expects: /^follows: a list was lost, and a change goes out/,
  },
  {
    name: "26 an older word on a topic counts as asking for it again",
    edits: [
      [
        "list-answer.ts",
        'word.kind === "follow" && !now.has(topic)',
        'asksTo(state, "follow", topic) && !now.has(topic)',
      ],
    ],
    expects: /^follows: a topic is taken on that is not followed/,
    isAlone: true,
  },
  {
    name: "27 a new program forgets that its host was asked for the list",
    edits: [
      [
        "follows.ts",
        "      listWasAsked: options.listWasAsked ?? false,",
        "      listWasAsked: false,",
      ],
      ["follows.ts", "      ...(options.listWasAsked ? { listAsk: 1 } : {}),\n", ""],
    ],
    expects: /^follows:/,
  },
  {
    name: "28 a new program forgets the changes without an answer",
    edits: [["follows.ts", "    options.changes\n  );", "    []\n  );"]],
    expects: /^5:|^follows:/,
  },
  {
    name: "29 the host's late words are dropped where nobody asks any more",
    edits: [
      [
        "list-answer.ts",
        "    ...(isKnown ? { changes: withWhole(state, words) } : {}),",
        "",
      ],
    ],
    expects: /^5: a change of a topic never has an answer/,
  },
  {
    name: "30 a handled copy of a log that is gone is told again and again",
    edits: [
      [
        "session-answers.ts",
        "    handledAnswered: attempt.request.handled ?? turn.state.handledAnswered,",
        "    handledAnswered:\n      attempt.request.handled?.log_id === result.log_id ||\n      attempt.request.handled?.log_id === turn.state.handledAnswered?.log_id\n        ? attempt.request.handled\n        : turn.state.handledAnswered,",
      ],
    ],
    expects: /^6: calls go round without a pause/,
  },
  {
    name: "31 a lost answer to a repeat counts as a standstill of the mail",
    edits: [
      [
        "session-answers.ts",
        "  lane(turn, kind, isRepeated ? answered(pace, turn.now) : {});",
        "  if (!isRepeated) lane(turn, kind, {});",
      ],
      [
        "session-calls.ts",
        "    if (wants[kind]) continue;",
        '    if (wants[kind] || kind !== "list") continue;',
      ],
    ],
    expects: /^silence: the host never hears that its mail moves again/,
  },
  {
    name: "32 a topic in later makes no change while its old answer is being saved",
    edits: [
      [
        "list-answer.ts",
        "    if (open !== undefined && chain(open).some((one) => !isEnding(state, topic, one))) continue;",
        "    if (open !== undefined) continue;",
      ],
    ],
    expects: /^follows: a topic leaves the list, and the host does not hear of it/,
  },
  {
    name: "33 a topic that goes out again is taken off",
    edits: [["list-answer.ts", " &&\n      !isAdding(topic)", ""]],
    expects: /^follows: a topic is taken off that is followed, or that goes out again/,
  },
  {
    name: "34 the library ends the ask for the list and never tells its host",
    edits: [
      [
        "list-save.ts",
        "  const { isPastGaps, ...rest } = state;\n  return queueNews(",
        "  const { isPastGaps, listAsk, ...rest } = state;\n  if (rest.askCount > 0) return rest;\n  return queueNews(",
      ],
    ],
    expects: /^follows: the ask for the list is never over/,
  },
  {
    name: "35 a start under another log adds nothing although the mark stands",
    edits: [
      [
        "list-answer.ts",
        "isOther && start && !whole && state.listWasAsked;",
        "isOther && start && !whole && state.listWasAsked && base === null;",
      ],
    ],
    expects: /^follows: a list is saved before the host has named its own/,
  },
  {
    name: "55 changed to a remembered whole list ends the sign-in still owed",
    edits: [
      [
        "list-answer.ts",
        "  const { base, whole, start, savedNews } = call;\n",
        "  const { base, whole, start, savedNews } = call;\n  if (isRestore(call)) state = { ...state, debts: {} };\n",
      ],
    ],
    expects: /^follows: a list was lost, and a change goes out/,
  },
  {
    name: "58 a live copy of another log begins a sign-in while the whole list is out",
    edits: [
      ["session-delivery.ts", "      turn.state.follows.lostList === undefined &&\n", ""],
    ],
    expects: /^calls: whole|^follows: the host is asked for its whole list/,
  },
  {
    name: "59 a stored sign-in leaves another sign-in owed",
    edits: [
      [
        "list-answer.ts",
        "state.debts.start === call.debts.start",
        "false",
      ],
    ],
    expects: /^calls: unowed_start/,
  },
  {
    name: "60 an old answer clears a wait named by the service",
    edits: [["session-answers.ts", " || isClosed(pace, turn.now)", ""]],
    expects: /^calls: before_wait/,
  },
];
