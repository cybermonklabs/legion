/** @stack real the Spec view reads the server's stored decisions, ties and results */
import type { Locator, Page } from "@playwright/test";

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
  PRESET_NAMES,
  PRESET_ORDER,
  SPEC_WORDS,
  STATE_LINES,
  sentenceCase,
  VERIFICATION_WORDS,
  wordsIn,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { TAB_STOP_ROW } from "../web/src/features/issue-page/tree-focus";
import { pageFocusedRow } from "../web/src/theme/classes";
import {
  answerAsk,
  createAsk,
  createComment,
  createMessage,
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
import { expectTimeout } from "./expect-timeout";
import { nextFrames } from "./frames";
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
  filterRow,
  gotoIssue,
  issuePage,
  openMenu,
  outlineControl,
  outlineSheet,
  phase,
  presetChooser,
  presetCount,
  presetToggle,
} from "./issue-page";
import {
  DESKTOP,
  drawnRows,
  expectIssuePageDrawn,
  focusRow,
  focusThePage,
  longWords,
  nodeRow,
  nodeRows,
  PHONE,
  rowGroups,
  rowOf,
  rowWords,
  tree,
} from "./issue-page-g";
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
  briefRow,
  checksDrawn,
  contentsLineFaults,
  decisionLines,
  drawnContentsEntries,
  expectOnScreen,
  focusBranchControl,
  openSpecStatement,
  ownWords,
  recordTheDrag,
  rowAuthor,
  seedChildWithSpec,
  seedStatement,
  seedTallSpec,
  statementBlock,
  theDrag,
  threeThings,
  wheelPastTop,
  wordCutEnds,
} from "./issue-page-j";
import { withIssuePage } from "./issue-page-option";
import { IPHONE_13 } from "./issue-page-p";
import { TYPEFACE, typefaceAddress, typefaceStatuses } from "./issue-page-typeface";
import { verificationCheck } from "./issue-page-v";
import { scrollRowToTop } from "./issue-page-views";
import { settledScrollTop } from "./mermaid-helpers";
import { expectIssueReference } from "./reference-surfaces";
import { settledValue } from "./settled";
import { expect, test } from "./test";
import { type ApiRequests, expectLoadSettled, watchApiRequests } from "./traffic";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

/**
 * The Spec view's rows of the new issue page: the issue's three sentences, the Contents list and
 * the Spec view, read on the real stack, because they read the server's stored decisions, asks,
 * coverage and results. Each row turns the new page on for alice with `withIssuePage` through
 * the page's `phase`, seeds what it reads with the seeds of `e2e/issue-layout-seed.ts`, and
 * reads the page through `e2e/issue-page.ts`, `e2e/issue-page-g.ts`, `e2e/issue-page-i.ts`, the
 * typeface's `e2e/issue-page-typeface.ts` and this view's own `e2e/issue-page-j.ts`.
 *
 * The rows come from the checkpoint's `e2e/issue-layout.e2e.ts`, each under the title its
 * check names in the view's `verification.md` (c-rows).
 */

