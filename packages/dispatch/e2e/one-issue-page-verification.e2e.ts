/** @stack real an issue with no documents, the whole seeded issue with a second pass, an issue whose
 *  check links a runbook and a statement, a parent with two children of which one holds a check,
 *  and an issue with a merged pull request, a production check, its pass and a later deploy are
 *  written through the API */

import AxeBuilder from "@axe-core/playwright";

import {
  createIssue,
  createIssueArtifact,
  createProject,
  getIssueCoverage,
  getIssueResults,
  recordCheckResult,
  recordDeploy,
} from "./api";
import { recordClipboard } from "./clipboard";
import { setDefaultFont } from "./default-font";
import { tabWalk } from "./focus";
import { seedWholeIssue } from "./issue-layout-seed";
import {
  HEAD_SHA,
  PROJECT,
  recorderActor,
  STRAY_SHA,
  seedLandedMerge,
} from "./issue-layout-seed-support";
import { checkBlockId, checkText, specBlockRef } from "./issue-layout-seed-text";
import { viewportAt } from "./issue-page";
import { expectOpenTab } from "./issue-views";
import { expectPageLanded } from "./one-issue-page-landed";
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

// SLOW(>=2s): the whole issue seeded with a second pass, the one page loaded and walked by the
test("the Verification tab is worked by the keyboard alone, and a check draws its when in words, its command as code, its result's role and its screenshot as a picture, on the one page", async ({
  page,
}) => {
  const seeded = await seedWholeIssue();
  await recordCheckResult(
    seeded.key,
    {
      check: seeded.checks.passed,
      commit: HEAD_SHA,
      failed: 0,
      negative_control: "Removed the row's state and the run failed.",
      observed: "1 passed, a second time",
      run: "bun run e2e -- e2e/one-issue-page-verification.e2e.ts",
      screenshots: [`dispatch://${seeded.key}/artifact/${seeded.documents.image}`],
      surface: "browser",
      verdict: "pass",
    },
    asRecorder
  );
  const command =
    ((await getIssueResults(seeded.key)).checks ?? []).find(
      (one) => one.block_id === seeded.checks.passed
    )?.run ?? "";
  expect(command, "the passed check holds no command").not.toBe("");
  const copied = await recordClipboard(page);
  const rows = verificationPanel(page).getByTestId("verification-check");
  const row = rows.filter({ hasText: checkText(PASSED_CHECK) });

  await page.goto(`/issues/${seeded.key}?issue_page=new`);
  await expectOpenTab(page, "Dashboard");
  await expectPageLanded(page);
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
  await page.keyboard.press("t");
  await page.keyboard.press("k");
  await expectOpenTab(page, "Verification");
  await expect(page, "t k did not open the Verification tab's address").toHaveURL(
    new RegExp(`/issues/${seeded.key}/verification\\?issue_page=new$`)
  );
  await expect(rows.first(), "t k left the focus off the first check").toBeFocused();
  await expect(
    row.getByTestId("verification-check-when"),
    "the passed check draws its when as a schema token"
  ).toHaveText("before the merge");
  const run = row.getByTestId("verification-check-run").locator("code");
  await expect(run, "the passed check draws its command as other than code").toHaveText(command);
  expect(
    await run.evaluate((element) => getComputedStyle(element).fontFamily),
    "the passed check's command is drawn in no monospace face"
  ).toMatch(/mono/i);
  await expect(
    row.getByTestId("verification-result-role").first(),
    "the passed check's newest result does not say its agent holds no role of the issue"
  ).toHaveText("no role of this issue");
  const picture = row.getByTestId("verification-result-picture").first().locator("img");
  await expect(picture, "the newest result draws no picture of its screenshot").toBeVisible();
  await picture.scrollIntoViewIfNeeded();
  await expect
    .poll(
      () =>
        picture.evaluate((image: HTMLImageElement) => (image.complete ? image.naturalWidth : 0)),
      {
        message: "the screenshot's picture does not load",
      }
    )
    .toBeGreaterThan(0);

  const walk = tabWalk(page, 60);
  await walk(
    row.getByRole("button", { exact: true, name: "Copy the command" }),
    "Tab does not reach the control that copies the passed check's command"
  );
  await page.keyboard.press("Enter");
  await expect
    .poll(copied, {
      message: "Enter on the copy control does not write the passed check's whole command",
    })
    .toEqual([command]);
  await walk(
    row.getByRole("button", { exact: true, expanded: false, name: "Show 1 earlier result" }),
    "Tab does not reach the line that opens the passed check's earlier result"
  );
  await page.keyboard.press("Enter");
  await expect(
    row.getByTestId("verification-result"),
    "Enter on the line does not draw the passed check's two results"
  ).toHaveCount(2);
  await expect(
    row.getByRole("button", { exact: true, name: "Hide earlier results" }),
    "Enter on the line does not mark it open"
  ).toHaveAttribute("aria-expanded", "true");

  const scan = await new AxeBuilder({ page })
    .include('#issue-verification-panel [data-testid="verification-checks"]')
    .withRules([
      "aria-allowed-attr",
      "aria-valid-attr-value",
      "button-name",
      "link-name",
      "nested-interactive",
    ])
    .analyze();
  expect(
    scan.violations.flatMap((violation) =>
      violation.nodes.map((node) => `${violation.id} at ${node.target.join(" ")}`)
    ),
    "axe finds the list of checks breaking a rule of its structure"
  ).toEqual([]);

  await page.goto(`/issues/${seeded.key}/verification?issue_page=new`);
  await expectPageLanded(page);
  await expect(
    rows.first(),
    "the Verification tab's own address leaves the focus off the first check"
  ).toBeFocused();
});

