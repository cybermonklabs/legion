/** @stack real
 *  How sure an agent was of a decision, as the Decisions view's row and the Spec view's cell
 *  draw it from the server's decisions read, which marks a decision unsure by the `uncertainty`
 *  its block carries. */

/*
 * Two rows, one for each place the new issue page draws a decision's doubt, each reading that
 * doubt's word and then the shape beside it (`NodeGlyph.tsx`'s `UnsureMark`): the Decisions
 * view's row (`RowMargin`) and the Spec view's cell (`SpecFilterBody.tsx`'s `DecisionCell`). Both
 * read the one issue `seedUnsureDecisions` writes, through the page's `phase` and the readers of
 * `e2e/issue-page-g.ts` and `e2e/issue-page-i.ts`, in `chromium` at 1440 px and in `iphone` at
 * the iPhone 13's own 390 px.
 */

import {
  CONTROL_LABELS,
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { createIssue, createProject, editArtifact, getArtifact, getIssueDecisions } from "./api";
import { asPlanner, PROJECT, pause } from "./issue-layout-seed-support";
import { requirementBlockId, specBlockRef, specDocument } from "./issue-layout-seed-text";
import { issuePage, phase } from "./issue-page";
import { DESKTOP, nodeRow } from "./issue-page-g";
import { openPreset } from "./issue-page-i";
import { IPHONE_13 } from "./issue-page-p";
import { expect, type Locator, test } from "./test";

/** The block ids of the seed's two decisions: the one the model marks unsure, and the one it
 *  marks nothing. */
const UNSURE_BLOCK = "d-unsure";
const PLAIN_BLOCK = "d-plain";

/** One decision of the seed by its node id, and the statement it shaped by the statement's. */
interface SeededDecision {
  readonly decision: string;
  readonly statement: string;
}

/** The issue both rows read. */
interface UnsureSeed {
  readonly key: string;
  /** The decision the model marks nothing, which shaped the second statement. */
  readonly plain: SeededDecision;
  /** The decision the model marks unsure, which shaped the first statement. */
  readonly unsure: SeededDecision;
}

/**
 * An issue whose spec holds two statements and two of the planner's decisions, each shaping one
 * statement by its block's `shaped` attribute, so each waits for review and the Spec view draws
 * a cell of its own beside each statement. The first decision carries `uncertainty="high"`, as an
 * agent marks its doubt, and the second carries no uncertainty, which is the boundary that draws
 * none. It returns once the decisions read holds both as written: the document service indexes a
 * decision's attributes a moment after the write answers.
 */
async function seedUnsureDecisions(): Promise<UnsureSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: specDocument({ openQuestion: false, requirements: 2, summary: false }),
    title: "An agent's doubt is drawn by a word and a shape",
  });
  const spec = issue.primary_artifact_id ?? "";
  const first = requirementBlockId(1);
  const second = requirementBlockId(2);
  const ref = (block: string) => specBlockRef(issue.key, block);
  const decision = (id: string, attributes: string, heading: string, shaped: string) =>
    `:::decision{#${id} shaped="${ref(shaped)}"${attributes}}\n### ${heading}\n\n` +
    `Shapes ${ref(shaped)}.\n:::`;
  const decisions = [
    decision(UNSURE_BLOCK, ' uncertainty="high"', "Read every property at every width", first),
    decision(PLAIN_BLOCK, "", "Give every requirement a row of its own", second),
  ];
  await editArtifact(
    spec,
    {
      ops: [
        { after: "end", markdown: `## Decisions\n\n${decisions.join("\n\n")}\n`, op: "insert" },
      ],
    },
    asPlanner
  );
  const wanted = JSON.stringify([
    { tie: [first], unsure: true, waiting: true },
    { tie: [second], unsure: false, waiting: true },
  ]);
  const deadline = Date.now() + 20_000;
  for (;;) {
    const entries = (await getIssueDecisions(issue.key)).entries ?? [];
    const read = (block: string) => {
      const entry = entries.find((one) => one.document?.block_id === block);
      return entry === undefined
        ? null
        : {
            tie: (entry.shaped ?? []).map((link) => link.to.block_id),
            unsure: entry.uncertainty === "high",
            waiting: entry.waiting_review,
          };
    };
    const held = JSON.stringify([read(UNSURE_BLOCK), read(PLAIN_BLOCK)]);
    if (held === wanted) break;
    if (Date.now() > deadline) {
      throw new Error(`${issue.key}'s decisions read never held both decisions: ${held}`);
    }
    await pause(100);
  }
  const slug = (await getArtifact(spec)).slug;
  return {
    key: issue.key,
    plain: { decision: blockNodeId(slug, PLAIN_BLOCK), statement: blockNodeId(slug, second) },
    unsure: { decision: blockNodeId(slug, UNSURE_BLOCK), statement: blockNodeId(slug, first) },
  };
}

