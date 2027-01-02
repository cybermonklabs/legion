/** @stack real the rows record and withdraw results and file a child through the server, and the
 *  view draws its coverage and results reads */
import AxeBuilder from "@axe-core/playwright";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { chipWords } from "../web/src/features/issue-page/node-row-chip";
import {
  CHECK_WHEN_WORDS,
  type CheckState,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  GAP_LINES,
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
  PRESET_NAMES,
  STATE_LINES,
  VERIFICATION_WORDS,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifact,
  getIssueCoverage,
  getIssueResults,
  recordCheckResult,
  recordDeploy,
  retractCheckResult,
} from "./api";
import { recordClipboard } from "./clipboard";
import { setDefaultFont } from "./default-font";
import { readsBlocks } from "./document-reads";
import { tabWalk } from "./focus";
import { nextFrames } from "./frames";
import { seedWholeIssue, type WholeIssueSeed } from "./issue-layout-seed";
import {
  HEAD_SHA,
  PLANNER,
  PROJECT,
  recorderActor,
  STRAY_SHA,
  seedLandedMerge,
} from "./issue-layout-seed-support";
import { requirementBlockId, specBlockRef } from "./issue-layout-seed-text";
import { gotoIssue, issuePage, phase } from "./issue-page";
import {
  DESKTOP,
  expectIssuePageDrawn,
  expectOpeningLanded,
  focusThePage,
  longWords,
  nodeRows,
  PHONE,
  rowBody,
  rowMore,
  rowWords,
  tree,
} from "./issue-page-g";
import { activePreset, focusInside, identityBlockBottom, openPreset } from "./issue-page-i";
import {
  asRecorder,
  boxesPastTheirCard,
  checkLegendCounts,
  contradictions,
  copyCommandControls,
  type DrawnCheck,
  glyphsWithNoBox,
  linkLook,
  namedCommit,
  nodeCommands,
  openSettledView,
  overlappingTexts,
  paintedMarks,
  RUNBOOK,
  readServed,
  refuseBlocksRead,
  STATEMENT_B_WORDS,
  seedLinkedChecks,
  verificationBody,
  verificationCard,
  verificationCardBoxes,
  verificationCards,
  verificationCheck,
  verificationChip,
  verificationFrame,
  verificationIssueRow,
  verificationUnreadable,
} from "./issue-page-v";
import { expect, type Request, type Route, test } from "./test";
import { expectNothingLater, expectQueriesSettled, watchApiRequests, watchLoad } from "./traffic";

const RESULTS_ROUTE = "**/api/v1/issues/*/results";

function recordPass(seeded: WholeIssueSeed, observed: string, screenshots?: string[]) {
  return recordCheckResult(
    seeded.key,
    {
      check: seeded.checks.passed,
      commit: HEAD_SHA,
      failed: 0,
      negative_control: "Removed the row's state and the run failed.",
      observed,
      run: "bun run e2e -- e2e/issue-page-v.e2e.ts",
      ...(screenshots === undefined ? {} : { screenshots }),
      surface: "browser",
      verdict: "pass",
    },
    asRecorder
  );
}

