/** These rows test Chromium's original-response capture, not Dispatch's server. Playwright's
 *  own fixtures avoid resetting or signing into a database that none of these requests reaches.
 *
 *  @stack real a local HTTP server answers one list request with a body above Chromium's default
 *  20 MB DevTools buffer, then answers the same address differently; it streams and aborts an
 *  answer, and answers over a deliberately small buffer. No Dispatch server is needed. */
import { once } from "node:events";
import { createServer, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";
import { test as base, expect } from "@playwright/test";

import { LIST_LIMIT } from "./tab-work/bounds";
import { captureListResponses } from "./tab-work/list-responses";

const MIB = 1024 * 1024;
const LARGE_KEY = "GET /large-list?limit=200";
const ABORTED_KEY = "GET /aborted-list?limit=200";
const OVERFLOW_KEY = "GET /overflow-list?limit=200";
const CACHED_KEY = "GET /cached-list?limit=200";
const CACHED_ETAG = '"cached-list-201"';

interface ListServer {
  readonly cachedRequests: { ifNoneMatch: string | undefined; status: number }[];
  origin: string;
  readonly gets: string[];
  largeBytes: number;
  overflowBytes: number;
  abort(): void;
}

const test = base.extend<{ lists: ListServer }>({
  // biome-ignore lint/correctness/noEmptyPattern: the local HTTP server needs no other fixture.
  lists: async ({}, use) => {
    let aborted: ServerResponse | undefined;
    const lists: ListServer = {
      abort: () => {
        if (aborted === undefined) throw new Error("the streamed response has not started");
        aborted.destroy();
      },
      cachedRequests: [],
      gets: [],
      largeBytes: 0,
      origin: "",
      overflowBytes: 0,
    };
    const server = createServer((request, response) => {
      const path = new URL(request.url ?? "/", "http://fixture.invalid").pathname;
      if (request.method === "GET" && path.endsWith("-list")) lists.gets.push(path);
      response.setHeader("Cache-Control", "no-store");
      if (path === "/") {
        response.setHeader("Content-Type", "text/html");
        response.end("<!doctype html><title>Original list responses</title>");
        return;
      }
      response.setHeader("Content-Type", "application/json");
      if (path === "/cached-list") {
        const ifNoneMatch = request.headers["if-none-match"];
        response.setHeader("Cache-Control", "no-cache");
        response.setHeader("ETag", CACHED_ETAG);
        response.once("finish", () => {
          lists.cachedRequests.push({ ifNoneMatch, status: response.statusCode });
        });
        if (ifNoneMatch === CACHED_ETAG) {
          response.writeHead(304).end();
        } else {
          response.end(JSON.stringify({ items: Array.from({ length: 201 }, (_, id) => ({ id })) }));
        }
        return;
      }
      if (path === "/large-list") {
        // Each row has enough payload that 201 rows exceed the default 20 MiB CDP resource
        // buffer. The server changes its next answer, so replaying cannot count this body.
        const items =
          lists.gets.length === 1
            ? Array.from({ length: 201 }, (_, id) => ({ id, text: "x".repeat(128 * 1024) }))
            : [{ id: 0 }];
        const body = JSON.stringify({ items });
        if (lists.gets.length === 1) lists.largeBytes = Buffer.byteLength(body);
        response.end(body);
        return;
      }
      if (path === "/aborted-list") {
        aborted = response;
        // The browser sees headers and part of a body before the row destroys this response.
        response.write('{"items":[{"id":0},');
        return;
      }
      if (path === "/overflow-list") {
        const body = JSON.stringify({ items: [{ text: "x".repeat(2 * MIB) }] });
        lists.overflowBytes = Buffer.byteLength(body);
        response.end(body);
        return;
      }
      response.writeHead(404).end();
    });
    server.listen(0, "127.0.0.1");
    await once(server, "listening");
    try {
      lists.origin = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
      await use(lists);
    } finally {
      const closed = once(server, "close");
      server.closeAllConnections();
      server.close();
      await closed;
    }
  },
});

// SLOW(>=2s): transfers and counts an original response larger than Chromium's default 20 MiB buffer.
test("an original 201-item body still exceeds 200 after the same URL answers 1, without a counting GET", async ({
  browser,
  lists,
}) => {
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    const capture = await captureListResponses(page, "agents", (key) => key === LARGE_KEY);
    try {
      await page.goto(lists.origin);
      const original = await page.evaluate(async () => {
        const response = await fetch("/large-list?limit=200");
        const body = await response.json();
        return body.items.length;
      });
      expect(original).toBe(201);
      await expect
        .poll(() => capture.reads())
        .toEqual([{ itemsAnswered: 201, key: LARGE_KEY, page: "agents" }]);
      expect(lists.largeBytes).toBeGreaterThan(20 * MIB);
      expect(lists.gets).toEqual(["/large-list"]);
      expect(original).toBeGreaterThan(LIST_LIMIT);

      const later = await page.evaluate(async () => {
        const response = await fetch("/large-list?limit=200");
        const body = await response.json();
        return body.items.length;
      });
      expect(later).toBe(1);
      await expect
        .poll(() => capture.reads())
        .toEqual([
          { itemsAnswered: 201, key: LARGE_KEY, page: "agents" },
          { itemsAnswered: 1, key: LARGE_KEY, page: "agents" },
        ]);
      await capture.settle();
      expect(lists.gets).toEqual(["/large-list", "/large-list"]);
      expect(Math.max(...capture.reads().map((read) => read.itemsAnswered ?? 0))).toBeGreaterThan(
        LIST_LIMIT
      );
    } finally {
      await capture.close();
    }
  } finally {
    await context.close();
  }
});

