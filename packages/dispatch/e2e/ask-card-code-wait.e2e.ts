/** @stack real a document whose question card's script is held back, refused or already loaded */
import { expect, type Page, test } from "@playwright/test";

import { answerAsk, createComment, createIssue, createNamedVersion, createProject } from "./api";
import { blockId, documentEditor, indexedBlockAsk } from "./editor";
import { resetDatabase } from "./reset";
import { navigateInApp } from "./sends";
import { signIn } from "./users";

const PROJECT = "WAIT";
const QUESTION_BLOCK = "wait-question";
const ABOVE = "Above the question, the reader starts here.";
const BELOW = "Below the question, this text waits for the card.";
const FAR_HEADING = "Far heading";
const FILLER = Array.from(
  { length: 40 },
  (_, line) => `Filler paragraph ${line + 1} keeps the far heading out of view.`
);

function askBlock(id: string, question: string, indent = ""): string {
  return [
    `:::ask{#${id} urgency="high" multiple="false"}`,
    question,
    "",
    "- North: Move it north.",
    "- South: Move it south.",
    ":::",
  ]
    .map((line) => (line === "" ? line : `${indent}${line}`))
    .join("\n");
}

const WAITING_SPEC = [
  "# Card wait",
  ABOVE,
  askBlock(QUESTION_BLOCK, "Which way should the ledger move?"),
  "## After the question",
  BELOW,
  ...FILLER,
  `## ${FAR_HEADING}`,
  "The far heading's own text.",
  "",
].join("\n\n");

const CARD_CODE =
  /\/(?:assets\/AskCard-[^/?]+\.js|src\/features\/inbox\/AskCard\.tsx)(?:\?[^/]*)?$/;

interface CardCode {
  readonly requested: Promise<void>;
  release(): void;
}

async function cardCode(page: Page, refuse = false): Promise<CardCode> {
  const requested = Promise.withResolvers<void>();
  const released = Promise.withResolvers<void>();
  let refusing = refuse;
  await page.route(CARD_CODE, async (route) => {
    requested.resolve();
    if (refusing) {
      await route.abort();
      return;
    }
    await released.promise;
    await route.continue();
  });
  return {
    release: () => {
      refusing = false;
      released.resolve();
    },
    requested: requested.promise,
  };
}

async function watchWaits(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const seen = { rows: 0, scrolls: [] as [string, number][], waiting: 0 };
    Object.assign(window, { __cardWait: seen });
    new MutationObserver(() => {
      if (document.querySelector("[data-ask-cards-waiting]") !== null) seen.waiting += 1;
      if (document.querySelector("[data-ask-cards-rows]") !== null) seen.rows += 1;
    }).observe(document, { attributes: true, childList: true, subtree: true });
    addEventListener(
      "scroll",
      (event) => {
        const box = event.target instanceof Element ? event.target : document.scrollingElement;
        if (box === null) return;
        const named = box.closest("[data-testid]")?.getAttribute("data-testid");
        const label = box === document.scrollingElement ? "page" : (named ?? box.tagName);
        seen.scrolls.push([label, Math.round(box.scrollTop)]);
      },
      true
    );
  });
}

interface Waits {
  rows: number;
  scrolls: [string, number][];
  waiting: number;
}

function waits(page: Page): Promise<Waits> {
  return page.evaluate(() => (window as unknown as { __cardWait: Waits }).__cardWait);
}

function documentScrolls(seen: Waits, margin = false): Map<string, number[]> {
  const boxes = new Map<string, number[]>();
  for (const [box, top] of seen.scrolls) {
    if (!margin && box.includes("margin")) continue;
    boxes.set(box, [...(boxes.get(box) ?? []), top]);
  }
  return boxes;
}

async function seed(spec = WAITING_SPEC): Promise<{ artifactId: string; issueKey: string }> {
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec,
    title: "Card wait",
  });
  return { artifactId: issue.primary_artifact_id, issueKey: issue.key };
}

function paragraph(page: Page, text: string) {
  return documentEditor(page).getByText(text, { exact: true });
}

function questionCard(page: Page) {
  return documentEditor(page).locator('[data-proof-block-type="ask"] [data-ask-option]').first();
}

function rows(page: Page) {
  return page.locator("[data-ask-cards-rows]");
}

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Wait" });
});

