/** @stack real
 * Enter's answer time in a document of 4,392 blocks, in WebKit on an iPhone 13 and in Chromium on
 * a desktop: ten presses at the end of `Sample 3`, its third block, after the document has loaded,
 * each read from its keydown to the rendering step whose intersection reading first puts the new
 * paragraph in the viewport. Then a hit test at the paragraph's centre must find it, it must be
 * visible by `checkVisibility`, and it must hold the caret. The first press, the reader's first
 * Enter in the document, is held to the bound, and at most one of the ten may pass it, since a
 * busy host delays a single press at random. The first blocks of the document stand where its
 * first frame drew them, on the page, until it has loaded. In WebKit the style of one block put
 * into the document is read as well: it takes a few milliseconds where the browser restyles that
 * block alone, and 55 ms or more where it restyles every block. The rows read the wall clock, so
 * this is a wall-clock file (`clockSpecNames` in `e2e/configurations.ts`): it runs in
 * `webkit-alone` and `chromium-alone`, one row at a time and with no retry, on an idle host:
 *
 *   bunx playwright test --config e2e/playwright.config.ts --project=webkit-alone \
 *     --project=chromium-alone --workers=1 e2e/large-document-enter.e2e.ts
 */
import type { Page } from "@playwright/test";

import { createIssue, createProject } from "./api";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { nextFrames } from "./frames";
import { median } from "./shard-split";
import { devices, expect, type Locator, test } from "./test";
import { firstPaintFaults, type TreeFrame, takeTreeFrames } from "./tree-still";

declare global {
  interface Window {
    __enterAnswers?: number[];
    __enterShown?: boolean[];
    __firstBlocksRead?: boolean;
  }
}

const { defaultBrowserType: _phoneEngine, ...PHONE } = devices["iPhone 13"];
const { defaultBrowserType: _desktopEngine, ...DESKTOP } = devices["Desktop Chrome"];
type Profile = typeof PHONE & { screen?: (typeof PHONE)["viewport"] };

function profileOf(browserName: string): Profile {
  return browserName === "webkit" ? PHONE : DESKTOP;
}

function byEngine<K extends keyof Profile>(key: K) {
  return async (
    { browserName }: { browserName: string },
    use: (value: Profile[K]) => Promise<void>
  ): Promise<void> => {
    await use(profileOf(browserName)[key]);
  };
}

test.use({
  deviceScaleFactor: byEngine("deviceScaleFactor"),
  hasTouch: byEngine("hasTouch"),
  isMobile: byEngine("isMobile"),
  screen: byEngine("screen"),
  userAgent: byEngine("userAgent"),
  viewport: byEngine("viewport"),
});

const BLOCKS = 4_392;
const FIRST_BLOCKS = 8;
const ANSWER_MS = 200;
const PRESSES = 10;
const LATE_AT_MOST = 1;
const LATE_MS = 2 * ANSWER_MS;
const INSERT_STYLE_MS = 20;
const INSERT_SAMPLES = 5;

function block(index: number): string {
  if (index % 50 === 1) return `## Part ${index}`;
  if (index % 200 === 100) return "---";
  if (index % 50 === 25) return `> Quote ${index}`;
  return `Sample ${index}`;
}

const largeDocument = Array.from({ length: BLOCKS }, (_, index) => block(index + 1)).join("\n\n");

async function watchFirstBlocks(page: Page): Promise<void> {
  await page.addInitScript((count) => {
    const frames: TreeFrame[] = [];
    window.treeFrames = frames;
    const read = () => {
      if (window.__firstBlocksRead === true) return;
      const editor = document.querySelector('[role="textbox"][aria-label="Document editor"]');
      const rows: Record<string, { height: number; top: number }> = {};
      if (editor !== null && editor.childElementCount >= count) {
        for (const [index, block] of Array.from(editor.children).slice(0, count).entries()) {
          const box = block.getBoundingClientRect();
          rows[String(index)] = { height: box.height, top: box.top + window.scrollY };
        }
      }
      frames.push({ at: performance.now(), rows });
      requestAnimationFrame(() => setTimeout(read, 0));
    };
    requestAnimationFrame(() => setTimeout(read, 0));
  }, FIRST_BLOCKS);
}

