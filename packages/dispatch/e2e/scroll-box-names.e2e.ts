/** dispatch://INFRA-5614: every box that scrolls, and so can take the focus, has a fitting role
 *  and an accessible name, or is kept from taking the focus where its controls are reachable
 *  without it (R1).
 *
 *  Firefox makes a box that scrolls a Tab stop of its own, whether or not it holds controls
 *  (`e2e/playwright.config.ts`, the clause above the `firefox` project), so a reader on the
 *  keyboard lands on it, and a box with no role and no name is a stop nothing names. The first
 *  row finds every such box on each page of the review corpus by its computed style, at a desktop
 *  and a phone width, rather than by a list of sites. The second walks the Tab order over the wide
 *  blocks `styles.css` and the editor let scroll - a table holding a link, a code block and a
 *  Mermaid preview - in a document and in a node's words on the new issue page's outline, and over
 *  a code block in an ask block's footer. Both carry `@firefox`, and run in `chromium` too, which
 *  makes a stop only of a box that holds no focusable control and whose content runs past it: the
 *  sweep reads styles, which no engine changes, and a walk there meets a subset of the stops
 *  Firefox makes. `e2e/scroll-box-stops.ts` holds the readers. */
import { answerAsk, createIssue, createProject } from "./api";
import { documentEditor, indexedBlockAsk, openSpec } from "./editor";
import { expectTimeout } from "./expect-timeout";
import { expectIssuePageDrawn, expectOpeningLanded, unfoldEveryBranch } from "./issue-page-g";
import { listedRequests, scannedRoutes, waitForRouteSettled } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import {
  expectNoUnnamedScrollStop,
  sweepScrollBoxes,
  type TabStop,
  walkTabStops,
} from "./scroll-box-stops";
import { expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

/** The widths the sweep reads each page at: the review's desktop, and a phone, below the 768 px
 *  from which the shell draws its sidebar (`packages/dispatch/README.md`, "Projects"). */
const SWEEP_SIZES = [
  { height: 800, width: 1280 },
  { height: 844, width: 390 },
] as const;

// @firefox: the engine makes a box that scrolls a Tab stop of its own, holding controls or not.
// SLOW(>=2s): the review corpus seeded once, then every scanned page loaded, settled and swept at
// two widths.
test("on each page, every box that scrolls, found by computed style, has a name or no Tab stop @firefox", async ({
  browser,
}) => {
  // Measured at 118 s in Firefox in an issue pod of two cores, on the base build, which fails
  // only after the whole sweep: sixty loads, thirty pages at two widths, each settled for the
  // Inbox number's half second.
  test.setTimeout(600_000);
  const seed = await seedReviewRoutes({ boundMs: expectTimeout });
  await withAlice(browser, async (page) => {
    const refusals: string[] = [];
    // The widths at which the sweep found no box that scrolls and holds a control.
    const unread: number[] = [];
    for (const size of SWEEP_SIZES) {
      await page.setViewportSize(size);
      let holdingControl = 0;
      for (const route of scannedRoutes) {
        const where = `${route.name} at ${size.width}`;
        await page.goto(route.path(seed));
        await waitForRouteSettled(page, route, listedRequests(page));
        const sweep = await sweepScrollBoxes(page, where);
        console.log(
          `SCROLL-BOXES ${where}: found=${sweep.found} holding-control=${sweep.holdingControl} ` +
            `overflowing-empty=${sweep.overflowingEmpty} refused=${sweep.refused.length}`
        );
        holdingControl += sweep.holdingControl;
        refusals.push(...sweep.refused.map((refusal) => `${where}: ${refusal}`));
      }
      if (holdingControl === 0) unread.push(size.width);
    }
    // What makes the refusals below a reading of the pages at all: a sweep that read no style, or
    // a width at which the pages drew nothing, finds no box that holds a control, and refuses
    // none. Each width draws one on the corpus: the sidebar or a table's box.
    expect(
      unread,
      "widths at which the sweep found no box that scrolls and holds a control"
    ).toEqual([]);
    expect(
      refusals,
      `${refusals.length} box(es) that scroll and can take the focus with no fitting role or no name`
    ).toEqual([]);
  });
});

/** The table's columns: at 1280 px, each headed by one word no line breaks, far wider than a
 *  document's column or a node's words, as `seedWideNote` in `e2e/issue-page-g.ts` writes it. */
const COLUMNS = 16;

/** The link the table's first cell holds. */
const LINK = "https://example.com/one";

/** The first words of each note, which a reader finds it by. */
const TABLE_WORDS = "The table holds sixteen columns.";
const CODE_WORDS = "The command runs on one line.";
const DIAGRAM_WORDS = "The chain runs left to right.";

/** A line of code far wider than any box that draws it, about 340 characters: the note's, and
 *  another the answer note holds, so a locator of one never finds the other. */
const NOTE_COMMAND = `bun run e2e -- ${flags("note")}`;
const ANSWER_COMMAND = `bun run e2e -- ${flags("answer")}`;

/** Twenty-four flags named after `name`, joined by spaces. */
function flags(name: string): string {
  return Array.from({ length: 24 }, (_unused, at) => `--${name}-${at + 1}=value`).join(" ");
}

/**
 * A spec of three notes, each holding one wide block - a table of `COLUMNS` columns whose first
 * cell is a link, a code block of one long line, and a Mermaid chain of fourteen steps from left
 * to right - and a decision of two options. A note is a `callout` block, which the outline draws
 * as a row and a statement cannot be, since a `requirement` holds paragraphs alone; a row draws
 * its words whole under six lines (ruling 1), so each wide block stands in a note of its own. A
 * summary callout stands first, since the outline takes the spec's first callout for the issue's
 * summary and draws no row of it (`seedWideNote` in `e2e/issue-page-g.ts`).
 */
function wideSpec(): string {
  const line = (cells: readonly string[]) => `| ${cells.join(" | ")} |`;
  const columns = Array.from({ length: COLUMNS }, (_unused, at) => at + 1);
  const table = [
    line(columns.map((column) => `column${column}`)),
    line(columns.map(() => "---")),
    line(columns.map((column) => (column === 1 ? `[a link](${LINK})` : `value${column}`))),
  ].join("\n");
  const steps = Array.from(
    { length: 13 },
    (_unused, at) => `  step${at + 1}[Step ${at + 1}] --> step${at + 2}[Step ${at + 2}]`
  );
  const note = (id: string, body: string) => `:::callout{#${id} kind="note"}\n${body}\n:::`;
  return `${[
    note("summary", "What the issue is about, in a sentence."),
    note("n-table", `${TABLE_WORDS}\n\n${table}`),
    note("n-code", `${CODE_WORDS}\n\n\`\`\`text\n${NOTE_COMMAND}\n\`\`\``),
    note("n-diagram", `${DIAGRAM_WORDS}\n\n\`\`\`mermaid\ngraph LR\n${steps.join("\n")}\n\`\`\``),
    ':::ask{#decision urgency="med" multiple="false"}\nWhich one?\n\n- A\n- B\n:::',
  ].join("\n\n")}\n`;
}

/** Fails unless `box` is drawn, and its content runs past it (`runsPast`) or does not, read until
 *  it holds: a table or a diagram lays itself out after the page has drawn it. A box that scrolls
 *  and holds no control takes the focus only while its content runs past it, so one that cannot
 *  run past is a box no reader lands on. */
async function expectRunsPast(box: Locator, runsPast: boolean, what: string): Promise<void> {
  await expect(box, `${what} is not drawn`).toBeVisible();
  await expect
    .poll(
      () =>
        box.evaluate(
          (element) =>
            element.scrollWidth > element.clientWidth || element.scrollHeight > element.clientHeight
        ),
      { message: `${what}: its content ${runsPast ? "does not run" : "runs"} past its box` }
    )
    .toBe(runsPast);
}

/** How many presses a walk of one of these pages takes at most: past the stops any of them draws
 *  (about a hundred on the spec page), so a walk that ends there is one the page never ended. */
const WALK_BOUND = 400;

/** Walks the Tab order of `page`, and prints each stop that is a box that scrolls, for the run's
 *  log: the reading the assertion is made on. */
async function walk(page: Page, where: string): Promise<readonly TabStop[]> {
  const stops = await walkTabStops(page, { bound: WALK_BOUND });
  const scrolling = stops.filter((stop) => stop.scrollBox);
  console.log(
    `TAB-WALK ${where}: ${stops.length} stops, ${scrolling.length} that scroll: ` +
      scrolling
        .map((stop) => `${stop.description} (role ${stop.role}, name "${stop.name}")`)
        .join("; ")
  );
  return stops;
}

// @firefox: the engine makes a box that scrolls a Tab stop of its own, holding controls or not.
// SLOW(>=2s): an issue seeded with a decision answered, two page loads each waited on until its
// wide blocks have laid out, and a Tab walk of each.
test("a wide table holding a link, a wide code block and a wide Mermaid preview, in a document and in a node's words, and a wide code block in an ask footer, make no unnamed Tab stop @firefox", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: wideSpec(), title: "Wide blocks" });
  const decision = await indexedBlockAsk(issue.key, "decision");
  await answerAsk(decision.id, {
    expected_edited_at: null,
    selected: ["A"],
    text: `A, run as:\n\n\`\`\`text\n${ANSWER_COMMAND}\n\`\`\`\n`,
  });
  await withAlice(browser, async (page) => {
    await page.setViewportSize({ height: 800, width: 1280 });
    const walks: Record<string, readonly TabStop[]> = {};

    // The document: the spec, in the editor, with the decision's footer drawing the answer note
    // as markdown. The editor wraps every code block, the footer's included (`white-space:
    // pre-wrap` under its root's `word-wrap: break-word`, packages/proof-editor/src/lib.css), so
    // neither can run past its box, and that is what is asserted of each; a decision in a
    // comment's body draws its answer as plain words (`AttributeRecord` in
    // `web/src/features/doc/AskBlockCard.tsx`).
    await openSpec(page, issue.key, TABLE_WORDS);
    const editor = documentEditor(page);
    await expectRunsPast(
      editor.locator("table").filter({ has: page.locator(`a[href="${LINK}"]`) }),
      true,
      "the spec's table holding the link"
    );
    await expectRunsPast(
      editor.locator("pre").filter({ hasText: NOTE_COMMAND.slice(0, 40) }),
      false,
      "the spec's code block"
    );
    await expectRunsPast(
      editor.locator(".proof-mermaid-preview"),
      true,
      "the spec's Mermaid preview"
    );
    await expectRunsPast(
      editor
        .locator("[data-dispatch-ask-footer] .dispatch-markdown pre")
        .filter({ hasText: ANSWER_COMMAND.slice(0, 40) }),
      false,
      "the code block of the answer note in the decision's footer"
    );
    walks["the spec at 1280"] = await walk(page, "the spec at 1280");

    // A node's words: the new issue page's outline, which draws each note as a row, and whose
    // tree's keys reach a row's controls and its scrollers (`useOutOfTabOrder` in
    // `web/src/features/issue-page/RowText.tsx`).
    await page.goto(`/issues/${issue.key}/conversation?issue_page=new`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    const words = page.locator("[data-node-words]");
    const wordsTable = words.locator("table").filter({ has: page.locator(`a[href="${LINK}"]`) });
    // The outline folds to the frontier, and a note that arrives late may arrive folded.
    await expect
      .poll(
        async () => {
          await unfoldEveryBranch(page);
          return wordsTable.count();
        },
        { message: "the outline never drew the table in a note's words" }
      )
      .toBe(1);
    await expectRunsPast(wordsTable, true, "the table holding the link in a note's words");
    await expectRunsPast(
      words.locator("pre").filter({ hasText: NOTE_COMMAND.slice(0, 40) }),
      true,
      "the code block in a note's words"
    );
    // A diagram drawn in words is no wider than they are (`PREVIEW_STYLE` in
    // `web/src/features/refs/mermaid-diagrams.ts`), so its preview cannot run past its box.
    await expectRunsPast(
      words.locator(".dispatch-mermaid-preview"),
      false,
      "the Mermaid preview in a note's words"
    );
    walks["the outline at 1280"] = await walk(page, "the outline at 1280");

    expectNoUnnamedScrollStop(walks);
  });
});
