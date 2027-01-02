import { afterEach, beforeEach, jest, type Mock, spyOn } from "bun:test";
import type { Ask, AskAnswer, AskRead, TextRewrite } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { graphNode } from "../../__tests__/graph-fixture";
import { api } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { AskCard } from "./AskCard";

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
    getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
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

export function openAsk(overrides: Partial<Ask> = {}): Ask {
  return answeredAsk({
    answer: null,
    options: [
      { description: "Go out today.", label: "Ship" },
      { description: "Wait a week.", label: "Hold" },
    ],
    question: "Ship the release today, or hold it a week for the migration?",
    state: "open",
    urgency: "blocking",
    waiting_on_person: "alice",
    ...overrides,
  });
}

export const rewrittenAt = "2026-10-08T00:05:00Z";

export const agentWording: TextRewrite["original"] = {
  body: "R3 flip audit: go with B per the train?",
  options: [{ description: "Per the train.", label: "Ship" }, { label: "Hold" }],
};

export function keyedCard(ask: Ask) {
  return (
    <KeymapProvider>
      <AskCard ask={ask} initialThread={thread(ask)} />
    </KeymapProvider>
  );
}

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
    rerender: (next: ReactNode) => view.rerender(drawn(next)),
    view,
  };
}