// c-three-things, as the architect reads R1 and R4, and as dispatch://INFRA-6968's design part
// 3.2 places them: the three sentences stand each after its label, and under them the two rows,
// "How it gets done" and "What you will be shown", each a control that turns its filter on.
// From 1024 px, where the Contents pane stands, they are its In short, beside the outline and
// beside each view that draws the Contents list; where no pane stands, at 390 px, they stand
// above the outline's or the view's first row - the Spec view's first group, above its first
// statement - and the Outline sheet holds none. Threads draws the Contents list nowhere, and so
// none. A spec with no summary draws the two rows alone, and an issue with no check draws the
// second row's one line. Partial on today's data: who wrote the sentences and when they were last
// read back wait on a read that holds them, so the head draws neither and this test never
// asserts an author.
// SLOW(>=2s): two seeded issues and twelve loads of the page, each read for its head and the
// page's own draw.
test("the three sentences stand with their labels in the Contents pane, and above the first row where no pane stands @phone", async ({
  browser,
}) => {
  // Twelve loads of the page, each read for its head and the page's own draw.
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
  /** The head `head` draws: the spec's own three sentences, each after its label, with no link
   *  in it. The sentences are the summary node's words, which the batched reference read names
   *  last of the page's reads, so the reading waits for them. */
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
  // The seed's six checks, by the state each stands in, in the order the page declares the
  // states: one failed, one with no result, one out of date, two passed (the one whose result
  // records no negative control is a pass like any other) and one the page cannot tell
  // (`seedWholeIssue`).
  const seededStates = [
    ["failed", 1],
    ["no-result", 1],
    ["older", 1],
    ["passed", 2],
    ["unmarked", 1],
  ] as const;

  await phase(browser, seedWholeIssue, async (page, seeded) => {
    /** The two rows under the sentences of `head`: each a button named by its label alone, the
     *  first drawing the Plan control's count and noun (`plan`), the second the number of the
     *  seed's checks and each state that holds a check, as its shape, count and word, adding up
     *  to the seed's checks. */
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

    // 1440 px, no view: in the Contents pane, at the left of the outline. The sentences are read
    // before the outline is waited for, so a slot that draws none fails on its own reading.
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    const pane = contentsPane(page).getByTestId("issue-three-things");
    await expectTheThree(pane, "in the Contents pane at 1440 px");
    // The rows count what the filter row counts: the Plan control's count, and the Verification
    // control's, which is the number of the seed's checks.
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

    // Who wrote the sentences and when they were last read back wait on a read that holds them,
    // and no issue holds either, so the head draws no author and no gap for them.
    expect(
      await rowAuthor(threeThings(page)).count(),
      "the head names an author, which the model does not hold"
    ).toBe(0);
    expect(
      await rowGaps(threeThings(page)).count(),
      "the head draws a gap that every issue has, which tells the reader nothing about this one"
    ).toBe(0);

    // A press on each row turns its filter on: Plan, then, from the page with no view on again,
    // Verification.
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

    // Under a view, at both widths. At 1440 px the pane stands beside each view that draws the
    // Contents list, In short in it, and no view draws the three a second time. At 390 px no pane
    // stands: the Spec view draws the three, and the two rows under them, as its first group,
    // above its first statement, and each other such view draws them above its header.
    for (const size of [DESKTOP, PHONE]) {
      await page.setViewportSize({ height: size.height, width: size.width });
      for (const preset of PRESET_ORDER) {
        if (preset === "conversation" || preset === "dashboard") continue;
        const where = `with the ${PRESET_NAMES[preset]} view at ${size.width} px`;
        // A view's body draws rows of its own shape - a group a statement under Verification, a
        // chart under Plan - so the page is waited for until it has stopped reading, which is what
        // says it has drawn everything it is going to.
        const traffic = watchApiRequests(page);
        await gotoIssue(page, presetPath(seeded.key, preset));
        if (preset === "spec") await expectIssuePageDrawn(page);
        await expectLoadSettled(traffic);
        const listed = preset !== "threads";
        const paned = listed && size.width >= 1024;
        expect(
          await contentsPane(page).count(),
          paned ? `no Contents pane is drawn ${where}` : `a Contents pane is drawn ${where}`
        ).toBe(paned ? 1 : 0);
        if (!listed) {
          expect(await threeThings(page).count(), `the three sentences are drawn ${where}`).toBe(0);
          expect(
            await page.locator("[data-brief-row]").count(),
            `the two rows are drawn ${where}`
          ).toBe(0);
          continue;
        }
        expect(
          await threeThings(page).count(),
          `the three sentences are drawn twice ${where}`
        ).toBe(1);
        const three = paned
          ? contentsPane(page).getByTestId("issue-three-things")
          : threeThings(page);
        await expectTheThree(three, where);
        await expectTheRows(three, where, plan);
        if (paned) continue;
        const head = await three.boundingBox();
        const lastRow = await briefRow(three, "verification").boundingBox();
        const below = await (preset === "spec"
          ? nodeRows(page).first()
          : page.locator("[data-view-header]").first()
        ).boundingBox();
        expect(
          head?.y ?? Number.POSITIVE_INFINITY,
          `the three sentences do not stand above the view's first row ${where}`
        ).toBeLessThan(below?.y ?? 0);
        expect(
          (lastRow?.y ?? Number.POSITIVE_INFINITY) + (lastRow?.height ?? 0),
          `the two rows do not stand above the view's first row ${where}`
        ).toBeLessThanOrEqual((below?.y ?? 0) + 1);
      }
    }

    // 390 px, no view: no pane stands, so the three stand above the outline's first row, and the
    // sheet the Outline control opens holds the Contents list and no In short.
    await page.setViewportSize({ height: PHONE.height, width: PHONE.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect
      .poll(() => nodeRows(page).count(), { message: "no row is drawn at 390 px" })
      .toBeGreaterThan(0);
    expect(await contentsPane(page).count(), "a Contents pane is drawn at 390 px").toBe(0);
    await expectTheThree(threeThings(page), "above the outline at 390 px");
    await expectTheRows(threeThings(page), "above the outline at 390 px", plan);
    const above = await briefRow(threeThings(page), "verification").boundingBox();
    const firstOutlineRow = await nodeRows(page).first().boundingBox();
    expect(
      (above?.y ?? Number.POSITIVE_INFINITY) + (above?.height ?? 0),
      "the two rows do not stand above the outline's first row at 390 px"
    ).toBeLessThanOrEqual((firstOutlineRow?.y ?? 0) + 1);
    await outlineControl(page).click();
    await expect(
      drawnContentsEntries(outlineSheet(page)).first(),
      "the Outline sheet holds no Contents list"
    ).toBeVisible();
    expect(
      await outlineSheet(page).getByTestId("issue-three-things").count(),
      "the Outline sheet holds In short at 390 px"
    ).toBe(0);
  });

  // A spec with no summary draws the two rows alone, and an issue with no check draws the second
  // row's one line: this issue holds no plan task either, which is the first row's.
  await phase(browser, seedNoSummary, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    // The rows wait on every read the tree is built from, which the spec's blocks are one of:
    // until they answer a row draws its label alone, so the reading waits for the lines.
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

// c-tree, the places that draw one line for a node: a Contents entry is the node's first line by
// R1's rule, cut at a word, never cut again mid-word by its box, and a line that is a whole
// sentence carries no ellipsis after its own full stop. The issue itself is no entry of the list:
// the header is the issue. The crumb half of the checkpoint's row reads the outline, and the
// outline's own rows read it.
// SLOW(>=2s): the whole seeded issue, its comments and asks read back, and the page's load.
test("a Contents entry draws a node's first line, cut at a word", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const asks = await listIssueAsks(seeded.key);
    const words = new Map<string, string>([
      ...(await listComments(seeded.key)).map((one) => [one.id, one.body] as const),
      ...asks.map((one) => [one.id, one.question] as const),
    ]);
    // The open question is the spec's `ask` block, so its entry is the block's node, whose words
    // the server indexed into the ask.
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
    // The open question is an entry once the issue read has answered, and the reader's own
    // thread only once the comments read has: the list is read whole after both.
    await expect(
      contentsPane(page).locator(`[data-contents-entry="${seeded.comments.threads[0]}"]`),
      "the reader's own thread is no entry of the list"
    ).toHaveCount(1);
    // Both entries the list waits on are drawn now, so one read of its rows is the list.
    const drawn = await entries.evaluateAll((rows) =>
      rows.map((row) => ({
        id: row.getAttribute("data-contents-entry") ?? "",
        line: (row.querySelector("[data-contents-line]")?.textContent ?? "").trim(),
      }))
    );
    // A line that is a whole sentence carries no ellipsis after its own full stop: "Thread 1
    // opens here.…" read as four dots.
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
      // The cut falls at a word end as `Intl.Segmenter`'s word granularity gives them (design
      // part 3.2, UAX #29), one a cut may end at (`wordCutEnds`): a mark the cut drops - a
      // separator, an opening bracket or quote - stands between it and the next word, so the
      // character after the cut need not be a space.
      expect(
        cut.length === first.length || wordCutEnds(first).includes(cut.length),
        `the entry ${entry.id} is cut inside a word, or after a mark the cut drops: "${entry.line}"`
      ).toBe(true);
    }
  });
});

// c-tree with R1, R14 and R16: a Contents entry is a plain line, and names each reference its
// words cite from the same names the page published as the node's row in the outline names it. A
// plain line holds no markup, so the entry writes another issue by its key alone, with no status
// mark and no title, where the row draws the issue's status mark and its key, its title in its
// accessible name. The entry writes the key once the page has named the issue, and the address as
// its author wrote it before, so it is read until it opens with the key. Its line may be cut at a
// word to its box, so it is read to the first words after the key.
// SLOW(>=2s): two seeded issues with their specs, a question on the child, and a load of the page
// read until the cited issue is named in both places.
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

// c-typeface, the typeface arriving late. The Contents list cuts each entry's first line at a word
// to the room its box leaves it, measuring the words on a canvas in the face the list is drawn in
// (`one-line.ts`), and `font-display: swap` (`styles.css`) draws a page's first frames in the
// fallback while the typeface's file is on its way. The page's first frame waits for the file, but
// only until 2 s after the navigation's start (`slots/first-frame.tsx`, design part 5): before
// then the Contents pane draws its box and no entry, and the view row draws no control, the
// Outline control that opens the sheet on a phone included; past it they draw in the fallback,
// and the typeface replaces it when its file arrives, when the list measures its words again and
// cuts each entry anew (the architect's ruling,
// dispatch://INFRA-6968/comment/bb279c52-6355-471d-9c3b-2e3e26af0822). This question is made of
// words the two faces draw at very different widths - at 14 px a "1" is 5 px in Inter and 8 px in
// the DejaVu fallback the browser suite's machines draw - so at the pane's width and at the
// sheet's the fallback's cut holds two words or more fewer than the typeface's: an entry cut in
// the fallback and not cut again would leave out words its box has room for in the typeface.
const FACE_MOVING_QUESTION =
  "Roll 1.1.11, 1.11.1, 11.1.1, 1.1.1, 11.11, 1.111, 111.1, 11.1.11 and 1.11.11 to the hosts first?";

/** How long after the navigation's start the page's first frame waits for the typeface at most,
 *  in ms of the page's `performance.now()`: `slots/first-frame.tsx`'s `TYPEFACE_BOUND_MS`. */
const TYPEFACE_BOUND_MS = 2_000;

// SLOW(>=2s): two readers load the page, the second with the typeface's file held past the 2 s
// bound while the page is watched for an entry or an Outline control, and the entry's cut is read
// in the fallback face and again as the typeface arrives.
test("while the typeface's file is held the Contents pane and a phone's Outline control draw nothing until 2 s after the navigation's start, then draw in the fallback face, and once the file arrives the entry is cut to its box in the typeface @phone", async ({
  browser,
}) => {
  // The list is in the pane at 1440 px, and on a phone in the Outline sheet.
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

    // A reader whose request for the file is held until the row lets it through. The page's root
    // and, from 1024 px, the pane's box stand while the file is held; the pane's entries, the
    // outline and the view row's controls draw once the face has arrived or 2 s have passed since
    // the navigation's start, whichever comes first (design part 5), so with the file held they
    // draw at the bound in the fallback face. A record kept from before the page's first script
    // holds each Contents entry or Outline control drawn while a face of the typeface was still on
    // its way, with the page's own clock (`performance.now()`, from the navigation's start) when
    // the observer saw it, which no read taken at one instant could. The observer runs once the
    // script that drew a mark has run, so the time it keeps is at or after the mark's own.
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
      await late.addInitScript((family: string) => {
        const early: { at: number; mark: string }[] = [];
        Object.defineProperty(window, "drawnBeforeTheFace", { value: early });
        const marks = "[data-contents-entry], [data-outline-control]";
        const arrived = () => {
          const faces = [...document.fonts].filter(
            (face) => face.family.replace(/["']/g, "") === family
          );
          return faces.length > 0 && faces.every((face) => face.status === "loaded");
        };
        new MutationObserver((records) => {
          if (arrived()) return;
          const at = performance.now();
          for (const { addedNodes } of records) {
            for (const added of addedNodes) {
              if (!(added instanceof Element)) continue;
              if (added.matches(marks) || added.querySelector(marks) !== null) {
                early.push({ at, mark: added.outerHTML.slice(0, 120) });
              }
            }
          }
        }).observe(document, { childList: true, subtree: true });
      }, TYPEFACE);
      // `commit`, because the page's load event waits on the held file.
      await late.goto(`/issues/${seeded.key}/conversation`, { waitUntil: "commit" });
      await expect(issuePage(late), "the page draws no [data-issue-page] root").toHaveCount(1);
      await expect
        .poll(() => typefaceStatuses(late), { message: `the ${TYPEFACE} file is not held` })
        .toEqual(["loading"]);
      expect(held, "no request for the typeface reached the hold").toBeGreaterThan(0);
      const entryOf = (list: Locator) => list.locator(`[data-contents-entry="${question.id}"]`);

      // Past the bound the page draws in the fallback face while the file is still held. The
      // entry, and on a phone the Outline control, draw only once 2 s have passed since the
      // navigation's start, so each is waited for by an assertion that polls.
      if (phone) {
        await expect(
          outlineControl(late),
          "the view row drew no Outline control in the fallback face while the typeface's file was held"
        ).toBeVisible();
        await outlineControl(late).click();
      } else {
        await expect(
          contentsPane(late),
          "the pane's box does not stand while the typeface's file is held"
        ).toBeVisible();
      }
      const fallback = entryOf(phone ? outlineSheet(late) : contentsPane(late));
      await expect(
        fallback,
        "the Contents list drew no entry for the question in the fallback face while the typeface's file was held"
      ).toBeVisible();
      await expect
        .poll(() => contentsLineFaults(fallback, FACE_MOVING_QUESTION), {
          message: "the entry's line is not cut to its box in the fallback face",
        })
        .toEqual([]);
      expect(
        await typefaceStatuses(late),
        `the ${TYPEFACE} face was no longer loading once the entry was read, so the read in the fallback face was not taken while its file was held`
      ).toEqual(["loading"]);
      if (phone) {
        await late.keyboard.press("Escape");
        await expect(outlineSheet(late), "Escape left the Outline sheet open").toHaveCount(0);
      }

      arrives.resolve();
      await expect
        .poll(() => typefaceStatuses(late), {
          message: `the ${TYPEFACE} face did not load once its file was let through`,
        })
        .toEqual(["loaded"]);
      if (phone) await outlineControl(late).click();
      const entry = entryOf(phone ? outlineSheet(late) : contentsPane(late));
      await expect(entry, "the Contents list does not list the question").toBeVisible();
      await expect
        .poll(() => contentsLineFaults(entry, FACE_MOVING_QUESTION), {
          message: `the entry's line is not cut to its box in ${TYPEFACE}`,
        })
        .toEqual([]);
      // Each mark the record holds was drawn while a face of the typeface was on its way. With the
      // file held past the bound it holds one at least, the entry or the Outline control, and none
      // of them may have been drawn before the bound.
      const early: { at: number; mark: string }[] = await late.evaluate(() =>
        Reflect.get(window, "drawnBeforeTheFace")
      );
      expect(
        early.length,
        "the record holds no Contents entry or Outline control drawn while a face of the typeface was still on its way"
      ).toBeGreaterThan(0);
      expect(
        early.filter(({ at }) => at < TYPEFACE_BOUND_MS),
        `the page drew a Contents entry or an Outline control before ${TYPEFACE_BOUND_MS} ms after the navigation's start, while a face of the typeface was still on its way`
      ).toEqual([]);
    } finally {
      arrives.resolve();
      await reader.close();
    }
  });
});

