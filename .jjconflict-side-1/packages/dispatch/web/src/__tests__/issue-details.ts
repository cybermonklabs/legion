import { expect } from "bun:test";
import { screen, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

import { userPreferenceStorageKey } from "../features/shell/userPreference";

export const ALICE_DETAILS_KEY = userPreferenceStorageKey("alice", "issue.details");

export async function openIssueDetails(user: UserEvent): Promise<HTMLElement> {
  const header = await screen.findByTestId("issue-header");
  const details = within(header).getByRole("button", { name: "Details" });
  if (details.getAttribute("aria-expanded") !== "true") await user.click(details);
  const panel = await within(header).findByTestId("issue-details");
  expect(panel).toBeVisible();
  return panel;
}
