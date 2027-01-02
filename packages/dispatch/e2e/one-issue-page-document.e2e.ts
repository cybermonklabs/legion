/** @stack real the issue's written spec in the live document room, and the names of the documents
 *  it cites, which the server reads */
import type { Actor } from "../web/src/api/types";
import { createIssue, createProject, createProjectDocument, renameArtifact } from "./api";
import { documentEditor } from "./editor";
import { nextFrames } from "./frames";
import { rewriteScripts } from "./rewrite-scripts";
import { holdReads } from "./single-reads";
import { expect, type Locator, type Page, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { assertNoSidewaysScroll, assertPageFits } from "./unclipped";

const PROJECT = "DOC";
const CITED = "CITED";
const NAMED = "A cited document of another project";
const CITED_DOCUMENTS = 60;
const LAST_STATEMENT = "r-cited-12";
const UNBROKEN_PATH =
  "packages/dispatch/web/src/features/issue/useIssueHeaderWrites.ts/and/one/more/segment/to/pass/one/hundred.ts";

const PLANNER: Actor = {
  id: "written-spec-planner",
  kind: "session",
  origin: { session_title: "Planner (written spec)" },
};
const AS_PLANNER = { actor: PLANNER, as: "agent" as const };

interface CaretReading {
  readonly above: number;
  readonly at: number;
  readonly named: number;
  readonly scroll: number;
  readonly top: number;
}

async function seedCitedDocuments(names: readonly string[]): Promise<string[]> {
  await createProject({ key: CITED, name: "Cited documents" });
  const addresses: string[] = [];
  for (const [index, name] of names.entries()) {
    const { artifact } = await createProjectDocument(CITED, {
      content: `# Cited document ${index + 1}\n\nWhat it says.\n`,
      name: `d${index + 1}`,
    });
    await renameArtifact(artifact.id, { name });
    addresses.push(`dispatch://${CITED}/artifact/${artifact.slug}`);
  }
  return addresses;
}

async function seedCitedDocument(): Promise<string> {
  const [cited] = await seedCitedDocuments([`${NAMED}, whose name runs past a phone's line`]);
  if (cited === undefined) throw new Error("the seed wrote no cited document");
  return cited;
}

async function seedCitingSpec(): Promise<string> {
  const cited = await seedCitedDocuments(
    Array.from(
      { length: CITED_DOCUMENTS },
      (_, index) => `${NAMED}, number ${index + 1}, whose name runs long`
    )
  );
  await createProject({ key: PROJECT, name: "Written specs" });
  const issue = await createIssue(
    {
      force: true,
      project: PROJECT,
      spec: [
        "# Long statements under words that cite another project",
        "",
        "## Problem",
        "",
        ...Array.from({ length: 6 }, (_, paragraph) => [
          `Paragraph ${paragraph + 1} cites ${cited.slice(paragraph * 10, paragraph * 10 + 10).join(", ")}.`,
          "",
        ]).flat(),
        "## Requirements",
        "",
        ...Array.from({ length: 12 }, (_, index) => [
          `:::requirement{#r-cited-${index + 1}}`,
          `Statement ${index + 1} says ${Array.from({ length: 500 }, (_, word) => `word${word}`).join(" ")}.`,
          ":::",
          "",
        ]).flat(),
      ].join("\n"),
      title: "An issue whose statements stand under words citing another project",
    },
    AS_PLANNER
  );
  return issue.key;
}

async function openWrittenSpec(page: Page, key: string, words: string): Promise<Locator> {
  await page.goto(`/issues/${key}/spec?conversation=tree&issue_page=new`);
  await expect(
    page.locator("[data-identity-block]"),
    "the address did not open the one issue page"
  ).toHaveCount(1);
  const editor = documentEditor(page);
  await expect(
    page.locator("#issue-spec-panel").getByRole("textbox", { name: "Document editor" }),
    "the Spec tab draws no written document"
  ).toBeVisible();
  await expect(editor).toContainText(words);
  await expect(editor, "the written document takes no typing").toHaveAttribute(
    "contenteditable",
    "true"
  );
  await expect(
    page.locator('[data-tree-view="spec"]'),
    "the Spec tab draws the tree's view, not the written document"
  ).toHaveCount(0);
  return editor;
}

async function pressOnWords(scope: Locator, words: string): Promise<void> {
  const position = await scope.evaluate((element, start) => {
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
      const at = (text.textContent ?? "").indexOf(start);
      if (at < 0) continue;
      const range = document.createRange();
      range.setStart(text, at);
      range.setEnd(text, at + 1);
      const letter = range.getBoundingClientRect();
      if (letter.width === 0 && letter.height === 0) continue;
      const box = element.getBoundingClientRect();
      return {
        x: letter.left - box.left + letter.width / 2,
        y: letter.top - box.top + letter.height / 2,
      };
    }
    throw new Error(`no drawn words start with ${start}`);
  }, words);
  await scope.click({ position });
}

