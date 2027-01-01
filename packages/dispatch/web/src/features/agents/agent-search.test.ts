import { expect, test } from "bun:test";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools";
import { act } from "@testing-library/react";

import { renderAddress } from "../../__tests__/render-address";
import { agentsAddress, useAgentFilters } from "./agent-search";

test("the setter writes the field it is handed and leaves every other whole", () => {
  const machines = Array.from({ length: 120 }, (_, index) => `host-${index}`).join(",");
  const query = "p".repeat(SEARCH_QUERY_MAX + 200);
  const hook = renderAddress(() => useAgentFilters(), [`/agents?machine=${machines}&q=${query}`]);
  try {
    const address = () => new URLSearchParams(hook.result.current.location.search);
    expect(hook.result.current.value[0].machines).toHaveLength(120);
    expect(hook.result.current.value[0].search).toBe(query);

    act(() => hook.result.current.value[1]({ roles: ["planner"] }));
    expect(address().get("role")).toBe("planner");
    expect(address().get("machine")).toBe(machines);
    expect(address().get("q")).toBe(query);

    act(() => hook.result.current.value[1]({ groups: ["active"] }));
    expect(address().get("group")).toBe("active");
    expect(address().get("role")).toBe("planner");
    expect(address().get("machine")).toBe(machines);
    expect(address().get("q")).toBe(query);
  } finally {
    hook.unmount();
  }
});

test("the field the reader edits is cut at the cap, and emptying it leaves the address", () => {
  const hook = renderAddress(() => useAgentFilters(), ["/agents?group=active"]);
  try {
    const address = () => new URLSearchParams(hook.result.current.location.search);
    act(() => hook.result.current.value[1]({ search: "x".repeat(SEARCH_QUERY_MAX + 5) }));
    expect(address().get("q")).toBe("x".repeat(SEARCH_QUERY_MAX));

    act(() => hook.result.current.value[1]({ groups: [] }));
    expect(address().has("group")).toBe(false);
    expect(address().get("q")).toBe("x".repeat(SEARCH_QUERY_MAX));
  } finally {
    hook.unmount();
  }
});

test("the link to the Agents page for a machine is the address the page's own grammar writes for it", () => {
  const names = ["relay-1", "sand-devbox.corp.example.com", "build host+1 & co #2"];
  for (const name of names) {
    const link = agentsAddress({ machines: [name] });
    if (link === null) throw new Error(`no link to the Agents page for ${name}`);
    const page = renderAddress(() => useAgentFilters(), ["/agents"]);
    try {
      act(() => page.result.current.value[1]({ machines: [name] }));
      const { pathname, search } = page.result.current.location;
      expect([name, link]).toEqual([name, `${pathname}${search}`]);
    } finally {
      page.unmount();
    }

    const linked = renderAddress(() => useAgentFilters(), [link]);
    try {
      expect([name, linked.result.current.value[0]]).toEqual([
        name,
        { grouping: "state", groups: [], machines: [name], roles: [], search: "" },
      ]);
    } finally {
      linked.unmount();
    }
  }
});

test("a machine name past the cap has its whole link to the Agents page", () => {
  const pastCap = "x".repeat(SEARCH_QUERY_MAX + 1);
  const link = `/agents?machine=${pastCap}`;
  expect(agentsAddress({ machines: [pastCap] })).toBe(link);
  const linked = renderAddress(() => useAgentFilters(), [link]);
  try {
    expect(linked.result.current.value[0].machines).toEqual([pastCap]);
  } finally {
    linked.unmount();
  }
});

test("a machine or a role holding a comma or a backslash links whole and reads back whole", () => {
  const narrowing = { machines: ["relay,1", "C:\\host"], roles: ["a,b\\"] };
  const link = agentsAddress(narrowing);
  expect(link).toBe("/agents?machine=relay%5C%2C1%2CC%3A%5C%5Chost&role=a%5C%2Cb%5C%5C");
  const linked = renderAddress(() => useAgentFilters(), [link ?? "/agents"]);
  try {
    expect(linked.result.current.value[0]).toEqual({
      grouping: "state",
      groups: [],
      machines: ["relay,1", "C:\\host"],
      roles: ["a,b\\"],
      search: "",
    });
  } finally {
    linked.unmount();
  }
});
