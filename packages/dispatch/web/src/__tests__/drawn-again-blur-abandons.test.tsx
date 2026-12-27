import { afterEach, expect, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import { presetPath } from "../features/issue-page/issue-address";
import { askRow, awayAndBack, issue, releaseDrawnAgain, shellAt } from "./drawn-again-harness";
import { nextFrame } from "./frames";

afterEach(releaseDrawnAgain);

test("a later drawing gives back nothing the reader deliberately left", async () => {
  // The two browser rows that caught this blur the page's focus to the page itself and then let
  // a later drawing happen; the page must not hand the row they left back to them.
  shellAt(`${presetPath(issue.key, "decisions")}?issue_page=new`, "asks", "machine");

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await waitFor(() => expect(askRow()).not.toBeNull());
  const row = askRow() as HTMLElement;
  await act(async () => row.focus());
  expect(document.activeElement, "the reader was not on the row").toBe(row);
  // A deliberate blur: the row is still drawn, the reader simply left it.
  await act(async () => row.blur());
  expect(document.activeElement === document.body, "the blur left the focus somewhere").toBe(true);

  await awayAndBack("/machines/m1");
  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await act(nextFrame);
  await act(nextFrame);
  expect(
    document.activeElement,
    "a later drawing handed back the row the reader had deliberately left"
  ).not.toBe(row);
});
