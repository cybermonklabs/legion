import { afterEach, expect, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: one `fireEvent.change` puts the reader's words in the box; user-event's own typing and paste let this shell's background reads land outside the harness's act, and the row needs the words, not the keystrokes. Every press of this row is user-event's.
import { act, fireEvent, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import commentThreads from "../features/issue-page/threads/fixtures/comments-in.json";
import { buildIssuePath } from "../features/refs/page-routes";
import { awayAndBack, DRAFT, issue, releaseDrawnAgain, shellAt } from "./drawn-again-harness";
import { nextFrame } from "./frames";

afterEach(releaseDrawnAgain);

test("a reply the reader opened in a record keeps its words and takes the focus again when the shell draws it again", async () => {
  const thread = commentThreads.threads[0];
  const comment = thread === undefined ? undefined : thread.comment;
  expect(comment, "the fixture holds no comment thread").toBeDefined();
  const entry = comment?.id ?? "";
  shellAt(
    `${buildIssuePath({ key: issue.key, kind: "threads", record: entry })}?issue_page=new`,
    "threads",
    "settings"
  );

  const reader = userEvent.setup();
  const row = await waitFor(() => {
    const drawn = document.querySelector<HTMLElement>(`[data-thread-entry="${entry}"]`);
    expect(drawn, "the record drew no entry for the fixture's comment").not.toBeNull();
    return drawn as HTMLElement;
  });
  const open = row.querySelector<HTMLElement>("button[data-entry-reply]");
  expect(open, "the entry draws no Reply").not.toBeNull();
  await reader.click(open as HTMLElement);
  const field = await waitFor(() => {
    const box = document.querySelector<HTMLTextAreaElement>(
      `[data-thread-box="${entry}"] textarea`
    );
    expect(box, "Reply opened no box").not.toBeNull();
    return box as HTMLTextAreaElement;
  });
  await waitFor(() => expect(document.activeElement, "Reply took no focus").toBe(field));
  await act(async () => fireEvent.change(field, { target: { value: DRAFT } }));

  await awayAndBack("/settings");
  expect(
    document.querySelector(`[data-thread-box="${entry}"] textarea`),
    "the shell drew another box rather than the one the reader opened"
  ).toBe(field);
  expect(field.value, "the box drawn again lost the reader's words").toBe(DRAFT);
  await act(nextFrame);
  await act(nextFrame);
  await waitFor(
    () => expect(document.activeElement, "the reply drawn again took no focus").toBe(field),
    { timeout: 5_000 }
  );
});
