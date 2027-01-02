/** @stack real live document edits with the server's anchor state read back */

import type { Comment } from "@legion/contracts";
import type { Browser, Locator, Page } from "@playwright/test";

import {
  createComment,
  createIssue,
  createProject,
  editArtifact,
  getArtifactBlocks,
  getArtifactText,
  getAsk,
  getComment,
  listComments,
  listIssueAsks,
  patchIssue,
} from "./api";
import {
  actionBar,
  barAction,
  composer,
  deleteEditorText,
  documentEditor,
  dragAcrossCells,
  marginCard,
  markSpan,
  markTexts,
  openSpec,
  placeCaret,
  selectEditorText,
} from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

const PROBE = { intervals: [50, 50, 100, 200, 500] };

// SLOW(>=2s): one document editor, a comment anchored to a block, a reword and a deletion -
test("a block-anchored comment remains with its block through a reword and quote deletion", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Introduction.\n\nTarget passage.\n",
    title: "Block anchored review",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("Target passage.");

    await selectEditorText(page, "Target passage");
    await barAction(page, "Comment");
    const composer = page.getByRole("form", { name: "Comment composer" });
    await composer.getByLabel("Comment").fill("Keep this precise.");
    await composer.getByRole("button", { exact: true, name: "Send" }).click();
    let comment: Comment | undefined;
    await expect
      .poll(async () => {
        const comments = await listComments(issue.key, issue.primary_artifact_id);
        comment = comments.find((candidate) => candidate.body === "Keep this precise.");
        return comment;
      }, PROBE)
      .toMatchObject({ anchor: { block_id: expect.any(String), orphaned: false } });
    if (comment === undefined || comment.anchor === null || comment.anchor.block_id === null) {
      throw new Error("The saved comment does not have a block anchor.");
    }
    const commentId = comment.id;
    const anchoredBlock = comment.anchor.block_id;

    const gutter = page.getByRole("button", { name: "1 references on block" });
    await expect(gutter).toBeVisible();
    await gutter.click();
    await expect(page.getByText("References for this block")).toBeVisible();
    await selectEditorText(page, "Target");
    await page.keyboard.type("Reworded");
    await expect(documentEditor(page)).toContainText("Reworded passage");
    await expect
      .poll(async () => {
        const comments = await listComments(issue.key, issue.primary_artifact_id);
        return comments.find((candidate) => candidate.id === commentId)?.anchor;
      }, PROBE)
      .toMatchObject({ block_id: anchoredBlock, orphaned: false, quote: "Reworded passage" });

    await deleteEditorText(page, "Reworded passage");
    await expect
      .poll(async () => {
        const comments = await listComments(issue.key, issue.primary_artifact_id);
        return comments.find((candidate) => candidate.id === commentId)?.anchor;
      }, PROBE)
      .toMatchObject({ block_id: anchoredBlock, orphaned: true });
  } finally {
    await alice.close();
  }
});

const NUMBERED = [
  { block: "p", quote: "A plain paragraph", text: "A plain paragraph of words." },
  {
    block: ".proof-code-block",
    quote: "const lantern",
    text: "```js\nconst lantern = 1;\nconst other = 2;\n```",
  },
  {
    block: ".proof-code-block",
    quote: "Reader",
    text: "```mermaid\ngraph TD\n  Reader --> Writer\n```",
  },
  {
    block: "table",
    quote: "Colour",
    text: "| Colour | Use |\n| --- | --- |\n| Blue | Practice |",
  },
  {
    block: "p",
    quote: "Body text",
    text: ':::callout{#k kind="note" title="Read this"}\nBody text.\n:::',
  },
] as const;