// Enter or a press on a Contents entry goes to its node in the outline and marks the entry.
// Focus branch draws that branch alone, then the whole outline again. Below 1024 px choosing an
// entry in the Outline sheet closes it, and in the sheet opened again Focus branch draws the
// chosen entry's branch alone, then the outline it stood on again. The reader's message is drawn
// in the outline but has no entry: no node was placed under it. Spec has a count, but
// Conversation does not.
// SLOW(>=2s): the whole seeded issue, two loads of the page, and eight moves of the focus and the
// toggle, each waited on until the outline redraws.
test("a Contents entry goes to its node, and Focus branch draws that branch alone @phone", async ({
  browser,
}) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const question = blockNodeId(specSlug, seeded.openQuestion.blockId);
    // The API call uses the same login as `phase`.
    const message = await createMessage(seeded.key, { body: "I have read the spec." });
    const statements = (await getIssueCoverage(seeded.key)).requirements ?? [];

    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    // The outline draws the tree read by read, and the issue read alone puts a child first:
    // the whole outline's first row is read once the page has stopped reading.
    const traffic = watchApiRequests(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    const entry = contentsPane(page).locator(`[data-contents-entry="${question}"]`);
    await expect
      .poll(() => entry.count(), {
        message: "the Contents list draws no entry for the open question",
      })
      .toBe(1);
    await expectIssuePageDrawn(page);
    await expect.poll(() => nodeRows(page).count()).toBeGreaterThan(0);
    await expectLoadSettled(traffic);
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
    // The rendered rows, by the levels the outline draws them at: the first, and each later
    // one that is not under it.
    const branch = async () => {
      const rows = (await drawnRows(page)).filter((row) => row.visible);
      const level = Number(rows[0]?.level ?? "");
      return {
        first: rows[0]?.id,
        outside: idsOf(rows.slice(1).filter((row) => !(Number(row.level ?? "") > level))),
      };
    };
    await focusBranch.click();
    await expect(focusBranch).toHaveAttribute("aria-pressed", "true");
    await expect
      .poll(branch, { message: "Focus branch did not draw the entry's branch alone" })
      .toEqual({ first: question, outside: [] });
    await focusBranch.click();
    await expect(focusBranch).toHaveAttribute("aria-pressed", "false");
    await expect
      .poll(async () => (await drawnRows(page)).find((row) => row.visible)?.id, {
        message: "Focus branch turned off did not draw the whole outline again",
      })
      .toBe(firstRow);

    // 390 px: the list is in the Outline sheet, and a choice there goes to the node and closes
    // the sheet (`useContentsChosen`).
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

    // The same choice by Enter, from the foot of the page, where the pointer's choice did not
    // leave the reader.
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

    // The sheet opened again after that choice, whose list is drawn anew with the focus gone
    // from the outline to the Outline control: Focus branch there draws the chosen entry's
    // branch alone, and turned off, the outline the choice left again, which is the whole
    // outline at every width (dispatch://INFRA-6968's design part 5.1).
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
    await expect(sheetBranch).toHaveAttribute("aria-pressed", "false");
    await sheetBranch.click();
    await expect(sheetBranch).toHaveAttribute("aria-pressed", "true");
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
    await expect(sheetBranch).toHaveAttribute("aria-pressed", "false");
    await expect(crumbs, "Focus branch turned off did not return to the parent").toHaveCount(
      parentDepth
    );
  });
});

// The Outline sheet draws a new list each time it opens. After a choice there, the reader moves
// in the outline into another entry, the thread they began, down to a reply in it, which is no
// entry, and opens the sheet again: the list marks that thread, rather than the entry the sheet
// last chose, and Focus branch there draws the thread's branch. The current mark stands on the
// entry of the row at the top of the content column (dispatch://INFRA-6968's design part 3.2),
// where it followed the focused row alone before, so the thread, which holds the focus's reply,
// is scrolled to the column's top before the sheet opens again.
// SLOW(>=2s): the whole seeded issue, a load of the page at 390 px, a choice in the Outline
// sheet, a move into a thread and two moves of the focus, each waited on until the outline
// redraws.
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

    // Into the reader's first thread, drawn open at every width, and with the right arrow down
    // to the first reply under it.
    await focusRow(page, thread);
    await page.keyboard.press("ArrowRight");
    await expect(nodeRow(page, reply), "the thread draws no reply").toHaveCount(1);
    await focusRow(page, reply);
    await scrollRowToTop(page, thread);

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
    await expect(sheetBranch).toHaveAttribute("aria-pressed", "false");
    await sheetBranch.click();
    await expect(sheetBranch).toHaveAttribute("aria-pressed", "true");
    await expect
      .poll(async () => (await drawnRows(page)).find((row) => row.visible)?.id, {
        message: "Focus branch in the reopened Outline sheet did not draw the thread's branch",
      })
      .toBe(thread);
  });
});

// Row (4)'s choice in the Outline sheet, by pointer and by Enter from the foot of the page,
// leaves the focused row below the sticky view row, not behind it. Where the row stands is the
// page's `scroll-padding-top` - the larger of the band's and the view row's heights - and the
// row's own placing (`useRowOnScreen`), both in this branch now, so this row, which skipped until
// they were, is one of c-rows' own.
// SLOW(>=2s): the whole seeded issue, a load of the page at 390 px, and two choices in the
// Outline sheet, each waited on until the focus lands and the page redraws.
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
    // The focused row's top less the sticky view row's bottom, once the move has been drawn:
    // -1 or more where the row stands below the view row.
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

    // The same choice by Enter, from the foot of the page, so the choice itself must bring the
    // row back on screen rather than find it where the pointer's choice left it.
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

/** The first sentence of the question row (5) asks of its own, which runs past the 100
 *  characters a one-line place cuts a node's first line at (R1), so a line that cut it as one
 *  would end it in an ellipsis. */
const LONG_QUESTION_FIRST =
  "Which of the old page's addresses - its tabs, its anchors and each query string a reader saved in a bookmark - must the new page still answer?";
/** What the question says after its first sentence, which no decision's line draws. */
const LONG_QUESTION_REST = "A link that stops answering loses its reader.";
/** The person's answer to that question, one sentence, so the quote is the whole of it. */
const LONG_ANSWER = "Each of them, the anchors as well.";
/** The words the row gives statement 7 once its decision ties it. */
const REWRITTEN_SEVENTH = "Requirement 7 of the redesign stands on a row of its own, as it did.";
/** The question the row asks in the spec, tied to statements 3 to 5: one sentence. */
const PERSON_QUESTION = "Which statements must the new page keep from the old one?";
/** The reader's answer to it, one sentence, so the quote is the whole of it. */
const PERSON_ANSWER = "Keep the three on addresses.";

