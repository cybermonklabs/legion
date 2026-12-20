/** Every box that scrolls, and so can take the focus, has a fitting role
 *  and an accessible name, or is kept from taking the focus where its content is reachable
 *  without it: through the controls it holds, or through the keys of the row it is in.
 *
 *  Firefox makes a box that scrolls a Tab stop of its own, whether or not it holds controls
 *  (`e2e/README.md`, "The Playwright configuration", the paragraph of `firefox`), so a reader on the
 *  keyboard lands on it, and a box with no role and no name is a stop nothing names. The first
 *  row finds every such box on each page of the review corpus by its computed style, at a desktop
 *  and a phone width, rather than by a list of sites, and on three pages of an issue it seeds
 *  itself, which draw a wide code block in a node's words that is a Tab stop (the corpus draws
 *  none): a comment in the Conversation, a note of the spec in the outline and the same note in
 *  the Spec view, each with the focus on its row. The second walks it over the wide
 *  blocks `styles.css` and the editor let scroll - a table holding a link, a code block and a
 *  Mermaid preview - in a document and in a node's words on the new issue page's outline, and over
 *  a code block in an ask block's footer. The third walks it over a handoff's data in the issue's
 *  history, whose boxes hold words alone and scroll once the data runs past their 16 rem. Each
 *  carries `@firefox`, and runs in `chromium` too, which makes a stop only of a box that holds no
 *  focusable control and whose content runs past it: the sweep reads styles, which no engine
 *  changes, and a walk there meets a subset of the stops Firefox makes. `e2e/scroll-box-stops.ts`
 *  holds the readers.
 *
 *  @stack real the rows seed an issue's comment, spec note, ask and handoff through the server and
 *  read the pages it serves, the review corpus among them. */
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  answerAsk,
  createComment,
  createHandoff,
  createIssue,
  createProject,
  getIssue,
} from "./api";
import { documentEditor, indexedBlockAsk, openSpec } from "./editor";
import { expectTimeout } from "./expect-timeout";
import {
  blockNode,
  expectIssuePageDrawn,
  expectOpeningLanded,
  focusRow,
  nodeRow,
  unfoldEveryBranch,
  wideNoteTable,
} from "./issue-page-g";
import { historyPanel } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { scannedRoutes, waitForRouteDrawn } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import {
  expectBoxIsNamedStop,
  expectNoUnnamedScrollStop,
  expectRunsPast,
  type ScrollBoxSweep,
  sweepScrollBoxes,
  type TabStop,
  walkTabStops,
} from "./scroll-box-stops";
import { expect, type Page, test } from "./test";
import { withAlice } from "./users";

/** The widths the sweep reads each page at: the review's desktop, and a phone, below the 768 px
 *  from which the shell draws its sidebar (`e2e/README.md`, "Projects"). */
const SWEEP_SIZES = [
  { height: 800, width: 1280 },
  { height: 844, width: 390 },
] as const;

