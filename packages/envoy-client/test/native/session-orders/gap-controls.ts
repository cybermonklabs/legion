import type { Control } from "./controls";

const only = (name: string, expects: RegExp, ...edits: Control["edits"]): Control => ({
  name,
  edits,
  expects,
});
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
    "250 a receipt names a gap while the save of its list waits",
    /^receipts: a receipt names a gap before the list that brought it is saved/,
    [
      "session-calls.ts",
      "mailbox.savedGaps.filter((gap) => !isGapBeingSaved(follows, gap))",
      "mailbox.savedGaps",
    ]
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
    /^(calls|follows|silence): /,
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
    "258 a list that only calls removals saved has no pause",
    /^calls: a list that only calls removals saved goes again before its pause/,
    ["session-answers.ts", "        pace: overtaken({}, tries + 2, turn.now, turn.random),\n", ""]
  ),
  only("259 a page gives what its read has gone over", /^(1|2|3|8|calls): /, [
    "mailbox.ts",
    "seq <= (after.get(session) ?? -1n)",
    "seq < (after.get(session) ?? -1n)",
  ]),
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
    /^projects: the host never saves that mail of a project is missing/,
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
  only("265 each page ends the ask for the list", /^follows: /, [
    "mailbox.ts",
    "      page.copies.some(({ session }) => session === state.session) ||\n",
    "      page !== undefined ||\n",
  ]),
];