// SLOW(>=2s): a whole seeded issue with one result recorded and another withdrawn, then seven
test("the Verification filter is readable @phone", async ({ browser }) => {
  test.setTimeout(420_000);
  await phase(
    browser,
    seedWholeIssue,
    async (page, seeded) => {
      const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
      const verificationSlug = (await getArtifact(seeded.verificationArtifactId)).slug;

      await recordPass(seeded, "1 passed, with a shot of the page", [
        `dispatch://${seeded.key}/artifact/${seeded.documents.image}`,
      ]);
      const recorded = await getIssueResults(seeded.key);
      const withdrawing = (recorded.checks ?? []).find(
        (check) => check.block_id === seeded.checks.uncontrolled
      );
      expect(withdrawing?.results ?? [], "the seed recorded no result to withdraw").not.toEqual([]);
      for (const result of withdrawing?.results ?? []) {
        await retractCheckResult(result.id, { reason: "The run was wrong." }, asRecorder);
      }

      const statements = (await getIssueCoverage(seeded.key)).requirements ?? [];
      const covered = statements.filter((statement) => statement.checks > 0).length;
      const nodeOf = (index: number) => blockNodeId(specSlug, requirementBlockId(index));
      const twice = blockNodeId(verificationSlug, seeded.checks.passed);
      const servedBy = new Map(
        seeded.checks.all.map((check, at) => [
          nodeOf(at + 1),
          [blockNodeId(verificationSlug, check)],
        ])
      );
      const legendOf = (checks: readonly DrawnCheck[]) => {
        const states = [...new Map(checks.map((check) => [check.id, check.state])).values()];
        return Object.fromEntries(
          Object.keys(NODE_STATE_WORDS.check).map((state) => [
            state,
            states.filter((held) => held === state).length,
          ])
        );
      };
      const drawnChecksNow = async () =>
        (await verificationCards(page)).flatMap((card) => card.checks);

      for (const width of [1440, 1024, 800, 760, 390, 320]) {
        await page.setViewportSize({ height: width < 1024 ? PHONE.height : DESKTOP.height, width });
        await openPreset(page, seeded.key, "verification");
        expect(await activePreset(page), `the view is not named Verification at ${width} px`).toBe(
          PRESET_NAMES.verification
        );
        await expect
          .poll(() => verificationCardBoxes(page).count(), {
            message: `the Verification filter draws no statement at ${width} px`,
          })
          .toBeGreaterThan(0);
        await expectIssuePageDrawn(page);
        const cards = await verificationCards(page);

        expect(
          cards.map((card) => card.id).sort(),
          `the Verification view draws other statements than the issue's at ${width} px`
        ).toEqual(statements.map((statement) => blockNodeId(specSlug, statement.block_id)).sort());
        expect(
          new Set(cards.flatMap((card) => card.checks.map((check) => check.id))).size,
          `the Verification view draws no six checks at ${width} px`
        ).toBe(6);
        expect(
          Object.fromEntries(cards.map((card) => [card.id, card.checks.map((check) => check.id)])),
          `a card draws other checks than the ones that serve its statement at ${width} px`
        ).toEqual(Object.fromEntries(cards.map((card) => [card.id, servedBy.get(card.id) ?? []])));

        expect(
          await boxesPastTheirCard(page),
          `an element reaches past its card at ${width} px`
        ).toEqual([]);
        expect(
          await overlappingTexts(page),
          `two pieces of text are drawn over each other at ${width} px`
        ).toEqual([]);

        const frame = await verificationFrame(page);
        expect(frame.page.scroll, `the page scrolls sideways at ${width} px`).toBeLessThanOrEqual(
          frame.page.viewport
        );
        if (width === 1440 || width === 1024) {
          const measure = width === 1440 ? 1180 : frame.body.parent - 48;
          expect(
            Math.abs(frame.body.width - measure),
            `the body is ${frame.body.width} px wide, not ${measure} px, at ${width} px`
          ).toBeLessThanOrEqual(1);
        }
        if (width > 760) {
          expect(
            [frame.body.top, frame.body.bottom],
            `the body's top and bottom margins are not 24 and 32 px at ${width} px`
          ).toEqual([24, 32]);
        } else {
          expect(frame.body.top, `the body's top margin is not 8 px at ${width} px`).toBe(8);
          expect(
            Math.abs(frame.body.width - (frame.body.parent - 20)),
            `the body is ${frame.body.width} px wide in a column of ${frame.body.parent} px at ${width} px`
          ).toBeLessThanOrEqual(1);
          await expect(
            page.locator("[data-verification-head]"),
            `a column heading is drawn at ${width} px`
          ).toBeHidden();
          expect(
            frame.firstCard,
            `the first statement is no card with a 4 px left edge and 8 px corners at ${width} px`
          ).toMatchObject({ borderLeft: "4px", radius: "8px" });
          expect(
            Math.abs((frame.firstCard.gap ?? Number.NaN) - 8),
            `the first two cards do not stand 8 px apart at ${width} px`
          ).toBeLessThanOrEqual(1);
        }
        if (width === 800) {
          expect(
            frame.columns.heads,
            "the table draws other than three headings at 800 px"
          ).toHaveLength(3);
          for (const [at, percent] of [38, 36, 26].entries()) {
            const head = frame.columns.heads[at] ?? 0;
            expect(
              Math.abs(head - (frame.columns.table * percent) / 100),
              `heading ${at + 1} is ${head} px of the table's ${frame.columns.table} px, not ${percent} per cent, at 800 px`
            ).toBeLessThanOrEqual(2);
          }
        }

        expect(
          await namedCommit(page),
          `the page names no one commit for the issue's results at ${width} px`
        ).toBe(HEAD_SHA.slice(0, 10));
        expect(
          (await page.locator("[data-verification-result]").allInnerTexts()).filter((drawn) =>
            drawn.includes(HEAD_SHA.slice(0, 10))
          ),
          `a result draws a commit of its own at ${width} px`
        ).toEqual([]);

        expect(
          (await page.locator("[data-verification-covered]").innerText()).replace(/\s+/g, " "),
          `the count of the statements that carry a check does not read covered at ${width} px`
        ).toBe(
          `${covered} ${VERIFICATION_WORDS.of} ${statements.length} ${VERIFICATION_WORDS.covered}`
        );
        for (const part of [
          "[data-verification-covered]",
          "[data-verification-legend]",
          "[data-verification-head]",
        ]) {
          const read = (await page.locator(part).allInnerTexts()).join(" ").toLowerCase();
          expect(read, `${part} reads proven at ${width} px`).not.toContain("proven");
        }
        expect(
          (await page.locator("[data-verification-covered]").innerText()).toLowerCase(),
          `the coverage count reads met at ${width} px`
        ).not.toContain("met");

        const stateOf = new Map(cards.map((card) => [card.id, card.state]));
        expect(
          [1, 2, 3, 4, 5, 6].map((index) => stateOf.get(nodeOf(index))),
          `a statement does not read by how its checks stand at ${width} px`
        ).toEqual(["met", "not_met", "unknown", "unknown", "unknown", "unknown"]);
        expect(
          cards.find((card) => card.id === nodeOf(1))?.stateWord,
          `the statement every check of which passed does not read Met at ${width} px`
        ).toBe(VERIFICATION_WORDS.states.met);
        expect(
          cards.find((card) => card.id === nodeOf(2))?.stateWord,
          `the statement one check of which failed does not read Not met at ${width} px`
        ).toBe(VERIFICATION_WORDS.states.not_met);

        expect(
          cards.find((card) => card.id === nodeOf(7))?.gapKinds,
          `a statement no check serves carries no gap at ${width} px`
        ).toEqual(["no_check"]);
        expect(
          (await page.locator('[data-gap-kind="no_check"]').first().innerText()).trim(),
          `the gap is not said in the page's own words at ${width} px`
        ).toBe(GAP_LINES.no_check);

        const drawnChecks = cards.flatMap((card) => card.checks);
        const states = new Map(
          drawnChecks.map((check) => [check.state ?? "", `${check.word} ${check.shape}`])
        );
        expect(
          [...states.keys()].sort(),
          `the Verification view draws not every seeded state at ${width} px`
        ).toEqual(["failed", "no-result", "older", "passed", "retracted", "unmarked"]);
        expect(
          [...states],
          `a state is drawn in other words or another shape than the page declares at ${width} px`
        ).toEqual(
          [...states.keys()].map((state) => [
            state,
            `${NODE_STATE_WORDS.check[state as CheckState]} ${GLYPH_TOKENS.states.check[state as CheckState]}`,
          ])
        );
        expect(
          new Set([...states.values()]).size,
          `two of the seeded states are drawn the same way at ${width} px: ${JSON.stringify([...states])}`
        ).toBe(states.size);

        expect(
          await checkLegendCounts(page),
          `the legend does not count the drawn checks in their states at ${width} px`
        ).toEqual(legendOf(drawnChecks));

        expect(
          drawnChecks.filter((check) => check.results > 1).map((check) => check.id),
          `a check draws more than its newest result at ${width} px`
        ).toEqual([]);
        expect(
          drawnChecks.find((check) => check.id === twice)?.earlier,
          `the check with two results does not say how many earlier ones it holds at ${width} px`
        ).toBe(`1 ${VERIFICATION_WORDS.earlier_one}`);
        const opened = verificationCheck(page, twice);
        const standing = opened.locator("[data-verification-result][data-result-stands]");
        await expect(
          standing,
          `check 1 marks no one result as the one it stands on at ${width} px`
        ).toHaveCount(1);
        expect(
          (await standing.locator("p").first().innerText()).slice(
            0,
            VERIFICATION_WORDS.stands.length
          ),
          `check 1's standing result's line does not begin with its mark at ${width} px`
        ).toBe(VERIFICATION_WORDS.stands);
        const folded = opened.locator("[data-verification-earlier]");
        await folded.click();
        await expect(folded, "the line does not say it opened").toHaveAttribute(
          "aria-expanded",
          "true"
        );
        expect(
          (await drawnChecksNow()).find((check) => check.id === twice)?.results,
          `the line does not open the earlier result in place at ${width} px`
        ).toBe(2);
        await folded.click();
        await page.mouse.move(0, 0);
        await expect
          .poll(async () => (await drawnChecksNow()).find((check) => check.id === twice)?.results, {
            message: `a second press on the line does not fold the earlier result at ${width} px`,
          })
          .toBe(1);

        await focusThePage(page);
        await expect(
          rowBody(opened),
          `check 1's facts are drawn with the focus off it at ${width} px`
        ).toHaveCount(0);
        await opened.locator("[data-verification-check-words]").focus();
        await expect(
          rowBody(opened).first(),
          `the focus on check 1's words does not open its facts at ${width} px`
        ).toBeVisible();
        expect(
          await nodeCommands(page).count(),
          `the check's command is not drawn as code at ${width} px`
        ).toBeGreaterThan(0);
        expect(
          (
            await nodeCommands(page)
              .first()
              .evaluate((element) => getComputedStyle(element).fontFamily)
          ).toLowerCase(),
          `the command is not set in a monospace face at ${width} px`
        ).toMatch(/mono/);
        expect(
          await copyCommandControls(page).count(),
          `a command has no copy control at ${width} px`
        ).toBe(await nodeCommands(page).count());
        expect(
          (await opened.innerText()).replace(/\s+/g, " "),
          `the check draws its when attribute as a schema token at ${width} px`
        ).toContain(CHECK_WHEN_WORDS.before_merge);
        expect(
          await opened.innerText(),
          `the check draws the schema's own token at ${width} px`
        ).not.toContain("before_merge");

        const shot = rowBody(opened).locator("img").first();
        await expect(
          shot,
          `the seeded screenshot is drawn as no picture at ${width} px`
        ).toBeVisible();
        await expect
          .poll(() => shot.evaluate((element: HTMLImageElement) => element.naturalWidth), {
            message: `the seeded screenshot draws no image at ${width} px`,
          })
          .toBeGreaterThan(0);
        expect(
          await boxesPastTheirCard(page),
          `an element of the opened check reaches past its card at ${width} px`
        ).toEqual([]);
        expect(
          await overlappingTexts(page),
          `two pieces of text are drawn over each other with check 1's facts open at ${width} px`
        ).toEqual([]);
        expect(
          (await page.locator("[data-verification-result]").allInnerTexts()).filter((drawn) =>
            drawn.includes(HEAD_SHA.slice(0, 10))
          ),
          `a result draws a commit of its own with check 1's facts open at ${width} px`
        ).toEqual([]);

        const failing = verificationCheck(
          page,
          blockNodeId(verificationSlug, seeded.checks.failed)
        );
        await focusThePage(page);
        await failing.locator("[data-verification-check-words]").hover();
        await nextFrames(page);
        await expect(
          failing,
          `the pointer over check 2's words says it opened its facts at ${width} px`
        ).toHaveAttribute("aria-expanded", "false");
        await expect(
          rowBody(failing),
          `the pointer over check 2's words opened its facts at ${width} px`
        ).toHaveCount(0);
        await page.mouse.move(0, 0);

        await page.emulateMedia({ forcedColors: "active" });
        const painted = await paintedMarks(page);
        expect(painted.forced, `the page does not read forced colours at ${width} px`).toBe(true);
        expect(
          painted.read,
          `the cards draw no state's word or shape once the colours are forced at ${width} px`
        ).toBeGreaterThan(0);
        expect(
          painted.unseen,
          `a state's word or shape is not painted where a reader sees it once the colours are forced at ${width} px`
        ).toEqual([]);
        const glyphs = await glyphsWithNoBox(page);
        expect(
          glyphs.drawn,
          `the view draws no shape once the colours are forced at ${width} px`
        ).toBeGreaterThan(0);
        expect(
          glyphs.empty,
          `a shape draws no box once the colours are forced at ${width} px`
        ).toEqual([]);
        const pressed = issuePage(page).locator('[data-verification-chip][aria-pressed="true"]');
        await expect(pressed, `no one chip is pressed at ${width} px`).toHaveCount(1);
        await expect(
          pressed,
          `the pressed chip has no thicker edge once the colours are forced at ${width} px`
        ).toHaveCSS("border-top-width", "3px");
        await page.emulateMedia({ forcedColors: "none" });
      }

      await page.route(RESULTS_ROUTE, async (route) => {
        const answer = await route.fetch();
        const body: { checks?: { block_id: string; pass_stands?: unknown }[] } =
          await answer.json();
        for (const check of body.checks ?? []) {
          if (check.block_id === seeded.checks.passed) delete check.pass_stands;
        }
        await route.fulfill({ json: body, response: answer });
      });
      await page.setViewportSize(DESKTOP);
      await openPreset(page, seeded.key, "verification");
      await expect(
        verificationCardBoxes(page).first(),
        "the Verification view draws no statement on the rewritten answer"
      ).toBeVisible();
      await expectIssuePageDrawn(page);
      await expect
        .poll(
          async () =>
            (await drawnChecksNow())
              .filter((check) => check.state === "unreadable")
              .map((check) => [check.word, check.shape]),
          { message: "a check whose results the page cannot read draws no state of its own" }
        )
        .toEqual([[NODE_STATE_WORDS.check.unreadable, GLYPH_TOKENS.states.check.unreadable]]);
      expect(
        await checkLegendCounts(page),
        "the legend does not count the check whose results the page cannot read in its own state"
      ).toEqual(legendOf(await drawnChecksNow()));
      await page.unroute(RESULTS_ROUTE);
    },
    { details: "shut" }
  );
});