test("while the card's script loads, the text above the first question shows over the loading rows, and the rest arrives with the card", async ({
  page,
}) => {
  const { issueKey } = await seed();
  await indexedBlockAsk(issueKey, QUESTION_BLOCK);
  const code = await cardCode(page);
  await page.goto(`/issues/${issueKey}/spec`);

  await expect(paragraph(page, ABOVE)).toBeVisible();
  await expect(rows(page)).toBeVisible();
  await expect(paragraph(page, BELOW)).toBeHidden();
  await expect(documentEditor(page).locator('[data-proof-block-type="ask"]')).toBeHidden();
  const above = await paragraph(page, ABOVE).boundingBox();
  const rowsBox = await rows(page).boundingBox();
  const textEnd = (above?.y ?? 0) + (above?.height ?? 0);
  expect(rowsBox?.y ?? 0).toBeGreaterThan(textEnd - 1);
  expect((rowsBox?.y ?? 0) - textEnd, "the rows sit right under the text").toBeLessThan(48);
  await expect(page.getByRole("heading", { name: "Card wait" }).first()).toBeVisible();

  code.release();
  await expect(questionCard(page)).toBeVisible();
  await expect(paragraph(page, BELOW)).toBeVisible();
  await expect(rows(page)).toHaveCount(0);
  await expect(page.locator("[data-ask-cards-waiting]")).toHaveCount(0);
  await expect(page.locator("style", { hasText: "data-ask-cards-waiting" })).toHaveCount(0);
});

test("a question that is the document's first block leaves only the loading rows while its card's script loads", async ({
  page,
}) => {
  const spec = [askBlock(QUESTION_BLOCK, "Which way should the ledger move?"), BELOW, ""].join(
    "\n\n"
  );
  const { issueKey } = await seed(spec);
  await indexedBlockAsk(issueKey, QUESTION_BLOCK);
  const code = await cardCode(page);
  await page.goto(`/issues/${issueKey}/spec`);

  await expect(rows(page)).toBeVisible();
  await expect(rows(page).locator("> div")).toHaveCount(4);
  await expect(paragraph(page, BELOW)).toBeHidden();
  code.release();
  await expect(questionCard(page)).toBeVisible();
  await expect(rows(page)).toHaveCount(0);
});

test("a card's script that does not load hides no text, and the block's Retry draws the card", async ({
  page,
}) => {
  const { issueKey } = await seed();
  await indexedBlockAsk(issueKey, QUESTION_BLOCK);
  const code = await cardCode(page, true);
  await page.goto(`/issues/${issueKey}/spec`);

  await code.requested;
  await expect(paragraph(page, ABOVE)).toBeVisible();
  await expect(paragraph(page, BELOW)).toBeVisible();
  await expect(rows(page)).toHaveCount(0);
  const block = documentEditor(page).locator('[data-proof-block-type="ask"]');
  await expect(block.getByText("Could not load this question's card.")).toBeVisible();

  code.release();
  await block.getByRole("button", { name: "Retry" }).click();
  await expect(questionCard(page)).toBeVisible();
  await expect(paragraph(page, BELOW)).toBeVisible();
});

test("with the card's script already loaded, a second document and the Inbox's documents draw whole at once, with no loading rows", async ({
  page,
}) => {
  const first = await seed();
  const second = await seed();
  await indexedBlockAsk(first.issueKey, QUESTION_BLOCK);
  await indexedBlockAsk(second.issueKey, QUESTION_BLOCK);
  await watchWaits(page);
  await page.goto(`/issues/${first.issueKey}/spec`);
  await expect(questionCard(page)).toBeVisible();
  await page.evaluate(() => {
    const seen = (window as unknown as { __cardWait: { rows: number; waiting: number } })
      .__cardWait;
    seen.rows = 0;
    seen.waiting = 0;
  });

  await navigateInApp(page, `/issues/${second.issueKey}/spec`);
  await expect(page).toHaveURL(new RegExp(`/issues/${second.issueKey}/spec`));
  await expect(questionCard(page)).toBeVisible();
  await expect(paragraph(page, BELOW)).toBeVisible();
  expect(await waits(page)).toMatchObject({ rows: 0, waiting: 0 });

  const fresh = await page.context().newPage();
  await watchWaits(fresh);
  await fresh.goto("/");
  await expect(fresh.locator("[data-ask-card]").first()).toBeVisible();
  await navigateInApp(fresh, `/issues/${first.issueKey}/spec`);
  await expect(questionCard(fresh)).toBeVisible();
  expect(await waits(fresh)).toMatchObject({ rows: 0, waiting: 0 });
  await fresh.close();
});

