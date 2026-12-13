/** @stack real opens every census tooltip caller by hover and real keyboard routes. */
import { spawnSync } from "node:child_process";
import { mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import type { TooltipCallerEntry } from "@legion/design/checks/design-app";
import { expect, type Page } from "@playwright/test";
import { createComment, createIssue, createProject } from "./api";
import {
  driveTooltipCase,
  type TooltipCaseDeclaration,
  type TooltipCaseSeed,
} from "./foundation-tooltip-driver";
import { gotoIssue } from "./issue-page";
import { expectOpeningLanded } from "./issue-page-g";
import { test } from "./test";
import { asUser } from "./users";

interface Caller {
  readonly component: string;
  readonly file: string;
}

function callerKey(caller: Caller): string {
  const marker = "packages/dispatch/web/src/";
  const at = caller.file.indexOf(marker);
  const file = at < 0 ? caller.file : caller.file.slice(at + marker.length);
  return `${file}::${caller.component}`;
}

function readCensusCallers(): readonly Caller[] {
  const directory = mkdtempSync(join(tmpdir(), "dispatch-tooltip-census-"));
  const report = join(directory, "census.json");
  try {
    const result = spawnSync("bun", ["web/scripts/census-ui.ts", "--json", report], {
      cwd: resolve(import.meta.dirname, ".."),
      encoding: "utf8",
      timeout: 120_000,
    });
    if (result.error) throw result.error;
    if (result.status !== 0 && result.status !== 1) {
      throw new Error(`c-tooltip census:ui failed (${result.status}): ${result.stderr}`);
    }
    const census = JSON.parse(readFileSync(report, "utf8")) as {
      tooltipComponents: readonly Caller[];
    };
    if (!Array.isArray(census.tooltipComponents) || census.tooltipComponents.length === 0) {
      throw new Error("c-tooltip census:ui tooltipComponents is empty");
    }
    return census.tooltipComponents;
  } finally {
    rmSync(directory, { force: true, recursive: true });
  }
}

function readCallerDeclarations(): readonly TooltipCallerEntry[] {
  const result = spawnSync(
    "bun",
    [
      "-e",
      'import { designApp } from "./web/scripts/design-app"; console.log(JSON.stringify(designApp.tooltipCallers ?? []));',
    ],
    { cwd: resolve(import.meta.dirname, ".."), encoding: "utf8", timeout: 120_000 }
  );
  if (result.error) throw result.error;
  if (result.status !== 0) {
    throw new Error(`c-tooltip DesignApp declarations failed (${result.status}): ${result.stderr}`);
  }
  const callers = JSON.parse(result.stdout) as readonly TooltipCallerEntry[];
  if (!Array.isArray(callers) || callers.length === 0) {
    throw new Error("c-tooltip DesignApp.tooltipCallers is empty");
  }
  return callers;
}

const TOOLTIP_CALLERS = readCallerDeclarations();
const census = readCensusCallers();
const censusKeys = new Set(census.map(callerKey));
const declaredKeys = new Set<string>();
const inventoryFailures: string[] = [];
for (const caller of TOOLTIP_CALLERS) {
  const key = callerKey(caller);
  if (declaredKeys.has(key)) inventoryFailures.push(`${key}: duplicate caller declaration`);
  declaredKeys.add(key);
  if (!censusKeys.has(key)) inventoryFailures.push(`${key}: stale caller absent from census:ui`);
  if (caller.cases.length === 0) inventoryFailures.push(`${key}: empty caller cases`);
}
for (const key of censusKeys) {
  if (!declaredKeys.has(key)) inventoryFailures.push(`${key}: missing TOOLTIP_CALLERS declaration`);
}
if (inventoryFailures.length > 0) {
  throw new Error(`c-tooltip inventory:\n${inventoryFailures.join("\n")}`);
}

const seeds = new Map<string, TooltipCaseSeed>();
const sliceFiles = readdirSync(import.meta.dirname)
  .filter(
    (file) => /^foundation-tooltip-.+\.ts$/u.test(file) && file !== "foundation-tooltip-driver.ts"
  )
  .sort();
// Slice modules are discovered from the checkout so adding a slice cannot leave its seeds unloaded.
for (const file of sliceFiles) {
  const slice = (await import(pathToFileURL(join(import.meta.dirname, file)).href)) as {
    readonly tooltipSeeds: Readonly<Record<string, TooltipCaseSeed>>;
  };
  for (const [id, seed] of Object.entries(slice.tooltipSeeds)) {
    if (seeds.has(id))
      throw new Error(`c-tooltip duplicate tooltipSeeds executor ${id} in ${file}`);
    seeds.set(id, seed);
  }
}

const caseIds = new Set<string>();
for (const caller of TOOLTIP_CALLERS) {
  const key = callerKey(caller);
  for (const declaration of caller.cases) {
    if (caseIds.has(declaration.id)) {
      throw new Error(`${key}: duplicate tooltip case ${declaration.id}`);
    }
    caseIds.add(declaration.id);
    // SLOW(>=2s): each caller gets a fresh database and a real page for hover and keyboard proof.
    test(`c-tooltip ${key} / ${declaration.id} / ${declaration.route} / ${declaration.context}`, async ({
      browser,
    }) => {
      const seed = seeds.get(declaration.id);
      if (typeof seed !== "function") {
        throw new Error(`${key} / ${declaration.id}: missing tooltipSeeds executor`);
      }
      const context = await asUser(browser, "alice", { viewport: { width: 1440, height: 900 } });
      try {
        const page = await context.newPage();
        await driveTooltipCase(page, declaration, seed, key);
        console.log(`c-tooltip tooltip=0 caller=${key} case=${declaration.id}`);
      } finally {
        await context.close();
      }
    });
  }
}
for (const id of seeds.keys()) {
  if (!caseIds.has(id)) throw new Error(`c-tooltip ${id}: executor has no declared caller case`);
}

const outlineTimeCase: TooltipCaseDeclaration = {
  id: "outline-comment-time-suppressed-full-facts",
  route: "issue",
  context: "suppressed",
};

async function seedOutlineTime(page: Page) {
  await createProject({ key: "TTIP", name: "Tooltip suppression proof" });
  const issue = await createIssue({ force: true, project: "TTIP", title: "Tooltip suppression" });
  const comment = await createComment(issue.key, {
    body: "The comment whose time Details preserves.",
  });
  await gotoIssue(page, `/issues/${issue.key}/conversation?issue_page=new`);
  await expectOpeningLanded(page);
  const row = page.locator(`[data-node-row][data-node-id="${comment.id}"]`);
  const time = row.locator("time[data-node-time]");
  await expect(row, "outline comment row is seeded").toHaveCount(1);
  await expect(time, "outline comment-row timestamp occupies the time place").toHaveCount(1);
  const at = await time.getAttribute("datetime");
  if (!at) throw new Error("NodeRow time place: seeded comment has no datetime");
  const words = await page.evaluate((instant) => new Date(instant).toLocaleString(), at);
  return {
    trigger: time,
    focusTarget: row,
    words,
    reachByKeyboard: async () => {
      await page.keyboard.press("j");
      await page.keyboard.press("End");
    },
    revealFacts: async () => {
      await page.keyboard.press("Shift+M");
      const details = page.getByTestId("desktop-margin-shell");
      await expect(details, "keyboard Details opens for the comment time").toBeVisible();
      const facts = details.getByTestId("focused-node-facts");
      await expect(facts, "Details belongs to the keyboard-focused comment").toHaveAttribute(
        "data-focused-node",
        comment.id
      );
      return facts
        .locator("dt")
        .filter({ hasText: /^Time:$/u })
        .locator("..")
        .locator(":scope > dd");
    },
  };
}

// SLOW(>=2s): the outline suppresses the comment's time tooltip but reveals its full instant in Details.
test("c-tooltip outline comment-row timestamp / time place / keyboard Details full date and time", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice", { viewport: { width: 1440, height: 900 } });
  try {
    const page = await context.newPage();
    await driveTooltipCase(
      page,
      outlineTimeCase,
      seedOutlineTime,
      "features/issue-page/NodeRow.tsx::NodeRow time place"
    );
    console.log(
      "c-tooltip tooltip=0 caller=NodeRow.time case=outline-comment-time-suppressed-full-facts"
    );
  } finally {
    await context.close();
  }
});
