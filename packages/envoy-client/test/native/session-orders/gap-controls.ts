import type { Control } from "./controls";

const only = (name: string, expects: RegExp, ...edits: Control["edits"]): Control => ({
  name,
  edits,
  expects,
});
const LOST_LIST = /^follows: a heartbeat-confirmed list was lost, and the host saved no gap/;
const GOES_EARLY = /^receipts: a place that an answer showed lower goes again before its pause/;
const WIRE = "../../test/native/session-orders/wire.ts";

const hidesGaps = (when: string): Control["edits"] => [
  [
    WIRE,
    "const bytes = new TextEncoder();\n",
    "const bytes = new TextEncoder();\nconst stay: { cameBy?: bigint } = {};\n",
  ],
  [
    WIRE,
    "        return decodeSessionListAnswer(body);\n",
    `        const heard = decodeSessionListAnswer(body);
        if (!("result" in heard) || !("list" in heard.result) || !heard.result.list) return heard;
        stay.cameBy = heard.result.list.came_by;
        return ${when} ? { ...heard, result: { ...heard.result, gap: undefined } } : heard;\n`,
  ],
  [
    WIRE,
    "        return decodeSessionMailAnswer(body);\n",
    `        const page = decodeSessionMailAnswer(body);
        return "result" in page && "gaps" in page.result && ${when}
          ? { ...page, result: { ...page.result, gaps: [] } }
          : page;\n`,
  ],
];
const LIST_GAP = "  return isRecoveryOpen(state) ? { ...gap, followsSlept: true } : gap;\n";

