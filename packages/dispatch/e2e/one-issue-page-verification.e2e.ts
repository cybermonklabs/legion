/** @stack real an issue with no documents, the whole seeded issue with a second pass, and an issue
 *  with a merged pull request, a production check, its pass and a later deploy are written through
 *  the API */

import {
  createIssue,
  createIssueArtifact,
  createProject,
  getIssueCoverage,
  getIssueResults,
  recordCheckResult,
  recordDeploy,
} from "./api";
import { setDefaultFont } from "./default-font";
import { seedWholeIssue } from "./issue-layout-seed";
import {
  HEAD_SHA,
  PROJECT,
  recorderActor,
  STRAY_SHA,
  seedLandedMerge,
} from "./issue-layout-seed-support";
import { checkBlockId, checkText, specBlockRef } from "./issue-layout-seed-text";
import { expect, type Locator, type Page, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

const asRecorder = { actor: recorderActor, as: "agent" as const };

function verificationPanel(page: Page): Locator {
  return page.locator("#issue-verification-panel");
}

async function openVerification(page: Page, key: string): Promise<void> {
  await page.goto(`/issues/${key}/verification?issue_page=new`);
  await expect(verificationPanel(page), `${key}'s Verification tab draws no panel`).toBeVisible();
}

async function pastItsRow(row: Locator, inside: Locator): Promise<Record<string, number>> {
  const outer = await row.boundingBox();
  const inner = await inside.boundingBox();
  if (outer === null || inner === null) throw new Error("the row or the control in it has no box");
  const past = (by: number) => Math.max(0, Math.round(by));
  return {
    bottom: past(inner.y + inner.height - (outer.y + outer.height)),
    left: past(outer.x - inner.x),
    right: past(inner.x + inner.width - (outer.x + outer.width)),
    top: past(outer.y - inner.y),
    words: await inside.evaluate((element) => element.scrollWidth - element.clientWidth),
  };
}

// SLOW(>=2s): a new issue's Verification tab loaded and waited out to a quiet window before it is read.
test("the Verification tab says an issue holds no checks, in its own panel, on the one page", async ({
  page,
}) => {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const { key } = await createIssue({
    force: true,
    project: PROJECT,
    title: "Nothing to verify yet",
  });
  const settling = watchApiRequests(page);
  await expectQueriesSettled(page, settling, () => openVerification(page, key));
  const empty = verificationPanel(page).getByTestId("verification-empty");
  await expect(
    empty,
    "the Verification tab does not say once that the issue holds no Verification document"
  ).toHaveCount(1);
  await expect(empty).toBeVisible();
  await expect(empty).toContainText(`${key} has no Verification document.`);
  await expect(
    page.getByTestId("verification-empty"),
    "the line is drawn outside the Verification tab's panel as well"
  ).toHaveCount(1);
  await expect(
    page.getByTestId("verification-check"),
    "an issue with no Verification document draws a check"
  ).toHaveCount(0);
});

const PASSED_CHECK = 1;

// SLOW(>=2s): the whole issue seeded, a second result recorded, and one load of the Verification tab.
test("with the browser's font at 32 px the line that opens a check's earlier results wraps inside its column, on the one page", async ({
  page,
}) => {
  const seeded = await seedWholeIssue();
  expect(seeded.checks.passed, "the whole issue's passed check moved").toBe(
    checkBlockId(PASSED_CHECK)
  );
  await recordCheckResult(
    seeded.key,
    {
      check: seeded.checks.passed,
      commit: HEAD_SHA,
      failed: 0,
      negative_control: "Removed the row's state and the run failed.",
      observed: "1 passed, a second time",
      run: "bun run e2e -- e2e/one-issue-page-verification.e2e.ts",
      surface: "browser",
      verdict: "pass",
    },
    asRecorder
  );
  await page.setViewportSize({ height: 900, width: 800 });
  await openVerification(page, seeded.key);
  const row = verificationPanel(page)
    .getByTestId("verification-check")
    .filter({ hasText: checkText(PASSED_CHECK) });
  await expect(row, "the Verification tab draws no one row for the passed check").toHaveCount(1);
  const earlier = row.getByRole("button", {
    exact: true,
    expanded: false,
    name: "Show 1 earlier result",
  });
  await expect(
    earlier,
    "the check with a second result draws no line that opens its earlier result"
  ).toBeVisible();
  await setDefaultFont(page, 32);
  expect(
    await pastItsRow(row, earlier),
    "the line that opens the earlier result reaches past its check's row"
  ).toEqual({ bottom: 0, left: 0, right: 0, top: 0, words: 0 });
  expect(
    await verificationPanel(page).evaluate((panel) => panel.scrollWidth - panel.clientWidth),
    "the Verification tab's panel scrolls sideways"
  ).toBe(0);
  await earlier.click();
  await expect(
    row.getByRole("button", { exact: true, name: "Hide earlier results" }),
    "a press on the line does not open the earlier result"
  ).toHaveAttribute("aria-expanded", "true");
});

const LIVE_BLOCKS = { check: "c-live", statement: "r-live" } as const;
const LIVE_WORDS = "The deployed program answers its health check.";

interface LiveCheckSeed {
  readonly key: string;
  readonly pass: string;
  readonly repository: string;
}

async function seedLiveCheck(): Promise<LiveCheckSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: `:::requirement{#${LIVE_BLOCKS.statement}}\n${LIVE_WORDS}\n:::\n`,
    title: "A production check reads the deploy of its program",
  });
  const repository = await seedLandedMerge(issue.key);
  const run = "curl -fsS https://dispatch.example/healthz";
  await createIssueArtifact(issue.key, {
    content:
      "How production is proved.\n\n" +
      `:::check{#${LIVE_BLOCKS.check} serves="${specBlockRef(issue.key, LIVE_BLOCKS.statement)}"` +
      ` surface="api" run="${run}" when="after_merge" subject="production" program="dispatch"}\n` +
      `${LIVE_WORDS}\n:::\n`,
    name: "verification.md",
  });
  await expect
    .poll(
      async () =>
        ((await getIssueCoverage(issue.key)).requirements ?? []).map((one) => [
          one.block_id,
          one.checks,
        ]),
      { message: `${issue.key}'s coverage does not count the production check for its statement` }
    )
    .toEqual([[LIVE_BLOCKS.statement, 1]]);
  const recorded = await recordCheckResult(
    issue.key,
    {
      check: LIVE_BLOCKS.check,
      commit: HEAD_SHA,
      negative_control: "Stopped the deployed program and the health check failed.",
      observed: "200 OK",
      run,
      surface: "api",
      verdict: "pass",
    },
    asRecorder
  );
  return { key: issue.key, pass: recorded.result.id, repository };
}

