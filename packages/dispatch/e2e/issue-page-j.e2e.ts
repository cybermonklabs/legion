/** @stack real the Spec view reads the server's stored decisions, ties and results */
import type { Locator, Page, Route } from "@playwright/test";

import { ownWords as ownDecisionWords } from "../web/src/features/issue/decision-words";
import { firstLineOf } from "../web/src/features/issue-page/first-line";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  CONTROL_LABELS,
  DECLARED_WORDS,
  EMPTY_STATE_LINES,
  FILTER_SIGNAL_WORDS,
  GAP_LINES,
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
  PRESET_NAMES,
  PRESET_ORDER,
  SPEC_WORDS,
  STATE_LINES,
  sentenceCase,
  VERIFICATION_WORDS,
  wordsIn,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { pageFocusedRow } from "../web/src/theme/classes";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  editArtifact,
  getArtifact,
  getAsk,
  getIssue,
  getIssueCoverage,
  getIssueDecisions,
  listComments,
  listIssueAsks,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { setDefaultFont } from "./default-font";
import { pressFaults } from "./design-audits";
import { readsBlocks } from "./document-reads";
import { expectTimeout } from "./expect-timeout";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import {
  seedNoChildren,
  seedNoSummary,
  seedUnbrokenWords,
  seedWholeIssue,
  UNBROKEN_PATH,
} from "./issue-layout-seed";
import { asPlanner } from "./issue-layout-seed-support";
import {
  CITATION_BLOCK_ID,
  OPEN_QUESTION_BLOCK_ID,
  requirementBlockId,
  requirementText,
  SUMMARY_SENTENCES,
  specBlockRef,
} from "./issue-layout-seed-text";
import {
  contentsPane,
  gotoIssue,
  issuePage,
  openDetails,
  openMenu,
  outlineControl,
  outlineSheet,
  phase,
  presetChooser,
  presetCount,
  presetMenuItem,
  presetRow,
  presetToggle,
  viewportAt,
} from "./issue-page";
import {
  DESKTOP,
  drawnRows,
  expectIssuePageDrawn,
  expectOpeningLanded,
  expectViewDrawn,
  focusRow,
  focusThePage,
  longWords,
  nodeRow,
  nodeRows,
  PHONE,
  rowGroups,
  rowMore,
  rowOf,
  rowWords,
  tree,
} from "./issue-page-g";
import { liveUpdateTakesTheParentLink } from "./issue-page-h";
import {
  caretInNode,
  caretInRowBlock,
  expectFallbackLine,
  FALLBACK_LINES,
  focusedNodeId,
  GONE_COMMENT,
  gapKinds,
  idsOf,
  onScreen,
  openPreset,
  rowGaps,
  rowReference,
} from "./issue-page-i";
import {
  becauseLines,
  briefRow,
  checksDrawn,
  contentsLineFaults,
  decidedByCells,
  drawnContentsEntries,
  expectOnScreen,
  focusBranchControl,
  openSpecStatement,
  ownWords,
  rowAuthor,
  seedChildWithSpec,
  seedStatement,
  seedTallSpec,
  specRuns,
  statementBlock,
  threeThings,
  wheelPastTop,
} from "./issue-page-j";
import { withIssuePage } from "./issue-page-option";
import { IPHONE_13 } from "./issue-page-p";
import { TYPEFACE, typefaceAddress, typefaceStatuses } from "./issue-page-typeface";
import { verificationCheck } from "./issue-page-v";
import { pressChord } from "./keyboard";
import { settledScrollTop } from "./mermaid-helpers";
import { expectIssueReference } from "./reference-surfaces";
import { expectNoUnnamedScrollStop, expectRunsPast, walkTabStops } from "./scroll-box-stops";
import { settledValue } from "./settled";
import { holdReads } from "./single-reads";
import { expect, test } from "./test";
import {
  type ApiRequests,
  expectNothingLater,
  expectQueriesSettled,
  watchApiRequests,
  watchLoad,
} from "./traffic";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

// SLOW(>=2s): two seeded issues and twelve loads of the page, each read for its head and the
// If this test fails because it is brittle, delete it.
test("the three sentences stand with their labels in the Contents pane, the Spec filter and the Outline sheet @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const labels = [
    CONTROL_LABELS.in_short_what,
    CONTROL_LABELS.in_short_why,
    CONTROL_LABELS.in_short_done,
  ];
  const spoken = async (head: Locator): Promise<string[]> =>
    (await head.locator("li [data-author-text]").allInnerTexts()).map((sentence) =>
      sentence.replace(/\s+/g, " ").trim()
    );
  const labelled = async (head: Locator): Promise<string[]> =>
    (await head.locator("li [data-page-chrome]").allInnerTexts()).map((label) => label.trim());
  const expectTheThree = async (head: Locator, where: string): Promise<void> => {
    await expect(head, `the three sentences are not drawn ${where}`).toHaveCount(1);
    await expect
      .poll(() => spoken(head), {
        message: `the spec's own three sentences are not drawn ${where}`,
      })
      .toEqual([...SUMMARY_SENTENCES]);
    expect(await labelled(head), `the three sentences carry no labels ${where}`).toEqual(labels);
    expect(await head.getByRole("link").count(), `the head holds a link ${where}`).toBe(0);
  };
  const seededStates = [
    ["failed", 1],
    ["no-result", 1],
    ["older", 1],
    ["passed", 2],
    ["unmarked", 1],
  ] as const;

  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const expectTheRows = async (head: Locator, where: string, plan: string): Promise<void> => {
      const checks = seeded.checks.all.length;
      await expect(
        head.locator("[data-brief-row]"),
        `the two rows are not drawn ${where}`
      ).toHaveCount(2);
      await expect(
        briefRow(head, "plan"),
        `the first row is not named "${CONTROL_LABELS.in_short_how}" ${where}`
      ).toHaveAccessibleName(CONTROL_LABELS.in_short_how);
      await expect(
        briefRow(head, "verification"),
        `the second row is not named "${CONTROL_LABELS.in_short_shown}" ${where}`
      ).toHaveAccessibleName(CONTROL_LABELS.in_short_shown);
      await expect(
        briefRow(head, "plan").locator("[data-brief-counts]"),
        `"${CONTROL_LABELS.in_short_how}" does not draw the Plan control's count and noun ${where}`
      ).toHaveText(`${plan} ${FILTER_SIGNAL_WORDS.steps}`);
      await expect(
        briefRow(head, "verification").locator("[data-brief-counts]"),
        `"${CONTROL_LABELS.in_short_shown}" does not draw the number of the seed's checks ${where}`
      ).toContainText(`${checks} ${VERIFICATION_WORDS.check_many}`);
      const drawn = await checksDrawn(briefRow(head, "verification"));
      expect(drawn.total, `the number of checks and its noun ${where}`).toBe(
        `${checks} ${VERIFICATION_WORDS.check_many}`
      );
      expect(
        drawn.states,
        `the second row does not draw each state that holds a check, with its count, word and shape ${where}`
      ).toEqual(
        seededStates.map(([state, count]) => ({
          count: String(count),
          shape: GLYPH_TOKENS.states.check[state],
          state,
          word: NODE_STATE_WORDS.check[state],
        }))
      );
      expect(
        drawn.states.reduce((sum, state) => sum + Number(state.count), 0),
        `the counts of the states do not add up to the seed's checks ${where}`
      ).toBe(checks);
    };

    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    const pane = contentsPane(page).getByTestId("issue-three-things");
    await expectTheThree(pane, "in the Contents pane at 1440 px");
    await expect(presetCount(page, "plan"), "the Plan control draws no count").toHaveText(/^\d+$/);
    const plan = (await presetCount(page, "plan").innerText()).trim();
    await expect(
      presetCount(page, "verification"),
      "the Verification control does not count the seed's checks"
    ).toHaveText(String(seeded.checks.all.length));
    await expectTheRows(pane, "in the Contents pane at 1440 px", plan);
    await expectIssuePageDrawn(page);
    await expect(contentsPane(page), "no Contents pane is drawn with no view on").toHaveCount(1);
    expect(await threeThings(page).count(), "the three sentences are drawn twice").toBe(1);
    const paneBox = await contentsPane(page).boundingBox();
    const outline = await tree(page).boundingBox();
    expect(paneBox, "the Contents pane has no box").not.toBeNull();
    expect(outline, "the outline has no box").not.toBeNull();
    expect(
      (paneBox?.x ?? 0) + (paneBox?.width ?? 0),
      "the Contents pane is not at the left of the outline"
    ).toBeLessThanOrEqual((outline?.x ?? 0) + 1);

    expect(
      await rowAuthor(threeThings(page)).count(),
      "the head names an author, which the model does not hold"
    ).toBe(0);
    expect(
      await rowGaps(threeThings(page)).count(),
      "the head draws a gap that every issue has, which tells the reader nothing about this one"
    ).toBe(0);

    await briefRow(contentsPane(page), "plan").click();
    await expect(
      presetToggle(page, "plan"),
      `a press on "${CONTROL_LABELS.in_short_how}" did not turn the Plan filter on`
    ).toHaveAttribute("aria-pressed", "true");
    expect(new URL(page.url()).pathname, "the Plan filter's address").toBe(
      presetPath(seeded.key, "plan")
    );
    await page.goBack();
    await expect(contentsPane(page), "going back did not draw the Contents pane").toHaveCount(1);
    await briefRow(contentsPane(page), "verification").click();
    await expect(
      presetToggle(page, "verification"),
      `a press on "${CONTROL_LABELS.in_short_shown}" did not turn the Verification filter on`
    ).toHaveAttribute("aria-pressed", "true");
    expect(new URL(page.url()).pathname, "the Verification filter's address").toBe(
      presetPath(seeded.key, "verification")
    );

    for (const size of [DESKTOP, PHONE]) {
      await page.setViewportSize({ height: size.height, width: size.width });
      for (const preset of PRESET_ORDER) {
        if (preset === "conversation" || preset === "dashboard") continue;
        const where = `with the ${PRESET_NAMES[preset]} view at ${size.width} px`;
        const traffic = await watchLoad(page);
        await expectNothingLater(page, traffic, async () => {
          await gotoIssue(page, presetPath(seeded.key, preset));
          await expectViewDrawn(page, preset);
          if (preset === "spec") await expectIssuePageDrawn(page);
        });
        expect(await contentsPane(page).count(), `a Contents pane is drawn ${where}`).toBe(0);
        if (preset !== "spec") {
          expect(await threeThings(page).count(), `the three sentences are drawn ${where}`).toBe(0);
          expect(
            await page.locator("[data-brief-row]").count(),
            `the two rows are drawn ${where}`
          ).toBe(0);
          continue;
        }
        await expectTheThree(threeThings(page), where);
        await expectTheRows(threeThings(page), where, plan);
        const head = await threeThings(page).boundingBox();
        const lastRow = await briefRow(page, "verification").boundingBox();
        const firstRow = await nodeRows(page).first().boundingBox();
        expect(
          head?.y ?? Number.POSITIVE_INFINITY,
          `the three sentences are not the Spec view's first group ${where}`
        ).toBeLessThan(firstRow?.y ?? 0);
        expect(
          (lastRow?.y ?? Number.POSITIVE_INFINITY) + (lastRow?.height ?? 0),
          `the two rows do not stand above the first statement ${where}`
        ).toBeLessThanOrEqual((firstRow?.y ?? 0) + 1);
      }
    }

    await page.setViewportSize({ height: PHONE.height, width: PHONE.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect
      .poll(() => nodeRows(page).count(), { message: "no row is drawn at 390 px" })
      .toBeGreaterThan(0);
    expect(await contentsPane(page).count(), "a Contents pane is drawn at 390 px").toBe(0);
    expect(
      await threeThings(page).count(),
      "the three sentences are drawn above the outline at 390 px"
    ).toBe(0);
    await outlineControl(page).click();
    const sheet = outlineSheet(page).getByTestId("issue-three-things");
    await expectTheThree(sheet, "in the Outline sheet at 390 px");
    await expectTheRows(sheet, "in the Outline sheet at 390 px", plan);
    expect(
      await drawnContentsEntries(outlineSheet(page)).count(),
      "the Outline sheet holds no Contents list"
    ).toBeGreaterThan(0);
  });

  await phase(browser, seedNoSummary, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(
      briefRow(threeThings(page), "verification").locator("[data-brief-counts]"),
      "an issue with no check does not draw the page's line for it under the second row"
    ).toHaveText(EMPTY_STATE_LINES.verification);
    await expect(
      briefRow(threeThings(page), "plan").locator("[data-brief-counts]"),
      "a plan with no task does not draw the page's line for it under the first row"
    ).toHaveText(EMPTY_STATE_LINES.plan);
    await expect(
      threeThings(page).locator("[data-brief-row]"),
      "the head does not draw the two rows"
    ).toHaveCount(2);
    expect(
      await threeThings(page).locator("li").count(),
      "a spec with no summary draws sentences all the same"
    ).toBe(0);
    await expect(
      threeThings(page).locator("ul, p"),
      "a spec with no summary draws something other than the two rows"
    ).toHaveCount(0);
  });
});

