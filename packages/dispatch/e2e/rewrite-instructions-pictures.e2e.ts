/** @stack real It takes each screen of Rewrite with instructions from the build against the server and the
 *  stand-in model, and the same screen from the approved preview's single file, whose back end is
 *  a stub in the page. */

import { spawnSync } from "node:child_process";
import { mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { type BrowserContext, type BrowserContextOptions, devices } from "@playwright/test";

import { createAsk, createIssue, createProject } from "./api";
import { instructed, rewriteRule, rewriteText, withKept } from "./ask-card";
import { setModelRules } from "./fake-model-helpers";
import { inboxPane } from "./inbox-pane";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const previewVariable = "DISPATCH_E2E_REWRITE_INSTRUCTIONS_PREVIEW";
const PREVIEW = process.env[previewVariable] ?? "";

test.skip(PREVIEW === "", `${previewVariable} must name the approved preview's single file`);
test.skip(!!process.env.PLAYWRIGHT_BASE_URL, "it seeds the stack's own server");

const PREVIEW_ASK_ID = "a5000000-0000-4000-8000-000000000005";
const QUESTION =
  "Go with B per the train for the R3 flip audit? B moves the refused-lease path onto the mirror's backoff now, A keeps the old retry loop until the audit lands. Train picked B on Tue but the audit owner hasn't signed off on the retry cap.";
const OPTIONS = [
  { description: "Backoff ships with the R3 flip.", label: "Go with B" },
  { description: "Retry loop stays till audit sign-off.", label: "Stay on A" },
];
const KEPT = {
  options: [
    { description: "Backoff retries ship with the R3 flip.", label: "Go with B" },
    {
      description: "The fixed retry loop stays until the flip audit is signed off.",
      label: "Stay on A",
    },
  ],
  question:
    "Should the mirror switch refused leases to backoff retries now, or wait for the R3 flip audit?\n\nToday, when the ledger refuses a lease, the mirror retries it in a fixed loop. B replaces that loop with backoff, where each retry waits longer than the last. A keeps the loop until the flip audit is done. The train chose B on Tuesday, but the audit owner has not yet approved the retry limit that B uses.",
};
const ASKER = {
  id: "8b3f2c1e-4d5a-4f6b-9c7d-1e2f3a4b5c6d",
  kind: "session" as const,
  origin: { session_title: "lease-mirror implementer" },
};
const ISSUE_TITLES = [
  "Ledger rollout",
  "Lease tool: dry-run flag",
  "Rollout order",
  "Lease tool: rollback",
  "Lease mirror: refused-lease retries",
];
const ASK_AGE_MS = 42 * 60_000;

const KEEP = "Keep the terms flip audit and the train.";
const RELABEL = "Rename the options.";
const KEYS_HINT = "Enter sends · Esc closes";

const SCREENS: readonly { name: string; context: BrowserContextOptions }[] = [
  { context: { viewport: { height: 1600, width: 1280 } }, name: "1280" },
  {
    context: {
      deviceScaleFactor: devices["iPhone 13"].deviceScaleFactor,
      hasTouch: true,
      isMobile: true,
      userAgent: devices["iPhone 13"].userAgent,
      viewport: { height: 1600, width: devices["iPhone 13"].viewport.width },
    },
    name: "390",
  },
];

const SHOTS = ["menu", "box", "box-typed", "box-too-long", "rewritten", "failed", "reopened"];
const HINTED: Readonly<Record<string, true>> = { box: true, "box-typed": true, reopened: true };
const SAME_SHARE = 0.0001;

async function shot(target: Locator, file: string): Promise<void> {
  await target.screenshot({ animations: "disabled", caret: "hide", path: file });
}

async function hideEditRecord(card: Locator): Promise<void> {
  const edited = card.locator("p", { hasText: /^Edited / });
  await expect(edited).toHaveCount(1);
  await edited.evaluateAll((all) => {
    for (const one of all) (one.parentElement as HTMLElement).style.display = "none";
  });
}

async function takeDeparted(
  page: Page,
  card: Locator,
  name: string,
  take: (name: string, target: Locator) => Promise<void>
): Promise<void> {
  await take(`departure-${name}`, card);
  await card.locator("[data-ask-rewrite-rule]").evaluateAll((all) => {
    for (const one of all) (one as HTMLElement).style.display = "none";
  });
  await page.evaluate(() => {
    const focused = document.activeElement;
    if (focused instanceof HTMLElement && focused.matches("[data-ask-menu-button]")) focused.blur();
  });
  await take(name, card);
}

async function walk(
  page: Page,
  card: Locator,
  take: (name: string, target: Locator) => Promise<void>
): Promise<void> {
  const option = card.locator("[data-ask-option]").first();
  const grab = async () => {
    await option.focus();
    await expect(option).toBeFocused();
  };
  const menu = page.locator("[data-ask-menu]");
  await card.locator("[data-ask-menu-button]").click();
  await expect(menu.locator('[data-ask-menu-item="rewrite-with-instructions"]')).toBeVisible();
  await take("menu", menu);
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);

  await grab();
  await page.keyboard.press("Shift+R");
  const field = card.locator("[data-rewrite-instructions-field]");
  await expect(field).toBeFocused();
  await take("box", card);
  await field.fill(KEEP);
  await take("box-typed", card);
  await field.fill("a".repeat(2_001));
  await page.keyboard.press("Enter");
  await expect(card.locator("[data-rewrite-instructions-refusal]")).toBeVisible();
  await take("box-too-long", card);

  await field.fill(KEEP);
  await page.keyboard.press("Enter");
  const badge = card.locator("[data-ask-rewrite]");
  await expect(badge).toHaveText("Rewritten", { timeout: 30_000 });
  await expect(card.locator("[data-ask-question]")).toContainText("The train chose B on Tuesday");
  await takeDeparted(page, card, "rewritten", take);

  await grab();
  await page.keyboard.press("Shift+R");
  await expect(field).toBeFocused();
  await field.fill(RELABEL);
  await page.keyboard.press("Enter");
  await expect(badge).toHaveText("Rewrite failed", { timeout: 30_000 });
  await expect(card.locator("[data-ask-question]")).toContainText("The train chose B on Tuesday");
  await hideEditRecord(card);
  await takeDeparted(page, card, "failed", take);
  await badge.click();
  await expect(field).toBeFocused();
  await expect(field).toHaveValue(RELABEL);
  await hideEditRecord(card);
  await takeDeparted(page, card, "reopened", take);
}

