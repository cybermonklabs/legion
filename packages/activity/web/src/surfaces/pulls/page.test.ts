import { expect, test } from "bun:test";
import { readAddress, replaceParameters } from "../../address";
import { defaultPage, pageFields, readPage, writePage } from "./page";

const deep =
  "pull=cybermonklabs%2Flegion%2311101&observedAt=2026-12-23T16%3A10%3A17.000Z&state=draft&sort=checks&order=asc&q=receipt";

test("reads every page field from the address", () => {
  expect(readPage(new URLSearchParams(deep))).toEqual({
    pull: { repo: "cybermonklabs/legion", number: 11101 },
    observedAt: "2026-12-23T16:10:17.000Z",
    q: "receipt",
    state: "draft",
    sort: "checks",
    order: "asc",
  });
});

test("writes the fields back in a form that reads the same", () => {
  const page = readPage(new URLSearchParams(deep));
  expect(readPage(writePage(page))).toEqual(page);
  expect(writePage(defaultPage).toString()).toBe("");
});

test("falls back to the default for a value the server would refuse", () => {
  const page = readPage(
    new URLSearchParams("pull=legion%230&observedAt=yesterday&state=gone&sort=title&order=up")
  );
  expect(page).toEqual(defaultPage);
});

test("the shell accepts the fields beside the selection and drops pull on a scope change", () => {
  const search = `root=TEST-1&related=TEST-2&hours=24&${deep}`;
  expect(readAddress("/pulls", search, pageFields).selection).not.toBeNull();
  const reset = pageFields.filter((field) => "resetOnScopeChange" in field).map(({ name }) => name);
  const scoped = replaceParameters(
    search,
    ["root", "related"],
    new URLSearchParams("root=TEST-9"),
    reset
  );
  expect(readPage(scoped)).toEqual({ ...readPage(new URLSearchParams(deep)), pull: undefined });
});