// SLOW(>=2s): the whole seeded issue, its comments and asks read back, and the page's load.
// If this test fails because it is brittle, delete it.
test("a Contents entry draws a node's first line, cut at a word", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const asks = await listIssueAsks(seeded.key);
    const words = new Map<string, string>([
      ...(await listComments(seeded.key)).map((one) => [one.id, one.body] as const),
      ...asks.map((one) => [one.id, one.question] as const),
    ]);
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const openQuestion = blockNodeId(specSlug, OPEN_QUESTION_BLOCK_ID);
    const indexed = asks.find((one) => one.id === seeded.openQuestion.askId)?.question;
    expect(indexed, "the seed's open question is none of the issue's asks").toBeDefined();
    words.set(openQuestion, indexed ?? "");
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    const entries = drawnContentsEntries(contentsPane(page));
    await expect
      .poll(() => entries.count(), { message: "the Contents pane draws no entry at 1440 px" })
      .toBeGreaterThan(0);
    await expectIssuePageDrawn(page);
    await expect(
      contentsPane(page).locator(`[data-contents-entry="${openQuestion}"]`),
      "the open question is no entry of the list"
    ).toHaveCount(1);
    await expect(
      contentsPane(page).locator(`[data-contents-entry="${seeded.comments.threads[0]}"]`),
      "the reader's own thread is no entry of the list"
    ).toHaveCount(1);
    const drawn = await entries.evaluateAll((rows) =>
      rows.map((row) => ({
        id: row.getAttribute("data-contents-entry") ?? "",
        line: (row.querySelector("[data-contents-line]")?.textContent ?? "").trim(),
      }))
    );
    expect(
      drawn.filter((entry) => /[.!?]…$/.test(entry.line)).map((entry) => entry.line),
      "an entry ends a sentence and then an ellipsis"
    ).toEqual([]);
    expect(
      drawn.map((entry) => entry.id),
      "the issue itself is an entry of the list, which repeats the header"
    ).not.toContain(seeded.key);
    for (const entry of drawn) {
      const whole = words.get(entry.id);
      if (whole === undefined) continue;
      const first = firstLineOf(whole).line;
      const cut = entry.line.endsWith("…") ? entry.line.slice(0, -1) : entry.line;
      expect(first.startsWith(cut), `the entry ${entry.id} draws other than its first line`).toBe(
        true
      );
      expect(
        cut.length === first.length || first.charAt(cut.length) === " ",
        `the entry ${entry.id} is cut inside a word: "${entry.line}"`
      ).toBe(true);
    }
  });
});

function contentsOverruns(entries: Locator): Promise<string[]> {
  return entries.evaluateAll((rows) => {
    if (rows.length === 0) return ["nothing read: the list draws no entry"];
    return rows.flatMap((row) => {
      const line = row.querySelector("[data-contents-line]");
      if (line === null) return ["nothing read: an entry draws no line"];
      const range = document.createRange();
      range.selectNodeContents(line);
      const words = range.getBoundingClientRect();
      const edge =
        row.getBoundingClientRect().right - Number.parseFloat(getComputedStyle(row).paddingRight);
      const after: DOMRect[] = [];
      for (let next = line.nextElementSibling; next !== null; next = next.nextElementSibling) {
        after.push(next.getBoundingClientRect());
      }
      const beside = after.filter((part) => part.top < words.bottom && part.bottom > words.top);
      const over = Math.max(
        words.right - Math.min(edge, ...beside.map((part) => part.left)),
        ...after.map((part) => part.right - edge)
      );
      return over > 1 ? [`${line.textContent}: ${over.toFixed(1)} px too far`] : [];
    });
  });
}

function arrowPressFaults(entries: Locator): Promise<string[]> {
  return entries.locator("> button").evaluateAll((arrows) => {
    if (arrows.length === 0) return ["nothing read: no entry can be folded"];
    return arrows.flatMap((arrow) => {
      arrow.scrollIntoView({ block: "center" });
      const box = arrow.getBoundingClientRect();
      const short = box.width < 44 ? [`the arrow is ${box.width} px wide`] : [];
      const ends = { left: box.left + 1, right: box.right - 1 };
      return [
        ...short,
        ...Object.entries(ends).flatMap(([side, x]) =>
          arrow.contains(document.elementFromPoint(x, box.top + box.height / 2))
            ? []
            : [`the ${side} end of the arrow takes no press`]
        ),
      ];
    });
  });
}

// SLOW(>=2s): the whole seeded issue, six loads of its page with a mouse and three by touch.
test("each Contents entry ends inside its row and before its signs, in a browser font of 16, 20 and 32 px, with a mouse and by touch", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seed = async () => {
    const seeded = await seedWholeIssue();
    const words =
      "Is it so that we go on as it is, or do we do it in a new way if it is ok to do so?";
    const ask = await createAsk(seeded.key, { question: words });
    await createComment(seeded.key, { ask_id: ask.id, body: words });
    return seeded;
  };
  await phase(browser, seed, async (page, seeded) => {
    const read = async (page: Page, font: number, width: number, by: string) => {
      const at = `at ${width} px in a font of ${font} px ${by}`;
      const phone = width === 390;
      await page.setViewportSize({ height: 900, width });
      await setDefaultFont(page, font);
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
      if (phone) await outlineControl(page).click();
      const entries = drawnContentsEntries(phone ? outlineSheet(page) : contentsPane(page));
      await expect(entries.first(), `no entry is drawn ${at}`).toBeVisible();
      await expect(entries.locator("> button"), `no entry can be folded ${at}`).not.toHaveCount(0);
      if (by === "by touch")
        expect(await arrowPressFaults(entries), `the arrows ${at}`).toEqual([]);
      await expect
        .poll(() => contentsOverruns(entries), { message: `the entries ${at}` })
        .toEqual([]);
    };
    for (const { font, width } of [
      { font: 16, width: 1440 },
      { font: 20, width: 1440 },
      { font: 32, width: 2400 },
      { font: 16, width: 390 },
      { font: 20, width: 390 },
      { font: 32, width: 390 },
    ]) {
      await read(page, font, width, "with a mouse");
    }
    const touch = await asUser(browser, "alice", { hasTouch: true });
    try {
      await withIssuePage(touch, "alice");
      const page = await touch.newPage();
      for (const font of [16, 20, 32]) await read(page, font, 390, "by touch");
    } finally {
      await touch.close();
    }
  });
});

// SLOW(>=2s): two seeded issues with their specs, a question on the child, and a load of the page
// If this test fails because it is brittle, delete it.
test("a Contents entry writes an issue its words cite by its key alone, where its outline row draws the mark and the key", async ({
  browser,
}) => {
  const said = "sets the release day: do the notes ship on that day too?";
  const seed = async () => {
    const seeded = await seedChildWithSpec();
    const cited = await getIssue(seeded.parent.key);
    const question = await createAsk(seeded.child.key, {
      question: `dispatch://${cited.key} ${said}`,
    });
    return { child: seeded.child.key, cited, question: question.id };
  };
  await phase(browser, seed, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.child}/conversation`);
    await expectIssuePageDrawn(page);
    const reference = `dispatch://${seeded.cited.key}`;
    const opening = `${seeded.cited.key} ${said.split(" ").slice(0, 2).join(" ")}`;
    const entry = contentsPane(page).locator(
      `[data-contents-entry="${seeded.question}"] [data-contents-line]`
    );
    await expect(entry, "the Contents list does not list the question").toBeVisible();
    await expect
      .poll(async () => ((await entry.textContent()) ?? "").trim().slice(0, opening.length), {
        message: "the Contents entry does not open with the cited issue's key alone",
      })
      .toBe(opening);
    await expect(entry, "the Contents entry writes the cited issue's title").not.toContainText(
      seeded.cited.title
    );
    await expect(entry, "the Contents entry draws the reference's address").not.toContainText(
      "dispatch://"
    );
    const row = nodeRow(page, seeded.question).first();
    await expectIssueReference(rowReference(row, reference), seeded.cited);
    await expect(rowWords(row), "the outline row draws the reference's address").not.toContainText(
      "dispatch://"
    );
  });
});

const FACE_MOVING_QUESTION =
  "Roll 1.1.11, 1.11.1, 11.1.1, 1.1.1, 11.11, 1.111, 111.1, 11.1.11 and 1.11.11 to the hosts first?";

// SLOW(>=2s): two readers load the page, the second with the typeface's file held until its list
// If this test fails because it is brittle, delete it.
test("a Contents entry is cut again in the typeface once its file arrives @phone", async ({
  browser,
}) => {
  const phone = test.info().project.name === "iphone";
  const size = phone ? IPHONE_13 : DESKTOP;
  await phase(browser, seedNoChildren, async (page, seeded) => {
    const question = await createAsk(seeded.key, { question: FACE_MOVING_QUESTION });
    await page.setViewportSize(size);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    if (phone) await outlineControl(page).click();
    await expect
      .poll(() => drawnContentsEntries(phone ? outlineSheet(page) : contentsPane(page)).count(), {
        message: `the Contents list draws no entry at ${size.width} px`,
      })
      .toBeGreaterThan(0);
    if (phone) {
      await page.keyboard.press("Escape");
      await expect(outlineSheet(page), "Escape left the Outline sheet open").toHaveCount(0);
    }
    await expectIssuePageDrawn(page);
    const address = await typefaceAddress(page);

    const reader = await asUser(browser, "alice");
    const arrives = Promise.withResolvers<void>();
    try {
      await withIssuePage(reader, "alice");
      let held = 0;
      await reader.route(address, async (route) => {
        held += 1;
        await arrives.promise;
        await route.continue();
      });
      const late = await reader.newPage();
      await late.setViewportSize(size);
      await late.goto(`/issues/${seeded.key}/conversation`, { waitUntil: "commit" });
      await expectIssuePageDrawn(late);
      if (phone) await outlineControl(late).click();
      const entry = (phone ? outlineSheet(late) : contentsPane(late)).locator(
        `[data-contents-entry="${question.id}"]`
      );
      await expect(entry, "the Contents list does not list the question").toBeVisible();
      await expect
        .poll(() => typefaceStatuses(late), { message: `the ${TYPEFACE} file is not held` })
        .toEqual(["loading"]);
      expect(held, "no request for the typeface reached the hold").toBeGreaterThan(0);
      await expect
        .poll(() => contentsLineFaults(entry, FACE_MOVING_QUESTION), {
          message: "the entry's line is not cut to its box in the fallback",
        })
        .toEqual([]);
      const inFallback = await entry.locator("[data-contents-line]").textContent();

      arrives.resolve();
      await expect
        .poll(() => typefaceStatuses(late), {
          message: `the ${TYPEFACE} face did not load once its file was let through`,
        })
        .toEqual(["loaded"]);
      await expect
        .poll(() => contentsLineFaults(entry, FACE_MOVING_QUESTION), {
          message: `the entry's line is not cut again in ${TYPEFACE} once its file arrived`,
        })
        .toEqual([]);
      expect(
        await entry.locator("[data-contents-line]").textContent(),
        "the typeface moved no word of the cut, so this row read nothing"
      ).not.toBe(inFallback);
    } finally {
      arrives.resolve();
      await reader.close();
    }
  });
});