async function watchEnter(paragraph: Locator): Promise<void> {
  await paragraph.evaluate((target) => {
    const root = target.parentElement;
    const id = target.getAttribute("data-block-id");
    if (root === null || id === null) throw new Error("the paragraph is no block of the document");
    const answers: number[] = [];
    const shown: boolean[] = [];
    window.__enterAnswers = answers;
    window.__enterShown = shown;
    let pressedAt: number | undefined;
    let sentAt: number | undefined;
    root.addEventListener(
      "keydown",
      (event) => {
        if (event.key === "Enter") pressedAt = event.timeStamp;
      },
      { capture: true }
    );
    const newParagraph = (): Element | null => {
      const split = root.querySelector(`:scope > [data-block-id="${CSS.escape(id)}"]`);
      const inserted = split?.nextElementSibling;
      const insertedId = inserted?.getAttribute("data-block-id");
      if (
        !inserted?.matches("p") ||
        inserted.textContent !== "" ||
        !insertedId ||
        insertedId === id
      )
        return null;
      return inserted;
    };
    const isShown = (drawn: Element): boolean => {
      const box = drawn.getBoundingClientRect();
      const hit = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
      const selection = document.getSelection();
      return (
        box.width > 0 &&
        box.height > 0 &&
        drawn.contains(hit) &&
        drawn.checkVisibility({ opacityProperty: true, visibilityProperty: true }) &&
        selection?.isCollapsed === true &&
        drawn.contains(selection.anchorNode)
      );
    };
    const drawing = new IntersectionObserver((entries) => {
      const startedAt = sentAt;
      const drawn = newParagraph();
      if (startedAt === undefined || drawn === null) return;
      let drawnAt: number | undefined;
      for (const entry of entries) {
        if (entry.target === drawn) drawnAt = entry.isIntersecting ? entry.time : undefined;
      }
      if (drawnAt === undefined) return;
      drawing.disconnect();
      sentAt = undefined;
      answers.push(drawnAt - startedAt);
      shown.push(isShown(drawn));
    });
    new MutationObserver(() => {
      if (pressedAt !== undefined) {
        sentAt = pressedAt;
        pressedAt = undefined;
      }
      const drawn = sentAt === undefined ? null : newParagraph();
      if (drawn !== null) drawing.observe(drawn);
    }).observe(root, {
      attributeFilter: ["data-block-id"],
      childList: true,
      subtree: true,
    });
  });
}

function styleTimesOfOneBlockPutIn(editor: Locator): Promise<number[]> {
  return editor.evaluate(
    (root, samples) =>
      Array.from({ length: samples }, () => {
        document.body.getBoundingClientRect();
        const added = document.createElement("p");
        added.append(document.createElement("br"));
        root.children[2].after(added);
        const start = performance.now();
        getComputedStyle(added).getPropertyValue("color");
        const spent = performance.now() - start;
        added.remove();
        document.body.getBoundingClientRect();
        return spent;
      }),
    INSERT_SAMPLES
  );
}

