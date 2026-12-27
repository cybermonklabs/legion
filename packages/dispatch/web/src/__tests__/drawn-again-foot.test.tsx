import { afterEach, expect, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import { presetPath } from "../features/issue-page/issue-address";
import { awayAndBack, issue, releaseDrawnAgain, shellAt } from "./drawn-again-harness";
import { nextFrame } from "./frames";

afterEach(releaseDrawnAgain);

test("a view that draws only its foot takes the foot's focus again when the shell draws it again", async () => {
  shellAt(`${presetPath(issue.key, "decisions")}?issue_page=new`, "foot", "machines");

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  const foot = await waitFor(() => {
    const control = document.querySelector<HTMLElement>("[data-decisions-foot] button");
    expect(control, "the view drew no foot").not.toBeNull();
    return control as HTMLElement;
  });
  expect(
    document.querySelectorAll("[data-decisions-body] [data-node-row]"),
    "the view drew a row, so its foot is not what the opening places"
  ).toHaveLength(0);
  await waitFor(() => expect(document.activeElement, "the view opened on no foot").toBe(foot), {
    timeout: 5_000,
  });

  await awayAndBack("/machines");
  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await act(nextFrame);
  expect(
    document.querySelector("[data-decisions-foot] button"),
    "the shell drew another foot rather than the one it had"
  ).toBe(foot);
  await waitFor(
    () => expect(document.activeElement, "the view drawn again left its foot unfocused").toBe(foot),
    { timeout: 5_000 }
  );
});
