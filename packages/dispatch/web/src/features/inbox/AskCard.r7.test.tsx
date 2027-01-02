import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { AnswerAskInput, Ask, Comment, CreateCommentInput } from "@legion/contracts";
import type { AskRewriteAnswer } from "@legion/contracts/dispatch-api-v2";
// biome-ignore lint/style/noRestrictedImports: a paste of a file, which user-event's paste does not carry
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { disarm } from "../../__tests__/armed-press";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { signedInHolding } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { answerAskAnswers, answerIssueComments } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { inboxQuery } from "../../api/queries";
import { KeymapProvider } from "../../components/KeymapProvider";
import { appKeymap } from "../../hooks/keymap";
import { DashboardAskBody } from "../dashboard/DashboardAskBody";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { quotableSelection } from "../threads/quote-reply";
import { notConfirmedText } from "../writes/write-words";
import { AskCard } from "./AskCard";
import { AskCardHeadFrame } from "./AskCardHeadFrame";
import {
  agentWording,
  answeredAsk,
  card,
  installAskCardApiMocks,
  keyedCard,
  openAsk,
  renderCard,
  rewrittenAt,
  thread,
} from "./ask-card-fixture";
import { selectWordsOf } from "./inbox-fixture";

installAskCardApiMocks();
beforeAll(warmMarkdownRenderer);

function approvalAsk(): Ask {
  return openAsk({
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve spec.md (version 4)?",
  });
}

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

test("an open question's menu holds its other actions in three groups, each with its key, and no Reply item, with or without a pick", async () => {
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
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("radio", { name: /^Ship/ }));
    expect(await menuGroups(user)).toEqual([
      [
        { key: "r", label: "Rewrite" },
        { key: "Shift+R", label: "Rewrite with instructions…" },
        { key: "a", label: "Hand this question to…" },
      ],
      [{ key: "n", label: "Decline to answer" }],
      [{ key: "d", label: "Define selected words" }],
    ]);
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
        { key: "a", label: "Hand this question to…" },
      ],
      [{ key: "n", label: "Decline to answer" }],
      [{ key: "d", label: "Define selected words" }],
    ]);
  } finally {
    free.view.unmount();
  }
});

test("`b` sends the box as a reply over a picked option, and leaves the action Answer", async () => {
  const user = userEvent.setup();
  const posted = answerIssueComments().mockImplementation(
    () => Promise.withResolvers<Comment>().promise
  );
  const { view } = renderCard(keyedCard(openAsk()));
  try {
    const ship = await card().findByRole("radio", { name: /^Ship/ });
    expect(card().getByRole("button", { name: "Reply" })).toBeTruthy();
    expect(card().getByRole("button", { name: "Answer" })).toBeTruthy();
    await user.click(ship);
    expect(card().getByRole("button", { name: "Answer" })).toBeTruthy();
    const box = card().getByLabelText("Reply or answer");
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
    expect(ship).toBeChecked();
  } finally {
    view.unmount();
  }
});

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

const REPLY_WORDS = "Can we wait for the freeze?";

const sentReply: Comment = {
  anchor: null,
  ask_id: "ask-1",
  author: { id: "alice", kind: "user" },
  body: REPLY_WORDS,
  created_at: "2026-10-08T04:00:00Z",
  edited_at: null,
  id: "ask-reply",
  issue_key: "CORE-1",
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
  ...commentDeliveryFields(),
};

async function focusAnswerAnyway(user: UserEvent, outside = false) {
  const asked = openAsk({ options: [] });
  const { view } = renderCard(
    <KeymapProvider>
      <main>
        <AskCard
          ask={asked}
          getAskThread={async () => thread(asked)}
          initialThread={thread(asked)}
        />
        {outside ? <button type="button">Outside</button> : null}
      </main>
    </KeymapProvider>
  );
  const box = await card().findByLabelText("Reply or answer");
  await user.click(box);
  await user.paste(REPLY_WORDS);
  await user.click(card().getByRole("button", { name: "Answer" }));
  await waitFor(() => expect(card().getByRole("button", { name: "Reply instead" })).toHaveFocus());
  await user.tab();
  const anyway = card().getByRole("button", { name: "Answer with it anyway" });
  expect(anyway).toHaveFocus();
  return { anyway, box, view };
}

