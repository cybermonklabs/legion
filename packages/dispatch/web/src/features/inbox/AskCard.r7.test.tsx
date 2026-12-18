import { beforeAll, expect, spyOn, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: a paste of a file, which user-event's paste does not carry
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { draftFrame, END_FRAME, holdStreams } from "../../__tests__/held-streams";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerAskAnswers, answerIssueComments } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import type {
  AnswerAskInput,
  Ask,
  Comment,
  CreateCommentInput,
  TextRewrite,
} from "../../api/types";
import { DashboardAskBody } from "../dashboard/DashboardAskBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap } from "../shell/keymap";
import { quotableSelection } from "../threads/quote-reply";
import { AskCard } from "./AskCard";
import { answeredAsk, installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";
import { selectWordsOf } from "./inbox-fixture";

// The ask card's controls and layout: one split button whose menu holds the card's other
// actions in three groups with their keys, the rewrite's one badge, whose turn it is only where
// it is not the reader's, the line that names who handed the question on, and no urgency or
// Asked-of label.

installAskCardApiMocks();
// The card draws a question's text and its options through the Markdown engine, a module loaded
// on first use (`markdown-engine.ts`), and an option's name is empty until it has loaded. Rows
// here wait for something else (a badge, a test id) and then read an option by its name, which
// passes only where an earlier row of the file loaded the engine: alone, or first in the random
// order, the read can come before the load. So the engine is loaded before the rows begin.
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

function approvalAsk(): Ask {
  return openAsk({
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve spec.md (version 4)?",
  });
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

/** Opens the card's menu and answers its groups: each the labels and keys of its items. */
async function menuGroups(user: UserEvent): Promise<{ key: string | null; label: string }[][]> {
  await user.click(screen.getByRole("button", { name: "More actions" }));
  const menu = await screen.findByRole("menu", { name: "More actions" });
  return Array.from(menu.querySelectorAll("[data-ask-menu] > div"), (group) =>
    Array.from(group.querySelectorAll<HTMLElement>("[role=menuitem]"), (item) => ({
      key: item.getAttribute("aria-keyshortcuts"),
      label: item.querySelector("span")?.textContent ?? "",
    }))
  );
}

// On a question with options the action itself asks back while no option is picked, so the menu
// holds no Ask back, and holds it once an option is picked; on one with no options it is there
// from the start, with its key.
test("an open question's menu holds its other actions in three groups, each with its key, and Ask back only where the action reads Answer", async () => {
  const user = userEvent.setup();
  const { view } = renderCard(keyedCard(openAsk()));
  try {
    await screen.findByRole("radio", { name: /^Ship/ });
    expect(await menuGroups(user)).toEqual([
      [
        { key: "r", label: "Rewrite" },
        { key: "Shift+R", label: "Rewrite with instructions…" },
        { key: "a", label: "Hand this question to…" },
      ],
      [{ key: "n", label: "Decline to answer" }],
      [{ key: "d", label: "Define selected words" }],
    ]);
    // Once an option is picked the action reads Answer, and the menu offers Ask back.
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("radio", { name: /^Ship/ }));
    expect((await menuGroups(user)).flat()).toContainEqual({ key: "b", label: "Ask back" });
    // Define acts on words selected in the question, and none are.
    expect(screen.getByRole("menuitem", { name: "Define selected words" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
  } finally {
    view.unmount();
  }
  const free = renderCard(keyedCard(openAsk({ options: [] })));
  try {
    await screen.findByRole("button", { name: "Answer" });
    expect(await menuGroups(user)).toEqual([
      [
        { key: "r", label: "Rewrite" },
        { key: "Shift+R", label: "Rewrite with instructions…" },
        { key: "b", label: "Ask back" },
        { key: "a", label: "Hand this question to…" },
      ],
      [{ key: "n", label: "Decline to answer" }],
      [{ key: "d", label: "Define selected words" }],
    ]);
  } finally {
    free.view.unmount();
  }
});

// `b` sends what the box holds as a question back on every open ask, at once, and never changes
// the action: over a picked option it stays Answer.
test("`b` sends the box as a question back over a picked option, and leaves the action Answer", async () => {
  const user = userEvent.setup();
  const posted = answerIssueComments().mockImplementation(
    () => Promise.withResolvers<Comment>().promise
  );
  const { view } = renderCard(keyedCard(openAsk()));
  try {
    const ship = await card().findByRole("radio", { name: /^Ship/ });
    expect(card().getByRole("button", { name: "Ask back" })).toBeTruthy();
    await user.click(ship);
    expect(card().getByRole("button", { name: "Answer" })).toBeTruthy();
    const box = card().getByLabelText("Your answer");
    await user.click(box);
    await user.paste("Can we wait for the freeze?");
    act(() => ship.focus());
    await user.keyboard("b");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    expect(posted.mock.calls[0]?.[1]).toEqual({
      ask_id: "ask-1",
      body: "Can we wait for the freeze?",
    });
    expect(card().getByRole("button", { name: "Answer" })).toBeTruthy();
    expect(card().queryByRole("button", { name: "Ask back" })).toBe(null);
  } finally {
    view.unmount();
  }
});

// With an empty box `b` refuses as the action's Ask back does, says why under the box, and sends
// nothing.
test("`b` over an empty box refuses and sends nothing", async () => {
  const user = userEvent.setup();
  const posted = answerIssueComments();
  const { view } = renderCard(keyedCard(openAsk({ options: [] })));
  try {
    const ship = await card().findByRole("button", { name: "Answer" });
    act(() => ship.focus());
    await user.keyboard("b");
    expect(card().getByText("Write something first.")).toBeTruthy();
    expect(posted).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

// An anchored ask's quote and its document's name are the document's words, not the ask's: a
// selection of them offers no Define - the menu's item is refused as with nothing selected, `d`
// defines nothing and the selection bar offers Quote reply alone - and `q` still quotes them into
// the answer box. Words of the question are defined as on any open ask.
test("a selection of an anchored ask's quote offers no Define, and q still quotes it", async () => {
  const user = userEvent.setup();
  const defineWords = spyOn(api, "defineWords").mockImplementation(() => new Promise(() => {}));
  const ask: Ask = {
    ...openAsk({
      anchor: {
        artifact_id: "artifact-design",
        block_id: "section-1",
        mark_id: "mark-1",
        orphaned: false,
        quote: "The chosen passage.",
        version: 1,
      },
    }),
    anchor_artifact: {
      name: "Design notes",
      primary: false,
      project: "CORE",
      slug: "design-notes",
    },
  };
  const { view } = renderCard(keyedCard(ask));
  try {
    await screen.findByRole("radio", { name: /^Ship/ });
    const chevron = screen.getByRole("button", { name: "More actions" });
    const defineItem = () => screen.getByRole("menuitem", { name: "Define selected words" });
    const anchor = view.container.querySelector("[data-ask-anchor]");
    const quote = anchor?.querySelector("blockquote");
    const documentLink = anchor?.querySelector("a");
    if (quote == null || documentLink == null) throw new Error("the card drew no anchor");
    expect(quote.textContent).toBe("The chosen passage.");
    expect(documentLink.textContent).toBe("Design notes");
    for (const anchorWords of [quote, documentLink]) {
      act(() => chevron.focus());
      selectWordsOf(anchorWords);
      await user.click(chevron);
      expect(defineItem()).toHaveAttribute("aria-disabled", "true");
      await user.keyboard("{Escape}");
      await user.keyboard("d");
      expect(quotableSelection()).not.toBeNull();
      expect(quotableSelection()?.define).toBeUndefined();
    }
    expect(defineWords).not.toHaveBeenCalled();
    expect(document.querySelector("[data-define-popover]")).toBeNull();

    // Quote reply takes the quote.
    act(() => chevron.focus());
    selectWordsOf(quote);
    await user.keyboard("q");
    expect(card().getByRole("textbox", { name: "Ask a question back" })).toHaveValue(
      "> The chosen passage.\n\n"
    );

    // The question's words are the ask's own: the menu, the bar and `d` define them.
    act(() => chevron.focus());
    selectWordsOf(screen.getByText(ask.question));
    await user.click(chevron);
    expect(defineItem()).toHaveAttribute("aria-disabled", "false");
    await user.keyboard("{Escape}");
    expect(quotableSelection()?.define).toBeDefined();
    await user.keyboard("d");
    expect(defineWords.mock.calls.map(([input]) => input)).toEqual([
      { ask_id: ask.id, words: [ask.question] },
    ]);
  } finally {
    view.unmount();
    window.getSelection()?.removeAllRanges();
    defineWords.mockRestore();
  }
});

test("selecting words in an anchored ask's quote keeps ask-card Define inactive while Quote reply stays active", async () => {
  const ask: Ask = {
    ...openAsk({
      anchor: {
        artifact_id: "artifact-design",
        block_id: "section-1",
        mark_id: "mark-1",
        orphaned: false,
        quote: "The chosen passage.",
        version: 1,
      },
    }),
    anchor_artifact: {
      name: "Design notes",
      primary: false,
      project: "CORE",
      slug: "design-notes",
    },
  };
  const { view } = renderCard(keyedCard(ask));
  try {
    await screen.findByRole("radio", { name: /^Ship/ });
    const chevron = screen.getByRole("button", { name: "More actions" });
    const anchor = view.container.querySelector("[data-ask-anchor]");
    const quote = anchor?.querySelector("blockquote");
    const documentLink = anchor?.querySelector("a");
    if (quote == null || documentLink == null) throw new Error("the card drew no anchor");

    const askBinding = (id: string) =>
      appKeymap.describe().find((entry) => entry.scope === "ask" && entry.id === id);
    const askPaletteLabels = () =>
      appKeymap
        .actions()
        .filter((action) => action.scope === "ask")
        .map((action) => action.label);

    for (const anchorWords of [quote, documentLink]) {
      act(() => chevron.focus());
      selectWordsOf(anchorWords);
      expect(askBinding("define")?.enabled).toBe(false);
      expect(askBinding("quote-reply")?.enabled).toBe(true);
      expect(askPaletteLabels()).not.toContain("Define selected words");
      expect(appKeymap.effectOf(new KeyboardEvent("keydown", { key: "d" }))).toBeUndefined();
    }

    act(() => chevron.focus());
    selectWordsOf(screen.getByText(ask.question));
    expect(askBinding("define")?.enabled).toBe(true);
    expect(askBinding("quote-reply")?.enabled).toBe(true);
    expect(askPaletteLabels()).toContain("Define selected words");
    expect(appKeymap.effectOf(new KeyboardEvent("keydown", { key: "d" }))).toBe("moves nothing");
  } finally {
    view.unmount();
    window.getSelection()?.removeAllRanges();
  }
});

test("an approval request's menu is shorter: it is not rewritten and cannot be declined, and its action asks back", async () => {
  const user = userEvent.setup();
  const { view } = renderCard(keyedCard(approvalAsk()));
  try {
    await screen.findByRole("radio", { name: "Approve" });
    expect(card().getByRole("button", { name: "Ask back" })).toBeTruthy();
    expect(await menuGroups(user)).toEqual([
      [{ key: "a", label: "Hand this question to…" }],
      [{ key: "d", label: "Define selected words" }],
    ]);
  } finally {
    view.unmount();
  }
});

test("the card draws no urgency label, no Asked-of label and no Decline button of its own", async () => {
  const { view } = renderCard(
    keyedCard(openAsk({ asked_of: "alice", waiting_on_person: "alice" }))
  );
  try {
    await card().findByRole("radio", { name: /^Ship/ });
    // The card's edge and its name keep the urgency (a decision block's header names it in
    // words, `AskBlockCard.test.tsx`).
    expect(screen.getByRole("article", { name: "Urgency: Blocking" })).toBeTruthy();
    expect(card().queryByText(/^blocking$/i)).not.toBeInTheDocument();
    expect(card().queryByText(/Asked of/)).not.toBeInTheDocument();
    expect(card().queryByRole("button", { name: "Decline to answer" })).not.toBeInTheDocument();
    // The reader's own question is waiting on them wherever it is drawn, so the card says
    // nothing of whose turn it is.
    expect(card().queryByText(/Waiting on/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a question handed on names whose turn it is and who handed it on, and when", async () => {
  const { view } = renderCard(
    keyedCard(
      openAsk({
        asked_of: "bob",
        asked_of_at: "2026-10-08T00:10:00Z",
        asked_of_by: "dana",
        waiting_on_person: "bob",
      })
    )
  );
  try {
    const turn = await screen.findByTestId("turn-ask-1");
    expect(turn.textContent).toBe("Waiting on bob,");
    const handedOn = view.container.querySelector("[data-ask-handed-on]");
    expect(handedOn?.textContent).toMatch(/^handed on by dana /);
    expect(handedOn?.querySelector("time")).not.toBeNull();
  } finally {
    view.unmount();
  }
});

test("Rewrite reads Rewriting… at once, then Rewritten, and the badge or w shows the original in place", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  // The press reads the ask's thread again once it settles.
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
  const { rerender, view } = renderCard(keyedCard(ask));
  try {
    await card().findByRole("radio", { name: /^Ship/ });
    await user.click(screen.getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite" }));
    expect(rewriteAsk).toHaveBeenCalledWith(ask.id, keyedAttempt);
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");

    // The rewrite's `ask.edited` refreshes the ask's read, which carries the rewrite in place.
    rerender(
      keyedCard({
        ...ask,
        rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewritten" },
      })
    );
    const badge = await card().findByRole("button", { name: "Rewritten" });
    expect(card().getByText(ask.question)).toBeTruthy();
    // The card says nothing else of the rewrite: not who asked for it, nor why.
    expect(card().queryByText(/at your request|before it reached you/)).not.toBeInTheDocument();

    await user.click(badge);
    expect(card().getByRole("button", { name: "Original" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    expect(card().getByText(agentWording.body)).toBeTruthy();
    expect(card().queryByText(ask.question)).not.toBeInTheDocument();
    // An option keeps its label and shows the description the agent wrote, or none.
    expect(card().getByRole("radio", { name: "Ship Per the train." })).toBeTruthy();
    expect(card().getByRole("radio", { name: "Hold" })).toBeTruthy();

    // `w`, with the card in hand, shows the rewrite again.
    act(() => card().getByRole("radio", { name: "Ship Per the train." }).focus());
    await user.keyboard("w");
    expect(await card().findByRole("button", { name: "Rewritten" })).toBeTruthy();
    expect(card().getByText(ask.question)).toBeTruthy();
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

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

    // The stream's end keeps the last draft until the read says how the run ended.
    act(() => streams.reads[0]?.give(END_FRAME));
    expect(card().getByText("Ship today?")).toBeTruthy();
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

// A page loaded while a rewrite runs reads its draft too. A stream that goes before its end leaves
// no draft, so the card never draws a draft as the final wording: it draws the read's.
test("a draft whose stream drops leaves the card on the ask's read until the read carries the rewrite", async () => {
  const ask = openAsk({
    rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewriting" },
  });
  const streams = holdStreams();
  const { rerender, view } = renderCard(keyedCard(ask));
  try {
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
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
  const ask = openAsk({
    rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewriting" },
  });
  const stopped = openAsk({
    rewrite: {
      at: "2026-10-08T00:05:20Z",
      by: "person",
      original: agentWording,
      reason: "the rewrite did not finish",
      state: "failed",
    },
  });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(stopped));
  const streams = holdStreams();
  const { rerender, view } = renderCard(keyedCard(ask));
  try {
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    act(() => streams.reads[0]?.give(draftFrame({ body: "Ship the rel" })));
    expect(await card().findByText("Ship the rel")).toBeTruthy();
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
    getAsk.mockRestore();
  }
});

// A page loaded while a rewrite runs: the ask's read carries it, so the card says so before any
// press of its own, takes no second press, and follows the read as the rewrite's events refresh
// it.
test("a read that carries a running rewrite shows Rewriting…", async () => {
  const user = userEvent.setup();
  const ask = openAsk({
    rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewriting" },
  });
  const rewriteAsk = spyOn(api, "rewriteAsk");
  // The draft stream answers as for an ask whose run is not there (`__tests__/network.ts`): its
  // end frame reads the ask's thread again, which still carries the running rewrite.
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const { rerender, view } = renderCard(keyedCard(ask));
  try {
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
    await user.click(screen.getByRole("button", { name: "More actions" }));
    const rewrite = await screen.findByRole("menuitem", { name: "Rewrite" });
    expect(rewrite).toHaveAttribute("aria-disabled", "true");
    await user.click(rewrite);
    expect(rewriteAsk).not.toHaveBeenCalled();

    // The rewrite's `ask.edited` refreshes the ask's read, which carries the rewrite in place.
    rerender(
      keyedCard({
        ...ask,
        rewrite: {
          at: "2026-10-08T00:06:00Z",
          by: "person",
          original: agentWording,
          state: "rewritten",
        },
      })
    );
    expect(await card().findByRole("button", { name: "Rewritten" })).toBeTruthy();
    expect(card().queryByRole("status")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

test("a failed rewrite reads Rewrite failed, its reason only in the tooltip, and r tries again", async () => {
  const user = userEvent.setup();
  const reason = "The rewrite changed an option's label.";
  const ask = openAsk({
    rewrite: { at: rewrittenAt, by: "person", original: agentWording, reason, state: "failed" },
  });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue({
    ask_id: ask.id,
    rewrite: {
      at: "2026-10-08T00:06:00Z",
      by: "person",
      original: agentWording,
      state: "rewriting",
    },
    started: true,
  });
  const { view } = renderCard(keyedCard(ask));
  try {
    const badge = await card().findByRole("button", { name: "Rewrite failed" });
    expect(badge).toHaveAttribute("title", `${reason} Try again (r)`);
    expect(view.container.textContent).not.toContain(reason);

    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("r");
    await waitFor(() => expect(rewriteAsk).toHaveBeenCalledWith(ask.id, keyedAttempt));
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

/** Dispatch's answer to a press of Rewrite on `ask`: the run started. */
function startedRun(ask: Ask) {
  return {
    ask_id: ask.id,
    rewrite: {
      at: "2026-10-08T00:06:00Z",
      by: "person" as const,
      original: agentWording,
      state: "rewriting" as const,
    },
    started: true,
  };
}

/** The box a Rewrite's instructions are typed in, on the card drawn for `id`, where it is open. */
function instructionsBox(id = "ask-1") {
  return card(id).queryByRole("textbox", { name: "Rewrite with instructions" });
}

// Shift+R opens the box between the card's header and the question, the focus in its field; Enter
// sends what it holds as the Rewrite's instructions and closes it, and the run reads Rewriting….
test("Shift+R opens the instructions box above the question, and Enter sends them and closes it", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue(startedRun(ask));
  const { view } = renderCard(keyedCard(ask));
  try {
    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    expect(instructionsBox()).toBeNull();
    await user.keyboard("{Shift>}R{/Shift}");
    const field = await card().findByRole("textbox", { name: "Rewrite with instructions" });
    expect(field).toHaveFocus();
    const box = view.container.querySelector("[data-rewrite-instructions]");
    const question = view.container.querySelector("[data-ask-question]");
    if (box === null || question === null) throw new Error("no box or no question drawn");
    expect(box.compareDocumentPosition(question) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(rewriteAsk).not.toHaveBeenCalled();

    await user.keyboard("shorter, keep the term lease mirror{Enter}");
    await waitFor(() =>
      expect(rewriteAsk.mock.calls).toEqual([
        [ask.id, keyedAttempt, "shorter, keep the term lease mirror"],
      ])
    );
    expect(instructionsBox()).toBeNull();
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

// The menu's item opens the same box. Escape closes it and sends nothing, and the box opens again
// with what it held; `r` stays today's Rewrite, which sends no instructions at all.
test("the menu's Rewrite with instructions… opens the box, Escape closes it with its text kept, and r sends none", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue(startedRun(ask));
  const { view } = renderCard(keyedCard(ask));
  try {
    await card().findByRole("radio", { name: /^Ship/ });
    await user.click(screen.getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite with instructions…" }));
    const field = await card().findByRole("textbox", { name: "Rewrite with instructions" });
    expect(field).toHaveFocus();
    await user.keyboard("plainer");
    await user.keyboard("{Escape}");
    expect(instructionsBox()).toBeNull();
    expect(rewriteAsk).not.toHaveBeenCalled();

    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("{Shift>}R{/Shift}");
    expect(await card().findByRole("textbox", { name: "Rewrite with instructions" })).toHaveValue(
      "plainer"
    );
    await user.keyboard("{Escape}");

    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("r");
    await waitFor(() => expect(rewriteAsk.mock.calls).toEqual([[ask.id, keyedAttempt]]));
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

// A run whose instructions a rule of what a rewrite keeps stopped offers them back: its tooltip
// ends with the words that say so, and a press on the badge, or Shift+R, opens the box with them
// all selected. `r` still sends a Rewrite with none.
test("a failed run of instructions offers them back, selected, from its badge and from Shift+R", async () => {
  const user = userEvent.setup();
  const reason =
    'A rewrite keeps each option\'s label. Option 1 has the label "Go" in the rewrite, and "Ship" in the ask.';
  const instructions = "Rename Ship to Go.";
  const ask = openAsk({
    rewrite: {
      at: rewrittenAt,
      by: "person",
      instructions,
      original: agentWording,
      reason,
      state: "failed",
    },
  });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue(startedRun(ask));
  const { view } = renderCard(keyedCard(ask));
  const selected = (field: HTMLElement) => {
    const text = field as HTMLTextAreaElement;
    return text.value.slice(text.selectionStart, text.selectionEnd);
  };
  try {
    const badge = await card().findByRole("button", { name: "Rewrite failed" });
    expect(badge).toHaveAttribute("title", `${reason} Change the instructions (Shift+R)`);
    await user.click(badge);
    const field = await card().findByRole("textbox", { name: "Rewrite with instructions" });
    expect(field).toHaveFocus();
    expect(field).toHaveValue(instructions);
    expect(selected(field)).toBe(instructions);
    expect(rewriteAsk).not.toHaveBeenCalled();
    await user.keyboard("{Escape}");

    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("{Shift>}R{/Shift}");
    const again = await card().findByRole("textbox", { name: "Rewrite with instructions" });
    expect(selected(again)).toBe(instructions);
    await user.keyboard("{Escape}");

    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("r");
    await waitFor(() => expect(rewriteAsk.mock.calls).toEqual([[ask.id, keyedAttempt]]));
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

// While a rewrite runs the item is refused with Rewrite's words, and Shift+R opens nothing.
test("while a rewrite runs, Rewrite with instructions… is refused and Shift+R opens no box", async () => {
  const user = userEvent.setup();
  const ask = openAsk({
    rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewriting" },
  });
  const rewriteAsk = spyOn(api, "rewriteAsk");
  const { view } = renderCard(keyedCard(ask));
  try {
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
    await user.click(screen.getByRole("button", { name: "More actions" }));
    const item = await screen.findByRole("menuitem", { name: "Rewrite with instructions…" });
    expect(item).toHaveAttribute("aria-disabled", "true");
    expect(item).toHaveAttribute("title", "A rewrite is running");
    await user.click(item);
    await user.keyboard("{Escape}");
    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("{Shift>}R{/Shift}");
    expect(instructionsBox()).toBeNull();
    expect(rewriteAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
  }
});

// A host draws one card for one ask after another (a decision block's, `AskBlockCard`, draws it
// with no key). A Rewrite pressed on the first ask is that ask's: the card drawn for the next
// shows no Rewriting… of it, and takes the next ask's own Rewrite.
test("the card drawn for the next ask shows nothing of a Rewrite of the one before, and rewrites its own", async () => {
  const user = userEvent.setup();
  const first = openAsk();
  const next = openAsk({ id: "ask-2", question: "Which region goes first?" });
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id) =>
    thread(id === next.id ? next : first)
  );
  const rewriteAsk = spyOn(api, "rewriteAsk").mockImplementation(async (id) => ({
    ask_id: id,
    rewrite: {
      at: "2026-10-08T00:04:00Z",
      by: "person",
      original: agentWording,
      state: "rewriting",
    },
    started: true,
  }));
  const { rerender, view } = renderCard(keyedCard(first));
  try {
    await card().findByRole("radio", { name: /^Ship/ });
    await user.click(screen.getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite" }));
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");

    rerender(keyedCard(next));
    expect(card(next.id).queryByRole("status")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "More actions" }));
    const rewrite = await screen.findByRole("menuitem", { name: "Rewrite" });
    expect(rewrite).not.toHaveAttribute("aria-disabled", "true");
    await user.click(rewrite);
    await waitFor(() => expect(rewriteAsk).toHaveBeenLastCalledWith(next.id, keyedAttempt));
    expect((await card(next.id).findByRole("status")).textContent).toBe("Rewriting…");
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

test("of two cards on a page, the one holding the focus has the keys, and the command bar lists them", async () => {
  const first = openAsk();
  const second = openAsk({ id: "ask-2", question: "Which region goes first?" });
  const { view } = renderCard(
    <KeymapProvider>
      <AskCard ask={first} initialThread={thread(first)} />
      <AskCard ask={second} initialThread={thread(second)} />
    </KeymapProvider>
  );
  try {
    await screen.findByTestId(`ask-${second.id}`);
    act(() => card(second.id).getByRole("radio", { name: /^Hold/ }).focus());
    // In each scope no two bindings of one key act at once: each card registers the same keys,
    // and only the card in hand's apply.
    expect(appKeymap.conflicts()).toEqual([]);
    // The command bar lists the keys that act with no text field in focus, for the card in hand.
    const rows = appKeymap
      .actions()
      .filter((action) => action.scope === "ask")
      .map((action) => action.label);
    expect(rows).toEqual(
      expect.arrayContaining([
        "Ask back",
        "Decline to answer",
        "Hand this question to…",
        "Pick option 1",
        "Pick option 2",
        "Rewrite",
        "Rewrite with instructions…",
      ])
    );
    // Only the options the card has, and no original to show on a text nobody rewrote.
    expect(rows).not.toContain("Pick option 3");
    expect(rows).not.toContain("Show or hide the original wording");
  } finally {
    view.unmount();
  }
});

// Off the Inbox the card's own Enter acts with the card itself in focus (`askCardLeadKeys`), so
// the card's root takes the focus a press on its own text gives it - not a control's - and the
// card is then in hand on every surface that draws it.
test("a press on the card's own text puts the card in hand, and Enter then puts the cursor in the answer box", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const { view } = renderCard(keyedCard(ask));
  try {
    await screen.findByRole("radio", { name: /^Ship/ });
    await user.click(screen.getByText(ask.question));
    expect(screen.getByTestId(`ask-${ask.id}`)).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(card().getByRole("textbox", { name: "Ask a question back" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("an ask body with no card around it is in hand the same way, and Enter puts the cursor in its answer box", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const { view } = renderCard(
    <KeymapProvider>
      <DashboardAskBody ask={ask} />
    </KeymapProvider>
  );
  try {
    await screen.findByRole("radio", { name: /^Ship/ });
    await user.click(screen.getByText(ask.question));
    const body = view.container.querySelector("[data-ask-body]");
    expect(body).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.getByRole("textbox", { name: "Ask a question back" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

// The card's send key (`$mod+Enter`) acts from anywhere in the card, and like Answer it waits for
// a picture pasted into the answer to finish uploading: an answer sent before the upload lands
// goes without the picture, whose link then lands in the draft of an ask already answered.
test("the card's send key sends nothing while a picture pasted into the answer uploads", async () => {
  const user = userEvent.setup();
  const sent: AnswerAskInput[] = [];
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation(async () => {
    await landed;
    return { artifact: { name: "shot.png", slug: "shot-png" }, version: { number: 1 } } as never;
  });
  const ask = openAsk();
  const answerAsk = answerAskAnswers().mockImplementation((_id, input) => {
    sent.push(input);
    // Never answered: the row reads what was sent, not what the card does after.
    return Promise.withResolvers<Ask>().promise;
  });
  const { view } = renderCard(
    <KeymapProvider>
      <AskCard ask={ask} initialThread={thread(ask)} />
    </KeymapProvider>
  );
  try {
    const answer = (await card().findByLabelText("Ask a question back")) as HTMLTextAreaElement;
    // An answer this card sends: an option picked, and a note in the box.
    await user.click(await card().findByRole("radio", { name: /^Ship/ }));
    await user.click(answer);
    await user.paste("This one");
    fireEvent.paste(answer, {
      clipboardData: {
        files: [new File([new Uint8Array([137, 80, 78, 71])], "shot.png", { type: "image/png" })],
      },
    });
    await card().findByText("Uploading file…");
    // The box sends nothing itself while the picture uploads, and keeps the press from the card's
    // key (`submitOnModifiedEnter`). Pressed on the picked option, where the card's key alone takes
    // it, the key sends nothing either while the picture uploads.
    await user.keyboard("{Control>}{Enter}{/Control}");
    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("{Control>}{Enter}{/Control}");

    land();
    const withPicture = "This one ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";
    await waitFor(() => expect(answer.value).toBe(withPicture));
    // The same key sends it once the picture is in, pressed on the picked option again. The row
    // waits for that answer to arrive and then reads every answer sent, rather than reading none a
    // count of turns after the presses above, which a send may outlast: an answer one of them
    // sent, without the picture's link, arrives first, or keeps the form busy so that this press
    // sends nothing.
    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(sent).not.toHaveLength(0));
    expect(sent.map((input) => input.text)).toEqual([withPicture]);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    answerAsk.mockRestore();
  }
});

// `b` and the menu's Ask back wait for a picture pasted into the box as the card's send does: a
// question back sent before the upload lands goes without the picture, whose link then lands in
// the box after it. While it uploads the menu's item says so, and neither sends; once it lands
// `b` sends the words and the picture's link together.
test("b and the menu's Ask back send nothing while a picture pasted into the box uploads", async () => {
  const user = userEvent.setup();
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation(async () => {
    await landed;
    return { artifact: { name: "shot.png", slug: "shot-png" }, version: { number: 1 } } as never;
  });
  const posted = answerIssueComments().mockImplementation(
    () => Promise.withResolvers<Comment>().promise
  );
  const ask = openAsk();
  const { view } = renderCard(keyedCard(ask));
  try {
    const ship = await card().findByRole("radio", { name: /^Ship/ });
    await user.click(ship);
    const box = card().getByLabelText("Your answer") as HTMLTextAreaElement;
    await user.click(box);
    await user.paste("Which region?");
    // user-event's paste carries text, never the file this row uploads.
    fireEvent.paste(box, {
      clipboardData: {
        files: [new File([new Uint8Array([137, 80, 78, 71])], "shot.png", { type: "image/png" })],
      },
    });
    await card().findByText("Uploading file…");
    act(() => ship.focus());
    await user.keyboard("b");
    await user.click(card().getByRole("button", { name: "More actions" }));
    const item = await screen.findByRole("menuitem", { name: "Ask back" });
    expect(item).toHaveAttribute("aria-disabled", "true");
    expect(item).toHaveAccessibleDescription("A picture is still uploading");
    await user.click(item);
    await user.keyboard("{Escape}");
    // Nothing went out: a send would have been made before these lines.
    await Bun.sleep(20);
    expect(posted).not.toHaveBeenCalled();

    land();
    const withPicture = "Which region? ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";
    await waitFor(() => expect(box.value).toBe(withPicture));
    act(() => ship.focus());
    await user.keyboard("b");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    expect(posted.mock.calls[0]?.[1]).toEqual({ ask_id: ask.id, body: withPicture });
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

// While the reader changes an answered ask's recorded answer, the card draws the ask's thread and
// its reply box inside itself. A picture pasted into the reply box holds that box's send until
// the picture lands, and the press that box refuses is the reply's: the card's own send key must
// not take it and save the changed answer in its place.
test("Ctrl+Enter or Cmd+Enter in the reply box sends neither the reply nor the changed answer while a picture pasted into the reply uploads", async () => {
  const user = userEvent.setup();
  const saved: AnswerAskInput[] = [];
  const replied: CreateCommentInput[] = [];
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation(async () => {
    await landed;
    return { artifact: { name: "shot.png", slug: "shot-png" }, version: { number: 1 } } as never;
  });
  const ask = answeredAsk();
  const answerAsk = answerAskAnswers().mockImplementation((_id, input) => {
    saved.push(input);
    // Never answered: the row reads what was sent, not what the card does after.
    return Promise.withResolvers<Ask>().promise;
  });
  const createComment = answerIssueComments().mockImplementation((_issue, input) => {
    replied.push(input);
    return Promise.withResolvers<Comment>().promise;
  });
  const { view } = renderCard(
    <KeymapProvider>
      <AskCard ask={ask} initialThread={thread(ask)} />
    </KeymapProvider>
  );
  try {
    await user.click(await card().findByRole("button", { name: "Change answer" }));
    // A changed answer the card would save: the other option picked.
    await user.click(await card().findByRole("radio", { name: "Hold" }));
    expect(card().getByRole("button", { name: "Save answer" })).toBeEnabled();
    const reply = card().getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    await user.click(reply);
    await user.paste("See the picture");
    // user-event's paste carries text, never the file this row uploads.
    fireEvent.paste(reply, {
      clipboardData: {
        files: [new File([new Uint8Array([137, 80, 78, 71])], "shot.png", { type: "image/png" })],
      },
    });
    await card().findByText("Uploading file…");
    // The reply box holds the focus, and sends nothing while its picture uploads.
    await user.keyboard("{Control>}{Enter}{/Control}");
    await user.keyboard("{Meta>}{Enter}{/Meta}");

    land();
    const withPicture = "See the picture ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";
    await waitFor(() => expect(reply.value).toBe(withPicture));
    // The same key sends the reply once the picture is in. The row waits for that reply to
    // arrive and then reads every write sent, rather than reading none a count of turns after the
    // presses above, which a send may outlast.
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(replied).not.toHaveLength(0));
    expect(replied.map((input) => input.body)).toEqual([withPicture]);
    expect(saved).toEqual([]);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    answerAsk.mockRestore();
    createComment.mockRestore();
  }
});