// SLOW(>=2s): a cold load of a spec that draws a diagram, with five comments beside it
test("the number of comments on code, a diagram, a table and a typed block's text stands at that block, as a paragraph's does", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `Introduction.\n\n${NUMBERED.map(({ text }) => text).join("\n\n")}\n`,
    title: "Numbers beside blocks",
  });
  const commented: { block: string; markId: string; quote: string }[] = [];
  for (const { block, quote } of NUMBERED) {
    const { anchor } = await createComment(issue.key, {
      anchor: { artifact: "spec", quote },
      body: `On ${quote}.`,
    });
    if (anchor === null) throw new Error(`The comment on ${quote} has no anchor.`);
    commented.push({ block, markId: anchor.mark_id, quote });
  }
  const alice = await asUser(browser, "alice", { viewport: { height: 1200, width: 1440 } });

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(
      documentEditor(page).getByRole("img", { exact: true, name: "Rendered Mermaid diagram" })
    ).toBeVisible();
    const numbers = page.getByRole("button", { name: "1 references on block" });
    await expect(numbers).toHaveCount(NUMBERED.length);
    const belowTheTopOfItsBlock = async () => {
      const read: Record<string, number> = {};
      for (const [at, { block, markId, quote }] of commented.entries()) {
        const number = await numbers.nth(at).evaluate((drawn) => drawn.getBoundingClientRect().top);
        const top = await markSpan(page, markId)
          .first()
          .evaluate((words, selector) => {
            const drawn = words.closest(selector);
            if (drawn === null) throw new Error(`no ${selector} is drawn around the words`);
            return drawn.getBoundingClientRect().top;
          }, block);
        read[quote] = Math.round(number - top);
      }
      return read;
    };
    await expect(async () => {
      const read = await belowTheTopOfItsBlock();
      const paragraph = read["A plain paragraph"];
      expect(read).toEqual(Object.fromEntries(NUMBERED.map(({ quote }) => [quote, paragraph])));
      expect(paragraph).toBeGreaterThanOrEqual(-8);
      expect(paragraph).toBeLessThanOrEqual(8);
    }).toPass({ timeout: 5_000 });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a cold load of a spec that draws a diagram.
test("a press on a comment opens the source of the diagram that holds its words @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Introduction.\n\n```mermaid\ngraph TD\n  Reader --> Writer\n```\n",
    title: "A comment in a closed source",
  });
  const { anchor, id } = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "Reader" },
    body: "Who reads it?",
  });
  const alice = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    const editor = documentEditor(page);
    await expect(
      editor.getByRole("img", { exact: true, name: "Rendered Mermaid diagram" })
    ).toBeVisible();
    const words = markSpan(page, anchor?.mark_id ?? "").first();
    await expect(words).toBeVisible();
    await editor.locator("summary", { hasText: "Mermaid source" }).click();
    await expect(words).toBeHidden();
    await marginCard(page, id).getByText("Who reads it?", { exact: true }).click();
    await expect(words).toBeVisible();
    await expect(words).toBeInViewport();
  } finally {
    await alice.close();
  }
});

async function settledMarkdown(artifactId: string, holds: (markdown: string) => boolean) {
  let markdown = "";
  await expect
    .poll(async () => {
      const text = await getArtifactText(artifactId);
      markdown = text.markdown;
      return !text.unsettled && holds(markdown);
    }, PROBE)
    .toBe(true);
  return markdown;
}

async function anchoredComment(issueKey: string, artifactId: string, body: string) {
  let comment: Comment | undefined;
  await expect
    .poll(async () => {
      const comments = await listComments(issueKey, artifactId);
      comment = comments.find((candidate) => candidate.body === body);
      return comment;
    }, PROBE)
    .toMatchObject({ anchor: { block_id: expect.any(String), orphaned: false } });
  if (comment === undefined || comment.anchor === null || comment.anchor.block_id === null) {
    throw new Error("The saved comment does not have a block anchor.");
  }
  return { anchor: comment.anchor, id: comment.id };
}

async function commentOn(page: Page, quote: string, body: string): Promise<void> {
  await selectEditorText(page, quote);
  await barAction(page, "Comment");
  const composer = page.getByRole("form", { name: "Comment composer" });
  await composer.getByLabel("Comment").fill(body);
  await composer.getByRole("button", { exact: true, name: "Send" }).click();
}

