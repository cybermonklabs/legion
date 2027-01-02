/** @stack real coverage flags are the server's computation, cleared by a write */
import type { Locator, Page } from "@playwright/test";

import {
  createIssue,
  createIssueArtifact,
  createProject,
  documentBase,
  getArtifactText,
  getIssueCoverage,
} from "./api";
import { placeCaret } from "./editor";
import { viewPanel } from "./issue-views";
import { expect, test } from "./test";
import { asUser } from "./users";

const WORDS = {
  r1: "Every requirement of the spec is drawn once.",
  r2: "A requirement nothing serves carries its gap mark.",
  r3: "A second unserved requirement carries a mark of its own.",
} as const;

type RequirementId = keyof typeof WORDS;

const spec = `:::requirement{#r1}
${WORDS.r1}
:::

:::requirement{#r2}
${WORDS.r2}
:::

:::requirement{#r3}
${WORDS.r3}
:::
`;

function checkC1(key: string): string {
  return `:::check{#c1 serves="dispatch://${key}/spec#b-r1" surface="browser" run="bun run e2e -- e2e/coverage.e2e.ts"}
The Spec view is opened in a real browser and read there.
:::
`;
}

function planIntro(key: string): string {
  return `How ${key} is built.\n`;
}

function planWithT1(key: string): string {
  return `${planIntro(key)}
:::plan_task{#t1 serves="dispatch://${key}/spec#b-r1"}
Move the coverage chrome into the document's own blocks.
:::
`;
}

const DOCUMENT_DRAWN = "data-document-drawn";

async function servingCounts(
  issue: string
): Promise<Record<string, { checks: number; plan_tasks: number }>> {
  const coverage = await getIssueCoverage(issue);
  return Object.fromEntries(
    (coverage.requirements ?? []).map((row) => [
      row.block_id,
      { checks: row.checks, plan_tasks: row.plan_tasks },
    ])
  );
}

async function seedSpec() {
  await createProject({ key: "COV", name: "Coverage" });
  return createIssue({ project: "COV", spec, title: "Requirement coverage" });
}

async function seedIssue() {
  const issue = await seedSpec();
  const verification = await createIssueArtifact(issue.key, {
    content: checkC1(issue.key),
    name: "verification.md",
  });
  const plan = await createIssueArtifact(issue.key, {
    content: planWithT1(issue.key),
    name: "plan.md",
  });
  expect(verification.artifact.slug).toBe("verification-md");
  expect(plan.artifact.slug).toBe("plan-md");
  await expect
    .poll(() => servingCounts(issue.key))
    .toEqual({
      r1: { checks: 1, plan_tasks: 1 },
      r2: { checks: 0, plan_tasks: 0 },
      r3: { checks: 0, plan_tasks: 0 },
    });
  return { issue, plan, verification };
}

function liveSpec(page: Page): Locator {
  return viewPanel(page, "Spec").locator('article[aria-label="Document"]');
}

function requirementBlock(page: Page, id: RequirementId): Locator {
  return page.locator(`[data-proof-block-type="requirement"][data-block-id="${id}"]`);
}

function gapMark(block: Locator, gap: "has no check" | "has no plan task"): Locator {
  return block.getByText(gap, { exact: true });
}

function linkTo(region: Locator, key: string, slug: string, blockId: string): Locator {
  return region.locator(`a[href="/issues/${key}/artifacts/${slug}#b-${blockId}"]`);
}

async function specViewDrawn(page: Page): Promise<void> {
  await expect(liveSpec(page)).toHaveAttribute(DOCUMENT_DRAWN, "true");
  await expect(page.getByText("has no check").first()).toBeVisible();
}

