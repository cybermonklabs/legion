import { describe, expect, test } from "bun:test";

import { DISPATCH_HREF_REFERENCES, hasControlCharacter, itemFromSearch } from "./dispatch-href";

test("identifies control characters", () => {
  expect(hasControlCharacter("\u0000")).toBe(true);
  expect(hasControlCharacter("\u001F")).toBe(true);
  expect(hasControlCharacter("visible")).toBe(false);
});

describe("itemFromSearch", () => {
  test("names the item a document URL carries", () => {
    expect(itemFromSearch("?comment=c1")).toEqual({ id: "c1", kind: "comment" });
    expect(itemFromSearch("?ask=a1")).toEqual({ id: "a1", kind: "ask" });
    expect(itemFromSearch("?ask=a%201")).toEqual({ id: "a 1", kind: "ask" });
  });

  test("names none when the query carries none", () => {
    expect(itemFromSearch("")).toBeUndefined();
    expect(itemFromSearch("?v=3")).toBeUndefined();
  });

  test("refuses a query Dispatch never emits rather than guessing", () => {
    expect(itemFromSearch("?ask=a1&comment=c1")).toBeNull();
    expect(itemFromSearch("?comment=")).toBeNull();
    expect(itemFromSearch("?comment=a/b")).toBeNull();
    expect(itemFromSearch("?comment=%E0%A4%A")).toBeNull();
    expect(itemFromSearch("?comment=%2500")).toBeNull();
  });
});

test("the Go reader's table is the same table", async () => {
  // `packages/envoy/internal/dispatch/text` cannot import TypeScript, so it walks a JSON copy.
  // Regenerate it from here rather than editing it:
  //   bun -e 'import {DISPATCH_HREF_REFERENCES as t} from "@legion/contracts/dispatch-href";
  //           console.log(JSON.stringify(t, null, 2))' > <that file>
  const path = new URL(
    "../../envoy/internal/dispatch/text/testdata/dispatch-href-references.json",
    import.meta.url
  );
  expect(JSON.parse(await Bun.file(path).text())).toEqual([...DISPATCH_HREF_REFERENCES]);
});