// SLOW(>=2s): a comment, a clipboard copy and paste and a paragraph split, each a live write.
test("a copy of commented text above the original leaves the comment on the original's later half after a split", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Intro.\n\nBetween.\n\nAlpha beta gamma.\n",
    title: "Copied comment words",
  });
  const artifactId = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");

  try {
    await alice.grantPermissions(["clipboard-read", "clipboard-write"]);
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("Alpha beta gamma.");
    await commentOn(page, "gamma.", "Hold these words.");
    const { anchor, id } = await anchoredComment(issue.key, artifactId, "Hold these words.");

    await selectEditorText(page, "gamma.");
    await page.keyboard.press("ControlOrMeta+C");
    await documentEditor(page)
      .locator("p")
      .first()
      .click({ position: { x: 1, y: 10 } });
    await page.keyboard.press("ControlOrMeta+V");
    await expect(documentEditor(page)).toContainText("gamma.Intro.");
    await placeCaret(page, "before", "gamma.", documentEditor(page).locator("p").nth(2));
    await page.keyboard.press("Enter");
    await settledMarkdown(artifactId, (markdown) => /^gamma\.$/m.test(markdown));

    const read = (await getComment(id)).comment;
    const paragraphs = await documentEditor(page)
      .locator("p")
      .evaluateAll((elements) =>
        elements.map((element) => ({
          id: element.getAttribute("data-block-id"),
          text: element.textContent ?? "",
        }))
      );
    const marks = await markTexts(markSpan(page, anchor.mark_id));
    testInfo.annotations.push(
      {
        description: JSON.stringify({ anchor: read.anchor, anchor_block: read.anchor_block }),
        type: "the comment",
      },
      { description: JSON.stringify({ marks, paragraphs }), type: "the marks" }
    );

    const laterHalf = paragraphs.find((paragraph) => paragraph.text === "gamma.");
    const firstHalf = paragraphs.find((paragraph) => paragraph.text.startsWith("Alpha beta"));
    expect(paragraphs[0]?.text).toBe("gamma.Intro.");
    expect(laterHalf?.id).toBeTruthy();
    expect(read.anchor?.block_id).toBe(laterHalf?.id);
    expect(read.anchor_block?.id).toBe(laterHalf?.id);
    expect(read.anchor_block?.id).not.toBe(firstHalf?.id);
    expect(read.anchor_block?.id).not.toBe(paragraphs[0]?.id);
    expect(marks[anchor.mark_id]).toBe("gamma.");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a comment, a clipboard copy, a paragraph delete by the API and a paste.
test("a saved copy of commented words pasted after their paragraph is deleted brings the comment back to them", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Intro.\n\nAlpha beta gamma.\n\nOther text.\n",
    title: "Saved comment words",
  });
  const artifactId = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");

  try {
    await alice.grantPermissions(["clipboard-read", "clipboard-write"]);
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("Alpha beta gamma.");
    await commentOn(page, "beta gamma", "Keep these words.");
    const { anchor, id } = await anchoredComment(issue.key, artifactId, "Keep these words.");
    const blockId = anchor.block_id;
    if (blockId === null) throw new Error("The comment's anchor names no block.");

    await selectEditorText(page, "beta gamma");
    await page.keyboard.press("ControlOrMeta+C");
    await editArtifact(artifactId, { ops: [{ block: blockId, op: "delete" }] });
    await settledMarkdown(artifactId, (markdown) => !markdown.includes("Alpha beta gamma."));
    expect((await getArtifactBlocks(artifactId)).map((block) => block.id)).not.toContain(blockId);
    await expect
      .poll(async () => (await getComment(id)).comment.anchor?.orphaned, PROBE)
      .toBe(true);

    await placeCaret(page, "after", "Other text.");
    await page.keyboard.press("ControlOrMeta+V");
    await settledMarkdown(artifactId, (markdown) => markdown.includes("Other text.beta gamma"));

    const read = (await getComment(id)).comment;
    const marks = await markTexts(markSpan(page, anchor.mark_id));
    const holder = await documentEditor(page)
      .locator("p", { hasText: "Other text.beta gamma" })
      .getAttribute("data-block-id");
    testInfo.annotations.push(
      {
        description: JSON.stringify({ anchor: read.anchor, anchor_block: read.anchor_block }),
        type: "the comment",
      },
      { description: JSON.stringify(marks), type: "the marks" }
    );

    expect(holder).toBeTruthy();
    expect(read.anchor).toMatchObject({ block_id: holder, orphaned: false, quote: "beta gamma" });
    expect(read.anchor_block?.id).toBe(holder);
    expect(marks[anchor.mark_id]).toBe("beta gamma");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a cold load of the spec with its margin, then a tap for each of two controls
test("on a touch screen 1280 px wide, a tap just over Clear filter clears it, and one just under Hide margin hides the margin", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Introduction.\n\nTarget passage.\n",
    title: "Tap in the margin",
  });
  await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "Target passage" },
    body: "Keep this precise.",
  });
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });

  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    const gutter = page.getByRole("button", { name: "1 references on block" });
    const clear = page.getByRole("button", { exact: true, name: "Clear filter" });
    const hide = page.getByRole("button", { exact: true, name: "Hide margin" });
    await gutter.tap();
    await expect(clear).toBeVisible();
    const over = await clear.boundingBox();
    if (over === null) throw new Error("Clear filter is not drawn");
    await page.touchscreen.tap(over.x + over.width / 2, over.y - 6);
    await expect(clear).toHaveCount(0);

    await gutter.tap();
    await expect(clear).toBeVisible();
    const above = await hide.boundingBox();
    const below = await clear.boundingBox();
    if (above === null || below === null) throw new Error("a control of the margin is not drawn");
    const left = Math.max(above.x, below.x);
    const right = Math.min(above.x + above.width, below.x + below.width);
    expect(right, "Hide margin stands over Clear filter").toBeGreaterThan(left);
    await page.touchscreen.tap((left + right) / 2, above.y + above.height + 7);
    await expect(page.getByTestId("margin-rail")).toBeVisible();
    await expect(clear).toBeHidden();
  } finally {
    await context.close();
  }
});

