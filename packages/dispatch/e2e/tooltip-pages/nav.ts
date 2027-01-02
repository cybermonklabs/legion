import type { Locator, Page } from "@playwright/test";
import { NAVIGATION } from "../page-column";
import { navigationShortcuts as keys } from "../tooltip-expected/nav";

export const navigationShell = (page: Page) => page.locator(NAVIGATION);

export type NavigationTooltip = { name: string; trigger: Locator; key: string | RegExp };

export function navigationTooltips(
  page: Page,
  { compact = false, workspace = false } = {}
): NavigationTooltip[] {
  const shell = navigationShell(page);
  const nav = shell.getByRole("navigation", { name: "Navigation", exact: true });
  return [
    {
      name: "search",
      trigger: shell.getByRole("button", { name: "Search", exact: true }),
      key: keys.search,
    },
    {
      name: "new issue",
      trigger: shell.getByRole("button", { name: "New issue", exact: true }),
      key: keys.newIssue,
    },
    ...(!compact
      ? [
          {
            name: "hide sidebar",
            trigger: shell.getByRole("button", { name: "Hide sidebar", exact: true }),
            key: keys.hideSidebar,
          },
        ]
      : []),
    { name: "inbox", trigger: nav.getByRole("link", { name: /^Inbox\b/u }), key: keys.inbox },
    ...(!compact
      ? [
          {
            name: "peek",
            trigger: nav.getByRole("button", {
              name: "Peek at the inbox without leaving this page",
              exact: true,
            }),
            key: keys.peek,
          },
        ]
      : []),
    { name: "agents", trigger: nav.getByRole("link", { name: /^Agents\b/u }), key: keys.agents },
    {
      name: "pinned agent",
      trigger: nav.getByRole("link", { name: "Running Planner", exact: true }),
      key: "Enter",
    },
    {
      name: "unpin agent",
      trigger: nav.getByRole("button", { name: "Unpin Planner from the sidebar", exact: true }),
      key: "Enter",
    },
    ...(workspace
      ? [
          {
            name: "agent workspace",
            trigger: nav.getByRole("link", { name: "Agent workspace", exact: true }),
            key: "Enter",
          },
        ]
      : []),
    {
      name: "issues",
      trigger: nav.getByRole("link", { name: /^Issues\b/u }),
      key: "Enter",
    },
    {
      name: "priorities",
      trigger: nav.getByRole("link", { name: /^Priorities\b/u }),
      key: "Enter",
    },
    { name: "pinned issue", trigger: nav.locator('a[href="/issues/CORE-1"]'), key: "Enter" },
    {
      name: "project",
      trigger: nav.getByRole("link", { name: /^Project CORE\b/u }),
      key: "Enter",
    },
    {
      name: "settings",
      trigger: nav.getByRole("link", { name: "Settings", exact: true }),
      key: keys.settings,
    },
  ];
}
