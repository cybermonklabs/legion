import { expect } from "bun:test";
import { waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

import { userPreferenceStorageKey } from "../features/shell/userPreference";

export const ALICE_DETAILS_KEY = userPreferenceStorageKey("alice", "issue.details");

export async function openIssueDetails(user: UserEvent): Promise<HTMLElement> {
  const sidebar = await waitFor(() => {
    const groups = document.querySelector<HTMLElement>("[data-issue-sidebar]");
    if (groups === null) throw new Error("The issue properties did not mount.");
    return groups;
  });
  const fold = sidebar.closest("[data-sidebar-fold]");
  const toggle = fold?.querySelector<HTMLButtonElement>("button[aria-controls]");
  if (toggle?.getAttribute("aria-expanded") === "false") await user.click(toggle);
  expect(sidebar).toBeVisible();
  return sidebar;
}

export function issueSidebarFold(): HTMLButtonElement {
  const toggle = document.querySelector<HTMLButtonElement>(
    "[data-sidebar-fold] > button[aria-controls]"
  );
  if (toggle === null) throw new Error("The page did not draw a properties fold.");
  return toggle;
}

export function sidebarRow(sidebar: HTMLElement, label: string): HTMLElement {
  const row = sidebar.querySelector<HTMLElement>(`[data-sidebar-row="${label}"]`);
  if (row === null) throw new Error(`The issue properties did not draw ${label}.`);
  return row;
}
