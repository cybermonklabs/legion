import type { Control } from "./controls";

const only = (name: string, expects: RegExp, ...edits: Control["edits"]): Control => ({
  name,
  edits,
  expects,
});
const BEFORE_PAGE = "(Math.max(opensAt(lanes.mail), pageWait(mailbox) ?? 0) < sendAt || isReadOut)";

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
    ["session-answers.ts", "  if (isStep || follows.changes.size === 0) update(", "  update("]
  ),
  only(
    "193 a late bad_request to a list that a sign-in has replaced counts",
    /^service: a list is refused as malformed/,
    ["session-answers.ts", ": isEnded || isAbandoned(turn.state, attempt)", ": isEnded"]
  ),
  only(
    "194 a recovery forgets how many reads have found no list",
    /^calls: a read that has found no list twice goes again before its pause/,
    ["session-waits.ts", "  if ((refused ?? 0) >= 2 && !isLeft) return undefined;\n", ""]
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
      "Math.max(now, rest.closedUntil ?? now)) return rest;\n",
      "Math.max(now, rest.closedUntil ?? now)) return before;\n",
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
    ["session-calls.ts", BEFORE_PAGE, "(opensAt(lanes.mail) < sendAt || isReadOut)"]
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
      "  ingestPage(turn, page, next.copies);\n  queueGaps(\n",
      "  queueGaps(\n",
    ],
    [
      "session-answers.ts",
      "  update(turn, {\n    counters: { ...turn.state.counters, page:",
      "  ingestPage(turn, page, next.copies);\n  update(turn, {\n    counters: { ...turn.state.counters, page:",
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
    ["session-elsewhere.ts", '(one.kind === "mail" ? one : {', '(one.kind === "none" ? one : {']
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
      "return rest.wait === undefined ? opened(rest, now) :",
      "return rest.wait === undefined ? rest :",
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
  only(
    "214 the wait that an older refusal names after a move is not kept",
    /^calls: before_wait \(refuse\)/,
    [
      "session-answers.ts",
      '(attempt.kind === "refuse" || attempt.kind === "receipt") && ms !== undefined',
      'attempt.kind === "receipt" && ms !== undefined',
    ]
  ),
  only(
    "215 a list that the service has blocked loses the pause of its tries",
    /^calls: a list that another program has overtaken again goes before its pause/,
    ["session-waits.ts", "if (nth < 2) return", 'if (nth < 2 || before.hold === "blocked") return']
  ),
  only(
    "216 bad_request to an older try stops the calls although a newer one is out",
    /^(1: mail that the library heard of|service: )/,
    [
      "session-answers.ts",
      "  if (attempt.isRepeated) {\n    defer(",
      "  if (turn.now < 0) {\n    defer(",
    ]
  ),
  only(
    "217 other_mailbox to an older try counts although it names the call's own mailbox",
    /^calls: a read asks which mailbox stands, and no other one has been named/,
    [
      "session-answers.ts",
      "|| mailbox_id === naming?.store) return;",
      '|| ("result" in answer && mailbox_id === naming?.store)) return;',
    ]
  ),
  only(
    "218 an answer from between two words on a removal counts as newer than it",
    /^(removals|follows): /,
    ["removals.ts", "        ...removal,\n        calls,\n", "        ...removal,\n"]
  ),
  only(
    "219 a change that has found no list again goes at once",
    /^calls: a change that has found no list again goes before its pause/,
    ["session-answers.ts", "pace = overtaken({}, tries, turn.now, turn.random)", "pace = {}"]
  ),
  only(
    "220 a change that has found no list twice waits as after more tries",
    /^calls: a list that another program has overtaken again goes later than its pause/,
    [
      "session-answers.ts",
      "overtaken({}, tries, turn.now",
      "overtaken({}, tries < 2 ? 0 : tries + 2, turn.now",
    ]
  ),
  only(
    "221 an answer that counts does not end the standstill of a lane that the service has blocked",
    /^silence: the host hears of a standstill, and nothing has stood still/,
    [
      "session-waits.ts",
      '  if (hold === "blocked") return answered(before, now);\n',
      '  if (hold === "blocked") return before;\n',
    ]
  ),
  only(
    "222 a list that the service has blocked loses its pause once nothing asks for it",
    /^calls: a list that another program has overtaken again goes before its pause/,
    [
      "session-waits.ts",
      "    if (call !== undefined || until <= Math.max(now, rest.closedUntil ?? now)) return rest;\n",
      "    if (call !== undefined || until !== Infinity) return rest;\n",
    ]
  ),
  only(
    "223 a dropped word on a number that the service has settled holds nothing",
    /^(calls: no read goes over a message that only|receipts: a place passes a message that only)/,
    [
      "mailbox.ts",
      "    .filter(({ message_id: id, seq }) => !isDone(id) || isOverOther(state, store, id, seq))\n",
      "    .filter(\n      ({ message_id: id, seq }) =>\n        !(state.store === store && seq <= (state.answered?.seq ?? -1n)) &&\n        (!isDone(id) || isOverOther(state, store, id, seq))\n    )\n",
    ]
  ),
  only(
    "224 bad_request to a read of a mailbox that was left is told to the host",
    /^service: a mail is refused as malformed/,
    [
      "session-answers.ts",
      "  if (isFromBefore || isLeft) {\n",
      '  if (attempt.kind !== "mail" && isLeft) {\n',
    ]
  ),
];
