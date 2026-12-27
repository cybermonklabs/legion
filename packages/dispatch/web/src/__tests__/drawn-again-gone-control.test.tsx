import { afterEach, expect, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import { presetPath } from "../features/issue-page/issue-address";
import {
  askRow,
  awayAndBack,
  focusedRow,
  issue,
  releaseDrawnAgain,
  shellAt,
} from "./drawn-again-harness";
import { nextFrame } from "./frames";

afterEach(releaseDrawnAgain);

test("the view opens on its own row again when the control the reader left cannot take the focus", async () => {
  shellAt(`${presetPath(issue.key, "decisions")}?issue_page=new`, "asks", "broadcasts");

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await waitFor(() => expect(askRow()).not.toBeNull());
  await waitFor(() => expect(focusedRow(), "the view opened on no row").toBe("ask-open"), {
    timeout: 5_000,
  });
  const row = askRow() as HTMLElement;
  // The reader goes on to a control of their own, which is gone by the time they come back.
  const gone = document.createElement("button");
  // Inside the page's main element, where the page keeps the reader's place.
  (document.querySelector('[data-testid="main-content"]') ?? document.body).append(gone);
  await act(async () => gone.focus());
  expect(document.activeElement, "the reader's move left the control for nothing").toBe(gone);
  gone.remove();

  await awayAndBack("/agents/broadcasts");
  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await act(nextFrame);
  await act(nextFrame);
  expect(askRow(), "the shell drew another row rather than the one it had").toBe(row);
  await waitFor(
    () =>
      expect(
        focusedRow(),
        "the view drawn again placed no focus where the reader's control had gone"
      ).toBe("ask-open"),
    { timeout: 5_000 }
  );
});
