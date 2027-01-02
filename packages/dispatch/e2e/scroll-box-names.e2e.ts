import { answerAsk, createHandoff, createIssue, createProject } from "./api";
import { documentEditor, indexedBlockAsk, openSpec } from "./editor";
import { expectTimeout } from "./expect-timeout";
import { wideNoteTable } from "./issue-page-g";
import { historyPanel, openWholeHistory } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { conversationTurn } from "./reference-surfaces";
import { issueFileVideoRoute, scannedRoutes, waitForRouteDrawn } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import {
  expectNoUnnamedScrollStop,
  expectRunsPast,
  type ScrollBoxSweep,
  sweepScrollBoxes,
  type TabStop,
  walkTabStops,
} from "./scroll-box-stops";
import { expect, type Page, test } from "./test";
import { comment } from "./tree-arrivals";
import { withAlice } from "./users";

async function expandThread(page: Page, id: string): Promise<void> {
  await conversationTurn(page, "comment", id)
    .getByRole("button", { name: "Expand thread" })
    .click();
}

const SWEEP_SIZES = [
  { height: 800, width: 1280 },
  { height: 844, width: 390 },
] as const;

const SWEEP_PARTS = 4;

for (const size of SWEEP_SIZES) {
  for (let part = 0; part < SWEEP_PARTS; part += 1) {
    const routes = scannedRoutes.filter((_route, at) => at % SWEEP_PARTS === part);
    // SLOW(>=2s): the review corpus seeded once, then a quarter of the scanned pages loaded, drawn and swept
    test(`on each page at ${size.width} px wide, part ${part + 1} of ${SWEEP_PARTS}, every box that scrolls, found by computed style, has a name or no Tab stop @firefox`, async ({
      browser,
    }) => {
      test.setTimeout(600_000);
      const seed = await seedReviewRoutes({
        boundMs: expectTimeout,
        includeVideo: routes.includes(issueFileVideoRoute),
      });
      await withAlice(browser, async (page) => {
        const refusals: string[] = [];
        await page.setViewportSize(size);
        let holdingControl = 0;
        for (const route of routes) {
          const where = `${route.name} at ${size.width}`;
          await page.goto(route.path(seed));
          await waitForRouteDrawn(page, route);
          const sweep = await sweepScrollBoxes(page, where);
          logSweep(where, sweep);
          holdingControl += sweep.holdingControl;
          refusals.push(...sweep.refused.map((refusal) => `${where}: ${refusal}`));
        }
        expect(
          holdingControl,
          `boxes that scroll and hold a control the sweep found at ${size.width} px`
        ).toBeGreaterThan(0);
        expect(
          refusals,
          `${refusals.length} box(es) that scroll and can take the focus with no fitting role or no name, or are kept out of the tab order with no way to reach their content`
        ).toEqual([]);
      });
    });
  }
}

// SLOW(>=2s): an issue seeded with a comment, each of its conversations at two widths
test("on the pages of an issue's own words, every box that scrolls, found by computed style, has a name or no Tab stop @firefox", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  await withAlice(browser, async (page) => {
    const refusals: string[] = [];
    await createProject({ key: OWN_PROJECT, name: "Sweep" });
    const issue = await createIssue({ project: OWN_PROJECT, title: "Wide code in a comment" });
    const placed = await comment(
      issue.key,
      `dispatch://${issue.key}`,
      `${COMMENT_WORDS}\n\n\`\`\`text\n${COMMENT_COMMAND}\n\`\`\`\n`,
      false
    );
    const unreadWords: string[] = [];
    for (const size of SWEEP_SIZES) {
      await page.setViewportSize(size);
      for (const shown of conversationPages(issue.key, placed)) {
        const where = `${shown.name} at ${size.width}`;
        await page.goto(shown.address);
        if (shown.expands) await expandThread(page, placed);
        await expectRunsPast(
          page.locator(shown.words).locator("pre"),
          `${where}: the code block in the comment's words`,
          { axis: "either" }
        );
        const sweep = await sweepScrollBoxes(page, where);
        logSweep(where, sweep);
        if (sweep.stopsInWords === 0) unreadWords.push(where);
        refusals.push(...sweep.refused.map((refusal) => `${where}: ${refusal}`));
      }
    }
    expect(
      unreadWords,
      "pages at which the sweep found no box that scrolls, holds no control, runs past its box and is a Tab stop in a comment's words"
    ).toEqual([]);
    expect(
      refusals,
      `${refusals.length} box(es) that scroll and can take the focus with no fitting role or no name, or are kept out of the tab order with no way to reach their content`
    ).toEqual([]);
  });
});

const LINK = "https://example.com/one";

const TABLE_WORDS = "The table holds sixteen columns.";
const CODE_WORDS = "The command runs on one line.";
const DIAGRAM_WORDS = "The chain runs left to right.";

const NOTE_COMMAND = `bun run e2e -- ${flags("note")}`;
const ANSWER_COMMAND = `bun run e2e -- ${flags("answer")}`;

const COMMENT_WORDS = "The comment's command runs on one line.";
const COMMENT_COMMAND = `bun run e2e -- ${flags("comment")}`;

function flags(name: string): string {
  return Array.from({ length: 24 }, (_unused, at) => `--${name}-${at + 1}=value`).join(" ");
}

const DIAGRAM_STEPS = Array.from(
  { length: 13 },
  (_unused, at) => `  step${at + 1}[Step ${at + 1}] --> step${at + 2}[Step ${at + 2}]`
);

