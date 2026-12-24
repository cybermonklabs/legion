import { expect, test } from "bun:test";
import { type Scope, selectionFrom, selectionParams } from "./contract";

test.each([
  {
    query: "root=DEMO-1&related=OTHER-2&related=DEMO-1",
    scope: { kind: "roots", roots: ["DEMO-1", "OTHER-2"] },
  },
  { query: "project=DEMO", scope: { kind: "project", project: "DEMO" } },
  { query: "scope=all", scope: { kind: "all" } },
  { query: "", scope: { kind: "all" } },
] satisfies { query: string; scope: Scope }[])(
  "preserves existing scope at %j",
  ({ query, scope }) => {
    const selection = selectionFrom(new URLSearchParams(query));
    expect(selection).toEqual({ scope, window: { hours: 24 } });
    expect(selectionParams(selection).get("hours")).toBe("24");
    expect(selectionFrom(selectionParams(selection))).toEqual(selection);
  }
);
