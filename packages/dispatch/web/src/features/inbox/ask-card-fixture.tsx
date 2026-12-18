import { afterEach, beforeEach, jest, type Mock, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { graphNode } from "../../__tests__/graph-fixture";
import { api } from "../../api/client";
import type { Ask, AskAnswer, AskRead, TextRewrite } from "../../api/types";
import { KeymapProvider } from "../shell/KeymapProvider";
import { AskCard } from "./AskCard";

// The card `AskCard.test.tsx`, `AskCard.stopped-writes.test.tsx`, `AskCard.r7.test.tsx`,
// `AskCard.rewrite-draft.test.tsx` and `AskCard.instructions.test.tsx` render, and the reads every
// render of it answers.

/** Installs the mocks each file's cards read through: call once at module scope. */
export function installAskCardApiMocks() {
  let whoAmI: Mock<typeof api.whoAmI>;
  let getReferences: Mock<typeof api.getReferences>;
  let getIssueSubscribers: Mock<typeof api.getIssueSubscribers>;

  beforeEach(() => {
    whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "0",
      kind: "user",
      login: "alice",
    });
    getReferences = spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: "ask-1", kind: "ask" }),
    });
    // Every card with an issue names who the ask reaches, which reads the issue's subscribers;
    // nobody is subscribed here, so the card lists its followers alone.
    getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  });

  afterEach(() => {
    whoAmI.mockRestore();
    getReferences.mockRestore();
    getIssueSubscribers.mockRestore();
    jest.useRealTimers();
  });
}

export const firstAnswer: AskAnswer = {
  at: "2026-10-08T01:00:00Z",
  selected: ["Ship"],
  text: "First note",
  user: "alice",
};

export function answeredAsk(overrides: Partial<Ask> = {}): Ask {
  return {
    anchor: null,
    answer: firstAnswer,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-10-08T00:00:00Z",
    edited_at: null,
    id: "ask-1",
    issue_key: "CORE-1",
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Which release path?",
    state: "answered",
    urgency: "med",
    waiting_on: "human",
    ...overrides,
  };
}

/** An open question with two options, waiting on alice. */
export function openAsk(overrides: Partial<Ask> = {}): Ask {
  return {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-10-08T00:00:00Z",
    edited_at: null,
    id: "ask-1",
    issue_key: "CORE-1",
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [
      { description: "Go out today.", label: "Ship" },
      { description: "Wait a week.", label: "Hold" },
    ],
    question: "Ship the release today, or hold it a week for the migration?",
    state: "open",
    urgency: "blocking",
    waiting_on: "human",
    waiting_on_person: "alice",
    ...overrides,
  };
}

/** When the rewrites of `openAsk` happened. */
export const rewrittenAt = "2026-10-08T00:05:00Z";

/** The ask the agent wrote, as Dispatch keeps it beside the rewrite. */
export const agentWording: TextRewrite["original"] = {
  body: "R3 flip audit: go with B per the train?",
  options: [{ description: "Per the train.", label: "Ship" }, { label: "Hold" }],
};

/** The card for `ask` under the keymap its keys register with, as the app draws it. */
export function keyedCard(ask: Ask) {
  return (
    <KeymapProvider>
      <AskCard ask={ask} initialThread={thread(ask)} />
    </KeymapProvider>
  );
}

/** The card drawn for the ask `id`, `openAsk`'s by default. */
export function card(id = "ask-1") {
  return within(screen.getByTestId(`ask-${id}`));
}

export function thread(
  ask: Ask,
  answers: AskAnswer[] = ask.answer === null ? [] : [ask.answer]
): AskRead {
  return {
    answers,
    ask,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

/** A card `renderCard` drew: its view, the query client it reads through, and the way to draw
 *  the next ask in its place. */
export interface DrawnCard {
  readonly queryClient: QueryClient;
  readonly rerender: (next: ReactNode) => void;
  readonly view: RenderResult;
}

export function renderCard(
  node: ReactNode,
  queryClient: QueryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  })
): DrawnCard {
  const drawn = (card: ReactNode) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>{card}</QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(drawn(node));
  return {
    queryClient,
    /** Draws `next` where the card was, as a host that draws one card for one ask after another
     *  does: the same card, with its state, rendered for the next ask. */
    rerender: (next: ReactNode) => view.rerender(drawn(next)),
    view,
  };
}