// SLOW(>=2s): a new issue's view loaded and waited out to a 1.5 s quiet window before it is read.
test("the Verification filter says an issue holds no checks, in its own column", async ({
  browser,
}) => {
  const bare = async () => {
    await createProject({ key: PROJECT, name: "Issue layout" });
    return await createIssue({ force: true, project: PROJECT, title: "Nothing to verify yet" });
  };
  await phase(browser, bare, async (page, seeded) => {
    const settling = watchApiRequests(page);
    await expectQueriesSettled(page, settling, () => openPreset(page, seeded.key, "verification"));
    const body = verificationBody(page);
    await expect(body, "the Verification filter draws no body of its own").toHaveCount(1);
    await expectIssuePageDrawn(page);
    await expect(
      tree(page).getByText(EMPTY_STATE_LINES.verification, { exact: true }),
      "the view's tree does not say the issue holds no checks"
    ).toHaveCount(1);
    await expect(
      page.getByText(EMPTY_STATE_LINES.verification, { exact: true }),
      "the line is drawn outside the Verification view's tree as well"
    ).toHaveCount(1);
    await expect(verificationCardBoxes(page), "an issue with no statement draws one").toHaveCount(
      0
    );
    expect(await nodeRows(page).count(), "an issue with no check draws a row").toBe(0);
  });
});

