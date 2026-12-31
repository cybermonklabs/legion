import { expect, test } from "bun:test";
import {
  decodeSessionListRequest,
  encodeSessionLiveCopy,
  sessionLiveSubject,
  sessionMailboxSubject,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { headers } from "@nats-io/nats-core";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";

function verbs(bench: Bench, after: number): string[] {
  return bench.sent
    .filter(({ at, subject }) => at >= after && subject.startsWith("envoy.catchup.v1."))
    .map(({ subject }) => subject.split(".")[3] ?? "");
}

test("reconnect sends presence then a first page, without another list under the same rights", async () => {
  const b = new Bench();
  b.start(true);
  await b.run(100);
  expect(verbs(b, b.startedAt).slice(0, 3)).toEqual(["heartbeat", "list", "list"]);
  b.hold = "session";
  b.store(1);
  await b.run(100);
  b.break();
  const reconnectedAt = b.clock.now();
  b.comeBack();
  await b.run(100);
  expect(verbs(b, reconnectedAt).slice(0, 2)).toEqual(["heartbeat", "mail"]);
  expect(verbs(b, reconnectedAt)).not.toContain("list");
  expect(b.seen).toEqual(["m1"]);
  b.mail.crash();
});

test("same-rights token refresh leaves live mail working throughout the token request", async () => {
  const b = new Bench();
  b.start();
  await b.run(100);
  const before = b.hub.dials;
  const gate = Promise.withResolvers<boolean>();
  b.refresh = () => gate.promise;
  let done = false;
  b.links.signInAgain(() => {
    done = true;
  });
  b.store(1);
  await b.run(100);
  expect(b.seen).toEqual(["m1"]);
  expect(done).toBe(false);
  gate.resolve(true);
  await b.run(100);
  expect(done).toBe(true);
  expect(b.hub.dials).toBe(before);
  b.mail.crash();
});

test("new rights invalidate an old answer and live copy before replacement dialing completes", async () => {
  const b = new Bench();
  b.start();
  await b.run(100);
  b.service.plan("list", { answer: { lateBy: 1000 } });
  b.mail.change([{ id: "old-change", topic: "notifications.dispatch.ACME-2.>", kind: "follow" }]);
  await b.run(20);
  const oldContext = tokenAnswerContextId(rightsTo("ACME"), SESSION);
  const gate = Promise.withResolvers<void>();
  b.beforeSignIn = () => gate.promise;
  b.rights(["ACME", "OPS"]);
  const encoded = encodeSessionLiveCopy("mailbox-1", {
    session: SESSION,
    before: 0n,
    log_id: "log-1",
    log_seq: 100n,
    list_seq: 1n,
    message_id: "a".repeat(64),
    kind: "message",
    first_at: 1,
    publication_digest: "b".repeat(64),
    publisher: "dispatch",
    mention_dedupe_keys: new Map(),
    origin_subject: `notifications.agent.ACME.${SESSION}`,
    origin_project: "ACME",
    body: "{}",
  });
  const fields = headers();
  for (const [key, value] of encoded.headers) fields.set(key, value);
  fields.set("Nats-Stream", "ENVOY_MAILBOXES");
  fields.set("Nats-Sequence", "1");
  fields.set("Nats-Subject", sessionMailboxSubject(SESSION, oldContext));
  b.server.publish(sessionLiveSubject(SESSION, oldContext), encoded.body, { headers: fields });
  await b.run(1200);
  expect(b.seen).toEqual([]);
  expect(b.news.some(({ answered }) => answered.includes("old-change"))).toBe(false);
  const replacementAt = b.clock.now();
  gate.resolve();
  await b.run(100);
  expect(verbs(b, replacementAt).slice(0, 2)).toEqual(["heartbeat", "list"]);
  const lists = b.sent.filter(
    ({ at, subject }) => at >= replacementAt && subject.startsWith("envoy.catchup.v1.list.")
  );
  const first = lists[0];
  expect(first && decodeSessionListRequest(first.data)).toMatchObject({
    start: false,
    add: [],
    remove: [],
  });
  expect(b.seen).toEqual([]);
  b.mail.crash();
});

test("ended rights stop buffered mail before replacement dialing completes", async () => {
  const b = new Bench();
  b.hold = "session";
  b.start();
  await b.run(100);
  for (let id = 1; id <= 17; id++) b.store(id);
  await b.run(100);
  expect(b.seen).toHaveLength(16);
  const gate = Promise.withResolvers<void>();
  b.beforeSignIn = () => gate.promise;
  b.rights(["ACME", "OPS"]);
  b.answer("m1", "handled");
  await b.run(100);
  expect(b.seen).toHaveLength(16);
  gate.resolve();
  await b.run(100);
  b.mail.crash();
});

test("an old connection that closes during the dial for new rights brings no second dial", async () => {
  const b = new Bench();
  b.start();
  await b.run(100);
  const before = b.hub.dials;
  const gate = Promise.withResolvers<void>();
  b.beforeSignIn = () => gate.promise;
  b.rights(["ACME", "OPS"]);
  await b.run(100);
  b.giveUp();
  await b.run(100);
  gate.resolve();
  await b.run(60_000);
  expect(b.hub.dials).toBe(before + 1);
  b.store(1);
  await b.run(100);
  expect(b.seen).toEqual(["m1"]);
  b.mail.crash();
});
