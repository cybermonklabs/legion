import { afterEach, expect, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import { presetPath } from "../features/issue-page/issue-address";
import { askRow, awayAndBack, issue, releaseDrawnAgain, shellAt } from "./drawn-again-harness";
import { nextFrame } from "./frames";

afterEach(releaseDrawnAgain);

test("a preset button the reader was on keeps the focus when the shell draws the page again", async () => {
  shellAt(`${presetPath(issue.key, "decisions")}?issue_page=new`, "asks", "broadcast");

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await waitFor(() => expect(askRow()).not.toBeNull());
  // A control of the page that belongs to no destination: the preset toolbar is a sibling of the
  // stage, so nothing but the page itself can give its focus back.
  const preset = await waitFor(() => {
    const button = document.querySelector<HTMLElement>('[data-testid="issue-presets"] button');
    expect(button, "the page drew no preset button").not.toBeNull();
    return button as HTMLElement;
  });
  await act(async () => preset.focus());
  expect(document.activeElement, "the reader's move left the preset for nothing").toBe(preset);

  await awayAndBack("/agents/broadcasts/b1");
  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await act(nextFrame);
  expect(
    document.querySelector('[data-testid="issue-presets"] button'),
    "the shell drew another toolbar rather than the one it had"
  ).toBe(preset);
  await waitFor(
    () =>
      expect(
        document.activeElement,
        "the page drawn again took the focus from the preset the reader was on"
      ).toBe(preset),
    { timeout: 5_000 }
  );
});
