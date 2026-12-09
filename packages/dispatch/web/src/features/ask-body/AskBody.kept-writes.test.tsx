import { beforeAll, expect, spyOn, test } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerAskHandOns, answerIssueComments } from "../../__tests__/send-answers";
import { api } from "../../__tests__/shared-api";
import { ApiError } from "../../api/client";
import type { Ask } from "../../api/types";
import { renderCard } from "../inbox/ask-card-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { Body, bodyOf, openAsk } from "./ask-body-fixture";

// A write of the ask body that a reload ended without Dispatch's verdict, taken up by the body
// drawn after the reload. The rows mount the form's label of the question (`useQuestionLabel`),
// which reads the question through the Markdown engine, a module loaded on first use
// (`markdown-engine.ts`). So the engine is loaded before the rows begin.
beforeAll(warmMarkdownRenderer);

/** `client` with what its cache holds kept fresh, so the body reads nothing. */
function heldReads(client: QueryClient): QueryClient {
  client.setDefaultOptions({
    mutations: { retry: false },
    queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
  });
  return client;
}

// A Retry pressed on the body's own kept question back is a press in the page: where Dispatch
// refuses it, the body keeps its note of the question back, which says Dispatch's refusal as the
// one alert, inside the body, while Pending changes still names the write with no alert of its own
// (b-c-refused-retry).
test("a kept question back's refused own Retry is the body's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const ask = openAsk();
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  // Page 1: Ask back goes out, and Dispatch never answers it.
  const before = heldReads(signedInClient());
  const first = renderCard(<Body ask={ask} />, before);
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    const user = userEvent.setup();
    const body = within(bodyOf(first.view.container));
    // Ask back is the split button's menu item, which turns the action into Ask back.
    await user.click(await body.findByRole("button", { name: "More actions" }));
    await user.click(await within(document.body).findByRole("menuitem", { name: "Ask back" }));
    await user.click(body.getByRole("textbox", { name: "Your answer" }));
    await user.paste("Ship what, exactly?");
    await user.click(body.getByRole("button", { name: "Ask back" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    key = posted.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(key);
    expect(kept.subject).toBe(`clarification:${ask.id}`);
  } finally {
    first.view.unmount();
    writesOf(before).clear();
  }

  // Page 2, after the reload: the body beside Pending changes.
  const { client, writes } = reloadWith(key, kept);
  const second = renderCard(
    <>
      <PendingWritesIndicator />
      <Body ask={ask} />
    </>,
    heldReads(client)
  );
  try {
    const body = bodyOf(second.view.container);
    const note = await within(body).findByText(/^Dispatch has not confirmed your clarification:/);
    expect(screen.queryByRole("alert")).toBeNull();
    const refused = Promise.withResolvers<never>();
    posted.mockImplementation(() => refused.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    const words = "the comment cannot be posted";
    await act(async () => {
      refused.reject(new ApiError(422, { code: "COMMENT_INVALID", error: words }));
    });
    await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain(words);
    expect(bodyOf(second.view.container)).toContainElement(alert);
    const corner = screen.getByTestId("pending-writes");
    expect(corner).not.toContainElement(alert);
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(
      within(corner).getByText(/^Not saved: Question back on .* — the comment cannot be posted$/)
    ).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
  } finally {
    second.view.unmount();
    writes.clear();
  }
});

/** The people picker the card's Hand this question to… opens, while it stands open. */
const picker = () =>
  within(document.body).queryByRole("textbox", { name: "Hand this question to" });

// A hand-on of the ask that is out - here a kept one's Retry - holds every way the card's menu
// hands the question on, through the commit after its answer: the menu's item is refused, with
// why, `a` opens no picker, and so no second hand-on goes out under a new key beside the one still
// out. Once it lands, `a` opens the picker again.
test("while a kept hand-on's Retry is out, Hand this question to… is refused, a opens no picker, and no second hand-on goes out", async () => {
  const ask = openAsk();
  const handedOn = answerAskHandOns().mockImplementation(() => new Promise<never>(() => {}));
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
    { login: "dana" },
  ]);
  try {
    // Page 1: the card's menu hands the question to bob, and Dispatch never answers.
    const before = heldReads(signedInClient());
    const first = renderCard(<Body ask={ask} />, before);
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      const user = userEvent.setup();
      const body = within(bodyOf(first.view.container));
      await user.click(await body.findByRole("button", { name: "More actions" }));
      await user.click(
        await within(document.body).findByRole("menuitem", { name: /^Hand this question to/ })
      );
      await user.click(await within(document.body).findByRole("button", { name: "bob" }));
      await waitFor(() => expect(handedOn).toHaveBeenCalledTimes(1));
      key = handedOn.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
      expect(kept.subject).toBe(`hand-on:${ask.id}`);
    } finally {
      first.view.unmount();
      writesOf(before).clear();
    }

    // Page 2, after the reload: the card says the kept hand-on, and its Retry goes out.
    const { client, writes } = reloadWith(key, kept);
    const second = renderCard(
      <KeymapProvider>
        <Body ask={ask} />
      </KeymapProvider>,
      heldReads(client)
    );
    try {
      const user = userEvent.setup();
      const body = within(bodyOf(second.view.container));
      const note = await body.findByText(
        /^Dispatch has not confirmed the hand-on of this question:/
      );
      const landed = Promise.withResolvers<Ask>();
      handedOn.mockImplementation(() => landed.promise);
      await user.click(
        within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
      );
      await waitFor(() => expect(handedOn).toHaveBeenCalledTimes(2));
      expect(handedOn.mock.calls[1]?.[2].key).toBe(key);

      // The menu's item is refused, with why, and a press of it opens no picker.
      await user.click(body.getByRole("button", { name: "More actions" }));
      const item = await within(document.body).findByRole("menuitem", {
        name: /^Hand this question to/,
      });
      expect(item).toHaveAttribute("aria-disabled", "true");
      expect(item).toHaveAttribute("title", "The question is being handed on");
      await user.click(item);
      expect(picker()).toBeNull();
      await user.keyboard("{Escape}");
      // Nor does the card's `a`.
      act(() => body.getByRole("radio", { name: "Ship" }).focus());
      await user.keyboard("a");
      expect(picker()).toBeNull();
      expect(handedOn).toHaveBeenCalledTimes(2);

      // The Retry lands: the card's `a` opens the picker again.
      await act(async () => landed.resolve({ ...ask, asked_of: "bob" }));
      await waitFor(() =>
        expect(body.queryByText(/^Dispatch has not confirmed the hand-on/)).toBeNull()
      );
      act(() => body.getByRole("radio", { name: "Ship" }).focus());
      await user.keyboard("a");
      await waitFor(() => expect(picker()).not.toBeNull());
      expect(handedOn).toHaveBeenCalledTimes(2);
    } finally {
      second.view.unmount();
      writes.clear();
    }
  } finally {
    handedOn.mockRestore();
    listUsers.mockRestore();
  }
});