// SLOW(>=2s): the whole seeded issue, two loads of the page, and eight moves of the focus and the
// If this test fails because it is brittle, delete it.
test("a Contents entry goes to its node, and Focus branch draws that branch alone @phone", async ({
  browser,
}) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const question = blockNodeId(specSlug, seeded.openQuestion.blockId);
    const message = await createMessage(seeded.key, { body: "I have read the spec." });
    const statements = (await getIssueCoverage(seeded.key)).requirements ?? [];

    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    const traffic = watchApiRequests(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    const entry = contentsPane(page).locator(`[data-contents-entry="${question}"]`);
    await expect
      .poll(() => entry.count(), {
        message: "the Contents list draws no entry for the open question",
      })
      .toBe(1);
    await expectIssuePageDrawn(page);
    await expectQueriesSettled(page, traffic, () =>
      expect.poll(() => nodeRows(page).count()).toBeGreaterThan(0)
    );
    await expect(
      nodeRow(page, message.id),
      "the reader's message is not in the outline"
    ).toHaveCount(1);
    await expect(
      presetCount(page, "spec"),
      "Spec does not show the number of statements"
    ).toHaveText(String(statements.length));
    await expect(presetCount(page, "conversation"), "Conversation drew a count").toHaveCount(0);
    await expect(
      contentsPane(page).locator(`[data-contents-entry="${message.id}"]`),
      "the reader's message with no node under it is an entry of the Contents list"
    ).toHaveCount(0);
    const firstRow = (await drawnRows(page)).find((row) => row.visible)?.id;
    expect(firstRow, "the outline draws no first row").toBeDefined();
    await nodeRows(page).first().focus();
    await entry.focus();
    await page.keyboard.press("Enter");
    await expect
      .poll(() => focusedNodeId(page), { message: "Enter on an entry went to no node" })
      .toBe(question);
    await expect(entry, "the entry the reader is in is not marked").toHaveAttribute(
      "aria-selected",
      "true"
    );
    await nodeRows(page).first().focus();
    await entry.click();
    await expect
      .poll(() => focusedNodeId(page), { message: "a press on an entry went to no node" })
      .toBe(question);
    const focusBranch = focusBranchControl(contentsPane(page));
    const branch = async () => {
      const rows = (await drawnRows(page)).filter((row) => row.visible);
      const level = Number(rows[0]?.level ?? "");
      return {
        first: rows[0]?.id,
        outside: idsOf(rows.slice(1).filter((row) => !(Number(row.level ?? "") > level))),
      };
    };
    await focusBranch.click();
    await expect(focusBranch).toHaveAttribute("aria-checked", "true");
    await expect
      .poll(branch, { message: "Focus branch did not draw the entry's branch alone" })
      .toEqual({ first: question, outside: [] });
    await focusBranch.click();
    await expect(focusBranch).toHaveAttribute("aria-checked", "false");
    await expect
      .poll(async () => (await drawnRows(page)).find((row) => row.visible)?.id, {
        message: "Focus branch turned off did not draw the whole outline again",
      })
      .toBe(firstRow);

    await page.setViewportSize({ height: PHONE.height, width: PHONE.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await outlineControl(page).click();
    const chosen = outlineSheet(page).locator(`[data-contents-entry="${question}"]`);
    await expect(chosen, "the Outline sheet does not list the open question").toHaveCount(1);
    await chosen.click();
    await expect(outlineSheet(page), "a choice in the Outline sheet left it open").toHaveCount(0);
    await expect
      .poll(() => focusedNodeId(page), {
        message: "a choice in the Outline sheet went to no node",
      })
      .toBe(question);

    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await outlineControl(page).click();
    await expect(
      chosen,
      "the Outline sheet opened again does not list the open question"
    ).toHaveCount(1);
    await chosen.focus();
    await expect(chosen).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(
      outlineSheet(page),
      "a choice in the Outline sheet by Enter left it open"
    ).toHaveCount(0);
    await expect
      .poll(() => focusedNodeId(page), {
        message: "a choice in the Outline sheet by Enter went to no node",
      })
      .toBe(question);

    await outlineControl(page).click();
    await expect(
      chosen,
      "the Outline sheet opened after a choice does not list the chosen entry"
    ).toHaveCount(1);
    await expect(
      chosen,
      "the reopened Outline sheet did not keep the chosen entry marked"
    ).toHaveAttribute("aria-selected", "true");
    const crumbs = issuePage(page).locator("[data-crumb]");
    const parentDepth = await settledValue("the outline the choice left", () => crumbs.count());
    const sheetBranch = focusBranchControl(outlineSheet(page));
    await expect(sheetBranch).toHaveAttribute("aria-checked", "false");
    await sheetBranch.click();
    await expect(sheetBranch).toHaveAttribute("aria-checked", "true");
    await expect
      .poll(branch, {
        message:
          "Focus branch in the Outline sheet opened after a choice did not draw the chosen entry's branch alone",
      })
      .toEqual({ first: question, outside: [] });
    await expect(crumbs, "Focus branch did not zoom from the parent into the entry").toHaveCount(
      parentDepth + 1
    );
    await sheetBranch.click();
    await expect(sheetBranch).toHaveAttribute("aria-checked", "false");
    await expect(crumbs, "Focus branch turned off did not return to the parent").toHaveCount(
      parentDepth
    );
  });
});

// SLOW(>=2s): the whole seeded issue, a load of the page at 390 px, a choice in the Outline
// If this test fails because it is brittle, delete it.
test("the Outline sheet opened again marks the entry the focus was last in rather than its last choice, and Focus branch draws that branch @phone @phone-only", async ({
  browser,
}) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const question = blockNodeId(specSlug, seeded.openQuestion.blockId);
    const thread = seeded.comments.threads[0] ?? "";
    const reply = seeded.comments.replies[0] ?? "";
    await page.setViewportSize({ height: PHONE.height, width: PHONE.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);

    await outlineControl(page).click();
    const entry = (id: string) => outlineSheet(page).locator(`[data-contents-entry="${id}"]`);
    await expect(entry(question), "the Outline sheet does not list the open question").toHaveCount(
      1
    );
    await entry(question).click();
    await expect(outlineSheet(page), "a choice in the Outline sheet left it open").toHaveCount(0);
    await expect
      .poll(() => focusedNodeId(page), {
        message: "a choice in the Outline sheet went to no node",
      })
      .toBe(question);

    await focusRow(page, thread);
    await page.keyboard.press("ArrowRight");
    await expect(nodeRow(page, reply), "the zoom into the thread drew no reply").toHaveCount(1);
    await focusRow(page, reply);

    await outlineControl(page).click();
    await expect(entry(thread), "the Outline sheet does not list the reader's thread").toHaveCount(
      1
    );
    await expect(entry(reply), "the reply the focus was last on is an entry").toHaveCount(0);
    await expect(
      entry(thread),
      "the reopened Outline sheet did not mark the entry the focus was last in"
    ).toHaveAttribute("aria-selected", "true");
    await expect(
      entry(question),
      "the reopened Outline sheet marked its last choice, which the focus had left"
    ).toHaveAttribute("aria-selected", "false");
    const sheetBranch = focusBranchControl(outlineSheet(page));
    await expect(sheetBranch).toHaveAttribute("aria-checked", "false");
    await sheetBranch.click();
    await expect(sheetBranch).toHaveAttribute("aria-checked", "true");
    await expect
      .poll(async () => (await drawnRows(page)).find((row) => row.visible)?.id, {
        message: "Focus branch in the reopened Outline sheet did not draw the thread's branch",
      })
      .toBe(thread);
  });
});

// SLOW(>=2s): the whole seeded issue, a load of the page at 390 px, and two choices in the
// If this test fails because it is brittle, delete it.
test("a choice in the Outline sheet leaves the focused row below the sticky view row @phone @phone-only", async ({
  browser,
}) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const question = blockNodeId(specSlug, seeded.openQuestion.blockId);
    await page.setViewportSize({ height: PHONE.height, width: PHONE.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    const root = await page.evaluate(() => {
      const style = getComputedStyle(document.documentElement);
      return {
        padding: style.scrollPaddingTop,
        viewRow: style.getPropertyValue("--issue-view-row-height").trim(),
      };
    });
    expect(root.viewRow, "the view row publishes no --issue-view-row-height").not.toBe("");
    expect(root.padding, "the page keeps no scroll-padding-top for its sticky rows").not.toBe(
      "auto"
    );
    const belowViewRow = async (): Promise<number> => {
      await nextFrames(page);
      return await page.evaluate((id) => {
        const issue = document.querySelector("[data-issue-page]");
        const row = issue?.querySelector(`[data-node-row][data-node-id="${CSS.escape(id)}"]`);
        const bar = issue?.querySelector("[data-filter-row]");
        if (row == null || bar == null) return Number.NaN;
        return row.getBoundingClientRect().top - bar.getBoundingClientRect().bottom;
      }, question);
    };

    await outlineControl(page).click();
    const chosen = outlineSheet(page).locator(`[data-contents-entry="${question}"]`);
    await expect(chosen, "the Outline sheet does not list the open question").toHaveCount(1);
    await chosen.click();
    await expect(outlineSheet(page), "a choice in the Outline sheet left it open").toHaveCount(0);
    await expect
      .poll(() => focusedNodeId(page), {
        message: "a choice in the Outline sheet went to no node",
      })
      .toBe(question);
    await expect
      .poll(belowViewRow, {
        message:
          "a choice in the Outline sheet by pointer puts the focused row under the sticky view row",
      })
      .toBeGreaterThanOrEqual(-1);

    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await outlineControl(page).click();
    await expect(
      chosen,
      "the Outline sheet opened again does not list the open question"
    ).toHaveCount(1);
    await chosen.focus();
    await expect(chosen).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(
      outlineSheet(page),
      "a choice in the Outline sheet by Enter left it open"
    ).toHaveCount(0);
    await expect
      .poll(() => focusedNodeId(page), {
        message: "a choice in the Outline sheet by Enter went to no node",
      })
      .toBe(question);
    await expect
      .poll(belowViewRow, {
        message:
          "a choice in the Outline sheet by Enter puts the focused row under the sticky view row",
      })
      .toBeGreaterThanOrEqual(-1);
  });
});

const LONG_QUESTION_FIRST =
  "Which of the old page's addresses - its tabs, its anchors and each query string a reader saved in a bookmark - must the new page still answer?";
const LONG_QUESTION_REST = "A link that stops answering loses its reader.";
const LONG_ANSWER = "Each of them, the anchors as well.";
const REWRITTEN_SEVENTH = "Requirement 7 of the redesign stands on a row of its own, as it did.";
const PERSON_QUESTION = "Which statements must the new page keep from the old one?";
const PERSON_ANSWER = "Keep the three on addresses.";

