import { afterAll, describe, expect, test } from "bun:test";
import { EventEmitter } from "node:events";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import type { Page } from "./test";
import {
  excusedLines,
  excusedVisit,
  filesReachedBy,
  uncaughtBeside,
  unlessEnded,
  watchReads,
} from "./two-builds-ended";
import { readDist } from "./two-builds-pair";

const origin = "http://dispatch.test";
const ended = { code: "API_V1_ENDED", error: "GET /api/v1/broadcasts has ended" };

function openPage(releasePage = true) {
  const events = new EventEmitter();
  const frame = {};
  const page = Object.assign(events, { mainFrame: () => frame }) as unknown as Page;
  const watched = watchReads(page, { origin, releasePage });
  const ask = (path: string) => {
    const request = {
      failure: () => ({ errorText: "" }),
      method: () => "GET",
      url: () => `${origin}${path}`,
    };
    events.emit("request", request);
    return {
      answer: async (status: number, body: unknown) => {
        const response = { json: async () => body, request: () => request, status: () => status };
        await Promise.all(events.listeners("response").map((heard) => heard(response)));
      },
      fail: (errorText: string) =>
        events.emit("requestfailed", Object.assign(request, { failure: () => ({ errorText }) })),
    };
  };
  const leave = () => {
    watched.leave();
    events.emit("framenavigated", frame);
  };
  return { ask, leave, visit: watched.visit };
}

describe("watchReads", () => {
  test.each([
    ["API_V1_ENDED", "/api/v1/broadcasts"],
    ["API_ROUTE_ENDED", "/api/v2/broadcasts"],
  ])("a 410 %s of %s ends the route in the release's page", async (code, path) => {
    const page = openPage();
    await page.ask(path).answer(410, { code, error: `GET ${path} has ended` });
    expect(page.visit().ended).toEqual([
      { route: `GET ${path}`, said: `GET ${path} has ended` },
    ]);
    expect(page.visit().refused).toEqual([]);
  });

  test.each([
    ["this tree's page", false, "/api/v1/broadcasts", 410, ended, "410 API_V1_ENDED"],
    ["another status", true, "/api/v1/broadcasts", 404, ended, "404 API_V1_ENDED"],
    ["another code", true, "/api/v1/broadcasts", 410, { code: "GONE" }, "410 GONE"],
    ["no JSON body", true, "/api/v1/broadcasts", 410, null, "410 with no code"],
    ["an /api/v2 address", true, "/api/v2/broadcasts", 410, ended, "410 API_V1_ENDED"],
    [
      "an /api/v1 address",
      true,
      "/api/v1/broadcasts",
      410,
      { code: "API_ROUTE_ENDED" },
      "410 API_ROUTE_ENDED",
    ],
  ])("%s is refused, not ended", async (_, releasePage, path, status, body, said) => {
    const page = openPage(releasePage);
    await page.ask(path).answer(status, body);
    expect(page.visit().ended).toEqual([]);
    expect(page.visit().refused).toEqual([`GET ${path} answered ${said}`]);
  });

  test("a read that breaks is refused, and one that the page stops is not", () => {
    const page = openPage();
    page.ask("/api/v2/issues").fail("net::ERR_CONNECTION_RESET");
    page.ask("/api/v2/people").fail("net::ERR_ABORTED");
    expect(page.visit().refused).toEqual(["GET /api/v2/issues failed: net::ERR_CONNECTION_RESET"]);
    expect(page.visit().unanswered.size).toBe(0);
  });

  test("an answer counts for the visit that asked, also after the next visit began", async () => {
    const page = openPage();
    const read = page.ask("/api/v1/broadcasts");
    page.ask("/assets/BroadcastsPage-1.js");
    const first = page.visit();
    page.leave();
    await read.answer(410, ended);
    expect(first.ended).toHaveLength(1);
    expect([...first.assets]).toEqual(["/assets/BroadcastsPage-1.js"]);
    expect(page.visit().ended).toEqual([]);
    expect(page.visit().assets.size).toBe(0);
  });
});

test("a step runs and may fail only while no route has ended", async () => {
  const fail = () => Promise.reject(new Error("no content"));
  const reads: { route: string; said: string }[] = [];
  await expect(unlessEnded({ ended: reads }, fail)).rejects.toThrow("no content");
  await unlessEnded({ ended: reads }, () => {
    reads.push({ route: "GET /api/v1/broadcasts", said: ended.error });
    return fail();
  });
  let ran = false;
  await unlessEnded({ ended: reads }, async () => {
    ran = true;
  });
  expect(ran).toBe(false);
});

test("only the ended route's own words excuse an uncaught error", () => {
  const reads = { ended: [{ route: "GET /api/v1/broadcasts", said: ended.error }] };
  expect(uncaughtBeside(reads, [new Error(ended.error), new TypeError("x is undefined")])).toEqual([
    "uncaught TypeError: x is undefined",
  ]);
});

test("an excused visit is printed with each of its ended routes once", () => {
  const route = "GET /api/v1/broadcasts";
  const visit = excusedVisit("/agents/broadcasts", {
    ended: [
      { route, said: "" },
      { route, said: "" },
    ],
  });
  expect(excusedLines("page of B", [visit])).toBe(
    "page of B: 1 visits excused for a route that answered 410 API_V1_ENDED or API_ROUTE_ENDED\n" +
      "  /agents/broadcasts: GET /api/v1/broadcasts"
  );
});

describe("filesReachedBy", () => {
  const dir = mkdtempSync(join(tmpdir(), "two-builds-ended-"));
  afterAll(() => rmSync(dir, { force: true, recursive: true }));

  test("follows a visit's own files, and neither the entry nor another page", () => {
    mkdirSync(join(dir, "assets"));
    writeFileSync(
      join(dir, "index.html"),
      '<script type="module" crossorigin src="/assets/index-1.js"></script>'
    );
    for (const [name, text] of Object.entries({
      "BroadcastsPage-1.js": 'import{a}from"./index-1.js";import{b}from"./body-1.js";',
      "DeliveryPage-1.js": 'import{a}from"./index-1.js";',
      "body-1.css": "",
      "body-1.js": 'const d=["assets/body-1.css"];new Worker("/assets/diagram.worker-1.js")',
      "diagram.worker-1.js": "",
      "index-1.js": 'import("./BroadcastsPage-1.js");import("./DeliveryPage-1.js")',
    })) {
      writeFileSync(join(dir, "assets", name), text);
    }
    const reached = filesReachedBy(readDist(dir), [
      "/assets/index-1.js",
      "/assets/BroadcastsPage-1.js",
    ]);
    expect([...reached].sort()).toEqual([
      "/assets/BroadcastsPage-1.js",
      "/assets/body-1.css",
      "/assets/body-1.js",
      "/assets/diagram.worker-1.js",
    ]);
  });
});
