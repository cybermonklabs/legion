import { afterEach, expect, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import { presetPath } from "../features/issue-page/issue-address";
import {
  askRow,
  focusedRow,
  issue,
  releaseDrawnAgain,
  shellAt,
  steer,
} from "./drawn-again-harness";
import { nextFrame } from "./frames";

afterEach(releaseDrawnAgain);

test("removing the focused control is not the reader leaving it", async () => {
  // A removal sheds the focus without the reader doing anything, so it ends no placing: the page
  // still opens on its own row for the drawing that follows.
  shellAt(`${presetPath(issue.key, "decisions")}?issue_page=new`, "asks", "replies");

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await waitFor(() => expect(askRow()).not.toBeNull());
  await waitFor(() => expect(focusedRow(), "the view opened on no row").toBe("ask-open"), {
    timeout: 5_000,
  });
  const gone = document.createElement("button");
  (document.querySelector('[data-testid="main-content"]') ?? document.body).append(gone);
  await act(async () => gone.focus());

  await act(async () => steer.navigate?.("/replies"));
  await act(async () => gone.remove());
  await act(async () => steer.navigate?.(-1));
  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await act(nextFrame);
  await act(nextFrame);
  await waitFor(
    () =>
      expect(focusedRow(), "the removal was read as the reader leaving the page").toBe("ask-open"),
    { timeout: 5_000 }
  );
});