function caretInBlock(editor: Locator, block: string): Promise<boolean> {
  return editor.evaluate((editable, id) => {
    const anchor = window.getSelection()?.anchorNode ?? null;
    const drawn = editable.querySelector(`[data-block-id="${id}"]`);
    return (
      document.activeElement === editable &&
      drawn !== null &&
      anchor !== null &&
      drawn.contains(anchor)
    );
  }, block);
}

function caretOnScreen(editor: Locator): Promise<boolean> {
  return editor.evaluate((editable) => {
    const selection = window.getSelection();
    if (selection === null || selection.rangeCount === 0) return false;
    const anchor = selection.anchorNode;
    if (anchor === null || !editable.contains(anchor)) return false;
    const line = anchor instanceof Element ? anchor : anchor.parentElement;
    const box = selection.getRangeAt(0).getClientRects()[0] ?? line?.getBoundingClientRect();
    if (box === undefined) return false;
    const x = Math.min(Math.max(box.left, 1), window.innerWidth - 1);
    return [box.top + 1, box.bottom - 1].every((y) => {
      if (y < 0 || y > window.innerHeight) return false;
      const shown = document.elementFromPoint(x, y);
      return shown !== null && editable.contains(shown);
    });
  });
}

function namedTitles(editor: Locator): Locator {
  return editor.locator("a.dispatch-reference", { hasText: NAMED });
}

async function holdCitedNames(
  page: Page
): Promise<{ readonly asked: () => Promise<void>; readonly release: () => void }> {
  const held = await holdReads(page, (read) =>
    `${read.pathname}${decodeURIComponent(read.search)}`.includes(`/${CITED}/`)
  );
  let asked = false;
  void held.requested.then(() => {
    asked = true;
  });
  return {
    asked: () =>
      expect
        .poll(() => asked, {
          message: "the page never asked for the names of the documents its spec cites",
          timeout: 15_000,
        })
        .toBe(true),
    release: held.release,
  };
}

