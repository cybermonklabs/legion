import { beforeAll, expect, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { answerAskAnswers } from "../../__tests__/send-answers";
import { ApiError } from "../../api/client";
import type { AskRead } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError } from "../writes/keyed-write";
import { AskCard } from "./AskCard";
import { answeredAsk, installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installAskCardApiMocks();

function drawCard(served: () => AskRead) {
  const open = answeredAsk({ answer: null, state: "open" });
  return renderCard(
    <main data-testid="main-content" tabIndex={-1}>
      <AskCard ask={open} getAskThread={async () => served()} initialThread={thread(open)} />
    </main>
  );
}

test("an answer's Retry outside an Inbox that may have been made hands the focus to a control of the card once a later read draws it made", async () => {
  const user = userEvent.setup();
  let served = thread(answeredAsk({ answer: null, state: "open" }));
  const answers = answerAskAnswers()
    .mockRejectedValueOnce(new SendStoppedError())
    .mockImplementationOnce(async () => {
      served = thread(answeredAsk());
      throw new SendStoppedError();
    });
  const { queryClient, view } = drawCard(() => served);
  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    const answer = view.getByRole("button", { name: "Answer" });
    act(() => answer.focus());
    await user.keyboard("{Enter}");
    const retry = await view.findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(answers).toHaveBeenCalledTimes(2));
    await view.findByRole("button", { name: "Retry" });
    expect(document.activeElement).toBe(view.getByRole("button", { name: "More actions" }));
    await act(() => queryClient.refetchQueries({ queryKey: ["ask-thread", "ask-1"] }));
    await waitFor(() => expect(view.queryByRole("button", { name: "Answer" })).toBeNull());
    await waitFor(() => expect(view.getByTestId("main-content")).not.toHaveFocus());
    expect(view.getByTestId("ask-ask-1")).toContainElement(document.activeElement as HTMLElement);
  } finally {
    view.unmount();
  }
});

test("guard: an answer's Retry outside an Inbox that lands with no answer to give hands the focus to a control of the card as the ask is read again", async () => {
  const user = userEvent.setup();
  let served = thread(answeredAsk({ answer: null, state: "open" }));
  const answers = answerAskAnswers()
    .mockRejectedValueOnce(new SendStoppedError())
    .mockImplementationOnce(async () => {
      served = thread(answeredAsk());
      throw new ApiError(409, { code: "KEY_COMMITTED", error: "made" });
    });
  const { view } = drawCard(() => served);
  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    const answer = view.getByRole("button", { name: "Answer" });
    act(() => answer.focus());
    await user.keyboard("{Enter}");
    const retry = await view.findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(answers).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(view.queryByRole("button", { name: "Answer" })).toBeNull());
    await waitFor(() => expect(view.getByTestId("main-content")).not.toHaveFocus());
    expect(view.getByTestId("ask-ask-1")).toContainElement(document.activeElement as HTMLElement);
  } finally {
    view.unmount();
  }
});