test("a cached 201-item body still exceeds 200 after a 304 revalidation, without a counting GET", async ({
  browser,
  lists,
}) => {
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    const capture = await captureListResponses(page, "agents", (key) => key === CACHED_KEY);
    try {
      await page.goto(lists.origin);
      const original = await page.evaluate(async () => {
        const response = await fetch("/cached-list?limit=200");
        const body = await response.json();
        return body.items.length;
      });
      expect(original).toBe(201);
      await expect
        .poll(() => capture.reads())
        .toEqual([{ itemsAnswered: 201, key: CACHED_KEY, page: "agents" }]);
      expect(lists.cachedRequests).toEqual([{ ifNoneMatch: undefined, status: 200 }]);
      expect(lists.gets).toEqual(["/cached-list"]);

      const revalidated = await page.evaluate(async () => {
        const response = await fetch("/cached-list?limit=200");
        const body = await response.json();
        return body.items.length;
      });
      expect(revalidated).toBe(201);
      await expect
        .poll(() => capture.reads())
        .toEqual([
          { itemsAnswered: 201, key: CACHED_KEY, page: "agents" },
          { itemsAnswered: 201, key: CACHED_KEY, page: "agents" },
        ]);
      await capture.settle();
      expect(lists.cachedRequests).toEqual([
        { ifNoneMatch: undefined, status: 200 },
        { ifNoneMatch: CACHED_ETAG, status: 304 },
      ]);
      expect(lists.gets).toEqual(["/cached-list", "/cached-list"]);
      expect(capture.reads()[1]?.itemsAnswered).toBeGreaterThan(LIST_LIMIT);
    } finally {
      await capture.close();
    }
  } finally {
    await context.close();
  }
});

test("an aborted original response stays uncounted without a crash or a counting GET", async ({
  browser,
  lists,
}) => {
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    let crashes = 0;
    page.on("crash", () => {
      crashes += 1;
    });
    const capture = await captureListResponses(page, "agents", (key) => key === ABORTED_KEY);
    try {
      await page.goto(lists.origin);
      const responseSeen = page.waitForResponse(`${lists.origin}/aborted-list?limit=200`);
      const failed = page.waitForEvent("requestfailed", (request) =>
        request.url().endsWith("/aborted-list?limit=200")
      );
      const fetched = page.evaluate(async () => {
        try {
          await (await fetch("/aborted-list?limit=200")).text();
          return "completed";
        } catch {
          return "failed";
        }
      });
      const [outcome] = await Promise.all([
        fetched,
        responseSeen.then(() => lists.abort()),
        failed,
      ]);
      expect(outcome).toBe("failed");
      await expect
        .poll(() => capture.reads())
        .toEqual([{ itemsAnswered: null, key: ABORTED_KEY, page: "agents" }]);
      await capture.settle();
      expect(crashes).toBe(0);
      expect(lists.gets).toEqual(["/aborted-list"]);
    } finally {
      await capture.close();
    }
  } finally {
    await context.close();
  }
});

test("a 2 MiB original response over a 1 MiB resource buffer stays uncounted without a counting GET", async ({
  browser,
  lists,
}) => {
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    const capture = await captureListResponses(page, "agents", (key) => key === OVERFLOW_KEY, {
      maxResourceBufferSize: MIB,
      maxTotalBufferSize: 4 * MIB,
    });
    try {
      await page.goto(lists.origin);
      expect(
        await page.evaluate(async () => {
          const response = await fetch("/overflow-list?limit=200");
          const body = await response.json();
          return body.items.length;
        })
      ).toBe(1);
      await expect
        .poll(() => capture.reads())
        .toEqual([{ itemsAnswered: null, key: OVERFLOW_KEY, page: "agents" }]);
      await capture.settle();
      expect(lists.overflowBytes).toBeGreaterThan(2 * MIB);
      expect(lists.gets).toEqual(["/overflow-list"]);
    } finally {
      await capture.close();
    }
  } finally {
    await context.close();
  }
});
