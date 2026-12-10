import { expect, test } from "bun:test";
import type { Page } from "@playwright/test";

import type { BusySettle, LostTab } from "../tab-work/bounds";
import { captureListResponses } from "../tab-work/list-responses";

const LIST_URL = "http://127.0.0.1:9/api/v1/issues?limit=200&project=P";

/** The busy settle that stopped the run, with the readings its breach carries. */
const BUSY: BusySettle = {
  boundMs: 600_000,
  pages: ["issue"],
  probes: [],
  stalled: [{ clockMs: 1, page: "issue", readWallMs: 600_000, taskMs: 599_000 }],
  targetMs: 2,
  waitedMs: 600_001,
  what: "context.clock.runFor for ask.answered's settle",
  where: "ask.answered",
};

/** A page whose CDP Network session the test drives: `emit` delivers one Network event, and
 *  `getResponseBody` answers or fails as the test says. */
function fakePage(getResponseBody: (requestId: string) => Promise<unknown>) {
  const handlers = new Map<string, (event: unknown) => void>();
  const cdp = {
    detach: () => Promise.resolve(),
    on: (event: string, handler: (event: unknown) => void) => {
      handlers.set(event, handler);
    },
    send: (method: string, params?: { readonly requestId: string }) =>
      method === "Network.getResponseBody" && params !== undefined
        ? getResponseBody(params.requestId)
        : Promise.resolve({}),
  };
  const page = { context: () => ({ newCDPSession: () => Promise.resolve(cdp) }) };
  const emit = (event: string, payload: unknown) => handlers.get(event)?.(payload);
  const request = (requestId: string) =>
    emit("Network.requestWillBeSent", { request: { method: "GET", url: LIST_URL }, requestId });
  return { emit, page: page as unknown as Page, request };
}

test("a list answer still unread when a busy settle stops the run takes that settle, without its readings, as its cause; a counted answer keeps its count", async () => {
  const fake = fakePage(() =>
    Promise.resolve({ base64Encoded: false, body: '{"issues":[1,2,3]}' })
  );
  const capture = await captureListResponses(fake.page, "board", () => true);
  fake.request("counted");
  fake.emit("Network.loadingFinished", { requestId: "counted" });
  await capture.settle();
  fake.request("unread");
  capture.stop(undefined, BUSY);
  const key = "GET /api/v1/issues?limit=200&project=P";
  expect(capture.reads()).toStrictEqual([
    { itemsAnswered: 3, key, page: "board" },
    {
      busyOf: { pages: ["issue"], what: BUSY.what, where: "ask.answered" },
      itemsAnswered: null,
      key,
      page: "board",
    },
  ]);
  await capture.close();
});

test("a lost page's unread answer keeps its loss's cause, whatever busy settle stops the run", async () => {
  const losses: readonly [LostTab, Record<string, unknown>][] = [
    [
      { cause: "crash", page: "board", where: "comment.created", words: null },
      { crashedAt: "comment.created" },
    ],
    [{ cause: "silent", missed: "marker", page: "board", where: "comment.created" }, {}],
    [{ cause: "hung", page: "board", where: "comment.created" }, {}],
  ];
  for (const [loss, cause] of losses) {
    const fake = fakePage(() => new Promise(() => undefined));
    const capture = await captureListResponses(fake.page, "board", () => true);
    fake.request("unread");
    capture.stop(loss, BUSY);
    expect(capture.reads()).toStrictEqual([
      {
        ...cause,
        itemsAnswered: null,
        key: "GET /api/v1/issues?limit=200&project=P",
        page: "board",
      },
    ]);
  }
});

test("a list answer whose load or body read failed before a busy settle stopped the run takes no cause", async () => {
  const fake = fakePage(() => Promise.reject(new Error("No resource with given identifier found")));
  const capture = await captureListResponses(fake.page, "board", () => true);
  fake.request("failed load");
  fake.emit("Network.loadingFailed", { requestId: "failed load" });
  fake.request("failed body");
  fake.emit("Network.loadingFinished", { requestId: "failed body" });
  await capture.settle();
  capture.stop(undefined, BUSY);
  const key = "GET /api/v1/issues?limit=200&project=P";
  expect(capture.reads()).toStrictEqual([
    { itemsAnswered: null, key, page: "board" },
    { itemsAnswered: null, key, page: "board" },
  ]);
  await capture.close();
});
