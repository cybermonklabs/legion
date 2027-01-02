import type { Page } from "@playwright/test";

import { createAsk, createIssue, createProject } from "./api";
import { nextFrames } from "./frames";

export const PANELS = /\/assets\/panel-parts-[\w-]+\.js$/;
export const SEARCH = /\/assets\/SearchPalette-[\w-]+\.js$/;
export const CREATE_ISSUE = /\/assets\/CreateIssueDialog-[\w-]+\.js$/;
export const SHORTCUTS = /\/assets\/ShortcutHelp-[\w-]+\.js$/;

export async function seedFirstOpening(): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "First opening row" });
  await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Ship the panels?" },
    { actor: { id: "e2e-panel-first-opening", kind: "session" }, as: "agent" }
  );
}

export interface HeldScript {
  asked: Promise<void>;
  release: () => void;
}

export async function holdPanels(page: Page, script = PANELS): Promise<HeldScript> {
  const asked = Promise.withResolvers<void>();
  const released = Promise.withResolvers<void>();
  await page.route(script, async (route) => {
    asked.resolve();
    await released.promise;
    await route.continue();
  });
  return { asked: asked.promise, release: released.resolve };
}

export async function scriptComes(page: Page, release: () => void, script = PANELS): Promise<void> {
  const came = page.waitForResponse(script);
  release();
  await (await came).finished();
  await nextFrames(page);
}
