import { expect, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";

import { renderAddress } from "../../__tests__/render-address";
import { buildInboxPath, type InboxRoute, parseInboxSearch, useInboxRoute } from "./inbox-route";

test("inbox agent filters round-trip through the query string and ignore unknown sections", () => {
  expect(buildInboxPath()).toBe("/");
  expect(buildInboxPath({ agent: "s 1" })).toBe("/?agent=s+1");
  expect(buildInboxPath({ section: "needs-you" })).toBe("/?section=needs-you");
  expect(parseInboxSearch("?agent=s+1")).toEqual({ agent: "s 1" });
  expect(parseInboxSearch("?section=needs-you")).toEqual({ section: "needs-you" });
  // An agent narrowing holds no section: no switch stands beside it.
  expect(buildInboxPath({ agent: "s 1", section: "needs-you" })).toBe("/?agent=s+1");
  expect(parseInboxSearch("?agent=s+1&section=needs-you")).toEqual({ agent: "s 1" });
  expect(parseInboxSearch("?agent=&section=later")).toEqual({});
});

test("inbox assignee filters round-trip as repeated query parameters, after the other filters", () => {
  const route = { assignees: ["ana@example.com", "bo@example.com", "unassigned"] };
  const path = buildInboxPath(route);
  expect(path).toBe("/?assignee=ana%40example.com&assignee=bo%40example.com&assignee=unassigned");
  expect(parseInboxSearch(path.slice(1))).toEqual(route);
  expect(buildInboxPath({ agent: "s1", assignees: ["unassigned"] })).toBe(
    "/?agent=s1&assignee=unassigned"
  );
  expect(parseInboxSearch("?agent=s1&assignee=unassigned")).toEqual({
    agent: "s1",
    assignees: ["unassigned"],
  });
  expect(buildInboxPath({ assignees: ["unassigned"], section: "needs-you" })).toBe(
    "/?section=needs-you&assignee=unassigned"
  );
  expect(parseInboxSearch("?section=needs-you&assignee=unassigned")).toEqual({
    assignees: ["unassigned"],
    section: "needs-you",
  });
});

// `everyone` is how the cleared filter survives a reload: an absent `assignee` is the default,
// the reader's own work, so clearing the filter has to be written down.
test("the cleared inbox filter is `assignee=everyone` and an empty one leaves the field absent", () => {
  expect(buildInboxPath({ assignees: [] })).toBe("/?assignee=everyone");
  expect(parseInboxSearch("?assignee=everyone")).toEqual({ assignees: [] });
  expect(parseInboxSearch("?assignee=everyone&assignee=+")).toEqual({ assignees: [] });
  expect(parseInboxSearch("?assignee=everyone&assignee=ana%40example.com")).toEqual({
    assignees: ["ana@example.com"],
  });
  expect(parseInboxSearch("?assignee=")).toEqual({});
  expect(parseInboxSearch("?view=mine&section=needs-you")).toEqual({ section: "needs-you" });
});

test("inbox assignees fold case and spaces, drop duplicates, keep order, and keep unknowns", () => {
  expect(parseInboxSearch("?assignee=+Ana%40Example.com+&assignee=ana%40example.com")).toEqual({
    assignees: ["ana@example.com"],
  });
  expect(
    parseInboxSearch(
      "?assignee=bo%40example.com&assignee=ana%40example.com&assignee=bo%40example.com"
    )
  ).toEqual({ assignees: ["bo@example.com", "ana@example.com"] });
  // Nothing refuses an email the page does not list: the split is client-side, so it just
  // matches no row.
  expect(parseInboxSearch("?assignee=Nobody%40Example.com")).toEqual({
    assignees: ["nobody@example.com"],
  });
});

// The selected ask rides in the address beside the filters, so a filter change keeps the reader's
// selection and a link carries it.
test("the inbox's selected item round-trips beside the filters and is absent when empty", () => {
  expect(buildInboxPath({ item: "ask-1" })).toBe("/?item=ask-1");
  expect(parseInboxSearch("?item=ask-1")).toEqual({ item: "ask-1" });
  expect(buildInboxPath({ assignees: ["ana@example.com"], item: "ask 2" })).toBe(
    "/?item=ask+2&assignee=ana%40example.com"
  );
  expect(parseInboxSearch("?item=ask+2&assignee=ana%40example.com")).toEqual({
    assignees: ["ana@example.com"],
    item: "ask 2",
  });
  expect(buildInboxPath({ agent: "s1", item: "ask-3" })).toBe("/?agent=s1&item=ask-3");
  expect(parseInboxSearch("?agent=s1&item=+ask-3+")).toEqual({ agent: "s1", item: "ask-3" });
  expect(buildInboxPath({ item: "ask-3", section: "needs-you" })).toBe(
    "/?item=ask-3&section=needs-you"
  );
  expect(parseInboxSearch("?item=+ask-3+&section=needs-you")).toEqual({
    item: "ask-3",
    section: "needs-you",
  });
  expect(parseInboxSearch("?item=")).toEqual({});
  expect(parseInboxSearch("?item=+")).toEqual({});
  expect(buildInboxPath({ assignees: [], item: undefined })).toBe("/?assignee=everyone");
});

// A thread row is named in the address the same way the list names it, so `?item=` carries a
// reply and an agent message as well as an ask.
test("the inbox's selected item carries a thread as well as an ask", () => {
  expect(buildInboxPath({ item: "reply:thread-1" })).toBe("/?item=reply%3Athread-1");
  expect(parseInboxSearch("?item=reply%3Athread-1")).toEqual({ item: "reply:thread-1" });
  expect(parseInboxSearch("?item=agent%3Amessage-1")).toEqual({ item: "agent:message-1" });
});

// Every one of these is absent while it holds its default, so the Inbox as it opens is `/`.
test("the inbox's view and filters round-trip and leave their defaults out of the address", () => {
  const route = {
    filters: { priority: ["P0", "none"], type: ["comment", "agent"] },
    group: "waiting-on",
    sort: "urgency",
    show: "done",
  } as const;
  const path = buildInboxPath(route);
  expect(path).toBe(
    "/?show=done&sort=urgency&group=waiting-on&priority=P0%2Cnone&type=comment%2Cagent"
  );
  expect(parseInboxSearch(path.slice(1))).toEqual(route);

  expect(buildInboxPath({ group: "priority", sort: "newest" })).toBe("/");
  expect(parseInboxSearch("?sort=newest&group=priority")).toEqual({});
  expect(buildInboxPath({ filters: { urgency: [] } })).toBe("/");

  expect(buildInboxPath({ filters: { project: ["CORE", "OPS"], urgency: ["blocking"] } })).toBe(
    "/?urgency=blocking&project=CORE%2COPS"
  );
  expect(parseInboxSearch("?urgency=blocking&project=CORE,OPS")).toEqual({
    filters: { project: ["CORE", "OPS"], urgency: ["blocking"] },
  });
});

// A word this build does not know is dropped rather than refused: an older link still opens.
test("the inbox drops filter values, sorts and groupings it does not know", () => {
  expect(parseInboxSearch("?sort=sideways&group=colour&show=everything")).toEqual({});
  expect(parseInboxSearch("?priority=P9&urgency=mild&type=rumour")).toEqual({});
  expect(parseInboxSearch("?priority=P0,,P0,P1")).toEqual({ filters: { priority: ["P0", "P1"] } });
  // A project key is the workspace's own word, so only an empty one is dropped.
  expect(parseInboxSearch("?project=+,CORE")).toEqual({ filters: { project: ["CORE"] } });
});

// The View menu's Dismissed of before is Done now: an older link to it opens Done.
test("an older `?show=dismissed` reads as Done", () => {
  expect(parseInboxSearch("?show=dismissed")).toEqual({ show: "done" });
  expect(parseInboxSearch("?show=dismissed&q=ship")).toEqual({ q: "ship", show: "done" });
  expect(buildInboxPath(parseInboxSearch("?show=dismissed"))).toBe("/?show=done");
});

// Done's own narrowing, Answered by: a comma list of its two words, read and written in Done
// alone, where it narrows; outside Done the address carries none of it.
test("`answered_by` is read and written in Done alone, its two words in the order chosen", () => {
  expect(parseInboxSearch("?show=done&answered_by=agent")).toEqual({
    answeredBy: ["agent"],
    show: "done",
  });
  expect(parseInboxSearch("?show=done&answered_by=you,agent")).toEqual({
    answeredBy: ["you", "agent"],
    show: "done",
  });
  // Repeated, spaced, doubled and unknown words: each known word once, the rest dropped.
  expect(parseInboxSearch("?show=done&answered_by=+agent+,robot&answered_by=agent,you")).toEqual({
    answeredBy: ["agent", "you"],
    show: "done",
  });
  expect(parseInboxSearch("?show=done&answered_by=robot")).toEqual({ show: "done" });
  // Under the older word for Done it narrows as under the new one.
  expect(parseInboxSearch("?show=dismissed&answered_by=you")).toEqual({
    answeredBy: ["you"],
    show: "done",
  });
  // Outside Done it is not read.
  expect(parseInboxSearch("?answered_by=agent")).toEqual({});

  expect(buildInboxPath({ answeredBy: ["agent", "you"], show: "done" })).toBe(
    "/?show=done&answered_by=agent%2Cyou"
  );
  expect(buildInboxPath({ answeredBy: [], show: "done" })).toBe("/?show=done");
  // Outside Done it is not written.
  expect(buildInboxPath({ answeredBy: ["agent"] })).toBe("/");
  const route: InboxRoute = { answeredBy: ["you"], q: "ship", show: "done" };
  expect(parseInboxSearch(buildInboxPath(route).slice(1))).toEqual(route);
});

// A saved Reply or Message type addresses the comment threads, which every message is one of; it
// never narrows to the ask's thread types.
test("an address carrying the old Reply or Message type opens the list narrowed to Comment", () => {
  expect(parseInboxSearch("?type=reply")).toEqual({ filters: { type: ["comment"] } });
  expect(parseInboxSearch("?type=reply,agent")).toEqual({
    filters: { type: ["comment", "agent"] },
  });
  expect(parseInboxSearch("?type=message&type=reply")).toEqual({
    filters: { type: ["comment"] },
  });
  expect(buildInboxPath(parseInboxSearch("?type=reply"))).toBe("/?type=comment");
});

// The Inbox's search text rides in the address like its other filters: `usePaneSelection`
// rebuilds the whole query string on every selection change, so anything not in the route is
// lost on the next `j`.
test("the inbox's search text round-trips in the address and is absent when empty", () => {
  expect(buildInboxPath({ q: "two words" })).toBe("/?q=two+words");
  expect(parseInboxSearch("?q=two+words")).toEqual({ q: "two words" });
  expect(parseInboxSearch("?q=")).toEqual({});
  // Nothing trims it: a reader mid-word has a trailing space, and it is part of what they typed.
  expect(parseInboxSearch("?q=two+")).toEqual({ q: "two " });
  const route = {
    agent: "s1",
    assignees: ["ana@example.com"],
    item: "ask-3",
    q: "two words",
  };
  expect(parseInboxSearch(buildInboxPath(route).slice(1))).toEqual(route);
});

test("the inbox's route is read from the address and written back, replacing the entry", () => {
  const hook = renderAddress(useInboxRoute, ["/elsewhere", "/?q=ship&sort=urgency"]);
  try {
    expect(hook.result.current.value[0]).toEqual({ q: "ship", sort: "urgency" });
    const next: InboxRoute = { item: "ask-1", q: "ship", sort: "urgency" };
    act(() => hook.result.current.value[1](next));
    expect(hook.result.current.location.pathname).toBe("/");
    expect(hook.result.current.location.search).toBe("?item=ask-1&q=ship&sort=urgency");
    expect(hook.result.current.value[0]).toEqual(next);
    // A parameter outside the route is dropped, as the whole query string is rebuilt from it.
    act(() => hook.result.current.value[1]({ q: "ship" }));
    expect(hook.result.current.location.search).toBe("?q=ship");
    act(() => hook.result.current.back(-1));
    expect(hook.result.current.location.pathname).toBe("/elsewhere");
  } finally {
    hook.unmount();
  }
});

test.each([
  { expected: { agent: "planner", q: "ship" }, search: "agent=planner&q=ship" },
  { expected: { q: "ship", show: "done" }, search: "q=ship&show=done" },
])("the Inbox replaces a legacy section beside $search", async ({ expected, search }) => {
  const hook = renderAddress(useInboxRoute, ["/agents", `/?${search}&section=needs-you`]);
  try {
    expect(hook.result.current.value[0]).toEqual(expected);
    await waitFor(() => expect(hook.result.current.location.search).toBe(`?${search}`));
    act(() => hook.result.current.back(-1));
    expect(hook.result.current.location.pathname).toBe("/agents");
  } finally {
    hook.unmount();
  }
});

// An older bookmark of the Dismissed view is written back as Done, replacing its entry, so no
// history entry holds a word the Inbox no longer writes.
test.each(["q=ship&show=dismissed", "q=ship&show=dismissed&section=needs-you"])(
  "the Inbox writes `%s` back as Done, replacing the entry",
  async (search) => {
    const hook = renderAddress(useInboxRoute, ["/agents", `/?${search}`]);
    try {
      expect(hook.result.current.value[0]).toEqual({ q: "ship", show: "done" });
      await waitFor(() => expect(hook.result.current.location.search).toBe("?q=ship&show=done"));
      act(() => hook.result.current.back(-1));
      expect(hook.result.current.location.pathname).toBe("/agents");
    } finally {
      hook.unmount();
    }
  }
);