/** @internal The step without one rule each for what an answer to a list says beside its list. */
export const GAP_CONTROLS: readonly Control[] = [
  only("246 a page gives a gap that the save of a list tells", /^3: a gap /, [
    "session-delivery.ts",
    '!("gap" in item) || place.kind === "open" || !isTold(item.gap)',
    '!("gap" in item) || place.kind === "open" || isTold !== undefined',
  ]),
  only(
    "247 a list is saved without the gap of its answer",
    /^follows: a list is saved without the gap that its answer brought/,
    ["list-answer.ts", LIST_GAP, "  return undefined;\n"]
  ),
  only(
    "248 the gap of a list does not say that the follows slept",
    /^follows: the gap of a list does not say that the follows slept/,
    ["list-answer.ts", LIST_GAP, "  return gap;\n"]
  ),
  only(
    "249 each gap of a list says that the follows slept",
    /^follows: the gap of a list says that they slept, and no ask for the list stood/,
    ["list-answer.ts", LIST_GAP, "  return { ...gap, followsSlept: true };\n"]
  ),
  only(
    "251 a list under a known number keeps the write of the one before",
    /^calls: a base has a write that no answer has brought with its number/,
    [
      "list-answer.ts",
      "  const base = listBase(listAt(list));\n",
      "  const own = listBase(listAt(list));\n  const base = state.base?.list_seq === own.list_seq ? state.base : own;\n",
    ]
  ),
  only(
    "252 a heartbeat with another write of the same number is no news",
    /^5: the list is not what the host asked for last/,
    [
      "follows.ts",
      "(list_seq === state.base.list_seq && write === state.base.write)",
      "list_seq === state.base.list_seq",
    ]
  ),
  only("253 a list is compared with one of another stay", /^(10|follows|7): /, [
    "list-answer.ts",
    "saved?.at.cameBy === stay ? saved?.topics : undefined",
    "saved?.topics",
  ]),
  only(
    "254 a whole list names no last write",
    /^calls: a whole list does not carry the words of the answer that asked for it/,
    ["follows.ts", "last_write: lost.lastWrite", "last_write: null"]
  ),
  only(
    "255 a whole list does not name its stay",
    /^calls: a whole list does not carry the words of the answer that asked for it/,
    ["follows.ts", "came_by: lost.cameBy ?? null", "came_by: null"]
  ),
  only(
    "256 the host is not asked for its topics in another stay",
    /^follows: a list for another stay goes out before the host has named its topics/,
    ["list-answer.ts", "base === null || comparable(state, cameBy) === undefined", "base === null"]
  ),
  only(
    "257 a remembered list leaves out a follow that waits",
    /^follows: a whole list leaves out a follow that waits for its answer/,
    ["follows.ts", "followsOfKnownTopics(state).filter(({ topic }) => !kept.includes(topic))", "[]"]
  ),
  only(
    "276 a remembered list takes each follow along that waits",
    /^follows: a whole list on a known base takes a new follow along/,
    [
      "session-changes.ts",
      "newest.some((word) => isOfKnownTopic(word) || isOwnFollow(word, topic))",
      "newest.length > 0",
    ]
  ),
  only(
    "277 a remembered list asks only the last word on a topic whether the session had it",
    /^follows: a whole list leaves out a follow that waits for its answer/,
    [
      "session-changes.ts",
      "    return newest.some((word)",
      "    return newest.slice(-1).some((word)",
    ]
  ),
  only(
    "258 a list that only calls removals saved has no pause",
    /^calls: a list that only calls removals saved goes again before its pause/,
    [
      "list-row.ts",
      "if (answered === undefined || isQuestion(call) || isOwn(row, call)) return undefined;",
      "if (answered === undefined || isQuestion(call) || isOwn(row, call) || call.changes.length === 0) return undefined;",
    ]
  ),
  only(
    "260 a refusal goes under the first number of its message",
    /^8: a refusal goes under another number than the one that shows its message/,
    [
      "mailbox.ts",
      "all.filter(({ isEarlier }) => isEarlier !== true).at(-1)",
      "all.filter(({ isEarlier }) => isEarlier !== true).at(0)",
    ]
  ),
  only(
    "261 a topic that a waiting save tells as on again goes without a word",
    /^(10|follows|7): /,
    ["list-answer.ts", "new Set([...before, ...promised])", "new Set([...before])"]
  ),
  only(
    "262 the host never saves which project a list lacks",
    /^projects: the host never (hears|saves) that mail of a project/,
    ["session-projects.ts", "  if (lacks === undefined) return state;\n", "  return state;\n"]
  ),
  only(
    "263 the host never hears that a project is back",
    /^projects: the host never hears that mail of a project can be missing/,
    ["session-projects.ts", "  if (back.length === 0) return state;\n", "  return state;\n"]
  ),
  only(
    "264 a word on a project comes without its record",
    /^projects: the host hears of a project, and its record is not in the same write/,
    ["session-projects.ts", "      projectRecord: encodeProjectRecord(record),\n", ""]
  ),
  only(
    "268 a gap that the service noted before a move is dropped after it",
    LOST_LIST,
    ...hidesGaps("stay.cameBy !== undefined")
  ),
  only(
    "275 a gap that the end of the old stay has noted is dropped after the move",
    LOST_LIST,
    ...hidesGaps("stay.cameBy !== undefined")
  ),
  only(
    "269 a list that is lost without a move brings the host no gap",
    LOST_LIST,
    ...hidesGaps("stay.cameBy === undefined")
  ),
  only("280 a gap that a receipt has named goes again at once after a lower place", GOES_EARLY, [
    "session-calls.ts",
    "receipt.gaps.some((gap) => isGapNew(state.mailbox, gap))",
    "receipt.gaps.length > 0",
  ]),
  only(
    "288 a gap that a receipt has named goes again at once after a lower place, once a heartbeat has ended the pauses",
    GOES_EARLY,
    [
      "session-calls.ts",
      "receipt.gaps.some((gap) => isGapNew(state.mailbox, gap))",
      "receipt.gaps.length > 0",
    ]
  ),
  only(
    "297 a gap that a receipt has named goes again at once after a lower answer to a receipt that named no place",
    /^receipts: a gap that a receipt has named goes again before its pause/,
    [
      "session-calls.ts",
      "receipt.gaps.some((gap) => isGapNew(state.mailbox, gap))",
      "receipt.gaps.length > 0",
    ]
  ),
  only(
    "281 a gap that a page named while its receipt was out goes again at once after a lower place",
    GOES_EARLY,
    [
      "mailbox.ts",
      "export const isGapNew = ({ namedGaps }: Mailbox, gap: SessionGapId): boolean =>\n  !isAmong(namedGaps, gap);",
      "export const isGapNew = ({ confirmedGaps }: Mailbox, gap: SessionGapId): boolean =>\n  !isAmong(confirmedGaps, gap);",
    ]
  ),
  only(
    "282 a gap that no receipt has named waits with a place that was answered lower",
    /^receipts: a gap that the host has saved does not go at once/,
    ["session-calls.ts", "      receipt.gaps.some((gap) => isGapNew(state.mailbox, gap)) ||\n", ""],
    ["session-calls.ts", "  isGapNew,\n", ""]
  ),
];
