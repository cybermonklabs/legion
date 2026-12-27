import { expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render } from "@testing-library/react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { api } from "../api/client";
import { AuthGate } from "../app";
import { decision } from "../features/decision-card/decision-fixture";
import { answeredAsk } from "../features/inbox/ask-card-fixture";
import {
  decisionsRead,
  issueDetails,
} from "../features/issue-page/decisions-filter/decisions-fixtures";
import { stubReads } from "../features/issue-page/slots/stage-fixtures";
import commentThreads from "../features/issue-page/threads/fixtures/comments-in.json";
import { ROUTE_LOADERS } from "../route-table";
import "../features/issue-page/IssuePage";
import "../features/issue-page/IssueOutlinePage";
import "../features/margin/Margin";

/**
 * The shared harness of the "drawn again" rows: the shell signed in as alice with the issue page's
 * reads stubbed, and one route's code held back so the shell hides the page under its fallback.
 *
 * Each row lives in a file of its own. The route factory (`preloadableLazy` in `route-table.tsx`)
 * keeps a route's code for as long as its module lives, so a second row holding the same route in
 * the same module registry would find the code already loaded and get no fallback. `test:web` runs
 * `bun test --parallel`, which gives each file a fresh module registry: one row per file is what
 * gives each row the real loader and both caches, fresh.
 */
export const issue = issueDetails();

export const steer: { navigate?: NavigateFunction } = {};
function Steer(): null {
  steer.navigate = useNavigate();
  return null;
}

let stubs: { mockRestore(): void }[] = [];
let holdInboxCode: (() => void) | undefined;

/** Lets the held route's code through and takes the row's stubs and screen down. */
export async function releaseDrawnAgain(): Promise<void> {
  await act(async () => holdInboxCode?.());
  holdInboxCode = undefined;
  cleanup();
  for (const stub of stubs) stub.mockRestore();
  stubs = [];
}

export function focusedRow(): string | null {
  return document.activeElement?.closest("[data-node-row]")?.getAttribute("data-node-id") ?? null;
}

export const DRAFT = "A draft of mine.";

export function askRow(): Element | null {
  return document.querySelector('[data-decisions-body] [data-node-id="ask-open"]');
}

/** The shell at `at`, signed in as alice, with the code of the route at `holds` held back: every
 *  route of the navigation loads on demand (`route-data.ts`), so a move to it leaves this page
 *  hidden under the shell's fallback until the row lets that code through. A row of this file
 *  holds a route of its own, since the loader keeps what it has loaded for the whole process. */
export function shellAt(
  at: string,
  reads: "asks" | "foot" | "threads",
  holds:
    | "agents"
    | "broadcast"
    | "broadcasts"
    | "delivery"
    | "inbox"
    | "machine"
    | "machines"
    | "person"
    | "priorities"
    | "replies"
    | "settings" = "inbox"
): QueryClient {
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
    ...(reads === "asks"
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
      : reads === "foot"
        ? [spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([decision("untied")]))]
        : [
            spyOn(api, "listCommentThreads").mockResolvedValue(commentThreads),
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

/** The reader's trip away and Back, with the route they go to still loading its code. */
export async function awayAndBack(to = "/"): Promise<void> {
  await act(async () => steer.navigate?.(to));
  expect(
    document.querySelector('main [aria-busy="true"]'),
    "the shell drew no fallback for the route whose code is held"
  ).not.toBeNull();
  await act(async () => steer.navigate?.(-1));
}
