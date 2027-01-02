/** @stack real the server's decisions read sorts the view; a sent Change is re-read */
import { isIdPrefix } from "@legion/contracts";
import type { Browser, Page, Route } from "@playwright/test";

import { IDENTITY_HEIGHT_PROPERTY } from "../web/src/features/issue-page/identity-block";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  DECISIONS_WORDS,
  NODE_STATE_WORDS,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  editArtifact,
  getArtifact,
  getAsk,
  getIssueDecisions,
  listComments,
  patchIssue,
} from "./api";
import { readsBlocks } from "./document-reads";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { seedDecisionsFilter, seedReviewList, seedWholeIssue } from "./issue-layout-seed";
import { asPlanner } from "./issue-layout-seed-support";
import { OPEN_QUESTION_BLOCK_ID } from "./issue-layout-seed-text";
import { gotoIssue, openDetails, phase, presetToggle } from "./issue-page";
import {
  DESKTOP,
  drawnRows,
  expectIssuePageDrawn,
  expectOpeningLanded,
  expectRowGroups,
  expectRowLayouts,
  focusRow,
  focusThePage,
  nodeRow,
  PHONE,
  parentOfRow,
  type RowLayout,
  rowBody,
  rowGroups,
  rowLayouts,
  rowOf,
  unfoldEveryBranch,
} from "./issue-page-g";
import { liveUpdateTakesTheParentLink } from "./issue-page-h";
import {
  expectFallbackLine,
  FALLBACK_LINES,
  focusedNodeId,
  focusInside,
  GONE_COMMENT,
  onScreen,
  openPreset,
  outlineRows,
  tabStopRow,
} from "./issue-page-i";
import { planBody } from "./issue-page-k";
import { withIssuePage } from "./issue-page-option";
import {
  computedBorderWidth,
  controlLook,
  decisionStatementNames,
  decisionsBody,
  decisionsFoot,
  decisionsPart,
  decisionsPartRows,
  decisionsPartsDrawn,
  decisionsRows,
  decisionsWordsWithSource,
  reviewFlag,
  seedDecisionsLayout,
} from "./issue-page-q";
import { openSettledView, verificationBody } from "./issue-page-v";
import { pressChord } from "./keyboard";
import { expect, test } from "./test";
import { expectNothingLater, expectQueriesSettled, watchApiRequests, watchLoad } from "./traffic";
import { asUser } from "./users";

function paragraphForm(stored: string): string {
  return stored
    .split(/\n[ \t]*\n/u)
    .map((paragraph) => paragraph.replace(/^ {1,3}/u, ""))
    .join("\n\n");
}

const VIOLET = "rgb(124, 58, 237)";
const PAPER = "rgb(255, 255, 255)";

// SLOW(>=2s): the whole issue seeded with three more writes, the view loaded and read at two
test("the Decisions filter draws its four parts and quotes the person's answer", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedDecisionsFilter, async (page, seeded) => {
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const D = (index: number) => blockNodeId(specSlug, seeded.decisions[index] ?? "");
    const open = blockNodeId(specSlug, OPEN_QUESTION_BLOCK_ID);
    const stored = (await getAsk(seeded.optionedAskId)).ask.answer;
    expect(stored?.text ?? "", "the seed's answered ask holds no answer").not.toBe("");
    const squeezed = (text: string) => text.replace(/\s+/gu, "");
    const headings = {
      agents: squeezed(`3 ${DECISIONS_WORDS.agents_many}`),
      open_questions: squeezed(`${DECISIONS_WORDS.parts.open_questions} 1`),
      review: squeezed(`${DECISIONS_WORDS.parts.review} 3`),
      yours: squeezed(`${DECISIONS_WORDS.parts.yours} 4`),
    };
    const parts = async () =>
      (await decisionsPartsDrawn(page)).map((part) => ({
        ...part,
        heading: squeezed(part.heading),
      }));
    for (const size of [DESKTOP, PHONE]) {
      const at = `at ${size.width} px`;
      await page.setViewportSize(size);
      await openPreset(page, seeded.key, "decisions");
      await expect.poll(parts, { message: `the four parts ${at}` }).toEqual([
        { count: "1", heading: headings.open_questions, part: "open_questions", rows: [open] },
        { count: "3", heading: headings.review, part: "review", rows: [D(5), D(0), D(1)] },
        {
          count: "4",
          heading: headings.yours,
          part: "yours",
          rows: [D(4), seeded.declinedAskId, seeded.optionedAskId, seeded.answeredAskId],
        },
        { count: "3", heading: headings.agents, part: "agents", rows: [] },
      ]);
      await expectIssuePageDrawn(page);
      expect(
        await page.evaluate(() => {
          const body = document.querySelector("[data-decisions-body]")?.cloneNode(true);
          if (!(body instanceof Element)) return null;
          for (const row of body.querySelectorAll("[data-node-row]")) row.remove();
          return {
            paragraphs: body.querySelectorAll("p").length,
            text: (body.textContent ?? "").replace(/\s+/gu, ""),
          };
        }),
        `words outside the rows ${at}`
      ).toEqual({
        paragraphs: 0,
        text: `${headings.open_questions}${headings.review}${headings.yours}${headings.agents}`,
      });

      const declined = nodeRow(page, seeded.declinedAskId).first();
      await expect(declined.locator("[data-ask-declined] p").first()).toHaveText(
        `alice ${DECISIONS_WORDS.declined}`
      );
      await expect(declined.locator("[data-declined-note]")).toHaveText(
        "The release owner decides this one."
      );
      expect(rowOf(await drawnRows(page), seeded.declinedAskId)).toMatchObject({
        answerLine: null,
        answerText: null,
        state: "declined",
        stateWord: NODE_STATE_WORDS.ask.declined,
      });

      const asked = nodeRow(page, seeded.optionedAskId).first();
      await asked.focus();
      await expect
        .poll(async () => rowOf(await drawnRows(page), seeded.optionedAskId)?.answerText ?? null, {
          message: `the answered ask does not draw the person's answer as the store holds it ${at}`,
        })
        .toBe(paragraphForm(stored?.text ?? ""));
      await expect(asked.locator('[data-node-option="chosen"]')).toHaveCount(1);
      await expect(asked.locator('[data-node-option="chosen"]')).toContainText("Rail");
      await expect(asked.locator("[data-node-option]")).toHaveCount(2);
      expect(
        rowOf(await drawnRows(page), seeded.optionedAskId)?.answerAuthor,
        `the answered ask does not name who answered ${at}`
      ).toBe(stored?.user);
      expect(await nodeRow(page, D(1)).count(), `the settling decision's rows ${at}`).toBe(1);

      await decisionsFoot(page).click();
      await expect
        .poll(async () => (await decisionsPartRows(page, "agents")).length, {
          message: `the foot did not unfold ${at}`,
        })
        .toBe(3);
      const rows = await drawnRows(page);
      expect(rowOf(rows, D(5))).toMatchObject({
        state: "waiting_review",
        stateWord: NODE_STATE_WORDS.decision.waiting_review,
      });
      expect(rowOf(rows, D(4))).toMatchObject({
        state: "kept",
        stateWord: `${NODE_STATE_WORDS.decision.kept} alice`,
      });
      expect(rowOf(rows, D(6))).toMatchObject({
        state: "replaced",
        stateWord: NODE_STATE_WORDS.decision.replaced,
      });
      expect(rowOf(rows, D(2))?.unsure, `the unsure decision does not say so ${at}`).toBe(
        CONTROL_LABELS.unsure
      );

      expect(await nodeRow(page, seeded.answeredAskId).count()).toBe(1);
      await expect(
        nodeRow(page, D(1)).locator("[data-decision-statement] a"),
        `the decision that settles the answered question does not reach the three statements it shaped ${at}`
      ).toHaveCount(3);
      await expect(nodeRow(page, D(0)).locator("[data-decision-statement] a")).toHaveCount(2);

      expect(
        await page.evaluate(() =>
          [...document.querySelectorAll("[data-decisions-body] [data-node-row]")]
            .filter((row) => row.querySelectorAll("a[data-entry-link]").length !== 1)
            .map((row) => row.getAttribute("data-node-id"))
        ),
        `entries with no link of their own ${at}`
      ).toEqual([]);
      await expect(
        nodeRow(page, seeded.optionedAskId).locator("a[data-entry-link]")
      ).toHaveAttribute("href", `/issues/${seeded.key}/asks/${seeded.optionedAskId}`);
    }

    await page.setViewportSize(DESKTOP);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await expect
      .poll(
        async () => {
          await unfoldEveryBranch(page);
          const outline = await drawnRows(page);
          return {
            kept: rowOf(outline, D(4))?.stateWord,
            parent: await parentOfRow(page, D(1)),
            replaced: rowOf(outline, D(6))?.stateWord,
            waiting: rowOf(outline, D(5))?.stateWord,
          };
        },
        {
          message:
            "with no filter on, a decision does not read its state, or the decision that answers the ask is not drawn under it",
        }
      )
      .toEqual({
        kept: `${NODE_STATE_WORDS.decision.kept} alice`,
        parent: seeded.answeredAskId,
        replaced: NODE_STATE_WORDS.decision.replaced,
        waiting: NODE_STATE_WORDS.decision.waiting_review,
      });
  });
});

