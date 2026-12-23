import { expect } from "@playwright/test";
import { navRoot } from "../nav-column";
import { type NavScene, seedNavColumn } from "../nav-seed";
import type { TooltipPage } from "./types";

export const navigationTooltipPage: TooltipPage<NavScene> = {
  seed: seedNavColumn,
  callers: [
    { name: "Navigation Inbox", visit: { path: () => "/", trigger: (page) => page.locator(`${navRoot} a[href="/"]`) } },
    { name: "Navigation Agents", visit: { path: () => "/", trigger: (page) => page.locator(`${navRoot} a[href="/agents"]`) } },
    { name: "Navigation project", visit: { path: () => "/", trigger: (page) => page.locator(`${navRoot} a[href="/projects/NAV"]`) } },
    { name: "Navigation pinned issue", visit: { path: () => "/", trigger: (page, scene) => page.locator(`${navRoot} a[href="/issues/${scene.issues[0]}"]`) } },
    { name: "Navigation Priorities", visit: { path: () => "/", trigger: (page) => page.locator(`${navRoot} a[href="/priorities"]`) } },
    { name: "Navigation Delivery", visit: { path: () => "/", trigger: (page) => page.locator(`${navRoot} a[href="/delivery"]`) } },
    { name: "Navigation Pipeline", visit: { path: () => "/", trigger: (page) => page.locator(`${navRoot} a[href="/pipeline"]`) } },
    { name: "Navigation Settings", visit: { path: () => "/", trigger: (page) => page.locator(`${navRoot} a[href="/settings"]`) } },
    { name: "Navigation pinned agent", visit: { path: () => "/", trigger: (page, scene) => page.locator(`${navRoot} a[href="/agents/${scene.running}/live"]`) } },
    {
      name: "Navigation agent workspace",
      visit: {
        path: (scene) => `/agents/${scene.running}/live`,
        prepare: async (page) => {
          await page.locator(`${navRoot} a[href="/settings"]`).click();
        },
        trigger: (page) => page.getByRole("link", { name: "Agent workspace", exact: true }),
      },
    },
    { name: "Navigation Peek", visit: { path: () => "/settings", trigger: (page) => page.getByRole("button", { name: "Peek at the inbox without leaving this page", exact: true }) } },
    { name: "Navigation Hide sidebar", visit: { path: () => "/", trigger: (page) => page.getByRole("button", { name: "Hide sidebar", exact: true }) } },
    {
      name: "Navigation issue-page shell Inbox",
      visit: {
        path: (scene) => `/issues/${scene.issues[0]}?issue_page=new`,
        prepare: async (page) => {
          const button = page.getByRole("button", { name: "Open navigation" });
          await expect(button).toBeVisible();
          await button.click();
        },
        trigger: (page) => page.locator(`${navRoot} a[href="/"]`),
      },
    },
  ],
};