test("a document with no question waits for nothing and never shows the loading rows", async ({
  page,
}) => {
  const { issueKey } = await seed(["# No question", ABOVE, BELOW, ""].join("\n\n"));
  await watchWaits(page);
  const code = await cardCode(page);
  await page.goto(`/issues/${issueKey}/spec`);

  await expect(paragraph(page, BELOW)).toBeVisible();
  await expect(paragraph(page, ABOVE)).toBeVisible();
  await page.waitForTimeout(300);
  expect(await waits(page)).toMatchObject({ rows: 0, waiting: 0 });
  code.release();
});

test("an address naming a heading below the question, the question itself or a comment below it scrolls once, after the rest is drawn", async ({
  page,
}) => {
  const { artifactId, issueKey } = await seed();
  const ask = await indexedBlockAsk(issueKey, QUESTION_BLOCK);
  const heading = await blockId(artifactId, `## ${FAR_HEADING}`);
  const comment = await createComment(issueKey, {
    anchor: { artifact: "spec", quote: "far heading's own text" },
    body: "A comment far below the question.",
  });
  await watchWaits(page);

  for (const [address, target] of [
    [`/issues/${issueKey}/spec#b-${heading}`, page.getByRole("heading", { name: FAR_HEADING })],
    [
      `/issues/${issueKey}/spec?comment=${comment.id}`,
      paragraph(page, "The far heading's own text."),
    ],
    [`/issues/${issueKey}/spec#b-${QUESTION_BLOCK}`, questionCard(page)],
  ] as const) {
    const code = await cardCode(page);
    await page.goto(address);
    await expect(paragraph(page, ABOVE)).toBeVisible();
    await page.waitForTimeout(500);
    const before = await waits(page);
    for (const [box, tops] of documentScrolls(before)) {
      expect(
        tops.filter((top) => top > 0),
        `${address} moved ${box} before the rest was drawn`
      ).toEqual([]);
    }
    const heard = before.scrolls.length;
    code.release();
    await expect(target).toBeInViewport();
    await page.waitForTimeout(800);
    const after = await waits(page);
    console.log(`SCROLLS ${address} ${JSON.stringify(after.scrolls)}`);
    for (const [box, tops] of documentScrolls(
      { ...after, scrolls: after.scrolls.slice(heard) },
      true
    )) {
      const last = tops.at(-1) ?? 0;
      const astray = tops.filter((top) => Math.abs(top - last) > 48);
      expect(astray, `${address} moved ${box} through ${tops.join(", ")}`).toEqual([]);
    }
    await expect(target).toBeInViewport();
    await page.unroute(CARD_CODE);
  }
  expect(ask.block_id).toBe(QUESTION_BLOCK);
});

test("an answered question waits for its card like an open one", async ({ page }) => {
  const { issueKey } = await seed();
  const ask = await indexedBlockAsk(issueKey, QUESTION_BLOCK);
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["North"] });
  const code = await cardCode(page);
  await page.goto(`/issues/${issueKey}/spec`);
  await expect(paragraph(page, ABOVE)).toBeVisible();
  await expect(paragraph(page, BELOW)).toBeHidden();
  code.release();
  await expect(paragraph(page, BELOW)).toBeVisible();
});

test("an older version and a comparison draw no card, so they draw whole while the card's script loads", async ({
  page,
}) => {
  const { artifactId, issueKey } = await seed();
  const ask = await indexedBlockAsk(issueKey, QUESTION_BLOCK);
  await createNamedVersion(artifactId, "Before the answer");
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["North"] });
  const code = await cardCode(page);
  await page.goto(`/issues/${issueKey}/artifacts/spec?v=1`);
  await expect(page.getByTestId("version-view").getByText(BELOW)).toBeVisible();
  await page.getByRole("button", { name: "Diff vs current" }).click();
  await expect(page.getByRole("button", { name: "Show version" })).toBeVisible();
  await expect(page.getByTestId("change-view").getByText(BELOW)).toBeVisible();
  code.release();
});

