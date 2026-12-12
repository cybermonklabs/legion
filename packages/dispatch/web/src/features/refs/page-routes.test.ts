import { expect, test } from "bun:test";

import { buildIssuePath, parseIssuePath } from "./page-routes";
import {
  buildDispatchReference,
  isProjectRoute,
  referenceRouteFromHref,
  shortForm,
} from "./routes";

test("Graph round-trips the complete stored node id in its query", () => {
  const route = {
    key: "CORE-1",
    kind: "graph",
    node: "CORE-1/spec#criterion with spaces",
  } as const;
  const path = buildIssuePath(route);
  const url = new URL(path, "https://dispatch.test");
  expect(url.pathname).toBe("/issues/CORE-1/graph");
  expect(url.searchParams.get("node")).toBe(route.node);
  expect(parseIssuePath(url.pathname, url.search)).toEqual(route);
  expect(parseIssuePath(url.pathname)).toEqual({ key: "CORE-1", kind: "graph" });
  expect(parseIssuePath(url.pathname, "?node=%00")).toEqual({ key: "CORE-1", kind: "graph" });
});

test("Documents is an issue route, not a project route, and keeps its own path", () => {
  const route = { key: "CORE-1", kind: "documents" } as const;
  expect(parseIssuePath("/issues/CORE-1/documents")).toEqual(route);
  expect(buildIssuePath(route)).toBe("/issues/CORE-1/documents");
  expect(isProjectRoute(route)).toBe(false);
  expect(isProjectRoute({ kind: "documents", project: "CORE" })).toBe(true);
});

test("web-only Graph and Documents refer to the issue without changing text references", () => {
  for (const kind of ["graph", "documents"] as const) {
    const route = { key: "CORE-1", kind };
    expect(buildDispatchReference(route)).toBe("dispatch://CORE-1");
    expect(shortForm(route)).toBe(`CORE-1 ${kind}`);
    expect(
      referenceRouteFromHref(buildIssuePath(route), ["https://dispatch.test"])
    ).toBeUndefined();
  }
});
