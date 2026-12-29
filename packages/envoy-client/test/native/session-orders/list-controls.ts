import type { Control } from "./controls";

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
        "    return isAskMarked(state) ? next : queueNews(next, { listWasAsked: true });",
        "    return { ...next, listWasAsked: true };",
      ],
    ],
    expects: /^follows: (a whole list goes out before|a gap says that they slept, and the host)/,
  },
  {
    name: "20 the gap after a lost list says nothing of the follows",
    edits: [
      ["session-answers.ts", "...(first.followsSlept ? { followsSlept: true as const } : {}),", ""],
    ],
    expects: /^follows: (the gap of the first page|the host saves the gap)/,
  },
  {
    name: "21 the library's own list counts as a loss when it comes again",
    edits: [
      [
        "list-answer.ts",
        "  const own = state.base?.log_id === list.log_id ? state.base : base;",
        "  const own = base;\n  void state.base;",
      ],
    ],
    expects: /^follows: the host is asked for its whole list/,
  },
  {
    name: "23 a heartbeat starts a sign-in while the whole list is under way",
    edits: [
      [
        "follows.ts",
        '  if (state.due === "whole") return state;\n  if (state.base !== undefined && state.base.log_id !== word.log_id) return',
        "  if (state.base !== undefined && state.base.log_id !== word.log_id) return",
      ],
    ],
    expects: /^service: whole|^follows: the host is asked for its whole list/,
  },
  {
    name: "24 a late second answer drops the sign-in that is owed",
    edits: [
      [
        "list-answer.ts",
        '  return afterList({ ...adopted, due: "start" }, list, news);',
        '  return state.due === "start" ? queueNews(adopted, news) : afterList({ ...adopted, due: "start" }, list, news);',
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
        'asksTo("follow", word) && !now.has(topic)',
      ],
    ],
    expects: /^follows: a topic is taken on that is not followed/,
  },
  {
    name: "27 a new program forgets that its host was asked for the list",
    edits: [
      [
        "follows.ts",
        "      listWasAsked: options.listWasAsked ?? false,",
        "      listWasAsked: false,",
      ],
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
        '    const next = words === "not-known" ? state : { ...state, changes: withWhole(state, words) };',
        "    const next = state;",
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
        "    if (open !== undefined && !isAnswerBeingSaved(state, open.id)) continue;",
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
    name: "34 the mark of a late word is never over",
    edits: [
      [
        "list-answer.ts",
        "    return state.listWasAsked ? next : queueNews(next, { listAskIsOver: true });",
        "    return next;",
      ],
    ],
    expects: /^follows: the ask for the list is never over/,
  },
  {
    name: "35 a start under another log adds nothing although the mark stands",
    edits: [
      ["list-answer.ts", "  return whole || (start && isAskMarked(state));", "  return whole;"],
    ],
    expects: /^5: the list is not what the host asked for last/,
  },
  {
    name: "55 changed to a remembered whole list ends the sign-in still owed",
    edits: [
      [
        "list-answer.ts",
        '  return afterList({ ...adopted, due: "start" }, list, news);',
        '  if (isRestore(call)) return queueNews({ ...adopted, whole: "none" }, news);\n  return afterList({ ...adopted, due: "start" }, list, news);',
      ],
    ],
    expects: /^follows: a list was lost, and a change goes out/,
  },
  {
    name: "58 a live copy of another log begins a sign-in while the whole list is out",
    edits: [["session-delivery.ts", ' && turn.state.follows.due !== "whole"', ""]],
    expects: /^follows: the host is asked for its whole list, and no list was lost/,
  },
  {
    name: "59 a stored sign-in leaves another sign-in owed",
    edits: [
      [
        "list-answer.ts",
        "...(!call.signIn && due !== undefined ? { due } : {}),",
        '...(due !== undefined ? { due: "start" as const } : {}),',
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