async function livePass(seeded: LiveCheckSeed) {
  const block = ((await getIssueResults(seeded.key)).checks ?? []).find(
    (one) => one.block_id === LIVE_BLOCKS.check
  );
  return { block, pass: (block?.results ?? []).find((one) => one.id === seeded.pass) };
}

async function liveAnswer(seeded: LiveCheckSeed) {
  const { block, pass } = await livePass(seeded);
  return {
    answer: block?.pass_stands.answer,
    commit: pass?.commit_stands?.answer,
    counted: pass !== undefined && pass.not_counted === undefined,
    reason: block?.pass_stands.reason,
  };
}

// SLOW(>=2s): an issue with a merged pull request, a check and a pass seeded and waited for in the
// results read, then a deploy and a second load of the Verification tab.
test("the Verification tab reads a production check after the merge by the deploy of its program, on the one page", async ({
  page,
}) => {
  const seeded = await seedLiveCheck();
  const row = verificationPanel(page)
    .getByTestId("verification-check")
    .filter({ hasText: LIVE_WORDS });
  const notCounted = row.getByTestId("verification-result-not-counted");
  await expect
    .poll(() => liveAnswer(seeded), {
      message: "the results read does not answer the pass at the merge as one with no deploy",
    })
    .toEqual({ answer: "unknown", commit: "at_basis", counted: true, reason: "no_deploy" });
  await openVerification(page, seeded.key);
  await expect(row, "the Verification tab draws no one row for the production check").toHaveCount(
    1
  );
  await expect(
    row,
    "with no deploy of its program, the production check does not say Dispatch cannot tell"
  ).toHaveAttribute("data-pass-stands", "unknown");
  await expect(
    notCounted,
    "with no deploy of its program, the pass at the merge is drawn as one that counts for nothing"
  ).toHaveCount(0);

  await recordDeploy({ commit: STRAY_SHA, program: "dispatch", repo: seeded.repository });
  await expect
    .poll(() => liveAnswer(seeded), {
      message: "the results read does not count the pass at the merge for nothing after the deploy",
    })
    .toEqual({
      answer: "unknown",
      commit: "at_basis",
      counted: false,
      reason: "deploy_not_merged",
    });
  const reason = (await livePass(seeded)).pass?.not_counted ?? "";
  await page.reload();
  await expect(
    row,
    "the Verification tab draws no one row for the production check after the deploy"
  ).toHaveCount(1);
  await expect(
    row,
    "after a deploy of its program at another commit, the production check does not say Dispatch cannot tell"
  ).toHaveAttribute("data-pass-stands", "unknown");
  await expect(
    notCounted,
    "after a deploy of its program at another commit, the pass at the merge is not drawn as one that counts for nothing"
  ).toBeVisible();
  await expect(notCounted).toHaveText(`It counts for nothing: ${reason}`);
});
