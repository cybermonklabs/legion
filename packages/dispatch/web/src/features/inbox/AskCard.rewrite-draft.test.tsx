import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { draftFrame, END_FRAME, holdStreams } from "../../__tests__/held-streams";
import { api } from "../../api/client";
import type { Ask, AskRead, TextRewrite } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { AskCard } from "./AskCard";
import { installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";

// The ask card while Rewrite runs: the model's draft drawn in place of the question from the
// rewrite's draft stream, and what the card draws when that stream ends, drops, or a next run
// starts.

installAskCardApiMocks();
// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(warmMarkdownRenderer);

function openAsk(overrides: Partial<Ask> = {}): Ask {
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

const rewrittenAt = "2026-10-08T00:05:00Z";

/** The ask the agent wrote, as Dispatch keeps it beside the rewrite. */
const agentWording: TextRewrite["original"] = {
  body: "R3 flip audit: go with B per the train?",
  options: [{ description: "Per the train.", label: "Ship" }, { label: "Hold" }],
};

/** The card for `ask` under the keymap its keys register with, as the app draws it. */
function keyedCard(ask: Ask) {
  return (
    <KeymapProvider>
      <AskCard ask={ask} initialThread={thread(ask)} />
    </KeymapProvider>
  );
}

/** The card drawn for the ask `id`, `openAsk`'s by default. */
function card(id = "ask-1") {
  return within(screen.getByTestId(`ask-${id}`));
}

/** Lets the turns after an act run, so what the card draws is what its settled reads and timers
 *  leave. */
async function turns(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  await act(() => promise);
}

// While the model writes the rewrite, the card draws the question so far in place of the
// question, and the options as they are, until the read carries the rewrite.
test("Rewrite draws the model's draft as the question while it runs, then the rewrite", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue({
    ask_id: ask.id,
    rewrite: {
      at: "2026-10-08T00:04:00Z",
      by: "person",
      original: agentWording,
      state: "rewriting",
    },
    started: true,
  });
  const streams = holdStreams();
  const { rerender, view } = renderCard(keyedCard(ask));
  try {
    await card().findByRole("radio", { name: /^Ship/ });
    await user.click(screen.getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite" }));
    await waitFor(() =>
      expect(streams.reads.map((read) => read.path)).toEqual([
        `/api/v1/asks/${ask.id}/rewrites/stream`,
      ])
    );
    act(() => streams.reads[0]?.give(draftFrame({ body: "Ship the release" })));
    expect(await card().findByText("Ship the release")).toBeTruthy();
    expect(card().queryByText(ask.question)).not.toBeInTheDocument();
    expect(card().getByRole("status").textContent).toBe("Rewriting…");
    expect(card().getByRole("radio", { name: "Ship Go out today." })).toBeTruthy();

    // A new try writes its draft again from nothing: the card draws the question as it is.
    act(() => streams.reads[0]?.give(draftFrame(null)));
    expect(await card().findByText(ask.question)).toBeTruthy();
    act(() => streams.reads[0]?.give(draftFrame({ body: "Ship today?" })));
    expect(await card().findByText("Ship today?")).toBeTruthy();

    // The stream's end reads the ask again, and the card keeps the draft while that read is out:
    // it goes from the draft to what a read says of how the run ended, here the host's.
    getAsk.mockReturnValue(Promise.withResolvers<AskRead>().promise);
    const readsBefore = getAsk.mock.calls.length;
    act(() => streams.reads[0]?.give(END_FRAME));
    await waitFor(() => expect(getAsk.mock.calls.length).toBeGreaterThan(readsBefore));
    await turns();
    expect(card().getByText("Ship today?")).toBeTruthy();
    expect(card().queryByText(ask.question)).not.toBeInTheDocument();
    const rewritten = "Ship it today, or hold it a week?";
    rerender(
      keyedCard({
        ...ask,
        question: rewritten,
        rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewritten" },
      })
    );
    expect(await card().findByText(rewritten)).toBeTruthy();
    expect(card().queryByText("Ship today?")).not.toBeInTheDocument();
    expect(streams.reads).toHaveLength(1);
  } finally {
    view.unmount();
    streams.readStream.mockRestore();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

// The read the end frame makes is the page's read of how the run ended: the card goes from the
// last draft to the rewrite as that read lands, and draws the agent's question at no moment
// between, though Dispatch sends the end frame before the page can read the rewritten ask.
test("the end frame keeps the draft until the read of the rewritten ask lands", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue({
    ask_id: ask.id,
    rewrite: {
      at: "2026-10-08T00:04:00Z",
      by: "person",
      original: agentWording,
      state: "rewriting",
    },
    started: true,
  });
  const streams = holdStreams();
  const { rerender, view } = renderCard(keyedCard(ask));
  const questionDrawn: number[] = [];
  const watch = new MutationObserver(() => {
    if (card().queryByText(ask.question) !== null) questionDrawn.push(performance.now());
  });
  try {
    await card().findByRole("radio", { name: /^Ship/ });
    await user.click(screen.getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite" }));
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    act(() => streams.reads[0]?.give(draftFrame({ body: "Ship it today?" })));
    expect(await card().findByText("Ship it today?")).toBeTruthy();
    const rewritten = openAsk({
      question: "Ship it today, or hold it a week?",
      rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewritten" },
    });
    const read = Promise.withResolvers<AskRead>();
    getAsk.mockReturnValue(read.promise);
    watch.observe(screen.getByTestId(`ask-${ask.id}`), {
      characterData: true,
      childList: true,
      subtree: true,
    });
    const readsBefore = getAsk.mock.calls.length;
    act(() => streams.reads[0]?.give(END_FRAME));
    await waitFor(() => expect(getAsk.mock.calls.length).toBeGreaterThan(readsBefore));
    await turns();
    expect(card().getByText("Ship it today?")).toBeTruthy();

    // The read lands, and the host draws what it says.
    act(() => {
      read.resolve(thread(rewritten));
      rerender(keyedCard(rewritten));
    });
    expect(await card().findByText(rewritten.question)).toBeTruthy();
    await turns();
    expect(card().queryByText("Ship it today?")).not.toBeInTheDocument();
    expect(questionDrawn).toEqual([]);
  } finally {
    watch.disconnect();
    view.unmount();
    streams.readStream.mockRestore();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

// A stream that goes before its end leaves no draft, so the card never draws a draft as the final
// wording: it draws the read's.
test("a draft whose stream drops leaves the card on the ask's read until the read carries the rewrite", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue({
    ask_id: ask.id,
    rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewriting" },
    started: true,
  });
  const streams = holdStreams();
  const { rerender, view } = renderCard(keyedCard(ask));
  try {
    await card().findByRole("radio", { name: /^Ship/ });
    await user.click(screen.getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite" }));
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    act(() => streams.reads[0]?.give(draftFrame({ body: "Ship the rel" })));
    expect(await card().findByText("Ship the rel")).toBeTruthy();
    act(() => streams.reads[0]?.drop());
    expect(await card().findByText(ask.question)).toBeTruthy();
    expect(card().queryByText("Ship the rel")).not.toBeInTheDocument();
    expect(card().getByRole("status").textContent).toBe("Rewriting…");

    const rewritten = "Ship it today, or hold it a week?";
    rerender(
      keyedCard({
        ...ask,
        question: rewritten,
        rewrite: {
          at: "2026-10-08T00:06:00Z",
          by: "person",
          original: agentWording,
          state: "rewritten",
        },
      })
    );
    expect(await card().findByText(rewritten)).toBeTruthy();
  } finally {
    view.unmount();
    streams.readStream.mockRestore();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

// Every run of one ask reads the same draft stream, and a run's last draft is its whole reply,
// a refused one too. The next press, after a refused rewrite or after one that applied, draws none
// of the run before's draft: the card draws the question as the read holds it until the new run's
// own first words.
test("the next press of Rewrite draws none of the run before's draft", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const runFrom = (at: string) => ({
    ask_id: ask.id,
    rewrite: { at, by: "person" as const, original: agentWording, state: "rewriting" as const },
    started: true,
  });
  const rewriteAsk = spyOn(api, "rewriteAsk")
    .mockResolvedValueOnce(runFrom("2026-10-08T00:04:00Z"))
    .mockResolvedValueOnce(runFrom("2026-10-08T00:06:00Z"))
    .mockResolvedValueOnce(runFrom("2026-10-08T00:08:00Z"));
  const streams = holdStreams();
  const { rerender, view } = renderCard(keyedCard(ask));
  const press = async () => {
    await user.click(screen.getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite" }));
  };
  const refused = "Ship it now, and the migration waits";
  try {
    await card().findByRole("radio", { name: /^Ship/ });
    await press();
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    act(() => streams.reads[0]?.give(draftFrame({ body: refused })));
    expect(await card().findByText(refused)).toBeTruthy();
    act(() => streams.reads[0]?.give(END_FRAME));
    rerender(
      keyedCard({
        ...ask,
        rewrite: {
          at: rewrittenAt,
          by: "person",
          original: agentWording,
          reason: "the rewrite drops the option Hold",
          state: "failed",
        },
      })
    );
    expect(await card().findByRole("button", { name: "Rewrite failed" })).toBeTruthy();
    expect(card().getByText(ask.question)).toBeTruthy();

    // The press after the refused rewrite draws the question, never the refused words.
    await press();
    await waitFor(() => expect(streams.reads).toHaveLength(2));
    expect(card().getByRole("status").textContent).toBe("Rewriting…");
    expect(card().queryByText(refused)).not.toBeInTheDocument();
    expect(card().getByText(ask.question)).toBeTruthy();
    act(() => streams.reads[1]?.give(draftFrame({ body: "Ship today?" })));
    expect(await card().findByText("Ship today?")).toBeTruthy();
    act(() => streams.reads[1]?.give(END_FRAME));
    const rewritten = "Ship it today, or hold it a week?";
    rerender(
      keyedCard({
        ...ask,
        question: rewritten,
        rewrite: {
          at: "2026-10-08T00:07:00Z",
          by: "person",
          original: agentWording,
          state: "rewritten",
        },
      })
    );
    expect(await card().findByText(rewritten)).toBeTruthy();

    // The press after the rewrite applied draws the rewrite, never the run before's last draft.
    await press();
    await waitFor(() => expect(streams.reads).toHaveLength(3));
    expect(card().getByRole("status").textContent).toBe("Rewriting…");
    expect(card().queryByText("Ship today?")).not.toBeInTheDocument();
    expect(card().getByText(rewritten)).toBeTruthy();
  } finally {
    view.unmount();
    streams.readStream.mockRestore();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

// A run whose process stopped, at a deploy's shutdown or in a crash, sends no event: its stream
// ends once its heartbeat lapses. The end reads the ask again, which says the run did not finish,
// so the run's last draft does not stay on the card in place of the question.
test("a draft stream that ends while the read still says rewriting reads the ask again", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const stopped = openAsk({
    rewrite: {
      at: "2026-10-08T00:05:20Z",
      by: "person",
      original: agentWording,
      reason: "the rewrite did not finish",
      state: "failed",
    },
  });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue({
    ask_id: ask.id,
    rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewriting" },
    started: true,
  });
  const streams = holdStreams();
  const { rerender, view } = renderCard(keyedCard(ask));
  try {
    await card().findByRole("radio", { name: /^Ship/ });
    await user.click(screen.getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite" }));
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    act(() => streams.reads[0]?.give(draftFrame({ body: "Ship the rel" })));
    expect(await card().findByText("Ship the rel")).toBeTruthy();
    // The read the end makes answers that the run did not finish.
    getAsk.mockResolvedValue(thread(stopped));
    const readsBefore = getAsk.mock.calls.length;
    act(() => streams.reads[0]?.give(END_FRAME));
    await waitFor(() => expect(getAsk.mock.calls.length).toBeGreaterThan(readsBefore));
    expect(getAsk.mock.calls.at(-1)?.[0]).toBe(ask.id);

    // The host draws what the read answered: the agent's question, and why the rewrite failed.
    rerender(keyedCard(stopped));
    expect(await card().findByRole("button", { name: "Rewrite failed" })).toBeTruthy();
    expect(card().queryByText("Ship the rel")).not.toBeInTheDocument();
    expect(card().getByText(ask.question)).toBeTruthy();
  } finally {
    view.unmount();
    streams.readStream.mockRestore();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

// The stream ends at its time limit while the run still goes on, or once another person's new
// run took the row before the read the end makes returns: that read still says a rewrite runs.
// Once that read has landed the draft goes all the same, so a run's draft never outlives the run:
// the card draws the question as the read holds it.
test("the end frame drops the draft though the ask's read still says a rewrite runs", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const running: TextRewrite = {
    at: rewrittenAt,
    by: "person",
    original: agentWording,
    state: "rewriting",
  };
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue({
    ask_id: ask.id,
    rewrite: running,
    started: true,
  });
  const streams = holdStreams();
  const { view } = renderCard(keyedCard(ask));
  try {
    await card().findByRole("radio", { name: /^Ship/ });
    await user.click(screen.getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite" }));
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    act(() => streams.reads[0]?.give(draftFrame({ body: "Ship the rel" })));
    expect(await card().findByText("Ship the rel")).toBeTruthy();
    getAsk.mockResolvedValue(thread({ ...ask, rewrite: running }));
    const readsBefore = getAsk.mock.calls.length;
    act(() => streams.reads[0]?.give(END_FRAME));
    await waitFor(() => expect(getAsk.mock.calls.length).toBeGreaterThan(readsBefore));
    expect(await card().findByText(ask.question)).toBeTruthy();
    expect(card().queryByText("Ship the rel")).not.toBeInTheDocument();
    expect(card().getByRole("status").textContent).toBe("Rewriting…");
  } finally {
    view.unmount();
    streams.readStream.mockRestore();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

// Dispatch sends a run's draft to the person whose press started it alone: to anyone else its
// stream sends nothing but its end, after watching the run until it ends. So the card opens a
// draft stream only for a run its own press started: none for a run its read shows, on a page
// drawn while the run goes on, and none for one its press found already running.
test("only a run the card's own press started opens a draft stream", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const run = (at: string, started: boolean) => ({
    ask_id: ask.id,
    rewrite: { at, by: "person" as const, original: agentWording, state: "rewriting" as const },
    started,
  });
  const rewriteAsk = spyOn(api, "rewriteAsk")
    .mockResolvedValueOnce(run("2026-10-08T00:06:00Z", false))
    .mockResolvedValueOnce(run("2026-10-08T00:08:00Z", true));
  const ended = (at: string): Ask => ({
    ...ask,
    rewrite: { at, by: "person", original: agentWording, state: "rewritten" },
  });
  const press = async () => {
    await user.click(screen.getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite" }));
  };
  const streams = holdStreams();
  const { rerender, view } = renderCard(
    keyedCard({
      ...ask,
      rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewriting" },
    })
  );
  try {
    // A run the read shows, on a page drawn while it goes on.
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
    expect(streams.reads).toHaveLength(0);
    rerender(keyedCard(ended("2026-10-08T00:05:30Z")));
    await card().findByRole("button", { name: "Rewritten" });

    // A run the press found already running: another person's, which the read did not carry yet.
    const readsBefore = getAsk.mock.calls.length;
    await press();
    await waitFor(() => expect(getAsk.mock.calls.length).toBeGreaterThan(readsBefore));
    // The press's landing draws in the turns after its read again: the count waits them out.
    const { promise: landed, resolve: land } = Promise.withResolvers<void>();
    setTimeout(land, 0);
    await act(() => landed);
    expect(card().getByRole("status").textContent).toBe("Rewriting…");
    expect(streams.reads).toHaveLength(0);
    rerender(keyedCard(ended("2026-10-08T00:07:00Z")));
    await card().findByRole("button", { name: "Rewritten" });

    // The run the card's own press started: its one stream, which draws the draft.
    await press();
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    act(() => streams.reads[0]?.give(draftFrame({ body: "Ship the rel" })));
    expect(await card().findByText("Ship the rel")).toBeTruthy();
    expect(streams.reads.map((read) => read.path)).toEqual([
      `/api/v1/asks/${ask.id}/rewrites/stream`,
    ]);
  } finally {
    view.unmount();
    streams.readStream.mockRestore();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});
