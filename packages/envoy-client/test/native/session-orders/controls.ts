import { MOVED_CONTROLS } from "./moved-controls";
import { LIST_CONTROLS } from "./list-controls";
export interface Control {
  readonly name: string;
  readonly edits: readonly (readonly [file: string, find: string, put: string])[];
  readonly expects: RegExp;
  readonly isAlone?: boolean;
}
const HELD = "    if (!state.done.has(message_id)) return at;\n";
const NEWEST =
  "    if (!state.done.has(message_id)) {\n      const newest = state.copies.filter((one) => state.done.has(one.message_id)).at(-1);\n      return newest === undefined ? at : { seq: newest.seq, log_seq: newest.log_seq, log_id: newest.log_id };\n    }\n";
const newest = ["mailbox.ts", HELD, NEWEST] as const;
export const CONTROLS: readonly Control[] = [
  { name: "01 the place moves by the newest handled copy", edits: [newest], expects: /^4:/ },
  {
    name: "02 a new connection keeps its number",
    edits: [
      [
        "mailbox.ts",
        '    version: state.version + 1,\n    number: { seq: 0n, log_seq: 0n, log_id: "" },\n    rest: typeof',
        "    version: state.version + 1,\n    rest: typeof",
      ],
      [
        "mailbox.ts",
        "const fromPlace = reset || checkingStore;",
        "const fromPlace = (reset && state.number.seq === 0n) || checkingStore;",
      ],
    ],
    expects: /^1:/,
  },
  {
    name: "04 a read answered late lowers the number",
    edits: [
      [
        "mailbox.ts",
        "from === undefined || through.seq > current.number.seq ? through : current.number",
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
        "  const heard = { ...state, reach: copy.seq > state.reach ? copy.seq : state.reach };",
        '  const heard = { ...state, reach: copy.seq > state.reach ? copy.seq : state.reach };\n  if (!gate.isFree && "log_id" in copy && state.reading === "stands" && "before" in copy && copy.before === state.number.seq)\n    return { state: { ...state, number: { seq: copy.seq, log_seq: copy.log_seq, log_id: copy.log_id } }, kind: "read" };',
      ],
    ],
    expects: /^1:|^4:|^2:/,
  },
  {
    name: "08 a live copy goes on while a page is half given",
    edits: [
      ["mailbox.ts", '    state.rest !== "none" ||\n    gate.hasWaiting ||\n', ""],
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
        "    return queueNews(due === undefined ? adopted : { ...adopted, due }, news);",
        '    return queueNews(due === undefined || due === "rights" ? adopted : { ...adopted, due }, news);',
      ],
    ],
    expects: /mail_before_list|^1:|^5:|way out|^calls: a read goes before/,
  },
  {
    name: "10 a topic in later is forgotten",
    edits: [
      ["list-answer.ts", "if (!later.topics.includes(word.topic)) {", "if (call.call > 0) {"],
    ],
    expects: /^5:|^follows: a change has its answer/,
  },
  {
    name: "11 the library's own change stands behind a newer end of the host",
    edits: [
      [
        "list-answer.ts",
        "    if (open !== undefined && !isAnswerBeingSaved(state, open.id)) continue;\n",
        "",
      ],
    ],
    expects: /^5:|^follows: a change has its answer/,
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
        'export function standingPlace(state: Mailbox): Spot | undefined {\n  if (state.reading === "none") return undefined;',
        'export function standingPlace(state: Mailbox): Spot | undefined {\n  if (state.reading === "none") {\n    let last = state.answered;\n    for (const { seq, log_seq, log_id, message_id } of state.copies) {\n      if (!state.done.has(message_id)) break;\n      last = { seq, log_seq, log_id };\n    }\n    return last;\n  }',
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
        '  } else if ("mail" in item && (goes === "read again" || turn.state.mailbox.reading !== "stands")) {',
        '  } else if ("mail" in item && goes !== "read again") {\n    update(turn, { mailbox: complete(turn.state.mailbox, item.mail.message_id, false), row: { ...turn.state.row, entries: turn.state.row.entries.filter((entry) => entry.item !== item) } });\n  } else if ("mail" in item && (goes === "read again" || turn.state.mailbox.reading !== "stands")) {',
      ],
    ],
    expects: /^4: the place passes|unfinished/,
  },
  {
    name: "06 a refusal is taken for done before its answer",
    edits: [
      [
        "session-delivery.ts",
        "  const { item, goes, index } = result.taken;\n",
        '  const { item, goes, index } = result.taken;\n  if ("mail" in item && (answer === "never" || typeof answer === "object"))\n    update(turn, { mailbox: complete(turn.state.mailbox, item.mail.message_id, false) });\n',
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
        '    mailbox: rights || state.follows.due === "rights" ? state.mailbox : cut(state.mailbox),',
      ],
      [
        "session.ts",
        '    row: forget(state.row, (item) => "mail" in item),\n    attempts: [],',
        '    row: !rights && state.follows.due === "rights" ? state.row : forget(state.row, (item) => "mail" in item),\n    attempts: rights || state.follows.due === "rights" ? state.attempts.filter(({ kind }) => kind === "mail") : [],',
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
        "  if (isLost) update(turn, { mailbox: outdateReads(turn.state.mailbox) });\n",
        "",
      ],
      ["session-answers.ts", "outdateReads, ", ""],
    ],
    expects: /^follows: a gap says that they slept, and is not of the first page/,
  },
  {
    name: "22 after `no_list` the number falls back below a live copy that the host got",
    edits: [
      [
        "mailbox.ts",
        "export function outdateReads(state: Mailbox): Mailbox {\n  return { ...state, version: state.version + 1 };",
        "export function outdateReads(state: Mailbox): Mailbox {\n  return {\n    ...state,\n    version: state.version + 1,\n    ...(state.answered === undefined ? {} : { number: state.answered }),\n  };",
      ],
    ],
    expects: /^calls: a read names a lower number/,
  },
  ...LIST_CONTROLS,
  ...MOVED_CONTROLS,
];