// c-home. The Spec view's body (dispatch://INFRA-6968's design part 5.2): under each statement a
// decision shaped, one line for each such decision, in the model's order and in the words it came
// from (R5), drawn with the focus elsewhere and the pointer off the page; a statement only a
// replaced decision shaped, or none, says "No decision" at its end. The line of a decision that
// answers a question gives, after who decided, that question's first sentence, then the quote.
// The tester's F7 is read here too - the line links the decision, and `w` moves the focus to it -
// and F20: no text of the view is a raw address or a fence. Then the row asks a question of its
// own whose first sentence runs past 100 characters and ties statement 7, and answers it:
// statement 7's line draws that first sentence to its end, with no ellipsis. Once the row
// rewrites statement 7 after that tie, its line says "Changed since", and no other statement's
// does. Partial on today's data: a statement carries no `from` yet, so no statement hangs under
// an answered ask and the body draws one group with no heading; a criterion, an agent decision's
// level of uncertainty and its reason, and the versions of a view's query wait on reads of their
// own, so this row reads the live Spec view.
// SLOW(>=2s): the whole seeded issue, its decisions and answer read back, the pointer and the
// focus moved across the view, and two more loads after a question, a decision and a statement
// written, each waited on until it redraws.
test("a spec node shows the decisions that shaped it at every version", async ({ browser }) => {
  test.setTimeout(210_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const statement = (index: number) => blockNodeId(specSlug, requirementBlockId(index));
    const decisionNode = (index: number) => blockNodeId(specSlug, seeded.decisions[index] ?? "");
    // A person's decision is the answered ask itself.
    // The seed's answered question is an issue-level ask, which its second decision settles as an
    // agent's decision waiting for review (R9), drawn as the agent's. The row asks a question of
    // its own in the spec, tied to statements 3 to 5, which the reader answers, and the planner
    // marks that second decision replaced by it, so no line stands on the agent's record (R5).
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
    // The read orders its entries by time - an answer's, else the version a decision's words last
    // changed in, oldest first - and a statement's run is headed by the first of its ties in that
    // order (`shapedBy`). The planner rewrites the two decisions that also shaped statements 4 and
    // 5 once the reader has answered, so the reader's decision heads all three runs, while the
    // tree's order still names those two before it.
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
    // An agent's decision is quoted by its first block's line, as every one-line place cuts a
    // node's (`lineWords`): for a decision that is its own heading, never the heading run into
    // the paragraph under it.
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
    // A person's decision is drawn as theirs once the asks read has answered as well as the
    // decisions read, which go out together and answer in either order: one line under each of
    // the three statements its ties point to.
    const yours = (index: number) =>
      nodeRow(page, statement(index)).first().locator('[data-decision-line][data-said="you"]');
    for (const index of [3, 4, 5]) {
      await expect(
        yours(index),
        `statement ${index} does not draw one line for the person's decision`
      ).toHaveCount(1);
    }
    // Nothing is focused and nothing is hovered: the lines are drawn by the page itself.
    await focusThePage(page);

    // One line under each statement a decision shaped, with who decided and when; a statement a
    // second decision shaped draws a line for each. The person's decision answers a question, so
    // its line gives that question's first sentence after who decided, then the person's own
    // answer to its first sentence end, who answered, and a link to the whole answer: the row's
    // question is one sentence, so its first sentence is the whole of it. The agent's decision's
    // line quotes its own words. The lines are read again until every one of them holds what
    // follows: a line is drawn from the tree as well as from the decisions and asks reads, and a
    // quote or a question names a reference it cites by the names read, which the page sends
    // last. `toPass` keeps no expect timeout of its own, so it is given the one every other
    // assertion of the row waits under.
    const question = answered.ask.question;
    expect(question, "the seeded question is not one sentence").toMatch(/^[^.!?]+[.!?]$/u);
    await expect(async () => {
      const lines = await decisionLines(page);
      for (const index of [3, 4, 5]) {
        const mine = (lines[statement(index)] ?? []).filter((line) => line.said === "you");
        expect(
          mine,
          `statement ${index} does not draw one line for the person's decision`
        ).toHaveLength(1);
        expect(
          mine[0]?.text.startsWith(`${SPEC_WORDS.said_you} · ${question} · “${quote}”`),
          `statement ${index}'s line does not give who decided, the question its decision answers and the quote: "${mine[0]?.text}"`
        ).toBe(true);
        expect(mine[0]?.text).toContain("alice");
      }
      for (const index of [4, 5]) {
        expect(
          (lines[statement(index)] ?? []).length,
          `statement ${index} does not draw a line for the second decision that shaped it`
        ).toBeGreaterThanOrEqual(2);
      }
      for (const index of [1, 2]) {
        expect(
          (lines[statement(index)] ?? []).some(
            (line) =>
              line.said === "agent" &&
              line.text.startsWith(`${SPEC_WORDS.said_agent} · “${agentQuote}”`)
          ),
          `statement ${index} draws no line for the agent's decision`
        ).toBe(true);
      }
      // A replaced decision draws no line: the statement it shaped stands with none, as does a
      // statement no decision shaped (R35).
      expect(lines[statement(6)] ?? [], "the replaced decision draws a line").toEqual([]);
      expect(lines[statement(7)] ?? [], "a statement no decision shaped draws a line").toEqual([]);
    }).toPass({ timeout: expectTimeout });
    // "whole answer ›" opens the answered question in Decisions, where a decision is whole
    // (dispatch://INFRA-6968's design part 5.2, the architect's ruling point 5).
    await expect(
      yours(3).locator("a[data-spec-whole]"),
      "the person's decision's line carries no link to the whole answer in Decisions"
    ).toHaveAttribute("href", `/issues/${seeded.key}/decisions?ask=${personId}`);
    // Where other statements have a decision, one only a replaced decision shaped says so at its
    // end (design part 5.2).
    await expect(
      nodeRow(page, statement(6)).first().locator("[data-spec-no-decision]"),
      "a statement only a replaced decision shaped does not say No decision"
    ).toHaveText(SPEC_WORDS.no_decision);

    // Every statement of the query is a row of this body, and no decision and no issue is.
    const rows = await drawnRows(page);
    for (const requirement of seeded.requirements) {
      expect(
        rowOf(rows, blockNodeId(specSlug, requirement)),
        `the Spec view does not draw ${requirement}`
      ).toBeDefined();
    }
    expect(rowOf(rows, decisionNode(0)), "the Spec view draws a decision as a row").toBeUndefined();
    expect(rowOf(rows, seeded.key), "the Spec view draws the issue as a row").toBeUndefined();

    // F20: a reference is drawn by its name, never as its `dispatch://` address or a `:::`
    // fence of the stored source, in any text of the view, a hidden one too.
    const every = await body.evaluate((element) => element.textContent ?? "");
    expect(/dispatch:\/\/|:::/.test(every), "the Spec view draws a raw reference").toBe(false);

    // Nothing opens on hover: the pointer crosses every decision's line and the body's text is
    // the same. The text is taken once the page has stopped reading, so a read that lands late is
    // not read as a change the pointer made.
    await expectLoadSettled(traffic);
    const before = await body.innerText();
    // The page has stopped reading, so the lines drawn now are every line the view draws.
    for (const line of await issuePage(page).locator("[data-decision-line]").all()) {
      await line.hover();
    }
    expect(await body.innerText(), "the body changed under the pointer").toBe(before);

    // F7: with the focus on a statement, its decision's line is the link to the decision that
    // shaped it, in Decisions (the architect's ruling point 5), and `w` moves the focus to that
    // line, which then draws the whole answer.
    const shaped = nodeRow(page, statement(3)).first();
    await shaped.focus();
    await expect(
      yours(3).locator("a[data-spec-whole]"),
      "the focused statement's line does not link the decision that shaped it"
    ).toHaveAttribute("href", `/issues/${seeded.key}/decisions?ask=${personId}`);
    await page.keyboard.press("w");
    await expect(
      yours(3),
      "w did not move the focus to the line of the decision behind the statement"
    ).toBeFocused();
    // The focused line draws the person's whole answer character for character: under its first
    // sentence where the answer says more, and as that sentence where it is all the person wrote,
    // as the seeded answer is, so the line draws nothing twice (`spec-decided-by.ts`'s `whole`).
    await expect
      .poll(
        () =>
          yours(3).evaluate(
            (line) =>
              (
                line.querySelector("[data-spec-whole-answer]") ??
                line.querySelector("[data-spec-quote] [data-author-text]")
              )?.textContent ?? null
          ),
        { message: "the focused decision's line does not draw the person's whole answer" }
      )
      .toBe(answer);

    // `w` on a statement the person's answer shaped and an agent's decision informed as well
    // goes to its first line, the person's, though the tree's order names the agent's decision
    // first (`decisionBehind`): the person's decision heads the statement.
    const informed = nodeRow(page, statement(4)).first();
    await informed.focus();
    await expect(informed).toBeFocused();
    await page.keyboard.press("w");
    await expect(
      yours(4),
      "w on statement 4 does not reach the person's decision's line"
    ).toBeFocused();
    await expect(
      body.locator("[data-row-report]"),
      "w on statement 4 does not reach the person's decision's line"
    ).toHaveCount(0);

    // A question of the row's own in the spec, whose first sentence runs past the 100 characters
    // a one-line place cuts at, tying statement 7, which no decision shaped before, answered by
    // the reader: statement 7's line draws that first sentence to its end.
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
    /** The tie of the row's own decision to statement 7, as today's decisions read holds it. */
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
    const seventhLine = seventh.locator('[data-decision-line][data-said="you"]');
    await expect(
      seventhLine,
      "the row's own decision is not drawn as the reader's under statement 7"
    ).toHaveCount(1);
    await expect(
      seventhLine.locator("[data-spec-question]"),
      "statement 7's line does not draw its question's first sentence whole, with no ellipsis"
    ).toHaveText(LONG_QUESTION_FIRST);
    const seventhWords = ((await seventhLine.locator("[data-spec-line]").textContent()) ?? "")
      .replace(/\s+/g, " ")
      .trim();
    expect(
      seventhWords.startsWith(`${SPEC_WORDS.said_you} · ${LONG_QUESTION_FIRST} · “${LONG_ANSWER}”`),
      `statement 7's line does not give its question's first sentence, then the answer: "${seventhWords}"`
    ).toBe(true);
    /** The statements whose decision's line says "Changed since", in the order they are drawn. */
    const changedSince = () =>
      issuePage(page)
        .locator("[data-spec-statement] [data-decision-line] [data-spec-changed-since]")
        .evaluateAll((marks) =>
          marks.map(
            (mark) => mark.closest("[data-spec-statement]")?.getAttribute("data-node-id") ?? ""
          )
        );
    // The line above drew the decisions read's answer, which holds every tie and when each
    // statement last changed, so one reading now is what that answer says.
    expect(
      await changedSince(),
      "a statement says Changed since though none changed after its tie"
    ).toEqual([]);

    // Statement 7 rewritten after its tie: its line says "Changed since", and no other line does.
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

/** The words a press on a statement's words types there, which a reload reads back. */
const PRESSED_WORD = "Pressword";
/** The block id of the check the row writes with an empty `serves`. */
const LOOSE_CHECK_ID = "c-serves-nothing";

// c-presets' and c-chain's Spec halves (R4, R6, R9, R10, R17). Under Spec the rows are the spec's
// statements alone, in the order the coverage read gives them, and each hangs under the issue, so
// no row draws a parent line and no group a heading; the view's count is their number. A
// decision's chip, followed from the outline, opens the view on the statement it names. "No
// check" is a statement's mark and the legend's word, and never a gap beside the mark too. Enter
// on a statement, and a press on its words, put the caret in its words, in the editor staged in
// its row, and what is typed there reads back after a reload. A statement a check serves carries
// the number of its checks, as the coverage read counts them, at the right of its first line, a
// link that a press, or `f` and Enter, follows to the Verification view with the focus on that
// statement's row; a statement no check serves carries none. A check the row writes with no
// statement it serves stands under the issue in the Verification view with the gap that says
// so, and no seeded check carries a gap. A child's Spec view draws its own statements and none of
// its parent's: the tree reads the issue's own coverage alone (reading (e) of the plan).
// SLOW(>=2s): two seeded issues, the whole one and a parent with its child, eight loads of the
// page or more, two followed links, two statements edited and a check written, each waited on
// until the page redraws.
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

    // With no view on, `f` steps to the decision's first chip and Enter follows it. The page's
    // reads are watched from that load on, so the keys below wait until they have settled.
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

    // No check is the mark of exactly the statements no check serves, the header names it as a
    // state it counts (dispatch://INFRA-6968's design part 5.2), and no statement says it again
    // as a gap beside its mark.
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
      body.locator('[data-view-header] [data-spec-state-count="no_check"]'),
      "the header does not name no check"
    ).toContainText(sentenceCase(SPEC_WORDS.no_check));
    expect(
      await body.locator('[data-spec-statement] [data-gap-kind="no_check"]').count(),
      "the Spec filter says No check twice on one row"
    ).toBe(0);
    expect(await gapKinds(page), "a gap the Spec view draws names no kind").not.toContain("");
    // The view's own words, as row (7) reads them (reading (g)): an author's words are theirs.
    expect((await ownWords(body)).join(" "), "the Spec view reads proven").not.toMatch(/proven/i);

    // Enter on a statement puts the caret in its words, in the spec's editor staged in its row in
    // place of them, and Escape gives the row back. The landing the followed address makes once
    // the page's reads settle would take the focus from a row a script focused before them.
    await expectLoadSettled(followed);
    const third = nodeRow(page, statement(3)).first();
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

    // A press on a statement's words puts the caret in them too, and what is typed there is
    // stored: the statement's words drawn after a reload hold it. The press lands on the first
    // word, clear of a link or a chip, which a press follows instead, and of the statement's
    // number, which stands first on its first line beside the words (dispatch://INFRA-6968's
    // design part 5.2): on the first letter of the words' first text.
    const eighth = nodeRow(page, statement(8)).first();
    const firstLetter = await rowWords(eighth).evaluate((words) => {
      const walker = document.createTreeWalker(words, NodeFilter.SHOW_TEXT);
      let text = walker.nextNode();
      while (text !== null && (text.textContent ?? "").trim() === "") text = walker.nextNode();
      const box = words.getBoundingClientRect();
      if (text === null) return { x: 2, y: 12 };
      const at = (text.textContent ?? "").search(/\S/);
      const range = document.createRange();
      range.setStart(text, at);
      range.setEnd(text, at + 1);
      const letter = range.getBoundingClientRect();
      return { x: letter.left - box.left + 1, y: letter.top - box.top + letter.height / 2 };
    });
    await rowWords(eighth).click({ position: firstLetter });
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
    // The coverage read holds the statement's stored words, so the page is reloaded once they
    // hold the typed word, and draws them from that load.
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
    await expect(
      rowWords(nodeRow(page, statement(8)).first()),
      "the words typed in a statement do not read back after a reload"
    ).toContainText(PRESSED_WORD);
    await expectLoadSettled(reloaded);

    // Each statement a check serves carries the number of its checks, as the coverage read
    // counts them, at the right end of its first line, then those its child issues hold and those
    // that failed, each only where it holds one ("18 checks (17 in child issues) · 1 failed",
    // dispatch://INFRA-6968's design part 5.2); a statement no check serves carries none. The
    // issue's own check i serves statement i (`seedWholeIssue`), and its one failed check is
    // `seeded.checks.failed`.
    const failedServes = requirementBlockId(seeded.checks.all.indexOf(seeded.checks.failed) + 1);
    const ownServe = new Set(seeded.checks.all.map((_, at) => requirementBlockId(at + 1)));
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
            "the statements do not each carry the number of the checks that serve them and of those that failed, or none",
        }
      )
      .toEqual(
        Object.fromEntries(
          coverage.map((one) => {
            const children = one.checks - (ownServe.has(one.block_id) ? 1 : 0);
            const words =
              one.checks === 0
                ? ""
                : `${one.checks} ${one.checks === 1 ? VERIFICATION_WORDS.check_one : VERIFICATION_WORDS.check_many}` +
                  (children > 0 ? ` (${children} ${SPEC_WORDS.in_child_issues})` : "") +
                  (one.block_id === failedServes ? ` · 1 ${SPEC_WORDS.failed}` : "");
            return [blockNodeId(specSlug, one.block_id), words];
          })
        )
      );
    // The count stands with the state at the right end of the statement's first line, in one box
    // one line of the words tall, so the words' second line runs under it at the row's whole
    // width (design part 5.2): the box's top is the words' top, its right end the words' right
    // end, which is the row's, and its height at most the words' line.
    const misplaced = await body.locator("[data-spec-statement]").evaluateAll((rows) =>
      rows.flatMap((row) => {
        const count = row.querySelector("[data-spec-checks]");
        const standing = count?.closest("[data-spec-standing]")?.getBoundingClientRect();
        const words = row.querySelector<HTMLElement>("[data-node-words]");
        if (count === null || standing === undefined || words === null) return [];
        const box = words.getBoundingClientRect();
        const line = Number.parseFloat(getComputedStyle(words).lineHeight);
        const placed =
          Math.abs(standing.top - box.top) <= 1 &&
          Math.abs(standing.right - box.right) <= 1 &&
          standing.height <= line + 1;
        return placed
          ? []
          : [
              `${row.getAttribute("data-node-id")}: its count stands in a box from ${standing.left},${standing.top} to ${standing.right}, ${standing.height} px tall, its words from ${box.left},${box.top} to ${box.right} on lines of ${line} px`,
            ];
      })
    );
    expect(
      misplaced,
      "a statement's count of checks does not stand at the right end of its first line, one line tall"
    ).toEqual([]);

    // A press on the count, and `f` and Enter on it, open the Verification view with the focus
    // on the statement's row.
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
    await expect(keyedCount, "the Spec view drawn again draws no count of checks").toHaveCount(1);
    await expectLoadSettled(backToSpec);
    await keyedRow.focus();
    await expect(keyedRow).toBeFocused();
    // `f` steps through the row's links and controls in turn, so it is pressed until it reaches
    // the count, at most once for each of them.
    const stops = await keyedRow.locator("a[href], button").count();
    for (let step = 0; step < stops; step += 1) {
      await page.keyboard.press("f");
      // The keymap moves the focus inside its keydown listener (`useTreeKeymap.ts`'s
      // `tree-link`), which has run once the press resolves, so one read is where `f` left it.
      if (await keyedCount.evaluate((count) => count === document.activeElement)) break;
    }
    await expect(keyedCount, "f does not reach a statement's count of checks").toBeFocused();
    await page.keyboard.press("Enter");
    await followsCount(keyed, "f and Enter");

    // Every seeded check serves a statement, so the row writes one whose `serves` is empty, in a
    // new version of the Verification document. With Verification on it stands under the issue
    // with the gap that says it serves nothing, and no seeded check carries a gap.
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