// SLOW(>=2s): the whole seeded issue, its decisions and answer read back, the pointer and the
// If this test fails because it is brittle, delete it.
test("a spec node shows the decisions that shaped it at every version", async ({ browser }) => {
  test.setTimeout(210_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const statement = (index: number) => blockNodeId(specSlug, requirementBlockId(index));
    const decisionNode = (index: number) => blockNodeId(specSlug, seeded.decisions[index] ?? "");
    const threeToFive = [3, 4, 5].map((index) =>
      specBlockRef(seeded.key, requirementBlockId(index))
    );
    await editArtifact(
      seeded.specArtifactId,
      {
        ops: [
          {
            after: "end",
            markdown: `:::ask{#q-person urgency="high" shaped="${threeToFive.join(" ")}"}\n${PERSON_QUESTION}\n:::`,
            op: "insert",
          },
          {
            attributes: {
              from_ask: `dispatch://${seeded.key}/ask/${seeded.answeredAskId}`,
              replaced: true,
              shaped: threeToFive,
            },
            block: seeded.decisions[1] ?? "",
            op: "retype",
            type: "decision",
          },
        ],
      },
      asPlanner
    );
    let personId = "";
    await expect
      .poll(
        async () => {
          const found = (await listIssueAsks(seeded.key)).find(
            (ask) => ask.block_id === "q-person"
          );
          if (found !== undefined) personId = found.id;
          return found !== undefined;
        },
        { message: "the ask block q-person was not indexed" }
      )
      .toBe(true);
    await answerAsk(personId, { expected_edited_at: null, selected: [], text: PERSON_ANSWER });
    const personTies = async () => {
      const entries = (await getIssueDecisions(seeded.key)).entries ?? [];
      const made = entries.find((one) => one.node.kind === "ask" && one.node.id === personId);
      return (made?.shaped ?? []).map((link) => link.to.block_id).sort();
    };
    await expect
      .poll(personTies, { message: "the decisions read holds no tie of the person's decision" })
      .toEqual([3, 4, 5].map(requirementBlockId).sort());
    const informing = [seeded.decisions[4] ?? "", seeded.decisions[5] ?? ""];
    await editArtifact(
      seeded.specArtifactId,
      {
        ops: [
          {
            find: "One panel holds the properties and the conversation.",
            op: "replace",
            with: "One panel holds the properties and the conversation, side by side.",
          },
          {
            find: "A document is a node under the block that cites it.",
            op: "replace",
            with: "A document is a node, drawn under the block that cites it.",
          },
        ],
      },
      asPlanner
    );
    await expect
      .poll(
        async () => {
          const entries = (await getIssueDecisions(seeded.key)).entries ?? [];
          const person = entries.findIndex((one) => one.node.id === personId);
          return informing.every(
            (id) => entries.findIndex((one) => one.document?.block_id === id) > person
          );
        },
        { message: "the decisions read does not name the person's decision first" }
      )
      .toBe(true);
    const stored = (await getIssueDecisions(seeded.key)).entries ?? [];
    expect(
      stored.some((one) => one.kind === "person" && one.node.id === personId),
      "the server does not read the answered ask as a person's decision"
    ).toBe(true);
    const answered = await getAsk(personId);
    const answer = answered.ask.answer?.text ?? "";
    expect(answer, "the row's ask holds no answer to quote").not.toBe("");
    const quote = firstLineOf(answer).line;
    const agent = stored.find(
      (one) => one.kind === "agent" && one.text.includes("Chosen so the page makes no request")
    );
    const opening =
      ownDecisionWords(agent?.text ?? "")
        .trimStart()
        .split(/\n\s*\n/u)[0] ?? "";
    const agentQuote = firstLineOf(/^#{1,6} +(.*)/u.exec(opening)?.[1] ?? opening).line;
    expect(agentQuote, "the seed holds no agent's decision to quote").not.toBe("");

    const traffic = watchApiRequests(page);
    await openPreset(page, seeded.key, "spec");
    const body = issuePage(page).locator("[data-spec-body]");
    await expect
      .poll(() => body.locator("[data-spec-statement]").count(), {
        message: "the Spec view draws no statement",
      })
      .toBeGreaterThan(0);
    await expectIssuePageDrawn(page);
    const yours = issuePage(page).locator('[data-spec-cell][data-said="you"]');
    await expect(yours, "the person's decision is not drawn once").toHaveCount(1);
    await focusThePage(page);

    const cells = await decidedByCells(page);
    const mine = cells.filter((cell) => cell.said === "you");
    expect(mine, "the person's decision is not drawn once").toHaveLength(1);
    expect(
      mine[0]?.ids,
      "the person's decision does not stand beside the three statements it shaped"
    ).toEqual([statement(3), statement(4), statement(5)]);
    expect(mine[0]?.text).toContain(SPEC_WORDS.said_you);
    expect(mine[0]?.text).toContain(`“${quote}”`);
    expect(mine[0]?.text).toContain(answered.ask.question);
    expect(mine[0]?.text).toContain("alice");
    await expect(
      yours.locator("[data-spec-whole]"),
      "the cell carries no link to the whole answer"
    ).toHaveAttribute("href", `/issues/${seeded.key}/asks/${personId}`);

    const agents = cells.filter(
      (cell) => cell.said === "agent" && cell.text.includes("Chosen so the page makes no request")
    );
    expect(
      agents.flatMap((cell) => cell.ids).sort(),
      "the agent's decision does not stand beside the two statements it shaped"
    ).toEqual([statement(1), statement(2)].sort());
    expect(agents[0]?.text).toContain(SPEC_WORDS.said_agent);

    const question = answered.ask.question;
    expect(question, "the seeded question is not one sentence").toMatch(/^[^.!?]+[.!?]$/u);
    await expect(async () => {
      const lines = await becauseLines(page);
      for (const index of [3, 4, 5]) {
        expect(
          lines[statement(index)],
          `statement ${index} carries no line for its decision`
        ).toContain(`${SPEC_WORDS.because} ${question} “${quote}”`);
        expect(
          lines[statement(index)]?.startsWith(`${SPEC_WORDS.because} ${question} `),
          `statement ${index}'s line does not start with the question its decision answers: "${lines[statement(index)]}"`
        ).toBe(true);
        expect(lines[statement(index)]).toContain("alice");
      }
      for (const index of [4, 5]) {
        expect(
          lines[statement(index)],
          `statement ${index} does not name the second decision that shaped it`
        ).toContain(SPEC_WORDS.informed_by);
      }
      for (const index of [1, 2]) {
        expect(
          lines[statement(index)],
          `statement ${index} carries no line for the agent's decision`
        ).toContain(`${SPEC_WORDS.because} “${agentQuote}”`);
      }
      expect(lines[statement(6)] ?? "", "the replaced decision draws a line").toBe("");
      expect(lines[statement(7)] ?? "", "a statement no decision shaped carries a line").toBe("");
    }).toPass({ timeout: expectTimeout });
    const unshaped = cells.find((cell) => cell.ids.includes(statement(6)));
    expect(
      unshaped?.said,
      "a statement only a replaced decision shaped names a decision"
    ).toBeNull();
    expect([
      EMPTY_STATE_LINES.spec_no_decision_one,
      EMPTY_STATE_LINES.spec_no_decision_many,
    ]).toContain(unshaped?.text);

    const rows = await drawnRows(page);
    for (const requirement of seeded.requirements) {
      expect(
        rowOf(rows, blockNodeId(specSlug, requirement)),
        `the Spec view does not draw ${requirement}`
      ).toBeDefined();
    }
    expect(rowOf(rows, decisionNode(0)), "the Spec view draws a decision as a row").toBeUndefined();
    expect(rowOf(rows, seeded.key), "the Spec view draws the issue as a row").toBeUndefined();

    const every = await body.evaluate((element) => element.textContent ?? "");
    expect(/dispatch:\/\/|:::/.test(every), "the Spec view draws a raw reference").toBe(false);

    await expectQueriesSettled(page, traffic, () => expect(body).toBeVisible());
    const before = await body.innerText();
    for (const cell of await issuePage(page).locator("[data-spec-cell]").all()) await cell.hover();
    expect(await body.innerText(), "the body changed under the pointer").toBe(before);

    const shaped = nodeRow(page, statement(3)).first();
    await shaped.focus();
    await expect(
      shaped.locator("[data-spec-because] a[data-spec-because-link]"),
      "the focused statement does not link the decision that shaped it"
    ).toHaveAttribute("href", `/issues/${seeded.key}/asks/${personId}`);
    await page.keyboard.press("w");
    await expect
      .poll(
        () =>
          page.evaluate(() => ({
            cell: document.activeElement?.hasAttribute("data-spec-cell") ?? false,
            said: document.activeElement?.getAttribute("data-said") ?? null,
          })),
        { message: "w did not move the focus to the decision behind the statement" }
      )
      .toEqual({ cell: true, said: "you" });
    await expect
      .poll(
        () =>
          yours.evaluate(
            (cell) =>
              (
                cell.querySelector("[data-spec-whole-answer]") ??
                cell.querySelector("[data-spec-quote] [data-author-text]")
              )?.textContent ?? null
          ),
        { message: "the focused decision does not draw the person's whole answer" }
      )
      .toBe(answer);

    const informed = nodeRow(page, statement(4)).first();
    await informed.focus();
    await expect(informed).toBeFocused();
    await page.keyboard.press("w");
    await expect(yours, "w on statement 4 does not reach the decision beside it").toBeFocused();
    await expect(
      body.locator("[data-row-report]"),
      "w on statement 4 does not reach the decision beside it"
    ).toHaveCount(0);

    await editArtifact(
      seeded.specArtifactId,
      {
        ops: [
          {
            after: "end",
            markdown: `:::ask{#q-long-7 urgency="high" shaped="${specBlockRef(seeded.key, requirementBlockId(7))}"}\n${LONG_QUESTION_FIRST} ${LONG_QUESTION_REST}\n:::`,
            op: "insert",
          },
        ],
      },
      asPlanner
    );
    let askedId = "";
    await expect
      .poll(
        async () => {
          const found = (await listIssueAsks(seeded.key)).find(
            (ask) => ask.block_id === "q-long-7"
          );
          if (found !== undefined) askedId = found.id;
          return found !== undefined;
        },
        { message: "the ask block q-long-7 was not indexed" }
      )
      .toBe(true);
    await answerAsk(askedId, { expected_edited_at: null, selected: [], text: LONG_ANSWER });
    const seventhTie = async () => {
      const entries = (await getIssueDecisions(seeded.key)).entries ?? [];
      const made = entries.find((one) => one.node.kind === "ask" && one.node.id === askedId);
      return made?.shaped?.find((link) => link.to.block_id === requirementBlockId(7));
    };
    await expect
      .poll(async () => (await seventhTie()) !== undefined, {
        message: "the decisions read holds no tie of the row's own decision to statement 7",
      })
      .toBe(true);
    await openPreset(page, seeded.key, "spec");
    const seventh = nodeRow(page, statement(7)).first();
    const seventhCell = issuePage(page).locator(
      `[data-spec-cell][data-spec-statements~="${statement(7)}"]`
    );
    await expect(
      seventhCell,
      "the row's own decision is not drawn as the reader's beside statement 7"
    ).toHaveAttribute("data-said", "you");
    await expect(
      seventhCell.locator("[data-spec-question]"),
      "the cell beside statement 7 does not draw its question's first sentence whole"
    ).toHaveText(LONG_QUESTION_FIRST);
    await expect(
      seventh.locator("[data-spec-because] [data-spec-question]"),
      "statement 7's line does not draw its question's first sentence whole"
    ).toHaveText(LONG_QUESTION_FIRST);
    const seventhLine = (await becauseLines(page))[statement(7)] ?? "";
    expect(
      seventhLine.startsWith(`${SPEC_WORDS.because} ${LONG_QUESTION_FIRST} “${LONG_ANSWER}”`),
      `statement 7's line does not start with its question's first sentence, then the answer: "${seventhLine}"`
    ).toBe(true);
    const questionsDrawn = [
      seventhLine,
      ...(await seventhCell.locator("[data-spec-question]").allTextContents()),
    ];
    expect(
      questionsDrawn.filter((text) => text.includes("…")),
      "the question's first sentence is cut with an ellipsis beside statement 7"
    ).toEqual([]);
    const changedSince = () =>
      issuePage(page)
        .locator("[data-spec-statement] [data-spec-because] [data-spec-changed-since]")
        .evaluateAll((marks) =>
          marks.map(
            (mark) => mark.closest("[data-spec-statement]")?.getAttribute("data-node-id") ?? ""
          )
        );
    expect(
      await changedSince(),
      "a statement says Changed since though none changed after its tie"
    ).toEqual([]);

    await editArtifact(seeded.specArtifactId, {
      ops: [{ find: requirementText(7), op: "replace", with: REWRITTEN_SEVENTH }],
    });
    await expect
      .poll(async () => (await seventhTie())?.changed_since_tie === true, {
        message: "the decisions read does not hold statement 7 as changed after its tie",
      })
      .toBe(true);
    await openPreset(page, seeded.key, "spec");
    await expect(
      rowWords(seventh),
      "statement 7 is not drawn in the words the row rewrote it in"
    ).toContainText(REWRITTEN_SEVENTH);
    await expect
      .poll(changedSince, {
        message: "the statement rewritten after its tie, and it alone, does not say Changed since",
      })
      .toEqual([statement(7)]);
    await expect(
      seventh.locator("[data-spec-changed-since]"),
      "statement 7's line does not say Changed since in the page's words"
    ).toHaveText(SPEC_WORDS.changed_since);
  });
});

// SLOW(>=2s): a seeded issue and three loads of the Spec view, one at each width.
// If this test fails because it is brittle, delete it.
test("a group of statements stands under its heading, at the same left edge, beside the cells and under them", async ({
  browser,
}) => {
  await phase(browser, seedNoChildren, async (page, seeded) => {
    const question = `:::ask{#${OPEN_QUESTION_BLOCK_ID} urgency="med"}\nWhere do two of the statements come from?\n:::`;
    await editArtifact(
      seeded.specArtifactId,
      { ops: [{ after: "end", markdown: question, op: "insert" }] },
      asPlanner
    );
    const { slug } = await getArtifact(seeded.specArtifactId);
    const from = blockNodeId(slug, OPEN_QUESTION_BLOCK_ID);
    const grouped = seeded.requirements.slice(0, 2);
    const blocksRead = (url: URL) => readsBlocks(url, seeded.specArtifactId);
    await page.route(blocksRead, async (route) => {
      const answer = await route.fetch();
      const document: { blocks: { attributes?: object[]; id: string }[] } = await answer.json();
      for (const block of document.blocks) {
        if (!grouped.includes(block.id)) continue;
        const value = specBlockRef(seeded.key, OPEN_QUESTION_BLOCK_ID);
        block.attributes = [{ kind: "block[]", name: "from", value }];
      }
      await route.fulfill({ json: document, response: answer });
    });
    for (const width of [1280, 901, 900]) {
      await page.setViewportSize(viewportAt(width));
      await openPreset(page, seeded.key, "spec");
      const group = issuePage(page).locator(`[data-spec-group][data-parent-id="${from}"]`);
      await expect(
        group.locator("[data-spec-statement]"),
        `the question's two statements do not stand in a group of their own at ${width} px`
      ).toHaveCount(grouped.length);
      const edges = await group.evaluate((section) => {
        const left = (part: Element | null | undefined) =>
          Math.round(part?.getBoundingClientRect().left ?? Number.NaN);
        const words = (part: Element | null | undefined) => {
          if (part === null || part === undefined) return Number.NaN;
          const range = document.createRange();
          range.selectNodeContents(part);
          return Math.round(range.getClientRects()[0]?.left ?? Number.NaN);
        };
        const heading = section.querySelector("[data-spec-group-heading]");
        const statements = [...section.querySelectorAll("[data-spec-statement]")];
        return {
          boxes: {
            heading: left(heading),
            legend: left(document.querySelector("[data-spec-legend]")),
            statements: statements.map(left),
          },
          words: {
            heading: words(heading?.lastElementChild),
            statements: statements.map((one) => words(one.querySelector("[data-node-words]"))),
          },
        };
      });
      expect
        .soft(edges.boxes, `the heading, the statements and the legend stand apart at ${width} px`)
        .toEqual({
          heading: edges.boxes.heading,
          legend: edges.boxes.heading,
          statements: grouped.map(() => edges.boxes.heading),
        });
      if (width === 900) continue;
      expect
        .soft(
          edges.words.statements,
          `the words of the statements stand off the heading's at ${width} px`
        )
        .toEqual(grouped.map(() => edges.words.heading));
    }
  });
});