async function holdTheCaretRace(page: Page): Promise<() => number> {
  const rewritten = await rewriteScripts(page.context(), (source, url) => {
    if (/\.worker-[^/]+\.js$/.test(new URL(url).pathname)) return { code: source, rewritten: 0 };
    let count = 0;
    const code = source.replace(
      /setTimeout\(\(\)=>\{(?:(?=[^{}]*\.focusNode==)(?=[^{}]*\.focusOffset==)|(?=[^{}]*\.currentSelection\.eq\())[^{}]*\},20\)/g,
      (call) => {
        count += 1;
        return call.replace("setTimeout(", "globalThis.__holdFocusCheck(");
      }
    );
    return { code, rewritten: count };
  });
  await page.addInitScript(() => {
    let armed = false;
    const held: (() => void)[] = [];
    document.addEventListener(
      "selectionchange",
      (event) => {
        if (document.documentElement.hasAttribute("data-hold-caret-reports")) {
          event.stopImmediatePropagation();
        }
      },
      { capture: true }
    );
    Object.assign(window, {
      __holdFocusCheck: (handler: () => void, timeout: number) => {
        if (!armed) return window.setTimeout(handler, timeout);
        held.push(handler);
        document.documentElement.dataset.heldFocusTimers = String(held.length);
        return 0;
      },
    });
    document.addEventListener("hold-focus-check", () => {
      armed = true;
    });
    document.addEventListener("run-focus-timers", (event) => {
      const count = event instanceof CustomEvent ? Number(event.detail) : 0;
      for (const run of held.splice(0, count)) run();
      document.documentElement.dataset.heldFocusTimers = String(held.length);
    });
  });
  return rewritten;
}

async function heldFocusTimers(page: Page): Promise<number> {
  return Number(await page.evaluate(() => document.documentElement.dataset.heldFocusTimers ?? 0));
}

async function runFocusTimers(page: Page, count: number): Promise<number> {
  await page.evaluate((runs) => {
    document.dispatchEvent(new CustomEvent("run-focus-timers", { detail: runs }));
  }, count);
  return heldFocusTimers(page);
}

function caretAgainstFirstLine(
  page: Page,
  words: string
): Promise<{ caret: number | null; firstLineEnd: number; length: number }> {
  return page.evaluate((start) => {
    const editable = document.activeElement?.closest('[contenteditable="true"]');
    if (editable === null || editable === undefined) throw new Error("no editor holds the focus");
    const walker = document.createTreeWalker(editable, NodeFilter.SHOW_TEXT);
    let text: Node | null = walker.nextNode();
    while (text !== null && !(text.textContent ?? "").startsWith(start)) text = walker.nextNode();
    if (text === null) throw new Error(`the editor draws no text that starts with ${start}`);
    const found = text;
    const length = found.textContent?.length ?? 0;
    const top = (index: number) => {
      const range = document.createRange();
      range.setStart(found, index);
      range.setEnd(found, index + 1);
      return range.getBoundingClientRect().top;
    };
    const first = top(0);
    let firstLineEnd = 1;
    while (firstLineEnd < length && top(firstLineEnd) === first) firstLineEnd += 1;
    const selection = getSelection();
    const caret = selection?.anchorNode === found ? selection.anchorOffset : null;
    return { caret, firstLineEnd, length };
  }, words);
}

// SLOW(>=2s): a long spec written, one load of its Spec tab, and a caret pressed in and typed at.
test("a caret pressed into a statement deep in a long written spec stays on screen while the reader types", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: PROJECT, name: "Written specs" });
  const statement = "The statement under eighty paragraphs.";
  const deep = await createIssue({
    force: true,
    project: PROJECT,
    spec: [
      "# A spec whose one statement is under eighty paragraphs",
      "",
      ...Array.from({ length: 80 }, (_, n) => [
        `Paragraph ${n + 1} of the words above the statement.`,
        "",
      ]).flat(),
      ":::requirement{#r-deep}",
      statement,
      ":::",
      "",
    ].join("\n"),
    title: "An issue whose one statement is deep in its spec",
  });
  const editor = await openWrittenSpec(page, deep.key, statement);
  await pressOnWords(editor.locator('[data-block-id="r-deep"]'), statement);
  await expect
    .poll(() => caretInBlock(editor, "r-deep"), {
      message: "the press did not put the caret in the statement",
    })
    .toBe(true);
  await expect
    .poll(() => caretOnScreen(editor), {
      message: "the caret the press put in the statement is off screen at 1440x900",
    })
    .toBe(true);
  await page.keyboard.press("End");
  await page.keyboard.press("Enter");
  await nextFrames(page);
  await nextFrames(page);
  expect(
    await caretOnScreen(editor),
    "a new line written in the statement took the caret off screen at 1440x900"
  ).toBe(true);
  await page.keyboard.type("A line the reader writes under the statement.");
  await nextFrames(page);
  await nextFrames(page);
  expect(
    await caretOnScreen(editor),
    "the words typed on the new line took the caret off screen at 1440x900"
  ).toBe(true);
});

