/** @stack real asserts inside the live document editor */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";

import { answerAsk, createComment, createIssue, createProject } from "./api";
import { documentEditor, indexedBlockAsk } from "./editor";
import { expect, type Locator, type Page, test } from "./test";
import { centerOf } from "./touch";
import { withAlice } from "./users";

function itemWith(scope: Locator, text: string): Locator {
  return scope
    .getByRole("listitem")
    .filter({ hasNot: scope.page().getByRole("listitem"), hasText: text });
}

async function boxAndFirstLine(
  item: Locator
): Promise<{ box: { top: number; bottom: number }; line: { top: number; bottom: number } }> {
  return item.evaluate((li) => {
    const box = li.querySelector('input[type="checkbox"]');
    if (box === null) {
      throw new Error("the item holds no checkbox");
    }
    const walker = document.createTreeWalker(li, NodeFilter.SHOW_TEXT, (node) =>
      (node.textContent ?? "").trim() === "" ? NodeFilter.FILTER_SKIP : NodeFilter.FILTER_ACCEPT
    );
    const text = walker.nextNode();
    if (text === null) {
      throw new Error("the item holds no text");
    }
    const range = document.createRange();
    range.selectNodeContents(text);
    const line = range.getClientRects()[0];
    if (line === undefined) {
      throw new Error("the item's text sets no line");
    }
    const boxRect = box.getBoundingClientRect();
    return {
      box: { bottom: boxRect.bottom, top: boxRect.top },
      line: { bottom: line.bottom, top: line.top },
    };
  });
}

async function expectBoxOnTextLine(item: Locator): Promise<void> {
  const { box, line } = await boxAndFirstLine(item);
  expect(box.bottom - box.top).toBeGreaterThan(0);
  expect(box.top).toBeLessThan(line.bottom);
  expect(line.top).toBeLessThan(box.bottom);
}

async function expectTaskBoxes(scope: Locator, tickedText: string, untickedText: string) {
  await expect(scope.getByRole("checkbox")).toHaveCount(2);
  const ticked = itemWith(scope, tickedText);
  const unticked = itemWith(scope, untickedText);
  const tickedBox = ticked.getByRole("checkbox");
  const untickedBox = unticked.getByRole("checkbox");
  await expect(tickedBox).toBeChecked();
  await expect(tickedBox).toBeDisabled();
  await expect(untickedBox).not.toBeChecked();
  await expect(untickedBox).toBeDisabled();
  await expect(ticked).toHaveCSS("list-style-type", "none");
  await expect(unticked).toHaveCSS("list-style-type", "none");
  for (const box of [tickedBox, untickedBox]) {
    await expect(box).toHaveCSS("width", "16px");
    await expect(box).toHaveCSS("height", "16px");
  }
  return { ticked, tickedBox, unticked, untickedBox };
}

const BOX_SHOT_PADDING = 4;
const BACKGROUND_RING = 2;
const INK_CONTRAST = 96;

const STEADY_SHOT_ATTEMPTS = 10;

type Rect = { height: number; width: number; x: number; y: number };

async function steadyShotOf(box: Locator): Promise<{ clip: Rect; rect: Rect; shot: Buffer }> {
  let previous: { rect: Rect; shot: Buffer } | undefined;
  for (let attempt = 0; attempt < STEADY_SHOT_ATTEMPTS; attempt++) {
    await box.scrollIntoViewIfNeeded();
    const rect = await box.boundingBox();
    if (rect === null) throw new Error("the checkbox is not on the page");
    const x = Math.floor(rect.x - BOX_SHOT_PADDING);
    const y = Math.floor(rect.y - BOX_SHOT_PADDING);
    const clip = {
      height: Math.ceil(rect.y + rect.height + BOX_SHOT_PADDING) - y,
      width: Math.ceil(rect.x + rect.width + BOX_SHOT_PADDING) - x,
      x,
      y,
    };
    const shot = await box.page().screenshot({ animations: "disabled", clip });
    if (
      previous?.shot.equals(shot) &&
      previous.rect.x === rect.x &&
      previous.rect.y === rect.y &&
      previous.rect.width === rect.width &&
      previous.rect.height === rect.height
    ) {
      return { clip, rect, shot };
    }
    previous = { rect, shot };
  }
  throw new Error(`the checkbox never held still for two shots in ${STEADY_SHOT_ATTEMPTS}`);
}

async function inkedShareOfMiddle(box: Locator): Promise<number> {
  const { clip, rect, shot } = await steadyShotOf(box);
  return box.page().evaluate(
    async ({ base64, clip, contrast, rect, ring }) => {
      const bytes = Uint8Array.from(atob(base64), (char) => char.charCodeAt(0));
      const bitmap = await createImageBitmap(new Blob([bytes], { type: "image/png" }));
      const { height, width } = bitmap;
      const context = new OffscreenCanvas(width, height).getContext("2d");
      if (!context) throw new Error("no 2d context to decode a box's shot");
      context.drawImage(bitmap, 0, 0);
      const { data } = context.getImageData(0, 0, width, height);
      const scale = width / clip.width;
      if (height !== Math.round(clip.height * scale)) {
        throw new Error(`a ${clip.width}x${clip.height} clip shot as ${width}x${height}`);
      }
      const ringChannels: number[][] = [[], [], []];
      for (let py = 0; py < height; py++) {
        for (let px = 0; px < width; px++) {
          if (px >= ring && py >= ring && px < width - ring && py < height - ring) continue;
          for (let c = 0; c < 3; c++) ringChannels[c].push(data[(py * width + px) * 4 + c]);
        }
      }
      const background = ringChannels.map(
        (values) => values.sort((a, b) => a - b)[values.length >> 1]
      );
      const left = Math.ceil((rect.x - clip.x + rect.width / 4) * scale);
      const right = Math.floor((rect.x - clip.x + (rect.width * 3) / 4) * scale);
      const top = Math.ceil((rect.y - clip.y + rect.height / 4) * scale);
      const bottom = Math.floor((rect.y - clip.y + (rect.height * 3) / 4) * scale);
      let inked = 0;
      for (let py = top; py < bottom; py++) {
        for (let px = left; px < right; px++) {
          const at = (py * width + px) * 4;
          const strongest = Math.max(
            ...background.map((value, c) => Math.abs(data[at + c] - value))
          );
          if (strongest >= contrast) inked++;
        }
      }
      return inked / ((right - left) * (bottom - top));
    },
    {
      base64: shot.toString("base64"),
      clip,
      contrast: INK_CONTRAST,
      rect,
      ring: BACKGROUND_RING,
    }
  );
}

