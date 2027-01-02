import { expect, test } from "bun:test";
import { pageHref, readAddress, replaceParameters, surfaceParameters } from "./address";

const fields = [{ name: "since", resetOnScopeChange: true }, { name: "marker" }] as const;

test("accepts only a page's known parameters without widening the shared scope", () => {
  const search =
    "root=DEMO-1&related=DEMO-2&hours=168&since=2026-01-01T00%3A00%3A00Z&marker=a&marker=b";
  const address = readAddress("/overview", search, fields);
  expect(address.selection).toEqual({
    scope: { kind: "roots", roots: ["DEMO-1", "DEMO-2"] },
    window: { hours: 168 },
  });
  expect([...address.queryParameters]).toEqual([
    ["since", "2026-01-01T00:00:00Z"],
    ["marker", "a"],
    ["marker", "b"],
  ]);
  expect(readAddress("/timeline", search).selection).toBeNull();
  expect(readAddress("/overview", `${search}&unlisted=1`, fields).selection).toBeNull();
  expect(readAddress("/overview", "root=DEMO-1&hours=24", [{ name: "root" }]).selection).toBeNull();
  const other = new URL(pageHref("/timeline", address, false), "http://example.test");
  expect([...other.searchParams]).toEqual([
    ["hours", "168"],
    ["root", "DEMO-1"],
    ["related", "DEMO-2"],
  ]);
  expect(pageHref("/overview", readAddress("/overview", `?${search}`, fields), true)).toBe(
    `/overview?${search}`
  );
});

test("replaces only the page fields and refuses to set shared scope through the page updater", () => {
  const search = "root=DEMO-1&hours=168&since=old&marker=a";
  const next = replaceParameters(
    search,
    fields.map(({ name }) => name),
    new URLSearchParams("marker=b&marker=c")
  );
  expect([...next]).toEqual([
    ["root", "DEMO-1"],
    ["hours", "168"],
    ["marker", "b"],
    ["marker", "c"],
  ]);
  expect(() =>
    replaceParameters(
      search,
      fields.map(({ name }) => name),
      new URLSearchParams("scope=all")
    )
  ).toThrow();
});

test("separates checkpoint reset from a window edit", () => {
  const search = "root=DEMO-1&hours=168&since=old&marker=a";
  const scope = replaceParameters(search, ["root"], new URLSearchParams("root=DEMO-2"), ["since"]);
  expect([...surfaceParameters(scope, fields)]).toEqual([["marker", "a"]]);
  const window = replaceParameters(search, ["hours"], new URLSearchParams("hours=24"));
  expect([...surfaceParameters(window, fields)]).toEqual([
    ["since", "old"],
    ["marker", "a"],
  ]);
});

test("the shell reads the detail beside the scope and the window", () => {
  const search = "root=DEMO-1&hours=24&detail=session%3ADEMO-1%3Alead%3Ahost-a%3As-1&since=old";
  const address = readAddress("/overview", search, fields);
  expect(address.detail).toBe("session:DEMO-1:lead:host-a:s-1");
  expect(address.selection).toEqual({
    scope: { kind: "roots", roots: ["DEMO-1"] },
    window: { hours: 24 },
  });
  expect([...address.queryParameters]).toEqual([["since", "old"]]);
  expect(readAddress("/overview", "root=DEMO-1", fields).detail).toBeNull();
  expect(readAddress("/overview", search, [{ name: "detail" }]).selection).toBeNull();
  const other = new URL(pageHref("/timeline", address, false), "http://example.test");
  expect(other.searchParams.has("detail")).toBe(false);
  expect(pageHref("/overview", address, true)).toBe("/overview?root=DEMO-1&hours=24&since=old");
});
