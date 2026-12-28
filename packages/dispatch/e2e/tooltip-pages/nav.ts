import type { Page } from "@playwright/test";

export function navigationTooltips(page: Page) {
  const shell = page.locator('aside[aria-label="Navigation"]');
  const nav = shell.getByRole("navigation", { name: "Navigation" });
  return [
    { name: "search", trigger: shell.getByRole("button", { name: /^Search/ }), key: /K/i },
    { name: "new issue", trigger: shell.getByRole("button", { name: /^New issue/ }), key: /c/i },
    {
      name: "hide sidebar",
      trigger: shell.getByRole("button", { name: "Hide sidebar" }),
      key: /Shift\+S/,
    },
    { name: "inbox", trigger: nav.getByRole("link", { name: /^Inbox/ }), key: /g i/ },
    { name: "peek", trigger: nav.getByRole("button", { name: /^Peek/ }), key: /i/ },
    { name: "agents", trigger: nav.locator('a[href="/agents"]'), key: /g a/ },
    { name: "priorities", trigger: nav.locator('a[href="/priorities"]'), key: /Enter/ },
    { name: "settings", trigger: nav.locator('a[href="/settings"]'), key: /g s/ },
    { name: "project", trigger: nav.locator('a[href="/projects/CORE"]'), key: /Enter/ },
    { name: "pinned issue", trigger: nav.locator('a[href="/issues/CORE-1"]'), key: /Enter/ },
    { name: "pinned agent", trigger: nav.getByRole("link", { name: "Planner" }), key: /Enter/ },
    {
      name: "unpin agent",
      trigger: nav.getByRole("button", { name: "Unpin Planner from the sidebar" }),
      key: /Enter/,
    },
  ];
}
