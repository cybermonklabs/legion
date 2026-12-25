import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { draftFrame, END_FRAME, holdStreams } from "../../__tests__/held-streams";
import { api } from "../../api/client";
import type { Ask, AskRead, TextRewrite } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { AskCard } from "./AskCard";
import { installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";

installAskCardApiMocks();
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

const agentWording: TextRewrite["original"] = {
  body: "R3 flip audit: go with B per the train?",
  options: [{ description: "Per the train.", label: "Ship" }, { label: "Hold" }],
};

function keyedCard(ask: Ask) {
  return (
    <KeymapProvider>
      <AskCard ask={ask} initialThread={thread(ask)} />
    </KeymapProvider>
  );
}

function card(id = "ask-1") {
  return within(screen.getByTestId(`ask-${id}`));
}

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

    act(() => streams.reads[0]?.give(draftFrame(null)));
    expect(await card().findByText(ask.question)).toBeTruthy();
    act(() => streams.reads[0]?.give(draftFrame({ body: "Ship today?" })));
    expect(await card().findByText("Ship today?")).toBeTruthy();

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
    await afterFrameAndTasks();
    expect(card().getByText("Ship it today?")).toBeTruthy();

    act(() => {
      read.resolve(thread(rewritten));
      rerender(keyedCard(rewritten));
    });
    expect(await card().findByText(rewritten.question)).toBeTruthy();
    await afterFrameAndTasks();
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
    getAsk.mockResolvedValue(thread(stopped));
    const readsBefore = getAsk.mock.calls.length;
    act(() => streams.reads[0]?.give(END_FRAME));
    await waitFor(() => expect(getAsk.mock.calls.length).toBeGreaterThan(readsBefore));
    expect(getAsk.mock.calls.at(-1)?.[0]).toBe(ask.id);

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

test("a draft stream opens only for a run that a press on this page started", async () => {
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
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
    expect(streams.reads).toHaveLength(0);
    rerender(keyedCard(ended("2026-10-08T00:05:30Z")));
    await card().findByRole("button", { name: "Rewritten" });

    const readsBefore = getAsk.mock.calls.length;
    await press();
    await waitFor(() => expect(getAsk.mock.calls.length).toBeGreaterThan(readsBefore));
    await afterFrameAndTasks();
    expect(card().getByRole("status").textContent).toBe("Rewriting…");
    expect(streams.reads).toHaveLength(0);
    rerender(keyedCard(ended("2026-10-08T00:07:00Z")));
    await card().findByRole("button", { name: "Rewritten" });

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

test("every card of the ask on the page draws the draft of a run a press there started, from one stream", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const running: TextRewrite = {
    at: "2026-10-08T00:04:00Z",
    by: "person",
    original: agentWording,
    state: "rewriting",
  };
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue({
    ask_id: ask.id,
    rewrite: running,
    started: true,
  });
  const twoCards = (shown: Ask) => (
    <KeymapProvider>
      <AskCard ask={shown} initialThread={thread(shown)} />
      <AskCard ask={shown} initialThread={thread(shown)} />
    </KeymapProvider>
  );
  const streams = holdStreams();
  const { rerender, view } = renderCard(twoCards(ask));
  try {
    const pressed = screen.getAllByTestId(`ask-${ask.id}`)[0];
    if (pressed === undefined) throw new Error("the page draws no card of the ask");
    await within(pressed).findByRole("radio", { name: /^Ship/ });
    await user.click(within(pressed).getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite" }));
    rerender(twoCards({ ...ask, rewrite: running }));
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    act(() => streams.reads[0]?.give(draftFrame({ body: "Ship the release" })));
    for (const each of screen.getAllByTestId(`ask-${ask.id}`)) {
      expect(await within(each).findByText("Ship the release")).toBeTruthy();
    }
    expect(streams.reads).toHaveLength(1);
  } finally {
    view.unmount();
    streams.readStream.mockRestore();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

test("a draft's option descriptions show beside their labels while the Rewrite runs", async () => {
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
  const { view } = renderCard(keyedCard(ask));
  try {
    await card().findByRole("radio", { name: /^Ship/ });
    await user.click(screen.getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite" }));
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    act(() =>
      streams.reads[0]?.give(
        draftFrame({
          body: "Ship the release",
          options: [{ description: "Go out this afternoon.", label: "Ship" }],
        })
      )
    );
    expect(await card().findByRole("radio", { name: "Ship Go out this afternoon." })).toBeTruthy();
    act(() => streams.reads[0]?.give(draftFrame({ body: "Ship the release today" })));
    expect(await card().findByRole("radio", { name: "Ship Go out today." })).toBeTruthy();
  } finally {
    view.unmount();
    streams.readStream.mockRestore();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});