// @firefox: the engine makes a box that scrolls a Tab stop of its own, holding controls or not.
// SLOW(>=2s): the review corpus seeded once, then every scanned page loaded, drawn and swept at
// two widths, then three pages of an issue of its own at the same two widths.
test("on each page, every box that scrolls, found by computed style, has a name or no Tab stop @firefox", async ({
  browser,
}) => {
  // Measured at 54 s in Firefox and 27 s in Chromium in a build pod of 8 CPUs running 4 workers,
  // where it took 99 s and 72 s while each page waited out the Inbox number's half second; it
  // took 118 s in Firefox in an issue pod of two cores then. The base build fails only after the
  // whole sweep: sixty loads, thirty pages at two widths; the issue's own pages add six loads.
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
        // The page as its row names it drawn, with no Markdown body still owed its formatting
        // (`waitForRouteDrawn`): the sweep reads boxes, their roles and their names, and what
        // `waitForRouteSettled` waits for after that, an artifact header's ring and the Inbox
        // number's half second of quiet, moves none of them.
        await waitForRouteDrawn(page, route);
        const sweep = await sweepScrollBoxes(page, where);
        logSweep(where, sweep);
        holdingControl += sweep.holdingControl;
        refusals.push(...sweep.refused.map((refusal) => `${where}: ${refusal}`));
      }
      if (holdingControl === 0) unread.push(size.width);
    }
    // The issue's own pages come after the corpus's, which is then read as it was seeded: the
    // issue is in a project of its own, so no key of the corpus changes either.
    const own = await seedOwnIssue();
    // The pages at which the sweep found no box that scrolls, holds no control, runs past its
    // box and is a Tab stop in a node's words.
    const unreadWords: string[] = [];
    for (const size of SWEEP_SIZES) {
      await page.setViewportSize(size);
      for (const ownPage of ownPages(own)) {
        const where = `${ownPage.name} at ${size.width}`;
        const sweep = await sweepOwnPage(page, ownPage, where);
        logSweep(where, sweep);
        if (sweep.stopsInWords === 0) unreadWords.push(where);
        refusals.push(...sweep.refused.map((refusal) => `${where}: ${refusal}`));
      }
    }
    // What makes the refusals below a reading of the pages at all: a sweep that read no style, or
    // a width at which the pages drew nothing, finds no box that holds a control, and refuses
    // none. Each width draws one on the corpus: the sidebar or a table's box.
    expect(
      unread,
      "widths at which the sweep found no box that scrolls and holds a control"
    ).toEqual([]);
    // Likewise for the issue's own pages: a page that drew its code block cut or kept out of the
    // tab order would be swept with no wide code block to name, and refuse none.
    expect(
      unreadWords,
      "pages at which the sweep found no box that scrolls, holds no control, runs past its box and is a Tab stop in a node's words"
    ).toEqual([]);
    expect(
      refusals,
      `${refusals.length} box(es) that scroll and can take the focus with no fitting role or no name, or are kept out of the tab order with no way to reach their content`
    ).toEqual([]);
  });
});

/** The link the table's first cell holds. */
const LINK = "https://example.com/one";

/** The first words of each note, which a reader finds it by. */
const TABLE_WORDS = "The table holds sixteen columns.";
const CODE_WORDS = "The command runs on one line.";
const DIAGRAM_WORDS = "The chain runs left to right.";

/** The block id of the spec note that holds the wide code block. */
const CODE_NOTE = "n-code";

/** A line of code far wider than any box that draws it, about 340 characters: the note's, and
 *  another the answer note holds, so a locator of one never finds the other. */
const NOTE_COMMAND = `bun run e2e -- ${flags("note")}`;
const ANSWER_COMMAND = `bun run e2e -- ${flags("answer")}`;

/** A comment's words, and the line of code under them, about 340 characters: its own flags, so a
 *  locator of the comment's block never finds the spec note's. */
const COMMENT_WORDS = "The comment's command runs on one line.";
const COMMENT_COMMAND = `bun run e2e -- ${flags("comment")}`;

/** Twenty-four flags named after `name`, joined by spaces. */
function flags(name: string): string {
  return Array.from({ length: 24 }, (_unused, at) => `--${name}-${at + 1}=value`).join(" ");
}

/**
 * A spec of three notes, each holding one wide block - a table of `WIDE_NOTE_COLUMNS` columns
 * whose first cell is a link (`wideNoteTable` in `e2e/issue-page-g.ts`; at 1280 px, each column
 * headed by one word no line breaks, far wider than a document's column or a node's words), a
 * code block of one long line, and a Mermaid chain of fourteen steps from left to right - and a
 * decision of two options. A note is a `callout` block, which the outline draws as a row and a
 * statement cannot be, since a `requirement` holds paragraphs alone; a row draws its words whole
 * under six lines (ruling 1), so each wide block stands in a note of its own. A summary callout
 * stands first, since the outline takes the spec's first callout for the issue's summary and
 * draws no row of it (`seedWideNote` in `e2e/issue-page-g.ts`).
 */