// SLOW(>=2s): the whole issue seeded, a second result recorded, and one load of the view.
test("with the browser's font at 32 px the line that opens a check's earlier results wraps inside its column", async ({
  browser,
}) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await recordPass(seeded, "1 passed, a second time");
    const { slug } = await getArtifact(seeded.verificationArtifactId);
    await page.setViewportSize({ height: DESKTOP.height, width: 800 });
    await openPreset(page, seeded.key, "verification");
    const earlier = verificationCheck(page, blockNodeId(slug, seeded.checks.passed)).locator(
      "[data-verification-earlier]"
    );
    await expect(earlier).toHaveText(`1 ${VERIFICATION_WORDS.earlier_one}`);
    await setDefaultFont(page, 32);
    expect(await boxesPastTheirCard(page), "an element reaches past its card").toEqual([]);
    expect(
      await verificationBody(page).evaluate((body) => {
        const column = body.parentElement ?? body;
        return column.scrollWidth - column.clientWidth;
      }),
      "the view scrolls sideways"
    ).toBe(0);
    await earlier.click();
    await expect(earlier).toHaveAttribute("aria-expanded", "true");
  });
});

// SLOW(>=2s): an issue, its child and their two documents seeded and waited for in the coverage
test("the Verification view draws a check's links, its agent's role and a child's checks @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedLinkedChecks, async (page, seeded) => {
    const { a, b, c, check } = seeded.nodes;
    const cut = new RegExp(
      `^${CONTROL_LABELS.read_more} · [\\d,]+ ${CONTROL_LABELS.read_more_words}$`,
      "u"
    );
    for (const width of [1440, 390]) {
      await page.setViewportSize({ height: width < 1024 ? PHONE.height : DESKTOP.height, width });
      await openPreset(page, seeded.key, "verification");
      await expectOpeningLanded(page);
      const statementA = verificationCard(page, a);
      await expect(
        statementA,
        `the Verification view draws no card for statement A at ${width} px`
      ).toHaveCount(1);
      await expectIssuePageDrawn(page);

      const cards = await verificationCards(page);
      expect(
        Object.fromEntries(cards.map((card) => [card.id, card.checks.map((one) => one.id)])),
        `the check is not drawn under each statement it serves and under no other at ${width} px`
      ).toEqual({ [a]: [check], [b]: [check], [c]: [] });
      const legend = await checkLegendCounts(page);
      const state = cards.find((card) => card.id === a)?.checks[0]?.state ?? "";
      expect(
        [Object.values(legend).reduce((sum, count) => sum + count, 0), legend[state]],
        `the legend does not count the check it draws twice once, in its state, at ${width} px`
      ).toEqual([1, 1]);

      const words = rowWords(statementA);
      const more = rowMore(statementA);
      await statementA.scrollIntoViewIfNeeded();
      await expect(more, `statement A draws no "more" at ${width} px`).toHaveText(cut);
      const heldBack = Number(/[\d,]+/u.exec(await more.innerText())?.[0]?.replace(/,/g, ""));
      expect(
        heldBack,
        `statement A's cut holds back 20 words or fewer at ${width} px`
      ).toBeGreaterThan(20);
      const cutHeight = (await words.boundingBox())?.height ?? Number.NaN;
      expect(cutHeight, `statement A is not cut at six lines at ${width} px`).toBeGreaterThan(
        5 * 22
      );
      expect(cutHeight, `statement A is not cut at six lines at ${width} px`).toBeLessThanOrEqual(
        6 * 22 + 1
      );
      const link = statementA.locator(`[data-verification-check-words] a[href="${RUNBOOK}"]`);
      const walk = tabWalk(page, 20);
      if (width === 1440) {
        await verificationChip(page, "all").focus();
        await walk(
          more,
          `Tab from the chip All does not reach statement A's "more" at ${width} px`
        );
        await page.keyboard.press("Enter");
      } else {
        await more.click();
        await page.mouse.move(0, 0);
      }
      await expect(more, `"more" does not open statement A at ${width} px`).toHaveText(
        CONTROL_LABELS.read_less
      );
      expect(
        await words.evaluate((element) => element.scrollHeight - element.clientHeight),
        `statement A hides a word once "more" opened it at ${width} px`
      ).toBeLessThanOrEqual(1);
      expect(
        await boxesPastTheirCard(page),
        `an element reaches past its card with statement A opened at ${width} px`
      ).toEqual([]);
      expect(
        await overlappingTexts(page),
        `two pieces of text are drawn over each other with statement A opened at ${width} px`
      ).toEqual([]);
      if (width === 1440) {
        await walk(
          link,
          `Tab from statement A's "more" does not reach the link in the check's words at ${width} px`
        );
      }

      await expect(
        link,
        `the check's words draw no link to the runbook at ${width} px`
      ).toHaveCount(1);
      const look = await linkLook(link);
      expect(look.color, `the link is not in the check's words' colour at ${width} px`).toBe(
        look.words
      );
      expect(look.line, `the link is not underlined at ${width} px`).toContain("underline");
      expect(
        look.underline,
        `the link is underlined in another colour than #A8A29E at ${width} px`
      ).toBe("rgb(168, 162, 158)");

      const referenceToB = statementA.locator(
        `[data-verification-check-words] a[data-row-reference="${seeded.referenceToB}"]`
      );
      await expect(
        referenceToB,
        `the check's words under A draw no chip for B at ${width} px`
      ).toHaveCount(1);
      await expect(
        referenceToB,
        `the chip for B in the check's words does not name B by its first words at ${width} px`
      ).toHaveText(chipWords(STATEMENT_B_WORDS));
      await expect
        .poll(() => verificationBody(page).innerText(), {
          message: `the view draws a dispatch:// address as words at ${width} px`,
        })
        .not.toContain("dispatch://");

      await expect(
        statementA.locator("[data-verification-result] [data-node-author]"),
        `the result does not name its agent by its role at ${width} px`
      ).toHaveText("Recorder");

      const alsoUnder = statementA.locator("[data-verification-check] [data-node-trail]");
      const chip = alsoUnder.locator("[data-node-chip]");
      await expect(
        chip,
        `the check under A names no other statement it serves at ${width} px`
      ).toHaveCount(1);
      const named = (await chip.innerText()).trim();
      await expect(
        alsoUnder,
        `the check under A does not say it is also under B at ${width} px`
      ).toHaveText(`${CONTROL_LABELS.also_under} ${named}`);
      expect(named, `"Also under" names B by no words at ${width} px`).not.toBe("");
      expect(
        named.length,
        `"Also under" names B by more than 32 characters at ${width} px: "${named}"`
      ).toBeLessThanOrEqual(32);
      expect(
        STATEMENT_B_WORDS.startsWith(named.replace(/…$/u, "")),
        `"Also under" names B by other than its first words at ${width} px: "${named}"`
      ).toBe(true);

      expect(
        cards.find((card) => card.id === c)?.gapKinds,
        `statement C carries a gap at ${width} px`
      ).toEqual([]);
      await expect(
        verificationCard(page, c).locator("[data-verification-elsewhere]"),
        `statement C does not say a check of the issue under this one serves it at ${width} px`
      ).toHaveText(`1 ${VERIFICATION_WORDS.elsewhere_one}`);
      await expect(
        page.locator("[data-verification-covered]"),
        `statement C is not counted covered at ${width} px`
      ).toHaveText(`3 ${VERIFICATION_WORDS.of} 3 ${VERIFICATION_WORDS.covered}`);

      const checkUnderA = statementA.locator("[data-verification-check]");
      await checkUnderA.locator("[data-verification-check-words]").focus();
      await expect(
        rowBody(checkUnderA).first(),
        `the focus on the check's words under A does not open its facts at ${width} px`
      ).toBeVisible();
      expect(
        await boxesPastTheirCard(page),
        `an element reaches past its card with the check's facts open under A at ${width} px`
      ).toEqual([]);
      expect(
        await overlappingTexts(page),
        `two pieces of text are drawn over each other with the check's facts open under A at ${width} px`
      ).toEqual([]);
    }
  });
});

