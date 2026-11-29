/** The rows seed a whole issue through the API and read its views at their own addresses with
 *  the new issue page on: the server answers the views' reads, which one row holds and refuses
 *  with `page.route`, and the views and Details are drawn from those answers. */

/*
 * Piece 6 of part N (dispatch://INFRA-6478, of dispatch://INFRA-3940): the row of the views'
 * loading line and the row of Details following the focused row of every view, moved here out of
 * part N's `e2e/issue-page-n.e2e.ts` under their titles. Each reads the new page turned on
 * (`phase`). The helpers they share with piece 7 (dispatch://INFRA-6480) are
 * `e2e/issue-page-n-documents.ts`'s, and the hold of a view's reads (`holdReads`), which part N's
 * colour row reads too, is `e2e/issue-page-n.ts`'s.
 */

import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  CONTROL_LABELS,
  NODE_TYPE_NAMES,
  PRESET_NAMES,
  STATE_LINES,
  sentenceCase,
} from "../web/src/features/issue-page/page-words";
import { VIEW_LOADING } from "../web/src/features/issue-page/view-loading-line";
import { seedWholeIssue } from "./issue-layout-seed";
import { gotoIssue, issuePage, openDetails, phase } from "./issue-page";
import { DESKTOP, nodeRows } from "./issue-page-g";
import { focusedNodeId, openPreset, outlineRows } from "./issue-page-i";
import { focusedNodeFacts } from "./issue-page-m";
import { holdReads } from "./issue-page-n";
import { expectActiveControl, rowSelector, VIEWS_FOCUS } from "./issue-page-n-documents";
import { expect, type Page, type Route, test } from "./test";

// c-view-waiting. Hold the view's real API requests before opening its address. The
// assertion of the status is the first reading of the view, not a wait for any row.
// SLOW(>=2s): eight opens of a seeded issue's views, four of them with a refused first read; at
// part N's head CI measured this file's two rows at 19.4 s and 27.8 s (run 46166328701, chromium).
test("a view that waits for its reads says what it waits for", async ({ browser }) => {
  // Eight cold opens of a seeded issue, including four first-read failures with query retries.
  test.setTimeout(120_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const issue = `/api/v1/issues/${seeded.key}`;
    const spec = `/api/v1/artifacts/${seeded.specArtifactId}/blocks`;
    const plan = `/api/v1/artifacts/${seeded.planArtifactId}/blocks`;
    const verification = `/api/v1/artifacts/${seeded.verificationArtifactId}/blocks`;
    const coverage = `${issue}/coverage`;
    const results = `${issue}/results`;
    const decisions = `${issue}/decisions`;
    const asks = `${issue}/asks`;
    const views = [
      {
        body: "[data-spec-body]",
        failed: STATE_LINES.statements_unreadable,
        loading:
          "Loading which checks serve each statement, the statements, the results, the verification document, the decisions and the questions…",
        reads: [coverage, spec, results, verification, decisions, asks],
        ready: "[data-spec-statement]",
        view: "spec",
      },
      {
        body: "[data-verification-body]",
        failed: STATE_LINES.coverage_unreadable,
        loading: "Loading which checks serve each statement and the checks' results…",
        reads: [coverage, results, verification],
        ready: "[data-verification-check]",
        view: "verification",
      },
      {
        body: "[data-plan-body]",
        failed: STATE_LINES.plan_unreadable,
        loading: "Loading the plan and the spec…",
        reads: [plan, spec],
        ready: "[data-plan-bar-row]",
        view: "plan",
      },
      {
        body: "[data-decisions-body]",
        failed: STATE_LINES.issue_decisions_unreadable,
        loading: "Loading the decisions and the questions…",
        reads: [decisions, asks],
        ready: '[data-decisions-part="open_questions"] [data-node-row]',
        view: "decisions",
      },
    ] as const;
    for (const { body, failed, loading, reads, ready, view } of views) {
      await test.step(PRESET_NAMES[view], async () => {
        const slot = issuePage(page).locator(body);
        const status = slot.getByRole("status").and(slot.locator(VIEW_LOADING));
        const held = await holdReads(page, reads);
        try {
          await openPreset(page, seeded.key, view);
          await expect(status, "the view was blank while its reads were out").toBeVisible({
            timeout: 1_000,
          });
          await expect(status).toHaveText(loading, { timeout: 1_000 });
          await expect(outlineRows(page)).toHaveCount(0);
          await expect
            .poll(() => reads.every((read) => held.seen.has(read)), {
              message: "the page did not ask for every held read",
            })
            .toBe(true);
          await held.release();
          await expect(
            slot.locator(ready).first(),
            "the view did not draw after its reads answered"
          ).toBeVisible();
          await expect(status).toHaveCount(0);
        } finally {
          await held.release();
        }

        // A new page load has no cached answer, so this failure replaces the loading line.
        const refusedRead = ({ pathname }: URL) => pathname === reads[0];
        const refuse = (route: Route) =>
          route.fulfill({ json: { code: "SERVER_ERROR", error: "unreadable" }, status: 500 });
        await page.route(refusedRead, refuse);
        try {
          await openPreset(page, seeded.key, view);
          const line = slot.locator("[data-failed-read]").filter({ hasText: failed });
          await expect(line.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
          await expect(status).toHaveCount(0);
        } finally {
          await page.unroute(refusedRead, refuse);
        }
      });
    }
  });
});

