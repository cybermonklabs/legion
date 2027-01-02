import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Ask } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import {
  keptBeforeReload,
  keptWriteOf,
  reloadWith,
  signedInClient,
} from "../../__tests__/reloaded-write";
import {
  answerAskAnswers,
  answerAskHandOns,
  answerIssueComments,
} from "../../__tests__/send-answers";
import { ApiError, answerAskRequest, api } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { answerAskInput } from "../inbox/answer-ask";
import { renderCard } from "../inbox/ask-card-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { Body, bodyOf, openAsk } from "./ask-body-fixture";

beforeAll(warmMarkdownRenderer);

function heldReads(client: QueryClient): QueryClient {
  client.setDefaultOptions({
    mutations: { retry: false },
    queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
  });
  return client;
}

test("a kept question back's refused own Retry is the body's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const ask = openAsk();
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const before = heldReads(signedInClient());
  const first = renderCard(<Body ask={ask} />, before);
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    const user = userEvent.setup();
    const body = within(bodyOf(first.view.container));
    await user.click(await body.findByRole("textbox", { name: "Ask a question back" }));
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

const picker = () => within(document.body).queryByRole("dialog", { name: "Hand this question to" });

test("while a kept hand-on's Retry is out, Hand this question to… is refused, a opens no picker, and no second hand-on goes out", async () => {
  const ask = openAsk();
  const handedOn = answerAskHandOns().mockImplementation(() => new Promise<never>(() => {}));
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
    { login: "dana" },
  ]);
  try {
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
      await user.click(await within(document.body).findByRole("option", { name: "bob" }));
      await waitFor(() => expect(handedOn).toHaveBeenCalledTimes(1));
      key = handedOn.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
      expect(kept.subject).toBe(`hand-on:${ask.id}`);
    } finally {
      first.view.unmount();
      writesOf(before).clear();
    }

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

      await user.click(body.getByRole("button", { name: "More actions" }));
      const item = await within(document.body).findByRole("menuitem", {
        name: /^Hand this question to/,
      });
      expect(item).toHaveAttribute("aria-disabled", "true");
      expect(item).toHaveAttribute("title", "The question is being handed on");
      await user.click(item);
      expect(picker()).toBeNull();
      await user.keyboard("{Escape}");
      act(() => body.getByRole("radio", { name: "Ship" }).focus());
      await user.keyboard("a");
      expect(picker()).toBeNull();
      expect(handedOn).toHaveBeenCalledTimes(2);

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

test("a kept answer's Retry keeps its note while the answer is out again", async () => {
  const ask = openAsk();
  const answers = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  try {
    const { key, kept } = await keptBeforeReload({
      label: `Answer to “${ask.question}”`,
      request: answerAskRequest(ask.id, answerAskInput(ask, [], "Ship it today.")),
      subject: `answer:${ask.id}`,
    });
    const { client, writes } = reloadWith(key, kept);
    const view = renderCard(<Body ask={ask} />, heldReads(client));
    try {
      const body = within(bodyOf(view.view.container));
      const note = await body.findByText(/^Dispatch has not confirmed your answer:/);
      answers.mockImplementation(() => new Promise<never>(() => {}));
      await userEvent
        .setup()
        .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(answers).toHaveBeenCalledTimes(2));
      expect(body.getByText(/^Dispatch has not confirmed your answer:/)).toBeInTheDocument();
    } finally {
      view.view.unmount();
      writes.clear();
    }
  } finally {
    answers.mockRestore();
  }
});
