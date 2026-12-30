import type { Control } from "./controls";

/** @internal Libraries that go wrong with a topic that has to wait, with a list call that is too long, or with what another
 * program has changed. */
export const FOLLOW_CONTROLS: readonly Control[] = [
  {
    name: "118 a newer follow of a topic that has to wait goes out at once",
    edits: [
      [
        "follows.ts",
        '  kind === "unfollow" || previous?.until === undefined ? {} : { until: previous.until };\n',
        '  kind === "unfollow" || previous?.until === undefined || previous.until > 0\n    ? {}\n    : { until: previous.until };\n',
      ],
    ],
    expects: /^follows: a follow of a topic that has to wait goes out before its time/,
    isAlone: true,
  },
  {
    name: "119 the end of a topic that has to wait is held until its time",
    edits: [
      [
        "follows.ts",
        '  kind === "unfollow" || previous?.until === undefined ? {} : { until: previous.until };\n',
        "  previous?.until === undefined ? {} : { until: previous.until };\n",
      ],
    ],
    expects: /^follows: the end of a topic that has to wait does not go at once/,
    isAlone: true,
  },
  {
    name: "120 ends that are too long together go out together again",
    edits: [
      [
        "list-answer.ts",
        "  const first = isMixed ? ends.length : Math.ceil(ends.length / 2);\n",
        "  const first = isMixed ? ends.length : ends.length;\n",
      ],
    ],
    expects: /^follows: a call that was too long goes out again with all that it had/,
    isAlone: true,
  },
  {
    name: "121 the follows of a call that was too long go out together",
    edits: [
      [
        "list-answer.ts",
        '  const follows = idsOf("follow").map((id) => [id]);\n',
        '  const together = idsOf("follow");\n  const follows = together.length > 1 && ends.length > 0 ? [together] : together.map((id) => [id]);\n',
      ],
    ],
    expects: /^follows: a follow of a call that was too long does not go alone/,
    isAlone: true,
  },
  {
    name: "122 a follow is told as too long although a saved notice went with it",
    edits: [
      [
        "list-answer.ts",
        "  const isAlone = parts.length === 1 && call.notices.size === 0;\n",
        "  const isAlone = parts.length === 1;\n",
      ],
    ],
    expects: /^follows: the host hears a refusal that the service did not say to it/,
    isAlone: true,
  },
  {
    name: "123 a removal is measured by the first list that named it",
    edits: [
      [
        "removals.ts",
        "        list_seq === null || isOlder(word, removal.list)\n",
        "        list_seq === null || removal.list.list_seq !== null\n",
      ],
    ],
    expects: /^(removals|follows): /,
  },
  {
    name: "124 a topic that is gone is not told where a follow of it waits",
    edits: [
      [
        "list-answer.ts",
        '      !asksTo(state, "unfollow", topic) &&\n      !again.includes(topic)\n',
        '      !asksTo(state, "unfollow", topic) &&\n      !isAdding(topic)\n',
      ],
    ],
    expects: /^follows: a topic leaves the list, and the host does not hear of it/,
    isAlone: true,
  },
  {
    name: "125 a topic is told as gone although an end of it waits",
    edits: [
      [
        "list-answer.ts",
        '      !asksTo(state, "unfollow", topic) &&\n      !again.includes(topic)\n',
        "      !again.includes(topic)\n",
      ],
    ],
    expects: /^follows: a topic is told as taken off, and the list or the host explains it/,
    isAlone: true,
  },
  {
    name: "126 a topic is told as taken on although a follow of it waits",
    edits: [
      [
        "list-answer.ts",
        '(saved !== undefined || state.told.has(topic)) && !asksTo(state, "follow", topic)',
        "(saved !== undefined || state.told.has(topic))",
      ],
    ],
    expects: /^follows: a topic is told as taken on, and the host explains it/,
    isAlone: true,
  },
  {
    name: "127 a topic that has to wait is told as gone",
    edits: [["list-answer.ts", "    ...(stored?.answer.later?.topics ?? []),\n", ""]],
    expects: /^follows: a topic is told as taken off, and the list or the host explains it/,
    isAlone: true,
  },
  {
    name: "152 an older answer ends the word of a removal that the host has saved since",
    edits: [
      ["follows.ts", "    (savedNews < notice && !add.includes(topic));\n", "    savedNews < 0;\n"],
    ],
    expects: /^removals: a list does not say that the host has saved a removal/,
    isAlone: true,
  },
];
