import { expect, test } from "bun:test";
import { decodeForm, encodeForm, type Forms, formMaxBytes } from "./envoy-native-forms";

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
