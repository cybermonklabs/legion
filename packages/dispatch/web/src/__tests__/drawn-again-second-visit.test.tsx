import { afterEach, expect, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import { presetPath } from "../features/issue-page/issue-address";
import { focusPageMain } from "../features/shell/roving";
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

test("a second visit to the row an address names takes that row again", async () => {
  const plain = `${presetPath(issue.key, "decisions")}?issue_page=new`;
  shellAt(`${plain}&ask=ask-open`, "asks");

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await waitFor(() => expect(askRow()).not.toBeNull());
  await waitFor(() => expect(focusedRow(), "the address took no row").toBe("ask-open"), {
    timeout: 5_000,
  });
  const row = askRow();

  // Away to the view's own address and back to the one that names the row: a new history entry,
  // which is a following of its own, over the tree the view already held.
  await act(async () => steer.navigate?.(plain));
  await act(async () => focusPageMain(screen.getByTestId("main-content")));
  await act(async () => steer.navigate?.(`${plain}&ask=ask-open`));
  await act(nextFrame);
  await act(nextFrame);
  expect(askRow(), "the view drew another row rather than the one it had").toBe(row);
  await waitFor(() => expect(focusedRow(), "the second visit took no row").toBe("ask-open"), {
    timeout: 5_000,
  });
});