const PRESSED_WORD = "Pressword";
const LOOSE_CHECK_ID = "c-serves-nothing";

// SLOW(>=2s): two seeded issues, the whole one and a parent with its child, eight loads of the
// If this test fails because it is brittle, delete it.
test("the Spec view draws statements alone, each parent once, and no check once", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const statement = (index: number) => blockNodeId(specSlug, requirementBlockId(index));
    const decision = blockNodeId(specSlug, seeded.decisions[0] ?? "");
    const coverage = (await getIssueCoverage(seeded.key)).requirements ?? [];
    const statements = coverage.map((one) => blockNodeId(specSlug, one.block_id));
    const unchecked = coverage
      .filter((one) => one.checks === 0)
      .map((one) => blockNodeId(specSlug, one.block_id))
      .sort();
    expect(unchecked, "the seed holds no statement that no check serves").not.toEqual([]);
    const body = issuePage(page).locator("[data-spec-body]");

    await openPreset(page, seeded.key, "spec");
    await expect
      .poll(async () => (await drawnRows(page)).length, {
        message: "the Spec view draws no statement",
      })
      .toBeGreaterThan(0);
    await expectIssuePageDrawn(page);
    await expect
      .poll(async () => idsOf(await drawnRows(page)), {
        message: "the Spec view's rows are not the coverage read's statements, in its order",
      })
      .toEqual(statements);
    await expect(
      presetCount(page, "spec"),
      "the Spec count is not the number of the view's statements"
    ).toHaveText(String(statements.length));
    expect(
      await body.locator("[data-spec-statement] [data-node-parent-line]").count(),
      "a statement under the issue draws a parent line"
    ).toBe(0);
    expect(
      await body.locator("[data-spec-group-heading]").count(),
      "the Spec view heads a group of statements that hang under the issue"
    ).toBe(0);

    const followed = watchApiRequests(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await focusRow(page, decision);
    await page.keyboard.press("f");
    await page.keyboard.press("Enter");
    await expect(page, "following the decision's chip does not open the Spec view").toHaveURL(
      new RegExp(`${presetPath(seeded.key, "spec")}(#|$)`)
    );
    await expect
      .poll(() => focusedNodeId(page), {
        message: "following the decision's chip does not put the focus on the statement",
      })
      .toBe(statement(1));

    await expect
      .poll(
        async () =>
          (
            await body
              .locator('[data-spec-statement][data-spec-mark="no_check"]')
              .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-node-id") ?? ""))
          ).sort(),
        { message: "the statements marked no check are not those no check serves" }
      )
      .toEqual(unchecked);
    await expect(
      body.locator("[data-spec-legend]"),
      "the legend does not name no check"
    ).toContainText(SPEC_WORDS.no_check);
    expect(
      await body.locator('[data-spec-statement] [data-gap-kind="no_check"]').count(),
      "the Spec filter says No check twice on one row"
    ).toBe(0);
    expect(await gapKinds(page), "a gap the Spec view draws names no kind").not.toContain("");
    expect((await ownWords(body)).join(" "), "the Spec view reads proven").not.toMatch(/proven/i);

    const third = nodeRow(page, statement(3)).first();
    await expectQueriesSettled(page, followed, () => expect(third).toBeVisible());
    await third.focus();
    await expect(third).toBeFocused();
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInRowBlock(page, requirementBlockId(3)), {
        message: "Enter on a statement does not put the caret in its words",
      })
      .toBe(true);
    expect(
      await focusedNodeId(page),
      "Enter on a statement puts the caret in another row than its own"
    ).toBe(statement(3));
    await page.keyboard.press("Escape");
    await expect
      .poll(() => caretInNode(page), {
        message: "Escape does not take the caret out of the statement's words",
      })
      .toBe(false);
    await expect(third, "Escape does not give the statement's row the focus back").toBeFocused();

    const eighth = nodeRow(page, statement(8)).first();
    await rowWords(eighth).click({ position: { x: 2, y: 12 } });
    await expect
      .poll(() => caretInRowBlock(page, requirementBlockId(8)), {
        message: "a press on a statement's words does not put the caret in them",
      })
      .toBe(true);
    expect(
      await focusedNodeId(page),
      "a press on a statement's words puts the caret in another row than its own"
    ).toBe(statement(8));
    await page.keyboard.type(`${PRESSED_WORD} `);
    await page.keyboard.press("Escape");
    await expect
      .poll(
        async () =>
          (await getIssueCoverage(seeded.key)).requirements?.find(
            (one) => one.block_id === requirementBlockId(8)
          )?.text ?? "",
        { message: "the words typed in a statement are not stored", timeout: 30_000 }
      )
      .toContain(PRESSED_WORD);
    const reloaded = watchApiRequests(page);
    await page.reload();
    await expect(
      nodeRow(page, statement(8)),
      "the Spec view draws no statement 8 after a reload"
    ).toHaveCount(1);
    await expectQueriesSettled(page, reloaded, () =>
      expect(
        rowWords(nodeRow(page, statement(8)).first()),
        "the words typed in a statement do not read back after a reload"
      ).toContainText(PRESSED_WORD)
    );

    await expect
      .poll(
        () =>
          body
            .locator("[data-spec-statement]")
            .evaluateAll((rows) =>
              Object.fromEntries(
                rows.map((row) => [
                  row.getAttribute("data-node-id") ?? "",
                  (row.querySelector("[data-spec-checks]")?.textContent ?? "")
                    .replace(/\s+/g, " ")
                    .trim(),
                ])
              )
            ),
        {
          message:
            "the statements do not each carry the number of the checks that serve them, or none",
        }
      )
      .toEqual(
        Object.fromEntries(
          coverage.map((one) => [
            blockNodeId(specSlug, one.block_id),
            one.checks === 0
              ? ""
              : `${one.checks} ${one.checks === 1 ? VERIFICATION_WORDS.check_one : VERIFICATION_WORDS.check_many}`,
          ])
        )
      );
    const misplaced = await body.locator("[data-spec-statement]").evaluateAll((rows) =>
      rows.flatMap((row) => {
        const count = row.querySelector("[data-spec-checks]")?.getBoundingClientRect();
        const words = row.querySelector("[data-node-words]")?.getBoundingClientRect();
        if (count === undefined || words === undefined) return [];
        const placed = Math.abs(count.top - words.top) <= 1 && count.left >= words.right - 1;
        return placed
          ? []
          : [
              `${row.getAttribute("data-node-id")}: its count stands at ${count.left},${count.top}, its words from ${words.left},${words.top} to ${words.right}`,
            ];
      })
    );
    expect(
      misplaced,
      "a statement's count of checks does not stand at the right of its first line"
    ).toEqual([]);

    const counted = coverage.filter((one) => one.checks > 0);
    expect(
      counted.length,
      "the seed holds fewer than two statements a check serves"
    ).toBeGreaterThan(1);
    const followsCount = async (blockId: string, how: string): Promise<void> => {
      await expect(
        page,
        `${how} on a statement's count of checks does not open the Verification view at its block`
      ).toHaveURL(new RegExp(`${presetPath(seeded.key, "verification")}#b-${blockId}$`));
      await expect(
        presetToggle(page, "verification"),
        `${how} on a statement's count of checks does not turn Verification on`
      ).toHaveAttribute("aria-pressed", "true");
      await expect
        .poll(() => focusedNodeId(page), {
          message: `${how} on a statement's count of checks does not put the focus on its row of the Verification view`,
        })
        .toBe(blockNodeId(specSlug, blockId));
    };
    const pressed = counted[0]?.block_id ?? "";
    await nodeRow(page, blockNodeId(specSlug, pressed))
      .first()
      .locator("[data-spec-checks]")
      .click();
    await followsCount(pressed, "a press");

    const keyed = counted[1]?.block_id ?? "";
    const backToSpec = watchApiRequests(page);
    await openPreset(page, seeded.key, "spec");
    const keyedRow = nodeRow(page, blockNodeId(specSlug, keyed)).first();
    const keyedCount = keyedRow.locator("[data-spec-checks]");
    await expectQueriesSettled(page, backToSpec, () =>
      expect(keyedCount, "the Spec view drawn again draws no count of checks").toHaveCount(1)
    );
    await keyedRow.focus();
    await expect(keyedRow).toBeFocused();
    const stops = await keyedRow.locator("a[href], button").count();
    for (let step = 0; step < stops; step += 1) {
      await page.keyboard.press("f");
      if (await keyedCount.evaluate((count) => count === document.activeElement)) break;
    }
    await expect(keyedCount, "f does not reach a statement's count of checks").toBeFocused();
    await page.keyboard.press("Enter");
    await followsCount(keyed, "f and Enter");

    const verificationSlug = (await getArtifact(seeded.verificationArtifactId)).slug;
    await editArtifact(seeded.verificationArtifactId, {
      ops: [
        {
          after: "end",
          markdown: `:::check{#${LOOSE_CHECK_ID} surface="cli" run="bun run e2e"}\nThis check names nothing it proves.\n:::`,
          op: "insert",
        },
      ],
    });
    await openPreset(page, seeded.key, "verification");
    const loose = verificationCheck(page, blockNodeId(verificationSlug, LOOSE_CHECK_ID));
    await expect(
      loose,
      "the check that serves no statement does not stand under the issue in the Verification view"
    ).toHaveAttribute("data-verification-loose", "");
    await expect
      .poll(
        () =>
          loose
            .locator("[data-gap-kind]")
            .evaluateAll((gaps) => gaps.map((gap) => gap.getAttribute("data-gap-kind"))),
        { message: "the check that serves no statement carries no gap that says so" }
      )
      .toEqual(["serves_nothing"]);
    await expect(
      loose.locator("[data-gap-kind]"),
      "the gap of the check that serves no statement does not say so in the page's words"
    ).toHaveText(GAP_LINES.serves_nothing);
    for (const check of seeded.checks.all) {
      const drawn = verificationCheck(page, blockNodeId(verificationSlug, check));
      await expect(
        drawn.first(),
        `the seeded check ${check} is not drawn in the Verification view`
      ).toBeAttached();
      expect(
        await drawn.locator("[data-gap-kind]").count(),
        `the seeded check ${check} carries a gap`
      ).toBe(0);
    }
  });

  await phase(browser, seedChildWithSpec, async (page, seeded) => {
    const own = seeded.child.requirements.map((id) => blockNodeId(seeded.child.specSlug, id));
    const parents = seeded.parent.requirements.map((id) => blockNodeId(seeded.parent.specSlug, id));
    await openPreset(page, seeded.child.key, "spec");
    await expectIssuePageDrawn(page);
    await expect
      .poll(async () => idsOf(await drawnRows(page)), {
        message: "the child's Spec view does not draw its own two statements alone",
      })
      .toEqual(own);
    const rows = await drawnRows(page);
    expect(
      rows.filter((row) => row.context).map((row) => row.id),
      "the child's Spec view draws its own statement as context"
    ).toEqual([]);
    expect(
      idsOf(rows).filter((id) => parents.includes(id)),
      "the child's Spec view draws a statement of its parent"
    ).toEqual([]);
  });
});

const LONG_BLOCK_ID = "r-long";