// SLOW(>=2s): one sign-in, three documents seeded and the coverage read polled until it counts
test("the Spec view draws each requirement's words once, each block with its own gaps, and a served block's Referenced by list", async ({
  browser,
}) => {
  const { issue } = await seedIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await specViewDrawn(page);

    for (const words of Object.values(WORDS)) {
      await expect(page.getByText(words, { exact: true }), words).toHaveCount(1);
    }
    for (const id of ["r2", "r3"] as const) {
      await expect(gapMark(requirementBlock(page, id), "has no check")).toBeVisible();
      await expect(gapMark(requirementBlock(page, id), "has no plan task")).toBeVisible();
    }
    const served = requirementBlock(page, "r1");
    await expect(gapMark(served, "has no check")).toHaveCount(0);
    await expect(gapMark(served, "has no plan task")).toHaveCount(0);

    await served.getByRole("button", { name: "Referenced by" }).click();
    const region = served.getByRole("region", { name: "Referenced by" });
    await expect(linkTo(region, issue.key, "plan-md", "t1").first()).toBeVisible();
    await expect(linkTo(region, issue.key, "verification-md", "c1").first()).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one sign-in, three documents seeded, one load of the Spec view, then a second version
test("a check written under the open page takes the gap it fills off its requirement's block, and leaves every other mark", async ({
  browser,
}) => {
  const { issue, verification } = await seedIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await specViewDrawn(page);
    const r2 = requirementBlock(page, "r2");
    const r3 = requirementBlock(page, "r3");
    await expect(gapMark(r2, "has no check")).toBeVisible();

    await createIssueArtifact(issue.key, {
      content: `${checkC1(issue.key)}
:::check{#c2 serves="dispatch://${issue.key}/spec#b-r2" surface="browser" run="bun run e2e -- e2e/coverage.e2e.ts"}
The marks are read again once a check is written.
:::
`,
      name: "verification.md",
      precondition: await documentBase(verification.artifact.id),
    });
    await expect
      .poll(() => servingCounts(issue.key).then((counts) => counts.r2))
      .toEqual({ checks: 1, plan_tasks: 0 });

    await expect(gapMark(r2, "has no check")).toHaveCount(0);
    await expect(gapMark(r2, "has no plan task")).toBeVisible();
    await expect(gapMark(r3, "has no check")).toBeVisible();
    await expect(gapMark(r3, "has no plan task")).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one sign-in, three documents seeded, one load of the Spec view, two reads of the
test("a requirement's Referenced by toggle opens and closes from the keyboard and writes nothing into the spec, and the requirement's words still take typing", async ({
  browser,
}) => {
  const { issue } = await seedIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await specViewDrawn(page);
    const r3 = requirementBlock(page, "r3");
    const toggle = r3.getByRole("button", { name: "Referenced by" });
    const region = r3.getByRole("region", { name: "Referenced by" });
    const before = (await getArtifactText(issue.primary_artifact_id)).markdown;

    await toggle.focus();
    await page.keyboard.press("Enter");
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await expect(region).toBeVisible();
    await page.keyboard.press("Enter");
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect(region).toHaveCount(0);
    expect((await getArtifactText(issue.primary_artifact_id)).markdown).toBe(before);

    await placeCaret(page, "after", WORDS.r3, r3);
    await page.keyboard.type("!");
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toBe(before.replace(WORDS.r3, `${WORDS.r3}!`));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one sign-in, three documents seeded, two loads of the Spec view, since a block's
test("a plan task that goes leaves its requirement's Referenced by list after a reload, and the check that serves it stays", async ({
  browser,
}) => {
  const { issue, plan } = await seedIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await specViewDrawn(page);
    const r1 = requirementBlock(page, "r1");
    const region = r1.getByRole("region", { name: "Referenced by" });
    await r1.getByRole("button", { name: "Referenced by" }).click();
    await expect(linkTo(region, issue.key, "plan-md", "t1").first()).toBeVisible();

    await createIssueArtifact(issue.key, {
      content: planIntro(issue.key),
      name: "plan.md",
      precondition: await documentBase(plan.artifact.id),
    });
    await expect
      .poll(() => servingCounts(issue.key).then((counts) => counts.r1))
      .toEqual({ checks: 1, plan_tasks: 0 });

    await page.reload();
    await specViewDrawn(page);
    await r1.getByRole("button", { name: "Referenced by" }).click();
    await expect(linkTo(region, issue.key, "verification-md", "c1").first()).toBeVisible();
    await expect(linkTo(region, issue.key, "plan-md", "t1")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one sign-in, one spec seeded, one load of the Spec view, and a coverage read that
test("a coverage read that fails is said once on the Spec view, and each requirement's words are still drawn once", async ({
  browser,
}) => {
  const issue = await seedSpec();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.route(
      (url) => url.pathname === `/api/v2/issues/${issue.key}/coverage`,
      (route) =>
        route.fulfill({ json: { code: "INTERNAL", error: "coverage unavailable" }, status: 500 })
    );
    await page.goto(`/issues/${issue.key}`);
    const failed = page.getByText("Could not load the requirement coverage.", { exact: true });
    await expect(failed).toBeVisible();

    await expect(failed).toHaveCount(1);
    for (const words of Object.values(WORDS)) {
      await expect(page.getByText(words, { exact: true }), words).toHaveCount(1);
    }
    await expect(page.getByText("has no check")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
