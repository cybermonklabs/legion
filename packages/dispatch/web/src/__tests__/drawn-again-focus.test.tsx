import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { api } from "../api/client";
import { AuthGate } from "../app";
import { answeredAsk } from "../features/inbox/ask-card-fixture";
import { issueDetails } from "../features/issue-page/decisions-filter/decisions-fixtures";
import { presetPath } from "../features/issue-page/issue-address";
import { THREADS_WORDS } from "../features/issue-page/page-words";
import { stubReads } from "../features/issue-page/slots/stage-fixtures";
import { focusPageMain } from "../features/shell/roving";
import { ROUTE_LOADERS } from "../route-table";
import { nextFrame } from "./frames";
import "../features/issue-page/IssuePage";
import "../features/issue-page/IssueOutlinePage";
import "../features/margin/Margin";

/**
 * The shell draws one Suspense fallback while a route's code loads (`app.tsx`), which hides the
 * page the reader leaves instead of taking it away, and draws the same tree again where they come
 * back to it before that code arrives. The browser drops the focus of what the hidden page held,
 * so every placing of the page's own focus belongs to each drawing (`features/issue-page/
 * drawing.ts`). These rows read the places that have no address to land on: the first row a view
 * opens on, and the box a reader opened. The last row reads the same rule for a second visit to
 * one row under a new history entry, which is a new following and not a new drawing.
 */

const issue = issueDetails();

const steer: { navigate?: NavigateFunction } = {};
function Steer(): null {
  steer.navigate = useNavigate();
  return null;
}

let stubs: { mockRestore(): void }[] = [];
let holdInboxCode: (() => void) | undefined;

afterEach(async () => {
  await act(async () => holdInboxCode?.());
  holdInboxCode = undefined;
  cleanup();
  for (const stub of stubs) stub.mockRestore();
  stubs = [];
});

/** The node of the row the focus is in, or null where it is in none. */
function focusedRow(): string | null {
  return document.activeElement?.closest("[data-node-row]")?.getAttribute("data-node-id") ?? null;
}

/** The row the Decisions view draws for the seeded open question. */
function askRow(): Element | null {
  return document.querySelector('[data-decisions-body] [data-node-id="ask-open"]');
}

/** The shell at `at`, signed in as alice, with the code of the route at `holds` held back: every
 *  route of the navigation loads on demand (`route-data.ts`), so a move to it leaves this page
 *  hidden under the shell's fallback until the row lets that code through. A row of this file
 *  holds a route of its own, since the loader keeps what it has loaded for the whole process. */
function shellAt(at: string, asks: boolean, holds: "agents" | "inbox" = "inbox"): QueryClient {
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  api.whoAmI = async () => ({ event_head: "0", kind: "user", login: "alice" });
  api.listMyReplies = async () => ({ as_of: "", limit: 0, offset: 0, rows: [], total: 0 });
  api.getCredentialPending = async () => null;
  api.getAsksWaitingCount = async () => ({ count: 0 });
  api.getMyState = async () => ({});
  api.getMyAgentState = async () => ({});
  api.listAgents = async () => [];
  api.listProjects = async () => [];
  api.listIssues = async () => [];
  const inboxCode = Promise.withResolvers<void>();
  holdInboxCode = inboxCode.resolve;
  stubs = [
    ...stubReads(),
    spyOn(ROUTE_LOADERS, holds).mockImplementation(async () => {
      await inboxCode.promise;
      return () => null;
    }),
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listSteps").mockResolvedValue({ issue: issue.key, tasks: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: issue.key,
      legion_registry: "ok",
      people: [],
    }),
    ...(asks
      ? [
          spyOn(api, "listIssueAsks").mockResolvedValue([
            {
              ...answeredAsk({
                answer: null,
                id: "ask-open",
                question: "Which flag?",
                state: "open",
              }),
              last_reply: null,
            },
          ]),
        ]
      : [
          spyOn(api, "listCommentThreads").mockResolvedValue({ before: null, threads: [] }),
          spyOn(api, "listMessageThreads").mockResolvedValue({ before: null, threads: [] }),
          spyOn(api, "listAskThreads").mockResolvedValue({ before: null, threads: [] }),
        ]),
  ];
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[at]}>
        <AuthGate />
        <Steer />
      </MemoryRouter>
    </QueryClientProvider>
  );
  return client;
}

/** Leaves for the route whose code the row holds, which hides this page under the shell's
 *  fallback, then comes back to it as the reader's Back does. */
async function awayAndBack(to = "/"): Promise<void> {
  await act(async () => steer.navigate?.(to));
  expect(
    document.querySelector('main [aria-busy="true"]'),
    "the shell drew no fallback for the route whose code is held"
  ).not.toBeNull();
  await act(async () => steer.navigate?.(-1));
}

test("a view with no addressed item opens on its first row again when the shell draws it again", async () => {
  shellAt(`${presetPath(issue.key, "decisions")}?issue_page=new`, true);

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await waitFor(() => expect(askRow()).not.toBeNull());
  await waitFor(() => expect(focusedRow(), "the view opened on no row").toBe("ask-open"), {
    timeout: 5_000,
  });
  const row = askRow();

  await awayAndBack();
  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await act(nextFrame);
  expect(askRow(), "the shell drew another row rather than the one it had").toBe(row);
  await waitFor(
    () => expect(focusedRow(), "the view drawn again opened on no row").toBe("ask-open"),
    { timeout: 5_000 }
  );
});

test("a box the reader opened keeps its words and takes the focus again when the shell draws it again", async () => {
  shellAt(`${presetPath(issue.key, "threads")}?issue_page=new`, false, "agents");

  const open = await screen.findByRole("button", { name: THREADS_WORDS.new_thread });
  await act(async () => fireEvent.click(open));
  const field = (await screen.findByRole("textbox", {
    name: THREADS_WORDS.message_box,
  })) as HTMLTextAreaElement;
  await waitFor(() => expect(document.activeElement).toBe(field));
  await act(async () => fireEvent.change(field, { target: { value: "A draft of mine." } }));

  await awayAndBack("/agents");
  expect(
    await screen.findByRole("textbox", { name: THREADS_WORDS.message_box }),
    "the shell drew another box rather than the one the reader opened"
  ).toBe(field);
  expect(field.value, "the box drawn again lost the reader's words").toBe("A draft of mine.");
  await act(nextFrame);
  await act(nextFrame);
  await waitFor(
    () => expect(document.activeElement, "the box drawn again took no focus").toBe(field),
    { timeout: 5_000 }
  );
});

test("a second visit to the row an address names takes that row again", async () => {
  const plain = `${presetPath(issue.key, "decisions")}?issue_page=new`;
  shellAt(`${plain}&ask=ask-open`, true);

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await waitFor(() => expect(askRow()).not.toBeNull());
  await waitFor(() => expect(focusedRow(), "the address took no row").toBe("ask-open"), {
    timeout: 5_000,
  });
  const row = askRow();

  // Away to the view's own address and back to the one that names the row: a new history entry,
  // which is a following of its own, over the tree the view already held.
  await act(async () => steer.navigate?.(plain));
  await act(async () => focusPageMain(screen.getByTestId("main-content")));
  await act(async () => steer.navigate?.(`${plain}&ask=ask-open`));
  await act(nextFrame);
  await act(nextFrame);
  expect(askRow(), "the view drew another row rather than the one it had").toBe(row);
  await waitFor(
    () => expect(focusedRow(), "the second visit took no row").toBe("ask-open"),
    { timeout: 5_000 }
  );
});