async function previewWalk(
  context: BrowserContext,
  screen: string,
  drawnDir: string,
  hiddenDir: string
): Promise<void> {
  const page = await context.newPage();
  await page.goto(`file://${PREVIEW}#/?item=${PREVIEW_ASK_ID}`);
  await page.addStyleTag({ content: ".ask-card-demo-banner { display: none !important; }" });
  const card = inboxPane(page).locator(`[data-ask-card="${PREVIEW_ASK_ID}"]`);
  await expect(card).toBeVisible();
  await walk(page, card, async (name, target) => {
    await shot(target, join(drawnDir, `${screen}-${name}.png`));
    const hint = page.getByText(KEYS_HINT, { exact: true });
    await expect(hint).toHaveCount(HINTED[name.replace(/^departure-/, "")] ? 1 : 0);
    await hint.evaluateAll((all) => {
      for (const one of all) (one as HTMLElement).style.display = "none";
    });
    await shot(target, join(hiddenDir, `${screen}-${name}.png`));
    await hint.evaluateAll((all) => {
      for (const one of all) (one as HTMLElement).style.display = "";
    });
  });
}

async function seedPreviewAsk(): Promise<{ askId: string; askedAt: number }> {
  await createProject({ default_assignee: "alice", key: "PANE", name: "Pane rollout" });
  let issueKey = "";
  for (const title of ISSUE_TITLES) {
    issueKey = (await createIssue({ assignee: "alice", force: true, project: "PANE", title })).key;
  }
  expect(issueKey).toBe("PANE-5");
  const ask = await createAsk(
    issueKey,
    { multiple: false, options: OPTIONS, question: QUESTION, urgency: "high" },
    { actor: ASKER, as: "agent" as const }
  );
  const [first, ...rest] = KEPT.options;
  await setModelRules([
    rewriteRule(withKept(rewriteText(KEPT.question, KEPT.options)), { contains: instructed(KEEP) }),
    rewriteRule(
      withKept(rewriteText(KEPT.question, [{ ...first, label: "Switch to backoff now" }, ...rest])),
      { contains: instructed(RELABEL) }
    ),
  ]);
  return { askId: ask.id, askedAt: Date.parse(ask.created_at) };
}

async function buildWalk(
  context: BrowserContext,
  screen: string,
  dir: string,
  seeded: { askId: string; askedAt: number }
): Promise<void> {
  const page = await context.newPage();
  await page.clock.install({ time: new Date(seeded.askedAt + ASK_AGE_MS) });
  await page.goto(`/?item=${seeded.askId}`);
  const card = inboxPane(page).locator(`[data-ask-card="${seeded.askId}"]`);
  await expect(card).toBeVisible();
  await walk(page, card, (name, target) => shot(target, join(dir, `${screen}-${name}.png`)));
}