const LINKED_BLOCKS = { check: "c-linked", first: "r-first", second: "r-second" } as const;
const RUNBOOK = "https://example.com/runbook";
const SECOND_WORDS = "The check that serves the first statement serves this one as well.";

async function seedLinkedCheck(): Promise<{ key: string; second: string }> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const { key } = await createIssue({
    force: true,
    project: PROJECT,
    spec: `${[
      [LINKED_BLOCKS.first, "The linked check serves this statement."],
      [LINKED_BLOCKS.second, SECOND_WORDS],
    ]
      .map(([block, words]) => `:::requirement{#${block}}\n${words}\n:::`)
      .join("\n\n")}\n`,
    title: "A check's words draw their links in the written document",
  });
  const statement = (block: string) => specBlockRef(key, block);
  await createIssueArtifact(key, {
    content:
      "How the links are proved.\n\n" +
      `:::check{#${LINKED_BLOCKS.check} serves="${statement(LINKED_BLOCKS.first)} ${statement(LINKED_BLOCKS.second)}"` +
      ' surface="browser" run="bun run e2e -- e2e/one-issue-page-verification.e2e.ts" when="before_merge"}\n' +
      `Read [the runbook](${RUNBOOK}) before the run, and then ${statement(LINKED_BLOCKS.second)}.\n:::\n`,
    name: "verification.md",
  });
  return { key, second: statement(LINKED_BLOCKS.second) };
}

// SLOW(>=2s): an issue and its two documents seeded, then the Verification tab loaded at two widths.
test("the written Verification document draws a check's link and its chip for a statement, and no address as words, on the one page", async ({
  page,
}) => {
  const seeded = await seedLinkedCheck();
  const written = verificationPanel(page).getByRole("textbox", { name: "Document editor" });
  const link = written.locator(`a[href="${RUNBOOK}"]`);
  const chip = written.locator(
    `.dispatch-reference:is([data-dispatch-ref="${seeded.second}"], [data-dispatch-href="${seeded.second}"])`
  );
  for (const width of [1440, 390]) {
    await page.setViewportSize(viewportAt(width));
    await openVerification(page, seeded.key);
    await expect(
      written,
      `the Verification tab draws no written document at ${width} px`
    ).toBeVisible();
    await expect(link, `the check's words draw no link to the runbook at ${width} px`).toHaveCount(
      1
    );
    await expect(link).toBeVisible();
    await expect(link).toHaveText("the runbook");
    await expect(
      chip,
      `the check's words draw no chip for the second statement at ${width} px`
    ).toHaveCount(1);
    await expect(chip).toBeVisible();
    await expect
      .poll(
        async () => {
          const words = ((await chip.textContent()) ?? "").trim().replace(/…$/u, "");
          return words !== "" && SECOND_WORDS.startsWith(words);
        },
        {
          message: `the chip does not name the second statement by its first words at ${width} px`,
        }
      )
      .toBe(true);
    await expect
      .poll(() => written.innerText(), {
        message: `the written document draws a dispatch:// address as words at ${width} px`,
      })
      .not.toContain("dispatch://");
  }
});