// SLOW(>=2s): a document of another project written and renamed, a spec citing it, and one load.
test("the written spec's editor on a phone does not scroll sideways, and its words wrap @phone @phone-only", async ({
  page,
}) => {
  await page.setViewportSize({ height: 664, width: 390 });
  const cited = await seedCitedDocument();
  await createProject({ key: PROJECT, name: "Written specs" });
  const spec = await createIssue({
    force: true,
    project: PROJECT,
    spec: [
      "# A plain statement under a cited document and a path",
      "",
      "## Problem",
      "",
      `- ${cited}`,
      "",
      `:::callout{#n-path kind="note" title="${UNBROKEN_PATH}"}`,
      "The note's own words.",
      ":::",
      "",
      "## Requirements",
      "",
      ":::requirement{#r-plain}",
      "A plain statement.",
      ":::",
      "",
    ].join("\n"),
    title: "An issue whose plain statement stands under wide words",
  });
  const editor = await openWrittenSpec(page, spec.key, "A plain statement.");
  await expect(
    namedTitles(editor),
    "the editor draws no name for the cited document"
  ).toBeVisible();
  const title = editor.locator('[data-block-id="n-path"] [data-proof-block-title]');
  await expect(title, "the note draws no title").toBeVisible();
  const fits = async (when: string) => {
    await nextFrames(page);
    await assertNoSidewaysScroll(editor, `the written spec's editor at 390x664 ${when}`);
    await assertPageFits(page);
    const titleLines = await title.evaluate(
      (drawn) =>
        drawn.getBoundingClientRect().height / Number.parseFloat(getComputedStyle(drawn).lineHeight)
    );
    expect(
      titleLines,
      `the note's title, a path with no space in it, is not wrapped at 390x664 ${when}`
    ).toBeGreaterThan(1.5);
  };
  await fits("before a press");
  await pressOnWords(editor.locator('[data-block-id="r-plain"]'), "A plain statement.");
  await expect
    .poll(() => caretInBlock(editor, "r-plain"), {
      message: "the press did not put the caret in the statement",
    })
    .toBe(true);
  await fits("with the caret in the statement");
});

