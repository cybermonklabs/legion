/** @stack real It takes each screen of Rewrite with instructions from the build against the server and the
 *  stand-in model, and the same screen from the approved preview's single file, whose back end is
 *  a stub in the page. */

import { mkdirSync } from "node:fs";
import { join } from "node:path";

import { type BrowserContext, type BrowserContextOptions, devices } from "@playwright/test";

import { createAsk, createIssue, createProject } from "./api";
import { instructed, rewriteRule, rewriteText, withKept } from "./ask-card";
import { comparePictures, type PictureComparison } from "./ask-card-pictures-diff";
import { askCardPicturesVariable } from "./configurations";
import { setModelRules } from "./fake-model-helpers";
import { inboxPane } from "./inbox-pane";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * Rewrite with instructions laid beside its approved preview (check c-card of
 * dispatch://INFRA-8756), as the ask card's pictures are laid beside the demo's
 * (`ask-card-pictures.e2e.ts`): the preview's PANE-5 ask, in the preview's own words, seeded into
 * the real stack, and each screen the preview draws of it taken from both, in the Inbox's reading
 * column at 1280 px and its reading view at 390 px - the menu, the box empty, with words, refusing
 * 2,001 characters, the rewrite in place, a run the rules stop, and the box opened again from its
 * badge - each picture the card's (the menu's, for the menu), with its share of changed pixels
 * (`ask-card-pictures-diff.ts`).
 *
 * The build differs from the preview on purpose in three ways. It leaves out the preview's line
 * "Enter sends · Esc closes" at the end of the box's ready choices: a control carries no help text
 * (packages/dispatch/AGENTS.md). So each screen is compared twice: as the preview draws it, where
 * only the screens that show that line may differ; and with that line taken out of the preview's
 * layout, where none may. Below 1280 px it draws the rule that stopped or kept a run on a line
 * under the badge, and Escape and a send give the focus back to the card's Rewrite control: each
 * screen after a send or a run is taken as drawn (`departure-`) and then with those two set aside
 * (`takeDeparted`). The preview's corner note that its back end is stubbed is hidden in both, since
 * it is the preview's own and stands over the card at 390 px; so is the ask's edit record on the
 * two screens after the first rewrite (`hideEditRecord` says why).
 *
 * DISPATCH_E2E_REWRITE_INSTRUCTIONS_PREVIEW names the agreed preview's single file: the file
 * `rewrite-instructions-demo.html` of dispatch://INFRA-8756, sha256 f04c41e3c183…, which
 * `e2e/rewrite-instructions-demo/single-file.ts` of the prototype branch built. A file built again
 * from that branch holds other bytes, so it is not the preview the owner agreed. The row runs
 * only where the command names the pictures' project and that file.
 */

const previewVariable = "DISPATCH_E2E_REWRITE_INSTRUCTIONS_PREVIEW";
const PREVIEW = process.env[previewVariable] ?? "";

test.skip(
  process.env[askCardPicturesVariable] !== "1" || PREVIEW === "",
  "the preview's pictures run only where the command names their project, " +
    `\`--project=ask-card-pictures\`, and ${previewVariable} names the preview's single file`
);
test.skip(!!process.env.PLAYWRIGHT_BASE_URL, "it seeds the stack's own server");

/** The preview's ask and the one seeded from it: the preview's `RETRIES_ASK_ID`, its question,
 *  options and asker, and the rewrite its stub gives an instruction that says "keep"
 *  (`web/src/demo/seed.ts` of the prototype branch, at 9980681). */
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
/** The preview's issues, PANE-1 to PANE-5, whose fifth holds the ask. */
const ISSUE_TITLES = [
  "Ledger rollout",
  "Lease tool: dry-run flag",
  "Rollout order",
  "Lease tool: rollback",
  "Lease mirror: refused-lease retries",
];
/** How old the preview's ask is on its fixed clock. */
const ASK_AGE_MS = 42 * 60_000;

/** The instructions each walk sends: one the preview's stub answers with `KEPT`, and one that asks
 *  to change the options' labels, which a rewrite does not do. */
const KEEP = "Keep the terms flip audit and the train.";
const RELABEL = "Rename the options.";
/** The preview's line under the box's field that the build leaves out. */
const KEYS_HINT = "Enter sends · Esc closes";

/** The two screens, each a fresh context of its own for the preview and for the build: 1280 px
 *  and the iPhone 13's 390 px, each tall enough that the whole card is in view. A card taller
 *  than the window is drawn only down to the reading pane's end, which stands lower in the build
 *  than in the preview, so a picture of it would compare where each page cuts it off rather than
 *  the card. */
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

/** The screens each walk takes, in order, and those of them that show the box's ready choices
 *  with no count beside them, where the preview draws `KEYS_HINT`. */
