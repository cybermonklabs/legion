import { beforeAll, expect, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { answerAskAnswers } from "../../__tests__/send-answers";
import { ApiError } from "../../api/client";
import type { AskRead } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError } from "../writes/keyed-write";
import { AskCard } from "./AskCard";
import { answeredAsk, installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

installAskCardApiMocks();

/** An open ask's card outside an Inbox, in the shell's main content, whose thread read answers
 *  what `served` holds when it is made. */
function drawCard(served: () => AskRead) {
  const open = answeredAsk({ answer: null, state: "open" });
  return renderCard(
    <main data-testid="main-content" tabIndex={-1}>
      <AskCard ask={open} getAskThread={async () => served()} initialThread={thread(open)} />
    </main>
  );
}

// Outside an Inbox the answer form arms no press of its own (`AskBody`), but its Retry does. A
// Retry the reader stopped, which Dispatch had made, ends leaving open whether it was made, so
// its press stays the reader's until its bound: a later read of the ask that draws it made takes
// the form away under that press, from the control the press's hand-off put the focus on as
// Retry went, and the focus goes to the form's nearest focusable ancestor, as after the reader's
// own close (`handOffFocus`).
test("an answer's Retry outside an Inbox that may have been made hands the focus to the form's nearest focusable ancestor once a later read draws it made", async () => {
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
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(view.getByTestId("main-content"));
  } finally {
    view.unmount();
  }
});

// Guard: an answer's Retry that Dispatch makes with no answer to give (`409 KEY_COMMITTED`) is
// counted as the reader's own close once the read its landing starts draws the ask answered
// (`closedByReader`), which needs no press kept live.
test("guard: an answer's Retry outside an Inbox that lands with no answer to give hands the focus to the form's nearest focusable ancestor as the ask is read again", async () => {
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
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(view.getByTestId("main-content"));
  } finally {
    view.unmount();
  }
});
