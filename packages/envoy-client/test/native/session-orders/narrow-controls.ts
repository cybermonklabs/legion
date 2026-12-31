import type { Control } from "./controls";

const OMITS = /^calls: a new reading omits the highest dropped copy from reach/;

export const NARROW_CONTROLS: readonly Control[] = [
  {
    name: "168 an id is forgotten while a read from the start is owed",
    edits: [
      [
        "mailbox.ts",
        "    reasonToStartOver(state) !== undefined ||\n    [...state",
        "    [...state",
      ],
    ],
    expects: /^3: a confirmed copy is given again/,
  },
  {
    name: "169 a page that brings only what the host has had ends the standstill of the reads",
    edits: [["session-answers.ts", "next.copies.some(isUnasked)", "page.copies.length > 0"]],
    expects: /^silence: the reads stand still for two minutes/,
  },
  {
    name: "170 follows without a change of the host go out together again after a call that was too long",
    edits: [
      [
        "list-answer.ts",
        "split: [...parts.map((ids) => ({ ids, isApart })), ...state.split]",
        'split: [...parts.filter((ids) => ids.every((id) => !id.includes("/"))).map((ids) => ({ ids, isApart })), ...state.split]',
      ],
    ],
    expects:
      /^follows: a (call that was too long goes out again|follow of a call that was too long)/,
  },
  {
    name: "171 a topic that waits goes out again after the save of its removal",
    edits: [
      [
        "list-save.ts",
        "    if (last === undefined) continue;\n",
        "    if (last === undefined) {\n      if (word.until !== undefined) changes.set(topic, word);\n      continue;\n    }\n",
      ],
    ],
    expects:
      /^follows: a topic goes out that the host does not ask for|^silence: the host hears that a topic waits/,
  },
  {
    name: "172 each save that waits keeps the pause of a list that was overtaken",
    edits: [
      [
        "follows.ts",
        "  isListWithHost(state) ||\n  [...state.changes",
        "  isListWithHost(state) ||\n  state.news.length > 0 ||\n  [...state.changes",
      ],
    ],
    expects: /^calls: a list that another program has overtaken again goes later than its pause/,
  },
  {
    name: "173 a gap waits behind a copy that the library no longer holds",
    edits: [
      [
        "session-delivery.ts",
        '"mail" in item && place.kind !== "open");\n  return first',
        '"mail" in item && place.kind === "waiting");\n  return first',
      ],
    ],
    expects: /^2: what stands before a put-off copy waits with it/,
  },
  {
    name: "174 each connection asks which mailbox stands once one was left",
    edits: [
      [
        "mailbox.ts",
        "  const checkingStore = state.otherStores !== undefined;\n",
        '  const checkingStore =\n    state.otherStores !== undefined ||\n    (state.reading === "none" && state.leftStores.size > 0);\n',
      ],
    ],
    expects: OMITS,
  },
  {
    name: "175 a page from before a list of another log is dropped with its numbers",
    edits: [
      [
        "session-answers.ts",
        "  if (isLost) owesRead(turn);\n",
        '  if (isLost || result.status === "changed") owesRead(turn);\n',
      ],
      ["mailbox.ts", "    next = hearReach(next, page.mailbox_id, top);\n", ""],
    ],
    expects: /^1: mail that the library heard of is not read before a heartbeat helps/,
  },
  {
    name: "176 the page of an older try gives its copies and leaves the number",
    edits: [
      [
        "mailbox.ts",
        "  const number = from === undefined ||",
        "  const number = after.moment < state.reads ? current.number : from === undefined ||",
      ],
    ],
    expects: /^receipts: a place that was never sent does not go at once/,
  },
  {
    name: "177 a list of the service is news in full where the host does not know its own",
    edits: [
      [
        "list-answer.ts",
        "return afterList(next, hostQuestion.taken, isKnown);",
        'return afterList(isKnown ? next : { ...next, savedList: { topics: [], at: { logId: "", listSeq: 0n, write: "" } } }, hostQuestion.taken, isKnown);',
      ],
    ],
    expects: /^follows: a topic is taken on without a saved list/,
  },
  {
    name: "179 each read names the number that it has reached",
    edits: [
      [
        "mailbox.ts",
        "    state.reach\n  );\n",
        "    higher(state.reach, state.number.seq)\n  );\n",
      ],
    ],
    expects: /^calls: reach \(mail\)/,
  },
  {
    name: "182 the ask for the list is over while the host is asked once more",
    edits: [
      [
        "list-save.ts",
        "    state.hostQuestion !== undefined ||\n    state.news.some(",
        "    state.news.some(",
      ],
    ],
    expects: /^follows: the ask for the list is over before the host has saved/,
  },
];
