import { expect, test } from "bun:test";
import { addressedItem, presetPath } from "./issue-address";

test("each tab carries its own address", () => {
  for (const preset of [
    "dashboard",
    "conversation",
    "spec",
    "verification",
    "plan",
    "decisions",
    "threads",
  ] as const) {
    expect(presetPath("CORE-1", preset)).toBe(`/issues/CORE-1/${preset}`);
  }
});

test("an item's own address names that item, a message's names the comment it was carried into, and a tab's or a block's names none", () => {
  for (const [kind, named] of [
    ["ask", "ask"],
    ["comment", "comment"],
    ["message", "comment"],
  ] as const) {
    expect(addressedItem({ id: "item-7", key: "CORE-1", kind }, "", "spec"), kind).toEqual({
      id: "item-7",
      inDocument: false,
      kind: named,
    });
  }
  for (const route of [
    { key: "CORE-1", kind: "issue" },
    { key: "CORE-1", kind: "conversation" },
    { key: "CORE-1", kind: "children" },
    { key: "CORE-1", kind: "threads", record: "record-1" },
    { block: { id: "t1" }, key: "CORE-1", kind: "spec" },
  ] as const) {
    expect(addressedItem(route, "", "spec"), route.kind).toBeUndefined();
  }
});

test("an address naming an ask or a comment lands on its record, unless it pins a version or a mark of a document", () => {
  const own = { key: "CORE-1", kind: "issue" } as const;
  const spec = { key: "CORE-1", kind: "spec" } as const;
  const notes = { key: "CORE-1", kind: "artifact", slug: "notes-md" } as const;
  for (const [route, search, kind] of [
    [own, "?ask=item-7", "ask"],
    [own, "?v=1&comment=item-7", "comment"],
    [spec, "?comment=item-7", "comment"],
    [spec, "?ask=item-7", "ask"],
    [notes, "?comment=item-7", "comment"],
  ] as const) {
    expect(addressedItem(route, search, "spec"), `${route.kind} ${search}`).toEqual({
      id: "item-7",
      inDocument: false,
      kind,
    });
  }
  for (const [route, search, kind] of [
    [spec, "?v=1&comment=item-7", "comment"],
    [spec, "?mark=item-7", "mark"],
    [notes, "?v=2&ask=item-7", "ask"],
    [notes, "?mark=item-7", "mark"],
    [{ ...notes, version: 3 }, "?ask=item-7", "ask"],
  ] as const) {
    expect(addressedItem(route, search, "spec"), `${route.kind} ${search}`).toEqual({
      id: "item-7",
      inDocument: true,
      kind,
    });
  }
  expect(addressedItem(spec, "?mark=item-7", undefined)).toBeUndefined();
  expect(addressedItem(own, "?mark=item-7", "spec")).toBeUndefined();
});
