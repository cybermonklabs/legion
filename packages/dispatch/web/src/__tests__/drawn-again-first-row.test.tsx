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

test("a view with no addressed item opens on its first row again when the shell draws it again", async () => {
  shellAt(`${presetPath(issue.key, "decisions")}?issue_page=new`, "asks");

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await waitFor(() => expect(askRow()).not.toBeNull());
  await waitFor(() => expect(focusedRow(), "the view opened on no row").toBe("ask-open"), {
    timeout: 5_000,
  });
  const row = askRow();

  await awayAndBack();
  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await act(nextFrame);
  expect(askRow(), "the shell drew another row rather than the one it had").toBe(row);
  await waitFor(
    () => expect(focusedRow(), "the view drawn again opened on no row").toBe("ask-open"),
    { timeout: 5_000 }
  );
});