const WIDE_BLOCKS = [
  `${TABLE_WORDS}\n\n${wideNoteTable(`[a link](${LINK})`)}`,
  `${CODE_WORDS}\n\n\`\`\`text\n${NOTE_COMMAND}\n\`\`\``,
  `${DIAGRAM_WORDS}\n\n\`\`\`mermaid\ngraph LR\n${DIAGRAM_STEPS.join("\n")}\n\`\`\``,
] as const;

function wideSpec(): string {
  return `${[
    "What the issue is about, in a sentence.",
    ...WIDE_BLOCKS,
    ':::ask{#decision urgency="med" multiple="false"}\nWhich one?\n\n- A\n- B\n:::',
  ]
    .map((body, at) =>
      body.startsWith(":::") ? body : `:::callout{#n-${at} kind="note"}\n${body}\n:::`
    )
    .join("\n\n")}\n`;
}

const OWN_PROJECT = "SWEEP";

interface WordsPage {
  readonly name: string;
  readonly address: string;
  readonly expands: boolean;
  readonly words: string;
}

/** The two conversations of the issue page, each at the words of one comment. */
function conversationPages(issue: string, comment: string): readonly WordsPage[] {
  const conversation = `/issues/${issue}/conversation`;
  return [
    {
      address: `${conversation}?conversation=tree`,
      expands: false,
      name: "the tree of the Conversation",
      words: `[data-tree-row="comment/${comment}"] [data-tree-words]`,
    },
    {
      address: `${conversation}?conversation=today`,
      expands: true,
      name: "today's Conversation",
      words: `[data-turn="comment:${comment}"]`,
    },
  ];
}

function logSweep(where: string, sweep: ScrollBoxSweep): void {
  console.log(
    `SCROLL-BOXES ${where}: found=${sweep.found} holding-control=${sweep.holdingControl} ` +
      `overflowing-empty=${sweep.overflowingEmpty} stops-in-words=${sweep.stopsInWords} ` +
      `refused=${sweep.refused.length}`
  );
}

const WALK_BOUND = 400;

async function walk(
  page: Page,
  where: string,
  from: "the page's start" | "the focus" = "the page's start"
): Promise<readonly TabStop[]> {
  const stops = await walkTabStops(page, { bound: WALK_BOUND, from });
  const scrolling = stops.filter((stop) => stop.scrollBox);
  console.log(
    `TAB-WALK ${where}: ${stops.length} stops, ${scrolling.length} that scroll: ` +
      scrolling
        .map((stop) => `${stop.description} (role ${stop.role}, name "${stop.name}")`)
        .join("; ")
  );
  return stops;
}

// SLOW(>=2s): an issue seeded with a decision answered, two page loads each waited on until its
test("a wide table holding a link, a wide code block and a wide Mermaid preview, in a document and in a node's words, and a wide code block in an ask footer, make no unnamed Tab stop @firefox", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: wideSpec(), title: "Wide blocks" });
  const placed = await comment(
    issue.key,
    `dispatch://${issue.key}`,
    WIDE_BLOCKS.join("\n\n"),
    false
  );
  const decision = await indexedBlockAsk(issue.key, "decision");
  await answerAsk(decision.id, {
    expected_edited_at: null,
    selected: ["A"],
    text: `A, run as:\n\n\`\`\`text\n${ANSWER_COMMAND}\n\`\`\`\n`,
  });
  await withAlice(browser, async (page) => {
    await page.setViewportSize({ height: 800, width: 1280 });
    const walks: Record<string, readonly TabStop[]> = {};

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

    expectNoUnnamedScrollStop(walks);

    for (const shown of conversationPages(issue.key, placed)) {
      await page.goto(shown.address);
      if (shown.expands) await expandThread(page, placed);
      const words = page.locator(shown.words);
      await expectRunsPast(
        words.locator("table").filter({ has: page.locator(`a[href="${LINK}"]`) }),
        `${shown.name}: the table holding the link`,
        { axis: "either" }
      );
      await expectRunsPast(
        words.locator('pre[data-language="text"]'),
        `${shown.name}: the code block`,
        {
          axis: "either",
        }
      );
      await expectRunsPast(
        words.locator(".dispatch-mermaid-preview"),
        `${shown.name}: the Mermaid preview`,
        { axis: "either", runsPast: false }
      );
      const sweep = await sweepScrollBoxes(page, shown.name);
      logSweep(shown.name, sweep);
      expect(sweep.stopsInWords, `${shown.name}: boxes that scroll in the words`).toBeGreaterThan(
        0
      );
      expect(sweep.refused, `${shown.name}: boxes that scroll with no name`).toEqual([]);
    }
  });
});

const HANDOFF_FILES = Array.from(
  { length: 40 },
  (_unused, at) => `web/src/features/scroll-box-${at + 1}.ts`
);

function deepTrace(): object {
  let value: object = Array.from({ length: 120 }, (_unused, at) => `step ${at + 1} of the trace`);
  for (let level = 8; level >= 1; level -= 1) value = { [`level${level}`]: value };
  return value;
}

// SLOW(>=2s): an issue and its handoff written, the issue's history loaded at the handoff, and a
test("a handoff whose data runs past its box makes no unnamed Tab stop @firefox", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A handoff taller than its box" });
  await createHandoff(issue.key, "implement", {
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
    await page.goto(`/issues/${issue.key}/conversation`);
    await openWholeHistory(page);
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
