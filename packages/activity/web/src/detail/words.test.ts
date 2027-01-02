import { expect, test } from "bun:test";
import { ago, eventGroup, eventWords, hhmm, stateName } from "./words";

test("a span reads in the largest unit that fits", () => {
  expect(ago(20_000)).toBe("1 min");
  expect(ago(12 * 60_000)).toBe("12 min");
  expect(ago(2 * 3_600_000)).toBe("2 h");
  expect(ago(30 * 3_600_000)).toBe("30 h");
  expect(ago(3 * 24 * 3_600_000)).toBe("3 d");
});

test("an event reads as what happened, in plain words", () => {
  expect(eventWords({ kind: "issue.updated", label: "in_progress" })).toEqual({
    what: "Moved to In progress",
    text: null,
  });
  expect(eventWords({ kind: "pull.merged", label: "#12543 merged" })).toEqual({
    what: "Merged #12543",
    text: null,
  });
  expect(eventWords({ kind: "artifact.created", label: "artifact.created" })).toEqual({
    what: "Wrote a document",
    text: null,
  });
  expect(
    eventWords({
      kind: "comment.created",
      label: "**Check-in** since the [last one](dispatch://X-1)\n\nmore",
    })
  ).toEqual({ what: "Comment", text: "Check-in since the last one" });
});

test("each event kind falls in one filter", () => {
  expect(eventGroup("comment.created")).toBe("comment");
  expect(eventGroup("issue.updated")).toBe("status");
  expect(eventGroup("ask.opened")).toBe("question");
  expect(eventGroup("pull.opened")).toBe("pull");
  expect(eventGroup("compaction")).toBe("other");
});

test("times read as HH:MM in UTC, and states by their short names", () => {
  expect(hhmm("2026-12-30T05:07:59.000Z")).toBe("05:07");
  expect(stateName("tool_work")).toBe("Tools");
  expect(stateName("new_state")).toBe("New state");
});
