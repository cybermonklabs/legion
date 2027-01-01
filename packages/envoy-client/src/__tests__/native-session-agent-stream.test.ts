import { expect, test } from "bun:test";
import { agentStreamControlSubject, agentStreamFramesSubject } from "@legion/contracts";
import { SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";

const CONTROL = agentStreamControlSubject(SESSION);
const REPLY = `_INBOX.asker.${SESSION}.token`;
const bytes = (text: string) => new TextEncoder().encode(text);
const text = (data: Uint8Array) => new TextDecoder().decode(data);

async function opened() {
  const bench = new Bench();
  const mail = bench.session();
  await bench.run(100);
  const orders: { order: string; reply?: (answer: Uint8Array) => boolean }[] = [];
  mail.onOrder((order, reply) => {
    orders.push({ order: text(order), ...(reply && { reply }) });
  });
  const ask = async (order: string, reply?: string) => {
    bench.server.publish(CONTROL, order, reply === undefined ? {} : { reply });
    await bench.run(10);
  };
  const sentOn = (subject: string) =>
    bench.sent.filter((sent) => sent.subject === subject).map(({ data }) => text(data));
  return { bench, mail, orders, ask, sentOn };
}

test("an order comes at once while sixteen calls of give are open", async () => {
  const { bench, mail, orders, ask, sentOn } = await opened();
  bench.hold = "session";
  for (let id = 1; id <= 17; id++) bench.store(id);
  await bench.run(100);
  expect(bench.open.size).toBe(16);
  await ask("stop", REPLY);
  expect(orders.map(({ order }) => order)).toEqual(["stop"]);
  expect(bench.open.size).toBe(16);
  expect(orders[0]?.reply?.(bytes("stopped"))).toBe(true);
  expect(sentOn(REPLY)).toEqual(["stopped"]);
  await mail.close(0);
});

test("an order whose reply subject this session may not use comes without a reply", async () => {
  const { mail, orders, ask } = await opened();
  for (const reply of [
    undefined,
    "_INBOX.asker",
    `_INBOX.asker.${SESSION}`,
    "_INBOX.asker.another-session.token",
    `other.asker.${SESSION}.token`,
  ])
    await ask("watch", reply);
  expect(orders).toEqual(Array.from({ length: 5 }, () => ({ order: "watch" })));
  await mail.close(0);
});

test("a new connection takes orders again by itself, and an earlier order is answered on it", async () => {
  const { bench, mail, orders, ask, sentOn } = await opened();
  await ask("first", REPLY);
  bench.rights(["ACME", "OPS"]);
  await bench.run(100);
  expect(bench.hub.dials).toBeGreaterThan(2);
  await ask("second", REPLY);
  expect(orders.map(({ order }) => order)).toEqual(["first", "second"]);
  expect(orders[0]?.reply?.(bytes("late"))).toBe(true);
  expect(sentOn(REPLY)).toEqual(["late"]);
  await mail.close(0);
});

test("without a connection a frame and an answer are not sent, and none goes out later", async () => {
  const { bench, mail, orders, ask, sentOn } = await opened();
  await ask("replay", REPLY);
  expect(mail.sendFrame(bytes("frame 1"))).toBe(true);
  bench.break();
  await bench.run(10);
  expect(mail.sendFrame(bytes("frame 2"))).toBe(false);
  expect(orders[0]?.reply?.(bytes("answer"))).toBe(false);
  bench.comeBack();
  await bench.run(100);
  expect(mail.sendFrame(bytes("frame 3"))).toBe(true);
  expect(sentOn(agentStreamFramesSubject(SESSION))).toEqual(["frame 1", "frame 3"]);
  expect(sentOn(REPLY)).toEqual([]);
  await mail.close(0);
  expect(mail.sendFrame(bytes("frame 4"))).toBe(false);
  expect(orders[0]?.reply?.(bytes("answer"))).toBe(false);
});

test("an answer that is too large for one message is not sent", async () => {
  const { bench, mail, orders, ask } = await opened();
  await ask("history", REPLY);
  bench.hub.mostBytes = 100;
  expect(orders[0]?.reply?.(new Uint8Array(101))).toBe(false);
  expect(orders[0]?.reply?.(new Uint8Array(100))).toBe(true);
  await mail.close(0);
});

test("a host that fails on an order has it in the log, and hears the next one", async () => {
  const { bench, mail, ask } = await opened();
  const heard: string[] = [];
  mail.onOrder((order) => {
    heard.push(text(order));
    if (heard.length === 1) throw new Error("no such view");
  });
  await ask("one");
  await ask("two");
  expect(heard).toEqual(["one", "two"]);
  expect(bench.logs.filter((line) => line.includes("live view"))).toHaveLength(1);
  await mail.close(0);
});

test("a host that fails on an order only after a wait has it in the log too, and hears the next one", async () => {
  const { bench, mail, ask } = await opened();
  const heard: string[] = [];
  const failures = [
    new Error("no such view"),
    Object.assign(new Error(), { name: Symbol("unreadable") }),
  ];
  mail.onOrder(async (order) => {
    heard.push(text(order));
    const failure = failures.shift();
    if (failure !== undefined) throw failure;
  });
  await ask("one", REPLY);
  await ask("two");
  await ask("three");
  expect(heard).toEqual(["one", "two", "three"]);
  expect(bench.logs).toEqual([
    "the host failed on an order to the live view: Error (message withheld)",
    "the host failed on an order to the live view: a failure that cannot be read",
  ]);
  await mail.close(0);
});

test("an order whose reply subject has an empty part comes without a reply", async () => {
  const { mail, orders, ask } = await opened();
  for (const reply of [
    `_INBOX..${SESSION}.token`,
    `_INBOX.asker.${SESSION}.`,
    `_INBOX.asker.${SESSION}..token`,
    `_INBOX.asker.${SESSION}.token.`,
  ])
    await ask(reply, reply);
  expect(orders.filter(({ reply }) => reply !== undefined)).toEqual([]);
  expect(orders).toHaveLength(4);
  await mail.close(0);
});

test("nobody takes an order before the host does, so that who asks hears it", async () => {
  const bench = new Bench();
  const mail = bench.session();
  await bench.run(100);
  expect(bench.hub.listens(CONTROL)).toBe(false);
  mail.onOrder(() => {});
  expect(bench.hub.listens(CONTROL)).toBe(true);
  await mail.close(0);
  expect(bench.hub.listens(CONTROL)).toBe(false);
});