/** The block id of the statement of 200 words the picture's row writes into the seeded spec,
 *  after a reference to one of the issue's children. */
const LONG_BLOCK_ID = "r-long";

// R4, R5 and R6 as dispatch://INFRA-6968's design part 5.2 draws the view. At 1440 px, from the
// top: the header, which counts the statements and each of the four states by its shape and its
// word; then the first group. The page's own words never say "Requirement" and are each a word
// of `page-words.ts` (R7, reading (g) of the plan). Each statement is a row at the column's whole
// width, its words wrapping under its number, its state and its checks at that width, so no
// column stands beside them. A statement of 200 words is drawn whole, every word of it, with no
// "more" control, while the focus is elsewhere; a statement's chips stand after its last word,
// and a link in its words is the words' colour, read on the long statement, whose words open on a
// child's reference: an issue's reference is a link in a row's words, where a block's or a
// document's is a chip in place (`RowText.tsx`). `t s` from the outline leaves the focus on a
// statement of the view, on screen, and once the page's reads have settled each move up the
// statements leaves the one it reaches below the view row that stays at the top. At 390 px each
// statement takes the column's whole width as well, and the page fits its viewport.
// SLOW(>=2s): the whole seeded issue and a statement of 200 words written into its spec, two loads
// of the page, the view's chord and the moves up its statements, each waited on until the page
// redraws.
test("the Spec view stands as the approved picture draws it @phone", async ({ browser }) => {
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
    const marks = body.locator("[data-view-header] [data-spec-state-count]");
    await page.setViewportSize({ height: size.height, width: size.width });
    await openPreset(page, seeded.key, "spec");
    await expect
      .poll(() => marks.count(), { message: `the Spec view's header counts no state at ${at}` })
      .toBe(4);
    await expectIssuePageDrawn(page);
    // The decisions' lines are drawn once the decisions read has answered.
    await expect
      .poll(() => body.locator("[data-decision-line] [data-spec-said]").count(), {
        message: `the Spec view draws no decision's line under its statements at ${at}`,
      })
      .toBeGreaterThan(0);

    // Each statement is a row at the column's whole width, and its words' box runs across the
    // row, inside the row's own 6 px and a pixel for rounding, so no column stands beside them.
    const narrowed = await body.evaluate((element) => {
      const column = element.getBoundingClientRect();
      return [...element.querySelectorAll("[data-spec-statement]")].flatMap((row) => {
        const box = row.getBoundingClientRect();
        const words = row.querySelector(":scope > [data-node-words]")?.getBoundingClientRect();
        const id = row.getAttribute("data-node-id") ?? "";
        const faults: string[] = [];
        if (Math.abs(box.width - column.width) > 1) {
          faults.push(`${id} is ${box.width} px wide in a column of ${column.width} px`);
        }
        if (words === undefined || words.left - box.left > 7 || box.right - words.right > 7) {
          faults.push(
            `${id}'s words stand from ${words?.left} to ${words?.right} px in a row from ${box.left} to ${box.right} px`
          );
        }
        return faults;
      });
    });
    expect(narrowed, `a statement does not take the column's whole width at ${at}`).toEqual([]);
    if (phone) {
      await assertPageFits(page);
      return;
    }

    // The chips name their targets once the batched read of names has answered, which is the
    // last of the page's reads.
    const cites = blockNodeId(specSlug, CITATION_BLOCK_ID);
    await expect
      .poll(
        async () => (await rowGroups(page)).find((row) => row.id === cites)?.chips.length ?? 0,
        {
          message: `${cites} on Spec at ${at} draws no chip`,
        }
      )
      .toBeGreaterThan(0);

    // From the top, by each box's top: the header, whose four states are each a shape and its
    // word, then the first group.
    const header = await marks.evaluateAll((all) =>
      all.map((mark) => ({
        shapes: mark.querySelectorAll("svg[data-glyph]").length,
        top: mark.getBoundingClientRect().top,
        word: (mark.querySelector("[data-page-chrome]")?.textContent ?? "").trim(),
      }))
    );
    expect(
      header.map((mark) => mark.word),
      `the header does not name the four states in order at ${at}`
    ).toEqual(
      [
        VERIFICATION_WORDS.states.met,
        VERIFICATION_WORDS.states.not_met,
        VERIFICATION_WORDS.states.unknown,
        SPEC_WORDS.no_check,
      ].map(sentenceCase)
    );
    expect(
      header.map((mark) => mark.shapes),
      `a state of the header draws no shape beside its word at ${at}`
    ).toEqual([1, 1, 1, 1]);
    const firstGroup = (await body.locator("[data-spec-group]").first().boundingBox())?.y;
    expect(
      firstGroup ?? Number.NaN,
      `the first group does not stand under the header at ${at}`
    ).toBeGreaterThan(Math.max(...header.map((mark) => mark.top)));

    // The page's own words: no "Requirement", and each a word the page declares.
    const words = (await ownWords(issuePage(page))).flatMap((text) => [...wordsIn(text)]);
    expect(words, `the page draws "Requirement" in its own words on Spec at ${at}`).not.toContain(
      "requirement"
    );
    expect(
      [...new Set(words.filter((word) => !DECLARED_WORDS.includes(word)))],
      `the page's own words on Spec at ${at} hold words the page does not declare`
    ).toEqual([]);

    // A statement's chips stand after its last word (`rowGroups`).
    const row = (await rowGroups(page)).find((one) => one.id === cites);
    for (const chip of row?.chips ?? []) {
      expect(
        chip.inWords,
        `${cites} on Spec at ${at} draws the chip "${chip.text}" on a line under its words`
      ).toBe(true);
    }
    // A link in a statement's words is the words' colour, read on the long statement's link to
    // the child it cites.
    const longId = blockNodeId(specSlug, LONG_BLOCK_ID);
    await expect
      .poll(
        async () => (await rowGroups(page)).find((one) => one.id === longId)?.links.length ?? 0,
        { message: `${longId} on Spec at ${at} draws no link in its words` }
      )
      .toBeGreaterThan(0);
    // The poll above saw the row's link drawn, so one read of its groups holds the link.
    const linked = (await rowGroups(page)).find((one) => one.id === longId);
    for (const link of linked?.links ?? []) {
      expect(
        link.color,
        `${longId} on Spec at ${at} draws a link in its words in another colour than the words'`
      ).toBe(link.words);
    }

    // The statement of 200 words is drawn whole, every word of it, with no "more" control, while
    // the focus is on no part of it: its words' box clips none of them and runs past six lines.
    const long = nodeRow(page, longId).first();
    expect(
      await long.evaluate((row) => row.contains(document.activeElement)),
      `the long statement holds the focus at ${at}, so its words are not read with the focus elsewhere`
    ).toBe(false);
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
    ).toBeGreaterThan(6 * 24);

    // From the outline, `t s` leaves the focus on a statement of the view's tree, on screen. The
    // page's reads are watched from this load on, for the moves up the statements below.
    const reads = watchApiRequests(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("s");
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
    // The poll above saw a statement take the focus, so one read names that statement.
    const focused = (await focusedNodeId(page)) ?? "";
    await expect
      .poll(() => onScreen(nodeRow(page, focused)), {
        message: "t s does not put the focus on a statement on screen",
      })
      .toBe(true);

    // R11: the focused row is never under what stays at the top of the screen, which is the view
    // row from 761 px under the header's band (dispatch://INFRA-6968's design part 3). Each move up
    // the statements scrolls the one it reaches into view, which must leave it below the view
    // row, not behind it. Found by the tester on a running build at 8caa4357, where each statement
    // the arrows moved up to stood with its top at the screen's edge and its first line under what
    // stayed there. The moves start once the page's reads have settled: a read that answered as
    // the first ArrowUp went down left the focus on the first statement, not on the one above the
    // last.
    await expectLoadSettled(reads);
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
      const below = await filterRow(page).boundingBox();
      const top = (await nodeRow(page, id).first().boundingBox())?.y ?? Number.NaN;
      expect(
        top,
        `the focused statement ${id} stands under the view row that stays at the top at ${at}`
      ).toBeGreaterThanOrEqual((below?.y ?? 0) + (below?.height ?? 0) - 1);
    }
  });
});

