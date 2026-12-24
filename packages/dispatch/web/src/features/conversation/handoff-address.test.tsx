import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { commentThreadPage } from "../../__tests__/comment-fixture";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import type { Handoff, HandoffSummary } from "../../api/types";
import * as readersPlace from "../doc/readers-place";
import { DocumentRuntime } from "../doc/runtime";
import { IssuePage } from "../issue-page/IssuePage";
import { MarginProvider } from "../margin/margin-context";
import { DESKTOP_WIDTH, issue, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { KeymapProvider } from "../shell/KeymapProvider";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const ADDRESSED = "0195f3a4-7b2c-7d10-9a3e-5c1d2e3f4a5b";
const NEWER = "0195f3a4-7b2c-7d10-9a3e-5c1d2e3f4a5c";

function handoff(id: string, version: number, summary: string, at: string): Handoff {
  return {
    author: { id: "fedcba9876543210", kind: "session", origin: { session_title: "Implementer" } },
    body: JSON.stringify({ schemaVersion: 1, summary }),
    created_at: at,
    id,
    issue_key: issue.key,
    phase: "implement",
    version,
  };
}

test("a handoff address opens and focuses that version in Threads", async () => {
  const handoffs = [
    handoff(NEWER, 2, "Second pass", "2026-09-10T09:05:00Z"),
    handoff(ADDRESSED, 1, "First pass", "2026-09-10T09:00:00Z"),
  ] as const;
  const listed: HandoffSummary[] = handoffs.map(({ body: _body, ...summary }) => summary);
  const state = { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };
  const reads = [
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getMyState").mockResolvedValue({ [issue.key]: state }),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listAskThreads").mockResolvedValue({ before: null, remaining: 0, threads: [] }),
    spyOn(api, "listMessageThreads").mockResolvedValue({ before: null, remaining: 0, threads: [] }),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: handoffs[0].created_at,
      limit: 100,
      offset: 0,
      rows: [],
      total: 0,
    }),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue(listed),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
  ];
  const getHandoff = spyOn(api, "getHandoff").mockImplementation(async (id) => {
    const found = handoffs.find((each) => each.id === id);
    if (found === undefined) throw new Error(`no handoff ${id}`);
    return found;
  });
  answerRequests(
    http.get("/api/v1/projects/:project/architecture-sources", () => Response.json([]))
  );
  const landed: Element[] = [];
  const intoView = spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (
    this: Element
  ) {
    landed.push(this);
  });
  const placed = spyOn(readersPlace, "placeInView").mockImplementation((element) => {
    landed.push(element);
  });
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const runtime = fakeDocumentRuntime();
  const view = render(
    <MemoryRouter
      future={{ v7_relativeSplatPath: true, v7_startTransition: true }}
      initialEntries={[buildIssuePath({ handoffId: ADDRESSED, key: issue.key, kind: "handoff" })]}
    >
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <DocumentRuntime.Provider value={runtime.runtime}>
            <MarginProvider>
              <Routes>
                <Route element={<IssuePage />} path="/issues/:key/*" />
              </Routes>
            </MarginProvider>
          </DocumentRuntime.Provider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByRole("tab", { name: /^Threads(?: |$)/, selected: true });
    const heading = await screen.findByRole("heading", { name: "implement handoff, version 1" });
    const card = heading.closest("article");
    if (card === null) throw new Error("Threads drew no record for the addressed handoff");
    expect(card).toHaveAttribute("data-thread-handoff", ADDRESSED);
    expect(card).toHaveAttribute("aria-current", "true");
    await within(card).findByText("First pass");
    await waitFor(() =>
      expect(landed, "the address did not bring the handoff's heading into view").toContain(heading)
    );
    expect(heading).toHaveFocus();
    expect(document.querySelector(`[data-thread-handoff="${NEWER}"]`)).toBeNull();
    expect(screen.queryByText("Second pass")).toBeNull();
    expect(getHandoff.mock.calls, "the page read a body the address did not open").toEqual([
      [ADDRESSED],
    ]);
  } finally {
    view.unmount();
    restoreViewport();
    intoView.mockRestore();
    placed.mockRestore();
    getHandoff.mockRestore();
    for (const read of reads) read.mockRestore();
  }
});
