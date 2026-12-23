import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { askThreadQuery, issueQuery } from "../../api/queries";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { answeredAsk as answeredQuestion, thread as askRead } from "./ask-card-fixture";
import { RowDismissContext } from "./DismissControl";
import { type DoneView, DoneViewContext } from "./DoneControls";
import { AnsweredCard, AnsweredPane } from "./DonePane";
import { answerEntry, answeredAsk, dismissedAskThread } from "./done-fixture";
import { cardIssue, installInboxApiMocks } from "./inbox-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

afterEach(() => cleanup());

const RELEASE_ISSUE = {
  ...cardIssue("CORE-1"),
  title: "Release train",
  status: "done",
  priority: 0,
} as const;

test("a failed ask read keeps the answered record and its page in the card", async () => {
  const read = spyOn(api, "getAsk").mockRejectedValue(new Error("access refused"));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AnsweredPane answered={answeredAsk([answerEntry()])} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const failure = await screen.findByText(/Could not load the ask: access refused/);
    const card = failure.closest("article");
    if (card === null) throw new Error("the failed read has no card");
    expect(within(card).getByRole("link", { name: "CORE-1 Release train" })).toBeInTheDocument();
    await userEvent.setup().click(within(card).getByRole("button", { name: "More" }));
    expect(within(card).getByRole("menuitem", { name: "Open page" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/asks/ask-1"
    );
    expect(screen.getByRole("region", { name: "Your answers and replies" })).toHaveTextContent(
      "Your answers and replies · 1"
    );
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("an answered ask keeps its issue-first card and the reader's answer record", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(askThreadQuery("ask-1").queryKey, askRead(answeredQuestion()));
  client.setQueryData(issueQuery(RELEASE_ISSUE.key).queryKey, RELEASE_ISSUE);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AnsweredPane answered={answeredAsk([answerEntry()])} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const pane = screen.getByTestId("inbox-pane");
    const head = pane.querySelector<HTMLElement>("[data-ask-card-head]");
    if (head === null) throw new Error("the answered ask has no card head");
    expect(head.closest("article")).not.toBeNull();
    expect(within(head).getByRole("link", { name: "CORE-1 Release train" })).toBeInTheDocument();
    expect(within(head).getByRole("button", { name: /Priority of CORE-1/ })).not.toHaveAttribute(
      "aria-disabled",
      "true"
    );
    const record = screen.getByRole("region", { name: "Your answers and replies" });
    expect(await within(record).findByText("Go now.")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a dismissed answered thread moves back to Inbox without losing its answer record", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(askThreadQuery("ask-1").queryKey, askRead(answeredQuestion()));
  client.setQueryData(issueQuery(RELEASE_ISSUE.key).queryKey, RELEASE_ISSUE);
  const dismiss = spyOn({ move: (_row: unknown) => {} }, "move");
  const thread = dismissedAskThread("ask-1", "2026-10-12T02:00:00Z");
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <RowDismissContext.Provider value={{ dismiss, pending: new Set(), show: "done" }}>
          <AnsweredPane answered={answeredAsk([answerEntry()], thread)} />
        </RowDismissContext.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const move = await screen.findByRole("button", { name: /Move to Inbox:/ });
    expect(move.closest("[data-ask-card-head]")).not.toBeNull();
    await userEvent.setup().click(move);
    expect(dismiss).toHaveBeenCalledWith({ id: "reply:ask-1", seen: { version: 3 } });
    const record = screen.getByRole("region", { name: "Your answers and replies" });
    expect(await within(record).findByText("Go now.")).toBeInTheDocument();
  } finally {
    view.unmount();
    dismiss.mockRestore();
  }
});

/** Draws the drawer's card of an answered ask whose thread the reader dismissed, in Done, with
 *  the ask's card read when `askRead` says so and Done's view when `view` is given. */
function drawDrawerCard({ read, view }: { read: boolean; view?: DoneView }) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  if (read) client.setQueryData(askThreadQuery("ask-1").queryKey, askRead(answeredQuestion()));
  client.setQueryData(issueQuery(RELEASE_ISSUE.key).queryKey, RELEASE_ISSUE);
  const answered = answeredAsk(
    [answerEntry()],
    dismissedAskThread("ask-1", "2026-10-12T02:00:00Z")
  );
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <RowDismissContext.Provider value={{ dismiss: () => {}, pending: new Set(), show: "done" }}>
          <DoneViewContext.Provider value={view}>
            <AnsweredCard answered={answered} />
          </DoneViewContext.Provider>
        </RowDismissContext.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** The card's one Move to Inbox stands under its thread with Open and Mark read, never in the
 *  card's head. */
function expectOneMoveBesideOpenAndMarkRead(): void {
  const moves = screen.getAllByRole("button", { name: /^Move to Inbox:/ });
  expect(moves).toHaveLength(1);
  const [move] = moves;
  expect(move.closest("[data-ask-card-head]")).toBeNull();
  const controls = move.parentElement as HTMLElement;
  expect(within(controls).getByRole("link", { name: "Open" })).toHaveAttribute(
    "href",
    "/issues/CORE-1/asks/ask-1"
  );
  expect(within(controls).getByRole("button", { name: "Mark read" })).toBeInTheDocument();
}

// The drawer's card of an answered ask whose thread is dismissed draws its thread with the ask's
// card head, and under it the thread card's controls. Move to Inbox is one of those controls,
// so the head draws none: one Move to Inbox, beside Open and Mark read.
test("the drawer's card of a dismissed answered thread draws one Move to Inbox, beside Open and Mark read", async () => {
  const view = drawDrawerCard({ read: true });
  try {
    const body = await screen.findByTestId("inbox-thread-ask");
    expect(body.querySelector('[data-inbox-thread="ask-1"] [data-ask-card-head]')).not.toBeNull();
    const record = screen.getByRole("region", { name: "Your answers and replies" });
    expect(await within(record).findByText("Go now.")).toBeInTheDocument();
    expectOneMoveBesideOpenAndMarkRead();
  } finally {
    view.unmount();
  }
});

// While a Change answer is on, the drawer's card draws the ask's own card in place of the thread,
// and while the ask cannot be read, the thread says so. Neither loses the one Move to Inbox.
test("the drawer's card keeps one Move to Inbox while a change is on and while its ask cannot be read", async () => {
  const changing: DoneView = {
    changeAnswer: () => undefined,
    changeEnded: () => undefined,
    changeOpened: () => undefined,
    changeOwed: () => false,
    changing: { askId: "ask-1", open: true, press: 1, takeFocus: () => false },
    keepPlace: () => undefined,
    marks: { byEvent: new Map(), error: undefined, known: true },
  };
  const on = drawDrawerCard({ read: true, view: changing });
  try {
    await waitFor(() =>
      expect(document.querySelector('[data-answer-card="ask-1"]')).not.toBeNull()
    );
    expect(document.querySelector("[data-ask-card-head]")).not.toBeNull();
    expectOneMoveBesideOpenAndMarkRead();
  } finally {
    on.unmount();
  }
  const refused = spyOn(api, "getAsk").mockRejectedValue(new Error("access refused"));
  const failed = drawDrawerCard({ read: false });
  try {
    expect(await screen.findByText("Could not load this thread.")).toBeInTheDocument();
    expectOneMoveBesideOpenAndMarkRead();
  } finally {
    failed.unmount();
    refused.mockRestore();
  }
});
