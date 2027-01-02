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
  expect(parseInboxSearch("?assignee=Nobody%40Example.com")).toEqual({
    assignees: ["nobody@example.com"],
  });
});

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

test("the inbox's selected item carries a thread as well as an ask", () => {
  expect(buildInboxPath({ item: "reply:thread-1" })).toBe("/?item=reply%3Athread-1");
  expect(parseInboxSearch("?item=reply%3Athread-1")).toEqual({ item: "reply:thread-1" });
  expect(parseInboxSearch("?item=agent%3Amessage-1")).toEqual({ item: "agent:message-1" });
});

test("the inbox's view and filters round-trip including explicit defaults", () => {
  const route = {
    filters: { priority: ["P0", "none"], type: ["reply", "approval"] },
    group: "waiting-on",
    sort: "urgency",
    show: "done",
  } as const;
  const path = buildInboxPath(route);
  expect(path).toBe(
    "/?show=done&sort=urgency&group=waiting-on&priority=P0%2Cnone&type=reply%2Capproval"
  );
  expect(parseInboxSearch(path.slice(1))).toEqual(route);

  const defaults = { group: "priority", show: "inbox", sort: "newest" } as const;
  expect(buildInboxPath(defaults)).toBe("/?show=inbox&sort=newest&group=priority");
  expect(parseInboxSearch("?show=inbox&sort=newest&group=priority")).toEqual(defaults);
  expect(buildInboxPath({ filters: { urgency: [] } })).toBe("/");

  expect(buildInboxPath({ filters: { project: ["CORE", "OPS"], urgency: ["blocking"] } })).toBe(
    "/?urgency=blocking&project=CORE%2COPS"
  );
  expect(parseInboxSearch("?urgency=blocking&project=CORE,OPS")).toEqual({
    filters: { project: ["CORE", "OPS"], urgency: ["blocking"] },
  });
});

test("the inbox drops filter values, sorts and groupings it does not know", () => {
  expect(parseInboxSearch("?sort=sideways&group=colour&show=everything")).toEqual({});
  expect(parseInboxSearch("?priority=P9&urgency=mild&type=rumour")).toEqual({});
  expect(parseInboxSearch("?priority=P0,,P0,P1")).toEqual({ filters: { priority: ["P0", "P1"] } });
  expect(parseInboxSearch("?project=+,CORE")).toEqual({ filters: { project: ["CORE"] } });
});

test("labels round-trip as repeated parameters after the other fields, whole and once each", () => {
  const route = { filters: { label: ["needs review, soon", "Frontend"], priority: ["P1"] } };
  const path = buildInboxPath(route);
  expect(path).toBe("/?priority=P1&label=needs+review%2C+soon&label=Frontend");
  expect(parseInboxSearch(path.slice(1))).toEqual(route);
  expect(parseInboxSearch("?label=Frontend&label=+frontend+&label=&label=none")).toEqual({
    filters: { label: ["Frontend", "none"] },
  });
  expect(buildInboxPath({ filters: { label: [] } })).toBe("/");
});

test("an older `?show=dismissed` reads as Done", () => {
  expect(parseInboxSearch("?show=dismissed")).toEqual({ show: "done" });
  expect(parseInboxSearch("?show=dismissed&q=ship")).toEqual({ q: "ship", show: "done" });
  expect(buildInboxPath(parseInboxSearch("?show=dismissed"))).toBe("/?show=done");
});

test("`answered_by` is read and written in Done alone, its two words in the order chosen", () => {
  expect(parseInboxSearch("?show=done&answered_by=agent")).toEqual({
    answeredBy: ["agent"],
    show: "done",
  });
  expect(parseInboxSearch("?show=done&answered_by=you,agent")).toEqual({
    answeredBy: ["you", "agent"],
    show: "done",
  });
  expect(parseInboxSearch("?show=done&answered_by=+agent+,robot&answered_by=agent,you")).toEqual({
    answeredBy: ["agent", "you"],
    show: "done",
  });
  expect(parseInboxSearch("?show=done&answered_by=robot")).toEqual({ show: "done" });
  expect(parseInboxSearch("?show=dismissed&answered_by=you")).toEqual({
    answeredBy: ["you"],
    show: "done",
  });
  expect(parseInboxSearch("?answered_by=agent")).toEqual({});

  expect(buildInboxPath({ answeredBy: ["agent", "you"], show: "done" })).toBe(
    "/?show=done&answered_by=agent%2Cyou"
  );
  expect(buildInboxPath({ answeredBy: [], show: "done" })).toBe("/?show=done");
  expect(buildInboxPath({ answeredBy: ["agent"] })).toBe("/");
  const route: InboxRoute = { answeredBy: ["you"], q: "ship", show: "done" };
  expect(parseInboxSearch(buildInboxPath(route).slice(1))).toEqual(route);
});

test.each(["reply", "comment", "message", "agent"])(
  "an address carrying type=%s selects Threads and writes type=reply",
  (type) => {
    const route = parseInboxSearch(`?type=${type}`);
    expect(route).toEqual({ filters: { type: ["reply"] } });
    expect(buildInboxPath(route)).toBe("/?type=reply");
  }
);

test("Threads aliases deduplicate across comma lists and repeated type parameters", () => {
  expect(parseInboxSearch("?type=comment,approval&type=message,reply,agent")).toEqual({
    filters: { type: ["reply", "approval"] },
  });
});

test("the inbox's search text round-trips in the address and is absent when empty", () => {
  expect(buildInboxPath({ q: "two words" })).toBe("/?q=two+words");
  expect(parseInboxSearch("?q=two+words")).toEqual({ q: "two words" });
  expect(parseInboxSearch("?q=")).toEqual({});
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
