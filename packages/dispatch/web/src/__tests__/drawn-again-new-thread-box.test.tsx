import { afterEach, expect, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: one `fireEvent.change` puts the reader's words in the box; user-event's own typing and paste let this shell's background reads land outside the harness's act, and the row needs the words, not the keystrokes. Every press of this row is user-event's.
import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { presetPath } from "../features/issue-page/issue-address";
import { THREADS_WORDS } from "../features/issue-page/page-words";
import { awayAndBack, DRAFT, issue, releaseDrawnAgain, shellAt } from "./drawn-again-harness";
import { nextFrame } from "./frames";

afterEach(releaseDrawnAgain);

test("a box the reader opened keeps its words and takes the focus again when the shell draws it again", async () => {
  shellAt(`${presetPath(issue.key, "threads")}?issue_page=new`, "threads", "agents");

  const reader = userEvent.setup();
  await reader.click(await screen.findByRole("button", { name: THREADS_WORDS.new_thread }));
  const field = (await screen.findByRole("textbox", {
    name: THREADS_WORDS.message_box,
  })) as HTMLTextAreaElement;
  await waitFor(() => expect(document.activeElement).toBe(field));
  await act(async () => fireEvent.change(field, { target: { value: DRAFT } }));
  expect(field.value, "the reader's words did not reach the box").toBe(DRAFT);

  await awayAndBack("/agents");
  expect(
    await screen.findByRole("textbox", { name: THREADS_WORDS.message_box }),
    "the shell drew another box rather than the one the reader opened"
  ).toBe(field);
  expect(field.value, "the box drawn again lost the reader's words").toBe(DRAFT);
  await act(nextFrame);
  await act(nextFrame);
  await waitFor(
    () => expect(document.activeElement, "the box drawn again took no focus").toBe(field),
    { timeout: 5_000 }
  );
});
