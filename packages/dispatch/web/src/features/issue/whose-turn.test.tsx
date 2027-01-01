import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { details } from "../../__tests__/issue-picks";
import { api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import type { Ask, IssueDetails } from "../../api/types";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { idlePriorityWrite, mockHeaderReads } from "./header-fixture";
import { IssueHeader } from "./IssueHeader";
import { stateForIssue } from "./pins";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: (() => void)[] = [];

afterEach(() => {
  cleanup();
  for (const restore of restores.splice(0)) restore();
});

function askOf(id: string, person: string): NonNullable<IssueDetails["open_asks"]>[number] {
  const ask: Ask = {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-09-10T00:00:00Z",
    edited_at: null,
    id,
    issue_key: details.key,
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [],
    question: "Should this ship?",
    state: "open",
    urgency: "med",
    waiting_on: "human",
    waiting_on_person: person,
  };
  return { ...ask, last_reply: null };
}

function Header(): ReactNode {
  const issue = useQuery({ ...issueQuery(details.key), staleTime: Infinity }).data;
  if (issue === undefined) return null;
  return (
    <IssueHeader
      documentArtifact={undefined}
      documentPageVersion={undefined}
      isClosed={false}
      issue={issue}
      priorityWrite={idlePriorityWrite}
      state={stateForIssue(undefined, issue.key)}
    />
  );
}

function renderHeader(asks: NonNullable<IssueDetails["open_asks"]>): QueryClient {
  const drawn: IssueDetails = { ...details, open_asks: asks };
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  client.setQueryData(issueQuery(details.key).queryKey, drawn);
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  restores.push(mockHeaderReads(asks), () => subscribers.mockRestore());
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <main>
            <Header />
          </main>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return client;
}

test("today's header counts as waiting on you only what waits on its reader", async () => {
  renderHeader([askOf("ask-alice", "alice"), askOf("ask-bob", "bob")]);
  await waitFor(() =>
    expect(screen.getByTestId("issue-whose-turn").textContent).toBe("Waiting on you (1)")
  );
});

test("today's header says nothing waits on its reader when a question waits on another person", async () => {
  const client = renderHeader([askOf("ask-bob", "bob")]);
  await screen.findByRole("heading", { level: 1, name: details.title });
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(screen.queryByTestId("issue-whose-turn")).toBeNull();
});