// c-reflow, on words the seeded issue does not carry. R17 binds the page a reader opens, not one
// seed's text: a requirement whose words name a file path holds a run of 108 characters with no
// space in it, which is longer than the card that draws it at every width this reads. Found by
// the tester on 2026-11-09 at 39649c0f269d, where the Spec preset's requirement list draws that
// run in a span that neither wraps it nor gives it its own line, and the whole page scrolls
// sideways: 884 px of page in a 390 px viewport, and 3,644 px in a 1,440 px one for a 300
// character run. The Spec view is read at the four widths R4 names, from 320 px to 1920 px: 320,
// 390, 1440 and 1920 px.
// SLOW(>=2s): four loads of the Spec view, one at each width, each measured once its statement
// is drawn.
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
      // The words are on the page before it is measured, so a fit read before the list draws
      // cannot pass for the fit of a page that holds them.
      await expect(
        page.getByText(UNBROKEN_PATH, { exact: false }).first(),
        `the Spec view draws none of the requirement's words at ${width} px`
      ).toBeVisible();
      await assertPageFits(page);
    }
  });
});

// The tester's finding at 2790ecda: a statement that cites a post of the issue that is gone keeps
// the page inside its viewport at 390 px. A reference with no name - a gone one, or one the read
// has not answered yet - reads as the words its author wrote, and a reference to a post is drawn
// as a chip, which does not wrap. At 2790ecda, after the merge of `main` that draws such a
// reference as written in place of its short form, the chip holds the whole address, a run of 65
// characters with no space, and the page scrolls sideways: on a large issue's copy at 390 x 844
// the page was 586 px wide, so the phone drew it zoomed out to 586 by 1269 px, and presses and
// the focused row's place were read against a screen the reader does not see. At 01679f81 the
// chip held the reference's short form, and the page fit.
// SLOW(>=2s): a seeded issue of sixty statements and two loads of the Spec view, at 390 and 320
// px, each measured once the statement is drawn.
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
  });
});