/** The viewport each project reads in: the `iphone` project's own iPhone 13, 390 px wide, and
 *  every other project's 1440 px, which `phase` opens the page at. */
function projectViewport(): { readonly height: number; readonly width: number } {
  return test.info().project.name === "iphone" ? IPHONE_13 : DESKTOP;
}

/**
 * Fails unless `unsure`, the element that holds the page's word for a decision's doubt
 * (`[data-node-unsure]`), draws that word once and, beside it on its line, a shape of its own:
 * one image named by the same word, the doubt's own token (`GLYPH_TOKENS.unsure`), which the
 * screen draws; one outline that spans at least a quarter of the shape's 16-unit box both ways,
 * with a length and a painted stroke; and an outline no shape of another token on the page
 * draws. The word is read first, so a row whose seed or load failed fails on the word, and only a
 * page that draws the word with no shape fails on the shape. `where` names the width.
 */
async function expectUnsureMark(unsure: Locator, where: string): Promise<void> {
  await expect(unsure, `the doubt's word is not drawn once ${where}`).toHaveCount(1);
  await expect(unsure, `the doubt's word is not on screen ${where}`).toBeVisible();
  await expect(unsure).toHaveText(CONTROL_LABELS.unsure);
  const mark = unsure.getByRole("img", { exact: true, name: CONTROL_LABELS.unsure });
  await expect(mark, `the doubt's word stands with no shape beside it ${where}`).toHaveCount(1);
  await expect(mark, `the doubt's shape is not on screen ${where}`).toBeVisible();
  await expect(mark, `the doubt's shape is not its own token ${where}`).toHaveAttribute(
    "data-glyph",
    GLYPH_TOKENS.unsure
  );
  const drawn = await mark.evaluate((shape, word) => {
    const outlines = [...shape.querySelectorAll("path")];
    const outline = outlines[0];
    const geometry = outline instanceof SVGGeometryElement ? outline : null;
    const extent = geometry?.getBBox();
    const style = outline === undefined ? null : getComputedStyle(outline);
    const own = shape.getBoundingClientRect();
    // The word's own box: the text that says it inside the element that holds the doubt.
    const scope = shape.closest("[data-node-unsure]");
    const walker = scope === null ? null : document.createTreeWalker(scope, NodeFilter.SHOW_TEXT);
    let said: Node | null = walker?.nextNode() ?? null;
    while (said !== null && !(said.textContent ?? "").includes(word)) {
      said = walker?.nextNode() ?? null;
    }
    const range = document.createRange();
    if (said !== null) range.selectNodeContents(said);
    const words = said === null ? null : range.getBoundingClientRect();
    const d = outline?.getAttribute("d") ?? "";
    // Every shape of another token the page draws: a type's, an author's, a state's.
    const token = shape.getAttribute("data-glyph");
    const kinds = [...document.querySelectorAll("[data-issue-page] svg[data-glyph]")].filter(
      (other) => other.getAttribute("data-glyph") !== token
    );
    return {
      beside:
        words !== null &&
        own.top < words.bottom &&
        words.top < own.bottom &&
        (own.right <= words.left + 0.5 || words.right <= own.left + 0.5),
      compared: kinds.length,
      length: geometry?.getTotalLength() ?? 0,
      outlines: outlines.length,
      painted:
        style !== null &&
        style.stroke !== "none" &&
        Number.parseFloat(style.strokeWidth) > 0 &&
        !/^rgba\(.*,\s*0(?:\.0+)?\)$/u.test(style.stroke),
      shared: kinds.filter((other) => other.querySelector("path")?.getAttribute("d") === d).length,
      span: extent === undefined ? 0 : Math.min(extent.width, extent.height),
    };
  }, CONTROL_LABELS.unsure);
  const reading = `${where}: ${JSON.stringify(drawn)}`;
  expect(drawn.outlines, `the doubt's shape is not one outline ${reading}`).toBe(1);
  expect(drawn.span, `the doubt's shape is flat ${reading}`).toBeGreaterThanOrEqual(4);
  expect(drawn.length, `the doubt's shape has no length ${reading}`).toBeGreaterThan(0);
  expect(drawn.painted, `the doubt's shape paints no stroke ${reading}`).toBe(true);
  expect(drawn.beside, `the doubt's shape is not beside its word ${reading}`).toBe(true);
  expect(drawn.compared, `the page draws no shape of another token ${reading}`).toBeGreaterThan(0);
  expect(drawn.shared, `a shape of another token is the doubt's ${reading}`).toBe(0);
}

