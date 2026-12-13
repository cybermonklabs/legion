/**
 * @stack real verifies foundation CardHeader / Row inventory completeness and state-transition
 * geometry stability (<= 1 px shift for title/question and first control across 1440, 1024, 390 px)
 * (`c-states`).
 */

import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { expect, type Locator } from "@playwright/test";
import { createAsk, createComment, createIssue, createProject } from "./api";
import { test } from "./test";
import { asUser } from "./users";

interface CensusComponentRef {
  readonly component: string;
  readonly file: string;
}

interface CensusJson {
  readonly headerComponents: readonly CensusComponentRef[];
}

const WIDTHS = [1440, 1024, 390] as const;

function normalizeSrcPath(file: string): string {
  const marker = "packages/dispatch/web/src/";
  const idx = file.indexOf(marker);
  return idx >= 0 ? file.slice(idx + marker.length) : file;
}

function readCensusHeaderComponents(): readonly CensusComponentRef[] {
  const dir = mkdtempSync(join(tmpdir(), "dispatch-c-states-"));
  const out = join(dir, "census.json");
  try {
    try {
      execFileSync("bun", ["web/scripts/census-ui.ts", "--json", out], {
        cwd: resolve(import.meta.dirname, ".."),
        stdio: "pipe",
      });
    } catch {
      // Allow reading headerComponents even when a negative-control fault makes census exit 1.
    }
    const parsed = JSON.parse(readFileSync(out, "utf8")) as CensusJson;
    return parsed.headerComponents ?? [];
  } finally {
    rmSync(dir, { force: true, recursive: true });
  }
}

function readDeclaredHeaderCards(): readonly CensusComponentRef[] {
  const raw = execFileSync(
    "bun",
    [
      "-e",
      'import { designApp } from "./web/scripts/design-app"; console.log(JSON.stringify(designApp.headerCards ?? []));',
    ],
    { cwd: resolve(import.meta.dirname, ".."), encoding: "utf8" }
  );
  return JSON.parse(raw) as readonly CensusComponentRef[];
}

interface BoxSnapshot {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

async function readBox(locator: Locator, label: string): Promise<BoxSnapshot> {
  const box = await locator.boundingBox();
  expect(box, `${label}: missing bounding box`).not.toBeNull();
  return box as BoxSnapshot;
}

function expectStableBox(
  before: BoxSnapshot,
  after: BoxSnapshot,
  label: string,
  tolerance = 1
): void {
  expect(
    Math.abs(after.x - before.x),
    `${label}: x shifted from ${before.x} to ${after.x}`
  ).toBeLessThanOrEqual(tolerance);
  expect(
    Math.abs(after.y - before.y),
    `${label}: y shifted from ${before.y} to ${after.y}`
  ).toBeLessThanOrEqual(tolerance);
}

test("foundation header inventory matches census:ui and AskCard state transitions keep title and control geometry within 1 px across 1440, 1024, and 390 px", async ({
  browser,
}) => {
  const declared = readDeclaredHeaderCards();
  const discovered = readCensusHeaderComponents();
  expect(declared.length, "DesignApp.headerCards must be non-empty").toBeGreaterThan(0);
  expect(discovered.length, "census:ui headerComponents must be non-empty").toBeGreaterThan(0);

  const declaredKeys = new Set(
    declared.map((entry) => `${normalizeSrcPath(entry.file)}::${entry.component}`)
  );
  const undeclared = discovered
    .map((entry) => `${normalizeSrcPath(entry.file)}::${entry.component}`)
    .filter((key) => !declaredKeys.has(key));
  expect(
    undeclared,
    `Header components reported by census:ui but missing from DesignApp.headerCards: ${undeclared.join(", ")}`
  ).toEqual([]);

  await createProject({ key: "STAT", name: "Header state stability" });
  const issue = await createIssue({
    force: true,
    project: "STAT",
    spec: ":::requirement{#r1}\nCard headers hold their geometry across state changes.\n:::\n",
    title: "Header state geometry issue",
  });
  await createComment(issue.key, { body: "Conversation turn for card header check." });

  const alice = await asUser(browser, "alice");
  try {
    for (const width of WIDTHS) {
      const questionText = `Does the ${width}px header hold still across pending, failed, and done states?`;
      await createAsk(issue.key, {
        question: questionText,
        options: [
          { description: "No shift past 1 px.", label: "Holds still" },
          { description: "Needs adjustment.", label: "Shifted" },
        ],
      });

      const page = await alice.newPage();
      try {
        await page.setViewportSize({ height: 900, width });
        let releaseWrite: () => void = () => {};
        let failFirst = true;
        await page.route("**/asks/*/answer", async (route) => {
          if (!failFirst) {
            await route.continue();
            return;
          }
          failFirst = false;
          await new Promise<void>((resolveWrite) => {
            releaseWrite = resolveWrite;
          });
          await route.fulfill({
            body: JSON.stringify({ error: "forced test refusal" }),
            contentType: "application/json",
            status: 500,
          });
        });

        await page.goto("/");
        const card = page.locator("article[data-ask-card]", { hasText: questionText }).first();
        if ((await card.count()) === 0) {
          const rowTrigger = page.getByText(questionText).first();
          await expect(rowTrigger).toBeVisible();
          await rowTrigger.click();
        }
        await expect(card).toBeVisible();
        const question = card.getByText(questionText).first();
        await expect(question).toBeVisible();
        const option = card.getByRole("radio", { name: /Holds still/ }).first();
        await expect(option).toBeVisible();
        await option.click();
        const answerButton = card.getByRole("button", { name: /^(?:Answer|Sending)/ }).first();
        await expect(answerButton).toBeVisible();
        const beforeQuestion = await readBox(question, `${width}px idle question`);
        const beforeButton = await readBox(answerButton, `${width}px idle Answer button`);

        await answerButton.click();
        await expect(answerButton).toHaveAttribute("aria-disabled", "true");
        const pendingQuestion = await readBox(question, `${width}px pending question`);
        const pendingButton = await readBox(answerButton, `${width}px pending Answer button`);
        expectStableBox(beforeQuestion, pendingQuestion, `${width}px pending question`);
        expectStableBox(beforeButton, pendingButton, `${width}px pending Answer button`);
        releaseWrite();
        await expect(card.getByRole("alert").first()).toBeVisible();
        const failedQuestion = await readBox(question, `${width}px failed question`);
        expectStableBox(beforeQuestion, failedQuestion, `${width}px failed question`);

        // Retry succeeds -> done state keeps header question geometry within 1 px.
        const retryButton = card.getByRole("button", { name: /^(?:Retry|Answer)$/ }).first();
        await retryButton.click();
        await expect(card.getByText(/Answered|Holds still/).first()).toBeVisible();
        await expect(card.getByRole("alert")).toHaveCount(0);
        const doneQuestion = await readBox(question, `${width}px done question`);
        expectStableBox(beforeQuestion, doneQuestion, `${width}px done question`);
      } finally {
        await page.close();
      }
    }
  } finally {
    await alice.close();
  }
});
