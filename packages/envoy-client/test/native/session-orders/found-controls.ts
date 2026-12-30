import type { Control } from "./controls";

const only = (name: string, expects: RegExp, ...edits: Control["edits"]): Control => ({
  name,
  edits,
  expects,
});
const BEFORE_PAGE = "(goes(lanes.mail) && (pageWait(mailbox) ?? 0) < last)";

/** @internal The step without one repair each, where an earlier search had missed the fault. */
export const FOUND_CONTROLS: readonly Control[] = [
  only(
    "190 a live copy of a message that the row no longer holds takes its number alone",
    /^1: mail that the library heard of/,
    ["session-delivery.ts", 'key === id && place.kind !== "gone"', "key === id"]
  ),
  only(
    "191 the end takes back the receipt that goes out with it",
    /^end: the end goes out, and a receipt or a refusal that can go has never gone out/,
    [
      "session-calls.ts",
      'turn.state.attempts.filter(({ kind }) => kind !== "list" && kind !== "mail")',
      "[]",
    ]
  ),
  only(
    "192 a sign-in between two tries begins the pauses of a change anew",
    /^calls: a list that another program has overtaken again goes before its pause/,
    [
      "session-answers.ts",
      'result.status === "stored" && (attempt.list.changes.length > 0 || follows.changes.size === 0)',
      'result.status === "stored"',
    ]
  ),
  only(
    "193 a late bad_request to a list that a sign-in has replaced counts",
    /^service: a list is refused as malformed/,
    ["session-answers.ts", "(isEnded || isAbandoned(turn.state, attempt))", "isEnded"]
  ),
  only(
    "194 a recovery forgets how many reads have found no list",
    /^calls: a read that has found no list twice goes again before its pause/,
    ["session-answers.ts", "  if ((lanes.mail.refused ?? 0) < 2) lane", "  if (lanes) lane"]
  ),
  only(
    "195 what the host puts off is given again in a mode that it takes no more",
    /^8: the host gets a message for a mode/,
    ["session-delivery.ts", "  else if (!turnsAway(turn, item)) {\n", "  else {\n"]
  ),
  only(
    "196 a lane that the service has blocked keeps the clock of what is over",
    /^silence: the host hears of a standstill, and nothing has stood still/,
    [
      "session-waits.ts",
      '  if (rest.hold === "blocked") return rest;\n',
      '  if (rest.hold === "blocked") return before;\n',
    ]
  ),
  only(
    "197 a newer wish on a topic has the age of the one before",
    /^silence: the host hears that a change waits/,
    [
      "session.ts",
      "[id, changeSince.get(id) ?? turn.now] as const",
      "[id, changeSince.get(id) ?? Math.min(turn.now, ...word.before.map((one) => changeSince.get(one.id) ?? turn.now))] as const",
    ]
  ),
  only(
    "198 the end does not ask whether the first read can go before the bound",
    /^end: the end of the list waits for something else/,
    ["session-calls.ts", BEFORE_PAGE, "true"]
  ),
  only(
    "199 the end does not count the wait that a page has named",
    /^end: the end of the list waits for something else/,
    ["session-calls.ts", BEFORE_PAGE, "goes(lanes.mail)"]
  ),
  only(
    "200 a finished stop takes an end and ends the list",
    /^end: a stop of the program ends the list/,
    ["session.ts", "      if (hasEnded(turn.state, turn.now)) return;\n", ""]
  ),
  only("201 a second answer to one refusal counts", /^calls: unfinished \(receipt\)/, [
    "session-answers.ts",
    '    if (attempt.kind === "refuse") {\n      drop(turn, attempt.call);\n',
    '    if (attempt.kind === "refuse") {\n',
  ]),
  only("202 the wait of a refusal is lost with the mailbox", /^calls: before_wait \(refuse\)/, [
    "session-refusals.ts",
    "    if (refusal.closedUntil !== undefined) closed.set(id, refusal.closedUntil);\n",
    "",
  ]),
  only("203 a word from before a page ends the wait of that page", /^calls: before_wait \(mail\)/, [
    "mailbox.ts",
    "wait.store === store || pages < wait.page",
    "wait.store === store",
  ]),
  only(
    "204 the gaps of a page stand in the row before its copies do",
    /^2: the host gets a copy before the gap of its page/,
    [
      "session-answers.ts",
      "  ingest(turn, next.copies, page.mailbox_id);\n  queueGaps(\n",
      "  queueGaps(\n",
    ],
    [
      "session-answers.ts",
      "  update(turn, {\n    counters: { ...turn.state.counters, page:",
      "  ingest(turn, next.copies, page.mailbox_id);\n  update(turn, {\n    counters: { ...turn.state.counters, page:",
    ]
  ),
  only(
    "205 an unreadable copy of a connection that was given up moves the mailbox",
    /^calls: a read asks which mailbox stands, and no other one has been named/,
    [
      "session-delivery.ts",
      "  if (!isLiveHeard(turn, connection)) return;\n  countDropped(turn);\n",
      "  if (!isLiveHeard(turn)) return;\n  countDropped(turn);\n",
    ]
  ),
  only(
    "206 a read that asks which mailbox stands counts as one for a higher number",
    /^status: a read without a number counts as one for a higher number/,
    [
      "mailbox.ts",
      '  if (state.otherStores !== undefined) return "mailbox";',
      '  if (state.otherStores !== undefined) return "reach";',
    ]
  ),
  only(
    "207 a read from the start for a dropped message counts as one for a higher number",
    /^status: a read without a number counts as one for a higher number/,
    [
      "mailbox.ts",
      'passedOver(state).length > 0 ? "dropped"',
      'passedOver(state).length > 0 ? "reach"',
    ]
  ),
  only(
    "208 a new connection ends the pause of the reads that name a mailbox",
    /^calls: a call that has heard of another mailbox goes again before its pause \(mail\)/,
    ["session-elsewhere.ts", '    one.kind === "mail" ? one : {', "    now < 0 ? one : {"]
  ),
  only(
    "209 the first read of a connection waits for the pause of those that name a mailbox",
    /^calls: the first read of a connection does not go at once/,
    [
      "session-calls.ts",
      '  return turn.state.mailbox.reading === "none" ? unnamed : undefined;',
      "  return turn.now < 0 ? unnamed : undefined;",
    ]
  ),
  only(
    "210 a regular heartbeat ends the wait that the service has named for a read that rests",
    /^calls: before_wait \(mail\)/,
    [
      "session-waits.ts",
      "  if (rest.wait === undefined) return opened(rest, now);\n",
      "  if (rest.wait === undefined) return rest;\n",
    ]
  ),
  only("211 a page below the number that its read asked for ends the reading", /^calls/, [
    "mailbox.ts",
    "  const goesOn = page.more || isShort;\n",
    "  const goesOn = page.more || (isShort && now < 0);\n",
  ]),
  only("212 a page of another mailbox than its read names is taken", /^(calls|2|3|7)/, [
    "mailbox.ts",
    "    isOfOther ||\n",
    "    (isOfOther && now < 0) ||\n",
  ]),
  only("213 other_mailbox to a read that names none counts", /^calls/, [
    "session-answers.ts",
    "    if (naming === undefined || naming.store === refusal.mailbox_id) {\n",
    "    if (naming !== undefined && naming.store === refusal.mailbox_id) {\n",
  ]),
];
