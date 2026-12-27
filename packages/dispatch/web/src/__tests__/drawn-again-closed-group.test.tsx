import { afterEach, expect, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { presetPath } from "../features/issue-page/issue-address";
import { awayAndBack, issue, releaseDrawnAgain, shellAt } from "./drawn-again-harness";
import { nextFrame } from "./frames";

afterEach(releaseDrawnAgain);

test("a group the reader closed stays closed when the shell draws the page again", async () => {
  shellAt(`${presetPath(issue.key, "decisions")}?issue_page=new#b-untied`, "foot", "delivery");

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  const group = await waitFor(() => {
    const control = document.querySelector<HTMLElement>("[data-decisions-foot] button");
    expect(control, "the view drew no foot").not.toBeNull();
    return control as HTMLElement;
  });
  await waitFor(() =>
    expect(
      group.getAttribute("aria-expanded"),
      "the address did not open the group its decision is behind"
    ).toBe("true")
  );
  const reader = userEvent.setup();
  await reader.click(group);
  await waitFor(() =>
    expect(group.getAttribute("aria-expanded"), "the reader's press did not close the group").toBe(
      "false"
    )
  );

  await awayAndBack("/delivery");
  await act(nextFrame);
  await act(nextFrame);
  expect(
    document.querySelector("[data-decisions-foot] button"),
    "the shell drew another foot rather than the one it had"
  ).toBe(group);
  expect(
    group.getAttribute("aria-expanded"),
    "the page drawn again opened the group the reader had closed"
  ).toBe("false");
});
