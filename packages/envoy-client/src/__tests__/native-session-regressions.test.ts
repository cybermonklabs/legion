import { expect, test } from "bun:test";
import { heartbeatFence } from "../native/session";
import { copy, list, page, Rig } from "./native-session.test";
import { ack, idle, messages } from "./native-session-cases.test";
import { known } from "./native-session-step.test";

test("LV7: a first live mailbox identity does not cancel the first page in flight", () => {
  const rig = new Rig().start();
  const first = rig.last("mail");
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(rig.calls("mail")).toHaveLength(1);
  rig
    .event({
      kind: "answer",
      call: first.call,
      answer: { request_id: "first", result: page([copy(1)]) },
    })
    .run();
  expect(messages(rig)).toEqual(["m1"]);
});

test("HB5: another mailbox does not shorten a named mail wait", () => {
  const rig = new Rig().start();
  const first = rig.last("mail");
  rig
    .event({
      kind: "answer",
      call: first.call,
      answer: { request_id: "first", refusal: { code: "unavailable", retry_after_ms: 20_000 } },
    })
    .run();
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(1n) }).run();
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(1n), mailbox_id: "m2" },
    })
    .run();
  expect(rig.calls("mail")).toHaveLength(1);
  rig.advance(19_999);
  expect(rig.calls("mail")).toHaveLength(1);
  rig.advance(20_000);
  expect(rig.calls("mail")).toHaveLength(2);
  expect(rig.last("mail").request).toEqual({
    verb: "mail",
    request: { mailbox_id: "m2", reach: 1n, after: new Map() },
  });
});

test("EN3: unavailable list ends repeat after the short pause, not the named wait", () => {
  const rig = idle().event({ kind: "end", withinMs: 5000 }).run();
  const first = rig.last("list");
  rig
    .event({
      kind: "answer",
      call: first.call,
      answer: { request_id: "end", refusal: { code: "unavailable", retry_after_ms: 86_400_000 } },
    })
    .run();
  rig.advance(250);
  expect(
    rig.calls("list").filter((act) => act.kind === "call" && "end" in act.request.request)
  ).toHaveLength(2);
});

test("EN3: end after close sends its list end without another presence end", () => {
  const rig = idle().event({ kind: "close", withinMs: 5000 }).run();
  rig.event({ kind: "end", withinMs: 5000 }).run();
  expect(rig.last("list").request).toEqual({
    verb: "list",
    request: { end: true, list_id: "list1" },
  });
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(1);
});

test("HB7: no-rights suppresses the mail watch until rights return", () => {
  const rig = idle().event({ kind: "no-rights" }).run();
  rig.advance(120_000);
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
  ).toHaveLength(0);
});

test("FO17: a newer same-topic wish retains the oldest unanswered change time", () => {
  const rig = idle()
    .event({ kind: "changes", changes: [{ id: "a", topic: "T", kind: "follow" }] })
    .run();
  rig
    .advance(100_000)
    .event({ kind: "changes", changes: [{ id: "b", topic: "T", kind: "unfollow" }] })
    .run();
  rig.advance(120_000);
  expect(rig.acts).toContainEqual({
    kind: "tell",
    notice: { kind: "changes-silent", since: 0, topics: ["T"] },
  });
});

test("EN4: close under new rights signs in before the page and pending receipt", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig
    .word("m1", "handled")
    .event({ kind: "rights" })
    .event({ kind: "up" })
    .event({ kind: "close", withinMs: 8000 })
    .run();
  expect(rig.calls("list")).toHaveLength(2);
  rig.answer("list", { status: "stored", list, added: [], refused: [] });
  expect(rig.calls("mail")).toHaveLength(2);
  rig.answer("mail", page([copy(1)]));
  expect(rig.calls("receipt")).toHaveLength(2);
  ack(rig);
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(1);
});
