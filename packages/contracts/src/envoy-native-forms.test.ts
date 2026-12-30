import { expect, test } from "bun:test";
import {
  decodeForm,
  encodeForm,
  type FormField,
  type Forms,
  formMaxBytes,
  standingsOf,
} from "./envoy-native-forms";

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
    [[{ ...flag, unless: "later" }, count], "does not stand before it"],
    [[flag, { ...count, when: "flag" }], "stands by flag, which is no uint"],
    [[{ name: "id", go: "ID", kind: "store", zero: "x", doc: "d" }], "no lower bound"],
    [
      [{ name: "id", go: "ID", kind: "store", uint64: "x", doc: "d" }],
      "takes any uint64 on a kind that holds no uint64",
    ],
    [
      [
        { name: "id", go: "ID", kind: "store", optional: true, doc: "d" },
        { ...count, zero: "x", zeroUnless: "id" },
      ],
      "is 0 by id, which does not always stand",
    ],
    [
      [count, { name: "id", go: "ID", kind: "store", absentWith: ["count", "none"], doc: "d" }],
      "is absent with count none, which is no word of a word field",
    ],
    [[{ ...count, readOptional: "x" }], "is no nested form that every value holds"],
  ] as const satisfies readonly (readonly [readonly FormField[], string])[]) {
    expect(() => standingsOf({ Form: fields }, "Form"), JSON.stringify(fields)).toThrow(why);
  }
});
