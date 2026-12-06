import { afterEach, beforeEach, expect, test } from "bun:test";

import { type FakeLiveSockets, installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { takeLiveBoot } from "../../api/live-boot";
import type { DeliveryLiveView } from "../../api/types";
import {
  bootFirstPaint,
  evalsTabProject,
  firstPaintLiveViews,
  firstPaintViews,
} from "./firstPaintViews";
import { LAYOUT_KINDS, LEGION_CARD_SLUGS } from "./layoutViews";

// The page's head subscribes the Evals tab's first views as the document is parsed, on the tab's
// address alone (dispatch://INFRA-2918). EvalsTabRoute.test.tsx holds the views it subscribes
// to the ones the tab's route opens; these rows hold which addresses it reads as the tab's.

let sockets: FakeLiveSockets;
beforeEach(() => {
  sockets = installFakeLiveSockets();
});
afterEach(() => {
  takeLiveBoot()?.socket.close();
  sockets.restore();
});

test.each([
  ["/projects/ACME/evals", "ACME"],
  ["/projects/ACME/evals/", "ACME"],
  ["/projects/ACME/evals//", "ACME"],
  ["/Projects/ACME/EVALS", "ACME"],
  ["/projects/acme%20lab/evals", "acme lab"],
  ["/projects/A%2FB/evals", "A/B"],
] as const)("%s is the Evals tab of %s, as the router reads it", (pathname, project) => {
  expect(evalsTabProject(pathname)).toBe(project);
});

test.each([
  "/",
  "/evals",
  "/projects/ACME",
  "/projects/ACME/issues",
  "/projects/ACME/evals/more",
  "/projects//evals",
  "/projects/%E0%A4%A/evals",
])("%s is no Evals tab's address", (pathname) => {
  expect(evalsTabProject(pathname)).toBeNull();
});

test("on the Evals tab the head opens the page's live socket and subscribes the tab's first views as it opens", () => {
  const now = Date.parse("2026-11-28T12:00:00Z");
  bootFirstPaint({ pathname: "/projects/ACME/evals", search: "?window=84d" }, now);
  expect(sockets.sockets).toHaveLength(1);
  const socket = sockets.latest();
  socket.open();
  expect(socket.subscribes().map((frame) => frame.view)).toEqual(
    firstPaintLiveViews(firstPaintViews("ACME", new URLSearchParams("?window=84d"), now))
  );
});

test("the first views hold one layout view of each layout kind, right after the evals views, each following the evals view of its kind", () => {
  const now = Date.parse("2026-11-28T12:00:00Z");
  const views = firstPaintLiveViews(
    firstPaintViews("ACME", new URLSearchParams("?window=84d"), now)
  );
  expect(views.map((view) => view.kind)).toEqual([
    "evals",
    "evals",
    "evals",
    "evals",
    "evals-layout",
    "evals-layout",
    "items",
    "items",
    "legion-read",
  ]);
  const queryOf = (view: DeliveryLiveView) => ("query" in view ? view.query : "");
  const scopeOf = (view: DeliveryLiveView | undefined) =>
    view !== undefined && "project" in view && "window" in view
      ? { project: view.project, window: view.window }
      : undefined;
  const layouts = views.filter((view) => view.kind === "evals-layout");
  expect(layouts.map((view) => new URLSearchParams(queryOf(view)).get("kind"))).toEqual([
    ...LAYOUT_KINDS,
  ]);
  for (const layout of layouts) {
    const query = new URLSearchParams(queryOf(layout));
    const kind = query.get("kind");
    // The slugs of the cards the Legion layout view draws, and none of any other.
    expect(query.getAll("card")).toEqual(kind === "legion" ? [...LEGION_CARD_SLUGS] : []);
    query.delete("card");
    const evals = views.find(
      (view) => view.kind === "evals" && new URLSearchParams(queryOf(view)).get("kind") === kind
    );
    expect(evals).toBeDefined();
    expect(query.toString()).toBe(evals === undefined ? "" : queryOf(evals));
    // The same project and window.
    expect(scopeOf(layout)).toBeDefined();
    expect(scopeOf(layout)).toEqual(scopeOf(evals));
  }
});

test("on every other address the head opens nothing", () => {
  for (const pathname of ["/", "/projects/ACME/issues", "/evals", "/projects/%E0%A4%A/evals"]) {
    bootFirstPaint({ pathname, search: "?window=84d" }, Date.now());
  }
  expect(sockets.sockets).toHaveLength(0);
  expect(takeLiveBoot()).toBeNull();
});
