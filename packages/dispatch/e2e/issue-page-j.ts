import { expect, type Locator, type Page } from "@playwright/test";

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { createComment, createIssue, createProject, editArtifact, getArtifact } from "./api";
import { PROJECT } from "./issue-layout-seed-support";
import { requirementBlockId, specDocument } from "./issue-layout-seed-text";
import { issuePage } from "./issue-page";
import { DESKTOP } from "./issue-page-g";
import { onScreen, openPreset } from "./issue-page-i";
import { settledScrollTop } from "./mermaid-helpers";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

export interface IssueWithSpec {
  readonly key: string;
  readonly requirements: readonly string[];
  readonly specSlug: string;
}

export interface ChildWithSpecSeed {
  readonly child: IssueWithSpec;
  readonly parent: IssueWithSpec;
}

export function statementBlock(id: string, words: string): string {
  return `:::requirement{#${id}}\n${words}\n:::`;
}

async function specSlugOf(artifactId: string): Promise<string> {
  if (artifactId === "") throw new Error("the seeded issue holds no spec");
  return (await getArtifact(artifactId)).slug;
}

export async function seedChildWithSpec(): Promise<ChildWithSpecSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const parentRequirements = ["r-parent-1", "r-parent-2"] as const;
  const parentSummary = "summary";
  const parent = await createIssue({
    force: true,
    project: PROJECT,
    spec:
      `:::callout{#${parentSummary} title="What this issue is"}\n` +
      "Every part of the spring release ships together.\n:::\n",
    title: "The spring release ships as one",
  });
  const childRequirements = ["r-child-1", "r-child-2"] as const;
  const child = await createIssue({
    force: true,
    parent: parent.key,
    project: PROJECT,
    spec: `${[
      ':::callout{#summary title="What this issue is"}\n' +
        "The release notes ship with the release. They name every change a customer sees. " +
        "Each change links the pull request that made it.\n:::",
      statementBlock(childRequirements[0], "The notes list each change under the part it changed."),
      statementBlock(childRequirements[1], "The notes are published an hour before the release."),
    ].join("\n\n")}\n`,
    title: "The release notes ship with the spring release",
  });
  const parentStatements = [
    statementBlock(parentRequirements[0], "The release ships on one day for every customer."),
    statementBlock(parentRequirements[1], "The release can be rolled back within ten minutes."),
  ].join("\n\n");
  await editArtifact(parent.primary_artifact_id, {
    ops: [{ after: `block:${parentSummary}`, markdown: parentStatements, op: "insert" }],
  });
  return {
    child: {
      key: child.key,
      requirements: childRequirements,
      specSlug: await specSlugOf(child.primary_artifact_id),
    },
    parent: {
      key: parent.key,
      requirements: parentRequirements,
      specSlug: await specSlugOf(parent.primary_artifact_id),
    },
  };
}

export interface TallSpecSeed extends IssueWithSpec {
  readonly commentId: string;
  readonly specArtifactId: string;
}

export async function seedTallSpec(): Promise<TallSpecSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const count = 60;
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: specDocument({ openQuestion: false, requirements: count, summary: false }),
    title: "The Spec view draws a spec longer than one screen",
  });
  const comment = await createComment(issue.key, {
    body: "Does every requirement of the redesign need a row of its own?",
  });
  return {
    commentId: comment.id,
    key: issue.key,
    requirements: Array.from({ length: count }, (_, index) => requirementBlockId(index + 1)),
    specArtifactId: issue.primary_artifact_id,
    specSlug: await specSlugOf(issue.primary_artifact_id),
  };
}

export function seedStatement(
  block: (seeded: TallSpecSeed) => string
): () => Promise<TallSpecSeed> {
  return async () => {
    const seeded = await seedTallSpec();
    await editArtifact(seeded.specArtifactId, {
      ops: [{ after: `block:${requirementBlockId(3)}`, markdown: block(seeded), op: "insert" }],
    });
    return seeded;
  };
}

export function threeThings(page: Page): Locator {
  return page.getByTestId("issue-three-things");
}

export function briefRow(scope: Locator | Page, filter: "plan" | "verification"): Locator {
  return scope.locator(`[data-brief-row="${filter}"]`);
}

export interface ChecksDrawn {
  readonly states: readonly {
    readonly count: string;
    readonly shape: string | null;
    readonly state: string | null;
    readonly word: string;
  }[];
  readonly total: string;
}

export function checksDrawn(row: Locator): Promise<ChecksDrawn> {
  return row.evaluate((element) => ({
    states: [...element.querySelectorAll("[data-brief-state]")].map((part) => ({
      count: part.querySelector("[data-author-text]")?.textContent?.trim() ?? "",
      shape: part.querySelector("svg")?.getAttribute("data-glyph") ?? null,
      state: part.getAttribute("data-brief-state"),
      word: part.querySelector("[data-page-chrome]")?.textContent?.trim() ?? "",
    })),
    total: (element.querySelector("[data-brief-total]")?.textContent ?? "").trim(),
  }));
}

export function rowAuthor(scope: Locator): Locator {
  return scope.locator("[data-node-author]");
}

export function drawnContentsEntries(scope: Locator): Locator {
  return scope.locator("[data-contents-entry]");
}

export function focusBranchControl(scope: Locator): Locator {
  return scope.getByRole("button", { exact: true, name: CONTROL_LABELS.focus_branch });
}