// SLOW(>=2s): a seeded issue whose view is loaded and read at two widths with the foot's
test("only a decision that changed a statement waits for review @phone", async ({ browser }) => {
  test.setTimeout(150_000);
  const phone = test.info().project.name === "iphone";
  const sizes = phone ? [PHONE] : [DESKTOP, PHONE];
  await phase(browser, seedReviewList, async (page, seeded) => {
    const id = (block: string) => blockNodeId(seeded.specSlug, block);
    for (const size of sizes) {
      const at = `at ${size.width} px`;
      await page.setViewportSize(size);
      await openPreset(page, seeded.key, "decisions");
      await expect
        .poll(() => decisionsPartRows(page, "review"), { message: `the review list ${at}` })
        .toEqual([id(seeded.tiedNewer), id(seeded.tiedOlder)]);
      await expectIssuePageDrawn(page);
      for (const block of [seeded.tiedNewer, seeded.tiedOlder]) {
        await expect(
          nodeRow(page, id(block)).locator("button[data-row-action]"),
          `${block} draws no Keep and Change ${at}`
        ).toHaveText([CONTROL_LABELS.keep_decision, CONTROL_LABELS.change_decision]);
      }
      if (size === DESKTOP) await expect(reviewFlag(page), `the flag ${at}`).toHaveText("2");
      expect(
        await decisionsPartRows(page, "agents"),
        `the foot draws its rows unasked ${at}`
      ).toEqual([]);
      await decisionsFoot(page).click();
      await expect
        .poll(async () => [...(await decisionsPartRows(page, "agents"))].sort(), {
          message: `the foot's rows ${at}`,
        })
        .toEqual([id(seeded.tiedToNote), id(seeded.untied)].sort());
      for (const block of [seeded.tiedToNote, seeded.untied]) {
        await expect(
          nodeRow(page, id(block)).locator("button[data-row-action]"),
          `${block} draws a Keep or a Change ${at}`
        ).toHaveCount(0);
      }
      await expect
        .poll(() => decisionsWordsWithSource(page), {
          message: `a decision's words draw their source ${at}`,
        })
        .toEqual([]);
    }
    if (phone) return;
    await page.setViewportSize(DESKTOP);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await unfoldEveryBranch(page);
    for (const block of [seeded.tiedToNote, seeded.untied]) {
      const row = await focusRow(page, id(block));
      expect(await parentOfRow(page, id(block)), `${block} hangs under another row`).toBeNull();
      await expect(
        row.locator("button[data-row-action]"),
        `${block} draws a Keep or a Change in the outline`
      ).toHaveCount(0);
    }
    await expect(reviewFlag(page)).toHaveText("2");
  });
});

