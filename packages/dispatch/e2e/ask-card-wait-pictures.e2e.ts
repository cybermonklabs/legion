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

function documentScrolls(seen: Waits): Map<string, number[]> {
  const boxes = new Map<string, number[]>();
  for (const [box, top] of seen.scrolls) {
    if (box.includes("margin")) continue;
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

test("pictures of the waiting document @phone", async ({ page }) => {
  const { issueKey } = await seed();
  await indexedBlockAsk(issueKey, QUESTION_BLOCK);
  await createComment(issueKey, {
    anchor: { artifact: "spec", quote: "reader starts here" },
    body: "A comment above the question.",
  });
  const code = await cardCode(page);
  await page.goto(`/issues/${issueKey}/spec`);
  await expect(paragraph(page, ABOVE)).toBeVisible();
  await page.waitForTimeout(800);
  await paragraph(page, ABOVE).evaluate((element) => element.scrollIntoView({ block: "start" }));
  await page.waitForTimeout(300);
  const project = test.info().project.name;
  console.log(`SHOT ${project}-waiting ${(await page.screenshot()).toString("base64")}`);
  code.release();
  await expect(questionCard(page)).toBeVisible();
  await page.waitForTimeout(800);
  console.log(`SHOT ${project}-drawn ${(await page.screenshot()).toString("base64")}`);
});
