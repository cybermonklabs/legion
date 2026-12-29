import { expect, test } from "bun:test";
import { Bench } from "../../test/native/mail-bench";

test("S3 presence: an unfit start stays quiet and sends when the next presence fits", async () => {
  const b = new Bench();
  b.presence = { client_instance_id: "" };
  b.start();
  await b.run(30000);
  expect(b.calls("list")).toHaveLength(0);
  expect(b.sent.filter(({ subject }) => subject.startsWith("envoy.catchup.v1."))).toHaveLength(0);
  expect(b.notices).toContainEqual({ kind: "presence-unfit", field: "client_instance_id" });
  expect(b.clock.waiting).toBeLessThan(10);
  b.presence = {};
  await b.run(40000);
  expect(b.calls("list").length).toBeGreaterThan(0);
  expect(b.ready()).toBe(true);
  b.mail.crash();
});

test("S3 capabilities: written presence changes waiting mail but a failed write changes nothing", async () => {
  const b = new Bench();
  b.presence = { capabilities: ["steer"] };
  b.hold = "session";
  b.start();
  await b.run(100);
  b.store(1, "ACME", "steer");
  await b.run(100);
  expect(b.seen).toContain("m1");
  b.answer("m1", "not-now");
  b.presence = { capabilities: [] };
  const publish = b.hub.deliver.bind(b.hub);
  b.hub.deliver = (subject, data, reply, fields) => {
    if (subject.startsWith("envoy.catchup.v1.heartbeat.")) throw new Error("write failed");
    publish(subject, data, reply, fields);
  };
  await b.run(90000);
  expect(b.seen.filter((item) => item === "m1").length).toBeGreaterThan(1);
  b.hub.deliver = publish;
  b.answer("m1", "not-now");
  b.mail.heartbeatUp();
  await b.run(5100);
  const after = b.seen.length;
  await b.run(6000);
  expect(b.seen).toHaveLength(after);
  expect(b.service.notices.some(({ reason }) => reason.kind === "host_refused")).toBe(true);
  b.mail.crash();
});