/** Waits until the focus is on a row other than `from` (none, the first time), and Details' "The row
 *  you are on" names that row's node and its kind, and answers the row's node. A key that moved
 *  nothing, or a move Details did not follow, fails with `where`. */
async function expectDetailsFollowsRow(
  page: Page,
  from: string | null,
  where: string
): Promise<string> {
  const seen: { row: string | null } = { row: null };
  await expect
    .poll(
      async () => {
        seen.row = await focusedNodeId(page);
        const named = await focusedNodeFacts(page).getAttribute("data-focused-node");
        if (seen.row === null) return "the focus is on no row";
        if (seen.row === from) return `the focus did not leave ${from}`;
        return seen.row === named
          ? "follows"
          : `the focus is on ${seen.row} and Details names ${named}`;
      },
      { message: where }
    )
    .toBe("follows");
  const at = seen.row ?? "";
  // The Verification view's first row is the issue's own summary, which carries no kind of node:
  // the focused row is then the issue itself, whose facts name its title after "Issue:".
  const type = await page.locator(rowSelector(at)).first().getAttribute("data-node-type");
  const kind = NODE_TYPE_NAMES[(type ?? "issue") as keyof typeof NODE_TYPE_NAMES];
  expect(
    kind,
    `${where}: the row of ${at} is of kind ${type}, which the page has no word for`
  ).toBeDefined();
  const named = `${CONTROL_LABELS.node_kind}:\\s*${sentenceCase(kind ?? "")}`;
  await expect(
    focusedNodeFacts(page),
    `${where}: Details does not name the kind of ${at}`
  ).toContainText(new RegExp(`(?:${named}|${sentenceCase(NODE_TYPE_NAMES.issue)}:)`, "u"));
  return at;
}

// R14 (INV-4, `VIEWS_FOCUS`): under every view the row that holds the focus is part F's focused
// node, as the outline's row is, so Details' facts of 'The row you are on' follow `j` and `k`.
// Details draws a node's kind and whether it stands, and the issue's own title: no first line of
// a node, so the node and its kind are what the row reads.
// SLOW(>=2s): four views of a seeded issue, each opened at its address beside Details, and four
// rows read in each.
test("Details follows the focused row of every view", async ({ browser }) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    for (const preset of VIEWS_FOCUS) {
      const view = `the ${PRESET_NAMES[preset]} view`;
      await gotoIssue(page, presetPath(seeded.key, preset));
      await expectActiveControl(page, preset);
      await expect
        .poll(() => nodeRows(page).count(), { message: `${view} draws too few rows` })
        .toBeGreaterThan(3);
      await openDetails(page);
      await page.locator('[data-node-row][tabindex="0"]').first().focus();
      let at = await expectDetailsFollowsRow(page, null, `${view}, on its first row`);
      for (const key of ["j", "j", "k"]) {
        await page.keyboard.press(key);
        at = await expectDetailsFollowsRow(page, at, `${view}, after ${key}`);
      }
    }
  });
});
