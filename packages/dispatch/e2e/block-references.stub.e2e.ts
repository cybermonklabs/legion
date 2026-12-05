/** @stack stub
 *  What the **Referenced by** panel draws over one fixed answer: a block of another document
 *  citing a block, two paragraphs of one document citing an issue, and a comment citing two
 *  blocks of the document on screen - each as a row linked to the block it cites.
 *
 *  Every row here reads what the page draws, so each runs against a recording rather than
 *  against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). The rows that
 *  edit a document or a comment and then read the link again - the pinned link, the upload, and
 *  the three that wait on a live event - stayed in `block-references.e2e.ts`.
 */
import { expect } from "@playwright/test";

import { createComment, createIssue, createIssueArtifact, createProject, getArtifact } from "./api";
import { blockId } from "./editor";
import { issueReferencedBy } from "./issue-details";
import { stubbed } from "./stub/stub-test";

/** One document citing a block of another, both on one issue. */
const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Block references" });
  const plan = await createIssueArtifact(issue.key, {
    content: "Intro.\n\nShip the block graph first.\n",
    name: "plan.md",
  });
  expect(plan.artifact.slug).toBe("plan-md");
  const cited = await blockId(plan.artifact.id, "Ship the block graph first.");
  const paragraph = `Decided: dispatch://${issue.key}/artifact/plan-md#b-${cited} holds.`;
  const decisions = await createIssueArtifact(issue.key, {
    content: `Context.\n\n${paragraph}\n`,
    name: "decisions.md",
  });
  expect(decisions.artifact.slug).toBe("decisions-md");
  const citing = await blockId(decisions.artifact.id, paragraph);
  return { citing, issue: issue.key, paragraph };
});

/** Two paragraphs of one document version citing one issue. The version is read where the
 *  seeding runs: the rows below are about what the panel draws, not about what it was. */
const twiceTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const target = await createIssue({ project: "CORE", title: "Cited twice" });
  const first = `First, dispatch://${target.key} decides it.`;
  const second = `Then dispatch://${target.key} ships it.`;
  const source = await createIssue({
    project: "CORE",
    spec: `${first}\n\n${second}\n`,
    title: "Citing source",
  });
  const firstId = await blockId(source.primary_artifact_id, first);
  const secondId = await blockId(source.primary_artifact_id, second);
  const artifact = await getArtifact(source.primary_artifact_id);
  expect(Math.max(...(artifact.versions ?? []).map((version) => version.number))).toBe(1);
  return { first, firstId, second, secondId, source: source.key, target: target.key };
});

/** One comment citing two blocks of the document on screen. */
const commentTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Two blocks cited" });
  const callout = (id: string, text: string) =>
    `:::callout{#${id} kind="note" title=""}\n${text}\n:::`;
  const plan = await createIssueArtifact(issue.key, {
    content: `${callout("ship_it", "Ship the block graph.")}\n\n${callout("hold_line", "Hold the line.")}\n`,
    name: "plan.md",
  });
  expect(plan.artifact.slug).toBe("plan-md");
  // `encodeBlockId` writes `_` as %5F, the form the comment cites and each row's link carries.
  const ship = "#b-ship%5Fit";
  const hold = "#b-hold%5Fline";
  const doc = `dispatch://${issue.key}/artifact/plan-md`;
  await createComment(issue.key, { body: `Ship per ${doc}${ship}, hold per ${doc}${hold}.` });
  return { hold, issue: issue.key, ship };
});

/** The words a citing paragraph writes before and after the one address it holds. The panel
 *  draws the paragraph through the renderer, where the address is a reference that reads as its
 *  target's name, so these are the words of it that stay as written. */
function wordsAround(paragraph: string): [string, string] {
  const [before = "", after = ""] = paragraph.split(/dispatch:\/\/\S+/u);
  return [before.trim(), after.trim()];
}

