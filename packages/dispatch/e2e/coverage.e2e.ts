/** @stack real coverage flags are the server's computation, cleared by a write */
// The Spec tab draws each requirement of the spec once, in the document, and the coverage read
// (`GET /api/v1/issues/{key}/coverage`) marks each requirement on its own block: what it lacks,
// last in the block's header, and its Referenced by toggle, after its words
// (web/src/features/doc/requirement-marks.tsx). Each row opens the issue's own address in a new
// context of alice, so no page choice is stored and the page is the one a reader lands on.
import { setTimeout as sleep } from "node:timers/promises";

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
import { expect, test } from "./test";
import { asUser } from "./users";

/** The words of each requirement of the spec. Each requirement has words of its own, and the
 *  check and the plan task below have words unlike any of them, so a count of one requirement's
 *  words finds that requirement alone. */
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

/** The Verification document's check `c1`, which serves `r1`. */
function checkC1(key: string): string {
  return `:::check{#c1 serves="dispatch://${key}/spec#b-r1" surface="browser" run="bun run e2e -- e2e/coverage.e2e.ts"}
The Spec tab is opened in a real browser and read there.
:::
`;
}

/** The plan's opening line, which stays when the task goes. */
function planIntro(key: string): string {
  return `How ${key} is built.\n`;
}

/** The plan with the task `t1`, which serves `r1`. */
function planWithT1(key: string): string {
  return `${planIntro(key)}
:::plan_task{#t1 serves="dispatch://${key}/spec#b-r1"}
Move the coverage chrome into the document's own blocks.
:::
`;
}

/** The mark the page's document carries once its editor has built every block and the build has
 *  ended (`DOCUMENT_DRAWN_ATTRIBUTE` in web/src/features/doc/ProofDocument.tsx). */
const DOCUMENT_DRAWN = "data-document-drawn";

/** How many checks and plan tasks serve each requirement, as the coverage read counts them. */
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

/** An issue whose spec marks `r1`, `r2` and `r3`. */
async function seedSpec() {
  await createProject({ key: "COV", name: "Coverage" });
  return createIssue({ project: "COV", spec, title: "Requirement coverage" });
}

/** An issue whose spec marks `r1`, `r2` and `r3`, whose Verification document's check `c1` and
 *  whose plan's task `t1` serve `r1`, once the coverage read counts them: `r1` lacks nothing, and
 *  `r2` and `r3` each lack a check and a plan task. The read counts from the block index of the
 *  versions just written, so it is polled until it answers that. */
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

/** The live spec's article in the Spec panel. */
function liveSpec(page: Page): Locator {
  return page.locator('#issue-spec-panel article[aria-label="Document"]');
}

/** The block of the requirement `id` in the page's document. */
function requirementBlock(page: Page, id: RequirementId): Locator {
  return page.locator(`[data-proof-block-type="requirement"][data-block-id="${id}"]`);
}

/** The gap mark `gap` that `block` carries. */
function gapMark(block: Locator, gap: "has no check" | "has no plan task"): Locator {
  return block.getByText(gap, { exact: true });
}

/** The links in `region` to the block `blockId` of the issue's document `slug`. */
function linkTo(region: Locator, key: string, slug: string, blockId: string): Locator {
  return region.locator(`a[href="/issues/${key}/artifacts/${slug}#b-${blockId}"]`);
}

/** Waits for the built spec and the coverage read's first gap mark, so a count cannot run before
 *  every copy of a requirement's words could be drawn. */
async function specTabDrawn(page: Page): Promise<void> {
  await expect(liveSpec(page)).toHaveAttribute(DOCUMENT_DRAWN, "true");
  await expect(page.getByText("has no check").first()).toBeVisible();
}