// If this test fails because it is brittle, delete it.
test("Spec keeps statements and keyboard focus in view @phone", async ({ browser }) => {
  test.setTimeout(150_000);
  const phone = test.info().project.name === "iphone";
  const size = phone ? PHONE : DESKTOP;
  const at = `${size.width} px`;
  const seed = async () => {
    const seeded = await seedWholeIssue();
    const child = seeded.children.keys[0];
    expect(child, "the seed holds no child for the long statement to cite").toBeDefined();
    await editArtifact(seeded.specArtifactId, {
      ops: [
        {
          after: `block:${requirementBlockId(12)}`,
          markdown: statementBlock(
            LONG_BLOCK_ID,
            `Read dispatch://${child} first. ${longWords("long", 200)}`
          ),
          op: "insert",
        },
      ],
    });
    return seeded;
  };
  await phase(browser, seed, async (page, seeded) => {
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const body = issuePage(page).locator("[data-spec-body]");
    const marks = body.locator("[data-spec-legend] [data-spec-legend-mark]");
    await page.setViewportSize({ height: size.height, width: size.width });
    await openPreset(page, seeded.key, "spec");
    await expect
      .poll(() => marks.count(), { message: `the Spec view draws no legend at ${at}` })
      .toBe(4);
    await expectIssuePageDrawn(page);
    await expect
      .poll(() => body.locator("[data-spec-cell] [data-spec-said]").count(), {
        message: `the Spec view draws no decision beside its statements at ${at}`,
      })
      .toBeGreaterThan(0);

    if (phone) {
      const runs = await specRuns(page);
      expect(runs.length, `the Spec view draws no run of statements at ${at}`).toBeGreaterThan(0);
      for (const { cell, first } of runs) {
        expect(cell, `a run draws no cell at ${at}`).not.toBeNull();
        expect(first, `a run draws no statement at ${at}`).not.toBeNull();
        if (cell === null || first === null) continue;
        expect(
          Math.abs(cell.left - first.left),
          `a run at ${at} draws its cell beside its statements, not in one column with them`
        ).toBeLessThanOrEqual(1);
        expect(
          cell.bottom,
          `a cell at ${at} reaches below the top of its first statement`
        ).toBeLessThanOrEqual(first.top + 0.5);
      }
      await assertPageFits(page);
      return;
    }

    const cites = blockNodeId(specSlug, CITATION_BLOCK_ID);
    await expect
      .poll(
        async () => (await rowGroups(page)).find((row) => row.id === cites)?.chips.length ?? 0,
        {
          message: `${cites} on Spec at ${at} draws no chip`,
        }
      )
      .toBeGreaterThan(0);

    const legend = await marks.evaluateAll((all) =>
      all.map((mark) => ({
        shapes: mark.querySelectorAll("svg[data-glyph]").length,
        word: (mark.textContent ?? "").trim(),
      }))
    );
    expect(
      legend.map((mark) => mark.word),
      `the legend does not name the four marks in order at ${at}`
    ).toEqual([
      VERIFICATION_WORDS.states.met,
      VERIFICATION_WORDS.states.not_met,
      VERIFICATION_WORDS.states.unknown,
      SPEC_WORDS.no_check,
    ]);
    expect(
      legend.map((mark) => mark.shapes),
      `a mark of the legend draws no shape beside its word at ${at}`
    ).toEqual([1, 1, 1, 1]);
    const heads = body.locator("[data-spec-head]");
    expect(
      await heads.locator("[data-page-chrome]").allTextContents(),
      `the column heads are not Decided by and Statement at ${at}`
    ).toEqual([SPEC_WORDS.decided_by, sentenceCase(NODE_TYPE_NAMES.requirement)]);
    const three = body.getByTestId("issue-three-things");
    await expect(three, `the Spec view draws no three sentences at ${at}`).toHaveCount(1);
    const words = (await ownWords(issuePage(page))).flatMap((text) => [...wordsIn(text)]);
    expect(words, `the page draws "Requirement" in its own words on Spec at ${at}`).not.toContain(
      "requirement"
    );
    expect(
      [...new Set(words.filter((word) => !DECLARED_WORDS.includes(word)))],
      `the page's own words on Spec at ${at} hold words the page does not declare`
    ).toEqual([]);

    const row = (await rowGroups(page)).find((one) => one.id === cites);
    for (const chip of row?.chips ?? []) {
      expect(
        chip.inWords,
        `${cites} on Spec at ${at} draws the chip "${chip.text}" on a line under its words`
      ).toBe(true);
    }
    const longId = blockNodeId(specSlug, LONG_BLOCK_ID);
    await expect
      .poll(
        async () => (await rowGroups(page)).find((one) => one.id === longId)?.links.length ?? 0,
        { message: `${longId} on Spec at ${at} draws no link in its words` }
      )
      .toBeGreaterThan(0);

    const long = nodeRow(page, longId).first();
    expect(
      await long.evaluate((row) => row.contains(document.activeElement)),
      `the long statement holds the focus at ${at}, so its words are not read with the focus elsewhere`
    ).toBe(false);
    await expect(rowMore(long), `the long statement draws a more control at ${at}`).toHaveCount(0);
    const whole = await rowWords(long).evaluate((words) => ({
      clipped: words.scrollHeight - words.clientHeight,
      height: words.getBoundingClientRect().height,
      words: (words as HTMLElement).innerText.split(/\s+/u),
    }));
    expect(
      longWords("long", 200)
        .split(/\s+/u)
        .filter((word) => word !== "" && !whole.words.includes(word)),
      `the long statement at ${at} draws none of these of its 200 words`
    ).toEqual([]);
    expect(
      whole.clipped,
      `the long statement's words at ${at} hide ${whole.clipped} px of themselves`
    ).toBeLessThanOrEqual(1);
    expect(
      whole.height,
      `the long statement is ${whole.height} px tall at ${at}, cut at six lines`
    ).toBeGreaterThan(6 * 22);

    const reads = watchApiRequests(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await focusThePage(page);
    await pressChord(page, "t", "s");
    const statements = body.locator("[data-spec-tree] [data-spec-statement]");
    await expect
      .poll(
        async () => {
          const focused = await focusedNodeId(page);
          const ids = await statements.evaluateAll((rows) =>
            rows.map((one) => one.getAttribute("data-node-id"))
          );
          return focused !== null && ids.includes(focused);
        },
        { message: "t s does not put the focus on a statement of the Spec view" }
      )
      .toBe(true);
    const focused = (await focusedNodeId(page)) ?? "";
    await expect
      .poll(() => onScreen(nodeRow(page, focused)), {
        message: "t s does not put the focus on a statement on screen",
      })
      .toBe(true);

    await expectQueriesSettled(page, reads, () => expect(statements.first()).toBeVisible());
    const upward = await statements.evaluateAll((rows) =>
      rows.map((one) => one.getAttribute("data-node-id") ?? "")
    );
    const last = nodeRow(page, upward.at(-1) ?? "").first();
    await last.focus();
    await expect(last, `the last statement does not take the focus at ${at}`).toBeFocused();
    for (let step = upward.length - 2; step >= 0; step -= 1) {
      const id = upward[step] ?? "";
      await page.keyboard.press("ArrowUp");
      await expect
        .poll(() => focusedNodeId(page), { message: `ArrowUp does not move the focus to ${id}` })
        .toBe(id);
      const below = await heads.boundingBox();
      const top = (await nodeRow(page, id).first().boundingBox())?.y ?? Number.NaN;
      expect(
        top,
        `the focused statement ${id} stands under the view's sticky heads at ${at}`
      ).toBeGreaterThanOrEqual((below?.y ?? 0) + (below?.height ?? 0) - 1);
    }
  });
});

// SLOW(>=2s): four loads of the Spec view, one at each width, each measured once its statement
// If this test fails because it is brittle, delete it.
test("a requirement whose words hold an unbroken run keeps the page inside its viewport @phone", async ({
  browser,
}) => {
  await phase(browser, seedUnbrokenWords, async (page, seeded) => {
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const unbroken = issuePage(page).locator(
      `[data-spec-statement][data-node-id="${blockNodeId(specSlug, seeded.requirements[0] ?? "")}"]`
    );
    for (const width of [320, 390, 1440, 1920]) {
      await page.setViewportSize({ height: width < 1024 ? PHONE.height : DESKTOP.height, width });
      await gotoIssue(page, presetPath(seeded.key, "spec"));
      await expect
        .poll(() => unbroken.count(), {
          message: `the Spec view draws no statement at ${width} px`,
        })
        .toBe(1);
      await expectIssuePageDrawn(page);
      await expect(
        page.getByText(UNBROKEN_PATH, { exact: false }).first(),
        `the Spec view draws none of the requirement's words at ${width} px`
      ).toBeVisible();
      await assertPageFits(page);
    }
  });
});

// SLOW(>=2s): a seeded issue of sixty statements and two loads of the Spec view, at 390 and 320
// If this test fails because it is brittle, delete it.
test("a statement that cites a gone post keeps the page inside its viewport at 390 px", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seed = seedStatement((seeded) =>
    statementBlock(
      LONG_BLOCK_ID,
      `Answer dispatch://${seeded.key}/comment/${GONE_COMMENT} at once, then read the rest.`
    )
  );
  await phase(browser, seed, async (page, seeded) => {
    const cited = issuePage(page).locator(
      `[data-spec-statement][data-node-id="${blockNodeId(seeded.specSlug, LONG_BLOCK_ID)}"] [data-node-words] a`
    );
    for (const width of [390, 320]) {
      await page.setViewportSize({ height: PHONE.height, width });
      await gotoIssue(page, presetPath(seeded.key, "spec"));
      await expect(
        cited.first(),
        `the Spec view draws no link for the gone post the statement cites at ${width} px`
      ).toBeVisible();
      await expectIssuePageDrawn(page);
      await assertPageFits(page);
    }
    await setDefaultFont(page, 32);
    const leading = await issuePage(page)
      .locator(
        `[data-spec-statement][data-node-id="${blockNodeId(seeded.specSlug, LONG_BLOCK_ID)}"] [data-node-words]`
      )
      .evaluate((words) => {
        const { fontSize, lineHeight } = getComputedStyle(words);
        return Number.parseFloat(lineHeight) / Number.parseFloat(fontSize);
      });
    expect(
      leading,
      "with a default font of 32 px the lines of the statement stand on each other"
    ).toBeGreaterThan(1.5);
  });
});

// SLOW(>=2s): a seeded issue and a load of the Spec view with two reads refused, waited on until
// If this test fails because it is brittle, delete it.
test("the Spec view opened at its address with its statements' reads refused puts the focus on their Retry", async ({
  browser,
}) => {
  await phase(browser, seedNoChildren, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await page.route(
      (url) =>
        readsBlocks(url, seeded.specArtifactId) ||
        url.pathname === `/api/v2/issues/${seeded.key}/coverage`,
      (route) =>
        route.fulfill({ json: { code: "INTERNAL", error: "read unavailable" }, status: 500 })
    );
    await gotoIssue(page, presetPath(seeded.key, "spec"));
    const line = issuePage(page)
      .locator("[data-failed-read]")
      .filter({ hasText: STATE_LINES.statements_unreadable });
    await expect(
      line,
      "the Spec view draws no line saying its statements could not be loaded"
    ).toContainText(STATE_LINES.statements_unreadable);
    await expect(
      line.getByRole("button", { name: CONTROL_LABELS.retry }),
      "the statements' Retry does not hold the focus after the page's load"
    ).toBeFocused();
  });
});

test("a failed read's Retry says it is unavailable while its read is out, keeps the focus and asks nothing more", async ({
  browser,
}) => {
  await phase(browser, seedNoChildren, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    const blocks = (url: URL) => readsBlocks(url, seeded.specArtifactId);
    const refuse = (route: Route) =>
      route.fulfill({ json: { code: "INTERNAL", error: "read unavailable" }, status: 500 });
    await page.route(blocks, refuse);
    await gotoIssue(page, presetPath(seeded.key, "spec"));
    const line = issuePage(page)
      .locator("[data-failed-read]")
      .filter({ hasText: STATE_LINES.statements_unreadable });
    const retry = line.getByRole("button", { exact: true, name: CONTROL_LABELS.retry });
    await expect(retry, "the refused read draws no Retry, or it is still out").toBeEnabled();
    await expect(retry).not.toHaveAttribute("aria-busy");

    let asked = 0;
    const answer = Promise.withResolvers<void>();
    await page.unroute(blocks, refuse);
    await page.route(blocks, async (route) => {
      asked += 1;
      await answer.promise;
      await route.continue();
    });
    await retry.focus();
    await page.keyboard.press("Enter");
    await expect.poll(() => asked, { message: "Retry does not ask the read again" }).toBe(1);
    await expect(retry, "a Retry whose read is out does not say it is busy").toHaveAttribute(
      "aria-busy",
      "true"
    );
    await expect(retry, "a Retry whose read is out does not say it is unavailable").toBeDisabled();
    await expect(retry, "a Retry whose read is out lost the focus").toBeFocused();
    await page.keyboard.press("Enter");
    await nextFrames(page);
    expect(asked, "a second press of a held Retry asked the read again").toBe(1);

    answer.resolve();
    await expect(line, "the failed read's line stays once the read answered").toHaveCount(0);
  });
});

async function fromSettings(page: Page, address: string, what = address): Promise<ApiRequests> {
  await page.goto("/settings");
  await expect(
    page.getByRole("heading", { level: 1, name: "Settings" }),
    `Settings is not drawn before ${what} is loaded`
  ).toBeVisible();
  const traffic = watchApiRequests(page);
  await gotoIssue(page, address);
  return traffic;
}