// SLOW(>=2s): a document of another project written and renamed, a spec citing it, and one load.
test("a table the written spec's editor holds scrolls sideways inside itself, and the boxes around it do not @phone @phone-only", async ({
  page,
}) => {
  await page.setViewportSize({ height: 664, width: 390 });
  const cited = await seedCitedDocument();
  await createProject({ key: PROJECT, name: "Written specs" });
  const columns = Array.from({ length: 16 }, (_, index) => index + 1);
  const spec = await createIssue({
    force: true,
    project: PROJECT,
    spec: [
      "# A note that holds a table wider than a phone",
      "",
      ':::callout{#summary kind="note"}',
      "What the issue is about, in a sentence.",
      ":::",
      "",
      ':::callout{#n-table kind="note"}',
      `The note names ${cited} and lists what it found in sixteen columns.`,
      "",
      `| ${columns.map((column) => `column ${column}`).join(" | ")} |`,
      `| ${columns.map(() => "---").join(" | ")} |`,
      `| ${columns.map((column) => `cell ${column}`).join(" | ")} |`,
      ":::",
      "",
    ].join("\n"),
    title: "An issue whose note holds a table wider than a phone",
  });
  const editor = await openWrittenSpec(page, spec.key, "The note names");
  const note = editor.locator('[data-block-id="n-table"]');
  await pressOnWords(note, "The note names");
  await expect
    .poll(() => caretInBlock(editor, "n-table"), {
      message: "the press did not put the caret in the note",
    })
    .toBe(true);
  await expect(
    namedTitles(editor),
    "the editor draws no name for the cited document"
  ).toBeVisible();
  const table = note.locator("table");
  await expect(table, "the editor draws no table in the note").toHaveCount(1);
  await nextFrames(page);
  const widths = () =>
    table.evaluate((drawn) => {
      const scrolls = (box: Element) => /^(auto|scroll)$/.test(getComputedStyle(box).overflowX);
      const own = drawn.closest("[data-markdown-table-scroll]") ?? drawn;
      const editable = own.closest('[contenteditable="true"]');
      const shown = own.getBoundingClientRect();
      const last = drawn.querySelector("tr")?.lastElementChild?.getBoundingClientRect();
      const scrolled: string[] = [];
      const wide: string[] = [];
      for (let box = own.parentElement; box !== null; box = box.parentElement) {
        if (box.scrollLeft !== 0) scrolled.push(`${box.tagName} by ${box.scrollLeft} px`);
        if (scrolls(box) && box.scrollWidth > box.clientWidth) {
          wide.push(`${box.tagName} holds ${box.scrollWidth} px in ${box.clientWidth}`);
        }
      }
      if (window.scrollX !== 0) scrolled.push(`the window by ${window.scrollX} px`);
      const root = document.documentElement;
      if (root.scrollWidth > root.clientWidth) {
        wide.push(`the page holds ${root.scrollWidth} px in ${root.clientWidth}`);
      }
      return {
        editor: editable !== null,
        lastShown:
          last !== undefined && last.left >= shown.left - 0.5 && last.right <= shown.right + 0.5,
        scrolled,
        table: { client: own.clientWidth, scroll: own.scrollWidth, scrolls: scrolls(own) },
        wide,
      };
    });
  const before = await widths();
  expect(before.editor, "the table stands in no editor that takes typing").toBe(true);
  expect(
    before.wide,
    "a box around the note's table, or the page, scrolls sideways at 390x664"
  ).toEqual([]);
  expect(
    before.table.scrolls && before.table.scroll > before.table.client,
    "the table's own box is no wider than what it shows, so the table does not scroll inside it"
  ).toBe(true);
  expect(before.lastShown, "the table shows its last column before it is scrolled").toBe(false);
  expect(before.scrolled, "a box around the table stands scrolled sideways").toEqual([]);
  await table.scrollIntoViewIfNeeded();
  const tableMiddle = () =>
    table.evaluate((drawn) => {
      const at = (drawn.closest("[data-markdown-table-scroll]") ?? drawn).getBoundingClientRect();
      const x = at.left + at.width / 2;
      const y = at.top + at.height / 2;
      return { onTop: document.elementFromPoint(x, y)?.closest("table") === drawn, x, y };
    });
  let last: { readonly x: number; readonly y: number } | undefined;
  await expect
    .poll(
      async () => {
        const now = await tableMiddle();
        const still = last !== undefined && now.x === last.x && now.y === last.y;
        last = now;
        return still && now.onTop;
      },
      { message: "the middle of the table is under something else the page draws" }
    )
    .toBe(true);
  const point = await tableMiddle();
  await page.mouse.move(point.x, point.y);
  await page.mouse.wheel(before.table.scroll, 0);
  await expect
    .poll(async () => (await widths()).lastShown, {
      message: "a sideways scroll over the table does not reach its last column",
    })
    .toBe(true);
  expect(
    (await widths()).scrolled,
    "a sideways scroll over the table scrolled a box around it"
  ).toEqual([]);
});