// SLOW(>=2s): a whole seeded issue loaded and waited out to a quiet window twice, a walk of up to
test("the Verification view is worked by the keyboard alone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const copied = await recordClipboard(page);
    await recordPass(seeded, "1 passed, a second time");
    const [{ slug: specSlug }, { slug: verificationSlug }, coverage, results] = await Promise.all([
      getArtifact(seeded.specArtifactId),
      getArtifact(seeded.verificationArtifactId),
      getIssueCoverage(seeded.key),
      getIssueResults(seeded.key),
    ]);
    const nodeOf = (index: number) => blockNodeId(specSlug, requirementBlockId(index));
    const checkOf = (index: number) =>
      blockNodeId(verificationSlug, seeded.checks.all[index - 1] ?? "");
    const statements = coverage.requirements ?? [];
    const command =
      (results.checks ?? []).find((one) => one.block_id === seeded.checks.passed)?.run ?? "";
    expect(command, "check 1 holds no command").not.toBe("");

    const traffic = await watchLoad(page);
    await expectNothingLater(page, traffic, async () => {
      await gotoIssue(page, presetPath(seeded.key, "conversation"));
      await expectIssuePageDrawn(page);
    });
    const loaded = new Set(traffic.requests.map((request) => `${request.method} ${request.path}`));
    traffic.reset();
    await expectOpeningLanded(page);
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("k");
    const body = verificationBody(page);
    await expect
      .poll(() => focusInside(body), {
        message: "t k left the focus outside the Verification view",
      })
      .toBe(true);
    await expect(page, "t k did not open the Verification view's address").toHaveURL(
      new RegExp(`${presetPath(seeded.key, "verification")}$`)
    );
    await expect(
      verificationIssueRow(page),
      "t k left the focus on another element of the view than the issue's row"
    ).toBeFocused();
    const band = (await identityBlockBottom(page)) ?? 0;
    const top = await body.evaluate((element) => element.getBoundingClientRect().top);
    expect(
      top,
      `t k left the view's top under the header's band, which ends at ${band} px`
    ).toBeGreaterThanOrEqual(band);
    expect(top, "t k left the view's top below the screen").toBeLessThan(
      page.viewportSize()?.height ?? 0
    );
    await expectNothingLater(page, traffic, () => expect(verificationIssueRow(page)).toBeFocused());
    const statesReads = traffic.requests.filter(
      (request) =>
        new URL(request.path, page.url()).pathname === "/api/v1/agents/states" &&
        !loaded.has(`${request.method} ${request.path}`)
    );
    expect(
      traffic.requests
        .filter((request) => {
          const url = new URL(request.path, page.url());
          return (
            url.pathname !== "/api/v1/agents/states" &&
            (url.pathname === "/api/v1/agents" || !loaded.has(`${request.method} ${request.path}`))
          );
        })
        .map((request) => `${request.method} ${request.path}`),
      "t k sent a full-roster read or a new non-states request under /api/"
    ).toEqual([]);
    for (const request of statesReads) {
      const sent = `${request.method} ${request.path}`;
      const query = new URL(request.path, page.url()).searchParams;
      expect(request.method, `t k sent a non-GET states request: ${sent}`).toBe("GET");
      expect(
        [...query.keys()].sort(),
        `t k sent states parameters other than two ids: ${sent}`
      ).toEqual(["id", "id"]);
      expect(
        query.getAll("id").sort(),
        `t k read states other than the drawn agents: ${sent}`
      ).toEqual([PLANNER, recorderActor.id].sort());
    }
    expect(
      statesReads.length,
      "t k sent more than one new batched states request for the drawn agents"
    ).toBeLessThanOrEqual(1);

    const walk = tabWalk(page, 40);
    expect(
      await walk(verificationChip(page, "all"), "Tab does not reach the chip All"),
      "the first Tab after t k reaches another control than the chip All"
    ).toBe(1);
    await walk(verificationChip(page, "not_met"), "Tab does not reach the chip Not met");
    await page.keyboard.press("Enter");
    await expect
      .poll(async () => (await verificationCards(page)).map((card) => card.id), {
        message: "Enter on the chip Not met does not draw statement 2 alone",
      })
      .toEqual([nodeOf(2)]);
    await page.keyboard.press("Enter");
    await expect
      .poll(async () => (await verificationCards(page)).length, {
        message: "a second Enter on the chip Not met does not draw every statement",
      })
      .toBe(statements.length);
    const check1 = verificationCheck(page, checkOf(1));
    await walk(
      check1.locator("[data-verification-check-words]"),
      "Tab does not reach check 1's words"
    );
    await expect(
      rowBody(check1).first(),
      "the focus on check 1's words does not open its facts"
    ).toBeVisible();
    await walk(
      rowBody(check1)
        .getByRole("button", { exact: true, name: CONTROL_LABELS.copy_command })
        .first(),
      "Tab does not reach the copy control of check 1's command"
    );
    await page.keyboard.press("Enter");
    await expect
      .poll(copied, {
        message: "Enter on the copy control does not write check 1's whole command",
      })
      .toEqual([command]);
    await walk(
      check1.locator("[data-verification-earlier]"),
      "Tab does not reach check 1's line of earlier results"
    );
    await page.keyboard.press("Enter");
    await expect
      .poll(() => check1.locator("[data-verification-result]").count(), {
        message: "Enter on check 1's line of earlier results does not draw two results",
      })
      .toBe(2);

    await page.keyboard.press("Home");
    await expect(verificationIssueRow(page), "Home does not focus the issue's row").toBeFocused();
    await page.keyboard.press("j");
    await expect(
      verificationCard(page, nodeOf(1)),
      "j does not move from the issue's row to statement 1's"
    ).toBeFocused();
    await page.keyboard.press("ArrowRight");
    await expect(check1, "ArrowRight does not move from statement 1 to its check").toBeFocused();
    await expect(
      rowBody(check1).first(),
      "the focus on check 1's row does not draw its facts"
    ).toBeVisible();
    await page.keyboard.press("Enter");
    await expect(check1, "Enter on check 1's row does not shut its facts").toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await expect(rowBody(check1), "check 1 draws facts it shut").toHaveCount(0);
    await page.keyboard.press("Enter");
    await expect(check1, "a second Enter on check 1's row does not open its facts").toHaveAttribute(
      "aria-expanded",
      "true"
    );
    await page.keyboard.press("j");
    await expect(check1, "j does not move on from check 1's row").not.toBeFocused();
    await expect(check1, "j shut the facts that Enter opened on check 1").toHaveAttribute(
      "aria-expanded",
      "true"
    );
    await page.keyboard.press("End");
    await expect(
      body.locator("[data-node-row]").last(),
      "End does not reach the view's last row"
    ).toBeFocused();

    const check2 = verificationCheck(page, checkOf(2));
    await expect(check2, "check 2's facts are drawn before a press").toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await check2.locator("[data-verification-result]").first().click();
    await expect(
      check2,
      "a click on check 2's latest result does not open its facts"
    ).toHaveAttribute("aria-expanded", "true");
    const check3 = verificationCheck(page, checkOf(3));
    await expect(check3, "check 3's facts are drawn before a press").toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await rowWords(verificationCard(page, nodeOf(3))).click();
    await page.mouse.move(0, 0);
    await expect(
      check3,
      "a click on statement 3's words does not open check 3's facts"
    ).toHaveAttribute("aria-expanded", "true");

    const scan = await new AxeBuilder({ page })
      .include("[data-verification-body]")
      .withRules([
        "aria-required-children",
        "aria-required-parent",
        "nested-interactive",
        "aria-allowed-attr",
        "aria-valid-attr-value",
        "button-name",
        "link-name",
      ])
      .analyze();
    expect(
      scan.violations.flatMap((violation) =>
        violation.nodes.map(
          (node) =>
            `${violation.id} at ${node.target
              .map((part) => (Array.isArray(part) ? part.join(" ") : String(part)))
              .join(" ")}`
        )
      ),
      "axe finds the view's tree breaking a rule of its structure"
    ).toEqual([]);

    await verificationCard(page, nodeOf(1)).focus();
    await page.keyboard.press("t");
    await page.keyboard.press("k");
    await expect(page, "t k from a row of the view does not turn it off").toHaveURL(
      new RegExp(`${presetPath(seeded.key, "conversation")}$`)
    );
    await expect(body, "t k from a row of the view leaves the view drawn").toHaveCount(0);

    await gotoIssue(page, presetPath(seeded.key, "verification"));
    await expectOpeningLanded(page);
    await expect(
      verificationIssueRow(page),
      "the view's own address leaves the focus elsewhere than on the issue's row"
    ).toBeFocused();
  });
});