const COUNTED = [
  "The first paragraph has enough words to fill its line and to go on to a second one, so that words stand right beside its count.",
  "The second paragraph also has enough words to fill its line and to go on to a second one, right beside its own count.",
  "First item",
  "Second item",
] as const;

function pressedAround(count: Locator) {
  return count.evaluate((button) => {
    const pill = [...button.querySelectorAll("span")].at(-1);
    const article = button.closest("article");
    const column = button.closest("aside");
    if (pill === undefined || article === null || column === null) {
      throw new Error("the count stands in no document");
    }
    const named = (hit: Element | null) => {
      if (hit === null) return "nothing, outside the window";
      const owner = hit.closest("[aria-label]")?.getAttribute("aria-label") ?? "the page";
      const text = (hit.textContent ?? "").trim().slice(0, 40);
      return `${hit.tagName.toLowerCase()} “${text}” in ${owner}`;
    };
    const lost = (box: DOMRect) => {
      const points: string[] = [];
      for (let x = box.left + 1; x < box.right; x += 2) {
        for (let y = box.top + 1; y < box.bottom; y += 2) {
          const hit = document.elementFromPoint(x, y);
          if (!button.contains(hit)) {
            points.push(`${x - box.left}, ${y - box.top} to ${named(hit)}`);
          }
        }
      }
      return points;
    };
    button.scrollIntoView({ block: "center" });
    const area = button.getBoundingClientRect();
    const reaches = (box: DOMRect) =>
      Math.min(area.right, box.right) - Math.max(area.left, box.left) > 0.5 &&
      Math.min(area.bottom, box.bottom) - Math.max(area.top, box.top) > 0.5;
    const covered: string[] = [];
    const range = document.createRange();
    const words = document.createTreeWalker(article, NodeFilter.SHOW_TEXT);
    for (let text = words.nextNode(); text !== null; text = words.nextNode()) {
      if (column.contains(text)) continue;
      range.selectNodeContents(text);
      if ([...range.getClientRects()].some(reaches)) covered.push(text.textContent ?? "");
    }
    const controls: string[] = [];
    for (const other of document.querySelectorAll("a, button")) {
      if (other === button || !other.checkVisibility()) continue;
      if (reaches(other.getBoundingClientRect())) {
        controls.push(other.getAttribute("aria-label") ?? other.textContent ?? "");
      }
    }
    return {
      controls,
      covered,
      height: Math.round(area.height),
      lost: lost(area),
      lostOfPill: lost(pill.getBoundingClientRect()),
      width: Math.round(area.width),
    };
  });
}

