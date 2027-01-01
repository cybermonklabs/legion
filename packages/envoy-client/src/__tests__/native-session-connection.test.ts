import { expect, test } from "bun:test";
import { decodeHeartbeatRequest, decodeSessionListRequest } from "@legion/contracts/envoy-native";
import { SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { openSessionMail } from "../native/mail-open";

for (const ending of ["close", "end"] as const) {
  test(`start, live copy, gap, receipt, break, rights and ${ending}`, async () => {
    const b = new Bench();
    b.start();
    await b.run(100);
    expect(b.ready()).toBe(true);
    const first = b.calls("list")[0];
    expect(first && decodeSessionListRequest(first.request.body)).toMatchObject({
      start: true,
      add: [],
      remove: [],
    });
    b.store(1);
    await b.run(100);
    expect(b.seen).toEqual(["m1"]);
    expect(b.service.place(SESSION).seq).toBe(1n);
    b.service.noteGap(SESSION, { since: b.clock.now() - 100 });
    await b.run(90000);
    expect(b.seen).toContain("gap");
    expect(b.service.gaps(SESSION)).toEqual([]);
    b.break();
    b.store(2);
    await b.run(100);
    expect(b.seen).not.toContain("m2");
    b.comeBack();
    await b.run(100);
    expect(b.seen).toEqual(["m1", "gap", "m2"]);
    b.rights(["ACME", "OPS"]);
    await b.run(100);
    b.store(3, "OPS");
    await b.run(100);
    expect(b.seen.at(-1)).toBe("m3");
    const done = b.mail[ending](5000);
    await b.run(5000);
    await done;
    expect(b.service.list(SESSION) === undefined).toBe(ending === "end");
    expect(b.broken()).toEqual([]);
  });
}

test("RD7: a put-off message comes again from memory where the page of a new reading hides it", async () => {
  const b = new Bench();
  b.hold = "session";
  const mail = openSessionMail(b.opening());
  await b.run(250);
  b.store(1);
  await b.run(500);
  b.break();
  await b.run(500);
  b.comeBack();
  await b.run(3_000);
  b.store(2);
  b.store(3);
  await b.run(3_000);
  b.answer("m2", "not-now");
  b.answer("m1", "not-now");
  b.answer("m3", "handled");
  b.service.hide(SESSION, 2n, true);
  await b.run(4_900);
  expect(b.seen).toEqual(["m1", "m2", "m3"]);
  await b.run(1_000);
  expect(b.seen).toEqual(["m1", "m2", "m3", "m1", "m2"]);
  b.answer("m1", "handled");
  await b.run(60_000);
  expect(b.service.place(SESSION).seq).toBe(1n);
  b.answer("m2", "handled");
  await b.run(1_000);
  expect(b.service.place(SESSION).seq).toBe(3n);
  await mail.close(0);
});

test("an unsaved list retries after five seconds without blocking mail", async () => {
  const b = new Bench();
  b.save = async () => {
    throw new Error("disk full");
  };
  b.start();
  await b.run(100);
  b.store(1);
  await b.run(100);
  expect(b.seen).toEqual(["m1"]);
  const count = b.news.length;
  b.save = async () => {};
  await b.run(5000);
  expect(b.news.length).toBeGreaterThan(count);
  expect(b.logs).toEqual(["session mail: save failed: Error (message withheld)"]);
  b.mail.crash();
});

for (const [failure, kind] of [
  [new Error("no room for m1"), "Error"],
  [Object.create(null), "a thrown object"],
] as const)
  test(`a give that fails with ${kind} is in the log by that word alone, and the message comes again`, async () => {
    const b = new Bench();
    const { host, ...opening } = b.opening();
    let gives = 0;
    const mail = openSessionMail({
      ...opening,
      host: {
        ...host,
        give: async (item) => {
          gives += 1;
          if (gives === 1) throw failure;
          await host.give(item);
        },
      },
    });
    await b.run(100);
    b.store(1);
    await b.run(6_000);
    expect(b.seen).toEqual(["m1"]);
    expect(b.logs).toEqual([`session mail: give failed: ${kind} (message withheld)`]);
    await mail.close(0);
  });

test("a host that fails with no text on a word or on its presence keeps its heartbeat", async () => {
  const b = new Bench();
  const { host, presence, ...opening } = b.opening();
  let asked = 0;
  b.service.plan("heartbeat", { answer: "bad_request" });
  const mail = openSessionMail({
    ...opening,
    presence: () => {
      asked += 1;
      if (asked === 1) throw Object.create(null);
      return presence();
    },
    host: {
      ...host,
      tellSession: () => {
        throw Object.create(null);
      },
    },
  });
  await b.run(91_000);
  expect(b.calls("heartbeat")).toHaveLength(2);
  expect(b.logs).toEqual([
    "the session's heartbeat failed: a thrown object (message withheld)",
    "a word to the host failed: a thrown object (message withheld)",
  ]);
  await mail.close(0);
});

for (const full of ["session", "role"] as const) {
  test(`sixteen ${full} calls do not block the other kind`, async () => {
    const b = new Bench();
    b.hold = full;
    b.start(true);
    await b.run(100);
    for (let id = 1; id <= 16; id++) {
      if (full === "session") b.store(id);
      else b.roles.store(`role-${id}`);
    }
    await b.run(100);
    expect(b.open.size).toBe(16);
    if (full === "session") b.roles.store("other-kind");
    else b.store(50);
    await b.run(100);
    expect(b.seen).toContain(full === "session" ? "other-kind" : "m50");
    const first = b.open.values().next().value;
    if (first === undefined) throw new Error("no held call");
    first("not-now");
    if (full === "session") b.roles.store("after-put-off");
    else b.store(51);
    await b.run(100);
    expect(b.seen).toContain(full === "session" ? "after-put-off" : "m51");
    b.mail.crash();
  });
}

test("unknown mail retries promptly while regular heartbeat time stays put", async () => {
  const b = new Bench();
  b.service.plan("heartbeat", { answer: { mailUnknown: 3000 } }, { answer: { mailUnknown: 3000 } });
  b.start();
  await b.run(7000);
  const times = b.calls("heartbeat").map(({ at }) => at - b.startedAt);
  expect(times.slice(0, 3)).toEqual([10, 3030, 6050]);
  expect(b.notices).not.toContainEqual({ kind: "presence-silent" });
  await b.run(84000);
  expect(b.calls("heartbeat").map(({ at }) => at - b.startedAt)).toContain(90010);
  b.mail.crash();
});

test("heartbeat advertises only copies actually at the host", async () => {
  const b = new Bench();
  b.hold = "session";
  b.start();
  await b.run(100);
  for (let id = 1; id <= 20; id++) b.store(id);
  await b.run(90100);
  const last = b.calls("heartbeat").at(-1);
  const request = decodeHeartbeatRequest(last?.request.body ?? "", SESSION);
  expect(request).toMatchObject({ mail: { mailbox_id: "mailbox-1" } });
  expect("mail" in request ? request.mail?.at_host : undefined).toEqual(new Map([[SESSION, 16n]]));
  b.mail.crash();
});

test("end transfers handled ids above unanswered receipts, not open copies", async () => {
  const b = new Bench();
  b.hold = "session";
  b.start();
  await b.run(100);
  b.service.plan("receipt", { answer: "lost" });
  for (let id = 1; id <= 3; id++) b.store(id);
  await b.run(100);
  b.answer("m2", "handled");
  await b.run(100);
  const ended = b.mail.end(5000);
  await b.run(5000);
  expect(await ended).toEqual({ handled: ["2".padStart(64, "0")] });
  const ends = b.sent.filter(
    ({ subject, data }) =>
      subject.startsWith("envoy.catchup.v1.list.") && "end" in decodeSessionListRequest(data)
  );
  const presence = b.sent.filter(
    ({ subject, data }) =>
      subject.startsWith("envoy.catchup.v1.heartbeat.") &&
      "end" in decodeHeartbeatRequest(data, SESSION)
  );
  expect(ends[0]?.at).toBe(presence[0]?.at);
  expect((ends[0]?.at ?? Infinity) - b.startedAt).toBeLessThanOrEqual(3300);
});

for (const ending of ["close", "end"] as const)
  test(`rule 14: ${ending} waits for a role's open message before either end, and no heartbeat goes between them`, async () => {
    const b = new Bench();
    b.hold = "role";
    b.start(true);
    await b.run(100);
    b.roles.store("for the role");
    await b.run(85_000);
    expect(b.open.has("for the role")).toBe(true);
    const from = b.clock.now();
    void b.mail[ending](20_000);
    await b.run(8_000);
    b.answer("for the role", "handled");
    await b.run(2_000);
    const sent = b.sent.flatMap(({ at, subject, data }) => {
      const [, , , verb] = subject.split(".");
      if (at < from) return [];
      if (verb === "heartbeat")
        return ["end" in decodeHeartbeatRequest(data, SESSION) ? "presence ends" : "heartbeat"];
      return verb === "list" && "end" in decodeSessionListRequest(data) ? ["list ends"] : [];
    });
    expect(sent).toEqual([
      "heartbeat",
      ...(ending === "end" ? ["list ends"] : []),
      "presence ends",
    ]);
  });

test("stopping inside give starts no later buffered message", async () => {
  const b = new Bench();
  let done: Promise<unknown> | undefined;
  b.onGive = () => {
    done = b.mail.end(5000);
  };
  b.start();
  await b.run(100);
  for (let id = 1; id <= 6; id++) b.store(id);
  await b.run(5000);
  await done;
  expect(b.seen).toEqual(["m1"]);
});

test("an idle close ends presence without waiting for the reserve", async () => {
  const b = new Bench();
  b.start();
  await b.run(100);
  let closed = false;
  void b.mail.close(5000).then(() => {
    closed = true;
  });
  await b.run(100);
  expect(closed).toBe(true);
  expect(
    b.sent.some(
      ({ subject, data }) =>
        subject.startsWith("envoy.catchup.v1.heartbeat.") &&
        "end" in decodeHeartbeatRequest(data, SESSION)
    )
  ).toBe(true);
});