// c-author and c-decisions of the root Verification document, under root R9: an agent's decision
// draws its doubt by a word and a shape, never by colour alone. In the Decisions view the unsure
// decision's row says the page's word for that doubt and draws a shape of its own beside it, on
// the line of its state, after the page's middle dot that sets the doubt apart from how the
// decision stands. The decision the model marks nothing draws its state and neither the word nor
// the shape. `@phone`: below 761 px the row's margin is one small line under its words, which
// draws the tag, the author, the state and the doubt in a row.
// SLOW(>=2s): an issue seeded with two decisions and its decisions read polled until it holds
// both, then the Decisions view loaded and both rows read.
test("the Decisions view draws an unsure decision's own shape beside its word @phone", async ({
  browser,
}) => {
  await phase(browser, seedUnsureDecisions, async (page, seeded) => {
    const size = projectViewport();
    const where = `at ${size.width} px`;
    await page.setViewportSize(size);
    await openPreset(page, seeded.key, "decisions");
    const row = nodeRow(page, seeded.unsure.decision);
    await expect(row, `the unsure decision's row is not drawn once ${where}`).toHaveCount(1);
    const unsure = row.locator("[data-node-margin] [data-node-unsure]");
    await expectUnsureMark(unsure, where);
    // The line of how the decision stands, as a reader reads it: its state, the page's middle
    // dot, then the doubt. It is the nearest element that holds both the state and the doubt.
    const line = unsure.locator("xpath=ancestor::*[.//*[@data-node-state]][1]");
    await expect(line, `the doubt is not set apart from the state ${where}`).toHaveText(
      `${NODE_STATE_WORDS.decision.waiting_review} · ${CONTROL_LABELS.unsure}`,
      { useInnerText: true }
    );

    const plain = nodeRow(page, seeded.plain.decision);
    await expect(plain, `the plain decision's row is not drawn once ${where}`).toHaveCount(1);
    await expect(
      plain.locator("[data-node-margin] [data-node-state]"),
      `the plain decision draws no state ${where}`
    ).toBeVisible();
    await expect(
      plain.locator("[data-node-unsure]"),
      `the plain decision says it is unsure ${where}`
    ).toHaveCount(0);
    await expect(
      plain.getByRole("img", { exact: true, name: CONTROL_LABELS.unsure }),
      `the plain decision draws the doubt's shape ${where}`
    ).toHaveCount(0);
  });
});

// c-author and c-home of the root Verification document, under root R9 and R5: the Spec view's
// cell of the decision that shaped a statement says how sure its agent was by the word and the
// shape the Decisions view draws, the one drawing of that doubt, on the cell's line of where the
// decision came from. The cell of the decision the model marks nothing draws neither. `@phone`:
// below 901 px the cell stands over its statements rather than in a column beside them.
// SLOW(>=2s): an issue seeded with two decisions and its decisions read polled until it holds
// both, then the Spec view loaded and both cells read.
test("the Spec view's cell draws an unsure decision's own shape beside its word @phone", async ({
  browser,
}) => {
  await phase(browser, seedUnsureDecisions, async (page, seeded) => {
    const size = projectViewport();
    const where = `at ${size.width} px`;
    await page.setViewportSize(size);
    await openPreset(page, seeded.key, "spec");
    const cellOf = (statement: string) =>
      issuePage(page).locator(`[data-spec-cell][data-spec-statements~="${statement}"]`);
    const cell = cellOf(seeded.unsure.statement);
    await expect(cell, `the unsure decision's cell is not drawn once ${where}`).toHaveCount(1);
    await expect(cell, `the unsure decision's cell is not an agent's ${where}`).toHaveAttribute(
      "data-said",
      "agent"
    );
    await expectUnsureMark(cell.locator("[data-spec-source] [data-node-unsure]"), where);

    const plain = cellOf(seeded.plain.statement);
    await expect(plain, `the plain decision's cell is not drawn once ${where}`).toHaveCount(1);
    await expect(plain, `the plain decision's cell is not an agent's ${where}`).toHaveAttribute(
      "data-said",
      "agent"
    );
    await expect(
      plain.locator("[data-node-unsure]"),
      `the plain decision's cell says it is unsure ${where}`
    ).toHaveCount(0);
    await expect(
      plain.getByRole("img", { exact: true, name: CONTROL_LABELS.unsure }),
      `the plain decision's cell draws the doubt's shape ${where}`
    ).toHaveCount(0);
  });
});
