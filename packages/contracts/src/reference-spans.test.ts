import { expect, test } from "bun:test";
import { referenceSpans, trimReference } from "./reference-spans";

test("a destination fact cuts a reference before the text after its link", () => {
  const text = "[@Bob](dispatch://agent/abc)hello";
  const start = text.indexOf("dispatch://");
  const end = text.indexOf(")");
  expect(referenceSpans(text, "dispatch://", [{ start, end }])).toEqual([
    { start, end: text.length, value: "dispatch://agent/abc" },
  ]);
});

test("plain text names no Markdown destination of its own", () => {
  const text = "[w](dispatch://agent/abc)hello";
  expect(referenceSpans(text, "dispatch://")[0]?.value).toBe("dispatch://agent/abc)hello");
});

test("a reference-shaped span inside a URL is no separate reference", () => {
  expect(referenceSpans("https://example.test/dispatch://CORE-1", "dispatch://")).toEqual([]);
  expect(referenceSpans("http://[::1]:8080/x")[0]?.value).toBe("http://[::1]:8080/x");
});

test("the plain-text reference rule trims punctuation and only unopened parentheses", () => {
  expect(trimReference("dispatch://CORE-1)*_~!.,")).toBe("dispatch://CORE-1");
  expect(trimReference("https://example.test/a(b)!")).toBe("https://example.test/a(b)");
});