test("`b` on Answer with it anyway hands the focus on once its reply lands", async () => {
  const user = userEvent.setup();
  const landing = Promise.withResolvers<Comment>();
  const posted = answerIssueComments().mockImplementation(() => landing.promise);
  const { anyway, view } = await focusAnswerAnyway(user);
  try {
    await user.keyboard("b");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    await act(async () => landing.resolve(sentReply));
    await waitFor(() => expect(anyway).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(card().getByRole("button", { name: "Reply" })).toHaveFocus();
  } finally {
    landing.resolve(sentReply);
    view.unmount();
  }
});

test("`b` after leaving a pending rewrite and returning to its held answer control starts its own reply hand-off", async () => {
  const user = userEvent.setup();
  const rewriting = Promise.withResolvers<AskRewriteAnswer>();
  const rewrite = spyOn(api, "rewriteAsk").mockReturnValue(rewriting.promise);
  const landing = Promise.withResolvers<Comment>();
  const posted = answerIssueComments().mockRejectedValueOnce(
    new ApiError(400, { error: "Dispatch refused this comment." })
  );
  const { anyway, box, view } = await focusAnswerAnyway(user, true);
  try {
    await user.keyboard("b");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    await card().findByRole("alert");
    await user.click(box);
    act(() => anyway.focus());
    posted.mockReturnValue(landing.promise);
    await user.keyboard("r");
    await waitFor(() => expect(rewrite).toHaveBeenCalledTimes(1));
    expect(anyway).toHaveAttribute("aria-disabled", "true");
    const outside = screen.getByRole("button", { name: "Outside" });
    for (let i = 0; i < 12 && document.activeElement !== outside; i += 1) await user.tab();
    expect(outside).toHaveFocus();
    for (let i = 0; i < 12 && document.activeElement !== anyway; i += 1) {
      await user.tab({ shift: true });
    }
    expect(anyway).toHaveFocus();

    await user.keyboard("b");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    expect(posted.mock.calls[1]?.[1]).toEqual({
      ask_id: "ask-1",
      body: REPLY_WORDS,
    });
    await act(async () => landing.resolve(sentReply));
    await waitFor(() => expect(anyway).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(card().getByRole("button", { name: "Reply" })).toHaveFocus();
  } finally {
    view.unmount();
    rewriting.reject(new Error("the rewrite ended after the card closed"));
    landing.resolve(sentReply);
    disarm();
    rewrite.mockRestore();
    posted.mockRestore();
  }
});

test("`b` again on Answer with it anyway after a refused reply hands the focus on once it lands", async () => {
  const user = userEvent.setup();
  const landing = Promise.withResolvers<Comment>();
  const posted = answerIssueComments().mockRejectedValueOnce(
    new ApiError(400, { error: "Dispatch refused this comment." })
  );
  const { anyway, box, view } = await focusAnswerAnyway(user);
  try {
    await user.keyboard("b");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    await card().findByRole("alert");
    expect(anyway).toHaveAttribute("aria-disabled", "true");
    await user.click(box);
    act(() => anyway.focus());
    posted.mockImplementation(() => landing.promise);
    await user.keyboard("b");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    await act(async () => landing.resolve(sentReply));
    await waitFor(() => expect(anyway).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(card().getByRole("button", { name: "Reply" })).toHaveFocus();
  } finally {
    landing.resolve(sentReply);
    view.unmount();
  }
});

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

    act(() => chevron.focus());
    selectWordsOf(quote);
    await user.keyboard("q");
    expect(card().getByRole("textbox", { name: "Reply or answer" })).toHaveValue(
      "> The chosen passage.\n\n"
    );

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

test("an approval request's menu is shorter: it is not rewritten and cannot be declined, and Reply stands beside Answer", async () => {
  const user = userEvent.setup();
  const { view } = renderCard(keyedCard(approvalAsk()));
  try {
    await screen.findByRole("radio", { name: "Approve" });
    expect(card().getByRole("button", { name: "Reply" })).toBeTruthy();
    expect(card().getByRole("button", { name: "Answer" })).toBeTruthy();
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
    expect(screen.getByRole("article", { name: "Urgency: Blocking" })).toBeTruthy();
    expect(card().queryByText(/^blocking$/i)).not.toBeInTheDocument();
    expect(card().queryByText(/Asked of/)).not.toBeInTheDocument();
    expect(card().queryByRole("button", { name: "Decline to answer" })).not.toBeInTheDocument();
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
    expect(rewriteAsk).toHaveBeenCalledWith(ask.id, keyedAttempt, undefined);
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");

    rerender(
      keyedCard({
        ...ask,
        rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewritten" },
      })
    );
    const badge = await card().findByRole("button", { name: "Rewritten" });
    expect(card().getByText(ask.question)).toBeTruthy();
    expect(card().queryByText(/at your request|before it reached you/)).not.toBeInTheDocument();

    await user.click(badge);
    expect(card().getByRole("button", { name: "Original" })).toBeTruthy();
    expect(card().getByText(agentWording.body)).toBeTruthy();
    expect(card().queryByText(ask.question)).not.toBeInTheDocument();
    expect(card().getByRole("radio", { name: "Ship Per the train." })).toBeTruthy();
    expect(card().getByRole("radio", { name: "Hold" })).toBeTruthy();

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

test("a read that carries a running rewrite shows Rewriting…", async () => {
  const user = userEvent.setup();
  const ask = openAsk({
    rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewriting" },
  });
  const rewriteAsk = spyOn(api, "rewriteAsk");
  const { rerender, view } = renderCard(keyedCard(ask));
  try {
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
    await user.click(screen.getByRole("button", { name: "More actions" }));
    const rewrite = await screen.findByRole("menuitem", { name: "Rewrite" });
    expect(rewrite).toHaveAttribute("aria-disabled", "true");
    await user.click(rewrite);
    expect(rewriteAsk).not.toHaveBeenCalled();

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
    expect(within(badge).getByTitle(`${reason} Try again (r)`)).toBeTruthy();
    expect(view.container.textContent).not.toContain(reason);

    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("r");
    await waitFor(() => expect(rewriteAsk).toHaveBeenCalledWith(ask.id, keyedAttempt, undefined));
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

test.each(lateEndings)(
  "a rewrite %s says in its tooltip that it may have been made",
  async (_ending, { end }) => {
    const rewriteAsk = spyOn(api, "rewriteAsk").mockRejectedValue(
      new NetworkError("/api/v1/asks/ask-1/rewrite", new TypeError("Failed to fetch"))
    );
    const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(openAsk()));
    const { queryClient, view } = renderCard(keyedCard(openAsk()));
    try {
      const ship = await card().findByRole("radio", { name: /^Ship/ });
      act(() => ship.focus());
      jest.useFakeTimers();
      await userOnFakeClock().keyboard("r");
      await end(queryClient, rewriteAsk);
      const badge = card().getByRole("button", { name: "Rewrite failed" });
      expect(within(badge).getByTitle(/./).title).toStartWith(
        notConfirmedText("the rewrite", "made")
      );
    } finally {
      realClock();
      view.unmount();
      getAsk.mockRestore();
      rewriteAsk.mockRestore();
    }
  }
);

test("`r` on Rewrite failed hands the focus on at its press", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const ask = openAsk({
    rewrite: {
      at: rewrittenAt,
      by: "person",
      original: agentWording,
      reason: "The rewrite changed an option's label.",
      state: "failed",
    },
  });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockImplementation(() => new Promise(() => {}));
  const { view } = renderCard(
    <KeymapProvider>
      <main>
        <AskCard ask={ask} initialThread={thread(ask)} />
      </main>
    </KeymapProvider>
  );
  try {
    const badge = await card().findByRole("button", { name: "Rewrite failed" });
    act(() => badge.focus());
    await user.keyboard("r");
    expect(badge).not.toBeInTheDocument();
    expect(card().getByRole("status").textContent).toBe("Rewriting…");
    await afterFrameAndTasks();
    expect(
      card().getByRole("button", { name: "Copy reference dispatch://CORE-1/ask/ask-1" })
    ).toHaveFocus();
  } finally {
    disarm();
    view.unmount();
    stopFocusFixup();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

test("`r` after leaving a pending reply and returning hands focus on when rewriting removes the badge", async () => {
  const user = userEvent.setup();
  const asked = openAsk({
    options: [],
    rewrite: {
      at: rewrittenAt,
      by: "person",
      original: { body: "Which release should we send?", options: [] },
      reason: "The rewrite changed an option's label.",
      state: "failed",
    },
  });
  const rewriting = Promise.withResolvers<AskRewriteAnswer>();
  const rewrite = spyOn(api, "rewriteAsk").mockReturnValue(rewriting.promise);
  const landing = Promise.withResolvers<Comment>();
  const posted = answerIssueComments().mockReturnValue(landing.promise);
  const stopFocusFixup = emulateChromiumFocusFixup();
  const { view } = renderCard(
    <KeymapProvider>
      <main>
        <AskCard
          ask={asked}
          getAskThread={async () => thread(asked)}
          initialThread={thread(asked)}
        />
        <button type="button">Outside</button>
      </main>
    </KeymapProvider>
  );
  try {
    await user.click(await card().findByLabelText("Reply or answer"));
    await user.paste(REPLY_WORDS);
    const badge = card().getByRole("button", { name: "Rewrite failed" });
    act(() => badge.focus());
    await user.keyboard("b");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    expect(badge).toHaveFocus();
    const outside = screen.getByRole("button", { name: "Outside" });
    for (let i = 0; i < 20 && document.activeElement !== outside; i += 1) await user.tab();
    expect(outside).toHaveFocus();
    for (let i = 0; i < 20 && document.activeElement !== badge; i += 1) {
      await user.tab({ shift: true });
    }
    expect(badge).toHaveFocus();

    await user.keyboard("r");
    await waitFor(() => expect(rewrite).toHaveBeenCalledWith(asked.id, keyedAttempt, undefined));
    expect(badge).not.toBeInTheDocument();
    expect(card().getByRole("status")).toHaveTextContent("Rewriting…");
    await afterFrameAndTasks();
    expect(
      card().getByRole("button", { name: "Copy reference dispatch://CORE-1/ask/ask-1" })
    ).toHaveFocus();
  } finally {
    view.unmount();
    rewriting.reject(new Error("the rewrite ended after the card closed"));
    landing.resolve(sentReply);
    disarm();
    stopFocusFixup();
    rewrite.mockRestore();
    posted.mockRestore();
  }
});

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
    await waitFor(() =>
      expect(rewriteAsk).toHaveBeenLastCalledWith(next.id, keyedAttempt, undefined)
    );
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
    expect(appKeymap.conflicts()).toEqual([]);
    const rows = appKeymap
      .actions()
      .filter((action) => action.scope === "ask")
      .map((action) => action.label);
    expect(rows).toEqual(
      expect.arrayContaining([
        "Reply",
        "Decline to answer",
        "Hand this question to…",
        "Pick option 1",
        "Pick option 2",
        "Rewrite",
        "Rewrite with instructions…",
      ])
    );
    expect(rows).not.toContain("Pick option 3");
    expect(rows).not.toContain("Show or hide the original wording");
  } finally {
    view.unmount();
  }
});

test("a press on the card's own text puts the card in hand, and Enter then puts the cursor in the answer box", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const { view } = renderCard(keyedCard(ask));
  try {
    await screen.findByRole("radio", { name: /^Ship/ });
    await user.click(screen.getByText(ask.question));
    expect(screen.getByTestId(`ask-${ask.id}`)).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(card().getByRole("textbox", { name: "Reply or answer" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("an ask body with no card around it is in hand the same way, and Enter puts the cursor in its answer box", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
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
    expect(screen.getByRole("textbox", { name: "Reply or answer" })).toHaveFocus();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("the card's answer and reply keys send nothing while a picture pasted into the answer uploads", async () => {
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
    return Promise.withResolvers<Ask>().promise;
  });
  const posted = answerIssueComments();
  const { view } = renderCard(
    <KeymapProvider>
      <AskCard ask={ask} initialThread={thread(ask)} />
    </KeymapProvider>
  );
  try {
    const answer = (await card().findByLabelText("Reply or answer")) as HTMLTextAreaElement;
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
    await user.keyboard("{Control>}{Enter}{/Control}");
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("{Control>}{Enter}{/Control}");
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");

    land();
    const withPicture = "This one ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";
    await waitFor(() => expect(answer.value).toBe(withPicture));
    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
    await waitFor(() => expect(sent).not.toHaveLength(0));
    expect(sent.map((input) => input.text)).toEqual([withPicture]);
    expect(posted).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    answerAsk.mockRestore();
  }
});

test("b and Reply send nothing while a picture pasted into the box uploads", async () => {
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
    const box = card().getByLabelText("Reply or answer") as HTMLTextAreaElement;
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
    const reply = card().getByRole("button", { name: "Reply" });
    expect(reply).toHaveAttribute("aria-disabled", "true");
    await user.click(reply);

    land();
    const withPicture = "Which region? ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";
    await waitFor(() => expect(box.value).toBe(withPicture));
    expect(posted).not.toHaveBeenCalled();
    act(() => ship.focus());
    await user.keyboard("b");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    expect(posted.mock.calls[0]?.[1]).toEqual({ ask_id: ask.id, body: withPicture });
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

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
    await user.keyboard("{Control>}{Enter}{/Control}");
    await user.keyboard("{Meta>}{Enter}{/Meta}");

    land();
    const withPicture = "See the picture ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";
    await waitFor(() => expect(reply.value).toBe(withPicture));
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

test("the framed card gives a failed rewrite's reason from its badge, and draws no row of its own", async () => {
  const user = userEvent.setup();
  const reason = "A rewrite keeps each option's label.";
  const ask = openAsk({
    rewrite: {
      at: rewrittenAt,
      by: "person",
      instructions: "Rename the option Ship to Go.",
      original: agentWording,
      reason,
      state: "failed",
    },
  });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const unframed = renderCard(keyedCard(ask));
  try {
    await card().findByRole("button", { name: "Rewrite failed" });
    expect(
      unframed.view.container.querySelector("[data-ask-rewrite-rule]")?.textContent,
      "main's unframed card draws the reason as a row of its own"
    ).toBe(reason);
  } finally {
    unframed.view.unmount();
  }
  const framed = renderCard(
    <KeymapProvider>
      <AskCard
        ask={ask}
        headFrame={AskCardHeadFrame}
        head={{
          issue: { status: "todo", title: "Flag rollout" },
          priority: { priority: 1, priority_from: null, resolved_priority: null },
        }}
        initialThread={thread(ask)}
      />
    </KeymapProvider>,
    signedInHolding([inboxQuery().queryKey, []])
  );
  try {
    const badge = await card().findByRole("button", { name: "Rewrite failed" });
    expect(framed.view.container.querySelector("[data-ask-rewrite-rule]")).toBeNull();
    expect(document.body.textContent).not.toContain(reason);

    await user.click(badge);
    const panel = await screen.findByRole("dialog", { name: "Rewrite failed" });
    expect(within(panel).getByText(reason)).toBeTruthy();
  } finally {
    disarm();
    framed.view.unmount();
    getAsk.mockRestore();
  }
});
