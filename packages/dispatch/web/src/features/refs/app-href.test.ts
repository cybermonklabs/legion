import { expect, test } from "bun:test";

import { appHref, buildReferencePath, referenceHref } from "./routes";

test.each([
  ["a path of this dashboard", "/issues/CORE-1", "/issues/CORE-1"],
  ["a path with a query", "/agents?role=reviewer", "/agents?role=reviewer"],
  ["a path with a fragment", "/issues/CORE-1/spec#b-1", "/issues/CORE-1/spec#b-1"],
  ["a protocol-relative URL", "//evil.example/x", undefined],
  ["a slash and a backslash", "/\\evil.example/x", undefined],
  ["two backslashes", "\\\\evil.example/x", undefined],
  ["a script scheme", "javascript:alert(1)", undefined],
  ["a script scheme in capitals", "JavaScript:alert(1)", undefined],
  ["a data URL", "data:text/html,<img src=x onerror=alert(1)>", undefined],
  ["another origin", "https://evil.example/x", undefined],
  ["an absolute URL of a dashboard", "https://dispatch.test/issues/CORE-1", undefined],
  ["a relative path", "issues/CORE-1", undefined],
  ["nothing", "", undefined],
  ["a reference rather than a path", "dispatch://CORE-1", undefined],
  ["typed markup", '<img src=x onerror="alert(1)">', undefined],
  ["a dot segment hiding two slashes", "/.//evil.example/x", undefined],
  ["a parent segment hiding two slashes", "/a/..//evil.example", undefined],
  ["an encoded dot segment hiding two slashes", "/%2e//evil.example", undefined],
])("%s: %p becomes %p", (_name, path, href) => {
  expect(appHref(path)).toBe(href);
});

test("an encoded segment is written back as it came", () => {
  expect(appHref("/issues/CORE-1/comment/c%3B1")).toBe("/issues/CORE-1/comment/c%3B1");
});

test("a person's reference is no link", () => {
  const person = { kind: "person" as const, login: "alice@example.com" };
  expect(referenceHref(person)).toBeUndefined();
  // @ts-expect-error a person opens no page, so the builder refuses the kind.
  buildReferencePath(person);
});

test("a pinned block of a spec opens its version under the slug it is given", () => {
  const spec = { block: { id: "p1", pin: "3" }, key: "CORE-1", kind: "spec" as const };
  expect(referenceHref(spec, "core-1-md")).toBe("/issues/CORE-1/artifacts/core-1-md?v=3#b-p1");
  expect(referenceHref(spec)).toBe("/issues/CORE-1/spec#b-p1");
});

test.each([
  { kind: "agent-session" as const, session: "01a1058e-f14f-7684-87eb-3dc885955551" },
  { kind: "role" as const, role: "reviewer" },
  { id: "dispatch-server", kind: "component" as const, project: "CORE" },
  { key: "CORE-1", kind: "issue" as const },
  { key: "CORE-1", kind: "spec" as const },
])("$kind opens a page of this dashboard", (route) => {
  const path = buildReferencePath(route);
  expect(appHref(path)).toBe(path);
});