const FAMILY_WORDS = {
  child: "The child's own check passes.",
  parent: "The parent's own check passes.",
} as const;

async function seedFamily(): Promise<{ checked: string; key: string; unchecked: string }> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const proved = async (title: string, parent: string | undefined, words: string) => {
    const { key } = await createIssue({
      force: true,
      project: PROJECT,
      spec: ":::requirement{#r-own}\nThe issue's own statement.\n:::\n",
      title,
      ...(parent === undefined ? {} : { parent }),
    });
    await createIssueArtifact(key, {
      content:
        "How the issue is proved.\n\n" +
        `:::check{#c-own serves="${specBlockRef(key, "r-own")}" surface="cli" run="bun test"` +
        ` when="before_merge"}\n${words}\n:::\n`,
      name: "verification.md",
    });
    await expect
      .poll(async () => ((await getIssueResults(key)).checks ?? []).length, {
        message: `${key}'s results read does not list its one check`,
      })
      .toBe(1);
    return key;
  };
  const key = await proved("A parent whose child holds a check", undefined, FAMILY_WORDS.parent);
  const unchecked = await createIssue({
    force: true,
    parent: key,
    project: PROJECT,
    title: "A child with no checks",
  });
  const checked = await proved("A child with a check", key, FAMILY_WORDS.child);
  return { checked, key, unchecked: unchecked.key };
}

// SLOW(>=2s): a parent and two children seeded and waited for in their results reads, then the
test("a parent's Verification tab draws its child's checks after its own, under a line that links the child, and no line for a child with no checks, on the one page", async ({
  page,
}) => {
  const seeded = await seedFamily();
  const panel = verificationPanel(page);
  const children = panel.getByTestId("verification-child");
  const link = children.getByTestId("verification-child-key");
  for (const width of [1440, 390]) {
    await page.setViewportSize(viewportAt(width));
    await openVerification(page, seeded.key);
    await expect(
      children,
      `the tab does not draw one line for the one child with a check at ${width} px`
    ).toHaveCount(1);
    await expect(link, `the line does not name the child with a check at ${width} px`).toHaveText(
      seeded.checked
    );
    await expect(link).toHaveAttribute("href", `/issues/${seeded.checked}/verification`);
    await expect(
      panel.getByText(seeded.unchecked, { exact: true }),
      `the tab draws a line for the child with no checks at ${width} px`
    ).toHaveCount(0);
    await expect
      .poll(
        async () =>
          (await panel.getByTestId("verification-check").allTextContents()).map((words) =>
            words.includes(FAMILY_WORDS.parent)
              ? "parent"
              : words.includes(FAMILY_WORDS.child)
                ? "child"
                : words
          ),
        {
          message: `the tab does not draw the parent's check, then its child's, at ${width} px`,
        }
      )
      .toEqual(["parent", "child"]);
    await expect(children.getByTestId("verification-check")).toContainText(FAMILY_WORDS.child);
    expect(
      await panel.evaluate((element) => element.scrollWidth - element.clientWidth),
      `the Verification tab's panel scrolls sideways at ${width} px`
    ).toBe(0);
  }
  await link.click();
  await expect(page, "the line's link does not open the child's Verification").toHaveURL(
    new RegExp(`/issues/${seeded.checked}/verification(?:\\?|$)`)
  );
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
