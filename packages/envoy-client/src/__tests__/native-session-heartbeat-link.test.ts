import { expect, test } from "bun:test";
import {
  decodeHeartbeatRequest,
  encodeHeartbeatAnswer,
  type HeartbeatMail,
  sessionServiceReplyPrefix,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";

test("a late heartbeat keeps the list fence from its send", async () => {
  const b = new Bench();
  b.start();
  await b.run(100);
  b.service.plan("heartbeat", { answer: { lateBy: 1000 } });
  await b.run(89910);
  b.mail.change([{ id: "new-topic", topic: "notifications.dispatch.ACME-2.>", kind: "follow" }]);
  await b.run(100);
  const lists = b.calls("list").length;
  await b.run(1100);
  expect(b.calls("list")).toHaveLength(lists);
  expect(b.news.some(({ answered }) => answered.includes("new-topic"))).toBe(true);
  b.mail.crash();
});

test("rule 14: a second heartbeat answer changes neither presence nor session mail", async () => {
  const bench = new Bench();
  bench.start();
  await bench.run(100);
  bench.service.plan("heartbeat", { answer: "lost" });
  await bench.run(89910);
  const sent = bench.sent
    .filter(({ subject }) => subject.startsWith("envoy.catchup.v1.heartbeat."))
    .at(-1);
  if (sent === undefined) throw new Error("no heartbeat");
  const request = decodeHeartbeatRequest(sent.data, SESSION);
  const context = tokenAnswerContextId(rightsTo("ACME"), SESSION);
  const reply = `${sessionServiceReplyPrefix(SESSION, context)}.${request.request_id}`;
  bench.server.publish(
    reply,
    encodeHeartbeatAnswer({ request_id: request.request_id, result: { presence: "stands" } })
  );
  await bench.run(10);
  const reads = bench.calls("mail").length;
  bench.server.publish(
    reply,
    encodeHeartbeatAnswer({
      request_id: request.request_id,
      result: {
        presence: "stands",
        mail: {
          state: "known",
          mailbox_id: "mailbox-1",
          log_id: "log-1",
          list_seq: bench.service.list(SESSION)?.list_seq ?? 1n,
          list_write: bench.service.list(SESSION)?.write ?? "",
          list_read: true,
          newest: new Map([[SESSION, 999n]]),
          taken_off: new Map(),
          gaps: false,
          given_again: false,
          replaces_wanted: false,
        },
      },
    })
  );
  await bench.run(10);
  expect(bench.mail.status().reach).toBe(0n);
  expect(bench.calls("mail")).toHaveLength(reads);
  const beats = bench.calls("heartbeat").length;
  bench.server.publish(
    reply,
    encodeHeartbeatAnswer({
      request_id: request.request_id,
      refusal: { code: "unavailable", retry_after_ms: 1000 },
    })
  );
  await bench.run(3000);
  expect(bench.calls("heartbeat")).toHaveLength(beats);
  bench.mail.crash();
});

test.each([
  { when: "while no newer one is out", isNewerOut: false, reads: 1 },
  { when: "after a newer one went out", isNewerOut: true, reads: 0 },
])(
  "rule 14: the late mail part of a heartbeat $when asks for $reads read",
  async ({ isNewerOut, reads }) => {
    const bench = new Bench();
    bench.start();
    await bench.run(100);
    bench.service.plan("heartbeat", { answer: "lost" }, { answer: "lost" });
    const before = bench.calls("heartbeat").length;
    await bench.run(89_910 + (isNewerOut ? 1_100 : 500));
    expect(bench.calls("heartbeat")).toHaveLength(before + (isNewerOut ? 2 : 1));
    const sent = bench.sent.filter(({ subject }) =>
      subject.startsWith("envoy.catchup.v1.heartbeat.")
    )[before];
    if (sent === undefined) throw new Error("no heartbeat");
    const { request_id } = decodeHeartbeatRequest(sent.data, SESSION);
    const context = tokenAnswerContextId(rightsTo("ACME"), SESSION);
    const list = bench.service.list(SESSION);
    const mail: HeartbeatMail = {
      state: "known",
      mailbox_id: "mailbox-1",
      log_id: "log-1",
      list_seq: list?.list_seq ?? 1n,
      list_write: list?.write ?? "",
      list_read: true,
      newest: new Map([[SESSION, 999n]]),
      taken_off: new Map(),
      gaps: false,
      given_again: false,
      replaces_wanted: false,
    };
    const count = bench.calls("mail").length;
    bench.server.publish(
      `${sessionServiceReplyPrefix(SESSION, context)}.${request_id}`,
      encodeHeartbeatAnswer({ request_id, result: { presence: "stands", mail } })
    );
    await bench.run(20);
    expect(bench.calls("mail")).toHaveLength(count + reads);
    bench.mail.crash();
  }
);

test("a read that the service has called wrong goes again as a regular heartbeat goes out, not at its answer", async () => {
  const b = new Bench();
  b.service.plan("mail", { answer: "bad_request" });
  b.start();
  await b.run(80_000);
  expect(b.calls("mail")).toHaveLength(1);
  b.service.plan("heartbeat", ...Array.from({ length: 5 }, () => ({ answer: "lost" as const })));
  await b.run(10_500);
  const beat = b.calls("heartbeat").at(-1);
  expect(beat?.answers).toEqual([]);
  expect(b.calls("mail").map(({ at }) => at)).toEqual([b.startedAt + 50, beat?.at ?? 0]);
  b.mail.crash();
});

test("a read that the service has called wrong goes with a new connection whose heartbeat is the regular one", async () => {
  const b = new Bench();
  b.service.plan("mail", { answer: "bad_request" });
  b.start();
  await b.run(100);
  b.break();
  await b.run(95_000);
  b.comeBack();
  await b.run(1_000);
  const beats = b.calls("heartbeat").map(({ at }) => at - b.startedAt);
  expect(beats).toEqual([10, 95_110]);
  expect(b.calls("mail").map(({ at }) => at - b.startedAt)).toEqual([50, 95_110]);
  b.mail.crash();
});

test("a regular heartbeat of a connection whose rights have ended lets such a read go under the new ones", async () => {
  const b = new Bench();
  b.service.plan("mail", { answer: "bad_request" });
  b.start();
  await b.run(100);
  const gate = Promise.withResolvers<void>();
  b.beforeSignIn = () => gate.promise;
  b.rights(["ACME", "OPS"]);
  b.break();
  await b.run(95_000);
  b.comeBack();
  await b.run(100);
  expect(b.calls("mail")).toHaveLength(1);
  gate.resolve();
  await b.run(1_000);
  expect(b.calls("mail").map(({ at }) => at - b.startedAt)).toEqual([50, 95_230]);
  b.mail.crash();
});

for (const first of ["known", "unknown"] as const) {
  test(`HB2: of two mail parts under one request only the first counts, ${first} first`, async () => {
    const b = new Bench();
    b.start();
    await b.run(100);
    b.service.plan("heartbeat", { answer: "lost" });
    await b.run(89_910);
    const beat = b.calls("heartbeat").at(-1);
    const { request_id } = decodeHeartbeatRequest(beat?.request.body ?? "", SESSION);
    const list = b.service.list(SESSION);
    const context = tokenAnswerContextId(rightsTo("ACME"), SESSION);
    const say = (mail: HeartbeatMail) =>
      b.server.publish(
        `${sessionServiceReplyPrefix(SESSION, context)}.${request_id}`,
        encodeHeartbeatAnswer({ request_id, result: { presence: "stands", mail } })
      );
    const known: HeartbeatMail = {
      state: "known",
      mailbox_id: "mailbox-1",
      log_id: "log-1",
      list_seq: list?.list_seq ?? null,
      list_write: list?.write ?? null,
      list_read: true,
      newest: new Map([[SESSION, 0n]]),
      taken_off: new Map(),
      gaps: false,
      given_again: false,
      replaces_wanted: false,
    };
    const unknown: HeartbeatMail = { state: "unknown", retry_after_ms: 3_000 };
    for (const mail of first === "known" ? [known, unknown] : [unknown, known]) say(mail);
    const beats = b.calls("heartbeat").length;
    await b.run(500);
    expect(b.calls("heartbeat")).toHaveLength(beats);
    const confirmedAt = b.mail.status().listConfirmedAt;
    if (first === "known") expect(confirmedAt).toBe(b.startedAt + 90_000);
    else expect(confirmedAt).toBeUndefined();
    await b.run(3_000);
    expect(b.calls("heartbeat").length - beats).toBe(first === "known" ? 0 : 1);
    b.mail.crash();
  });
}

test("HB9: a mail part that cannot be read leaves the presence as answered, and the next regular heartbeat asks again", async () => {
  const b = new Bench();
  b.start();
  await b.run(100);
  const raw = JSON.stringify({
    request_id: "$request_id",
    result: { presence: "stands", mail: { state: "known", list_seq: "a text" } },
  });
  b.service.plan("heartbeat", { answer: { raw } });
  await b.run(89_910 + 60_000);
  const beats = b.calls("heartbeat").map(({ at }) => at - b.startedAt);
  expect(beats).toEqual([10, 90_010]);
  expect(b.notices).toEqual([]);
  await b.run(31_000);
  expect(b.calls("heartbeat")).toHaveLength(3);
  expect(b.notices).toEqual([]);
  b.mail.crash();
});