// SLOW(>=2s): a seeded issue whose view is loaded and a Change sent and waited on until the
test("a change sent on a decision is drawn on it, and the decision leaves the review list", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedReviewList, async (page, seeded) => {
    const id = (block: string) => blockNodeId(seeded.specSlug, block);
    const changed = id(seeded.tiedNewer);
    const words = "Tie it to the first statement instead.";

    await page.setViewportSize(DESKTOP);
    await openPreset(page, seeded.key, "decisions");
    await expect
      .poll(() => decisionsPartRows(page, "review"), {
        message: "the review list before the Change",
      })
      .toEqual([changed, id(seeded.tiedOlder)]);
    await expectIssuePageDrawn(page);
    await expect(reviewFlag(page)).toHaveText("2");

    const row = nodeRow(page, changed).first();
    await row.locator('button[data-row-action="change"]').click();
    await row.getByLabel(CONTROL_LABELS.your_change).fill(words);
    await row.getByRole("button", { exact: true, name: CONTROL_LABELS.send_change }).click();

    await expect
      .poll(() => decisionsPartRows(page, "review"), {
        message: "the changed decision still waits for review",
      })
      .toEqual([id(seeded.tiedOlder)]);
    expect(
      await decisionsPartRows(page, "yours"),
      "the changed decision is not among the reader's own"
    ).toEqual([changed]);
    expect(rowOf(await drawnRows(page), changed)).toMatchObject({
      state: "change_requested",
      stateWord: NODE_STATE_WORDS.decision.change_requested,
    });
    await expect(row.locator("button[data-row-action]")).toHaveCount(0);
    const comment = (await listComments(seeded.key)).find((one) => one.body === words);
    expect(comment, "the server holds no comment for the change").toBeDefined();
    await expect(row.locator("[data-decision-change] [data-change-words]")).toHaveText(words);
    await expect(row.locator("[data-decision-change] [data-change-by]")).toHaveText("alice");
    await expect(row.locator("[data-decision-change] [data-change-link]")).toHaveAttribute(
      "href",
      `/issues/${seeded.key}/comments/${comment?.id}`
    );
    await expect(reviewFlag(page), "the flag did not move").toHaveText("1");
    const commentId = comment?.id ?? "";

    await page.setViewportSize(PHONE);
    await openPreset(page, seeded.key, "decisions");
    await expect
      .poll(() => decisionsPartRows(page, "yours"), {
        message: "the changed decision is not among the reader's own at 390 px",
      })
      .toEqual([changed]);
    expect(rowOf(await drawnRows(page), changed), "the changed decision at 390 px").toMatchObject({
      state: "change_requested",
      stateWord: NODE_STATE_WORDS.decision.change_requested,
    });
    await expect(row.locator("button[data-row-action]")).toHaveCount(0);
    await expect(row.locator("[data-decision-change] [data-change-words]")).toHaveText(words);
    await expect(row.locator("[data-decision-change] [data-change-by]")).toHaveText("alice");
    await expect(row.locator("[data-decision-change] [data-change-link]")).toHaveAttribute(
      "href",
      `/issues/${seeded.key}/comments/${commentId}`
    );

    await page.setViewportSize(DESKTOP);
    await gotoIssue(page, `${presetPath(seeded.key, "decisions")}?comment=${commentId}`);
    await expect
      .poll(async () => (await decisionsRows(page))[0], {
        message: "an address naming the change does not draw its row first, in no part",
      })
      .toMatchObject({ id: commentId, part: null });
    await expect
      .poll(() => focusedNodeId(page), {
        message: "an address naming the change focuses no row of the view",
      })
      .toBe(commentId);

    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await expect
      .poll(
        async () => {
          await unfoldEveryBranch(page);
          const decision = rowOf(await drawnRows(page), changed);
          return {
            parent: await parentOfRow(page, commentId),
            state: decision?.state,
            stateWord: decision?.stateWord,
          };
        },
        {
          message:
            "with no filter on, the changed decision does not say a change was asked for, or the change is not drawn under it",
        }
      )
      .toEqual({
        parent: changed,
        state: "change_requested",
        stateWord: NODE_STATE_WORDS.decision.change_requested,
      });
    const outlined = await focusRow(page, changed);
    await expect(outlined.locator("button[data-row-action]")).toHaveCount(0);
    await expect(reviewFlag(page)).toHaveText("1");
  });
});

// SLOW(>=2s): a seeded issue whose view is loaded three times, with a Keep and a Shift+K each
test("the Decisions view draws Keep and Change on each decision that waits, and Keep moves it @phone", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  const size = test.info().project.name === "iphone" ? PHONE : DESKTOP;
  const at = `at ${size.width} px`;
  await phase(browser, seedReviewList, async (page, seeded) => {
    const id = (block: string) => blockNodeId(seeded.specSlug, block);
    const newer = id(seeded.tiedNewer);
    const older = id(seeded.tiedOlder);
    const review = decisionsPart(page, "review");

    await page.setViewportSize(size);
    await openPreset(page, seeded.key, "decisions");
    await expect
      .poll(
        async () => ({
          keeps: await review.locator('button[data-row-action="keep"]').count(),
          reviewFocused: await focusInside(review),
        }),
        { message: "a decision of the review part draws no Keep before it has the focus" }
      )
      .toEqual({ keeps: 2, reviewFocused: false });
    await expectIssuePageDrawn(page);

    const rows = await decisionsRows(page);
    expect(
      rows.filter((row) => row.part === "review"),
      `the review part's Keep and Change ${at}`
    ).toEqual([
      { actions: ["keep", "change"], id: newer, part: "review" },
      { actions: ["keep", "change"], id: older, part: "review" },
    ]);
    expect(
      rows.filter((row) => row.part !== "review" && row.actions.length > 0).map((row) => row.id),
      `a row outside the review part draws Keep or Change ${at}`
    ).toEqual([]);

    const border = await computedBorderWidth(page, "1.5px");
    for (const decision of [newer, older]) {
      const row = nodeRow(page, decision).first();
      expect(
        await controlLook(row.locator('button[data-row-action="keep"]')),
        `${decision}'s Keep ${at}`
      ).toMatchObject({ background: VIOLET, color: PAPER });
      expect(
        await controlLook(row.locator('button[data-row-action="change"]')),
        `${decision}'s Change ${at}`
      ).toEqual({
        background: PAPER,
        borderColors: [VIOLET, VIOLET, VIOLET, VIOLET],
        borderWidths: [border, border, border, border],
        color: VIOLET,
      });
    }

    await nodeRow(page, newer).first().locator('button[data-row-action="keep"]').click();
    await expect
      .poll(() => decisionsPartRows(page, "yours"), {
        message: `Keep did not move the decision to the reader's own ${at}`,
      })
      .toEqual([newer]);
    expect(rowOf(await drawnRows(page), newer), `the kept decision ${at}`).toMatchObject({
      state: "kept",
      stateWord: `${NODE_STATE_WORDS.decision.kept} alice`,
    });
    const kept = ((await getIssueDecisions(seeded.key)).entries ?? []).find(
      (entry) => entry.document?.block_id === seeded.tiedNewer
    )?.kept_by;
    expect(kept, "the server holds no Keep by alice of the newer decision").toBe("alice");
    await expect
      .poll(() => focusedNodeId(page), {
        message: `Keep did not leave the focus on the next decision that waits ${at}`,
      })
      .toBe(older);
    await page.keyboard.press("Shift+C");
    await expect(
      nodeRow(page, older).first().getByLabel(CONTROL_LABELS.your_change),
      `Shift+C did not put the caret in ${CONTROL_LABELS.your_change} ${at}`
    ).toBeFocused();

    const focusOnFirst = async () => {
      const first = (await decisionsRows(page))[0]?.id ?? null;
      const focused = await focusedNodeId(page);
      return { first, focused, onFirst: first !== null && focused === first };
    };
    await openPreset(page, seeded.key, "decisions");
    await expect
      .poll(focusOnFirst, {
        message: "a direct load of the Decisions view leaves the focus off the list",
      })
      .toMatchObject({ onFirst: true });
    const { first } = await focusOnFirst();
    await expect(
      rowBody(nodeRow(page, first ?? "").first()),
      `the focused first row draws no body ${at}`
    ).toHaveCount(1);
    const link = nodeRow(page, newer).first().locator("a[data-entry-link]");
    const address = await link.evaluate((element) => (element as HTMLAnchorElement).href);
    await link.click();
    await expect(page, `a press on a row without the focus is lost ${at}`).toHaveURL(address);
    await openPreset(page, seeded.key, "decisions");
    await expect
      .poll(focusOnFirst, {
        message: `the Decisions view loaded again leaves the focus off the list ${at}`,
      })
      .toMatchObject({ onFirst: true });
    await focusRow(page, older);
    await page.keyboard.press("Shift+K");
    await expect
      .poll(() => review.count(), {
        message: `Shift+K did not keep the last decision that waits ${at}`,
      })
      .toBe(0);

    if (size === DESKTOP) await expectTdReachesTheList(page, seeded.key, at);
  });
});