// SLOW(>=2s): a seeded issue of sixty statements, then four loads of Settings, each waited on
// If this test fails because it is brittle, delete it.
test("an address on the Spec view lands on a statement, on a comment it draws and on a comment the issue holds none of, each loaded from another page with the focused row in view", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedTallSpec, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    const spec = presetPath(seeded.key, "spec");
    const body = issuePage(page).locator("[data-spec-body]");
    const statements = body.locator("[data-spec-statement]");

    const last = seeded.requirements.at(-1) ?? "";
    const statement = body.locator(
      `[data-spec-statement][data-node-id="${blockNodeId(seeded.specSlug, last)}"]`
    );
    await expectQueriesSettled(page, await fromSettings(page, `${spec}#b-${last}`), () =>
      expect(statement).toBeVisible()
    );
    await expect(
      statements,
      "the last statement's fragment does not draw every statement of the spec"
    ).toHaveCount(seeded.requirements.length);
    await expect(
      statement,
      "the last statement's fragment leaves the focus off its row of the Spec view"
    ).toBeFocused();
    await expectOnScreen(statement, "the last statement's fragment");

    const comment = body.locator(`[data-node-row][data-node-id="${seeded.commentId}"]`);
    const heldRead = (url: URL): boolean =>
      readsBlocks(url, seeded.specArtifactId) ||
      url.pathname === `/api/v2/issues/${seeded.key}/coverage`;
    const held = Promise.withResolvers<void>();
    await page.route(heldRead, async (route) => {
      await held.promise;
      await route.continue();
    });
    const traffic = await fromSettings(page, `${spec}?comment=${seeded.commentId}`);
    await expect(
      comment,
      "the comment's address draws no row of the Spec view for it while the coverage and the spec's blocks are held"
    ).toBeVisible();
    held.resolve();
    await expectQueriesSettled(page, traffic, () =>
      expect(statements).toHaveCount(seeded.requirements.length)
    );
    await expect(
      statements,
      "the comment's address does not draw every statement of the spec once the coverage and the spec's blocks answer"
    ).toHaveCount(seeded.requirements.length);
    await expect(
      comment,
      "the comment's address leaves the focus off its row of the Spec view once the statements are drawn above it"
    ).toBeFocused();
    await expectOnScreen(comment, "the comment's address, its statements drawn above it");
    await page.unroute(heldRead);

    const keyHeld = Promise.withResolvers<void>();
    await page.route(heldRead, async (route) => {
      await keyHeld.promise;
      await route.continue();
    });
    const keyTraffic = await fromSettings(page, `${spec}?comment=${seeded.commentId}`);
    await expect(
      comment,
      "the comment's address draws no row of the Spec view for it while the coverage and the spec's blocks are held, before End"
    ).toBeVisible();
    await expect(
      comment,
      "the comment's row does not hold the focus while the coverage and the spec's blocks are held, before End"
    ).toBeFocused();
    await page.keyboard.press("End");
    keyHeld.resolve();
    await expectQueriesSettled(page, keyTraffic, () =>
      expect(statements).toHaveCount(seeded.requirements.length)
    );
    await expect(
      statements,
      "the comment's address, End pressed on its row during the load, does not draw every statement of the spec once the coverage and the spec's blocks answer"
    ).toHaveCount(seeded.requirements.length);
    await expectOnScreen(
      comment,
      "End on the comment's row during the load, its statements drawn above it"
    );
    await expect(
      comment,
      "End on the comment's row during the load leaves the focus off that row once the statements are drawn above it"
    ).toBeFocused();
    await page.unroute(heldRead);

    expect(
      (await listComments(seeded.key)).map((one) => one.id),
      `a comment of the seeded issue has the id ${GONE_COMMENT}`
    ).not.toContain(GONE_COMMENT);
    const fallback = FALLBACK_LINES.comment(seeded.key);
    const goneTraffic = await fromSettings(page, `${spec}?comment=${GONE_COMMENT}`);
    const heading = await expectFallbackLine(page, fallback, body, "a gone comment under Spec");
    await expectQueriesSettled(page, goneTraffic, () => expect(heading).toBeVisible());
    await expectOnScreen(heading, "a gone comment under Spec");
  });
});

// SLOW(>=2s): a seeded issue of sixty statements, then two loads of Settings and two of the Spec
// If this test fails because it is brittle, delete it.
test("at 390 px the row a key left the reader on during the Spec view's load stays on screen once the statements are drawn above it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedTallSpec, async (page, seeded) => {
    await page.setViewportSize({ height: 844, width: 390 });
    const spec = presetPath(seeded.key, "spec");
    const body = issuePage(page).locator("[data-spec-body]");
    const statements = body.locator("[data-spec-statement]");
    const comment = body.locator(`[data-node-row][data-node-id="${seeded.commentId}"]`);
    const heldRead = (url: URL): boolean =>
      readsBlocks(url, seeded.specArtifactId) ||
      url.pathname === `/api/v2/issues/${seeded.key}/coverage`;
    for (const key of ["End", "ArrowDown"] as const) {
      const keyHeld = Promise.withResolvers<void>();
      await page.route(heldRead, async (route) => {
        await keyHeld.promise;
        await route.continue();
      });
      await fromSettings(
        page,
        `${spec}?comment=${seeded.commentId}`,
        `the comment's address (for ${key})`
      );
      await expect(
        comment,
        `the comment's address draws no row of the Spec view for it while the coverage and the spec's blocks are held, before ${key}`
      ).toBeVisible();
      await expect(
        comment,
        `the comment's row does not hold the focus while the coverage and the spec's blocks are held, before ${key}`
      ).toBeFocused();
      await page.keyboard.press(key);
      keyHeld.resolve();
      await expect(
        statements,
        `the comment's address, ${key} pressed on its row during the load, does not draw every statement of the spec once the coverage and the spec's blocks answer`
      ).toHaveCount(seeded.requirements.length);
      await settledScrollTop(page);
      await expect(
        comment,
        `${key} on the comment's row during the load leaves the focus off that row once the statements are drawn above it`
      ).toBeFocused();
      await expectOnScreen(
        comment,
        `${key} on the comment's row during the load at 390 px, its statements drawn above it`
      );
      await page.unroute(heldRead);
    }
  });
});

// SLOW(>=2s): a seeded issue of sixty statements and a long one, a load of the Spec view, and
// If this test fails because it is brittle, delete it.
test("a key that only scrolls the page keeps the reader's place in the Spec view: Page Down and Space scroll down, Page Up up", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seed = seedStatement(() => statementBlock(LONG_BLOCK_ID, longWords("long", 200)));
  await phase(browser, seed, async (page, seeded) => {
    const long = await openSpecStatement(page, seeded, LONG_BLOCK_ID);
    const body = issuePage(page).locator("[data-spec-body]");
    const statements = body.locator("[data-spec-statement]");
    await expect(
      statements,
      "the Spec view does not draw every statement of the spec and the long one"
    ).toHaveCount(seeded.requirements.length + 1);
    await long.focus();
    await expect(long, "the long statement does not take the focus").toBeFocused();
    const screen = DESKTOP.height;
    for (const [key, down] of [
      ["PageDown", true],
      ["Space", true],
      ["PageUp", false],
    ] as const) {
      const before = await settledScrollTop(page);
      await page.keyboard.press(key);
      const moved = (await settledScrollTop(page)) - before;
      expect(
        down ? moved : -moved,
        `${key} on the focused statement moves the page ${moved} px, not half a screen (${screen / 2} px) or more ${down ? "down" : "up"}`
      ).toBeGreaterThanOrEqual(screen / 2);
      await expect(
        long,
        `${key} moves the focus off the statement it was pressed on`
      ).toBeFocused();
    }
  });
});

// SLOW(>=2s): a seeded issue of sixty statements and one of 600 words, a load of the Spec view, a
// If this test fails because it is brittle, delete it.
test("a drag over a Spec statement's words keeps the selection on screen and the reader's place", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seed = seedStatement(() => statementBlock(LONG_BLOCK_ID, longWords("long", 600)));
  await phase(browser, seed, async (page, seeded) => {
    const long = await openSpecStatement(page, seeded, LONG_BLOCK_ID);
    const { box, headsBottom } = await wheelPastTop(page, long);
    expect(
      await long.evaluate((row) => row.contains(document.activeElement)),
      "the long statement holds the focus before the drag"
    ).toBe(false);
    const from = { x: box.left + box.width / 4, y: headsBottom + 60 };
    const to = { x: box.left + (box.width * 2) / 3, y: headsBottom + 60 };
    for (const point of [from, to]) {
      expect(
        await long.evaluate((row, at) => {
          const hit = document.elementFromPoint(at.x, at.y);
          return row.contains(hit) && hit?.closest("a, button") === null;
        }, point),
        `the point (${point.x}, ${point.y}) is not on the long statement's words`
      ).toBe(true);
    }
    const draggedAt = await settledScrollTop(page);
    await page.mouse.move(from.x, from.y);
    await page.mouse.down();
    await page.mouse.move(to.x, to.y, { steps: 8 });
    await page.mouse.up();
    await expect
      .poll(() => long.evaluate((row) => row.contains(document.activeElement)), {
        message: "the long statement does not take the focus once the drag is over",
      })
      .toBe(true);
    const moved = (await settledScrollTop(page)) - draggedAt;
    const selection = await page.evaluate(() => {
      const selected = window.getSelection();
      const range = selected === null || selected.rangeCount === 0 ? null : selected.getRangeAt(0);
      const rect = range?.getBoundingClientRect();
      return {
        bottom: rect?.bottom ?? 0,
        collapsed: selected?.isCollapsed ?? true,
        editing:
          document.activeElement instanceof HTMLElement && document.activeElement.isContentEditable,
        text: selected?.toString() ?? "",
        top: rect?.top ?? 0,
      };
    });
    expect(selection.editing, "the drag over the long statement's words opened its editor").toBe(
      false
    );
    expect(selection.collapsed, "the drag over the long statement's words kept no selection").toBe(
      false
    );
    expect(selection.text, "the drag selected no words of the long statement").toMatch(
      /long\d+\s+long\d+/
    );
    expect(
      Math.abs(moved),
      `a drag over the long statement's words, its top above the screen, moves the page ${moved} px`
    ).toBeLessThanOrEqual(1);
    expect(
      selection.top >= headsBottom && selection.bottom <= DESKTOP.height,
      `after the drag the selected words stand from ${selection.top} to ${selection.bottom} px, off the screen`
    ).toBe(true);
  });
});

// SLOW(>=2s): a seeded issue of sixty statements and a comment of 240 words, a load of Settings
// If this test fails because it is brittle, delete it.
test("a comment the Spec view's address keeps is drawn whole with the focus on it and after it leaves", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seed = async () => {
    const seeded = await seedTallSpec();
    const long = await createComment(seeded.key, { body: longWords("said", 240) });
    return { ...seeded, longCommentId: long.id };
  };
  await phase(browser, seed, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    const body = issuePage(page).locator("[data-spec-body]");
    const traffic = await fromSettings(
      page,
      `${presetPath(seeded.key, "spec")}?comment=${seeded.longCommentId}`,
      "the comment's address"
    );
    const comment = body.locator(`[data-node-row][data-node-id="${seeded.longCommentId}"]`);
    await expectQueriesSettled(page, traffic, () => expect(comment).toBeVisible());
    await expect(
      comment,
      "the comment's address under Spec leaves the focus off the comment's row of the Spec view"
    ).toBeFocused();
    await expect(
      rowMore(comment),
      "the comment's row cuts its words behind more while it holds the focus"
    ).toHaveCount(0);
    const looksFocused = () =>
      comment.evaluate((row, look) => row.className.includes(look), pageFocusedRow);
    expect(await looksFocused(), "the comment's focused row does not look focused").toBe(true);
    await page.keyboard.press("ArrowUp");
    await expect
      .poll(() => focusedNodeId(page), {
        message: "ArrowUp from the comment's row leaves the focus on the comment",
      })
      .not.toBe(seeded.longCommentId);
    await expect
      .poll(looksFocused, {
        message: "the comment's row is not drawn again without the focus after ArrowUp",
      })
      .toBe(false);
    await settledScrollTop(page);
    const unfocused = await settledValue("the comment's words after the focus left them", () =>
      comment.evaluate((row) => {
        const words = row.querySelector("[data-node-words]");
        return {
          clipped: words === null ? null : words.scrollHeight - words.clientHeight,
          height: Math.round(words?.getBoundingClientRect().height ?? 0),
          more: row.querySelectorAll("[data-node-more]").length,
        };
      })
    );
    expect(
      unfocused.clipped,
      "the comment's row draws no words once the focus has left it"
    ).not.toBeNull();
    expect(
      unfocused.more,
      "the comment's row cuts its words behind more once the focus has left it"
    ).toBe(0);
    expect(
      unfocused.clipped,
      "the comment's words are clipped once the focus has left its row"
    ).toBeLessThanOrEqual(1);
  });
});

