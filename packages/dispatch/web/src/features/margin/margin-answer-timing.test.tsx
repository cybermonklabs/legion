import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { Ask } from "../../api/types";
import {
  DISPATCH_TIMING_ID,
  identifyBrowserUser,
  startBrowserVisit,
} from "../../lib/browser-timings";
import * as rum from "../../lib/rum";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { Margin } from "./Margin";
import { MarginProvider } from "./margin-context";
import { anchoredAsk, issue } from "./margin-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const unanchoredAsk: Ask = {
  ...anchoredAsk,
  anchor: null,
  id: "00000000-0000-4000-8000-0000000000a1",
  question: "Approve the release?",
};

/** A press the browser made: React hands the handlers this native event, and the named presses
 *  time only trusted ones. */
function trustedClick(target: Element): void {
  const event = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 });
  Object.defineProperty(event, "isTrusted", { value: true });
  target.dispatchEvent(event);
}

// On the issue page the margin (`desktop-margin-shell`, beside `#main-content`) lists an issue-level
// ask under Needs you. Its answer takes the ask out of Needs you: the card's result is that the
// answered ask leaves the list. Spec R1 names answering an ask on the issue page a named press, so
// that answer gives a `dispatch.issue.answer` mark joined to its request, as it does on the
// Conversation tab.
test("an unanchored ask answered in the issue margin gives its named answer mark", async () => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
  const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  Object.defineProperty(document, "hidden", { configurable: true, value: false });
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue(
    new DOMRect(0, 0, 20, 20)
  );
  const originalURL = location.href;
  const shell = document.createElement("div");
  const main = document.createElement("main");
  main.id = "main-content";
  const margin = document.createElement("div");
  margin.dataset.testid = "desktop-margin-shell";
  shell.append(main, margin);
  document.body.append(shell);
  const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
  const answeredAsk: Ask = {
    ...unanchoredAsk,
    answer: { at: "2026-09-10T00:01:00Z", selected: ["Ship"], text: null, user: "alice" },
    state: "answered",
  };
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["inbox"], [unanchoredAsk]);
  queryClient.setQueryData(["asks", issue.key], []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(["comments", issue.key], []);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({
    answers: [],
    ask: unanchoredAsk,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  });
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  // The answer goes through the client's own transport, which opts in to timing and reads the
  // response's timing ID, as in the browser.
  async function answerFetch(input: RequestInfo | URL): Promise<Response> {
    const url = new URL(input instanceof Request ? input.url : String(input), location.href);
    if (url.pathname !== `/api/v1/asks/${unanchoredAsk.id}/answer`) {
      throw new Error(`unexpected request ${url.pathname}`);
    }
    return Response.json(answeredAsk, { headers: { [DISPATCH_TIMING_ID]: timingId } });
  }
  answerFetch.preconnect = () => {};
  const fetchAnswer = spyOn(globalThis, "fetch").mockImplementation(answerFetch);
  const path = buildIssuePath({ key: issue.key, kind: "issue" });
  history.replaceState(null, "", path);
  startBrowserVisit(path, "/issues/:key/*", "issue", issue.key, null);
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>,
    { container: margin }
  );
  try {
    const needsYou = await waitFor(() => {
      const card = margin.querySelector<HTMLElement>(
        `[data-margin-item="${unanchoredAsk.id}"][data-margin-section="needs-you"]`
      );
      if (card === null) throw new Error("no Needs you card");
      return card;
    });
    const ship = await within(needsYou).findByRole("radio", { name: "Ship" });
    await act(async () => trustedClick(ship));
    const answer = within(needsYou).getByRole("button", { name: "Answer" });
    await act(async () => trustedClick(answer));
    await waitFor(() => expect(fetchAnswer).toHaveBeenCalled());
    await waitFor(
      () =>
        expect(mark).toHaveBeenCalledWith(
          "dispatch.issue.answer",
          expect.objectContaining({
            issue_key: issue.key,
            request_id: timingId,
            request_route: "/api/v1/asks/{id}/answer",
          })
        ),
      { timeout: 3000 }
    );
    expect(screen.queryByText("Approve the release?")).toBeNull();
  } finally {
    view.unmount();
    identifyBrowserUser(undefined);
    shell.remove();
    history.replaceState(null, "", originalURL);
    if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
    else Object.defineProperty(document, "hidden", hidden);
    fetchAnswer.mockRestore();
    listIssueAsks.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    rect.mockRestore();
    startView.mockRestore();
    reset.mockRestore();
    mark.mockRestore();
    tracking.mockRestore();
  }
});