// SLOW(>=2s): a seeded issue whose view is loaded at 390 px, and two chords each waited on until
test("the Decisions view draws Keep and Change on each decision that waits, and t d at 390 px leaves the focus on a row of its list @phone @phone-only", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedReviewList, async (page, seeded) => {
    const at = `at ${PHONE.width} px`;
    await page.setViewportSize(PHONE);
    await openPreset(page, seeded.key, "decisions");
    await expect
      .poll(() => decisionsBody(page).locator("[data-node-row]").count(), {
        message: `the Decisions view draws no row ${at}`,
      })
      .toBeGreaterThan(0);
    await expectIssuePageDrawn(page);
    await expect
      .poll(
        () =>
          page.evaluate(
            (property) =>
              getComputedStyle(document.documentElement).getPropertyValue(property).trim(),
            IDENTITY_HEIGHT_PROPERTY
          ),
        { message: `the header publishes no ${IDENTITY_HEIGHT_PROPERTY} ${at}` }
      )
      .not.toBe("");
    await expectTdReachesTheList(page, seeded.key, at);
  });
});

async function expectTdReachesTheList(page: Page, key: string, at: string): Promise<void> {
  await pressChord(page, "t", "c");
  await expect(page, `t c did not turn the Decisions view off ${at}`).toHaveURL(
    new RegExp(`${presetPath(key, "conversation")}$`)
  );
  await pressChord(page, "t", "d");
  await expect(page, `t d did not turn the Decisions view on ${at}`).toHaveURL(
    new RegExp(`${presetPath(key, "decisions")}$`)
  );
  await expect
    .poll(
      async () => {
        const focused = await focusedNodeId(page);
        if (focused === null) return { inList: false, onScreen: false };
        const row = nodeRow(page, focused).and(decisionsBody(page).locator("[data-node-row]"));
        return { inList: (await row.count()) === 1, onScreen: await onScreen(row) };
      },
      { message: "t d does not put the focus on a row of the list" }
    )
    .toEqual({ inList: true, onScreen: true });
}

// SLOW(>=2s): the whole issue seeded with three questions, two of them long, then the view
test("under Decisions a row draws the outline's layout, short names and the six-line cut @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const sizes = test.info().project.name === "iphone" ? [PHONE] : [DESKTOP, PHONE];
  await phase(browser, seedDecisionsLayout, async (page, seeded) => {
    const addresses = new RegExp(`dispatch://|${seeded.key} \\S+( block)?$|-md\\b`, "u");
    for (const size of sizes) {
      const where = `Decisions at ${size.width} px`;
      await page.setViewportSize(size);
      await openPreset(page, seeded.key, "decisions");
      await expect
        .poll(() => decisionsBody(page).locator("[data-node-row]").count(), {
          message: `${where} draws no row`,
        })
        .toBeGreaterThan(0);
      await expectIssuePageDrawn(page);
      await decisionsFoot(page).click();
      await expect(decisionsFoot(page), `${where} does not unfold its foot`).toHaveAttribute(
        "aria-expanded",
        "true"
      );
      await expect(
        decisionsBody(page).locator("[data-node-body]"),
        `${where} keeps a row's body open after the foot's press`
      ).toHaveCount(0);
      for (const question of [seeded.answered, seeded.waiting]) {
        await expect(nodeRow(page, question), `${where} draws no row for ${question}`).toHaveCount(
          1
        );
      }
      await expect
        .poll(() => decisionStatementNames(page), { message: `${where} names no statement` })
        .not.toEqual([]);

      expectRowLayouts(await rowLayouts(page, seeded.spec), where, false, size.width);
      await expect
        .poll(async () => (await rowGroups(page)).flatMap((row) => row.links).length, {
          message: `${where} draws no link in a row's words`,
        })
        .toBeGreaterThan(0);
      expectRowGroups(await rowGroups(page), where, size.width, addresses);
      const names = await decisionStatementNames(page);
      expect(
        names.filter((name) => name.length > 32),
        `${where} names a statement by more than 32 characters`
      ).toEqual([]);
      expect(
        names.filter((name) => addresses.test(name)),
        `${where} names a statement by an address`
      ).toEqual([]);

      if (size.width === DESKTOP.width) {
        const cutOf = async (question: string) => {
          await nodeRow(page, question).first().scrollIntoViewIfNeeded();
          await nextFrames(page);
          return (await rowLayouts(page, seeded.spec)).find((row) => row.id === question);
        };
        const more = new RegExp(
          `^${CONTROL_LABELS.read_more} · ([\\d,]+) ${CONTROL_LABELS.read_more_words}$`,
          "u"
        );
        const answered: { layout?: RowLayout } = {};
        await expect
          .poll(
            async () => {
              answered.layout = await cutOf(seeded.answered);
              return answered.layout;
            },
            { message: `${where} does not cut the long answered question` }
          )
          .toMatchObject({ more: expect.stringMatching(more) });
        const hidden = Number(more.exec(answered.layout?.more ?? "")?.[1]?.replace(/,/gu, ""));
        expect(
          hidden,
          `${where} holds back 20 words or fewer of the answered question`
        ).toBeGreaterThan(20);
        expect(
          await cutOf(seeded.waiting),
          `${where} cuts the long question that waits on the reader`
        ).toMatchObject({ more: null, wordsHidden: 0 });
        const width = (await decisionsBody(page).boundingBox())?.width ?? 0;
        expect(
          Math.abs(width - 960),
          `${where}: the list is ${width} px wide, not 960`
        ).toBeLessThanOrEqual(1);
      } else {
        const widths = await page.evaluate(() => ({
          client: document.documentElement.clientWidth,
          scroll: document.documentElement.scrollWidth,
        }));
        expect(widths.scroll, `${where} draws wider than the screen`).toBe(widths.client);
      }
    }
  });
});

const SHORT_GONE_COMMENT = GONE_COMMENT.slice(0, 8);

const NO_BLOCK = "no-such-block";

