import type { Locator, Page } from "@playwright/test";

import { createAsk, createIssue, createProject } from "./api";
import { nextFrames } from "./frames";

export const PANELS = /\/assets\/panel-parts-[\w-]+\.js$/;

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

export async function bringPanels(page: Page, panels: HeldScript): Promise<void> {
  const came = page.waitForResponse((response) => PANELS.test(response.url()));
  panels.release();
  await page.evaluate(async (url) => {
    await import(url);
  }, (await came).url());
  await nextFrames(page);
}

export const focusWithin = (panel: Locator) =>
  panel.evaluate((node) => node.contains(document.activeElement));

export const presses: readonly {
  readonly by: string;
  readonly hasTouch: boolean;
  readonly press: (page: Page, trigger: Locator) => Promise<void>;
}[] = [
  { by: "a mouse", hasTouch: false, press: (_page, trigger) => trigger.click() },
  {
    by: "the keyboard",
    hasTouch: false,
    press: async (page, trigger) => {
      await trigger.focus();
      await page.keyboard.press("Enter");
    },
  },
  {
    by: "the Space key",
    hasTouch: false,
    press: async (page, trigger) => {
      await trigger.focus();
      await page.keyboard.press("Space");
    },
  },
  { by: "a finger", hasTouch: true, press: (_page, trigger) => trigger.tap() },
];
