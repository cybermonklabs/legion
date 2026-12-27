import { afterEach, expect, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { presetPath } from "../features/issue-page/issue-address";
import { THREADS_WORDS } from "../features/issue-page/page-words";
import { issue, releaseDrawnAgain, shellAt, steer } from "./drawn-again-harness";
import { nextFrame } from "./frames";

afterEach(releaseDrawnAgain);

test("only the last of two drawings in one frame places a focus", async () => {
  shellAt(`${presetPath(issue.key, "threads")}?issue_page=new`, "threads", "person");

  const reader = userEvent.setup();
  await reader.click(await screen.findByRole("button", { name: THREADS_WORDS.new_thread }));
  const box = (await screen.findByRole("textbox", {
    name: THREADS_WORDS.message_box,
  })) as HTMLElement;
  const filter = await screen.findByRole("combobox", { name: THREADS_WORDS.chooser_filter });
  await waitFor(() => expect(document.activeElement).toBe(box));

  // The frames are held so both drawings are waiting when the first runs. The reader is on the
  // filter for the first drawing and on the box for the second; the stale first drawing must not
  // be the one that places the focus.
  const frames: FrameRequestCallback[] = [];
  const queue = window.requestAnimationFrame;
  const drop = window.cancelAnimationFrame;
  window.requestAnimationFrame = ((run: FrameRequestCallback) =>
    frames.push(run)) as typeof window.requestAnimationFrame;
  window.cancelAnimationFrame = ((at: number) => {
    frames[at - 1] = () => {};
  }) as typeof window.cancelAnimationFrame;
  try {
    await act(async () => filter.focus());
    await act(async () => steer.navigate?.("/people/alice"));
    await act(async () => steer.navigate?.(-1));
    await act(async () => box.focus());
    await act(async () => steer.navigate?.("/people/alice"));
    await act(async () => steer.navigate?.(-1));
    await act(async () => {
      for (const run of [...frames]) run(0);
    });
  } finally {
    window.requestAnimationFrame = queue;
    window.cancelAnimationFrame = drop;
  }
  await act(nextFrame);
  expect(
    document.activeElement,
    "a drawing before the last one placed the focus the reader had left"
  ).not.toBe(filter);
  expect(
    document.activeElement,
    "the last drawing did not restore the control the reader was on"
  ).toBe(box);
});