// SLOW(>=2s): the whole issue seeded with three more writes, then eleven loads and two changes of
test("an address the view draws no row for draws the outline's line for it in the view's place, with the focus on that line @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const size = test.info().project.name === "iphone" ? PHONE : DESKTOP;
  const at = `at ${size.width} px`;
  await phase(browser, seedDecisionsFilter, async (page, seeded) => {
    const comments = (await listComments(seeded.key)).map((comment) => comment.id);
    expect(comments.length, "the seeded issue holds no comment").toBeGreaterThan(0);
    expect(
      comments.filter((id) => id.startsWith(SHORT_GONE_COMMENT)),
      `a comment of the issue begins with ${SHORT_GONE_COMMENT}`
    ).toEqual([]);
    expect(
      { short: isIdPrefix(SHORT_GONE_COMMENT), whole: isIdPrefix(GONE_COMMENT) },
      "the gone comment's id and its first eight digits are not a whole id and a short one"
    ).toEqual({ short: true, whole: false });

    await page.setViewportSize(size);
    const verification = presetPath(seeded.key, "verification");
    await openSettledView(page, seeded);
    await expectIssuePageDrawn(page);
    const thread = seeded.comments.threads[0] ?? "";
    const traffic = watchApiRequests(page);
    await expectQueriesSettled(page, traffic, () =>
      gotoIssue(page, `${verification}?comment=${thread}`)
    );
    await expect(
      verificationBody(page).locator(`[data-verification-other][data-node-id="${thread}"]`),
      `a comment of the issue draws no row of its own in the Verification view ${at}`
    ).toHaveCount(1);
    await expect(
      outlineRows(page),
      `a comment of the issue draws the outline in the Verification view's place ${at}`
    ).toHaveCount(0);
    await expect(
      tabStopRow(page),
      `a comment of the issue leaves the focus off the Verification view's tab stop, on the page's body or elsewhere ${at}`
    ).toBeFocused();
    await gotoIssue(page, `${verification}?comment=${GONE_COMMENT}`);
    await expectFallbackLine(
      page,
      FALLBACK_LINES.comment(seeded.key),
      verificationBody(page),
      `a gone comment under Verification ${at}`
    );
    const [{ slug: planSlug }, { slug: specSlug }] = await Promise.all([
      getArtifact(seeded.planArtifactId),
      getArtifact(seeded.specArtifactId),
    ]);
    const taskBlock = seeded.planTasks[0] ?? "";
    const task = blockNodeId(planSlug, taskBlock);
    const statementBlock = seeded.requirements[0] ?? "";
    const statement = blockNodeId(specSlug, statementBlock);
    await gotoIssue(page, `${verification}#b-${taskBlock}`);
    await expect
      .poll(() => outlineRows(page).count(), {
        message: `a plan task under a statement draws no outline in the Verification view's place ${at}`,
      })
      .toBeGreaterThan(0);
    await expect
      .poll(() => focusedNodeId(page), {
        message: `a plan task under a statement leaves the focus off its row of the outline, on the page's body or elsewhere ${at}`,
      })
      .toBe(task);
    expect(
      await parentOfRow(page, task),
      `the plan task the address names stands under no statement ${at}`
    ).toBe(statement);
    await expect(
      verificationBody(page),
      `a plan task under a statement draws the Verification view beside the outline ${at}`
    ).toHaveCount(0);

    await openPreset(page, seeded.key, "decisions");
    await expect
      .poll(() => decisionsBody(page).locator("[data-node-row]").count(), {
        message: `the Decisions view draws no row ${at}`,
      })
      .toBeGreaterThan(0);
    await expectIssuePageDrawn(page);

    const view = presetPath(seeded.key, "decisions");
    await gotoIssue(page, `${view}?comment=${GONE_COMMENT}`);
    await expectFallbackLine(
      page,
      FALLBACK_LINES.comment(seeded.key),
      decisionsBody(page),
      `a gone comment ${at}`
    );
    await gotoIssue(page, `${view}#b-${NO_BLOCK}`);
    await expectFallbackLine(
      page,
      FALLBACK_LINES.block(seeded.key),
      decisionsBody(page),
      `a block no node carries ${at}`
    );
    await gotoIssue(page, `${view}?comment=${SHORT_GONE_COMMENT}`);
    await expectFallbackLine(
      page,
      FALLBACK_LINES.comment(seeded.key),
      decisionsBody(page),
      `a comment id written short that names none ${at}`
    );

    await openPreset(page, seeded.key, "plan");
    await expect
      .poll(() => planBody(page).locator("[data-node-row]").count(), {
        message: `the Plan view draws no step ${at}`,
      })
      .toBeGreaterThan(0);
    await expectIssuePageDrawn(page);

    const plan = presetPath(seeded.key, "plan");
    await gotoIssue(page, `${plan}?comment=${GONE_COMMENT}`);
    await expectFallbackLine(
      page,
      FALLBACK_LINES.comment(seeded.key),
      planBody(page),
      `a gone comment under Plan ${at}`
    );
    await expectQueriesSettled(page, traffic, async () => {
      await gotoIssue(page, `${plan}#b-${taskBlock}`);
      await expect(planBody(page).locator(`[data-node-row][data-node-id="${task}"]`)).toBeVisible();
    });
    await expect
      .poll(() => focusedNodeId(page), {
        message: `a plan task under Plan leaves the focus off its step, on the page's body or elsewhere ${at}`,
      })
      .toBe(task);
    await expect(
      planBody(page).locator(`[data-node-row][data-node-id="${task}"]`),
      `a plan task under Plan leaves the focus off the view's step for it ${at}`
    ).toBeFocused();
    await expect(
      outlineRows(page),
      `a plan task under Plan draws the outline in the view's place ${at}`
    ).toHaveCount(0);
    await expectQueriesSettled(page, traffic, () => gotoIssue(page, `${plan}#b-${statementBlock}`));
    await expect
      .poll(() => focusedNodeId(page), {
        message: `the first statement's fragment under Plan leaves the focus off its row of the outline ${at}`,
      })
      .toBe(statement);
    await expect(
      planBody(page),
      `the first statement's fragment under Plan draws the view beside the outline ${at}`
    ).toHaveCount(0);
    await expectQueriesSettled(page, traffic, async () => {
      await gotoIssue(page, `${plan}#b-${taskBlock}`);
      await expect(planBody(page).locator(`[data-node-row][data-node-id="${task}"]`)).toBeVisible();
    });
    await expect(
      planBody(page).locator(`[data-node-row][data-node-id="${task}"]`),
      `the task's fragment again under Plan leaves the focus off the view's step for it ${at}`
    ).toBeFocused();
    await expect(
      outlineRows(page),
      `the task's fragment again under Plan draws the outline in the view's place ${at}`
    ).toHaveCount(0);
  });
});

