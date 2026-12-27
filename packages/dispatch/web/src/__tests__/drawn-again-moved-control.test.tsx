import { afterEach, expect, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { presetPath } from "../features/issue-page/issue-address";
import { THREADS_WORDS } from "../features/issue-page/page-words";
import { awayAndBack, issue, releaseDrawnAgain, shellAt } from "./drawn-again-harness";
import { nextFrame } from "./frames";

afterEach(releaseDrawnAgain);

test("a control the reader moved to keeps the focus when the shell draws the page again", async () => {
  shellAt(`${presetPath(issue.key, "threads")}?issue_page=new`, "threads", "priorities");

  const reader = userEvent.setup();
  await reader.click(await screen.findByRole("button", { name: THREADS_WORDS.new_thread }));
  const field = (await screen.findByRole("textbox", {
    name: THREADS_WORDS.message_box,
  })) as HTMLTextAreaElement;
  await waitFor(() => expect(document.activeElement).toBe(field));
  // The reader goes on to the composer's own recipient filter, as a press on it leaves the box.
  const chosen = await screen.findByRole("combobox", { name: THREADS_WORDS.chooser_filter });
  await reader.click(chosen);
  expect(document.activeElement, "the reader's move left the box for nothing").toBe(chosen);

  await awayAndBack("/priorities");
  await act(nextFrame);
  await act(nextFrame);
  await act(nextFrame);
  expect(
    document.activeElement,
    "the page drawn again took the focus from the control the reader was on"
  ).toBe(chosen);
});
