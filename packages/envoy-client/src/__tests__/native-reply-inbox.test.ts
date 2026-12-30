import { expect, test } from "bun:test";
import { headers, type Msg, type NatsConnection } from "@nats-io/nats-core";
import { MemoryHub } from "../../test/native/memory-nats";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { ReplyInbox } from "../native/reply-inbox";

test("rule 1: a cancelled reply and a status response change nothing", async () => {
  const clock = new Timeline(0, 12);
  const hub = new MemoryHub(clock);
  const connection = hub.connect();
  const inbox = new ReplyInbox(connection, "_INBOX.test");
  const given: string[] = [];
  const request = (word: string) =>
    inbox.request(
      word,
      () => given.push(word),
      () => {}
    );
  request("kept");
  const drop = request("dropped");
  drop();
  const status = headers(503, "No Responders");
  connection.publish("_INBOX.test.kept", "", { headers: status });
  connection.publish("_INBOX.test.dropped", "answer");
  await clock.runUntil(10);
  expect(given).toEqual([]);
  connection.publish("_INBOX.test.kept", "answer");
  connection.publish("_INBOX.test.kept", "duplicate");
  await clock.runUntil(20);
  expect(given).toEqual(["kept"]);
  inbox.close();
});

test("rule 14: an immediate responder cannot answer from inside send", async () => {
  let deliver: (message: Msg) => void = () => {};
  const connection = {
    subscribe: (_: string, options: { callback: (error: null, message: Msg) => void }) => {
      deliver = (message) => options.callback(null, message);
      return { unsubscribe: () => {} };
    },
  } as unknown as NatsConnection;
  const inbox = new ReplyInbox(connection, "_INBOX.test");
  const events: string[] = [];
  inbox.request(
    "one",
    () => events.push("answer"),
    (subject) => deliver({ subject, data: new Uint8Array() } as Msg)
  );
  events.push("returned");
  expect(events).toEqual(["returned"]);
  await null;
  expect(events).toEqual(["returned", "answer"]);
  inbox.close();
});

test("rule 14: cancelling an already delivered answer prevents its callback", async () => {
  let deliver: (message: Msg) => void = () => {};
  const connection = {
    subscribe: (_: string, options: { callback: (error: null, message: Msg) => void }) => {
      deliver = (message) => options.callback(null, message);
      return { unsubscribe: () => {} };
    },
  } as unknown as NatsConnection;
  const inbox = new ReplyInbox(connection, "_INBOX.test");
  const given: string[] = [];
  const drop = inbox.request(
    "one",
    () => given.push("answer"),
    (subject) => deliver({ subject, data: new Uint8Array() } as Msg)
  );
  drop();
  await null;
  expect(given).toEqual([]);
  inbox.close();
});