for (const width of [390, 1366]) {
  // SLOW(>=2s): a cold load of the spec with its margin on a touch screen
  test(`on a touch screen ${width} px wide the count beside a block takes a press over 44 by 44 px, over no words and no other control, and each count of two close list items takes its own`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const [first, second, item, next] = COUNTED;
    const issue = await createIssue({
      project: "CORE",
      spec: `${first}\n\n${second}\n\n- ${item}\n- ${next}\n`,
      title: "Counts by touch",
    });
    for (const text of COUNTED) {
      await createComment(issue.key, {
        anchor: { artifact: "spec", quote: text.slice(0, 10) },
        body: `A comment on ${text.slice(0, 10)}.`,
      });
    }
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });

    try {
      const page = await context.newPage();
      await page.goto(`/issues/${issue.key}/spec`);
      const counts = page.getByRole("button", { name: "1 references on block" });
      await expect(counts).toHaveCount(COUNTED.length);
      expect(
        await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
        "UNKNOWN: the window has no touch screen, so no press area stands"
      ).toBe(true);
      const whole = { controls: [], covered: [], height: 44, lost: [], lostOfPill: [], width: 44 };
      for (const at of [0, 1]) {
        await expect
          .poll(() => pressedAround(counts.nth(at)), {
            message: `the count of paragraph ${at + 1}`,
          })
          .toEqual(whole);
      }
      for (const at of [2, 3]) {
        await expect
          .poll(() => pressedAround(counts.nth(at)), {
            message: `the count of list item ${at - 1}`,
          })
          .toMatchObject({ covered: [], lostOfPill: [] });
      }
      const box = await counts.nth(1).boundingBox();
      if (box === null) throw new Error("the second count is not drawn");
      await page.touchscreen.tap(box.x + 2, box.y + box.height - 2);
      await expect(page.getByText("References for this block")).toBeVisible();
    } finally {
      await context.close();
    }
  });
}

const CHECKS = [
  ["Part", "Read", "Written"],
  ["Pumps", "yes", "yes"],
  ["Valves", "yes", "yes"],
  ["Gauges", "yes", "yes"],
];
const BELOW_THE_FIRST_SCREEN = "A paragraph above the table.\n\n".repeat(30);
const CHECKS_TABLE = [CHECKS[0], ["---", "---", "---"], ...CHECKS.slice(1)]
  .map((row) => `| ${row.join(" | ")} |`)
  .join("\n");

interface CellArea {
  readonly columns: readonly [number, number];
  readonly rows: readonly [number, number];
}

const ROW: CellArea = { columns: [0, 2], rows: [2, 2] };
const WORDS: CellArea = { columns: [0, 0], rows: [0, 3] };

function gridOf(
  { columns, rows }: CellArea,
  text = (row: number, column: number) => CHECKS[row][column]
) {
  return CHECKS.map((cells, row) =>
    cells.map((_, column) =>
      row >= rows[0] && row <= rows[1] && column >= columns[0] && column <= columns[1]
        ? text(row, column)
        : ""
    )
  );
}