test("hidden text takes no focus and is not read, and a focus already in the text above stays", async ({
  page,
}) => {
  const { issueKey } = await seed();
  await indexedBlockAsk(issueKey, QUESTION_BLOCK);
  const code = await cardCode(page);
  await page.goto(`/issues/${issueKey}/spec`);
  await expect(paragraph(page, ABOVE)).toBeVisible();

  const article = page.getByRole("article", { name: "Document" });
  expect(await article.ariaSnapshot()).not.toContain("Below the question");
  await paragraph(page, ABOVE).click();
  await page.keyboard.press("End");
  await expect(documentEditor(page)).toBeFocused();
  code.release();
  await expect(questionCard(page)).toBeVisible();
  await expect(documentEditor(page)).toBeFocused();
  const caret = await page.evaluate(() => document.getSelection()?.anchorNode?.textContent ?? "");
  expect(caret).toContain("Above the question");
});

test("the margin draws whole once the card's script is in, and the comment highlights above the question stay clear until then", async ({
  page,
}) => {
  const { artifactId, issueKey } = await seed();
  await indexedBlockAsk(issueKey, QUESTION_BLOCK);
  await createComment(issueKey, {
    anchor: { artifact: "spec", quote: "reader starts here" },
    body: "A comment above the question.",
  });
  const code = await cardCode(page);
  await page.goto(`/issues/${issueKey}/spec`);
  await expect(paragraph(page, ABOVE)).toBeVisible();
  const mark = documentEditor(page).locator(".mark-comment").first();
  await expect(mark).toBeAttached();
  await expect(mark).toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
  const sheet = page.getByTestId("margin-sheet");
  await expect(sheet.getByText("Loading margin…")).toBeVisible();
  const chip = page.locator(`[data-block-references="${await blockId(artifactId, ABOVE)}"]`);
  await expect(chip).toBeVisible();
  const waitingChip = await chip.boundingBox();
  const above = await paragraph(page, ABOVE).boundingBox();
  expect(
    Math.abs((waitingChip?.y ?? 0) - (above?.y ?? 0)),
    "the reference count sits beside its block while the document waits"
  ).toBeLessThan(16);

  code.release();
  await expect(sheet.locator("[data-margin-item] [data-ask-card]").first()).toBeVisible();
  await expect(mark).not.toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
  const drawnChip = await chip.boundingBox();
  expect(
    Math.abs((drawnChip?.y ?? 0) - (waitingChip?.y ?? 0)),
    "the reference count stays"
  ).toBeLessThan(2);
});

test("questions in a list, a quote and a folded section hide with what follows them, and the caret never goes into hidden text", async ({
  page,
}) => {
  const spec = [
    "# Nesting",
    ABOVE,
    "- First item",
    `- Second item\n\n${askBlock("in-list", "A question in a list?", "  ")}`,
    `> Quoted text\n>\n${askBlock("in-quote", "A question in a quote?", "> ")}`,
    "Last paragraph.",
    "",
  ].join("\n\n");
  const { issueKey } = await seed(spec);
  const code = await cardCode(page);
  await page.goto(`/issues/${issueKey}/spec`);
  await expect(paragraph(page, ABOVE)).toBeVisible();
  await expect(documentEditor(page).getByText("First item")).toBeHidden();
  await expect(documentEditor(page).getByText("Quoted text")).toBeHidden();
  await expect(paragraph(page, "Last paragraph.")).toBeHidden();
  console.log(
    `PROBE children ${JSON.stringify(
      await documentEditor(page).evaluate((root) =>
        [...root.children].map((child) => ({
          ask: child.querySelectorAll('[data-proof-block-type="ask"]').length,
          shown: child.getClientRects().length > 0,
          tag: child.tagName,
          type: child.getAttribute("data-proof-block-type"),
        }))
      )
    )}`
  );

  const caretShown = () =>
    page.evaluate(() => {
      const node = document.getSelection()?.focusNode ?? null;
      const element = node instanceof Element ? node : (node?.parentElement ?? null);
      return element !== null && element.getClientRects().length > 0;
    });
  await paragraph(page, ABOVE).click();
  await page.keyboard.press("End");
  for (const key of ["ArrowDown", "ArrowDown", "ArrowDown", "ControlOrMeta+End"]) {
    await page.keyboard.press(key);
    expect(await caretShown(), `the caret after ${key}`).toBe(true);
  }
  await page.keyboard.type("Z");
  await page.keyboard.press("Alt+Shift+ArrowDown");
  await expect.poll(caretShown, { message: "the caret after the block moved down" }).toBe(true);
  await page.keyboard.type("Y");
  code.release();
  await expect(paragraph(page, "Last paragraph.")).toBeVisible();
  const text = await documentEditor(page).innerText();
  expect(text).toContain("Z");
  expect(text).toContain("Y");
  expect(text).toContain("A question in a list?");
  expect(text).toContain("A question in a quote?");
});

