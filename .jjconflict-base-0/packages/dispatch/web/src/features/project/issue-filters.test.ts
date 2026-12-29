import { expect, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { projectIssuesQueryKey } from "../../api/queries";
import { useIssueFilters } from "./issue-filters";

function renderFilters(initialEntry = "/projects/CORE") {
  return renderHook(() => useIssueFilters(), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(MemoryRouter, { initialEntries: [initialEntry] }, children),
  });
}

test("parses every filter from the URL and counts them", () => {
  const hook = renderFilters(
    "/projects/CORE?label=a&label=b&q=ship&needs-you=1&unread=1&status=todo&status=done"
  );
  try {
    expect(hook.result.current.labels).toEqual(["a", "b"]);
    expect(hook.result.current.search).toBe("ship");
    expect(hook.result.current.needsYou).toBe(true);
    expect(hook.result.current.unread).toBe(true);
    expect(hook.result.current.activeFilterCount).toBe(5);
    expect(hook.result.current.activeFilters.map((filter) => filter.label)).toEqual([
      "Label: a",
      "Label: b",
      "Search: ship",
      "Needs you",
      "Unread",
    ]);
  } finally {
    hook.unmount();
  }
});

test("setters round-trip through the URL and clearing removes the parameter", () => {
  const hook = renderFilters();
  try {
    act(() => hook.result.current.setSearch("plan"));
    expect(hook.result.current.search).toBe("plan");
    act(() => hook.result.current.setNeedsYou(true));
    act(() => hook.result.current.setUnread(true));
    act(() => hook.result.current.setLabels(["frontend"]));
    expect(hook.result.current.activeFilterCount).toBe(4);
    while (hook.result.current.activeFilters.length > 0) {
      act(() => hook.result.current.activeFilters[0]?.remove());
    }
    expect(hook.result.current.activeFilterCount).toBe(0);
    expect(hook.result.current.search).toBe("");
    expect(hook.result.current.labels).toEqual([]);
  } finally {
    hook.unmount();
  }
});
test("Roots only lives in the address as roots=1", () => {
  const hook = renderHook(() => ({ filters: useIssueFilters(), location: useLocation() }), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(MemoryRouter, { initialEntries: ["/projects/CORE?q=work&roots=1"] }, children),
  });
  try {
    expect(hook.result.current.filters.roots).toBe(true);
    expect(hook.result.current.filters.activeFilterCount).toBe(2);
    expect(hook.result.current.filters.activeFilters.map((filter) => filter.label)).toEqual([
      "Search: work",
      "Roots only",
    ]);
    act(() => hook.result.current.filters.activeFilters[1]?.remove());
    expect(hook.result.current.filters.roots).toBe(false);
    expect(hook.result.current.location.search).toBe("?q=work");

    act(() => hook.result.current.filters.setRoots(true));
    expect(hook.result.current.location.search).toBe("?q=work&roots=1");
  } finally {
    hook.unmount();
  }
});

test("unclaimed can be added and removed from the address", () => {
  const hook = renderFilters("/projects/CORE?unclaimed=1");
  try {
    expect(hook.result.current.unclaimed).toBe(true);
    expect(hook.result.current.activeFilterCount).toBe(1);
    expect(hook.result.current.activeFilters.map((filter) => filter.label)).toEqual(["Unclaimed"]);
    act(() => hook.result.current.setUnclaimed(false));
    expect(hook.result.current.unclaimed).toBe(false);
    expect(hook.result.current.activeFilterCount).toBe(0);
  } finally {
    hook.unmount();
  }
});

test("the query key is the plain list without labels and the labelled list with them", () => {
  expect(projectIssuesQueryKey("CORE", [])).toEqual(["issues", "project", "CORE"]);
  expect(projectIssuesQueryKey("CORE", ["a"])).toEqual([
    "issues",
    "project",
    "CORE",
    "labels",
    ["a"],
  ]);
});
