import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { answeredAsk as answeredQuestion, thread as askRead } from "./ask-card-fixture";
import { answerEntry, answeredAsk, dismissedAskThread } from "./done-fixture";
import { AnsweredPane } from "./DonePane";
import { RowDismissContext } from "./DismissControl";
import { installInboxApiMocks } from "./inbox-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

afterEach(() => cleanup());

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
    fireEvent.click(within(card).getByRole("button", { name: "More" }));
    expect(within(card).getByRole("link", { name: "Open page" })).toHaveAttribute("href", "/issues/CORE-1/asks/ask-1");
    expect(screen.getByRole("region", { name: "Your answers and replies" })).toHaveTextContent("Your answers and replies · 1");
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
  client.setQueryData(["ask-thread", "ask-1"], askRead(answeredQuestion()));
  client.setQueryData(["issue", "CORE-1"], {
    key: "CORE-1", title: "Release train", status: "done", priority: 0,
  });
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
    expect(within(head).getByRole("button", { name: /Priority of CORE-1/ })).not.toHaveAttribute("aria-disabled", "true");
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
  client.setQueryData(["ask-thread", "ask-1"], askRead(answeredQuestion()));
  client.setQueryData(["issue", "CORE-1"], {
    key: "CORE-1", title: "Release train", status: "done", priority: 0,
  });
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
    fireEvent.click(move);
    expect(dismiss).toHaveBeenCalledWith({ id: "reply:ask-1", seen: { version: 3 } });
    const record = screen.getByRole("region", { name: "Your answers and replies" });
    expect(await within(record).findByText("Go now.")).toBeInTheDocument();
  } finally {
    view.unmount();
    dismiss.mockRestore();
  }
});
