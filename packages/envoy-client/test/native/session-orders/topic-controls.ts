import type { Control } from "./controls";

/** @internal Libraries that go wrong with a topic that the service takes off, a refusal, or a host that knows no list. */
export const TOPIC_CONTROLS: readonly Control[] = [
  {
    name: "71 a removal is told for each answer that names it",
    edits: [["removals.ts", "topics.filter((topic) => !told.has(topic))", "topics"]],
    expects: /^removals: the host hears twice/,
  },
  {
    name: "72 a heartbeat's removal is taken for told and never told",
    edits: [
      [
        "follows.ts",
        "    ({ topic }) => !state.trying.has(topic)\n",
        "    () => state.askCount < 0\n",
      ],
      [
        "follows.ts",
        "tell(isEnding ? state : heard(state, word), told, takenOff, word, sent)",
        "tell(isEnding ? state : heard(state, word), told, newRemovals(told, word.taken_off), word, sent)",
      ],
    ],
    expects: /^removals: the host never hears that the service took/,
  },
  {
    name: "73 a heartbeat's removal counts while a list adds the topic",
    edits: [
      [
        "follows.ts",
        "    ({ topic }) => !state.trying.has(topic)\n",
        "    () => state.askCount >= 0\n",
      ],
    ],
    expects: /^removals: the host hears of a removal that no answer that counts/,
  },
  {
    name: "74 a follow does not wait for the save of the removal",
    edits: [["session-changes.ts", " &&\n      !isHeldByRemoval(state, word)", ""]],
    expects: /^removals: a follow goes out before/,
  },
  {
    name: "75 a removal is called saved before the host has saved it",
    edits: [
      [
        "follows.ts",
        "    saved: new Map([...state.saved].filter(([topic, notice]) => isOwed(topic, notice))),\n",
        "    saved: new Map([\n      ...[...state.saved].filter(([topic, notice]) => isOwed(topic, notice)),\n      ...removals.map(({ topic }) => [topic, removal.notice] as const),\n    ]),\n",
      ],
    ],
    expects: /^removals: a list calls a topic saved/,
  },
  {
    name: "76 the service never hears that a removal is saved",
    edits: [
      [
        "list-save.ts",
        "  for (const topic of removedBy(entry.news))\n    if (state.told.get(topic)?.notice === id) saved.set(topic, id);\n",
        "",
      ],
    ],
    expects: /^removals: (a list does not say|the service never hears)/,
  },
  {
    name: "77 an older list brings a topic back whose removal is told",
    edits: [
      ["list-answer.ts", "new Set([...told.keys(), ...removals.map(", "new Set([...removals.map("],
      [
        "list-answer.ts",
        "      !told.has(topic) &&\n      !before.has(topic) &&\n",
        "      !before.has(topic) &&\n",
      ],
    ],
    expects: /^removals: the saved list is not that of an answer/,
    isAlone: true,
  },
  {
    name: "78 a stored list loses the topic that its own try has added",
    edits: [
      [
        "list-answer.ts",
        "stillTold(state, list, call, call.add);",
        "stillTold(state, list, call);",
      ],
    ],
    expects: /^removals: the saved list is not that of an answer/,
  },
  {
    name: "79 a removal ends the new follow of its topic too",
    edits: [
      [
        "follows.ts",
        "wordsOnceSaved(state, topic).filter(isOfKnownTopic)",
        "wordsOnceSaved(state, topic)",
      ],
    ],
    expects: /^removals: a removal by the service ends a change/,
  },
  {
    name: "107 a removal ends a follow whose mark goes with a save that waits",
    edits: [
      [
        "follows.ts",
        ".flatMap(({ topic }) => wordsOnceSaved(state, topic).filter(isOfKnownTopic))",
        ".flatMap(({ topic }) => {\n      const word = state.changes.get(topic);\n      return word === undefined ? [] : [...word.before, word].filter(isOfKnownTopic);\n    })",
      ],
    ],
    expects: /^removals: a removal by the service ends a change/,
    isAlone: true,
  },
  {
    name: "80 what was told once stays told",
    edits: [
      [
        "removals.ts",
        "      if (topics.includes(topic) ? !isNewer : savedNews < removal.notice) next.set(",
        "      if (isNewer || savedNews >= 0) next.set(",
      ],
    ],
    expects: /^removals: (the host never hears that the service took|the saved list is not)/,
  },
  {
    name: "81 the list is compared with the one from before the follows were gone",
    edits: [
      [
        "list-answer.ts",
        "  if (lostList?.isGone) return lostList.cameBy === stay ? [] : undefined;\n",
        "",
      ],
      [
        "session-news.ts",
        "(topic) => !news.followsGone && !removed.has(topic)",
        "(topic) => !removed.has(topic)",
      ],
    ],
    expects: /^follows: a topic is taken off that the saved list did not have/,
  },
  {
    name: "82 a refusal ends the change and is not told",
    edits: [
      [
        "list-answer.ts",
        "      refused: newRefusals(state, call, answer, answered),",
        "      refused: newRefusals(state, call, answer, answered).slice(1),",
      ],
    ],
    expects: /^follows: (the host never hears of a refusal|a change has its answer)/,
  },
  {
    name: "83 a removal is told in other words than those of the service",
    edits: [
      [
        "removals.ts",
        ".map((topic) => ({ topic, reason }))",
        '.map((topic) => ({ topic, reason: reason === "" ? reason : "gone" }))',
      ],
    ],
    expects: /^removals: the host hears another reason/,
  },
  {
    name: "96 a topic that the saved list has is told as taken on",
    edits: [
      [
        "list-answer.ts",
        "      !before.has(topic) &&\n      (moved.has(topic)\n",
        "      (moved.has(topic)\n",
      ],
    ],
    expects: /^follows: a topic is taken on that the saved list had already/,
  },
  {
    name: "97 a refusal is told in other words than those of the service",
    edits: [
      [
        "list-answer.ts",
        "  return refused.filter(({ topic, reason, instead }) => {\n",
        '  const others = refused.map((refusal) => ({ ...refusal, reason: "gone" }));\n  return others.filter(({ topic, reason, instead }) => {\n',
      ],
    ],
    expects: /^follows: the host hears a refusal that the service did not say/,
  },
  {
    name: "98 a list with a change does not name the removals that the host has saved",
    edits: [
      [
        "follows.ts",
        "    saved: [...notices.keys()],\n",
        "    saved: changes.length > 0 ? [] : [...notices.keys()],\n",
      ],
    ],
    expects: /^removals: a list does not say that the host has saved/,
  },
  {
    name: "99 the notice of a removal goes into the save of an older list that still waits",
    edits: [
      [
        "session-news.ts",
        "  if (!says) return state;\n",
        "  if (!says) return state;\n  const last = state.news.at(-1);\n  if (state.news.length > 1 && last?.news.list !== undefined && news.list === undefined && news.takenOff.length > 0)\n    return {\n      ...state,\n      news: [\n        ...state.news.slice(0, -1),\n        { ...last, news: { ...last.news, takenOff: [...last.news.takenOff, ...news.takenOff] } },\n      ],\n    };\n",
      ],
    ],
    expects: /^removals: a topic is taken off by the service, and stands in the list/,
    isAlone: true,
  },
  {
    name: "95 a topic that is refused in a remembered list is told as changed elsewhere",
    edits: [
      [
        "list-answer.ts",
        "own.has(topic) || told?.reason !== reason || told.instead !== instead",
        "own.has(topic) || (!call.whole && (told?.reason !== reason || told.instead !== instead))",
      ],
      ["list-answer.ts", "    ...(stored?.answer.refused.map(({ topic }) => topic) ?? []),\n", ""],
    ],
    expects: /^follows: the host never hears of a refusal/,
    isAlone: true,
  },
  {
    name: "17 a sign-in counts as another try of the list that is out",
    edits: [
      [
        "follows.ts",
        "  const isReplacing = start !== undefined && start !== before.signInOut;\n",
        "  const isReplacing = start !== undefined && before.calls < 0;\n",
      ],
    ],
    expects: /^calls: one_at_a_time \(list\)/,
  },
  {
    name: "159 a heartbeat ends no removal of a topic whose call is out",
    edits: [
      [
        "follows.ts",
        "  const told = stillTold(state, word, sent);\n",
        "  const told = new Map([\n    ...stillTold(state, word, sent),\n    ...[...state.told].filter(([topic]) => state.trying.has(topic)),\n  ]);\n",
      ],
    ],
    expects: /^removals: a list calls a topic saved whose removal/,
  },
  {
    name: "166 a list that was overtaken twice goes again at once",
    edits: [["session-waits.ts", "if (nth < 2) return", "if (nth < 99) return"]],
    expects: /^calls: a list that another program has overtaken again goes before its pause/,
  },
  {
    name: "167 a list that was overtaken twice waits as after more tries",
    edits: [["session-waits.ts", "repeatPause(nth - 1, random)", "repeatPause(nth + 1, random)"]],
    expects: /^calls: a list that another program has overtaken again goes later than its pause/,
  },
];