async function expectTickedFilledUntickedEmpty(
  tickedBox: Locator,
  untickedBox: Locator
): Promise<void> {
  const ticked = await inkedShareOfMiddle(tickedBox);
  const unticked = await inkedShareOfMiddle(untickedBox);
  expect(ticked, "share of the ticked box's middle that is ink").toBeGreaterThanOrEqual(0.25);
  expect(unticked, "share of the unticked box's middle that is ink").toBeLessThanOrEqual(0.05);
}

async function seedChecklist(): Promise<{ commentId: string; issueKey: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Release checklist" });
  const comment = await createComment(
    issue.key,
    { body: "Release checklist:\n\n- [x] Tag the build\n- [ ] Publish the notes\n" },
    { as: "agent" }
  );
  return { commentId: comment.id, issueKey: issue.key };
}

async function openChecklistThread(
  page: Page,
  { commentId, issueKey }: { commentId: string; issueKey: string }
): Promise<Locator> {
  await page.goto(`/issues/${issueKey}/conversation`);
  const turn = page.locator(`[data-turn="comment:${commentId}"]`);
  await expect(turn.getByText("Tag the build")).toBeVisible();
  await turn.getByRole("button", { name: "Expand thread" }).click();
  return turn;
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`a comment's ticked and unticked task items show a ticked and an unticked checkbox (${colorScheme})`, async ({
    browser,
  }, testInfo) => {
    const checklist = await seedChecklist();
    await withAlice(browser, async (page) => {
      await page.emulateMedia({ colorScheme });
      const thread = await openChecklistThread(page, checklist);
      const { ticked, tickedBox, unticked, untickedBox } = await expectTaskBoxes(
        thread,
        "Tag the build",
        "Publish the notes"
      );

      await ticked.scrollIntoViewIfNeeded();
      await expectBoxOnTextLine(ticked);
      await expectBoxOnTextLine(unticked);
      await expectTickedFilledUntickedEmpty(tickedBox, untickedBox);

      const { x, y } = await centerOf(tickedBox);
      await page.mouse.click(x, y);
      await expect(tickedBox).toBeChecked();
      await expect(untickedBox).not.toBeChecked();

      await thread.screenshot({ path: testInfo.outputPath(`task-items-${colorScheme}.png`) });
    });
  });

  test(`under forced colors a comment's ticked and unticked task items still look different (${colorScheme})`, async ({
    browser,
  }, testInfo) => {
    const checklist = await seedChecklist();
    await withAlice(browser, async (page) => {
      await page.emulateMedia({ colorScheme, forcedColors: "active" });
      const thread = await openChecklistThread(page, checklist);
      const { tickedBox, untickedBox } = await expectTaskBoxes(
        thread,
        "Tag the build",
        "Publish the notes"
      );

      await expectTickedFilledUntickedEmpty(tickedBox, untickedBox);

      await thread.screenshot({
        path: testInfo.outputPath(`task-items-forced-${colorScheme}.png`),
      });
    });
  });
}

test("a document's task items keep each checkbox on its text's line", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: fixture("tasks").markdown,
    title: "Meeting",
  });
  await withAlice(browser, async (page) => {
    await page.goto(`/issues/${issue.key}`);
    const editor = documentEditor(page);
    await expect(editor.getByRole("checkbox")).toHaveCount(2, { timeout: 0 });
    for (const label of ["unchecked", "checked"]) {
      const words = page.getByText(label, { exact: true });
      const item = editor.getByRole("listitem").filter({ has: words });
      await expect(item.locator("p")).toBeVisible({ timeout: 0 });
      await expect(item.locator("p")).toHaveCSS("display", "inline", { timeout: 0 });
      await expectBoxOnTextLine(item);
    }
  });
});

test("a reply under a decision inside a document shows the checkboxes with no bullet", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: 'Intro.\n\n:::ask{#naming urgency="med" multiple="false"}\nWhich alias?\n\n- short\n- long\n:::\n\nAfter.\n',
    title: "Alias decision",
  });
  const blockAsk = await indexedBlockAsk(issue.key, "naming");
  await answerAsk(
    blockAsk.id,
    { expected_edited_at: null, selected: ["short"], text: "Short it is." },
    { login: "bob" }
  );
  await createComment(
    issue.key,
    { ask_id: blockAsk.id, body: "- [x] alias added\n- [ ] docs updated" },
    { as: "agent" }
  );

  await withAlice(browser, async (page) => {
    await page.goto(`/issues/${issue.key}`);
    const block = documentEditor(page).locator('[data-dispatch-ask-block="naming"]');
    const thread = block.getByTestId(`thread-${blockAsk.id}`);
    await expect(thread.getByText("alias added")).toBeVisible();
    await expectTaskBoxes(thread, "alias added", "docs updated");

    await thread.screenshot({ path: testInfo.outputPath("task-items-ask-footer.png") });
  });
});