// SLOW(>=2s): Loads a document of 4,392 blocks and presses Enter ten times in it, joining each new paragraph back.
test(`Enter in a 4,392-block document, in WebKit on an iPhone 13 and in Chromium on a desktop, shows its new paragraph and caret within ${ANSWER_MS} ms at the first press and at all but ${LATE_AT_MOST} of ${PRESSES}, in WebKit the style of one block put in reads within ${INSERT_STYLE_MS} ms, the first blocks stand where the first frame drew them, and the space after a heading and the marks of a quote stay`, async ({
  browserName,
  page,
}, info) => {
  test.setTimeout(180_000);
  expect(page.viewportSize(), `the ${browserName} page has its profile's viewport`).toEqual(
    profileOf(browserName).viewport
  );
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: largeDocument,
    title: "Large document",
  });
  await watchFirstBlocks(page);
  await openSpec(page, issue.key, `Sample ${BLOCKS}`);
  const editor = documentEditor(page);
  const blocks = editor.locator(":scope > *");
  await expect(blocks).toHaveCount(BLOCKS);
  await page.evaluate(() => {
    window.__firstBlocksRead = true;
  });
  expect(
    firstPaintFaults(await takeTreeFrames(page)),
    `the first ${FIRST_BLOCKS} blocks stood on the page where the first frame that drew them drew them, until the document loaded`
  ).toEqual([]);
  const paragraph = editor.locator(":scope > p", { hasText: /^Sample 3$/ });
  await paragraph.scrollIntoViewIfNeeded();
  await watchEnter(paragraph);
  for (let press = 1; press <= PRESSES; press += 1) {
    await placeCaret(page, "after", "Sample 3", paragraph);
    await nextFrames(page);
    await page.keyboard.press("Enter");
    await expect
      .poll(() => page.evaluate(() => window.__enterAnswers?.length ?? 0), {
        message: `press ${press} drew a new paragraph in the viewport after the split one`,
      })
      .toBe(press);
    await expect(blocks).toHaveCount(BLOCKS + 1);
    await page.keyboard.press("Backspace");
    await expect(blocks).toHaveCount(BLOCKS);
    await expect(paragraph).toHaveText("Sample 3");
  }
  const { answers, shown } = await page.evaluate(() => ({
    answers: window.__enterAnswers ?? [],
    shown: window.__enterShown ?? [],
  }));
  await info.attach("Enter answers in ms", {
    body: JSON.stringify(answers),
    contentType: "application/json",
  });
  expect(
    shown,
    "at each answer a hit test found the new paragraph at its centre, it was visible, and it held the caret"
  ).toEqual(Array.from({ length: PRESSES }, () => true));
  const pressed = `${answers.map(Math.round).join(", ")} ms`;
  expect
    .soft(answers[0], `the first Enter showed its paragraph within ${ANSWER_MS} ms: ${pressed}`)
    .toBeLessThanOrEqual(ANSWER_MS);
  expect
    .soft(
      answers.filter((spent) => spent > ANSWER_MS).length,
      `at most ${LATE_AT_MOST} of ${PRESSES} presses showed their paragraph later than ${ANSWER_MS} ms: ${pressed}`
    )
    .toBeLessThanOrEqual(LATE_AT_MOST);
  expect
    .soft(
      Math.max(...answers),
      `no press showed its paragraph later than ${LATE_MS} ms: ${pressed}`
    )
    .toBeLessThanOrEqual(LATE_MS);
  if (browserName === "webkit") {
    const insertStyles = await styleTimesOfOneBlockPutIn(editor);
    await info.attach("Style of one block put in, in ms", {
      body: JSON.stringify(insertStyles),
      contentType: "application/json",
    });
    expect
      .soft(
        median(insertStyles),
        `the style of one block put into the document read within ${INSERT_STYLE_MS} ms: ${insertStyles.map((spent) => spent.toFixed(1)).join(", ")} ms`
      )
      .toBeLessThanOrEqual(INSERT_STYLE_MS);
  }

  const drawn = await editor.evaluate((root) => {
    const heading = root.querySelector(":scope > h2");
    const afterHeading = heading?.nextElementSibling;
    const plain = afterHeading?.nextElementSibling;
    const quoted = root.querySelector(":scope > blockquote > p");
    if (!afterHeading || !plain || !quoted) throw new Error("the document lost its shape");
    return {
      afterHeading: getComputedStyle(afterHeading).marginTop,
      closes: getComputedStyle(quoted, "::after").content,
      opens: getComputedStyle(quoted, "::before").content,
      plain: getComputedStyle(plain).marginTop,
    };
  });
  expect(drawn).toMatchObject({ afterHeading: "0px", closes: "close-quote", opens: "open-quote" });
  expect(drawn.plain).not.toBe("0px");
});