// SLOW(>=2s): a whole seeded issue loaded and settled, then its blocks read refused three times
test("the Verification view keeps its rows when its document's blocks read fails after it answered", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const { ids, truth } = await openSettledView(page, seeded);
    const cards = await verificationCardBoxes(page).count();
    const { slug: verificationSlug } = await getArtifact(seeded.verificationArtifactId);

    const blocksRead = await refuseBlocksRead(page, seeded.verificationArtifactId);

    await verificationCard(page, ids[0] ?? "").focus();
    await page.keyboard.press("t");
    await page.keyboard.press("k");
    await expect(page, "t k from a row of the view does not turn it off").toHaveURL(
      new RegExp(`${presetPath(seeded.key, "conversation")}$`)
    );
    await expect(verificationBody(page), "t k from a row of the view leaves it drawn").toHaveCount(
      0
    );
    await expectIssuePageDrawn(page);

    await createComment(seeded.key, {
      anchor: { artifact: verificationSlug, quote: "How the issue page is proved." },
      body: "Read this before the checks.",
    });
    await expect
      .poll(() => blocksRead.refusals(), {
        message: "the page does not ask the Verification document's blocks again, three times",
      })
      .toBeGreaterThanOrEqual(3);
    await nextFrames(page);

    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("k");
    await expect(page, "t k from the page does not turn the view on again").toHaveURL(
      new RegExp(`${presetPath(seeded.key, "verification")}$`)
    );
    await expect(
      verificationCardBoxes(page),
      "the view drew nothing once its blocks read failed after it had answered"
    ).toHaveCount(cards);
    await expect
      .poll(() => readServed(page, ids), {
        message: "a statement draws otherwise once the blocks read failed after the view answered",
      })
      .toEqual(truth);
    await blocksRead.lift();
  });
});

