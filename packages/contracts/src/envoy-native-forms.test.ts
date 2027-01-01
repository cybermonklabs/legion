import { expect, test } from "bun:test";
import {
  decodeForm,
  encodeForm,
  type FormField,
  type Forms,
  formMaxBytes,
  standingsOf,
} from "./envoy-native-forms";
import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { SESSION_WORD_MAX_BYTES } from "./envoy-native-session-call";

const unknown = {
  Outer: [{ name: "inner", go: "Inner", kind: "Missing", doc: "A form that the table lacks." }],
} as const satisfies Forms;

test("a field of a kind that is neither a field kind nor a form of its table is an error", () => {
  expect(() => formMaxBytes(unknown, "Outer")).toThrow("Missing is no form of its table");
  expect(() => decodeForm(unknown, "Outer", '{"inner":{}}', 100)).toThrow(
    "Missing is no form of its table"
  );
  expect(() => encodeForm(unknown, "Outer", { inner: {} }, 100)).toThrow(
    "Missing is no form of its table"
  );
});

const count = { name: "count", go: "Count", kind: "uint", doc: "d" } as const;
const word = {
  name: "word",
  go: "Word",
  kind: "word",
  words: ["first", "second"],
  doc: "d",
} as const;
const flag = { name: "flag", go: "Flag", kind: "true", optional: true, doc: "d" } as const;

test("a table that presence and zero values would read apart is refused", () => {
  for (const [fields, why] of [
    [
      [{ name: "since", go: "Since", kind: "ms", zero: "x", optional: true, doc: "d" }],
      "takes its zero value",
    ],
    [[{ ...count, zero: "x", optional: true }], "takes its zero value"],
    [[count, { ...flag, unless: "count" }], "whose presence its zero value does not show"],
    [
      [
        { ...count, optional: true },
        { name: "keys", go: "Keys", kind: "mentions", max: 10, when: "count", doc: "d" },
        { name: "id", go: "ID", kind: "store", optionalWith: "keys", doc: "d" },
      ],
      "whose presence its zero value does not show",
    ],
    [[count, { ...flag, beside: "count" }], "whose presence its zero value does not show"],
    [[{ ...flag, unless: "later" }, count], "does not stand before it"],
    [[flag, { ...count, when: "flag" }], "stands by flag, which is no uint"],
    [[flag, { ...count, notAbove: "flag" }], "is bounded by flag"],
    [
      [
        { ...count, optional: true },
        { ...count, name: "other", notAbove: "count" },
      ],
      "is bounded by count",
    ],
    [[{ name: "id", go: "ID", kind: "store", zero: "x", doc: "d" }], "no lower bound"],
    [
      [
        { name: "id", go: "ID", kind: "store", optional: true, doc: "d" },
        { ...count, zero: "x", zeroUnless: "id" },
      ],
      "is 0 by id, which does not always stand",
    ],
    [
      [count, { name: "id", go: "ID", kind: "store", absentWith: ["count", "none"], doc: "d" }],
      "stands by count none, which is no word of a word field",
    ],
    [
      [word, { ...count, onlyWith: ["word", "third"] }],
      "stands by word third, which is no word of a word field",
    ],
    [
      [word, { ...count, absentWith: ["word", "first", "third"] }],
      "stands by word first, third, which is no word of a word field",
    ],
    [[{ ...count, readOptional: "x" }], "is no nested form that every value holds"],
  ] as const satisfies readonly (readonly [readonly FormField[], string])[]) {
    expect(() => standingsOf({ Form: fields }, "Form"), JSON.stringify(fields)).toThrow(why);
  }
});

test("a field that stands only beside one word is required there and refused beside another", () => {
  const forms = {
    Form: [
      { ...word, openWords: "x" },
      { ...count, onlyWith: ["word", "second"] },
      { ...count, name: "other", optional: true, absentWith: ["word", "first", "second"] },
    ],
  } as const satisfies Forms;
  const largest = formMaxBytes(forms, "Form");
  const reads = (text: string) => decodeForm(forms, "Form", text, largest);
  expect(reads('{"word":"second","count":"1"}')).toEqual({ word: "second", count: 1n });
  expect(reads('{"word":"first"}')).toEqual({ word: "first" });
  expect(reads('{"word":"newer","other":"1"}')).toEqual({ word: "newer", other: 1n });
  for (const text of [
    '{"word":"second"}',
    '{"word":"first","count":"1"}',
    '{"word":"newer","count":"1"}',
    '{"word":"first","other":"1"}',
    '{"word":"second","count":"1","other":"1"}',
  ])
    expect(() => reads(text), text).toThrow();
  expect(largest).toBe(
    `{"word":"${"w".repeat(SESSION_WORD_MAX_BYTES)}","other":"${JSON_SEQUENCE_MAX}"}`.length
  );
  const closed = {
    Form: [word, { ...count, onlyWith: ["word", "first"] }],
  } as const satisfies Forms;
  expect(formMaxBytes(closed, "Form")).toBe(
    `{"word":"first","count":"${JSON_SEQUENCE_MAX}"}`.length
  );
});
