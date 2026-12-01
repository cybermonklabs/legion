import { expect } from "bun:test";
import { waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

import { userPreferenceStorageKey } from "../features/shell/userPreference";

/** Where alice's browser kept today's issue header's Details open (`issue.details`). A row that
 *  opened Details removed it when it ended; the sidebar that took Details' place holds whether
 *  it is open in the page's own state, so nothing is stored for it. */
export const ALICE_DETAILS_KEY = userPreferenceStorageKey("alice", "issue.details");

/**
 * The issue page's sidebar, where every property today's header kept behind Details now stands
 * (dispatch://INFRA-6758; the design's Part 2, 11.2). Nothing is behind a Details panel: the
 * groups always show, and where the page folds them under the header, from 761 to 1279 px
 * (`SidebarFold`), this opens the fold as a reader does, by the control that names the box the
 * groups stand in.
 */
export async function openIssueDetails(user: UserEvent): Promise<HTMLElement> {
  // The header draws the groups into the page's slot through a portal, so they arrive in the
  // commit after the slot is mounted.
  await waitFor(() => expect(document.querySelector("[data-issue-sidebar]")).not.toBeNull());
  const sidebar = document.querySelector<HTMLElement>("[data-issue-sidebar]");
  if (sidebar === null) throw new Error("the page drew no sidebar");
  const folded = sidebar.closest<HTMLElement>("[hidden]");
  if (folded !== null) {
    const fold = folded.ownerDocument.querySelector<HTMLElement>(
      `button[aria-controls="${folded.id}"]`
    );
    if (fold === null) throw new Error("the sidebar's fold has no control to open it");
    await user.click(fold);
  }
  expect(sidebar).toBeVisible();
  return sidebar;
}
