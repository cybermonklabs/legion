import { beforeAll, expect, type Mock, mock, spyOn, test } from "bun:test";
import { useQuery } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { draftFrame, END_FRAME, holdStreams } from "../../__tests__/held-streams";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { useModelDraft } from "../../api/model-draft";
import { inboxKey } from "../../api/queries";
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
        `/api/v2/asks/${ask.id}/rewrites/stream?at=2026-10-08T00%3A04%3A00Z`,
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
    expect(questionDrawn).toStrictEqual([]);
  } finally {
    watch.disconnect();
    view.unmount();
    streams.readStream.mockRestore();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

test("a decision's card keeps the draft until its block's rewritten words land, and never draws the old ones again", async () => {
  const user = userEvent.setup();
  const ask = openAsk({
    block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
    block_id: "q1",
  });
  const textOf = (question: string) => {
    const markdown = `:::ask{#q1}\n${question}\n\n- Ship\n- Hold\n:::`;
    const to = new TextEncoder().encode(markdown).length;
    return {
      blocks: [
        {
          from: 0,
          id: "q1",
          references: { asks: 0, comments: 0 },
          to,
          token: "block-1",
          type: "ask",
        },
      ],
      markdown,
      token: "text-1",
      unsettled: false,
      version: 1,
    };
  };
  const getText = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue(textOf(ask.question));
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
  const oldWordsDrawn: number[] = [];
  const watch = new MutationObserver(() => {
    if (card().queryByText(ask.question) !== null) oldWordsDrawn.push(performance.now());
  });
  try {
    await card().findByRole("radio", { name: /^Ship/ });
    await waitFor(() => expect(getText).toHaveBeenCalled());
    await user.click(screen.getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite" }));
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    act(() => streams.reads[0]?.give(draftFrame({ body: "Ship it today?" })));
    expect(await card().findByText("Ship it today?")).toBeTruthy();
    await afterFrameAndTasks();
    watch.observe(screen.getByTestId(`ask-${ask.id}`), {
      characterData: true,
      childList: true,
      subtree: true,
    });

    const rewritten = openAsk({
      ...ask,
      question: "Ship it today, or hold it a week?",
      rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewritten" },
    });
    getText.mockResolvedValue(textOf(rewritten.question));
    getAsk.mockResolvedValue(thread(rewritten));
    act(() => streams.reads[0]?.give(END_FRAME));
    await afterFrameAndTasks();
    rerender(keyedCard(rewritten));
    expect(await card().findByText(rewritten.question)).toBeTruthy();
    await waitFor(() => expect(card().queryByText("Ship it today?")).not.toBeInTheDocument());
    await waitFor(() =>
      expect(
        screen.getByTestId(`ask-${ask.id}`).querySelector("[data-ask-question]")
      ).toHaveAttribute("data-ask-wording", "saved")
    );
    expect(card().getByText(rewritten.question)).toBeTruthy();
    expect(oldWordsDrawn).toStrictEqual([]);
  } finally {
    watch.disconnect();
    view.unmount();
    streams.readStream.mockRestore();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
    getText.mockRestore();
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
    const read = Promise.withResolvers<AskRead>();
    getAsk.mockReturnValue(read.promise);
    const readsBefore = getAsk.mock.calls.length;
    act(() => streams.reads[0]?.drop());
    expect(await card().findByText(ask.question)).toBeTruthy();
    expect(card().queryByText("Ship the rel")).not.toBeInTheDocument();
    expect(card().getByRole("status").textContent).toBe("Rewriting…");
    await waitFor(() => expect(getAsk.mock.calls.length).toBeGreaterThan(readsBefore));

    const rewritten = openAsk({
      question: "Ship it today, or hold it a week?",
      rewrite: {
        at: "2026-10-08T00:06:00Z",
        by: "person",
        original: agentWording,
        state: "rewritten",
      },
    });
    act(() => {
      read.resolve(thread(rewritten));
      rerender(keyedCard(rewritten));
    });
    expect(await card().findByText(rewritten.question)).toBeTruthy();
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
      `/api/v2/asks/${ask.id}/rewrites/stream?at=2026-10-08T00%3A08%3A00Z`,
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

test("a second accepted run keeps its draft while the first stream finishes on the same path", async () => {
  const path = "/api/v2/asks/ask-1/rewrites/stream";
  const firstRun = "2026-10-08T00:04:00Z";
  const secondRun = "2026-10-08T00:06:00Z";
  const firstRefresh = Promise.withResolvers<void>();
  const streams = holdStreams();

  function Reader({ run, id }: { run: string; id: string }) {
    const draft = useModelDraft<{ body: string }>(
      path,
      run === firstRun ? () => firstRefresh.promise : undefined,
      run
    );
    return <output data-testid={id}>{draft?.body ?? ""}</output>;
  }

  const cards = (second: boolean) => (
    <>
      <Reader id="old-run" run={firstRun} />
      {second ? <Reader id="new-run" run={secondRun} /> : null}
    </>
  );
  const { rerender, view } = renderCard(cards(false));
  try {
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    act(() => streams.reads[0]?.give(draftFrame({ body: "The first run's words" })));
    await waitFor(() =>
      expect(screen.getByTestId("old-run")).toHaveTextContent("The first run's words")
    );

    rerender(cards(true));
    await waitFor(
      () => {
        const opened = streams.reads.map((stream) => stream.path);
        if (opened.length !== 2 || opened.some((url) => url !== path)) {
          throw new Error(
            `Both accepted runs must open a stream on the same path. Opened: ${JSON.stringify(opened)}`
          );
        }
      },
      { timeout: 2_000 }
    );
    expect(screen.getByTestId("new-run")).toBeEmptyDOMElement();
    act(() => streams.reads[1]?.give(draftFrame({ body: "The second run's words" })));
    await waitFor(() =>
      expect(screen.getByTestId("new-run")).toHaveTextContent("The second run's words")
    );

    act(() => streams.reads[0]?.give(END_FRAME));
    expect(screen.getByTestId("old-run")).toHaveTextContent("The first run's words");
    firstRefresh.resolve();
    await waitFor(() => expect(screen.getByTestId("old-run")).toBeEmptyDOMElement());
    expect(screen.getByTestId("new-run")).toHaveTextContent("The second run's words");
    act(() => streams.reads[1]?.give(draftFrame({ body: "The second run continues" })));
    await waitFor(() =>
      expect(screen.getByTestId("new-run")).toHaveTextContent("The second run continues")
    );
  } finally {
    firstRefresh.resolve();
    view.unmount();
    streams.readStream.mockRestore();
  }
});

function ReadCard({ ask, readList }: { ask: Ask; readList: () => Promise<AskRead> }) {
  const read = useQuery({
    initialData: thread(ask),
    queryFn: readList,
    queryKey: inboxKey,
    staleTime: Number.POSITIVE_INFINITY,
  });
  return keyedCard(read.data.ask);
}

async function onABrokenRewrite(
  body: (held: {
    ask: Ask;
    getAsk: Mock<typeof api.getAsk>;
    readList: Mock<() => Promise<AskRead>>;
    rewriteAsk: Mock<typeof api.rewriteAsk>;
    streams: ReturnType<typeof holdStreams>;
    unmount: () => void;
    user: UserEvent;
  }) => Promise<void>
): Promise<void> {
  const ask = openAsk();
  const running: TextRewrite = {
    at: rewrittenAt,
    by: "person",
    original: agentWording,
    state: "rewriting",
  };
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread({ ...ask, rewrite: running }));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue({
    ask_id: ask.id,
    rewrite: running,
    started: true,
  });
  const readList = mock(() => api.getAsk(ask.id));
  const streams = holdStreams();
  try {
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      const { view } = renderCard(<ReadCard ask={ask} readList={readList} />);
      try {
        await card().findByRole("radio", { name: /^Ship/ });
        await user.click(screen.getByRole("button", { name: "More actions" }));
        await user.click(await screen.findByRole("menuitem", { name: "Rewrite" }));
        await waitFor(() => expect(streams.reads).toHaveLength(1));
        act(() => streams.reads[0]?.give(draftFrame({ body: "Ship the rel" })));
        expect(await card().findByText("Ship the rel")).toBeTruthy();
        await body({ ask, getAsk, readList, rewriteAsk, streams, unmount: view.unmount, user });
      } finally {
        view.unmount();
      }
    });
  } finally {
    streams.readStream.mockRestore();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
}

test('a rewrite whose stream breaks and then meets a route that is gone leaves "Rewriting…" once the server counts the run as stopped', async () => {
  await onABrokenRewrite(async ({ ask, getAsk, rewriteAsk, streams, user }) => {
    streams.readStream.mockRejectedValue(
      new ApiError(410, { code: "GONE", error: "Reload the page." })
    );
    act(() => streams.reads[0]?.drop());
    await tick(14_000);
    expect(card().getByRole("status").textContent).toBe("Rewriting…");

    getAsk.mockResolvedValue(
      thread({
        ...ask,
        rewrite: {
          at: "2026-10-08T00:05:20Z",
          by: "person",
          original: agentWording,
          reason: "the rewrite did not finish",
          state: "failed",
        },
      })
    );
    await tick(5_000);
    await user.click(card().getByRole("button", { name: "Rewrite failed" }));
    await waitFor(() => expect(rewriteAsk).toHaveBeenCalledTimes(2));
  });
});

test('a rewrite whose stream opens again and then says nothing leaves "Rewriting…" once the server counts the run as stopped', async () => {
  await onABrokenRewrite(async ({ ask, getAsk, streams }) => {
    act(() => streams.reads[0]?.drop());
    await tick(5_000);
    expect(streams.reads).toHaveLength(2);
    getAsk.mockResolvedValue(
      thread({
        ...ask,
        rewrite: {
          at: "2026-10-08T00:05:20Z",
          by: "person",
          original: agentWording,
          reason: "the rewrite did not finish",
          state: "failed",
        },
      })
    );
    await tick(15_000);
    expect(card().getByRole("button", { name: "Rewrite failed" })).toBeTruthy();
  });
});

test("a broken or silent stream reads the question alone while its run goes on, and the card's list once the question has changed", async () => {
  await onABrokenRewrite(async ({ ask, getAsk, readList, streams }) => {
    const [asked, listed] = [getAsk.mock.calls.length, readList.mock.calls.length];
    act(() => streams.reads[0]?.drop());
    await tick(5_000);
    expect(streams.reads).toHaveLength(2);
    expect(getAsk).toHaveBeenCalledTimes(asked + 1);
    await tick(15_000);
    expect(getAsk).toHaveBeenCalledTimes(asked + 2);
    expect(readList).toHaveBeenCalledTimes(listed);

    getAsk.mockResolvedValue(thread({ ...ask, state: "answered" }));
    await tick(15_000);
    expect(readList).toHaveBeenCalledTimes(listed + 1);
  });
});

test("a rewrite whose stream breaks while the run goes on draws the draft again, then the words", async () => {
  await onABrokenRewrite(async ({ ask, getAsk, streams }) => {
    act(() => streams.reads[0]?.drop());
    expect(await card().findByText(ask.question)).toBeTruthy();
    await tick(5_000);
    expect(streams.reads).toHaveLength(2);
    act(() => streams.reads[1]?.give(draftFrame({ body: "Ship the release" })));
    expect(await card().findByText("Ship the release")).toBeTruthy();
    expect(card().getByRole("status").textContent).toBe("Rewriting…");

    const rewritten = "Ship it today, or hold it a week?";
    getAsk.mockResolvedValue(
      thread({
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
    act(() => streams.reads[1]?.give(END_FRAME));
    expect(await card().findByText(rewritten)).toBeTruthy();
    expect(card().getByRole("button", { name: "Rewritten" })).toBeTruthy();
  });
});

test("a card that leaves the page after its rewrite's stream broke sends nothing more", async () => {
  await onABrokenRewrite(async ({ ask, getAsk, streams, unmount }) => {
    act(() => streams.reads[0]?.drop());
    expect(await card().findByText(ask.question)).toBeTruthy();
    unmount();
    const [opened, asked] = [streams.readStream.mock.calls.length, getAsk.mock.calls.length];
    await tick(60_000);
    expect(streams.readStream).toHaveBeenCalledTimes(opened);
    expect(getAsk).toHaveBeenCalledTimes(asked);
  });
});