test("a question in a section folded during the wait comes back folded with its card", async ({
  page,
}) => {
  const spec = [
    "# Folding",
    ABOVE,
    "## Folded heading",
    "Text in the folded section.",
    askBlock("in-fold", "A question in the folded section?"),
    "Last paragraph.",
    "",
  ].join("\n\n");
  const { issueKey } = await seed(spec);
  await indexedBlockAsk(issueKey, "in-fold");
  const code = await cardCode(page);
  await page.goto(`/issues/${issueKey}/spec`);
  await expect(paragraph(page, "Text in the folded section.")).toBeVisible();
  await expect(paragraph(page, "Last paragraph.")).toBeHidden();
  await page.getByRole("heading", { name: "Folded heading" }).click();
  await page.keyboard.press("ControlOrMeta+Alt+f");
  await expect(paragraph(page, "Text in the folded section.")).toBeHidden();
  console.log(
    `PROBE folded ${JSON.stringify(
      await documentEditor(page).evaluate((root) =>
        [...root.children].map((child) => ({
          folded: child.hasAttribute("data-outline-hidden"),
          tag: child.tagName,
          type: child.getAttribute("data-proof-block-type"),
        }))
      )
    )}`
  );
  code.release();
  await expect(documentEditor(page).locator('[data-proof-block-type="ask"]')).toHaveAttribute(
    "data-outline-hidden",
    ""
  );
  await page.getByRole("heading", { name: "Folded heading" }).click();
  await page.keyboard.press("ControlOrMeta+Alt+f");
  await expect(questionCard(page)).toBeVisible();
  await expect(paragraph(page, "Last paragraph.")).toBeVisible();
});

test("probe: Back to a document scrolled far down", async ({ page }) => {
  const { issueKey: longKey } = await seed();
  const { issueKey: otherKey } = await seed(["# Other", ABOVE, ""].join("\n\n"));
  await page.goto(`/issues/${longKey}/spec`);
  await expect(page.getByRole("heading", { name: FAR_HEADING })).toBeAttached();
  await page.getByRole("heading", { name: FAR_HEADING }).scrollIntoViewIfNeeded();
  const where = () =>
    page.evaluate(() => {
      const boxes = [
        document.scrollingElement,
        ...document.querySelectorAll("main, [data-testid]"),
      ];
      return boxes
        .filter((box): box is Element => box !== null && box.scrollTop > 0)
        .map((box) => `${box.tagName}:${box.getAttribute("data-testid") ?? ""}=${box.scrollTop}`);
    });
  const left = await where();
  await navigateInApp(page, `/issues/${otherKey}/spec`);
  await expect(paragraph(page, ABOVE)).toBeVisible();
  await page.goBack();
  await expect(page.getByRole("heading", { name: FAR_HEADING })).toBeAttached();
  await page.waitForTimeout(1500);
  console.log(`PROBE back left=${JSON.stringify(left)} back=${JSON.stringify(await where())}`);
});

test("probe: the margin's scrolls on a comment link with the card's script loaded", async ({
  page,
}) => {
  const { issueKey } = await seed();
  await indexedBlockAsk(issueKey, QUESTION_BLOCK);
  const comment = await createComment(issueKey, {
    anchor: { artifact: "spec", quote: "far heading's own text" },
    body: "A comment far below the question.",
  });
  await watchWaits(page);
  await page.goto(`/issues/${issueKey}/spec?comment=${comment.id}`);
  await expect(paragraph(page, "The far heading's own text.")).toBeInViewport();
  await page.waitForTimeout(1500);
  console.log(`PROBE comment link scrolls ${JSON.stringify((await waits(page)).scrolls)}`);
});
