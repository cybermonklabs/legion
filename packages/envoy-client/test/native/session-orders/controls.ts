import { ENDING_CONTROLS } from "./ending-controls";
import { FOLLOW_CONTROLS } from "./follow-controls";
import { LATE_CONTROLS } from "./late-controls";
import { LIST_CONTROLS } from "./list-controls";
import { MAILBOX_CONTROLS } from "./mailbox-controls";
import { MOVED_CONTROLS } from "./moved-controls";
import { PAUSE_CONTROLS } from "./pause-controls";
import { REVIEW_CONTROLS } from "./review-controls";
import { TOLD_CONTROLS } from "./told-controls";
import { TOPIC_CONTROLS } from "./topic-controls";
export interface Control {
  readonly name: string;
  readonly edits: readonly (readonly [file: string, find: string, put: string])[];
  readonly expects: RegExp;
  readonly isAlone?: boolean;
}
const newest = [
  "mailbox.ts",
  "    if (one.seq > state.number.seq || isUnfinished(state, one)) break;\n",
  "    if (one.seq > state.number.seq) break;\n    if (isUnfinished(state, one)) continue;\n",
] as const;
export const CONTROLS: readonly Control[] = [
  { name: "01 the place moves by the newest handled copy", edits: [newest], expects: /^4:/ },
  {
    name: "02 a new connection keeps its number",
    edits: [
      [
        "mailbox.ts",
        '    tries: new Map(),\n    number: { seq: 0n, log_seq: 0n, log_id: "" },\n    reach: higher(',
        "    tries: new Map(),\n    reach: higher(",
      ],
      [
        "mailbox.ts",
        'const fromPlace = state.reading !== "stands" || checkingStore;',
        'const fromPlace =\n    (state.reading !== "stands" && state.number.seq === 0n) || checkingStore;',
      ],
    ],
    expects: /^1:/,
  },
  {
    name: "04 a read answered late lowers the number",
    edits: [
      [
        "mailbox.ts",
        "from === undefined || through.seq >= current.number.seq ? through : current.number",
        "through",
      ],
    ],
    expects: /^calls: a read names a lower number/,
  },
  {
    name: "07 the row counts a copy as had that it had no room for",
    edits: [
      [
        "mailbox.ts",
        "  const heard = hearReach(observed, store, copy.seq);\n",
        '  const heard = hearReach(observed, store, copy.seq);\n  if (!gate.isFree && "log_id" in copy && state.reading === "stands" && "before" in copy && copy.before === state.number.seq)\n    return { state: { ...heard, number: spotOf(copy) }, kind: "read" };\n',
      ],
    ],
    expects: /^1:|^4:|^2:/,
  },
  {
    name: "08 a live copy goes on while a page is half given",
    edits: [
      [
        "mailbox.ts",
        "    state.hasMore ||\n    isWaiting(state, gate.now) ||\n    gate.hasWaiting ||\n",
        "",
      ],
      [
        "session-delivery.ts",
        "    ingest(turn, [copy.copy], copy.mailbox_id);\n",
        '    ingest(turn, [copy.copy], copy.mailbox_id);\n    const mine = turn.state.row.entries.at(-1);\n    const first = turn.state.row.entries.findIndex(({ place }) => place.kind !== "open");\n    if (mine !== undefined && first !== -1)\n      update(turn, { row: { ...turn.state.row, entries: turn.state.row.entries.toSpliced(-1, 1).toSpliced(first, 0, mine) } });\n',
      ],
    ],
    expects: /^2: the host gets a copy before an older/,
  },
  {
    name: "09 a list for new rights answered changed is not sent again",
    edits: [
      [
        "list-answer.ts",
        "  if (!isLost && !isByMark) return afterList(state, taken, whole && base === null);",
        "  if (!isLost && !isByMark) {\n    const { rights, ...debts } = state.debts;\n    return afterList({ ...state, debts }, taken, whole && base === null);\n  }",
      ],
    ],
    expects: /mail_before_list|^1:|^5:|way out|^calls: a read goes before/,
  },
  {
    name: "10 a topic in later is forgotten",
    edits: [
      [
        "list-answer.ts",
        "    if (later.topics.includes(topic)) continue;\n    answered.push(",
        "    answered.push(",
      ],
    ],
    expects: /^5:|^follows: a change has its answer/,
  },
  {
    name: "11 the library's own change stands behind a newer end of the host",
    edits: [
      [
        "list-answer.ts",
        "    if (isOver(topic) || wordsOnceSaved(state, topic).length > 0) continue;\n",
        "    if (isOver(topic)) continue;\n",
      ],
    ],
    expects: /^follows: a topic goes out that the host does not ask for/,
    isAlone: true,
  },
  {
    name: "12 the check of rule 4 is out and the place is wrong",
    edits: [
      newest,
      [
        "mailbox.ts",
        '  if (state.reading === "none") return false;\n  if (candidate === undefined) return true;',
        "  if (candidate !== undefined || row.length >= 0) return true;",
      ],
    ],
    expects: /^4: the place passes/,
  },
  {
    name: "03 a receipt goes out before the first page of a connection",
    edits: [
      [
        "session-calls.ts",
        'export function callReceipt(turn: Turn): void {\n  if (\n    turn.state.mailbox.reading === "none" ||\n',
        "export function callReceipt(turn: Turn): void {\n  if (\n",
      ],
      [
        "mailbox.ts",
        '  if (state.reading === "none") return undefined;\n  let place: Spot | undefined;',
        "  let place: Spot | undefined;",
      ],
      [
        "mailbox.ts",
        "    if (one.seq > state.number.seq || isUnfinished(state, one)) break;\n",
        '    if ((state.reading !== "none" && one.seq > state.number.seq) || isUnfinished(state, one)) break;\n',
      ],
      [
        "mailbox.ts",
        '  if (state.reading === "none") return false;\n  if (candidate === undefined) return true;',
        '  if (state.reading === "none") return true;\n  if (candidate === undefined) return true;',
      ],
    ],
    expects: /before_page/,
  },
  {
    name: "05 a put-off copy is passed",
    edits: [
      [
        "session-delivery.ts",
        '  } else if ("mail" in item) {',
        '  } else if ("mail" in item && goes !== "read again") {\n    update(turn, { mailbox: complete(turn.state.mailbox, item.mail.message_id, false), row: { ...turn.state.row, entries: turn.state.row.entries.filter((entry) => entry.item !== item) } });\n  } else if ("mail" in item) {',
      ],
    ],
    expects: /^4: the place passes|unfinished/,
  },
  {
    name: "06 a refusal is taken for done before its answer",
    edits: [
      [
        "session-delivery.ts",
        "  const { item, goes } = result.taken;\n",
        '  const { item, goes } = result.taken;\n  if ("mail" in item && (answer === "never" || typeof answer === "object"))\n    update(turn, { mailbox: complete(turn.state.mailbox, item.mail.message_id, false) });\n',
      ],
    ],
    expects: /^4:|unfinished/,
  },
  {
    name: "13 a loop that sends a call again at once",
    edits: [
      [
        "session-waits.ts",
        "return { wait: ask(call, now, random, before.wait, most) };",
        "return { wait: { ...ask(call, now, random, before.wait, most), until: now } };",
      ],
    ],
    expects: /^6:/,
  },
  {
    name: "14 a build that takes an answer from under the old rights after they changed",
    edits: [
      [
        "session.ts",
        "    mailbox: cut(state.mailbox),",
        "    mailbox: rights || state.follows.debts.rights !== undefined ? state.mailbox : cut(state.mailbox),",
      ],
      [
        "session.ts",
        '    row: forget(state.row, (item) => "mail" in item),\n    attempts: [],',
        '    row: !rights && state.follows.debts.rights !== undefined ? state.row : forget(state.row, (item) => "mail" in item),\n    attempts: rights || state.follows.debts.rights !== undefined ? state.attempts.filter(({ kind }) => kind === "mail") : [],',
      ],
    ],
    expects: /^7:/,
  },
  {
    name: "15 the number moves past a live copy that was dropped (LV4)",
    edits: [
      [
        "mailbox.ts",
        '    !gate.isFree\n  )\n    return { state: heard, kind: "read" };',
        '    !gate.isFree\n  )\n    return {\n      state:\n        state.reading === "stands" && copy.seq > state.number.seq\n          ? { ...state, number: { seq: copy.seq, log_seq: copy.log_seq, log_id: copy.log_id } }\n          : heard,\n      kind: "read",\n    };',
      ],
    ],
    expects: /^1:|^4:/,
  },
  {
    name: "16 the page of a read from before `no_list` counts as the first after the whole list",
    edits: [
      [
        "session-answers.ts",
        "  update(turn, { mailbox: outdateReads(turn.state.mailbox) });\n",
        "",
      ],
      ["session-answers.ts", "  outdateReads,\n", ""],
    ],
    expects: /^follows: a gap says that they slept, and no page of the recovery/,
  },
  {
    name: "22 after `no_list` the number falls back below a live copy that the host got",
    edits: [
      [
        "mailbox.ts",
        "  return { ...state, readsFrom: state.reads, isReadOwed: true };\n",
        "  return {\n    ...state,\n    readsFrom: state.reads,\n    isReadOwed: true,\n    ...(state.answered === undefined ? {} : { number: state.answered }),\n  };\n",
      ],
    ],
    expects: /^calls: a read names a lower number/,
  },
  ...LIST_CONTROLS,
  ...MOVED_CONTROLS,
  ...REVIEW_CONTROLS,
  ...TOPIC_CONTROLS,
  ...ENDING_CONTROLS,
  ...PAUSE_CONTROLS,
  ...LATE_CONTROLS,
  ...FOLLOW_CONTROLS,
  ...MAILBOX_CONTROLS,
  ...TOLD_CONTROLS,
];