// SLOW(>=2s): seeds an untied decision, holds the asks read, and waits for a live parent removal.
test("a late Decisions foot after a reader act and a live focus loss keeps focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  await createProject({ key: "VLF", name: "View landings" });
  const parent = await createIssue({ project: "VLF", title: "Parent" });
  const issue = await createIssue({
    force: true,
    parent: parent.key,
    project: "VLF",
    spec: ":::requirement{#r1}\nThe page draws the agents' decisions at its foot.\n:::\n",
    title: "Only the folded foot",
  });
  await editArtifact(
    issue.primary_artifact_id ?? "",
    {
      ops: [
        {
          after: "end",
          markdown:
            "## Decisions\n\n:::decision{#d-untied}\n### Tie nothing\n\nA choice no statement rests on.\n:::\n",
          op: "insert",
        },
      ],
    },
    asPlanner
  );
  const reader = await asUser(browser, "alice");
  try {
    await withIssuePage(reader, "alice");
    const page = await reader.newPage();
    await page.setViewportSize(DESKTOP);
    const release = Promise.withResolvers<void>();
    let held = 0;
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${issue.key}/asks`,
      async (route) => {
        if (route.request().method() === "GET") {
          held += 1;
          await release.promise;
        }
        await route.continue();
      }
    );
    const traffic = await watchLoad(page);
    await gotoIssue(page, presetPath(issue.key, "decisions"));
    await expect.poll(() => held).toBeGreaterThan(0);
    const foot = decisionsFoot(page);
    await expect(foot).toBeVisible();
    await expect(foot).not.toBeFocused();
    await expect(decisionsBody(page).locator("[data-node-row]")).toHaveCount(0);
    await openDetails(page);
    await liveUpdateTakesTheParentLink(page, issue.key, parent.key);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    release.resolve();
    await expectNothingLater(page, traffic, () => expect(foot).toBeVisible());
    await expectStillOnBody(page, offsets, before, "the foot's asks read answered");
  } finally {
    await reader.close();
  }
});

async function lateDecisionRow(browser: Browser, addressed: boolean): Promise<void> {
  await createProject({ key: "VLD", name: "View landings" });
  const parent = await createIssue({ project: "VLD", title: "Parent" });
  const issue = await createIssue({ parent: parent.key, project: "VLD", title: "A late decision" });
  await patchIssue(issue.key, { assignee: "alice" });
  const asked = await createAsk(
    issue.key,
    { question: "Which transport do the services speak?", urgency: "med" },
    asPlanner
  );
  await answerAsk(asked.id, {
    expected_edited_at: null,
    selected: [],
    text: "Plain HTTP for every service.",
  });
  const reader = await asUser(browser, "alice");
  try {
    await withIssuePage(reader, "alice");
    const page = await reader.newPage();
    await page.setViewportSize(DESKTOP);
    const released = Promise.withResolvers<void>();
    let requests = 0;
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${issue.key}/asks`,
      async (route) => {
        requests += 1;
        await released.promise;
        await route.continue();
      }
    );
    const traffic = await watchLoad(page);
    await gotoIssue(
      page,
      `${presetPath(issue.key, "decisions")}${addressed ? `?ask=${asked.id}` : ""}`
    );
    await expect.poll(() => requests).toBeGreaterThan(0);
    await expect(decisionsBody(page)).toBeAttached();
    const row = nodeRow(page, asked.id);
    await expect(row).toHaveCount(0);
    await expect(decisionsBody(page).locator("[data-node-row]")).toHaveCount(0);
    const mutations = await page.evaluateHandle(() => {
      const box = document.querySelector("[data-decisions-body]")?.parentElement;
      if (box === undefined || box === null) throw new Error("The view has no stage");
      const counted = { held: 0 };
      new MutationObserver(() => {
        const active = document.activeElement;
        if (active !== null && active !== document.body && !active.contains(box)) counted.held += 1;
      }).observe(box, { childList: true, subtree: true });
      return counted;
    });
    await openDetails(page);
    await liveUpdateTakesTheParentLink(page, issue.key, parent.key);
    await expect(row).toHaveCount(0);
    await nextFrames(page);
    expect(
      await mutations.evaluate((counted) => counted.held),
      "a held focus already ended the old take"
    ).toBe(0);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    released.resolve();
    await expectNothingLater(page, traffic, () => expect(row).toHaveCount(1));
    await expectStillOnBody(
      page,
      offsets,
      before,
      addressed ? "the addressed decision was drawn" : "the view's first row was drawn"
    );
  } finally {
    await reader.close();
  }
}

// SLOW(>=2s): seeds and answers a question, holds its read, and waits for a live parent removal.
test("a late decision address after a reader act and a live focus loss keeps focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  await lateDecisionRow(browser, true);
});

// SLOW(>=2s): seeds and answers a question, holds its read, and waits for a live parent removal.
test("a view's late first row after a reader act and a live focus loss keeps focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  await lateDecisionRow(browser, false);
});

const rowTopShownOn = (page: Page) =>
  page.evaluate(() => {
        const row = document.activeElement?.closest("[data-node-row]");
        if (!row) return "no row";
        const top = row.getBoundingClientRect().top;
        const hit = document.elementFromPoint(
          row.getBoundingClientRect().left + 40,
          Math.max(0, top) + 6
        );
        return top >= 0 && top < window.innerHeight && row.contains(hit);
      });