export function contentsLineFaults(entry: Locator, text: string): Promise<string[]> {
  return entry.evaluate((element, text) => {
    const line = element.querySelector<HTMLElement>("[data-contents-line]");
    if (line === null) return ["the entry draws no line"];
    const shown = line.textContent ?? "";
    const words = shown.endsWith("…") ? shown.slice(0, -1) : shown;
    if (!text.startsWith(words)) {
      return [`the entry draws "${shown}", which "${text}" does not begin with`];
    }
    const room = line.getBoundingClientRect().width;
    const drawn = document.createRange();
    drawn.selectNodeContents(line);
    const width = drawn.getBoundingClientRect().width;
    const faults: string[] = [];
    if (width > room + 1) {
      faults.push(`"${shown}" is ${width.toFixed(1)} px, past its ${room.toFixed(1)} px box`);
    }
    const next = text.slice(words.length).trim().split(" ")[0] ?? "";
    if (next === "") return faults;
    const probe = line.cloneNode(false) as HTMLElement;
    probe.textContent = `${words} ${next}…`;
    probe.style.cssText =
      "position: absolute; visibility: hidden; flex: none; width: auto; white-space: nowrap";
    line.after(probe);
    const longer = probe.getBoundingClientRect().width;
    probe.remove();
    if (longer <= room - 2) {
      faults.push(
        `"${shown}" leaves out "${next}", though "${words} ${next}…" is ${longer.toFixed(1)} px, inside its ${room.toFixed(1)} px box`
      );
    }
    return faults;
  }, text);
}

export interface DecidedByCell {
  readonly ids: readonly string[];
  readonly said: string | null;
  readonly text: string;
}

export function decidedByCells(page: Page): Promise<DecidedByCell[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll("[data-spec-cell]")].map((cell) => ({
      ids: (cell.getAttribute("data-spec-statements") ?? "").split(" ").filter(Boolean),
      said: cell.getAttribute("data-said"),
      text: (cell.textContent ?? "").replace(/\s+/g, " ").trim(),
    }))
  );
}

export function becauseLines(page: Page): Promise<Record<string, string>> {
  return page.evaluate(() =>
    Object.fromEntries(
      [...document.querySelectorAll("[data-spec-statement]")].map((row) => [
        row.getAttribute("data-node-id") ?? "",
        (row.querySelector("[data-spec-because]")?.textContent ?? "").replace(/\s+/g, " ").trim(),
      ])
    )
  );
}

export interface SpecBox {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
  readonly width: number;
}

export interface SpecRun {
  readonly cell: SpecBox | null;
  readonly first: SpecBox | null;
}

export function specRuns(page: Page): Promise<SpecRun[]> {
  return page.locator("[data-issue-page] [data-spec-run]").evaluateAll((runs) =>
    runs.map((run) => {
      const box = (element: Element | null) => {
        if (element === null) return null;
        const { bottom, left, right, top, width } = element.getBoundingClientRect();
        return { bottom, left, right, top, width };
      };
      return {
        cell: box(run.querySelector("[data-spec-cell]")),
        first: box(run.querySelector("[data-spec-statement]")),
      };
    })
  );
}

export function ownWords(scope: Locator): Promise<string[]> {
  return scope.locator("[data-page-chrome]").evaluateAll((elements) =>
    elements.map((element) => {
      const own = element.cloneNode(true) as Element;
      for (const theirs of own.querySelectorAll("[data-author-text]")) theirs.replaceWith(" ");
      return own.textContent ?? "";
    })
  );
}

export async function expectOnScreen(target: Locator, what: string): Promise<void> {
  await expect
    .poll(
      async () => {
        if (await onScreen(target)) return "on screen";
        if ((await target.count()) === 0) return `${what} draws no focused element`;
        const at = await target.first().evaluate((element) => {
          const box = element.getBoundingClientRect();
          return {
            bottom: box.bottom,
            height: window.innerHeight,
            scrollHeight: document.documentElement.scrollHeight,
            scrollY: window.scrollY,
            top: box.top,
          };
        });
        return `${what}: the focused element stands from ${at.top} px to ${at.bottom} px in a viewport ${at.height} px tall, on a page ${at.scrollHeight} px tall scrolled ${at.scrollY} px, not on screen`;
      },
      { message: `${what} leaves the focused element off screen` }
    )
    .toBe("on screen");
}

export async function openSpecStatement(
  page: Page,
  seeded: IssueWithSpec,
  blockId: string
): Promise<Locator> {
  await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
  const body = issuePage(page).locator("[data-spec-body]");
  const traffic = watchApiRequests(page);
  await expectQueriesSettled(page, traffic, () => openPreset(page, seeded.key, "spec"));
  return body.locator(
    `[data-spec-statement][data-node-id="${blockNodeId(seeded.specSlug, blockId)}"]`
  );
}

async function turnWheel(page: Page, deltaY: number): Promise<void> {
  const wheelAt = await settledScrollTop(page);
  await page.mouse.move(DESKTOP.width / 2, DESKTOP.height / 2);
  await page.mouse.wheel(0, deltaY);
  await expect
    .poll(() => settledScrollTop(page), { message: "the wheel does not scroll the page" })
    .not.toBe(wheelAt);
}

export async function wheelPastTop(
  page: Page,
  statement: Locator
): Promise<{ box: Omit<SpecBox, "right">; headsBottom: number }> {
  const heads = issuePage(page).locator("[data-spec-body]").locator("[data-spec-head]");
  const headsBottom = await heads.evaluate((head) => head.getBoundingClientRect().bottom);
  const top = await statement.evaluate((row) => row.getBoundingClientRect().top);
  await turnWheel(page, top + 200);
  const box = await statement.evaluate((row) => {
    const { bottom, left, top: rowTop, width } = row.getBoundingClientRect();
    return { bottom, left, top: rowTop, width };
  });
  expect(box.top, "after the wheel the long statement's top is not above the screen").toBeLessThan(
    0
  );
  return { box, headsBottom };
}
