import { expect, test } from "bun:test";

import { buildIssuePath, type IssueRoute, issueTabForRoute, parseIssuePath } from "./page-routes";
import { parseDispatchReference, referenceRouteFromHref } from "./routes";

const NODE = "0b6f3c1e-58a4-4d6e-9c41-7f2d8e1a9b30";
const BLOCK = "ACME-1/spec#b-order";

test("/issues/<KEY>/graph is the Graph route, and /graph/<id> the one of that node", () => {
  expect(parseIssuePath("/issues/ACME-1/graph")).toEqual({ key: "ACME-1", kind: "graph" });
  expect(parseIssuePath(`/issues/ACME-1/graph/${NODE}`)).toEqual({
    key: "ACME-1",
    kind: "graph",
    node: NODE,
  });
  for (const path of ["/issues/ACME-1/graph/", `/issues/ACME-1/graph/${NODE}/more`]) {
    expect(parseIssuePath(path), `${path} names a route`).toBeUndefined();
  }
});

test("a node's address is one segment, whatever its id holds, and reads back as the same node", () => {
  for (const node of [undefined, NODE, BLOCK, "ACME-2"]) {
    const route: IssueRoute = {
      key: "ACME-1",
      kind: "graph",
      ...(node === undefined ? {} : { node }),
    };
    expect(parseIssuePath(buildIssuePath(route))).toEqual(route);
  }
  expect(buildIssuePath({ key: "ACME-1", kind: "graph", node: BLOCK })).toBe(
    "/issues/ACME-1/graph/ACME-1%2Fspec%23b-order"
  );
});

test("Graph is a tab of its own, and its addresses read in text as no reference", () => {
  expect(issueTabForRoute({ key: "ACME-1", kind: "graph", node: NODE }, undefined)).toBe("graph");
  expect(parseDispatchReference("dispatch://ACME-1/graph")).toBeUndefined();
  expect(
    referenceRouteFromHref("https://dispatch.test/issues/ACME-1/graph", ["https://dispatch.test"])
  ).toBeUndefined();
});
