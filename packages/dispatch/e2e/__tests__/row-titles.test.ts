/** A row's key in a listing (`rowsOfListing`, e2e/configurations.ts) and in a report
 *  (`rowTimes`, e2e/tools/shard-weights.ts) is its titles below its file. A `describe` with no
 *  title is no part of it, as it is no part of Playwright's own title path (`Suite.titlePath`,
 *  playwright/lib/common/index.js:2617-2622 at 1.64.1), so wrapping rows in one keeps their keys:
 *  e2e/task-form.e2e.ts groups its rows that way. */
import { expect, test } from "bun:test";

import { type Listing, rowsOfListing, titleSeparator } from "../configurations";
import { rowTimes } from "../tools/shard-weights";

/** The suites of one file, `a.e2e.ts`, as both a listing and a report hold them: a row at the
 *  file's top and a titled `describe` with a row, either as they are or inside a `describe` with
 *  no title. */
function file(wrapped: boolean) {
  const spec = (title: string) => ({
    file: "a.e2e.ts",
    tests: [{ projectName: "chromium", results: [{ duration: 1000, status: "passed" }] }],
    title,
  });
  const below = {
    specs: [spec("a row")],
    suites: [{ specs: [spec("a row in a describe")], title: "a describe" }],
  };
  return {
    suites: [{ ...(wrapped ? { suites: [{ ...below, title: "" }] } : below), title: "a.e2e.ts" }],
  };
}

test("a row inside a describe with no title keeps the key it had outside one, in a listing", () => {
  const titles = (listing: Listing) => rowsOfListing(listing).map((row) => row.title);
  expect(titles(file(true))).toEqual(titles(file(false)));
  expect(titles(file(true))).toEqual(["a row", `a describe${titleSeparator}a row in a describe`]);
});

test("a row inside a describe with no title keeps the key it had outside one, in a report", () => {
  const keys = (wrapped: boolean) => [...rowTimes(file(wrapped)).keys()];
  expect(keys(true)).toEqual(keys(false));
  expect(keys(true)).toEqual([
    JSON.stringify(["chromium", "a.e2e.ts", "a row"]),
    JSON.stringify(["chromium", "a.e2e.ts", "a describe", "a row in a describe"]),
  ]);
});
