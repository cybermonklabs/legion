import { expect, test } from "bun:test";
import { decodeHeartbeatRequest, decodeSessionListRequest } from "@legion/contracts/envoy-native";
import { SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";

test("S3 regular: a lost heartbeat still retries a malformed mail call when sent", async () => {
  const b = new Bench();
  b.service.plan("mail", { answer: "bad_request" });
  b.service.plan("heartbeat", {}, { answer: "lost" });
  b.start();
  await b.run(100);
  expect(b.calls("mail")).toHaveLength(1);
  await b.run(89910);
  expect(b.calls("mail")).toHaveLength(2);
  b.mail.crash();
});

test("S3 end: an open role call keeps both session ends together until their shared reserve", async () => {
  const b = new Bench();
  b.hold = "role";
  b.start(true);
  await b.run(100);
  b.roles.store("open-role");
  await b.run(100);
  expect(b.open.size).toBe(1);
  const by = b.clock.now() + 5000;
  const ended = b.mail.end(5000);
  await b.run(5000);
  await ended;
  const listEnd = b.hub.published.find(
    ({ subject, data }) =>
      subject.startsWith("envoy.catchup.v1.list.") && "end" in decodeSessionListRequest(data)
  );
  const presenceEnd = b.hub.published.find(
    ({ subject, data }) =>
      subject.startsWith("envoy.catchup.v1.heartbeat.") &&
      "end" in decodeHeartbeatRequest(data, SESSION)
  );
  expect(listEnd).toBeDefined();
  expect(presenceEnd).toBeDefined();
  const sentList = b.sent.find(
    ({ subject, data }) =>
      subject === listEnd?.subject &&
      new TextDecoder().decode(data) === new TextDecoder().decode(listEnd.data)
  );
  const sentPresence = b.sent.find(
    ({ subject, data }) =>
      subject === presenceEnd?.subject &&
      new TextDecoder().decode(data) === new TextDecoder().decode(presenceEnd.data)
  );
  expect(sentList?.at).toBe(sentPresence?.at);
  expect(sentList?.at).toBeLessThanOrEqual(by - 2000);
});