function wideSpec(): string {
  const steps = Array.from(
    { length: 13 },
    (_unused, at) => `  step${at + 1}[Step ${at + 1}] --> step${at + 2}[Step ${at + 2}]`
  );
  const note = (id: string, body: string) => `:::callout{#${id} kind="note"}\n${body}\n:::`;
  return `${[
    note("summary", "What the issue is about, in a sentence."),
    note("n-table", `${TABLE_WORDS}\n\n${wideNoteTable(`[a link](${LINK})`)}`),
    note(CODE_NOTE, `${CODE_WORDS}\n\n\`\`\`text\n${NOTE_COMMAND}\n\`\`\``),
    note("n-diagram", `${DIAGRAM_WORDS}\n\n\`\`\`mermaid\ngraph LR\n${steps.join("\n")}\n\`\`\``),
    ':::ask{#decision urgency="med" multiple="false"}\nWhich one?\n\n- A\n- B\n:::',
  ].join("\n\n")}\n`;
}

/** The project of the issue the sweep seeds for its own pages: neither of the review corpus's
 *  (`CORE`, `OPS`; `e2e/review-seed.ts`). */
const OWN_PROJECT = "SWEEP";

/** The issue the sweep draws its own pages from, and the nodes whose rows it focuses. */
interface OwnIssue {
  readonly issue: string;
  /** The comment's node id, which its row carries. */
  readonly comment: string;
  /** The spec note holding the code block, as a node id. */
  readonly note: string;
}

/** One page of the sweep that the review corpus does not draw. */
interface OwnPage {
  readonly name: string;
  /** Where the page is opened. */
  readonly address: string;
  /** The node whose row holds the focus. */
  readonly row: string;
  /** The line of code its words hold, which finds the block among the page's others. */
  readonly command: string;
  /** Whether the page is the Spec view, whose rows draw no body to wait for when one takes the
   *  focus. */
  readonly spec: boolean;
}

/**
 * An issue of its own, in a project of its own, whose Conversation holds a comment and whose spec
 * holds `wideSpec`'s notes: a comment whose body is a sentence and a fenced code block of one line
 * far wider than any box, and, in the spec, a note holding one too. The outline and the Spec view
 * (at the note's address) each draw the note as the words of a row (`[data-node-words]`), and the
 * new issue page keeps the wide blocks of the row that holds the focus in the tab order
 * (`useOutOfTabOrder` in `web/src/features/issue-page/RowText.tsx`), which is what the sweep
 * reads of them.
 */
async function seedOwnIssue(): Promise<OwnIssue> {
  await createProject({ key: OWN_PROJECT, name: "Sweep" });
  const issue = await createIssue({
    project: OWN_PROJECT,
    spec: wideSpec(),
    title: "Wide code blocks in a node's words",
  });
  const comment = await createComment(issue.key, {
    body: `${COMMENT_WORDS}\n\n\`\`\`text\n${COMMENT_COMMAND}\n\`\`\`\n`,
  });
  const spec = ((await getIssue(issue.key)).artifacts ?? []).find((artifact) => artifact.primary);
  expect(spec, `${issue.key} carries no spec`).toBeDefined();
  return {
    comment: comment.id,
    issue: issue.key,
    note: blockNode(spec?.slug ?? "", CODE_NOTE),
  };
}

/** The pages of the issue's own that the sweep reads: the Conversation with the focus on the row
 *  of the comment, the same address with the focus on the row of the spec note, and the Spec view
 *  at the note's address, which draws the note as a row beside its statements. */
