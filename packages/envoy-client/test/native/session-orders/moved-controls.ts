import type { Control } from "./controls";

const WIRE = "../../test/native/session-orders/wire.ts";
const PUSH = '  turn.acts.push({ kind: "call", call, request });';

type Edit = Control["edits"][number];

/** @internal The step changes a call as it goes out. */
const sends = (change: string): Edit => ["session-state.ts", PUSH, `${change}\n${PUSH}`];

/** @internal The receipts that a start needs stay whole: only one that says more than the first copy is changed. */
const receipts = (when: string, change: string): Edit =>
  sends(
    `  if (request.verb === "receipt" && ${when})\n    request = { verb: "receipt", request: { ...request.request, ${change} } };`
  );
const PAST_FIRST = "(request.request.places.get(turn.state.name)?.seq ?? 0n) > 1n";
const HANDLES_LATER =
  "(request.request.handled?.log_seq ?? 0n) > (turn.state.handledAnswered?.log_seq ?? 999n)";

const lists = (change: string, when = "true"): Edit =>
  sends(
    `  if (request.verb === "list" && !("end" in request.request) && ${when})\n    request = { verb: "list", request: { ...request.request, ${change} } };`
  );
const reads = (change: string): Edit =>
  sends(
    `  if (request.verb === "mail")\n    request = { verb: "mail", request: { ...request.request, mailbox_id: turn.state.mailbox.store ?? "mailbox-1", ${change} } };`
  );

const only = (name: string, rule: string, ...edits: readonly Edit[]): Control => ({
  name,
  edits,
  expects: new RegExp(`^calls: ${rule}`),
  isAlone: true,
});

/** @internal One build for each rule of the calls, which no other statement finds in its order. The step says neither a
 * subject nor a header, so what is wrong with those is planted in the adapter that writes them. */
export const MOVED_CONTROLS: readonly Control[] = [
  only("36 a second read goes beside the first once a live copy shows more", "one_at_a_time", [
    "session-calls.ts",
    "  if (!can(turn, turn.state.lanes.mail)) return;",
    '  const isSecond = turn.state.mailbox.reach > 0n && turn.state.attempts.filter(({ kind }) => kind === "mail").length === 1;\n  if (!can(turn, turn.state.lanes.mail) && !isSecond) return;',
  ]),
  only("37 a read does not wait as long as the page said", "before_wait", [
    "mailbox.ts",
    '  if (typeof state.rest === "object" && options.now < state.rest.until) return undefined;\n',
    "",
  ]),
  only("38 a refused read goes again before the next heartbeat", "after_bad_request", [
    "session-waits.ts",
    "  return { ...before, blockedAt: before.blockedAt ?? now };",
    "  return { ...(now < 0 ? before : {}) };",
  ]),
  only("39 a read names a number that nobody has heard of", "reach", reads("reach: 999n")),
  only(
    "40 a receipt names its place with another number of the log",
    "place_number",
    receipts(
      PAST_FIRST,
      "places: new Map([...request.request.places].map(([name, spot]) => [name, { ...spot, log_seq: spot.log_seq + 100n }]))"
    )
  ),
  only(
    "41 a receipt names the last handled copy under another log",
    "handled_number",
    receipts(HANDLES_LATER, 'handled: { ...request.request.handled, log_id: "log-9" }')
  ),
  only("42 the first list of a program is no sign-in", "no_start", lists("start: false")),
  only(
    "43 a program calls its session new after its list is stored",
    "new_session",
    lists("new_session: true", "turn.state.follows.firstList !== undefined")
  ),
  only(
    "44 a sign-in says that it has the whole list, and nobody asked for it",
    "whole",
    lists("whole: true")
  ),
  only(
    "45 a receipt names a gap that the host has not saved",
    "gap_not_saved",
    receipts(
      PAST_FIRST,
      'gaps: [{ kind: "lost", session: turn.state.name, mailbox_id: request.request.mailbox_id, since: turn.now }]'
    )
  ),
  only(
    "46 the first read of a connection names a number",
    "beyond_reading",
    reads("after: new Map([[turn.state.name, 999n]])")
  ),
  only("47 adapter: a call goes out under another subject", "subject", [
    WIRE,
    "    subject: sessionServiceSubject(request.verb, SESSION, context),",
    '    subject: "envoy.catchup.v1.other",',
  ]),
  only("48 adapter: a call has a reply address", "reply_address", [
    WIRE,
    "    subject: sessionServiceSubject(request.verb, SESSION, context),",
    '    subject: sessionServiceSubject(request.verb, SESSION, context),\n    reply: "_INBOX.1",',
  ]),
  only(
    "49 a receipt names a copy that the host never handled",
    "handled \\(",
    receipts(HANDLES_LATER, 'handled: { ...request.request.handled, message_id: "f".repeat(64) }')
  ),
  only(
    "50 a receipt names the copy at its place and not the highest handled one",
    "handled_lower",
    receipts(HANDLES_LATER, "handled: turn.state.handledAnswered")
  ),
  only(
    "51 a receipt moves the place to the highest handled copy, past an open one",
    "unfinished",
    receipts(
      HANDLES_LATER,
      "places: new Map([[turn.state.name, { seq: request.request.handled.seq, log_id: request.request.handled.log_id, log_seq: request.request.handled.log_seq }]])"
    )
  ),
  only(
    "52 a read does not wait for the list that is due",
    "a read goes before the list",
    [
      "session-calls.ts",
      "  if (turn.state.follows.due !== undefined || turn.state.follows.firstList === undefined) return;\n  if (\n    turn.state.end !== undefined &&\n    (turn.now",
      "  if (\n    turn.state.end !== undefined &&\n    (turn.now",
    ],
    ["session-calls.ts", "    listDue: turn.state.follows.due !== undefined,\n", ""]
  ),
  only("53 adapter: a call does not state its rights", "authority", [
    WIRE,
    "    headers: [[ROLE_AUTHORITY_HEADER, authority]],",
    "    headers: authority === undefined ? [[ROLE_AUTHORITY_HEADER, authority]] : [],",
  ]),
  only("54 adapter: a call that no codec can read", "malformed", [
    WIRE,
    "    body: bytes.encode(bodyOf(program, request, hex(call, 32))),",
    "    body: bytes.encode(`${bodyOf(program, request, hex(call, 32))}}`),",
  ]),
];