test("PROBE t c with the reads answered, held, refused and never answered", async ({ browser }) => {
  test.setTimeout(400_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await page.setViewportSize(DESKTOP);
    const seen: Record<string, unknown> = {};
    const want: Record<string, unknown> = {};
    await answerAsk(seeded.openQuestion.askId, {
      expected_edited_at: null,
      selected: [],
      text: "1280 px.",
    });
    const later = await createAsk(
      seeded.key,
      { question: "Which of the two ships first?", urgency: "med" },
      asPlanner
    );
    const question = later.id;
    const conversation = new RegExp(`${presetPath(seeded.key, "conversation")}$`);
    const readsOutline = (url: URL) =>
      new RegExp(`/issues/${seeded.key}/(asks|comments|coverage|decisions|results)$`).test(
        url.pathname
      ) || readsBlocks(url);
    const place = () =>
      page.evaluate(() => {
        const active = document.activeElement;
        if (active?.matches("[data-failed-read] button")) return "Retry";
        const row = active?.closest("[data-node-row]");
        if (row) return row.getAttribute("data-node-id") ?? "";
        if (active === null || active === document.body) return "body";
        return `${active.tagName} ${(active.textContent ?? "").trim().slice(0, 30)}`;
      });
    const landed = async (on: string): Promise<string> => {
      await expect
        .poll(place, { timeout: 5_000 })
        .toBe(on)
        .catch(() => undefined);
      await nextFrames(page);
      await nextFrames(page);
      return place();
    };
    const rowTopShown = () => rowTopShownOn(page);
    const firstRow = async () => (await drawnRows(page))[0]?.id ?? "no row";
    const rowCount = async () => (await drawnRows(page)).length;
    const note = (what: string, saw: unknown, wanted: unknown) => {
      seen[what] = saw;
      want[what] = wanted;
    };
    const lands = async (what: string, on: string) =>
      note(what, [await landed(on), await rowTopShownOn(page)], [on, on === "Retry" ? "no row" : true]);
    const dashboard = async () => {
      await gotoIssue(page, presetPath(seeded.key, "dashboard"));
      await expect(page.locator("[data-dashboard]")).toBeVisible();
    };
    const chord = async () => {
      await pressChord(page, "t", "c");
      await expect(page).toHaveURL(conversation);
      await expect(outlineRows(page).first()).toBeVisible();
    };

    await gotoIssue(page, presetPath(seeded.key, "spec"));
    await expect(presetToggle(page, "spec")).toHaveAttribute("aria-pressed", "true");
    await nextFrames(page);
    await presetToggle(page, "spec").focus();
    await chord();
    await lands("question, from the Spec control", question);
    note("the question is the first row", (await firstRow()) === question, false);
    note("question on screen", await onScreen(nodeRow(page, question).first()), true);

    await dashboard();
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await focusThePage(page);
    await chord();
    await lands("question, from a scrolled Dashboard", question);
    note("that question on screen", await onScreen(nodeRow(page, question).first()), true);

    await answerAsk(later.id, { expected_edited_at: null, selected: [], text: "The left one." });

    await dashboard();
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await focusThePage(page);
    await chord();
    await lands("first row, from a scrolled Dashboard", await firstRow());
    note("top of that row on screen", await rowTopShown(), true);

    await dashboard();
    const inside = page.locator("[data-dashboard] a[href], [data-dashboard] button").first();
    await inside.focus();
    await chord();
    await lands("first row, from a control of Dashboard", await firstRow());

    let held = Promise.withResolvers<void>();
    const hold = async (route: Route) => {
      await held.promise;
      await route.continue().catch(() => undefined);
    };
    await page.route(readsOutline, hold);
    try {
      await dashboard();
      await presetToggle(page, "dashboard").focus();
      await chord();
      await nextFrames(page);
      await nextFrames(page);
      note("reads held: the focus meanwhile", await place(), seeded.children.keys[0]);
      note("reads held: the first row meanwhile", await firstRow(), seeded.children.keys[0]);
      const before = await rowCount();
      held.resolve();
      await expect.poll(rowCount, { timeout: 10_000 }).toBeGreaterThan(before);
      await lands("reads held, then answered", await firstRow());

      held = Promise.withResolvers<void>();
      await dashboard();
      await presetToggle(page, "dashboard").focus();
      await chord();
      await nextFrames(page);
      await presetToggle(page, "spec").focus();
      const early = await rowCount();
      held.resolve();
      await expect.poll(rowCount, { timeout: 10_000 }).toBeGreaterThan(early);
      await nextFrames(page);
      await nextFrames(page);
      note(
        "reads held, and the reader moved on",
        await presetToggle(page, "spec").evaluate((element) => element === document.activeElement),
        true
      );

      const keyed = async (
        what: string,
        open: () => Promise<void>,
        press: () => Promise<void>,
        key: string,
        row: number
      ) => {
        held = Promise.withResolvers<void>();
        await open();
        await press();
        await nextFrames(page);
        await nextFrames(page);
        const rows = await drawnRows(page);
        const wanted = rows[row]?.id ?? "no such row";
        await page.keyboard.press(key);
        await nextFrames(page);
        const now = await place();
        held.resolve();
        await expect.poll(rowCount, { timeout: 10_000 }).toBeGreaterThan(rows.length);
        await nextFrames(page);
        await nextFrames(page);
        note(what, [now, await place(), await rowTopShown()], [wanted, wanted, true]);
      };
      const onToggle = async () => {
        await presetToggle(page, "dashboard").focus();
        await chord();
      };
      const onInside = async () => {
        await page.locator("[data-dashboard] a[href], [data-dashboard] button").first().focus();
        await chord();
      };
      await keyed("held, j, from the view's button", dashboard, onToggle, "j", 1);
      await keyed("held, j, from inside the view", dashboard, onInside, "j", 1);
      await keyed("held, k, from the view's button", dashboard, onToggle, "k", 0);
      await keyed("held, Shift, from inside the view", dashboard, onInside, "Shift", 0);
      await page.setViewportSize({ height: 844, width: 390 });
      const plan = async () => {
        await gotoIssue(page, presetPath(seeded.key, "plan"));
        await expect(page.locator("[data-plan-body]")).toBeVisible();
      };
      const planOff = async () => {
        await pressChord(page, "t", "p");
        await expect(page).toHaveURL(conversation);
        await expect(outlineRows(page).first()).toBeVisible();
      };
      await keyed("held, 390 wide, t p on Plan, Shift", plan, planOff, "Shift", 0);
      await keyed("held, 390 wide, t p on Plan, j", plan, planOff, "j", 1);
      await page.setViewportSize(DESKTOP);

      held = Promise.withResolvers<void>();
      await dashboard();
      await presetToggle(page, "dashboard").focus();
      await chord();
      await nextFrames(page);
      await chord();
      await lands("reads never answer, t c again", await firstRow());

      held.resolve();
      held = Promise.withResolvers<void>();
      await dashboard();
      await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
      await presetToggle(page, "dashboard").evaluate((element) =>
        (element as HTMLElement).focus({ preventScroll: true })
      );
      await chord();
      await nextFrames(page);
      const few = await rowCount();
      held.resolve();
      await expect.poll(rowCount, { timeout: 10_000 }).toBeGreaterThan(few);
      await lands("held, from a scrolled Dashboard", await firstRow());
      note("the top of that first row on screen", await rowTopShown(), true);
    } finally {
      held.resolve();
      await page.unroute(readsOutline, hold);
    }

    const refuse = (route: Route) => route.fulfill({ status: 500 });
    await page.route(readsOutline, refuse);
    await dashboard();
    await presetToggle(page, "dashboard").focus();
    await chord();
    await lands("reads refused", "Retry");
    await page.unroute(readsOutline, refuse);

    await dashboard();
    await presetToggle(page, "dashboard").focus();
    await pressChord(page, "t", "x");
    await nextFrames(page);
    note(
      "t x, which is no chord",
      [
        new URL(page.url()).pathname,
        await presetToggle(page, "dashboard").evaluate(
          (element) => element === document.activeElement
        ),
      ],
      [presetPath(seeded.key, "dashboard"), true]
    );

    console.log(`SEEN ${JSON.stringify(seen)}`);
    expect(seen).toEqual(want);
  });
});