// SLOW(>=2s): a spec written, one load of its Spec tab with the editor's focus check held, a press.
test("End pressed before the editor's check of a caret a press just placed, its move not yet reported, takes the caret to the line's end", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1280 });
  await createProject({ key: PROJECT, name: "Written specs" });
  const words = "Tworeaderseditthisstatementwhoselinerunstotheendofthebox";
  const spec = await createIssue({
    force: true,
    project: PROJECT,
    spec: [
      "# A statement the reader edits",
      "",
      "## Requirements",
      "",
      ":::requirement{#r-plain}",
      words.repeat(6),
      ":::",
      "",
    ].join("\n"),
    title: "An issue whose statement the reader edits",
  });
  const rewrittenFocusChecks = await holdTheCaretRace(page);
  const editor = await openWrittenSpec(page, spec.key, words);
  await editor.blur();
  await page.locator("[data-identity-block]").evaluate((head) => {
    const text = document.createTreeWalker(head, NodeFilter.SHOW_TEXT).nextNode();
    if (text === null) throw new Error("the issue's head draws no words");
    window.getSelection()?.collapse(text, 0);
  });
  await expect(editor, "the editor holds the focus before the press").not.toBeFocused();
  await page.evaluate(() => document.dispatchEvent(new Event("hold-focus-check")));
  await pressOnWords(editor.locator('[data-block-id="r-plain"]'), words);
  await expect
    .poll(() => caretInBlock(editor, "r-plain"), {
      message: "the press did not put the caret in the statement",
    })
    .toBe(true);
  await nextFrames(page);
  expect(rewrittenFocusChecks(), "the page did not load exactly one ProseMirror focus check").toBe(
    1
  );
  expect(await heldFocusTimers(page), "the editor did not schedule exactly one focus check").toBe(
    1
  );
  await page.evaluate(() => document.documentElement.setAttribute("data-hold-caret-reports", ""));
  await page.keyboard.press("End");
  expect(await runFocusTimers(page, 1), "the editor's check did not run").toBe(0);
  const read = await caretAgainstFirstLine(page, words);
  await page.evaluate(() => document.documentElement.removeAttribute("data-hold-caret-reports"));
  expect(read.firstLineEnd, "the statement's first line draws all of it").toBeLessThan(read.length);
  expect(read.caret, "the editor's check took End's caret back from the line's end").toBe(
    read.firstLineEnd
  );
});

// SLOW(>=2s): sixty documents of another project written and renamed, a spec citing them, one load.
test("a caret pressed into a statement stays on screen while the written spec's editor draws the names its document cites", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const key = await seedCitingSpec();
  const names = await holdCitedNames(page);
  const editor = await openWrittenSpec(page, key, "Statement 12 says");
  await names.asked();
  await expect(editor, "the editor drew a cited name while its read was held").not.toContainText(
    NAMED
  );
  await pressOnWords(editor.locator(`[data-block-id="${LAST_STATEMENT}"]`), "Statement 12 says");
  await expect
    .poll(() => caretInBlock(editor, LAST_STATEMENT), {
      message: "the press did not put the caret in the statement",
    })
    .toBe(true);
  const reads = watchApiRequests(page);
  names.release();
  await expectQueriesSettled(page, reads, () =>
    expect(namedTitles(editor), "the editor did not draw every cited name").toHaveCount(
      CITED_DOCUMENTS
    )
  );
  await nextFrames(page);
  expect(
    await caretInBlock(editor, LAST_STATEMENT),
    "the editor took the caret out of the statement while it drew the names its document cites"
  ).toBe(true);
  expect(
    await caretOnScreen(editor),
    "the caret went off screen while the editor drew the names its document cites at 1440x900"
  ).toBe(true);
});

