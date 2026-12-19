import { expect, test } from "bun:test";

import { createRowMatcher } from "../stub/answers/match";

// The margin still reads the flat list, while the Conversation asks for an activity page.
// The page must not be answered by the wildcard flat-list entry before its exact entry.
test("the Conversation comments page is not shadowed by the flat comments answer", () => {
  const matcher = createRowMatcher({
    file: "nav.stub.e2e.ts",
    title:
      "issue tabs are URL-driven and keyboard-navigable, and titles follow direct issue routes @pr",
  });
  const path = "http://stub.invalid/api/v1/issues/CORE-1/comments";
  const flat = matcher.match({ method: "GET", url: path });
  expect(flat.kind).toBe("answer");
  if (flat.kind !== "answer") throw new Error("the margin's comments read has no answer");
  expect(flat.answer.format).toBe("json");
  if (flat.answer.format !== "json") throw new Error("the margin's comments are not JSON");
  expect(flat.answer.body).toEqual([]);

  const page = matcher.match({ method: "GET", url: `${path}?limit=100&order=activity` });
  expect(page.kind).toBe("answer");
  if (page.kind !== "answer") throw new Error("the Conversation's comments read has no answer");
  expect(page.answer.format).toBe("json");
  if (page.answer.format !== "json") throw new Error("the Conversation's comments are not JSON");
  expect(page.answer.body).toEqual({ threads: [], before: null, remaining: 0 });
});
