import { expect, test } from "bun:test";
import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import { hasEnded, heartbeatFence } from "../native/session";
import { ask } from "../native/wait";
import { copy, page, Rig, session } from "./native-session.test";

const known = (newest = 0n): Extract<HeartbeatMail, { state: "known" }> => ({
  state: "known",
  mailbox_id: "m1",
  log_id: "l1",
  list_seq: 1n,
  newest: new Map([[session, newest]]),
  taken_off: new Map(),
  gaps: false,
  given_again: false,
  replaces_wanted: false,
});

test("HB4: session calls use the shared wait with a 30 second ceiling", () => {
  let wait = ask(1, 0, () => 0, undefined, 30_000);
  const pauses = [wait.until];
  for (let call = 2; call <= 5; call++) {
    const now = wait.until;
    wait = ask(call, now, () => 0, wait, 30_000);
    pauses.push(wait.until - now);
  }
  expect(pauses).toEqual([5000, 10000, 20000, 30000, 30000]);
  let role = ask(1, 0, () => 0);
  for (let call = 2; call <= 5; call++) role = ask(call, role.until, () => 0, role);
  expect(role.until).toBe(83_000);
});

test("HB2: an unknown mail answer tells the heartbeat its named next time", () => {
  const rig = new Rig().start().answer("mail", page());
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { state: "unknown", retry_after_ms: 3000 },
    })
    .run();
  expect(rig.acts.filter((act) => act.kind === "beat-by")).toEqual([{ kind: "beat-by", at: 3000 }]);
});

test("HB9: unreadable heartbeat mail stands still without asking before the regular beat", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page())
    .answer("receipt", {
      mailbox_id: "m1",
      log_id: "l1",
      places: new Map([[session, { seq: 0n, log_seq: 0n, log_id: "l1" }]]),
    });
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state) }).run();
  rig.advance(120_000);
  expect(rig.acts.filter((act) => act.kind === "beat-by")).toEqual([]);
  expect(rig.acts).toContainEqual({ kind: "tell", notice: { kind: "mail-silent", since: 0 } });
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known() }).run();
  expect(rig.acts).toContainEqual({ kind: "tell", notice: { kind: "mail-answers" } });
});

test("EN1: close is not complete before presence-ended", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page())
    .answer("receipt", {
      mailbox_id: "m1",
      log_id: "l1",
      places: new Map([[session, { seq: 0n, log_seq: 0n, log_id: "l1" }]]),
    });
  rig.event({ kind: "close", withinMs: 10_000 }).run();
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(1);
  expect(hasEnded(rig.state, rig.now)).toBe(false);
  rig.event({ kind: "presence-ended" }).run();
  expect(hasEnded(rig.state, rig.now)).toBe(true);
});

test("EN3: list end repeats quickly and any outstanding try can answer it", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page())
    .answer("receipt", {
      mailbox_id: "m1",
      log_id: "l1",
      places: new Map([[session, { seq: 0n, log_seq: 0n, log_id: "l1" }]]),
    });
  rig.event({ kind: "end", withinMs: 5000 }).run();
  const first = rig.last("list");
  expect(first.request.request).toEqual({ end: true, list_id: "list1" });
  rig.advance(250);
  expect(
    rig.calls("list").filter((act) => act.kind === "call" && "end" in act.request.request)
  ).toHaveLength(2);
  rig
    .event({
      kind: "answer",
      call: first.call,
      answer: { request_id: `${first.call}`, result: { status: "ended" } },
    })
    .run();
  rig.event({ kind: "presence-ended" }).run();
  expect(hasEnded(rig.state, rig.now)).toBe(true);
  const count = rig.calls("list").length;
  rig.advance(1000);
  expect(rig.calls("list")).toHaveLength(count);
});

test("EN2: the presence share starts at latest two seconds before the bound", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.event({ kind: "end", withinMs: 1000 }).run();
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(1);
  expect(hasEnded(rig.state, 999)).toBe(false);
  expect(hasEnded(rig.state, 1000)).toBe(true);
});

test("RC12: project_removed is automatic, not handled by the host", () => {
  const rig = new Rig().start().answer("mail", page([copy(1, { kind: "project_removed" })]));
  expect(rig.given()).toEqual([]);
  expect(rig.acts).toContainEqual({ kind: "project-removed", messageId: "m1", project: "ACME" });
  expect(rig.last("receipt").request).toMatchObject({
    verb: "receipt",
    request: {
      handled: null,
      places: new Map([[session, { seq: 1n, log_seq: 10n, log_id: "l1" }]]),
    },
  });
});

test("RD8: bad_request unblocks on the regular heartbeat and tells once", () => {
  const rig = new Rig().start();
  const call = rig.last("mail");
  rig
    .event({
      kind: "answer",
      call: call.call,
      answer: { request_id: "x", refusal: { code: "bad_request" } },
    })
    .run();
  rig.advance(10_000);
  expect(rig.calls("mail")).toHaveLength(1);
  rig
    .event({ kind: "heartbeat", regular: true, fence: heartbeatFence(rig.state), mail: known(1n) })
    .run();
  expect(rig.calls("mail")).toHaveLength(2);
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "call-unfit")
  ).toHaveLength(1);
});

test("RI5: a stale connection answer and live copy change nothing", () => {
  const rig = new Rig().start();
  const call = rig.last("mail");
  const version = rig.state.version;
  rig.event({ kind: "rights" }).run();
  const before = rig.state.mailbox.number.seq;
  rig.event({
    kind: "answer",
    call: call.call,
    answer: { request_id: "x", result: page([copy(1)]) },
  });
  rig
    .event({
      kind: "live",
      connection: version,
      own: true,
      live: { mailbox_id: "m1", copy: copy(1) },
    })
    .run();
  expect(rig.given()).toEqual([]);
  expect(rig.state.mailbox.number.seq).toBe(before);
});

export { known };