// SLOW(>=2s): a whole seeded issue loaded three times: settled, with the blocks read held, and
test("the Verification view says nothing of a check's statements before the Verification document's blocks are read", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await page.clock.install();
    const { ids, truth } = await openSettledView(page, seeded);
    expect(truth.loose, "the settled view draws a check that serves no statement").toEqual([]);

    const blocksRoute = (url: URL) => readsBlocks(url, seeded.verificationArtifactId);
    const answered = (path: string) =>
      page.waitForResponse((response) => new URL(response.url()).pathname === path);
    const readsAnswered = () =>
      Promise.all([
        answered(`/api/v1/issues/${seeded.key}/coverage`),
        answered(`/api/v1/issues/${seeded.key}/results`),
      ]);
    const out = new Set<Request>();
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (url.pathname.startsWith("/api/") && !blocksRoute(url)) out.add(request);
    });
    page.on("requestfinished", (request) => out.delete(request));
    page.on("requestfailed", (request) => out.delete(request));
    const contradictedOver = async (): Promise<string[]> => {
      let endedBefore = false;
      await expect
        .poll(
          () => {
            const twice = out.size === 0 && endedBefore;
            endedBefore = out.size === 0;
            return twice;
          },
          {
            intervals: [20, 50, 100],
            message: "a read of the view other than its Verification document's blocks never ended",
          }
        )
        .toBe(true);
      const seen = new Set<string>();
      for (let spent = 0; spent <= 1_500; spent += 100) {
        await page.evaluate(() => {
          const update = Promise.withResolvers<void>();
          const probe = new IntersectionObserver(() => {
            probe.disconnect();
            update.resolve();
          });
          probe.observe(document.documentElement);
          return update.promise;
        });
        const served = await readServed(page, ids);
        for (const one of contradictions(truth, served)) seen.add(one);
        await page.clock.runFor(100);
      }
      await page.clock.setSystemTime(Date.now());
      return [...seen];
    };

    const held = Promise.withResolvers<void>();
    const hold = async (route: Route) => {
      await held.promise;
      await route.continue();
    };
    await page.route(blocksRoute, hold);
    const heldReads = readsAnswered();
    out.clear();
    await openPreset(page, seeded.key, "verification");
    await heldReads;
    expect(
      await contradictedOver(),
      "the view draws what its reads do not say while the Verification document's blocks read is out"
    ).toEqual([]);
    held.resolve();
    await expect
      .poll(() => readServed(page, ids), {
        message: "the view does not settle once the held blocks read answers",
      })
      .toEqual(truth);
    await page.unroute(blocksRoute, hold);

    const blocksRead = await refuseBlocksRead(page, seeded.verificationArtifactId);
    const refusedReads = readsAnswered();
    out.clear();
    await openPreset(page, seeded.key, "verification");
    await Promise.all([refusedReads, blocksRead.refused(3)]);
    const failedLine = verificationUnreadable(page, "blocks");
    const retry = failedLine.getByRole("button", { exact: true, name: "Retry" });
    await expect(
      failedLine,
      "the view draws no failed-read line with Retry once its blocks read failed from the first load"
    ).toHaveCount(1);
    await expect(
      failedLine,
      "the failed-read line does not say the view could not load the verification document"
    ).toContainText(STATE_LINES.verification_unreadable);
    await expect(retry, "the blocks read's failed-read line draws no Retry").toHaveCount(1);
    await expect(
      verificationUnreadable(page),
      "the view draws a failed-read line for a read that answered"
    ).toHaveCount(1);
    expect(
      await contradictedOver(),
      "the view draws what its reads do not say once the Verification document's blocks read failed"
    ).toEqual([]);
    await expect(
      verificationCardBoxes(page),
      "the view draws a card once its blocks read failed from the first load"
    ).toHaveCount(0);
    await expect(
      nodeRows(page),
      "the view draws a row once its blocks read failed from the first load"
    ).toHaveCount(0);

    await blocksRead.lift();
    await retry.click();
    await expect
      .poll(() => readServed(page, ids), {
        message: "Retry does not bring the view to its settled rows",
      })
      .toEqual(truth);
    await expect(
      verificationUnreadable(page),
      "the failed-read line stays once Retry brought the view its blocks"
    ).toHaveCount(0);
  });
});

// SLOW(>=2s): an issue with one statement of 200 words seeded and its view loaded and walked by
test("the Verification view gives no tab stop to a link its cut statement hides", async ({
  browser,
}) => {
  const seed = async () => {
    await createProject({ key: PROJECT, name: "Issue layout" });
    return await createIssue({
      force: true,
      project: PROJECT,
      spec: `:::requirement{#r-cut}\n${longWords("stated", 200)} Read [the runbook](${RUNBOOK}) last.\n:::\n`,
      title: "A cut statement hides its last link",
    });
  };
  await phase(browser, seed, async (page, seeded) => {
    await openPreset(page, seeded.key, "verification");
    await expectOpeningLanded(page);
    const card = verificationCardBoxes(page).first();
    const words = card.locator("[data-node-words]").first();
    const more = card.locator("[data-node-more]");
    const link = words.locator(`a[href="${RUNBOOK}"]`);
    await card.scrollIntoViewIfNeeded();
    await expect(more, "the statement of 200 words is not cut").toHaveText(/^more · /u);
    const focusHidden = () =>
      words.evaluate((element) => {
        const focused = document.activeElement;
        if (focused === null || !element.contains(focused)) return null;
        const box = element.getBoundingClientRect();
        const rect = focused.getBoundingClientRect();
        const drawn = rect.bottom > box.top && rect.top < box.bottom;
        return drawn ? null : (focused.textContent ?? "").trim();
      });
    expect(
      await link.evaluate((element) => {
        const box = element.closest("[data-node-words]")?.getBoundingClientRect();
        return box !== undefined && element.getBoundingClientRect().top >= box.bottom;
      }),
      "the cut does not hide the statement's last link"
    ).toBe(true);

    await expect(verificationIssueRow(page)).toBeFocused();
    const hidden: string[] = [];
    let reached = false;
    for (let pressed = 0; pressed < 20 && !reached; pressed += 1) {
      await page.keyboard.press("Tab");
      const held = await focusHidden();
      if (held !== null) hidden.push(held);
      reached = await more.evaluate((element) => element === document.activeElement);
    }
    expect(hidden, "Tab puts the focus on a link the cut statement hides").toEqual([]);
    expect(reached, "Tab does not reach the cut statement's more in 20 presses").toBe(true);

    await page.keyboard.press("Enter");
    await expect(more, "Enter on more does not open the statement").toHaveText(
      CONTROL_LABELS.read_less
    );
    await page.keyboard.press("Shift+Tab");
    await expect(
      link,
      "Shift+Tab from less does not reach the opened statement's link"
    ).toBeFocused();
    expect(await focusHidden(), "the opened statement's link is focused outside its words").toBe(
      null
    );
  });
});