// R7 and R9: the Spec view opened at its own address while neither read its statements come
// from can be read - the spec's blocks and the coverage, which names each statement - draws the
// statements' line saying so and no row, and that line's Retry takes the focus: nothing else
// holds it on a fresh load, Tab from the tree never reaches the line, and the stage the page
// draws the view in gives a focus left on nothing to a failed read's Retry where the view draws
// no row (`slots/stage.tsx`'s `ViewStage`). With the coverage answered the view draws a row for
// each statement it names, and the stage gives the focus to the tab-stop row instead.
// SLOW(>=2s): a seeded issue and a load of the Spec view with two reads refused, waited on until
// the refused reads' line is drawn.
test("the Spec view opened at its address with its statements' reads refused puts the focus on their Retry", async ({
  browser,
}) => {
  await phase(browser, seedNoChildren, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    const refused = new Set([
      `/api/v1/artifacts/${seeded.specArtifactId}/blocks`,
      `/api/v1/issues/${seeded.key}/coverage`,
    ]);
    // Every read of the spec's blocks and of the coverage is refused, from the page's first load
    // on.
    await page.route(
      (url) => refused.has(url.pathname),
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

/** A full load of Settings, waited on until it is drawn, then a full load of `address`, as a
 *  reader who follows a link to it from another page loads it, watched from its start so the
 *  page going quiet can be waited on (`expectLoadSettled`). `what` names the address in the
 *  message of a Settings that is not drawn. */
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

/** The first answer the page gets to a read of `path`, taken from the page before the load that
 *  asks for it, so a load that is quicker is not missed. */
function readAnswered(page: Page, path: string): Promise<unknown> {
  const answered = page.waitForResponse((response) => new URL(response.url()).pathname === path);
  // A row that fails before it waits on this leaves it to end with the page.
  answered.catch(() => undefined);
  return answered;
}

/**
 * Fails unless the Spec view stands with no row drawn while the coverage and the spec's blocks
 * are held. The view's first rows draw only once every read of the tree has answered, those two
 * among them (design part 5, "The view row's counts, state by state"; `useFirstFrame`), so the
 * comment's row, whose own read is not held, is not drawn either. The view row's line stands, so
 * the page has drawn its first frame, and the comments' read has answered, so a view that drew
 * its rows from the reads that had answered would have drawn the comment's by now. The rows are
 * read once two reads a poll apart agree.
 */
async function expectNoRowWhileHeld(
  page: Page,
  rows: Locator,
  commentsAnswered: Promise<unknown>,
  what: string
): Promise<void> {
  await expect(
    page.locator("[data-issue-page] [data-filter-row]"),
    `${what}: the page draws no line of the view row while the coverage and the spec's blocks are held`
  ).toBeVisible();
  await commentsAnswered;
  const drawn = await settledValue(`${what}: the rows of the Spec view`, () => rows.count());
  expect(
    drawn,
    `${what}: the Spec view draws ${drawn} rows while the coverage and the spec's blocks are held`
  ).toBe(0);
}

// An address on the Spec view, loaded whole from another page as a reader who follows a link to
// it loads it, lands on the row it names with that row inside the viewport once the page has
// gone quiet: a statement, a comment the view draws, and a comment the issue holds none of. Each
// case is a full load of Settings, then a full load of the address, never a press or a move
// inside the app, so the view draws every row from an empty cache. The seeded spec's sixty
// statements stand well past one screen, so a row drawn after them can stand below it.
//
// A `#b-` fragment names the spec's own block, so it is the view's own address and not one
// beside it (`issue-address.ts`'s `namesSpecBlock`): the view lands on the statement itself and
// the stage takes no call. The last statement is read, which is not the tab stop and stands below
// the first screen.
//
// A comment of the issue is an address beside the view that the view draws a row for, after its
// statements. The statements come from the coverage read (`tree-drafts.ts`'s `addRequirements`),
// and from the spec's blocks read where it answers first, and the view draws no row before every
// read of the tree has answered (design part 5, "The view row's counts, state by state",
// `useFirstFrame`): with the coverage read and the spec's blocks read held, no row of the view
// is drawn, the comment's among them, though the comments read it comes from has answered. Once
// the reads are let go the statements and the comment's row are drawn together, the comment's row
// takes the focus and is on the screen. A page that draws no Spec view fails its first check, and
// a view that draws the comment's row with the reads held fails the check of the rows.
//
// A key during that load: with both reads held no row is drawn, and the reader presses End. The
// key is the reader's first act since they followed the address, so the view's landing does
// nothing (design part 3.3 and part 5.1, C1: after the reader's first scroll, wheel, touch or
// key the page does not move back to a row; `SpecFilterBody.tsx`'s tab stop): once the reads are
// let go the statements and the comment's row are drawn, and the focus is on the view's tab stop
// and not on the comment's row, which the address would have put it on.
//
// A comment id of the right shape that no comment of the issue has draws the outline's line for
// it in the view's place, with the focus on that line's heading, which stands in view.
// SLOW(>=2s): a seeded issue of sixty statements, then four loads of Settings, each waited on
// until it is drawn, and four of the Spec view, each waited on until the page goes quiet.
test("an address on the Spec view lands on a statement, on a comment it draws and on a comment the issue holds none of, each loaded from another page with the focused row in view", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedTallSpec, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    const spec = presetPath(seeded.key, "spec");
    const body = issuePage(page).locator("[data-spec-body]");
    const statements = body.locator("[data-spec-statement]");

    // The last statement, by its fragment.
    const last = seeded.requirements.at(-1) ?? "";
    const statement = body.locator(
      `[data-spec-statement][data-node-id="${blockNodeId(seeded.specSlug, last)}"]`
    );
    await expectLoadSettled(await fromSettings(page, `${spec}#b-${last}`));
    await expect(
      statements,
      "the last statement's fragment does not draw every statement of the spec"
    ).toHaveCount(seeded.requirements.length);
    await expect(
      statement,
      "the last statement's fragment leaves the focus off its row of the Spec view"
    ).toBeFocused();
    await expectOnScreen(statement, "the last statement's fragment");

    // A comment of the issue, with the coverage read and the spec's blocks read held: no row of
    // the view is drawn while they are, and once they answer the comment's row is drawn.
    const rows = body.locator("[data-node-row]");
    const comment = body.locator(`[data-node-row][data-node-id="${seeded.commentId}"]`);
    const heldPaths = new Set([
      `/api/v1/artifacts/${seeded.specArtifactId}/blocks`,
      `/api/v1/issues/${seeded.key}/coverage`,
    ]);
    const heldRead = (url: URL): boolean => heldPaths.has(url.pathname);
    const commentsPath = `/api/v1/issues/${seeded.key}/comments`;
    const held = Promise.withResolvers<void>();
    await page.route(heldRead, async (route) => {
      await held.promise;
      await route.continue();
    });
    const commentsAnswered = readAnswered(page, commentsPath);
    const traffic = await fromSettings(page, `${spec}?comment=${seeded.commentId}`);
    await expectNoRowWhileHeld(page, rows, commentsAnswered, "the comment's address");
    held.resolve();
    await expectLoadSettled(traffic);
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

    // A key during that load: End with no row drawn, the coverage read and the spec's blocks read
    // held until the key is pressed.
    const keyHeld = Promise.withResolvers<void>();
    await page.route(heldRead, async (route) => {
      await keyHeld.promise;
      await route.continue();
    });
    const keyAnswered = readAnswered(page, commentsPath);
    const keyTraffic = await fromSettings(page, `${spec}?comment=${seeded.commentId}`);
    await expectNoRowWhileHeld(page, rows, keyAnswered, "the comment's address, before End");
    await page.keyboard.press("End");
    keyHeld.resolve();
    await expectLoadSettled(keyTraffic);
    await expect(
      statements,
      "the comment's address, End pressed during the load, does not draw every statement of the spec once the coverage and the spec's blocks answer"
    ).toHaveCount(seeded.requirements.length);
    await expect(
      body.locator(TAB_STOP_ROW),
      "End pressed while the Spec view drew no row leaves the focus off the view's tab stop once the rows are drawn"
    ).toBeFocused();
    await expect(
      comment,
      "End pressed while the Spec view drew no row leaves the focus on the comment's row, which the reader's key ended the landing on"
    ).not.toBeFocused();
    await page.unroute(heldRead);

    // A comment the issue holds none of.
    expect(
      (await listComments(seeded.key)).map((one) => one.id),
      `a comment of the seeded issue has the id ${GONE_COMMENT}`
    ).not.toContain(GONE_COMMENT);
    const fallback = FALLBACK_LINES.comment(seeded.key);
    await expectLoadSettled(await fromSettings(page, `${spec}?comment=${GONE_COMMENT}`));
    const heading = await expectFallbackLine(page, fallback, body, "a gone comment under Spec");
    await expectOnScreen(heading, "a gone comment under Spec");
  });
});

// The tester's finding at cf7e601c: at 390 px, the row a key left the reader on stays on screen
// once the statements are drawn above it, as it does at 1440 px. At cf7e601c the view drew its
// rows as its reads answered, so the comment's row stood alone and the statements were drawn
// above it, and a hold that took a scroll it did not make as where the row stands left the row
// 38 906, 45 947 and 1 655 px below the screen's top in 8 of 12 loads (End, ArrowDown and a
// press). The view now draws no row before every read of the tree has answered, and then draws
// the statements and the comment's row together (design part 5, `useFirstFrame`), so no row
// stands with statements drawn above it afterwards. What a key pressed at 390 px while no row is
// drawn leaves is the focus: End and ArrowDown are each the reader's first act since they
// followed the address, which ends the landing (C1), so once the statements are drawn the focus
// is on the view's tab stop and the comment's row, which the address names, does not take it.
// SLOW(>=2s): a seeded issue of sixty statements, then two loads of Settings and two of the Spec
// view, each read once every statement is drawn.
test("at 390 px a key pressed while the Spec view draws no row leaves the focus on its tab stop once the statements are drawn, and not on the comment's row", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedTallSpec, async (page, seeded) => {
    await page.setViewportSize({ height: 844, width: 390 });
    const spec = presetPath(seeded.key, "spec");
    const body = issuePage(page).locator("[data-spec-body]");
    const statements = body.locator("[data-spec-statement]");
    const comment = body.locator(`[data-node-row][data-node-id="${seeded.commentId}"]`);
    const heldPaths = new Set([
      `/api/v1/artifacts/${seeded.specArtifactId}/blocks`,
      `/api/v1/issues/${seeded.key}/coverage`,
    ]);
    const heldRead = (url: URL): boolean => heldPaths.has(url.pathname);
    const rows = body.locator("[data-node-row]");
    for (const key of ["End", "ArrowDown"] as const) {
      const keyHeld = Promise.withResolvers<void>();
      await page.route(heldRead, async (route) => {
        await keyHeld.promise;
        await route.continue();
      });
      const commentsAnswered = readAnswered(page, `/api/v1/issues/${seeded.key}/comments`);
      await fromSettings(
        page,
        `${spec}?comment=${seeded.commentId}`,
        `the comment's address (for ${key})`
      );
      await expectNoRowWhileHeld(
        page,
        rows,
        commentsAnswered,
        `the comment's address, before ${key}`
      );
      await page.keyboard.press(key);
      keyHeld.resolve();
      await expect(
        statements,
        `the comment's address, ${key} pressed during the load, does not draw every statement of the spec once the coverage and the spec's blocks answer`
      ).toHaveCount(seeded.requirements.length);
      await expect(
        body.locator(TAB_STOP_ROW),
        `${key} pressed while the Spec view drew no row leaves the focus off the view's tab stop once the statements are drawn`
      ).toBeFocused();
      await expect(
        comment,
        `${key} pressed while the Spec view drew no row leaves the focus on the comment's row, which the reader's key ended the landing on`
      ).not.toBeFocused();
      await page.unroute(heldRead);
    }
  });
});

// The tester's finding at 1f2cdd53: a key that only scrolls the page keeps the reader's place. A
// key the Spec view's tree does not bind - Page Down, Space, Page Up - scrolls the page and leaves
// the focus on the statement it was pressed on, so it takes the reader nowhere, and nothing may
// move the page back to that statement after it. At 1f2cdd53 the view holds the focused item on
// screen after every key (`holdFocusedItem`), and the hold's first look brings the statement back
// as soon as the key has scrolled it away: at 1440 x 900 on a large issue's copy, Page Down moved
// the page 290 px where the outline moves it 732 px, Space moved it up 485 px, and Page Up moved
// it down 497 px. At b3934ff2, which holds nothing after a key, each key moved the page a screen
// its own way.
// SLOW(>=2s): a seeded issue of sixty statements and a long one, a load of the Spec view, and
// three keys, each read once the page has stopped moving.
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
    // A script's focus, which starts no hold of the reader's: the keys below are the reader's.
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

