import { expect, test } from "bun:test";

import { parseInboxSearch } from "./inbox-route";
import { narrowingOf, withRemembered } from "./remembered-view";

const kept = { filters: { urgency: ["high"] }, group: "project" as const };

test("remembering a view keeps narrowing choices and drops navigation and default fields", () => {
  expect(
    narrowingOf(
      parseInboxSearch("?urgency=high&assignee=everyone&sort=urgency&group=project&q=x&item=a")
    )
  ).toEqual({
    assignees: [],
    filters: { urgency: ["high"] },
    group: "project",
    sort: "urgency",
  });
  expect(narrowingOf({ filters: {}, group: "priority", sort: "newest" })).toEqual({});
});

test("a plain Inbox address takes the saved view", () => {
  expect(withRemembered({}, kept, "")).toEqual(kept);
});

test("an explicit Inbox address wins even when it names a default value", () => {
  for (const search of [
    "?sort=newest",
    "?group=priority",
    "?urgency=low",
    "?assignee=everyone",
    "?agent=s1",
    "?section=needs-you",
    "?item=a",
    "?q=word",
    "?show=done",
    "?show=done&answered_by=you",
    "?label=ops",
  ]) {
    const route = parseInboxSearch(search);
    expect(withRemembered(route, kept, search), search).toBe(route);
  }
});

test("an empty saved view leaves the original route intact", () => {
  const route = {};
  expect(withRemembered(route, {})).toBe(route);
});

test("a saved view keeps its labels, and one saved before Labels keeps every field it had", () => {
  expect(narrowingOf(parseInboxSearch("v=1&priority=P1&label=Frontend&label=ops"))).toEqual({
    filters: { label: ["Frontend", "ops"], priority: ["P1"] },
  });
  const before = narrowingOf(parseInboxSearch("urgency=high&group=project"));
  expect(before).toEqual(kept);
  expect(withRemembered({}, before, "")).toEqual(kept);
});