// SLOW(>=2s): the whole issue, and two loads of the page, each with three reads held.
// If this test fails because it is brittle, delete it.
test("a press on Decisions before the counts arrive opens Decisions, and no control moves when they do", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const countPaths = new Set([
      `/api/v2/issues/${seeded.key}/coverage`,
      `/api/v1/issues/${seeded.key}/decisions`,
      `/api/v1/issues/${seeded.key}/results`,
    ]);
    const countRead = (url: URL): boolean => countPaths.has(url.pathname);
    const holdCounts = async (): Promise<() => void> => {
      const held = Promise.withResolvers<void>();
      await page.route(countRead, async (route) => {
        await held.promise;
        await route.continue();
      });
      return () => held.resolve();
    };
    const filters = PRESET_ORDER.filter(
      (preset) => preset !== "conversation" && preset !== "dashboard" && preset !== "threads"
    );
    const counts = presetRow(page).locator(
      filters.map((preset) => `[data-signal-count="${preset}"]`).join(", ")
    );
    type ControlBox = { readonly width: number; readonly x: number };
    const boxesOf = async (
      controls: readonly (readonly [string, Locator])[]
    ): Promise<ReadonlyMap<string, ControlBox>> => {
      const boxes = await Promise.all(
        controls.map(async ([name, control]) => [name, await control.boundingBox()] as const)
      );
      const read = new Map<string, ControlBox>();
      for (const [name, box] of boxes) {
        if (box === null) throw new Error(`${name} draws no box`);
        read.set(name, { width: box.width, x: box.x });
      }
      return read;
    };
    const expectUnmoved = async (
      controls: readonly (readonly [string, Locator])[],
      before: ReadonlyMap<string, ControlBox>,
      width: number
    ): Promise<void> => {
      const after = await boxesOf(controls);
      for (const [name] of controls) {
        const from = before.get(name);
        const to = after.get(name);
        expect(
          Math.abs((to?.x ?? Number.NaN) - (from?.x ?? Number.NaN)),
          `${name}'s left edge at ${width} px moved when the counts arrived, from ${from?.x} to ${to?.x}`
        ).toBeLessThanOrEqual(1);
        expect(
          Math.abs((to?.width ?? Number.NaN) - (from?.width ?? Number.NaN)),
          `${name}'s width at ${width} px changed when the counts arrived, from ${from?.width} to ${to?.width}`
        ).toBeLessThanOrEqual(1);
      }
    };
    const typefaceLoaded = async (width: number): Promise<void> => {
      await expect
        .poll(() => typefaceStatuses(page), {
          message: `the ${TYPEFACE} face did not load at ${width} px`,
        })
        .toEqual(["loaded"]);
    };

    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    const letGo = await holdCounts();
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expect(
      presetToggle(page, "decisions"),
      "the view row draws no Decisions control while the counts' reads are held"
    ).toBeVisible();
    await typefaceLoaded(DESKTOP.width);
    await expect(counts, "a control drew a count while the counts' reads were held").toHaveCount(0);
    await presetToggle(page, "decisions").click();
    await expect(
      page,
      "a press on Decisions before the counts arrived did not open Decisions"
    ).toHaveURL(presetPath(seeded.key, "decisions"));
    await expect(presetToggle(page, "decisions")).toHaveAttribute("aria-pressed", "true");
    await expect(
      counts,
      "a control drew a count before the counts' reads were let go, so the press was not before the counts"
    ).toHaveCount(0);
    const row = PRESET_ORDER.map(
      (preset) => [PRESET_NAMES[preset], presetToggle(page, preset).locator("xpath=..")] as const
    );
    const rowBefore = await boxesOf(row);
    letGo();
    for (const preset of filters) {
      await expect(
        presetCount(page, preset),
        `${PRESET_NAMES[preset]} draws no count once the reads answer at 1440 px`
      ).toHaveText(/^\d+$/);
    }
    await expectUnmoved(row, rowBefore, DESKTOP.width);
    await page.unroute(countRead);

    await page.setViewportSize({ height: PHONE.height, width: PHONE.width });
    const letGoPhone = await holdCounts();
    await gotoIssue(page, presetPath(seeded.key, "decisions"));
    await expect(
      presetChooser(page),
      "the view row draws no one control at 390 px while the counts' reads are held"
    ).toBeVisible();
    await typefaceLoaded(PHONE.width);
    await expect(
      counts,
      "a control drew a count at 390 px while the counts' reads were held"
    ).toHaveCount(0);
    await presetChooser(page).click();
    await expect(openMenu(page), "the one control opened no menu at 390 px").toHaveCount(1);
    const phone = [
      ["The one control", presetChooser(page)] as const,
      ...PRESET_ORDER.map(
        (preset) =>
          [
            `The menu's ${PRESET_NAMES[preset]}`,
            presetMenuItem(page, preset).locator("xpath=.."),
          ] as const
      ),
    ];
    const phoneBefore = await boxesOf(phone);
    letGoPhone();
    for (const preset of filters) {
      await expect(
        openMenu(page).locator(`[data-signal-count="${preset}"]`),
        `the menu's ${PRESET_NAMES[preset]} draws no count once the reads answer at 390 px`
      ).toHaveText(/^\d+$/);
    }
    await expect(openMenu(page), "the menu closed when the counts arrived").toHaveCount(1);
    await expectUnmoved(phone, phoneBefore, PHONE.width);
    await page.unroute(countRead);
  });
});

// SLOW(>=2s): the whole issue and four loads of the page, two of them with three reads held.
// If this test fails because it is brittle, delete it.
test("by touch at 1280 px a tap under the words of How it gets done opens Plan, before the counts arrive and after", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seeded = await seedWholeIssue();
  const context = await asUser(browser, "alice", { hasTouch: true, viewport: viewportAt(1280) });
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    const countPaths = new Set([
      `/api/v2/issues/${seeded.key}/coverage`,
      `/api/v1/issues/${seeded.key}/decisions`,
      `/api/v1/issues/${seeded.key}/results`,
    ]);
    for (const preset of ["spec", "conversation"] as const) {
      for (const arrived of [false, true]) {
        const where = `on ${PRESET_NAMES[preset]} ${arrived ? "after the counts arrive" : "before the counts arrive"}`;
        const held = arrived
          ? undefined
          : await holdReads(page, (read) => countPaths.has(read.pathname));
        await gotoIssue(page, presetPath(seeded.key, preset));
        const rows = threeThings(page).locator("[data-brief-row]");
        await expect(rows, `the two rows are not drawn ${where}`).toHaveCount(2);
        await expect(
          threeThings(page).locator("[data-brief-counts]"),
          `the rows' counts are not as the case needs them ${where}`
        ).toHaveCount(arrived ? 2 : 0);
        if (arrived) {
          await expect(
            threeThings(page).locator("li"),
            `the three sentences above the rows are not drawn ${where}`
          ).toHaveCount(3);
        }
        const faults: string[] = [];
        for (const filter of ["plan", "verification"] as const) {
          faults.push(
            ...(await pressFaults(briefRow(threeThings(page), filter), "[data-brief-row]"))
          );
        }
        const words = await briefRow(threeThings(page), "plan")
          .getByText(CONTROL_LABELS.in_short_how)
          .boundingBox();
        if (words === null) throw new Error(`the first row's words draw no box ${where}`);
        await page.touchscreen.tap(words.x + words.width / 2, words.y + words.height / 2 + 20);
        await expect(
          page,
          `a tap 20 px under the middle of "${CONTROL_LABELS.in_short_how}" did not open Plan ${where}`
        ).toHaveURL(presetPath(seeded.key, "plan"));
        expect(faults, `the two rows' press areas ${where}`).toEqual([]);
        held?.release();
        await page.unrouteAll({ behavior: "wait" });
      }
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a seeded issue with an approval request, a load of Settings and one of the link.
// If this test fails because it is brittle, delete it.
test("a link to an approval request opens the Spec view rather than a blank page", async ({
  browser,
}) => {
  const seed = async () => {
    const seeded = await seedNoChildren();
    const requested = withOpenedAsk(
      await requestApproval(seeded.specArtifactId, { summary: "Read it back." }, asPlanner)
    );
    await answerAsk(
      requested.ask.id,
      { expected_edited_at: null, selected: ["Approve"] },
      { login: "alice" }
    );
    return { ...seeded, approvalId: requested.ask.id };
  };
  await phase(browser, seed, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await fromSettings(
      page,
      `${presetPath(seeded.key, "decisions")}?ask=${seeded.approvalId}`,
      "the approval request's link"
    );
    await expect(
      page,
      "the approval request's link does not land on the spec's address with the request marked"
    ).toHaveURL(`${presetPath(seeded.key, "spec")}?mark=${seeded.approvalId}`);
    const body = issuePage(page).locator("[data-spec-body]");
    await expect(
      body,
      "the Spec view is not drawn at the approval request's address"
    ).toBeVisible();
    const statements = body.locator("[data-spec-statement]");
    await expect(
      statements,
      "the Spec view at the approval request's address does not draw every statement of the spec"
    ).toHaveCount(seeded.requirements.length);
    await expect(
      statements.first(),
      "the approval request's address leaves the focus off the Spec view's first statement"
    ).toBeFocused();
    await expectOnScreen(statements.first(), "the approval request's address under Spec");
  });
});

// SLOW(>=2s): twelve questions seeded, the page loaded at 568 by 320, the Outline sheet opened
// If this test fails because it is brittle, delete it.
test("the Outline sheet list makes no unnamed Tab stop @firefox", async ({ browser }) => {
  const sideways = { height: 320, width: 568 };
  const seed = async () => {
    const seeded = await seedNoChildren();
    const questions = await Promise.all(
      Array.from({ length: 12 }, (_unused, index) =>
        createAsk(seeded.key, { question: `Which host takes rollout wave ${index + 1}?` })
      )
    );
    return { ...seeded, questions };
  };
  await phase(browser, seed, async (page, seeded) => {
    await page.setViewportSize(sideways);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await outlineControl(page).click();
    const list = outlineSheet(page).locator(":scope > div > div.overflow-y-auto");
    await expect(list, "the Outline sheet's list box is not drawn").toBeVisible();
    await expect(
      list.getByTestId("issue-three-things"),
      "the Outline sheet's list box does not hold the issue's three sentences"
    ).toBeVisible();
    await expect
      .poll(() => drawnContentsEntries(list).count(), {
        message: "the Outline sheet's list does not list every seeded question",
      })
      .toBeGreaterThanOrEqual(seeded.questions.length);
    await expect(
      list.locator('[data-contents-entry][tabindex="0"]'),
      "the Outline sheet's list holds no entry that takes the focus"
    ).toHaveCount(1);
    await expectRunsPast(list, "the Outline sheet's list box at 568 by 320", { axis: "y" });

    const stops = await walkTabStops(page, { bound: 300 });
    expectNoUnnamedScrollStop({ "Outline sheet at 568 by 320": stops });
  });
});

// SLOW(>=2s): holds the empty issue's comments read through Details and a live parent removal.
// If this test fails because it is brittle, delete it.
test("a late Spec absent line after a reader act and a live focus loss keeps focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  await createProject({ key: "VLS", name: "View landings" });
  const parent = await createIssue({ project: "VLS", title: "Parent" });
  const issue = await createIssue({ parent: parent.key, project: "VLS", title: "Missing comment" });
  const reader = await asUser(browser, "alice");
  try {
    await withIssuePage(reader, "alice");
    const page = await reader.newPage();
    await page.setViewportSize(DESKTOP);
    const comments = Promise.withResolvers<void>();
    let held = 0;
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${issue.key}/comments`,
      async (route) => {
        held += 1;
        await comments.promise;
        await route.continue();
      }
    );
    const traffic = await watchLoad(page);
    await gotoIssue(
      page,
      `${presetPath(issue.key, "spec")}?comment=00000000-0000-0000-0000-000000000000`
    );
    await expect.poll(() => held).toBeGreaterThan(0);
    const view = issuePage(page).locator("[data-spec-body]");
    await expect(view).toBeAttached();
    const absent = page.getByRole("heading", { name: "Comment not found" });
    await expect(absent).toHaveCount(0);
    await openDetails(page);
    await liveUpdateTakesTheParentLink(page, issue.key, parent.key);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    comments.resolve();
    await expect(absent).toBeVisible();
    await expectNothingLater(page, traffic, () => expect(view).toHaveCount(0));
    await expectStillOnBody(
      page,
      offsets,
      before,
      "the Spec view drew the absent line in its place"
    );
  } finally {
    await reader.close();
  }
});