interface PictureComparison {
  readonly name: string;
  readonly width: number;
  readonly height: number;
  readonly demoWidth: number;
  readonly demoHeight: number;
  readonly sizeMismatch: boolean;
  readonly share: number;
}

function pictureSize(file: string): { width: number; height: number } {
  const png = readFileSync(file);
  return { width: png.readUInt32BE(16), height: png.readUInt32BE(20) };
}

function comparePictures(
  names: readonly string[],
  builtDir: string,
  demoDir: string,
  outDir: string
): PictureComparison[] {
  mkdirSync(outDir, { recursive: true });
  return names.map((name) => {
    const filename = `${name}.png`;
    const built = join(builtDir, filename);
    const demo = join(demoDir, filename);
    const { width, height } = pictureSize(built);
    const { width: demoWidth, height: demoHeight } = pictureSize(demo);
    const sizeMismatch = width !== demoWidth || height !== demoHeight;
    let share = 1;
    if (!sizeMismatch) {
      const run = spawnSync(
        "bunx",
        ["pixelmatch@5.3.0", built, demo, join(outDir, filename), "0.1"],
        { encoding: "utf8" }
      );
      if (run.status !== 0 && run.status !== 66) {
        throw new Error(`pixelmatch failed for ${name}: ${run.stderr || run.error || run.status}`);
      }
      const changed = /different pixels: (\d+)/.exec(run.stdout)?.[1];
      if (changed === undefined) throw new Error(`pixelmatch returned no pixel count for ${name}`);
      share = Number(changed) / (width * height);
    }
    return { name, width, height, demoWidth, demoHeight, sizeMismatch, share };
  });
}

function shares(comparisons: readonly PictureComparison[]): string {
  return comparisons
    .map(
      (one) =>
        `${one.name}: ${(one.share * 100).toFixed(3)}%${one.sizeMismatch ? ` (size ${one.width}x${one.height}, the preview's ${one.demoWidth}x${one.demoHeight})` : ""}`
    )
    .join("; ");
}

for (const screen of SCREENS) {
  // SLOW(>=2s): two walks, the preview's and the build's, each with two rewrites, then seven
  test(`Rewrite with instructions draws each screen of its approved preview at ${screen.name} px, but the line of keys the build leaves out`, async ({
    browser,
  }, testInfo) => {
    test.setTimeout(240_000);
    const drawnDir = testInfo.outputPath("preview");
    const hiddenDir = testInfo.outputPath("preview-keys-hidden");
    const builtDir = testInfo.outputPath("built");
    for (const dir of [drawnDir, hiddenDir, builtDir]) mkdirSync(dir, { recursive: true });

    const preview = await browser.newContext(screen.context);
    try {
      await previewWalk(preview, screen.name, drawnDir, hiddenDir);
    } finally {
      await preview.close();
    }
    const seeded = await seedPreviewAsk();
    const alice = await asUser(browser, "alice", screen.context);
    try {
      await buildWalk(alice, screen.name, builtDir, seeded);
    } finally {
      await alice.close();
    }

    const names = SHOTS.map((name) => `${screen.name}-${name}`);
    const drawn = comparePictures(names, builtDir, drawnDir, testInfo.outputPath("compared"));
    const hidden = comparePictures(
      names,
      builtDir,
      hiddenDir,
      testInfo.outputPath("compared-keys-hidden")
    );
    console.log(`as the preview draws it: ${shares(drawn)}`);
    console.log(`with the preview's line of keys hidden: ${shares(hidden)}`);
    await testInfo.attach("compared", {
      body: JSON.stringify({ drawn, hidden }, null, 2),
      contentType: "application/json",
    });
    for (const one of hidden) {
      expect(one.sizeMismatch, shares(hidden)).toBe(false);
      expect(one.share, shares(hidden)).toBeLessThanOrEqual(SAME_SHARE);
    }
    for (const one of drawn) {
      const hinted = HINTED[one.name.slice(screen.name.length + 1)] === true;
      if (hinted) {
        expect(one.sizeMismatch || one.share > SAME_SHARE, shares(drawn)).toBe(true);
      } else {
        expect(one.sizeMismatch, shares(drawn)).toBe(false);
        expect(one.share, shares(drawn)).toBeLessThanOrEqual(SAME_SHARE);
      }
    }
  });
}