// The tester's finding at cf7e601c: a drag over a statement's words keeps what it selected on
// screen and keeps the reader's place. The drag selects words and opens no editor, and the
// statement takes the focus once the press is over, as a press does. At cf7e601c that focus
// places the statement by the page's rule, which puts a statement taller than the screen at its
// top, so the page jumps up and the selected words leave the screen: on a large issue's copy,
// 1693 px at 1440 x 900 for a statement 4144 px tall, and 4940 px at 390 x 844.
// SLOW(>=2s): a seeded issue of sixty statements and one of 600 words, a load of the Spec view, a
// turn of the wheel and a drag, each read once the page has stopped moving.
test("a drag over a Spec statement's words keeps the selection on screen and the reader's place", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seed = seedStatement(() => statementBlock(LONG_BLOCK_ID, longWords("long", 600)));
  await phase(browser, seed, async (page, seeded) => {
    const long = await openSpecStatement(page, seeded, LONG_BLOCK_ID);
    // A turn of the wheel, the reader's own act, stands the long statement's top 200 px above the
    // screen, with the rest of its 600 words on screen under what stays at the top.
    const { box, stuckBottom } = await wheelPastTop(page, long);
    expect(
      await long.evaluate((row) => row.contains(document.activeElement)),
      "the long statement holds the focus before the drag"
    ).toBe(false);
    // The drag runs along one line of the statement's words, 60 px under what stays at the top,
    // from a quarter of the row's width to two thirds of it, clear of a link or a chip at both
    // ends.
    const from = { x: box.left + box.width / 4, y: stuckBottom + 60 };
    const to = { x: box.left + (box.width * 2) / 3, y: stuckBottom + 60 };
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
    // What the press does, recorded for the failure to say where the selection went: each
    // mousedown, mouseup, click, selectstart and focus move with whether its default was
    // prevented, each change of the selection, and each change inside the statement's words.
    await recordTheDrag(long);
    await page.mouse.move(from.x, from.y);
    await page.mouse.down();
    await page.mouse.move(to.x, to.y, { steps: 8 });
    await page.mouse.up();
    // The statement takes the focus in a task after the press ends, and that focus is what places
    // it, so the page is read once the focus has come and the page has stopped moving.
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
    const drag = `: ${await theDrag(page)}`;
    expect(
      selection.editing,
      `the drag over the long statement's words opened its editor${drag}`
    ).toBe(false);
    expect(
      selection.collapsed,
      `the drag over the long statement's words kept no selection${drag}`
    ).toBe(false);
    expect(selection.text, `the drag selected no words of the long statement${drag}`).toMatch(
      /long\d+\s+long\d+/
    );
    expect(
      Math.abs(moved),
      `a drag over the long statement's words, its top above the screen, moves the page ${moved} px`
    ).toBeLessThanOrEqual(1);
    expect(
      selection.top >= stuckBottom && selection.bottom <= DESKTOP.height,
      `after the drag the selected words stand from ${selection.top} to ${selection.bottom} px, off the screen`
    ).toBe(true);
  });
});

// The tester's finding at cac836d5: a row the Spec view keeps that is no statement - a comment of
// the issue its address names - draws its text whole, as the outline draws that comment and as
// every node's text is drawn in every view. At cac836d5 the row is whole while it holds the focus
// and is cut at six lines behind "more" once the focus leaves it: on a large issue's copy a comment
// of 240 words stood 632 px tall with the focus and 195 px, behind "more · 183 words", after
// ArrowUp to the statement above it, where the outline draws it whole either way.
// SLOW(>=2s): a seeded issue of sixty statements and a comment of 240 words, a load of Settings
// and of the comment's address under Spec, and a key.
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
    await expectLoadSettled(traffic);
    const comment = body.locator(`[data-node-row][data-node-id="${seeded.longCommentId}"]`);
    await expect(
      comment,
      "the comment's address under Spec leaves the focus off the comment's row of the Spec view"
    ).toBeFocused();
    await expect(
      rowWords(comment),
      "the comment's row does not draw its last word while it holds the focus"
    ).toContainText("said240");
    // The row draws the focused look (`pageFocusedRow`) in the render that draws it with the
    // focus, so its going is the sign that the row has drawn itself again without the focus:
    // the DOM focus leaves it first, and a read taken then sees the row as it was drawn with it.
    const looksFocused = () =>
      comment.evaluate((row, look) => row.className.includes(look), pageFocusedRow);
    expect(await looksFocused(), "the comment's focused row does not look focused").toBe(true);
    // ArrowUp takes the focus to the row above the comment's, a statement of the view.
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
    // The words are read once two reads a poll apart agree, so a change that lands a frame after
    // the focused look goes is read, not the words as they stood for that frame.
    await settledScrollTop(page);
    const unfocused = await settledValue("the comment's words after the focus left them", () =>
      comment.evaluate((row) => {
        const words = row.querySelector("[data-node-words]");
        return {
          clipped: words === null ? null : words.scrollHeight - words.clientHeight,
          height: Math.round(words?.getBoundingClientRect().height ?? 0),
          last: (words?.textContent ?? "").includes("said240"),
        };
      })
    );
    expect(
      unfocused.clipped,
      "the comment's row draws no words once the focus has left it"
    ).not.toBeNull();
    expect(
      unfocused.last,
      "the comment's row does not draw its last word once the focus has left it"
    ).toBe(true);
    expect(
      unfocused.clipped,
      "the comment's words are clipped once the focus has left its row"
    ).toBeLessThanOrEqual(1);
  });
});

// The view row draws no control until the reads its counts come from have answered (design part
// 5, root R2 version 194). On a large issue those reads - the coverage, the decisions and the
// results - answered 5 to 7 s after the row was drawn; each filter control then grew by its count,
// and every control after it moved right: Decisions from x 442-519 to x 537-615, so a press meant
// for it opened Plan. Here those three reads are held from the page's load: the row stands as its
// line and holds no control at all, so none is there to press or to move, and once the reads are
// let go every filter control draws its count, at 1440 px and, as the one control and each item
// of its menu, at 390 px. Row A28 reads the frames in which the controls come and move.
// SLOW(>=2s): the whole issue, and two loads of the page, each with three reads held.
test("the view row draws no control while the reads its counts come from are held, and every filter control with its count once they are let go", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const countPaths = new Set(
      ["coverage", "decisions", "results"].map((read) => `/api/v1/issues/${seeded.key}/${read}`)
    );
    const countRead = (url: URL): boolean => countPaths.has(url.pathname);
    /** Holds every read the counts come from, from now until the call it hands back. */
    const holdCounts = async (): Promise<() => void> => {
      const held = Promise.withResolvers<void>();
      await page.route(countRead, async (route) => {
        await held.promise;
        await route.continue();
      });
      return () => held.resolve();
    };
    // The four filters. Threads is no filter: its count comes from the reader's unread threads,
    // which no held read answers, and it draws none at 0 (dispatch://INFRA-5704/spec#b-r-control).
    const filters = PRESET_ORDER.filter(
      (preset) => preset !== "conversation" && preset !== "dashboard" && preset !== "threads"
    );
    /** That the view row's line stands and holds no control at all, the Outline control, Filter
     *  and Keys included, once the page's typeface has loaded. */
    const expectNoControl = async (width: number): Promise<void> => {
      await expect
        .poll(() => typefaceStatuses(page), {
          message: `the ${TYPEFACE} face did not load at ${width} px`,
        })
        .toEqual(["loaded"]);
      await expect(
        page.locator("[data-issue-page] [data-filter-row]"),
        `the view row's line is not drawn at ${width} px while the counts' reads are held`
      ).toHaveCount(1);
      await expect(
        page.locator("[data-issue-page] [data-filter-row] :is(button, a, input)"),
        `the view row draws a control at ${width} px while the counts' reads are held`
      ).toHaveCount(0);
    };

    // At 1440 px: the row of seven.
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    const letGo = await holdCounts();
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectNoControl(DESKTOP.width);
    letGo();
    for (const preset of filters) {
      await expect(
        presetCount(page, preset),
        `${PRESET_NAMES[preset]} draws no count once the reads answer at 1440 px`
      ).toHaveText(/^\d+$/);
    }
    await expect(
      presetToggle(page, "decisions"),
      "the view row draws no Decisions control once the reads answer at 1440 px"
    ).toBeVisible();
    await page.unroute(countRead);

    // At 390 px: the one control, drawing Decisions, and each item of its menu.
    await page.setViewportSize({ height: PHONE.height, width: PHONE.width });
    const letGoPhone = await holdCounts();
    await gotoIssue(page, presetPath(seeded.key, "decisions"));
    await expectNoControl(PHONE.width);
    letGoPhone();
    await expect(
      presetChooser(page),
      "the view row draws no one control at 390 px once the reads answer"
    ).toBeVisible();
    await presetChooser(page).click();
    await expect(openMenu(page), "the one control opened no menu at 390 px").toHaveCount(1);
    for (const preset of filters) {
      await expect(
        openMenu(page).locator(`[data-preset-count="${preset}"]`),
        `the menu's ${PRESET_NAMES[preset]} draws no count once the reads answer at 390 px`
      ).toHaveText(/^\d+$/);
    }
    await page.unroute(countRead);
  });
});

// A link to an approval request on the spec, the Decisions view's address naming the request
// beside it (`?ask=`), opens the Spec view. The request is no node of the tree (`tree-drafts.ts`'s
// `addAsks`), so the Decisions view draws no row of it and the stage draws the outline in its
// place, whose landing reads the request (`issue/useItemLanding.ts`): it names the document it
// asks about and no block of it (`approval.artifact_id`), so the landing goes to the spec's
// address with the request marked (`address-target.ts`'s `landingPath`), `/spec?mark=<id>`. That
// address opens a document (`issue-address.ts`'s `documentItem`), so the stage draws the Spec view
// and not the outline (`slots/stage.tsx`), which draws its statements with the focus on the first,
// its tab stop, as the request is none of its rows. The request is answered first, so Details
// holds no card of it - it lists the issue's open asks and the asks anchored in the document
// (`margin/useMarginItems.ts`) - and stays closed: an open request is a card there, and the
// address that marks it opens Details on that card, which takes the focus to its Close
// (`margin/Margin.tsx`). Where the Spec view's slot draws nothing, as on `main` before the view
// was built, the address draws a blank stage, and this row fails on "the Spec view is not drawn
// at the approval request's address".
// SLOW(>=2s): a seeded issue with an approval request, a load of Settings and one of the link.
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