test("a block of another document citing a block shows as that document's row, linked to the citing block @pr", async ({
  page,
  scene,
}) => {
  await page.goto(`/issues/${scene.issue}/artifacts/plan-md`);
  const references = page.getByRole("region", { name: "Referenced by" });
  // One row: the citing paragraph, shown as the document holding it and linked to that block.
  await expect(references.getByRole("link", { name: `Artifact · ${scene.issue}` })).toHaveAttribute(
    "href",
    `/issues/${scene.issue}/artifacts/decisions-md#b-${scene.citing}`
  );
  // The excerpt is the citing paragraph, drawn by the renderer: its own words around the one
  // reference it holds, which is a reference to the cited block rather than its address.
  const [before, after] = wordsAround(scene.paragraph);
  const excerpt = references.locator(".dispatch-markdown");
  await expect(excerpt).toContainText(before);
  await expect(excerpt).toContainText(after);
  await expect(
    excerpt.locator(`[data-dispatch-ref^="dispatch://${scene.issue}/artifact/plan-md#b-"]`)
  ).toHaveCount(1);
  await expect(references.getByRole("heading")).toHaveText("Referenced by (1)");
});

twiceTest(
  "two paragraphs of one document version citing an issue are two rows under that document, each linked to its block @pr",
  async ({ page, scene }) => {
    const { first, firstId, second, secondId, source } = scene;
    await page.goto(`/issues/${scene.target}`);
    // What references the issue stands at the foot of the page, under the body, where the
    // design puts it (11.3: "'Referenced by (N)' at the foot of the page"; 11.4 takes it out of
    // the header's Details). Its control reads the label alone until its list has been read,
    // and the count of the rows the list shows once it has (`IssueReferencedBy`).
    const toggle = issueReferencedBy(page).getByRole("button", { name: /^Referenced by/ });
    await expect(toggle).toHaveAccessibleName("Referenced by");
    await toggle.click();
    // The target's own spec is attached to it, and each citing paragraph counts once.
    // The control reads "Referenced by (N)", the count in brackets as the design writes it
    // (9.2 row 11; step 9's review, fix 29, which took the bare count off CR-6 of
    // dispatch://INFRA-6758/comment/9d21f1bd-ca68-4678-895d-1819530de5be); the panel's own
    // heading keeps its count in brackets.
    await expect(toggle).toHaveAccessibleName(/^Referenced by \(3\)$/);
    const references = page.getByRole("region", { name: "Referenced by" });
    await expect(references.getByRole("link", { name: `Artifact · ${source}` })).toHaveAttribute(
      "href",
      `/issues/${source}/spec`
    );
    for (const [text, other, id] of [
      [first, second, firstId],
      [second, first, secondId],
    ] as const) {
      // Each row's excerpt is its paragraph drawn by the renderer: the paragraph's own words
      // around a reference to the issue, which tell the two rows apart.
      const [before, after] = wordsAround(text);
      const row = references
        .getByRole("listitem")
        .filter({ hasText: before })
        .filter({ hasNotText: wordsAround(other)[0] });
      await expect(row).toHaveCount(1);
      const excerpt = row.locator(".dispatch-markdown");
      await expect(excerpt).toContainText(after);
      await expect(excerpt.locator(`[data-dispatch-ref="dispatch://${scene.target}"]`)).toHaveCount(
        1
      );
      await expect(row.locator(`a[href="/issues/${source}/spec#b-${id}"]`)).toHaveCount(1);
    }
  }
);

commentTest(
  "a comment citing two blocks of the shown document is two rows, each linked to the block it cites @pr",
  async ({ page, scene }) => {
    await page.goto(`/issues/${scene.issue}/artifacts/plan-md`);
    const references = page.getByRole("region", { name: "Referenced by" });
    await expect(references.getByRole("heading")).toHaveText("Referenced by (2)");
    // One source, the comment, holding one row for each block of this document it cites.
    const sources = references.getByRole("list").first().locator(":scope > li");
    await expect(sources).toHaveCount(1);
    await expect(sources.getByRole("link", { name: `Comment · ${scene.issue}` })).toBeVisible();
    const rows = sources.locator(":scope > ul > li");
    await expect(rows).toHaveCount(2);
    for (const [id, other, fragment] of [
      ["ship_it", "hold_line", scene.ship],
      ["hold_line", "ship_it", scene.hold],
    ] as const) {
      const row = rows
        .filter({ has: page.getByRole("link", { name: `block ${id}`, exact: true }) })
        .filter({ hasNot: page.getByRole("link", { name: `block ${other}`, exact: true }) });
      await expect(row).toHaveCount(1);
      await expect(row.getByRole("link", { name: `block ${id}`, exact: true })).toHaveAttribute(
        "href",
        `/issues/${scene.issue}/artifacts/plan-md${fragment}`
      );
    }
  }
);
