import { expect, test } from "bun:test";
import { pageHref, readAddress, replaceParameters, surfaceParameters } from "./address";

const fields = [{ name: "since", resetOnScopeChange: true }, { name: "marker" }] as const;

test("accepts only a page's known parameters without widening the shared scope", () => {
  const search =
    "root=DEMO-1&related=DEMO-2&hours=168&since=2026-01-01T00%3A00%3A00Z&marker=a&marker=b";
  const address = readAddress("/overview", search, fields, Date.parse("2026-01-08T00:00:00Z"));
  expect(address.selection).toEqual({
    scope: { kind: "roots", roots: ["DEMO-1", "DEMO-2"] },
    window: { from: "2026-01-01T00:00:00.000Z", to: "2026-01-08T00:00:00.000Z" },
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
    ["root", "DEMO-1"],
    ["related", "DEMO-2"],
    ["hours", "168"],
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