function ownPages(own: OwnIssue): readonly OwnPage[] {
  const conversation = `/issues/${own.issue}/conversation?issue_page=new`;
  return [
    {
      address: conversation,
      command: COMMENT_COMMAND,
      name: "the Conversation with the focus on a comment",
      row: own.comment,
      spec: false,
    },
    {
      address: conversation,
      command: NOTE_COMMAND,
      name: "the outline with the focus on a spec note",
      row: own.note,
      spec: false,
    },
    {
      address: `${presetPath(own.issue, "spec")}?issue_page=new#b-${CODE_NOTE}`,
      command: NOTE_COMMAND,
      name: "the Spec view with the focus on a spec note",
      row: own.note,
      spec: true,
    },
  ];
}

/**
 * Opens the page, waits until the code block in `ownPage`'s row has laid out wider than its box,
 * puts the focus on that row, and sweeps the page: a row keeps its wide blocks in the tab order
 * only while it holds the focus. The Conversation draws the whole tree as rows; the Spec view
 * draws the note named by its address as a row of its own.
 */
async function sweepOwnPage(page: Page, ownPage: OwnPage, where: string): Promise<ScrollBoxSweep> {
  await page.goto(ownPage.address);
  await expectIssuePageDrawn(page);
  await expectOpeningLanded(page);
  const code = page
    .locator("[data-node-words] pre")
    .filter({ hasText: ownPage.command.slice(0, 40) });
  // The outline folds to the frontier, and a node that arrives late may arrive folded; the Spec
  // view folds nothing.
  await expect
    .poll(
      async () => {
        if (!ownPage.spec) await unfoldEveryBranch(page);
        return code.count();
      },
      { message: `${where}: the page never drew the code block in a node's words` }
    )
    .toBe(1);
  await expectRunsPast(code, `${where}: the code block in the words of the row`, {
    axis: "either",
  });
  if (ownPage.spec) {
    const row = nodeRow(page, ownPage.row).first();
    await row.focus();
    await expect(row, `${where}: the row of the note did not take the focus`).toBeFocused();
  } else {
    await focusRow(page, ownPage.row);
  }
  // The focused row keeps its wide block in the tab order, so the block this page is read for is
  // a Tab stop, and not another row's, which a row without the focus keeps out of it.
  await expect(code, `${where}: the code block of the focused row is no Tab stop`).toHaveAttribute(
    "tabindex",
    "0"
  );
  return sweepScrollBoxes(page, where);
}

/** Prints what the sweep found on `where`, for the run's log: the reading the assertions are made
 *  on. */
function logSweep(where: string, sweep: ScrollBoxSweep): void {
  console.log(
    `SCROLL-BOXES ${where}: found=${sweep.found} holding-control=${sweep.holdingControl} ` +
      `overflowing-empty=${sweep.overflowingEmpty} stops-in-words=${sweep.stopsInWords} ` +
      `refused=${sweep.refused.length}`
  );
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
// wide blocks have laid out, and a Tab walk of the document and of two rows of the outline.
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
      "the spec's table holding the link",
      { axis: "either" }
    );
    await expectRunsPast(
      editor.locator("pre").filter({ hasText: NOTE_COMMAND.slice(0, 40) }),
      "the spec's code block",
      { axis: "either", runsPast: false }
    );
    await expectRunsPast(editor.locator(".proof-mermaid-preview"), "the spec's Mermaid preview", {
      axis: "either",
    });
    await expectRunsPast(
      editor
        .locator("[data-dispatch-ask-footer] .dispatch-markdown pre")
        .filter({ hasText: ANSWER_COMMAND.slice(0, 40) }),
      "the code block of the answer note in the decision's footer",
      { axis: "either", runsPast: false }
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
    const wordsCode = words.locator("pre").filter({ hasText: NOTE_COMMAND.slice(0, 40) });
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
    await expectRunsPast(wordsTable, "the table holding the link in a note's words", {
      axis: "either",
    });
    await expectRunsPast(wordsCode, "the code block in a note's words", { axis: "either" });
    // A diagram drawn in words is no wider than they are (`PREVIEW_STYLE` in
    // `web/src/features/refs/mermaid-diagrams.ts`), so its preview cannot run past its box.
    await expectRunsPast(
      words.locator(".dispatch-mermaid-preview"),
      "the Mermaid preview in a note's words",
      { axis: "either", runsPast: false }
    );
    // A row keeps its wide blocks in the tab order only while it holds the focus,
    // and the rest of the outline is one Tab stop, so each wide block is walked from its own
    // row: the table's, then the code block's. Each is a stop of that walk, named for what it
    // scrolls. The diagram's note keeps none: its preview cannot run past its words (above).
    const spec = ((await getIssue(issue.key)).artifacts ?? []).find((artifact) => artifact.primary);
    expect(spec, `${issue.key} carries no spec`).toBeDefined();
    for (const [note, box, what] of [
      ["n-table", wordsTable, "the table holding the link in a note's words"],
      [CODE_NOTE, wordsCode, "the code block in a note's words"],
    ] as const) {
      await focusRow(page, blockNode(spec?.slug ?? "", note));
      const where = `the outline at 1280 from the row of ${what}`;
      const stops = await walk(page, where);
      walks[where] = stops;
      await expectBoxIsNamedStop(stops, box, what);
    }

    expectNoUnnamedScrollStop(walks);
  });
});