// SLOW(>=2s): one sign-in, three documents seeded and the coverage read polled until it counts
// them, one load of the Spec tab with its editor built, and one read of what references a block.
// @pr: The coverage surface's own row: the Spec tab draws each requirement's words once, and each requirement's block carries its own gaps and Referenced by list.
test("the Spec tab draws each requirement's words once, each block with its own gaps, and a served block's Referenced by list @pr", async ({
  browser,
}) => {
  const { issue } = await seedIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await specTabDrawn(page);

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

// SLOW(>=2s): one sign-in, three documents seeded, one load of the Spec tab, then a second version
// of the Verification document written under that open page and its mark watched going there. The
// live refresh of the coverage read is held to the start of its first fetch plus a second
// (MIN_REFETCH_INTERVAL_MS, web/src/api/query-refresh.ts).
test("a check written under the open page takes the gap it fills off its requirement's block, and leaves every other mark", async ({
  browser,
}) => {
  const { issue, verification } = await seedIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await specTabDrawn(page);
    const r2 = requirementBlock(page, "r2");
    const r3 = requirementBlock(page, "r3");
    await expect(gapMark(r2, "has no check")).toBeVisible();

    // The next version replaces the whole document, so it names the token of the version it
    // replaces.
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

    // The page is left open: an `artifact.version` event refreshes the coverage read
    // (web/src/api/event-refresh.ts), so no reload is needed.
    await expect(gapMark(r2, "has no check")).toHaveCount(0);
    await expect(gapMark(r2, "has no plan task")).toBeVisible();
    await expect(gapMark(r3, "has no check")).toBeVisible();
    await expect(gapMark(r3, "has no plan task")).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one sign-in, three documents seeded, one load of the Spec tab, two reads of the
// stored spec and one poll of it until the typed character lands there.
test("a requirement's Referenced by toggle opens and closes from the keyboard and writes nothing into the spec, and the requirement's words still take typing", async ({
  browser,
}) => {
  const { issue } = await seedIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await specTabDrawn(page);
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

    // The caret goes where a click at the end of the words puts it. The stored text then differs
    // from the text before the toggle by the typed character alone, so neither Enter reached the
    // document.
    await placeCaret(page, "after", WORDS.r3, r3);
    await page.keyboard.type("!");
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toBe(before.replace(WORDS.r3, `${WORDS.r3}!`));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one sign-in, three documents seeded, two loads of the Spec tab, since a block's
// Referenced by list has no live invalidation on `artifact.version` (web/src/api/event-refresh.ts),
// and two reads of what references a block.
test("a plan task that goes leaves its requirement's Referenced by list after a reload, and the check that serves it stays", async ({
  browser,
}) => {
  const { issue, plan } = await seedIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await specTabDrawn(page);
    const r1 = requirementBlock(page, "r1");
    const region = r1.getByRole("region", { name: "Referenced by" });
    await r1.getByRole("button", { name: "Referenced by" }).click();
    await expect(linkTo(region, issue.key, "plan-md", "t1").first()).toBeVisible();

    // The next version of the plan drops the task, and with it the edge. It replaces the whole
    // document, so it names the token of the version it replaces.
    await createIssueArtifact(issue.key, {
      content: planIntro(issue.key),
      name: "plan.md",
      precondition: await documentBase(plan.artifact.id),
    });
    await expect
      .poll(() => servingCounts(issue.key).then((counts) => counts.r1))
      .toEqual({ checks: 1, plan_tasks: 0 });

    await page.reload();
    await specTabDrawn(page);
    await r1.getByRole("button", { name: "Referenced by" }).click();
    await expect(linkTo(region, issue.key, "verification-md", "c1").first()).toBeVisible();
    await expect(linkTo(region, issue.key, "plan-md", "t1")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one sign-in, one spec seeded, one load of the Spec tab, and a coverage read that
// fails three times before its line is drawn: its first fetch and two retries, 500 ms apart
// (`queryRetry`, web/src/api/query-client.ts).
test("a coverage read that fails is said once on the Spec tab, and each requirement's words are still drawn once", async ({
  browser,
}) => {
  const issue = await seedSpec();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // Every coverage read fails, from the page's first load on.
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${issue.key}/coverage`,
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

/** A spec that marks no requirement, long enough at 390 px that its drawn document reaches past
 *  the viewport, so a line the panel drew under it before it drew is pushed out of view. */
const SPEC_WITHOUT_REQUIREMENTS = Array.from(
  { length: 12 },
  (_, index) => `Paragraph ${index + 1} of a spec that marks no requirement, drawn at phone width.`
).join("\n\n");

/** One layout shift of the load, and for each node it moved, whether that node is the Spec panel
 *  or inside it. */
interface LoadShift {
  readonly at: number;
  readonly sources: readonly { readonly inSpecPanel: boolean; readonly node: string }[];
  readonly value: number;
}

interface LoadShiftWindow extends Window {
  __loadShifts?: LoadShift[];
}

// SLOW(>=2s): one sign-in, one spec seeded, one load of the Spec tab with the document's text read
// held 300 ms, and the load's layout shifts read once the document has drawn.
test("on a phone, the Spec panel's no-requirement line does not move when the spec draws after the coverage read @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "COV", name: "Coverage" });
  const issue = await createIssue({
    project: "COV",
    spec: SPEC_WITHOUT_REQUIREMENTS,
    title: "A spec without requirements",
  });
  const coverage = await getIssueCoverage(issue.key);
  expect(coverage.requirements ?? []).toEqual([]);
  const alice = await asUser(browser, "alice", { viewport: { height: 844, width: 390 } });
  try {
    const page = await alice.newPage();
    await page.addInitScript(() => {
      const shifts: LoadShift[] = [];
      (window as LoadShiftWindow).__loadShifts = shifts;
      new PerformanceObserver((list) => {
        for (const entry of list.getEntries()) {
          const shift = entry as PerformanceEntry & {
            hadRecentInput?: boolean;
            sources?: readonly { node?: Node | null }[];
            value?: number;
          };
          if (shift.hadRecentInput || typeof shift.value !== "number") continue;
          shifts.push({
            at: Math.round(shift.startTime),
            sources: (shift.sources ?? []).map(({ node }) => {
              const element = node instanceof Element ? node : (node?.parentElement ?? null);
              return {
                inSpecPanel: element?.closest("#issue-spec-panel") != null,
                node: `${element?.tagName.toLowerCase() ?? "none"}${element?.id ? `#${element.id}` : ""} "${(node?.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 60)}"`,
              };
            }),
            value: shift.value,
          });
        }
      }).observe({ buffered: true, type: "layout-shift" });
    });
    // The coverage read answers while the document's text read, which the editor waits for
    // before it connects and draws, is held.
    let heldTextReads = 0;
    await page.route(
      (url) => url.pathname === `/api/v1/artifacts/${coverage.spec_artifact_id}/text`,
      async (route) => {
        heldTextReads += 1;
        // Long enough that the coverage read answers first, which is the order the race needs.
        await sleep(300);
        await route.continue();
      }
    );
    await page.goto(`/issues/${issue.key}`);
    await expect(liveSpec(page)).toHaveAttribute(DOCUMENT_DRAWN, "true");
    await expect(page.getByText("This spec marks no requirements.", { exact: true })).toHaveCount(
      1
    );
    expect(heldTextReads).toBeGreaterThan(0);
    // Layout shifts reach the observer on a later frame than the one that drew them.
    await page.evaluate(async () => {
      const frames = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
      await frames.promise;
    });

    const shifts = await page.evaluate(() => (window as LoadShiftWindow).__loadShifts ?? []);
    const cls = shifts.reduce((sum, shift) => sum + shift.value, 0);
    console.log(JSON.stringify({ check: "spec-panel-shift", cls, shifts, width: 390 }));
    expect(shifts.filter((shift) => shift.sources.some((source) => source.inSpecPanel))).toEqual(
      []
    );
    expect(cls).toBeLessThanOrEqual(0.1);
  } finally {
    await alice.close();
  }
});