test("PROBE t c from Pin on an issue with no rows and on one whose rows are comments", async ({
  browser,
}) => {
  test.setTimeout(400_000);
  const seed = async () => {
    await createProject({ key: "VLP", name: "The chord" });
    const empty = await createIssue({ project: "VLP", title: "Nothing yet" });
    const talked = await createIssue({ project: "VLP", title: "Comments alone" });
    const first = await createComment(talked.key, { body: "The first words." });
    await createComment(talked.key, { body: "The second words." });
    return { empty: empty.key, first: first.id, talked: talked.key };
  };
  await phase(browser, seed, async (page, seeded) => {
    const seen: Record<string, unknown> = {};
    const want: Record<string, unknown> = {};
    const note = (what: string, saw: unknown, wanted: unknown) => {
      seen[what] = saw;
      want[what] = wanted;
    };
    const lands = async (what: string, on: string) => {
      const at = await landed(on);
      note(what, [at, await rowTopShownOn(page)], [on, true]);
    };
    const pin = page.getByRole("button", { exact: true, name: CONTROL_LABELS.pin_issue }).first();
    const place = () =>
      page.evaluate((name) => {
        const active = document.activeElement;
        const row = active?.closest("[data-node-row]");
        if (row) return row.getAttribute("data-node-id") ?? "";
        if (active === null || active === document.body) return "body";
        if (active.getAttribute("aria-label") === name) return "Pin";
        const words = (active.textContent ?? "").trim().slice(0, 30);
        return words === name ? "Pin" : `${active.tagName} ${words}`;
      }, CONTROL_LABELS.pin_issue);
    const settled = async () => {
      for (let left = 6; left > 0; left -= 1) await nextFrames(page);
      return place();
    };
    const landed = async (on: string) => {
      await expect
        .poll(place, { timeout: 5_000 })
        .toBe(on)
        .catch(() => undefined);
      return settled();
    };
    const dashboard = async (key: string) => {
      await gotoIssue(page, presetPath(key, "dashboard"));
      await expect(page.locator("[data-dashboard]")).toBeVisible();
    };
    const chord = async (key: string) => {
      await pressChord(page, "t", "c");
      await expect(page).toHaveURL(new RegExp(`${presetPath(key, "conversation")}$`));
      await expect(page.locator('[data-issue-body] [role="tree"]')).toBeAttached();
    };
    const nothing = page.getByText(EMPTY_STATE_LINES.conversation);

    await dashboard(seeded.empty);
    await pin.focus();
    note("Pin has the focus at the press", await place(), "Pin");
    await chord(seeded.empty);
    await expect(nothing).toBeVisible();
    note("no rows", await settled(), "Pin");
    await chord(seeded.empty);
    note("no rows, t c again", await settled(), "Pin");

    const readsComments = (url: URL) => url.pathname.endsWith(`/issues/${seeded.talked}/comments`);
    const rows = async (key: string, before: () => Promise<void>, press = () => chord(key)) => {
      const held = Promise.withResolvers<void>();
      const hold = async (route: Route) => {
        await held.promise;
        await route.continue().catch(() => undefined);
      };
      await page.route(readsComments, hold);
      try {
        await dashboard(key);
        await pin.focus();
        await press();
        await settled();
        await before();
        held.resolve();
        await expect(nodeRow(page, seeded.first).first()).toBeVisible();
      } finally {
        held.resolve();
        await page.unroute(readsComments, hold);
      }
    };
    await rows(seeded.talked, async () => undefined);
    await lands("comments held, then answered", seeded.first);
    await rows(seeded.talked, () => page.keyboard.press("Shift"));
    note("comments held, and Shift", await settled(), "Pin");
    await rows(seeded.talked, async () => {
      await presetToggle(page, "spec").focus();
      await pin.focus();
    });
    note("comments held, away and back", await settled(), "Pin");
    await rows(seeded.talked, () => chord(seeded.talked));
    note("comments held, t c again with no row drawn", await settled(), "Pin");
    await rows(
      seeded.talked,
      async () => undefined,
      async () => {
        await focusThePage(page);
        await chord(seeded.talked);
      }
    );
    await lands("comments held, from the body", seeded.first);

    await dashboard(seeded.talked);
    await pin.focus();
    for (const key of ["t", "c", "t", "c"]) await page.keyboard.press(key);
    await expect(nodeRow(page, seeded.first).first()).toBeVisible();
    await lands("t c t c at once", seeded.first);

    await dashboard(seeded.empty);
    await pin.focus();
    await chord(seeded.empty);
    await expect(nothing).toBeVisible();
    await settled();
    const late = await createComment(seeded.empty, { body: "Words that came late." });
    await expect(nodeRow(page, late.id).first()).toBeVisible({ timeout: 20_000 });
    await lands("no rows, then a comment comes", late.id);

    console.log(`SEEN ${JSON.stringify(seen)}`);
    expect(seen).toEqual(want);
  });
});

test("PROBE the wheel while the reads are out", async ({ browser }) => {
  test.setTimeout(400_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const readsOutline = (url: URL) =>
      new RegExp(`/issues/${seeded.key}/(asks|comments|coverage|decisions|results)$`).test(
        url.pathname
      ) || readsBlocks(url);
    const conversation = new RegExp(`${presetPath(seeded.key, "conversation")}$`);
    const scrolled = () => page.evaluate(() => Math.round(window.scrollY));
    const place = () =>
      page.evaluate(() => {
        const active = document.activeElement;
        const row = active?.closest("[data-node-row]");
        if (row) return row.getAttribute("data-node-id") ?? "";
        return active === null || active === document.body ? "body" : active.tagName;
      });
    const rowCount = async () => (await drawnRows(page)).length;
    for (const size of [DESKTOP, { height: 844, width: 390 }]) {
      await page.setViewportSize(size);
      for (const [keys, view] of [
        ["c", "dashboard"],
        ["s", "spec"],
      ] as const) {
        for (const wait of [0, 0, 1_000, 1_000]) {
          const held = Promise.withResolvers<void>();
          const hold = async (route: Route) => {
            await held.promise;
            await route.continue().catch(() => undefined);
          };
          await page.route(readsOutline, hold);
          try {
            await gotoIssue(page, presetPath(seeded.key, view));
            await page.waitForTimeout(1_200);
            await page.mouse.move(size.width / 2, size.height / 2);
            await page.keyboard.press("t");
            await page.keyboard.press(keys);
            await expect(page).toHaveURL(conversation);
            if (wait > 0) {
              await expect(outlineRows(page).first()).toBeVisible();
              await page.waitForTimeout(wait);
            }
            const start = await scrolled();
            await page.mouse.wheel(0, 260);
            await page.waitForTimeout(100);
            const wheeled = await scrolled();
            await expect(outlineRows(page).first()).toBeVisible();
            await page.waitForTimeout(900);
            const before = await scrolled();
            const focusBefore = await place();
            const few = await rowCount();
            await page.evaluate(() => {
              const own = window.scrollBy.bind(window) as (x: number, y: number) => void;
              const by: number[] = [];
              Object.assign(window, { by });
              window.scrollBy = ((x: number, y: number) => {
                by.push(Math.round(y));
                own(x, y);
              }) as typeof window.scrollBy;
            });
            held.resolve();
            await expect.poll(rowCount, { timeout: 10_000 }).toBeGreaterThan(few);
            await page.waitForTimeout(1_200);
            const after = await scrolled();
            const by = await page.evaluate(() => JSON.stringify((window as never as { by: number[] }).by));
            const line = `${size.width} t ${keys}, wheel after ${wait} ms: ${start} -> ${wheeled}, settled ${before}, answered ${after}, scripts scrolled by ${by}; focus ${focusBefore} -> ${await place()}`;
            console.log(`WHEEL ${line}`);
            expect(await place()).toBe(focusBefore);
          } finally {
            held.resolve();
            await page.unroute(readsOutline, hold);
          }
        }
      }
    }
  });
});
