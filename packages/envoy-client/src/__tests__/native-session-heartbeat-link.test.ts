import { expect, test } from "bun:test";
import {
  decodeHeartbeatRequest,
  encodeHeartbeatAnswer,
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