// SLOW(>=2s): a whole seeded issue loaded with its blocks read refused, asked again three times
test("the Verification view keeps the focus in the view when Retry is pressed by the keyboard", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const blocksRead = await refuseBlocksRead(page, seeded.verificationArtifactId);
    await openPreset(page, seeded.key, "verification");
    const body = verificationBody(page);
    const retry = verificationUnreadable(page, "blocks").getByRole("button", {
      exact: true,
      name: "Retry",
    });
    await expect(retry, "the refused blocks read draws no Retry").toHaveCount(1);

    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("k");
    await expect(page, "the first t k did not turn the Verification view off").toHaveURL(
      new RegExp(`${presetPath(seeded.key, "conversation")}$`)
    );
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("k");
    await expect(
      retry,
      "t k with the blocks read refused leaves the focus elsewhere than its Retry"
    ).toBeFocused();
    await expect(retry, "t k leaves the refused read's Retry off the screen").toBeInViewport();
    const band = (await identityBlockBottom(page)) ?? 0;
    await expect
      .poll(() => retry.evaluate((element) => element.getBoundingClientRect().top), {
        message: `t k left the refused read's Retry under the header's band, which ends at ${band} px`,
      })
      .toBeGreaterThanOrEqual(band);

    const onPageBody = () =>
      page.evaluate(
        () => document.activeElement === null || document.activeElement === document.body
      );

    await expect(
      retry,
      "the blocks read the view's return asked again is still out"
    ).not.toHaveAttribute("aria-busy");
    await retry.focus();
    const asked = blocksRead.refusals();
    await page.keyboard.press("Enter");
    await nextFrames(page);
    expect(
      await onPageBody(),
      "Enter on Retry leaves the focus on the page's body while the read is asked again"
    ).toBe(false);
    await expect
      .poll(() => blocksRead.refusals() - asked, {
        message: "Retry does not ask the blocks read again",
      })
      .toBeGreaterThanOrEqual(3);
    await expect(retry, "the read refused again draws no Retry").toHaveCount(1);
    await nextFrames(page);
    expect(
      await onPageBody(),
      "Enter on Retry leaves the focus on the page's body once the read is refused again"
    ).toBe(false);
    expect(
      await focusInside(body),
      "Enter on Retry leaves the focus outside the view once the read is refused again"
    ).toBe(true);

    await expect(retry, "the blocks read the Retry asked again is still out").not.toHaveAttribute(
      "aria-busy"
    );
    await blocksRead.lift();
    await retry.focus();
    await page.keyboard.press("Enter");
    await nextFrames(page);
    expect(
      await onPageBody(),
      "Enter on Retry leaves the focus on the page's body while the read that will answer is out"
    ).toBe(false);
    await expect
      .poll(() => verificationCardBoxes(page).count(), {
        message: "Retry does not bring the view its rows once the read answers",
      })
      .toBeGreaterThan(0);
    await nextFrames(page);
    expect(
      await onPageBody(),
      "Enter on Retry leaves the focus on the page's body once the read answered"
    ).toBe(false);
    expect(
      await focusInside(body),
      "Enter on Retry leaves the focus outside the view once the read answered"
    ).toBe(true);
    await expect(
      verificationIssueRow(page),
      "once the read answered, Enter on Retry leaves the focus elsewhere than the view's first row"
    ).toBeFocused();
    await page.keyboard.press("j");
    await nextFrames(page);
    expect(
      await body.evaluate(
        (element) =>
          element.contains(document.activeElement) &&
          document.activeElement?.getAttribute("role") === "treeitem"
      ),
      "after Retry the tree does not answer j with a row"
    ).toBe(true);
  });
});

const LIVE_BLOCKS = { check: "c-live", statement: "r-live" } as const;

interface LiveCheckSeed {
  readonly check: string;
  readonly key: string;
  readonly pass: string;
  readonly repository: string;
}

async function seedLiveCheck(): Promise<LiveCheckSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: `:::requirement{#${LIVE_BLOCKS.statement}}\nThe deployed program answers its health check.\n:::\n`,
    title: "A production check reads the deploy of its program",
  });
  const repository = await seedLandedMerge(issue.key);
  const run = "curl -fsS https://dispatch.example/healthz";
  const verification = await createIssueArtifact(issue.key, {
    content:
      "How production is proved.\n\n" +
      `:::check{#${LIVE_BLOCKS.check} serves="${specBlockRef(issue.key, LIVE_BLOCKS.statement)}"` +
      ` surface="api" run="${run}" when="after_merge" subject="production" program="dispatch"}\n` +
      "The deployed program answers its health check.\n:::\n",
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
  return {
    check: blockNodeId(verification.artifact.slug, LIVE_BLOCKS.check),
    key: issue.key,
    pass: recorded.result.id,
    repository,
  };
}

async function liveAnswer(seeded: LiveCheckSeed) {
  const block = ((await getIssueResults(seeded.key)).checks ?? []).find(
    (one) => one.block_id === LIVE_BLOCKS.check
  );
  const pass = (block?.results ?? []).find((one) => one.id === seeded.pass);
  return {
    answer: block?.pass_stands.answer,
    commit: pass?.commit_stands?.answer,
    counted: pass !== undefined && pass.not_counted === undefined,
    reason: block?.pass_stands.reason,
  };
}

// SLOW(>=2s): an issue with a merged pull request, a check and a pass seeded and waited for in the
test("the Verification view reads a production check after the merge by the deploy of its program", async ({
  browser,
}) => {
  await phase(browser, seedLiveCheck, async (page, seeded) => {
    const drawn = verificationCheck(page, seeded.check);
    await expect
      .poll(() => liveAnswer(seeded), {
        message: "the results read does not answer the pass at the merge as one with no deploy",
      })
      .toEqual({ answer: "unknown", commit: "at_basis", counted: true, reason: "no_deploy" });
    await openPreset(page, seeded.key, "verification");
    await expect(drawn, "the Verification view draws no row for the production check").toHaveCount(
      1
    );
    await expect(
      drawn,
      "with no deploy of its program, the production check does not read Cannot tell"
    ).toHaveAttribute("data-node-state", "unmarked");

    await recordDeploy({ commit: STRAY_SHA, program: "dispatch", repo: seeded.repository });
    await expect
      .poll(() => liveAnswer(seeded), {
        message:
          "the results read does not count the pass at the merge for nothing after the deploy",
      })
      .toEqual({
        answer: "unknown",
        commit: "at_basis",
        counted: false,
        reason: "deploy_not_merged",
      });
    await openPreset(page, seeded.key, "verification");
    await expect(
      drawn,
      "the Verification view draws no row for the production check after the deploy"
    ).toHaveCount(1);
    await expect(
      drawn,
      "after a deploy of its program at another commit, the production check does not read Cannot tell"
    ).toHaveAttribute("data-node-state", "unmarked");
  });
});
