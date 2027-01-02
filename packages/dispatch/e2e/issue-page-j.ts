import { expect, type Locator, type Page } from "@playwright/test";

import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { createComment, createIssue, createProject, editArtifact, getArtifact } from "./api";
import { PROJECT } from "./issue-layout-seed-support";
import { requirementBlockId, specDocument } from "./issue-layout-seed-text";
import { issuePage } from "./issue-page";
import { DESKTOP } from "./issue-page-g";
import { openPreset } from "./issue-page-i";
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

async function specSlugOf(artifactId: string): Promise<string> {
  if (artifactId === "") throw new Error("the seeded issue holds no spec");
  return (await getArtifact(artifactId)).slug;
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

export interface ChecksDrawn {
  readonly states: readonly {
    readonly count: string;
    readonly shape: string | null;
    readonly state: string | null;
    readonly word: string;
  }[];
  readonly total: string;
}

export interface DecidedByCell {
  readonly ids: readonly string[];
  readonly said: string | null;
  readonly text: string;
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

export function ownWords(scope: Locator): Promise<string[]> {
  return scope.locator("[data-page-chrome]").evaluateAll((elements) =>
    elements.map((element) => {
      const own = element.cloneNode(true) as Element;
      for (const theirs of own.querySelectorAll("[data-author-text]")) theirs.replaceWith(" ");
      return own.textContent ?? "";
    })
  );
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
