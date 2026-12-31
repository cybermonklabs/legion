import { expect, type Locator, type Page } from "@playwright/test";

import { answerAsk, createAsk, getArtifact, getAsk, seedAskWithQuestion } from "./api";
import { seedWholeIssue } from "./issue-layout-seed";
import { asPlanner } from "./issue-layout-seed-support";
import { issuePage, presetRow } from "./issue-page";
import { longWords, READER } from "./issue-page-g";

const SELECTORS = {
  body: "[data-issue-page] [data-decisions-body]",
  issuePage: "[data-issue-page]",
} as const;

export interface DrawnPart {
  readonly count: string;
  readonly heading: string;
  readonly part: string;
  readonly rows: readonly string[];
}

export function decisionsPartsDrawn(page: Page): Promise<DrawnPart[]> {
  return page.evaluate((selector) => {
    const text = (element: Element | null) =>
      (element?.textContent ?? "").replace(/\s+/g, " ").trim();
    return [...document.querySelectorAll(`${selector} [data-decisions-part]`)].map((part) => ({
      count: text(part.querySelector("[data-decisions-count]")),
      heading: text(part.querySelector("[data-decisions-heading]")),
      part: part.getAttribute("data-decisions-part") ?? "",
      rows: [...part.querySelectorAll("[data-node-row]")].map(
        (row) => row.getAttribute("data-node-id") ?? ""
      ),
    }));
  }, SELECTORS.issuePage);
}

export async function decisionsPartRows(page: Page, part: string): Promise<readonly string[]> {
  return (await decisionsPartsDrawn(page)).find((one) => one.part === part)?.rows ?? [];
}

export function decisionsBody(page: Page): Locator {
  return issuePage(page).locator("[data-decisions-body]");
}

export function decisionsPart(page: Page, part: string): Locator {
  return decisionsBody(page).locator(`[data-decisions-part="${part}"]`);
}

export interface ListRow {
  readonly actions: readonly string[];
  readonly id: string;
  readonly part: string | null;
}

export function decisionsRows(page: Page): Promise<ListRow[]> {
  return page.evaluate(
    (selectors) =>
      [...document.querySelectorAll(`${selectors.body} [data-node-row]`)].map((row) => ({
        actions: [...row.querySelectorAll("button[data-row-action]")].map(
          (control) => control.getAttribute("data-row-action") ?? ""
        ),
        id: row.getAttribute("data-node-id") ?? "",
        part: row.closest("[data-decisions-part]")?.getAttribute("data-decisions-part") ?? null,
      })),
    SELECTORS
  );
}

export function decisionsWordsWithSource(page: Page): Promise<string[]> {
  return page.evaluate(
    (selectors) =>
      [...document.querySelectorAll(`${selectors.body} [data-node-words]`)]
        .map((words) => (words.textContent ?? "").replace(/\s+/gu, " ").trim())
        .filter((words) => words.includes(":::") || words.includes("dispatch://")),
    SELECTORS
  );
}

export function decisionStatementNames(page: Page): Promise<string[]> {
  return page.evaluate(
    (selectors) =>
      [...document.querySelectorAll(`${selectors.body} [data-decision-statement] a`)].map((link) =>
        (link.textContent ?? "").replace(/\s+/gu, " ").trim()
      ),
    SELECTORS
  );
}

export interface ControlLook {
  readonly background: string;
  readonly borderColors: readonly string[];
  readonly borderWidths: readonly string[];
  readonly color: string;
}

export function controlLook(control: Locator): Promise<ControlLook> {
  return control.evaluate((element) => {
    const style = getComputedStyle(element);
    return {
      background: style.backgroundColor,
      borderColors: [
        style.borderTopColor,
        style.borderRightColor,
        style.borderBottomColor,
        style.borderLeftColor,
      ],
      borderWidths: [
        style.borderTopWidth,
        style.borderRightWidth,
        style.borderBottomWidth,
        style.borderLeftWidth,
      ],
      color: style.color,
    };
  });
}

export function computedBorderWidth(page: Page, width: string): Promise<string> {
  return page.evaluate((written) => {
    const probe = document.createElement("i");
    probe.style.border = `${written} solid`;
    document.body.append(probe);
    const computed = getComputedStyle(probe).borderTopWidth;
    probe.remove();
    return computed;
  }, width);
}

export function decisionsFoot(page: Page): Locator {
  return issuePage(page).locator("[data-decisions-foot] button");
}

export function reviewFlag(page: Page): Locator {
  return presetRow(page).locator('[data-signal="decisions"] [data-signal-flag] [data-author-text]');
}

export interface DecisionsLayoutSeed {
  readonly answered: string;
  readonly key: string;
  readonly spec: string;
  readonly waiting: string;
}

export async function seedDecisionsLayout(): Promise<DecisionsLayoutSeed> {
  const seeded = await seedWholeIssue();
  const answered = await seedAskWithQuestion(
    seeded.key,
    { question: longWords("asked", 160), urgency: "high" },
    asPlanner
  );
  await answerAsk(answered.id, {
    expected_edited_at: answered.edited_at ?? null,
    selected: [],
    text: "The first of the two.",
  });
  const waiting = await seedAskWithQuestion(
    seeded.key,
    { question: longWords("waits", 160), urgency: "high" },
    asPlanner
  );
  expect(
    (await getAsk(waiting.id)).ask.waiting_on_person,
    "the seeded open question does not wait on the reader"
  ).toBe(READER);
  await createAsk(
    seeded.key,
    {
      question: "Read [the notes](https://example.com/notes) first. Do they hold?",
      urgency: "med",
    },
    asPlanner
  );
  return {
    answered: answered.id,
    key: seeded.key,
    spec: (await getArtifact(seeded.specArtifactId)).slug,
    waiting: waiting.id,
  };
}
