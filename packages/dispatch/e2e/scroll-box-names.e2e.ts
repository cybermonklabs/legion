/** @stack real the rows seed an issue's comment, spec note, ask and handoff through the server and
 *  read the pages it serves, the review corpus among them. */
import type { Locator } from "@playwright/test";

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
  nodeRows,
  tree,
  unfoldEveryBranch,
  wideNoteTable,
} from "./issue-page-g";
import { focusInside } from "./issue-page-i";
import { historyPanel } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { issueFileVideoRoute, scannedRoutes, waitForRouteDrawn } from "./review-routes";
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

// SLOW(>=2s): an issue seeded with a comment, a spec note, an ask and a handoff, each page at two widths
test("on the pages of an issue's own words, every box that scrolls, found by computed style, has a name or no Tab stop @firefox", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  await withAlice(browser, async (page) => {
    const refusals: string[] = [];
    const own = await seedOwnIssue();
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

const LINK = "https://example.com/one";

const TABLE_WORDS = "The table holds sixteen columns.";
const CODE_WORDS = "The command runs on one line.";
const DIAGRAM_WORDS = "The chain runs left to right.";

const CODE_NOTE = "n-code";

const NOTE_COMMAND = `bun run e2e -- ${flags("note")}`;
const ANSWER_COMMAND = `bun run e2e -- ${flags("answer")}`;

const COMMENT_WORDS = "The comment's command runs on one line.";
const COMMENT_COMMAND = `bun run e2e -- ${flags("comment")}`;

function flags(name: string): string {
  return Array.from({ length: 24 }, (_unused, at) => `--${name}-${at + 1}=value`).join(" ");
}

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

const OWN_PROJECT = "SWEEP";

interface OwnIssue {
  readonly issue: string;
  readonly comment: string;
  readonly note: string;
}

interface OwnPage {
  readonly name: string;
  readonly address: string;
  readonly row: string;
  readonly command: string;
  readonly spec: boolean;
}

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

async function sweepOwnPage(page: Page, ownPage: OwnPage, where: string): Promise<ScrollBoxSweep> {
  await page.goto(ownPage.address);
  await expectIssuePageDrawn(page);
  await expectOpeningLanded(page);
  const code = page
    .locator("[data-node-words] pre")
    .filter({ hasText: ownPage.command.slice(0, 40) });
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
  await expect(code, `${where}: the code block of the focused row is no Tab stop`).toHaveAttribute(
    "tabindex",
    "0"
  );
  return sweepScrollBoxes(page, where);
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

function rowWithFocus(rows: Locator): Promise<number> {
  return rows.evaluateAll((all) => all.findIndex((row) => row.contains(document.activeElement)));
}

function heldStop(page: Page): Promise<string> {
  return page.evaluate(() => {
    const held = document.activeElement;
    const name = held?.getAttribute("aria-label") ?? held?.textContent ?? "";
    return `${held?.localName ?? "none"} "${name.trim().slice(0, 24)}"`;
  });
}

async function arrowToRow(page: Page, id: string, where: string, pressed: string[]): Promise<void> {
  const rows = nodeRows(page);
  const target = await rows.evaluateAll(
    (all, wanted) => all.findIndex((row) => row.getAttribute("data-node-id") === wanted),
    id
  );
  expect(target, `${where}: the outline draws no row ${id}`).not.toBe(-1);
  for (let left = await rows.count(); left > 0; left -= 1) {
    const at = await rowWithFocus(rows);
    if (at === -1 || at === target) break;
    const key = at < target ? "ArrowDown" : "ArrowUp";
    await page.keyboard.press(key);
    pressed.push(key);
  }
  await expect(
    nodeRow(page, id).first(),
    `${where}: the keys ${pressed.join(", ")} never brought the focus to the row`
  ).toBeFocused();
}

async function reachRowByKeys(page: Page, id: string, where: string): Promise<void> {
  const skip = page.getByRole("link", { exact: true, name: "Skip to content" });
  await skip.focus();
  await expect(skip, `${where}: Skip to content took no focus`).toBeFocused();
  const rows = nodeRows(page);
  const pressed: string[] = [];
  while (pressed.length < WALK_BOUND && (await rowWithFocus(rows)) === -1) {
    await page.keyboard.press("Tab");
    pressed.push("Tab");
  }
  await arrowToRow(page, id, where, pressed);
}

// SLOW(>=2s): an issue seeded with a decision answered, two page loads each waited on until its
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

    await openSpec(page, issue.key, TABLE_WORDS);
    const editor = documentEditor(page);
    await expectRunsPast(
      editor
        .locator("[data-markdown-table-scroll]")
        .filter({ has: page.locator(`a[href="${LINK}"]`) }),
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

    await page.goto(`/issues/${issue.key}/conversation?issue_page=new`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    const words = page.locator("[data-node-words]");
    const wordsTable = words
      .locator("[data-markdown-table-scroll]")
      .filter({ has: page.locator(`a[href="${LINK}"]`) });
    const wordsCode = words.locator("pre").filter({ hasText: NOTE_COMMAND.slice(0, 40) });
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
    await expectRunsPast(
      words.locator(".dispatch-mermaid-preview"),
      "the Mermaid preview in a note's words",
      { axis: "either", runsPast: false }
    );
    const spec = ((await getIssue(issue.key)).artifacts ?? []).find((artifact) => artifact.primary);
    expect(spec, `${issue.key} carries no spec`).toBeDefined();
    for (const [note, box, what] of [
      ["n-table", wordsTable, "the table holding the link in a note's words"],
      [CODE_NOTE, wordsCode, "the code block in a note's words"],
    ] as const) {
      const where = `the outline at 1280 from the row of ${what}, reached by Tab and the arrow keys`;
      await reachRowByKeys(page, blockNode(spec?.slug ?? "", note), where);
      const stops = await walk(page, where, "the focus");
      walks[where] = stops;
      await expectBoxIsNamedStop(stops, box, what);
    }

    const codeRow = blockNode(spec?.slug ?? "", CODE_NOTE);
    const back = "the outline at 1280, Tab out of it from the code block and Shift+Tab back";
    await reachRowByKeys(page, codeRow, back);
    await page.keyboard.press("Tab");
    await expect(wordsCode, `${back}: Tab from the code note's row`).toBeFocused();
    const outline = tree(page);
    const rows = nodeRows(page);
    let leftFrom = -1;
    const stops: string[] = [];
    for (let pressed = 0; pressed < WALK_BOUND && (await focusInside(outline)); pressed += 1) {
      leftFrom = await rowWithFocus(rows);
      stops.push(await heldStop(page));
      await page.keyboard.press("Tab");
    }
    console.log(`TAB-OUT ${back}: ${stops.join(", ")}`);
    expect(await focusInside(outline), `${back}: Tab never left the outline`).toBe(false);
    expect(
      await rows.evaluateAll((all, at) => all[at]?.getAttribute("data-node-id") ?? null, leftFrom),
      `${back}: Tab left the outline from a row other than the code note's, so a stop of a row below it took the focus; the stops were ${stops.join(", ")}`
    ).toBe(codeRow);
    await page.keyboard.press("Shift+Tab");
    await expect(
      nodeRow(page, codeRow).first(),
      `${back}: Shift+Tab went back into the outline elsewhere than the row Tab left it from, to ${await heldStop(page)}`
    ).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(
      wordsCode,
      `${back}: Tab from the code note's row, reached again by Shift+Tab`
    ).toBeFocused();

    expectNoUnnamedScrollStop(walks);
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
    await page.goto(`/issues/${issue.key}/handoffs/${handoff.id}`);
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
