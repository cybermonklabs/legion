import { expect, test } from "bun:test";
import * as reads from "./envoy-native-session-read-page";
import { refusalOf } from "./envoy-native-vectors.test-support";

const request_id = "0123456789abcdef0123456789abcdef";
const message: reads.SessionReadMessage = {
  log_seq: 1n,
  kind: "message",
  message_id: "a".repeat(64),
  first_at: 1,
  publication_digest: "b".repeat(64),
  publisher: "dispatch",
  mention_dedupe_keys: new Map(),
  origin_subject: "notifications.dispatch",
  origin_project: "",
  body: "{}",
};
const page: reads.SessionReadPage = {
  status: "page",
  log_id: "l",
  reached: 1n,
  more: false,
  unreadable: [],
  leaves_out: [],
  messages: [message],
};

test("an encoder refuses what its decoder refuses", () => {
  const request = { request_id, topic: "a", limit: 50 };
  const refusedRequest = (change: object) =>
    refusalOf(() => reads.encodeSessionReadRequest({ ...request, ...change }));
  expect(refusedRequest({})).toBeUndefined();
  expect(refusedRequest({ limit: 101 })).toContain("limit");
  expect(refusedRequest({ after: { log_id: "l", log_seq: 1n }, since: 1 })).toContain("since");
  expect(refusedRequest({ log_id: "l", log_seq: 1n })).toContain("more than one form");

  const refusedPage = (change: Partial<reads.SessionReadPage>) =>
    refusalOf(() =>
      reads.encodeSessionReadPageAnswer({ request_id, result: { ...page, ...change } })
    );
  expect(refusedPage({})).toBeUndefined();
  expect(refusedPage({ reached: 0n })).toContain("behind the end of the page");
  expect(refusedPage({ unreadable: [{ from: 1n, to: 2n }] })).toContain("to is not");
  expect(refusedPage({ expired: { from: 1n, to: 2n } })).toContain("to is not");
  expect(refusedPage({ leaves_out: ["CI"] })).toContain("leaves_out 0 is not");
  expect(refusedPage({ messages: [{ ...message, first_at: 0 }] })).toContain("first_at");
});
