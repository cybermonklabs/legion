import { expect, test } from "bun:test";

import { checkFields } from "./check-fields";
import { TREE_WORDS } from "./tree-words";

const ORDER = [
  "negative_control",
  "when",
  "surface",
  "run",
  "ci_check",
  "subject",
  "program",
  "ci_repo",
  "branches",
  "statement",
  "procedure",
  "runner",
  "selector",
  "job",
  "time_limit",
  "base",
  "removes",
];

test("a check's fields stand in their fixed order, whatever order the node holds them in", () => {
  const held = Object.fromEntries(
    [...ORDER].reverse().map((name) => [name, name === "when" ? "after_merge" : `the ${name}`])
  );
  expect(checkFields(held).map((field) => field.name)).toEqual(ORDER);
});

test("a field left empty or holding only spaces is left out, and so is the usual time before the merge", () => {
  expect(
    checkFields({ run: "  ", surface: "", when: "before_merge" }).map((field) => field.name)
  ).toEqual([]);
  expect(checkFields({ when: " before_merge " })).toEqual([]);
});

test("the negative control is labelled Fails when, a time reads in words, and each value is trimmed", () => {
  const fields = checkFields({
    negative_control: "  Draw it at the root: the test fails.  ",
    when: "after_merge",
  });
  expect(fields.map((field) => [field.label, field.value])).toEqual([
    [TREE_WORDS.fields.failsWhen, "Draw it at the root: the test fails."],
    ["When", "after the merge"],
  ]);
});

test("any other field is labelled by the page's word for it, with a capital letter", () => {
  expect(
    checkFields({ ci_repo: "org/repo", time_limit: "5m" }).map((field) => [
      field.label,
      field.value,
    ])
  ).toEqual([
    ["CI repository", "org/repo"],
    ["Time limit", "5m"],
  ]);
});

test("a time that names a member every object has reads as its own words, never as that member", () => {
  for (const when of ["constructor", "__proto__", "toString"]) {
    expect(checkFields({ when }).map((field) => [field.name, field.value])).toEqual([
      ["when", when],
    ]);
  }
});