const SHOTS = ["menu", "box", "box-typed", "box-too-long", "rewritten", "failed", "reopened"];
const HINTED: Readonly<Record<string, true>> = { box: true, "box-typed": true, reopened: true };
/** The most of a picture that may differ where the two draw the same screen. Measured at
 *  1184a6a4 in three runs (`--repeat-each=3`): every comparison that should match, with the line
 *  of keys hidden and the screens that never show it, changed 0 pixels at both widths. The bound
 *  stands just above that, at 0.01% (5 pixels of the menu's picture, the smallest, and 33 of the
 *  smallest card's), and well below the smallest difference the line of keys made, 334 pixels,
 *  0.082%, on the 1280 px box opened again. */
const SAME_SHARE = 0.0001;

/** Takes one picture of `target` into `file`. */
async function shot(target: Locator, file: string): Promise<void> {
  await target.screenshot({ animations: "disabled", caret: "hide", path: file });
}

/**
 * Takes the ask's edit record out of the card's layout (`AskEditHistory`): "Edited" with the time
 * of the rewrite the walk applied, and the agent's wording behind "Show 1 previous version". The
 * record differs for the two pages' set-up, not for the screen: the preview's stub keeps no
 * earlier wording, so it draws no "Show 1 previous version", and the build's page reads the edit's
 * time from the server's clock, which is 42 minutes behind the page's own (`buildWalk`), so it
 * reads "Edited 42 minutes ago" where the preview reads "Edited just now".
 */
async function hideEditRecord(card: Locator): Promise<void> {
  const edited = card.locator("p", { hasText: /^Edited / });
  await expect(edited).toHaveCount(1);
  await edited.evaluateAll((all) => {
    for (const one of all) (one.parentElement as HTMLElement).style.display = "none";
  });
}

/**
 * Takes `card` into `departure-<name>` as the page draws it, then sets aside the two ways the build
 * departs from the agreed preview, so `name` compares: below 1280 px the line under the badge that
 * says the rule which stopped or kept a run (`data-ask-rewrite-rule`), taken out of the layout; and
 * the focus that Escape and a send give back to the card's Rewrite control, taken off it. The
 * preview draws neither, so its `departure-` pictures show what it draws in their place.
 */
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

/**
 * The walk both pages make on the card `card`, taking each screen of `SHOTS` with `take`: the
 * menu by its chevron; Shift+R's box, empty, with `KEEP`, and refusing 2,001 characters; `KEEP`
 * sent, and the rewrite in place; `RELABEL` sent, and Rewrite failed; and the box opened again
 * from that badge with `RELABEL` selected.
 */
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

/** The preview's walk at `screen`: each picture as it draws it into `drawnDir`, and with its keys
 *  line hidden into `hiddenDir`. */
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
    // The line is drawn exactly where the walk expects it, and nowhere else; a departure's
    // picture is of its screen (`takeDeparted`).
    await expect(hint).toHaveCount(HINTED[name.replace(/^departure-/, "")] ? 1 : 0);
    // Gone from the layout, as the build leaves it out, so a line it wrapped onto goes too.
    await hint.evaluateAll((all) => {
      for (const one of all) (one as HTMLElement).style.display = "none";
    });
    await shot(target, join(hiddenDir, `${screen}-${name}.png`));
    await hint.evaluateAll((all) => {
      for (const one of all) (one as HTMLElement).style.display = "";
    });
  });
}

/** Seeds the preview's ask into the stack - its project, issues, asker and words - with the
 *  stand-in's answer to each walk's instructions, and answers its id and when it was asked. The
 *  asker is no live session, as the preview draws it (its dot is hollow), so a Rewrite asks it no
 *  side question and the card's thread stays as the preview's does. */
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

/** The build's walk at `screen` on a fresh seed, each picture into `dir`. */
async function buildWalk(
  context: BrowserContext,
  screen: string,
  dir: string,
  seeded: { askId: string; askedAt: number }
): Promise<void> {
  const page = await context.newPage();
  // The page reads the time the preview's fixed clock does, so the card draws the same age.
  await page.clock.install({ time: new Date(seeded.askedAt + ASK_AGE_MS) });
  await page.goto(`/?item=${seeded.askId}`);
  const card = inboxPane(page).locator(`[data-ask-card="${seeded.askId}"]`);
  await expect(card).toBeVisible();
  await walk(page, card, (name, target) => shot(target, join(dir, `${screen}-${name}.png`)));
}

/** Each comparison's line, for a failure's message. */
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
  // comparisons twice over.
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
    // With its line of keys hidden the preview draws every screen as the build does.
    for (const one of hidden) {
      expect(one.sizeMismatch, shares(hidden)).toBe(false);
      expect(one.share, shares(hidden)).toBeLessThanOrEqual(SAME_SHARE);
    }
    // As it draws them, only the screens that show that line differ, and each of those does: by
    // its pixels where the line stands beside the ready choices (1280 px), or by its height where
    // it takes a line of its own (390 px).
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
