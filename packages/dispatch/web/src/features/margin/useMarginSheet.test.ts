import { beforeAll, expect, test } from "bun:test";

import type { AskResolution } from "@legion/contracts";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { isFoldedAsk } from "./useMarginSheet";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const retracted: AskResolution = {
  actor: { id: "0123456789abcdef", kind: "session" },
  at: "2026-10-25T00:00:00Z",
  kind: "retracted",
  reason: "Duplicate.",
};
const withdrawn: AskResolution = {
  actor: { id: "alice", kind: "user" },
  at: "2026-10-25T00:00:00Z",
  kind: "withdrawn",
  reason: "Withdrawn by the close of CORE-1.",
};

const declined: AskResolution = {
  actor: { id: "alice", kind: "user" },
  at: "2026-10-25T00:00:00Z",
  dispatch_words: "The person chose not to answer this question.",
  kind: "declined",
  reason: "",
};

test("the margin folds a withdrawn ask away like a retracted one, and never an open one", () => {
  expect(isFoldedAsk({ resolution: retracted, state: "resolved" })).toBe(true);
  expect(isFoldedAsk({ resolution: withdrawn, state: "resolved" })).toBe(true);
  expect(isFoldedAsk({ resolution: undefined, state: "open" })).toBe(false);
  expect(
    isFoldedAsk({
      resolution: { ...retracted, kind: "resolved", reason: "Done." },
      state: "resolved",
    })
  ).toBe(false);
});

test("the margin folds a declined ask away with the retracted and the withdrawn", () => {
  expect(isFoldedAsk({ resolution: declined, state: "resolved" })).toBe(true);
});