function wordsOf(grid: readonly (readonly string[])[]): string[] {
  return grid.flat().filter((text) => text !== "");
}

function drawnMarks(table: Locator): Promise<Record<string, string[][]>> {
  return table.evaluate((element) => {
    const drawn = element.cloneNode(true) as Element;
    for (const cursor of drawn.querySelectorAll(".proof-collab-cursor")) cursor.remove();
    const rows = Array.from(drawn.querySelectorAll("tr"), (row) =>
      Array.from(row.querySelectorAll("th, td"))
    );
    const spans = drawn.querySelectorAll<HTMLElement>(
      '[data-proof="comment"][data-id], [data-dispatch="ask"][data-id]'
    );
    const ids = new Set(Array.from(spans, (span) => span.dataset.id ?? ""));
    return Object.fromEntries(
      Array.from(ids, (id) => [
        id,
        rows.map((cells) =>
          cells.map((cell) =>
            Array.from(
              cell.querySelectorAll(`[data-id="${CSS.escape(id)}"]`),
              (span) => span.textContent ?? ""
            ).join("")
          )
        ),
      ])
    );
  });
}

function cellAt(table: Locator, row: number, column: number): Locator {
  return table.locator("tr").nth(row).locator("th, td").nth(column);
}

function backgroundOf(cell: Locator): Promise<string> {
  return cell.evaluate((element) => getComputedStyle(element).backgroundColor);
}

async function dragOver(page: Page, { columns, rows }: CellArea, backwards = false) {
  const table = documentEditor(page).locator("table");
  const first = cellAt(table, rows[0], columns[0]);
  const last = cellAt(table, rows[1], columns[1]);
  await dragAcrossCells(page, backwards ? last : first, backwards ? first : last);
  await expect(table.locator(".selectedCell"), "the drag selected other cells").toHaveCount(
    wordsOf(gridOf({ columns, rows })).length
  );
  const unselected = await backgroundOf(table.locator("td:not(.selectedCell)").first());
  await expect
    .soft(last, "a selected cell looks as one that is not selected")
    .not.toHaveCSS("background-color", unselected, { timeout: 1_000 });
  await expect
    .soft(first, "two selected cells look different")
    .toHaveCSS("background-color", await backgroundOf(last), { timeout: 1_000 });
}