/** A list of paths a handoff's field holds: forty lines, taller than the 16 rem of the box a list
 *  at the top of a handoff's body is drawn in (`handoffBox` in
 *  `web/src/features/issue-page/HistoryHandoff.tsx`). */
const HANDOFF_FILES = Array.from(
  { length: 40 },
  (_unused, at) => `web/src/features/scroll-box-${at + 1}.ts`
);

/** A field's value nested past the eight levels a handoff draws as lists and keys
 *  (`HANDOFF_DATA_LEVELS` in `web/src/features/issue-page/HistoryHandoff.tsx`): eight objects of
 *  one key each around a list of 120 steps, which the ninth level draws as its JSON text in a box
 *  of its own (`handoffJsonBox`), wrapping into far more lines than that box's 16 rem. */
function deepTrace(): object {
  let value: object = Array.from({ length: 120 }, (_unused, at) => `step ${at + 1} of the trace`);
  for (let level = 8; level >= 1; level -= 1) value = { [`level${level}`]: value };
  return value;
}

// @firefox: the engine makes a box that scrolls a Tab stop of its own, holding controls or not.
// SLOW(>=2s): an issue and its handoff written, the issue's history loaded at the handoff, and a
// Tab walk of the page.
test("a handoff whose data runs past its box makes no unnamed Tab stop @firefox", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A handoff taller than its box" });
  const handoff = await createHandoff(issue.key, "implement", {
    schemaVersion: 1,
    phase: "implement",
    issue: issue.key,
    summary: "Every box of the data scrolls",
    files: HANDOFF_FILES,
    trace: deepTrace(),
  });
  await withAlice(browser, async (page) => {
    await withIssuePage(page.context(), "alice");
    await page.setViewportSize({ height: 800, width: 1280 });
    // A handoff's address opens Details at the issue's history with that handoff's fields open.
    await page.goto(`/issues/${issue.key}/handoffs/${handoff.id}`);
    // The box each list or object at the top of the body is drawn in, its field's `dd`'s one
    // child, and the box of the trace's JSON text inside the trace's.
    const files = historyPanel(page).locator('[data-handoff-field="files"] > dd > div');
    const trace = historyPanel(page).locator('[data-handoff-field="trace"] > dd > div');
    await expectRunsPast(files, "the box of the handoff's list of files", { axis: "y" });
    await expectRunsPast(trace, "the box of the handoff's nested trace", { axis: "y" });
    await expectRunsPast(trace.locator("pre"), "the JSON text of the trace past its 8 levels", {
      axis: "y",
    });

    expectNoUnnamedScrollStop({
      "the handoff in the history at 1280": await walk(page, "the handoff in the history at 1280"),
    });
  });
});
