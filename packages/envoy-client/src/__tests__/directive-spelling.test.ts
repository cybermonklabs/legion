import { expect, test } from "bun:test";
import { directiveOpeningLine } from "../markdown";
import { storedUpload } from "../dispatch-commands/stored-spelling";

test("the parser supplies each directive attribute's spelling and the gaps around it", () => {
  const line = '> :::ask{ #a  state="open" answer="R&amp;D a b" }';
  expect(directiveOpeningLine(line)).toEqual({
    head: "> :::ask{",
    name: "ask",
    id: "a",
    attributes: [
      { name: "id", text: "#a" },
      { name: "state", text: 'state="open"' },
      { name: "answer", text: 'answer="R&amp;D a b"' },
    ],
    gaps: [" ", "  ", " ", " "],
  });
});

test("reordering attributes preserves the spelling of each attribute", () => {
  const given = ':::ask{state="open" #a answer="R&amp;D a b"}\nQ\n:::';
  const stored = ':::ask{#a answer="R&amp;D a b" state="open"}\nQ\n:::\n';
  expect(storedUpload(given, stored, "spec")).toEqual({
    sent: stored,
    reordered: [
      "This upload put the attributes of ask block a (line 1) in the order Dispatch stores: id, answer, state.",
    ],
  });
});

test("a changed attribute spelling is no change of order alone", () => {
  const given = ':::ask{#a answer="R&amp;D"}\nQ\n:::';
  const stored = ':::ask{#a answer="R&#38;D"}\nQ\n:::\n';
  const result = storedUpload(given, stored, "spec");
  expect("refusal" in result).toBe(true);
});

test("a duplicate attribute is never accepted as reordering", () => {
  const given = ':::ask{#a state="open" state="open"}\nQ\n:::';
  const stored = ':::ask{#a state="open"}\nQ\n:::\n';
  expect("refusal" in storedUpload(given, stored, "spec")).toBe(true);
});

test("code and trailing whitespace are not attribute-order-only opener spellings", () => {
  expect(directiveOpeningLine('    :::ask{#a state="open"}')).toBeUndefined();
  expect(directiveOpeningLine(':::ask{#a state="open"} ')).toBeUndefined();
});
