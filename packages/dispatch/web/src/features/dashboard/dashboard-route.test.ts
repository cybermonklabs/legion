import { expect, test } from "bun:test";

import {
  buildIssuePath,
  issueTabForRoute,
  openedOnNewPage,
  parseIssuePath,
} from "../refs/page-routes";
import {
  buildDispatchReference,
  parseDispatchReference,
  referenceRouteFromHref,
} from "../refs/routes";

test("/issues/<KEY>/dashboard is the Dashboard route, and the tab of its own name", () => {
  const route = parseIssuePath("/issues/ACME-1/dashboard");
  expect(route).toEqual({ key: "ACME-1", kind: "dashboard" });
  if (route === undefined) throw new Error("the Dashboard path names no route");
  expect(issueTabForRoute(route, undefined)).toBe("dashboard");
});

test("the Dashboard route builds its own path back", () => {
  expect(buildIssuePath({ key: "ACME-1", kind: "dashboard" })).toBe("/issues/ACME-1/dashboard");
});

test("the bare issue address still opens Spec", () => {
  const route = parseIssuePath("/issues/ACME-1");
  expect(route).toEqual({ key: "ACME-1", kind: "issue" });
  if (route === undefined) throw new Error("the bare address names no route");
  expect(issueTabForRoute(route, undefined)).toBe("spec");
});

test("the new page opens the bare issue address on Dashboard, and an address that names a part where it always opened", () => {
  const opened = (address: string) => {
    const { hash, pathname, search } = new URL(address, "https://dispatch.test");
    const route = parseIssuePath(pathname, search);
    if (route === undefined) throw new Error(`${address} names no route`);
    return openedOnNewPage(route, { hash, search }).kind;
  };
  for (const query of ["", "?issue_page=new", "?conversation=tree&issue_page=new", "?q="]) {
    expect(opened(`/issues/ACME-1${query}`), query).toBe("dashboard");
  }
  for (const part of ["?q=word", "?conversation=tree&row=r-1", "#b-1", "?ask=a-1#b-1"]) {
    expect(opened(`/issues/ACME-1${part}`), part).toBe("issue");
  }
  expect(opened("/issues/ACME-1/spec")).toBe("spec");
  expect(opened("/issues/ACME-1/children")).toBe("conversation");
});

test("the new page opens an item the query names as the item's own address", () => {
  const opened = (address: string) => {
    const { hash, pathname, search } = new URL(address, "https://dispatch.test");
    const route = parseIssuePath(pathname, search);
    if (route === undefined) throw new Error(`${address} names no route`);
    return openedOnNewPage(route, { hash, search });
  };
  expect(opened("/issues/ACME-1?ask=a-1")).toEqual({ id: "a-1", key: "ACME-1", kind: "ask" });
  expect(opened("/issues/ACME-1?comment=c-1")).toEqual({
    id: "c-1",
    key: "ACME-1",
    kind: "comment",
  });
  expect(opened("/issues/ACME-1?ask=a-1&comment=c-1").kind).toBe("issue");
  expect(opened("/issues/ACME-1/spec?ask=a-1").kind).toBe("spec");
});

test("dispatch://<KEY>/dashboard and the tab's page read in text as no reference", () => {
  expect(parseDispatchReference("dispatch://ACME-1/dashboard")).toBeUndefined();
  expect(
    referenceRouteFromHref("https://dispatch.test/issues/ACME-1/dashboard", [
      "https://dispatch.test",
    ])
  ).toBeUndefined();
});

test("the Dashboard route's own reference is the issue", () => {
  expect(buildDispatchReference({ key: "ACME-1", kind: "dashboard" })).toBe("dispatch://ACME-1");
});
