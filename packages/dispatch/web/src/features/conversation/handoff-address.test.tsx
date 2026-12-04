import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { asksPage } from "../../__tests__/fake-answers/asks";
import { received, serve } from "../../__tests__/fake-server";
import { emptyPage } from "../../__tests__/network";
import type { Handoff, HandoffSummary } from "../../api/types";
import { markOf } from "../agents/marks-fixture";
import * as readersPlace from "../doc/readers-place";
import { DocumentRuntime } from "../doc/runtime";
import { IssuePage } from "../issue-page/IssuePage";
import { MarginProvider } from "../margin/margin-context";
import { DESKTOP_WIDTH, issue, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { KeymapProvider } from "../shell/KeymapProvider";

// The card draws its fields through the shared renderer, whose Markdown engine loads lazily, and
// the rows run in random order, so the file loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The handoff the address names: the older of the issue's two, so it stands below the newer. */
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

test("the address of a handoff opens the Conversation tab with that handoff's card open", async () => {
  const handoffs = [
    handoff(NEWER, 2, "Second pass", "2026-09-10T09:05:00Z"),
    handoff(ADDRESSED, 1, "First pass", "2026-09-10T09:00:00Z"),
  ];
  const listed: HandoffSummary[] = handoffs.map(({ body: _body, ...summary }) => summary);
  // The issue page's reads, each answered by the fake server as an issue with nothing else on it
  // answers but its two handoffs, whose bodies are read one at a time; the agents and the
  // projects are the server's default answers, none of either.
  serve("get", "/api/v2/issues/{key}", issue);
  serve(
    "get",
    "/api/v2/me/marks",
    {
      ...emptyPage,
      items: [
        markOf("issue", issue.key, { last_read_seq: 0, pinned: false, pinned_items: [], seq: 0 }),
      ],
      total: 1,
    },
    { when: ({ query }) => query.kind === "issue" }
  );
  serve("get", "/api/v2/asks", asksPage());
  serve("get", "/api/v2/issues/{key}/events", emptyPage);
  serve("get", "/api/v2/issues/{key}/asks", emptyPage);
  serve("get", "/api/v2/issues/{key}/comments", emptyPage);
  serve("get", "/api/v2/issues/{key}/messages", emptyPage);
  serve("get", "/api/v2/issues/{key}/handoffs", {
    ...emptyPage,
    items: listed,
    total: listed.length,
  });
  serve("get", "/api/v2/issues/{key}/subscribers", emptyPage);
  serve("get", "/api/v2/projects/{key}/architecture-sources", emptyPage);
  // Only a handoff of the issue is answered: a read of any other reaches the network, which fails
  // the row.
  serve(
    "get",
    "/api/v2/handoffs/{id}",
    ({ params }) => handoffs.find((each) => each.id === params.id) as Handoff,
    { when: ({ params }) => handoffs.some((each) => each.id === params.id) }
  );
  // Each element the page brings into view: through the call that records it as the page's own
  // move (`placeInView`, `readers-place.ts`), or as the browser would scroll to it; happy-dom lays
  // nothing out, so each is only noted.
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
    await screen.findByRole("tab", { name: "Conversation", selected: true });
    const card = await waitFor(() => {
      const found = document.querySelector<HTMLElement>(`[data-turn="handoff:${ADDRESSED}"]`);
      expect(found, "the Conversation tab draws no card of the handoff the address names").not.toBe(
        null
      );
      return found as HTMLElement;
    });
    expect(card.getAttribute("aria-current"), "the handoff's card is not the one marked").toBe(
      "true"
    );
    await waitFor(() =>
      expect(
        within(card).getByRole("button", { name: "Hide fields" }),
        "the address left the handoff's fields shut"
      ).toHaveAttribute("aria-expanded", "true")
    );
    await within(card).findByText("First pass");
    await waitFor(() =>
      expect(landed, "the address did not bring the handoff's card into view").toContain(card)
    );
    const other = document.querySelector<HTMLElement>(`[data-turn="handoff:${NEWER}"]`);
    if (other === null) throw new Error("the Conversation tab draws no card of the newer handoff");
    expect(other.getAttribute("aria-current")).toBe(null);
    expect(within(other).getByRole("button", { name: "Show fields" })).toHaveAttribute(
      "aria-expanded",
      "false"
    );
    expect(
      received({ method: "get", route: "/api/v2/handoffs/{id}" }).map(({ params }) => params.id),
      "the page read a body the address did not open"
    ).toEqual([ADDRESSED]);
  } finally {
    view.unmount();
    restoreViewport();
    intoView.mockRestore();
    placed.mockRestore();
  }
});
