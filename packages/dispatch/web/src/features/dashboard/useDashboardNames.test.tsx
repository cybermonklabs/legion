import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { api } from "../../api/client";
import type { DisplayTree, IssueDetails, ReferenceTarget } from "../../api/types";
import {
  forgetStoredTextReader,
  storedTextParses,
  useStoredTextReader,
} from "../refs/display-reading";
import issueBody from "./fixtures/issue.json";
import { type DashboardNameSources, useDashboardNames } from "./useDashboardNames";

// Dashboard publishes each issue its batched read names with the status the read answered for it,
// by the page's one rule (`targetNaming`), so a `RowText` drawn on Dashboard - its waiting list,
// its row text, its thread items - draws a reference to the issue as the status mark and the key
// rather than as its writer's words.
test("Dashboard publishes each issue it names with the status its batched read answered", async () => {
  const issue = structuredClone(issueBody) as unknown as IssueDetails;
  const cited = "dispatch://ACME-9";
  // One set of sources for every render, so the read is asked for one set.
  const sources: DashboardNameSources = { references: [cited], settled: true, texts: [] };
  const read = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
    targets: refs.map(
      (ref): ReferenceTarget => ({
        gone: false,
        kind: "issue",
        name: "Another issue",
        ref,
        status: "in_progress",
      })
    ),
  }));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  try {
    const view = renderHook(() => useDashboardNames(issue, sources), { wrapper });
    // The read has answered: the issue is named.
    await waitFor(() =>
      expect([...view.result.current.published.readings.keys()]).toEqual([cited])
    );
    expect([...view.result.current.published.statuses]).toEqual([[cited, "in_progress"]]);
    view.unmount();
  } finally {
    read.mockRestore();
  }
});

// R8 and R21: an open ask Dashboard cites is named from the tree of its question the batched
// read sends beside it (`name_tree`), whose Markdown nothing then reads: no parse of it, and no
// load of the stored-text reader, which reads a name the read sent no tree of.
test("an open ask named from `name_tree` reads no Markdown", async () => {
  forgetStoredTextReader();
  const issue = structuredClone(issueBody) as unknown as IssueDetails;
  const cited = "dispatch://ACME-1/ask/d0df6bf1-6ae7-46aa-ab8f-9485aa38917b";
  const nameTree: DisplayTree = {
    content: [
      {
        content: [{ text: "Ship the list as the server read it?", type: "text" }],
        type: "paragraph",
      },
    ],
    type: "doc",
  };
  const sources: DashboardNameSources = { references: [cited], settled: true, texts: [] };
  const read = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
    targets: refs.map(
      (ref): ReferenceTarget => ({
        author: { id: "session-planner", kind: "session" },
        gone: false,
        kind: "ask",
        name: "Ship the **list** as it reads?",
        name_tree: nameTree,
        ref,
      })
    ),
  }));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const reader = renderHook(() => useStoredTextReader());
  const parses = storedTextParses();
  try {
    const view = renderHook(() => useDashboardNames(issue, sources), { wrapper });
    await waitFor(() =>
      expect(view.result.current.published.readings.get(cited)).toMatchObject({ tree: nameTree })
    );
    expect(storedTextParses() - parses, "the question's Markdown was parsed").toBe(0);
    expect(reader.result.current, "the stored-text reader was loaded").toBe("idle");
    view.unmount();
  } finally {
    reader.unmount();
    read.mockRestore();
  }
});
