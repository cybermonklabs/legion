import { expect, test } from "bun:test";
import { readAddress } from "../../address";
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

test("the shell accepts the page fields beside the selection", () => {
  const search = `root=TEST-1&related=TEST-2&hours=24&${deep}`;
  const address = readAddress("/pulls", search, pageFields);
  expect(address.selection).not.toBeNull();
  expect(readPage(address.queryParameters)).toEqual(readPage(new URLSearchParams(deep)));
});
