import { expect, type Mock, spyOn } from "bun:test";
import { GOING_RUN_MS } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { Profiler } from "react";
import { MemoryRouter } from "react-router-dom";

import { tick } from "../../__tests__/fake-clock";
import { api } from "../../api/client";
import type { GoingCapability, GoingEvent, IssueReferenceSummary } from "../../api/types";
import { Notice } from "../going/Notice";
import { KeymapProvider } from "../shell/KeymapProvider";
import { SearchPalette } from "./SearchPalette";
import { searchAnswer } from "./search-fixture";
import { KEYSTROKE_DEBOUNCE_MS, MEANING_PAUSE_MS } from "./useTieredSearch";

/**
 * The command bar on a Dispatch that answers, as the answer's and the line on top's rows drive
 * it: every part of the bar configured, one hit for whatever is typed, and each run's stream
 * handed to the row to send frames down, the bar's abort rejecting it as a browser's does; and
 * the steps the answer's rows of AnswerPanel.test.tsx and AnswerPanel.stop.test.tsx share.
 */

/** A Dispatch with an answering model that draws blocks, a deciding model it reaches, and a
 *  session and a label for a new issue. */
export const CONFIGURED_CAPABILITY: GoingCapability = {
  answer: { blocks: true, configured: true, model: "e2e-chat" },
  decision: { configured: true, model: "e2e-decide", reachable: true },
  label: { configured: true },
  model_configured: true,
  session: { configured: true },
};

/** The one hit the bar's search answers. */
export const BAR_HIT = {
  href: "/issues/LEGION-3",
  id: "LEGION-3",
  kind: "issue",
  owner: { key: "LEGION-3", kind: "issue", status: "todo", title: "Instruments" },
  rank: 1,
  snippet: "The <mark>astrolabe</mark>.",
} as const;

/** One stream the bar opened: the frames a row hands it, and whether the bar let it go. */
export interface OpenedStream {
  readonly id: string;
  readonly send: (frame: GoingEvent) => void;
  readonly signal: AbortSignal;
}

/** The api the bar reaches, spied: each run is `run-<n>`, numbered from 1 as it is asked, and
 *  every search answers `BAR_HIT` until a row has it answer otherwise. */
export interface GoingBarSpies {
  readonly streams: OpenedStream[];
  readonly createGoingRequest: Mock<typeof api.createGoingRequest>;
  readonly cancelGoingRequest: Mock<typeof api.cancelGoingRequest>;
  readonly goingCapability: Mock<typeof api.goingCapability>;
  readonly search: Mock<typeof api.search>;
  readonly restore: () => void;
}

export function spyOnGoingBar(): GoingBarSpies {
  const streams: OpenedStream[] = [];
  let runs = 0;
  const createGoingRequest = spyOn(api, "createGoingRequest").mockImplementation(async (input) => {
    runs += 1;
    return {
      author: { id: "alice", kind: "user" },
      created_at: new Date().toISOString(),
      ends_at: new Date(Date.now() + GOING_RUN_MS).toISOString(),
      id: `run-${runs}`,
      project: input.project ?? "",
      words: input.words,
    };
  });
  const cancelGoingRequest = spyOn(api, "cancelGoingRequest").mockImplementation(async (id) => ({
    cancelled_at: new Date().toISOString(),
    id,
  }));
  const goingCapability = spyOn(api, "goingCapability").mockResolvedValue(CONFIGURED_CAPABILITY);
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([BAR_HIT]));
  const spies = [
    createGoingRequest,
    cancelGoingRequest,
    goingCapability,
    search,
    // History, which the bar reads as it opens to offer Continue: no conversation here.
    spyOn(api, "myGoingRuns").mockResolvedValue({ limit: 50, offset: 0, rows: [], total: 0 }),
    spyOn(api, "getIssueSummary").mockImplementation((key) =>
      Promise.resolve({
        documents: [],
        key,
        project: "LEGION",
        status: "todo",
        title: "Instruments",
      } satisfies IssueReferenceSummary)
    ),
    spyOn(api, "streamGoingAnswer").mockImplementation((id, onFrame, signal) => {
      streams.push({ id, send: onFrame, signal });
      const { promise, reject } = Promise.withResolvers<void>();
      signal.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    }),
  ];
  return {
    cancelGoingRequest,
    createGoingRequest,
    goingCapability,
    search,
    restore: () => {
      for (const spy of spies) spy.mockRestore();
    },
    streams,
  };
}

/** The bar, open over `page` (a project's issue list unless a row names another), with the page's
 *  notice beside it. `onCommit` is called as each render of the bar reaches the page, in the
 *  commit itself: after its layout effects and before any useEffect of that render runs;
 *  `onClose` as the bar asks to close. */
export function renderBar(
  onCommit?: () => void,
  onClose: () => void = () => {},
  page = "/projects/LEGION/issues"
): { unmount: () => void } {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const palette = <SearchPalette onClose={onClose} open />;
  const view = render(
    <MemoryRouter initialEntries={[page]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          {onCommit === undefined ? (
            palette
          ) : (
            <Profiler id="bar" onRender={() => onCommit()}>
              {palette}
            </Profiler>
          )}
          <Notice />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    unmount: () => {
      view.unmount();
      queryClient.clear();
    },
  };
}

/** Types `words` and moves the clock past the keystroke's search, short of the pause. */
export async function type(user: UserEvent, words: string): Promise<void> {
  const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
  await user.click(input);
  await user.keyboard(words);
  await tick(KEYSTROKE_DEBOUNCE_MS);
  await waitFor(() => expect(screen.getAllByRole("option").length).toBeGreaterThan(0));
}

/** Hands `stream` `frames`, in order, as the server writes them. */
export function send(stream: OpenedStream | undefined, ...frames: GoingEvent[]): void {
  act(() => {
    for (const frame of frames) stream?.send(frame);
  });
}

export const pauseRest = MEANING_PAUSE_MS - KEYSTROKE_DEBOUNCE_MS;

/** Waits for the panel's mark on an answer kept from words the person typed past, and reads that
 *  it is a status naming exactly `words`, the words that answer answers. */
export async function expectKeptFor(words: string): Promise<void> {
  const mark = await screen.findByTestId("going-answer-stale");
  expect(mark).toHaveAttribute("role", "status");
  expect(mark).toHaveTextContent(new RegExp(`\\b${words}\\b`));
}