async function openChecks(browser: Browser, title: string, closed = false) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${BELOW_THE_FIRST_SCREEN}${CHECKS_TABLE}\n`,
    title,
  });
  if (closed) await patchIssue(issue.key, { status: "done" }, { login: "bob" });
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  await openSpec(page, issue.key, "Gauges");
  await expect(documentEditor(page)).toHaveAttribute("contenteditable", String(!closed));
  const table = documentEditor(page).locator("table");
  await expect(table, "the table is on the first screen").not.toBeInViewport();
  return { alice, artifactId: issue.primary_artifact_id, issueKey: issue.key, page, table };
}

test("the table selection bar stays pointer-transparent until primary mouse release", async ({
  browser,
  browserName,
}) => {
  test.skip(browserName !== "chromium", "this row observes Chromium's native mouse chord");
  const { alice, page, table } = await openChecks(
    browser,
    "Table selection with two mouse buttons"
  );

  try {
    const first = cellAt(table, 0, 0).locator("[data-markdown-table-header-text]");
    const last = cellAt(table, 3, 0);
    await first.scrollIntoViewIfNeeded();
    await last.scrollIntoViewIfNeeded();
    const start = await first.boundingBox();
    const end = await last.boundingBox();
    if (start === null || end === null) throw new Error("the column endpoints are not drawn");

    const releases = await page.evaluateHandle(() => {
      const events: Pick<MouseEvent, "button" | "buttons" | "isTrusted">[] = [];
      document.addEventListener(
        "mouseup",
        ({ button, buttons, isTrusted }) => events.push({ button, buttons, isTrusted }),
        { capture: true }
      );
      document.addEventListener("contextmenu", (event) => event.preventDefault(), {
        capture: true,
        once: true,
      });
      return events;
    });
    const bar = actionBar(page);
    const pointerEvents = () => bar.evaluate((element) => getComputedStyle(element).pointerEvents);
    const selected = table.locator(".selectedCell");

    await page.mouse.move(start.x + start.width / 2, start.y + start.height / 2);
    await page.mouse.down();
    await page.mouse.move(end.x + end.width / 2, end.y + end.height / 2, { steps: 10 });
    await expect(selected).toHaveText(["Part", "Pumps", "Valves", "Gauges"]);
    await expect(bar).toBeVisible();
    expect(await pointerEvents(), "during the primary drag").toBe("none");

    await page.mouse.down({ button: "right" });
    await page.mouse.up({ button: "right" });
    const secondaryRelease = { button: 2, buttons: 1, isTrusted: true };
    expect(await releases.jsonValue(), "the native secondary release still holds primary").toEqual([
      secondaryRelease,
    ]);
    expect(await pointerEvents(), "after secondary button release while primary still held").toBe(
      "none"
    );

    await page.mouse.up();
    expect(await releases.jsonValue(), "the native primary release leaves both buttons up").toEqual(
      [secondaryRelease, { button: 0, buttons: 0, isTrusted: true }]
    );
    expect(await pointerEvents(), "after primary button release").toBe("auto");
  } finally {
    await alice.close();
  }
});

async function storedAnchor(
  issueKey: string,
  artifactId: string,
  kind: "Ask" | "Comment",
  body: string
) {
  let id: string | undefined;
  await expect
    .poll(async () => {
      id =
        kind === "Ask"
          ? (await listIssueAsks(issueKey)).find((ask) => ask.question === body)?.id
          : (await listComments(issueKey, artifactId)).find((held) => held.body === body)?.id;
      return id;
    }, PROBE)
    .toBeDefined();
  if (id === undefined) throw new Error(`the ${kind} was not stored: ${body}`);
  return kind === "Ask" ? (await getAsk(id)).ask.anchor : (await getComment(id)).comment.anchor;
}

for (const { area, kind, name } of [
  { area: ROW, kind: "Comment", name: "a comment on a row" },
  { area: WORDS, kind: "Comment", name: "a comment on a column of different words" },
  {
    area: { columns: [1, 1], rows: [1, 3] },
    kind: "Comment",
    name: "a comment on a column in which each cell reads yes",
  },
  {
    area: { columns: [1, 2], rows: [1, 2] },
    kind: "Comment",
    name: "a comment on a block of two by two cells that read yes",
  },
  { area: WORDS, kind: "Ask", name: "an ask on a column of different words" },
] satisfies readonly { area: CellArea; kind: "Ask" | "Comment"; name: string }[]) {
  // SLOW(>=2s): two mouse drags, two sends, an edit, two settlements and a reload of one document
  test(`${name}, selected by a drag, marks and quotes each selected cell and no other, whichever end the drag starts at, and still does after an edit in one of them`, async ({
    browser,
  }, testInfo) => {
    const { alice, artifactId, issueKey, page, table } = await openChecks(browser, name);
    const selected = gridOf(area);
    const words = wordsOf(selected);
    const marks: { body: string; id: string }[] = [];

    try {
      for (const backwards of [false, true]) {
        const way = backwards
          ? "from the last cell to the first"
          : "from the first cell to the last";
        const before = Object.keys(await drawnMarks(table));
        await dragOver(page, area, backwards);
        await expect(actionBar(page)).toBeInViewport({ ratio: 1 });
        const offered = await actionBar(page).getByRole("button").allTextContents();
        await page.screenshot({
          path: testInfo.outputPath(`selected-${backwards ? "backwards" : "forwards"}.png`),
        });
        await barAction(page, kind);
        const form = composer(page);
        await expect(form.locator("blockquote"), way).toHaveText(words.join(" "));
        expect(offered, `${way}: a suggestion takes one cell`).not.toContain("Suggest");
        const drawn = await drawnMarks(table);
        const made = Object.keys(drawn).filter((id) => !before.includes(id));
        expect(made, `${way}: the marks of one ${kind}`).toHaveLength(1);
        expect(drawn[made[0]], `${way}: the marked cells`).toEqual(selected);

        const body = `Check these, ${way}?`;
        await form.getByLabel(kind === "Ask" ? "Question" : "Comment").fill(body);
        await form.locator('button[type="submit"]').click();
        await expect(form).toHaveCount(0);
        const anchor = await storedAnchor(issueKey, artifactId, kind, body);
        expect(anchor?.mark_id, `${way}: the stored mark`).toBe(made[0]);
        expect
          .soft(anchor, `${way}: the stored quote`)
          .toMatchObject({ orphaned: false, quote: words.join(" ") });
        marks.push({ body, id: made[0] });
      }

      await settledMarkdown(artifactId, (markdown) => markdown.includes("Gauges"));
      const settled = await drawnMarks(table);
      for (const { body, id } of marks) {
        expect.soft(settled[id], `${body} The marked cells after the settlement`).toEqual(selected);
      }

      const [row, column] = [area.rows[0], area.columns[0]];
      const was = CHECKS[row][column];
      const edited = `${was[0]}-${was.slice(1)}`;
      await placeCaret(page, "after", was[0], cellAt(table, row, column));
      await page.keyboard.type("-");
      await settledMarkdown(artifactId, (markdown) => markdown.includes(edited));
      await openSpec(page, issueKey, "Gauges");

      const selectedNow = gridOf(area, (atRow, atColumn) =>
        atRow === row && atColumn === column ? edited : CHECKS[atRow][atColumn]
      );
      const after = await drawnMarks(table);
      for (const { body, id } of marks) {
        expect.soft(after[id], `${body} The marked cells after the edit`).toEqual(selectedNow);
        expect
          .soft(
            await storedAnchor(issueKey, artifactId, kind, body),
            `${body} The stored quote after the edit`
          )
          .toMatchObject({ orphaned: false, quote: wordsOf(selectedNow).join(" ") });
      }
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): one open of a closed issue's document, a mouse drag and a send
test("on a closed issue a comment on a row, selected by a drag, quotes the row", async ({
  browser,
}) => {
  const { alice, artifactId, issueKey, page } = await openChecks(browser, "Closed row", true);
  const words = wordsOf(gridOf(ROW));

  try {
    await dragOver(page, ROW);
    await barAction(page, "Comment");
    const form = composer(page);
    await expect(form.locator("blockquote")).toHaveText(words.join(" "));
    await form.getByLabel("Comment").fill("Is this row done?");
    await form.locator('button[type="submit"]').click();
    await expect(form).toHaveCount(0);
    expect
      .soft(await storedAnchor(issueKey, artifactId, "Comment", "Is this row done?"))
      .toMatchObject({ orphaned: false, quote: words.join(" ") });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one open of a closed issue's document and a mouse drag
test("on a closed issue Comment on a column, selected by a drag, makes none and says in the bar why", async ({
  browser,
}, testInfo) => {
  const { alice, artifactId, issueKey, page } = await openChecks(browser, "Closed column", true);

  try {
    await dragOver(page, WORDS);
    await barAction(page, "Comment");
    const notice = actionBar(page).getByRole("status");
    await expect(notice).toHaveText(
      "This comment can quote only cells that stand side by side in one row. Select the cells of one row, or one cell."
    );
    await expect(notice).toBeInViewport({ ratio: 1 });
    await page.screenshot({ path: testInfo.outputPath("cells-apart.png") });
    await expect(composer(page)).toHaveCount(0);
    expect(await listComments(issueKey, artifactId)).toEqual([]);
  } finally {
    await alice.close();
  }
});
