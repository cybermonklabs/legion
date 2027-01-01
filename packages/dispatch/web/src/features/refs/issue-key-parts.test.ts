import { expect, test } from "bun:test";

import { issueKeyParts } from "./issue-key-parts";

test("text splits at each issue key, with each part's place in the text", () => {
  expect(issueKeyParts("Filed under DEMO-12, beside CORE-3.")).toEqual([
    { at: 0, issue: false, text: "Filed under " },
    { at: 12, issue: true, text: "DEMO-12" },
    { at: 19, issue: false, text: ", beside " },
    { at: 28, issue: true, text: "CORE-3" },
    { at: 34, issue: false, text: "." },
  ]);
});

test("a key joined to a word or another key by a hyphen or a letter is no key", () => {
  const text = "X-DEMO-12, DEMO-12-3, DEMO-12a and aDEMO-12";
  expect(issueKeyParts(text)).toEqual([{ at: 0, issue: false, text }]);
});