// SLOW(>=2s): sixty documents of another project written and renamed, a spec citing them, one load,
test("the words a caret pressed into a statement stands in stay still while the written spec's editor draws the names above them", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const key = await seedCitingSpec();
  const names = await holdCitedNames(page);
  const editor = await openWrittenSpec(page, key, "Statement 12 says");
  await names.asked();
  await expect(editor, "the editor drew a cited name while its read was held").not.toContainText(
    NAMED
  );
  const sampler = await editor.evaluateHandle(
    (editable, { block, limit, named, span, total }) => {
      const done = Promise.withResolvers<{
        readonly lineHeight: number;
        readonly readings: readonly CaretReading[];
      }>();
      const readings: CaretReading[] = [];
      let start: number | undefined;
      let lineHeight = 0;
      const drawnNames = () =>
        [...editable.querySelectorAll("a.dispatch-reference")].filter((title) =>
          (title.textContent ?? "").includes(named)
        ).length;
      const frame = (now: number) => {
        const selection = window.getSelection();
        const anchor = selection?.anchorNode ?? null;
        const line = anchor instanceof Element ? anchor : (anchor?.parentElement ?? null);
        const drawn = editable.querySelector(`[data-block-id="${block}"]`);
        if (start === undefined) {
          if (
            document.activeElement !== editable ||
            anchor === null ||
            drawn?.contains(anchor) !== true
          ) {
            requestAnimationFrame(frame);
            return;
          }
          start = now;
          const style = getComputedStyle(line ?? editable);
          const height = Number.parseFloat(style.lineHeight);
          lineHeight = Number.isFinite(height) ? height : 1.2 * Number.parseFloat(style.fontSize);
        }
        const box =
          (selection !== null && selection.rangeCount > 0
            ? selection.getRangeAt(0).getClientRects()[0]
            : undefined) ?? line?.getBoundingClientRect();
        const count = drawnNames();
        readings.push({
          above: (drawn?.getBoundingClientRect().top ?? Number.NaN) + window.scrollY,
          at: Math.round(now - start),
          named: count,
          scroll: window.scrollY,
          top: box?.top ?? Number.NaN,
        });
        if ((now - start < span || count < total) && now - start < limit) {
          requestAnimationFrame(frame);
          return;
        }
        done.resolve({ lineHeight, readings });
      };
      requestAnimationFrame(frame);
      return { done: done.promise };
    },
    { block: LAST_STATEMENT, limit: 20_000, named: NAMED, span: 2_000, total: CITED_DOCUMENTS }
  );
  await pressOnWords(editor.locator(`[data-block-id="${LAST_STATEMENT}"]`), "Statement 12 says");
  await expect
    .poll(() => caretInBlock(editor, LAST_STATEMENT), {
      message: "the press did not put the caret in the statement",
    })
    .toBe(true);
  names.release();
  const { lineHeight, readings } = await sampler.evaluate((armed) => armed.done);
  const first = readings[0];
  const last = readings.at(-1);
  if (first === undefined || last === undefined) {
    throw new Error("the page drew no frame with the caret in the statement");
  }
  expect(first.named, "the editor drew a cited name before the caret stood in the statement").toBe(
    0
  );
  expect(
    last.named,
    "the editor did not draw every cited name while the caret stood in the statement"
  ).toBe(CITED_DOCUMENTS);
  const path = readings
    .filter(
      (reading, index) =>
        Math.round(reading.top) !== Math.round(readings[index - 1]?.top ?? Number.NaN)
    )
    .map((reading) => `${Math.round(reading.top)} px at ${reading.at} ms`);
  expect(
    Math.max(...readings.map((reading) => Math.abs(reading.top - first.top))),
    `the caret stood ${path.join(", ")} down the window after it was in the statement, more than one line of the editor (${lineHeight} px) from where it went in, while the editor drew the names above it at 1440x900`
  ).toBeLessThanOrEqual(lineHeight);
  const grew = last.above - first.above;
  expect(
    grew,
    `the names drawn above the caret grew the page above the statement by ${grew} px, no more than a line, so the case proves nothing at 1440x900`
  ).toBeGreaterThan(lineHeight);
  const scrolled = last.scroll - first.scroll;
  expect(
    Math.abs(scrolled - grew),
    `the window scrolled by ${scrolled} px while the names grew the page above the statement by ${grew} px at 1440x900, so it did not scroll by just what keeps the statement in its place`
  ).toBeLessThanOrEqual(lineHeight);
});
