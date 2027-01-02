/** @stack real two independent document readers observe structural edits and their undo. */
import { createIssue, createProject, getIssueArtifactText, listComments } from "./api";
import {
  barAction,
  documentEditor,
  documentTexts,
  openSpec,
  placeCaret,
  selectEditorText,
} from "./editor";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

async function openOutline(page: Page, spec: string, last: string) {
  await createProject({ key: "GROVE", name: "Grove" });
  const issue = await createIssue({ project: "GROVE", spec, title: "Field notes" });
  await openSpec(page, issue.key, last);
  return { editor: documentEditor(page), issue };
}

function rows(editor: Locator) {
  return editor.locator("[data-outline-selected]");
}

async function pressAndPaint(
  page: Page,
  editor: Locator,
  key: string,
  selector: string,
  words: readonly string[]
) {
  const change = await editor.evaluateHandle(
    (root, { selector, words }) => {
      const { promise, resolve } = Promise.withResolvers<{
        changed: number;
        firstFrame: number;
        elapsed: number;
      } | null>();
      const watched = setTimeout(() => resolve(null), 900);
      root.addEventListener(
        "keydown",
        (event) => {
          const start = event.timeStamp;
          const observer = new MutationObserver(() => {
            const found = Array.from(root.querySelectorAll(selector), (element) => {
              const copy = element.cloneNode(true) as Element;
              for (const chrome of copy.querySelectorAll('[contenteditable="false"]'))
                chrome.remove();
              return copy.textContent ?? "";
            });
            if (
              found.length !== words.length ||
              !found.every((word, index) => word === words[index])
            )
              return;
            clearTimeout(watched);
            observer.disconnect();
            const changed = performance.now() - start;
            requestAnimationFrame(() => {
              const firstFrame = performance.now() - start;
              requestAnimationFrame(() =>
                resolve({ changed, firstFrame, elapsed: performance.now() - start })
              );
            });
          });
          observer.observe(root, {
            attributes: true,
            childList: true,
            characterData: true,
            subtree: true,
          });
          void promise.then(() => observer.disconnect());
        },
        { capture: true, once: true }
      );
      return { result: promise };
    },
    { selector, words }
  );
  try {
    await page.keyboard.press(key);
    const timing = await change.evaluate(({ result }) => result);
    if (timing === null)
      throw new Error(`${key} did not show ${JSON.stringify(words)} in ${selector}`);
    const { changed, firstFrame, elapsed } = timing;
    expect(changed).toBeGreaterThanOrEqual(0);
    expect(
      elapsed,
      `${key} shows ${JSON.stringify(words)} within 200 ms ` +
        `(DOM changed at ${changed.toFixed(1)} ms, first frame at ${firstFrame.toFixed(1)} ms)`
    ).toBeLessThanOrEqual(200);
    test.info().annotations.push({
      type: "keyboard-paint-ms",
      description: `${key}: ${elapsed.toFixed(1)}`,
    });
  } finally {
    await change.dispose();
  }
}

async function pressAndSeeRow(page: Page, editor: Locator, key: string, text: string) {
  await pressAndPaint(page, editor, key, "[data-outline-selected]", [text]);
}

test("outline rows navigate, fold and hand focus to the next control @phone", async ({
  page,
  browser,
}, info) => {
  if (info.project.name === "chromium") await page.setViewportSize({ width: 800, height: 900 });
  const { editor, issue } = await openOutline(
    page,
    "# Pines\n\nSeedlings\n\n## Shoots\n\nNew needles\n\n# Oaks\n\nAcorns\n",
    "Acorns"
  );
  const reader = await asUser(browser, "bob");
  try {
    const other = await reader.newPage();
    await openSpec(other, issue.key, "Acorns");
    await placeCaret(page, "after", "Pines");
    await pressAndSeeRow(page, editor, "Escape", "Pines");
    await test.info().attach("selected outline row", {
      body: await editor.locator("[data-outline-selected]").screenshot(),
      contentType: "image/png",
    });
    const folded = "[data-outline-folded]";
    await pressAndPaint(page, editor, "ArrowLeft", folded, ["Pines"]);
    await expect(editor.getByText("Seedlings")).toBeHidden();
    await expect(documentEditor(other).getByText("Seedlings")).toBeVisible();
    await pressAndSeeRow(page, editor, "j", "Oaks");
    await pressAndSeeRow(page, editor, "k", "Pines");
    await pressAndPaint(page, editor, "ArrowRight", folded, []);
    await expect(editor.getByText("New needles")).toBeVisible();
    await pressAndSeeRow(page, editor, "ArrowRight", "Seedlings");
    await pressAndSeeRow(page, editor, "ArrowLeft", "Pines");
    await pressAndPaint(page, editor, "o", folded, ["Pines"]);
    await expect(editor.getByText("Seedlings")).toBeHidden();
    await pressAndPaint(page, editor, "z", folded, []);
    await expect(editor.getByText("Seedlings")).toBeVisible();
    await pressAndSeeRow(page, editor, "End", "Acorns");
    await pressAndSeeRow(page, editor, "ArrowUp", "Oaks");
    await pressAndPaint(page, editor, "Shift+ArrowDown", "[data-outline-selected]", [
      "Oaks",
      "Acorns",
    ]);
    await expect(rows(editor)).toHaveText(["Oaks", "Acorns"]);
    await pressAndSeeRow(page, editor, "Shift+ArrowUp", "Oaks");
    await expect(rows(editor)).toHaveText(["Oaks"]);
    await pressAndSeeRow(page, editor, "Home", "Pines");
    await pressAndSeeRow(page, editor, "ArrowDown", "Seedlings");
    await pressAndPaint(page, editor, "e", "[data-outline-selected]", []);
    await expect(rows(editor)).toHaveCount(0);
    await page.keyboard.type(" jkonqra2,.");
    await expect(editor.getByText("Seedlings jkonqra2,.")).toBeVisible();
    await expect(documentEditor(other).getByText("Seedlings jkonqra2,.")).toBeVisible();
    await page.keyboard.press("Escape");
    await page.keyboard.press("Escape");
    await expect(page.getByRole("button", { name: "Referenced by", exact: true })).toBeFocused();
    await expect(rows(editor)).toHaveCount(0);
  } finally {
    await reader.close();
  }
});

test("outline rows fold and save the selected row's foldable children with Shift+Left @phone", async ({
  page,
}) => {
  const { editor, issue } = await openOutline(
    page,
    "# Pines\n\nSeedlings\n\n## Shoots\n\nNew needles\n\n### Branches\n\nBuds\n\n# Oaks\n\nAcorns\n",
    "Acorns"
  );
  await placeCaret(page, "after", "Pines");
  await pressAndSeeRow(page, editor, "Escape", "Pines");
  await pressAndPaint(page, editor, "Shift+ArrowLeft", "[data-outline-folded]", ["Shoots"]);
  await expect(rows(editor)).toHaveText(["Pines"]);
  await expect(editor.getByText("Seedlings")).toBeVisible();
  await expect(editor.getByText("New needles")).toBeHidden();
  await expect(editor.getByText("Acorns")).toBeVisible();
  await openSpec(page, issue.key, "Acorns");
  await expect(editor.locator("[data-outline-folded]")).toHaveText(["Shoots"]);
  await expect(editor.getByText("Seedlings")).toBeVisible();
});

test("outline rows clear saved folds with Shift+Right after a block link reveals them @phone", async ({
  page,
}) => {
  const { editor, issue } = await openOutline(
    page,
    "# Pines\n\n## Shoots\n\nNew needles\n\n## Boughs\n\nBuds\n\n# Oaks\n\nAcorns\n",
    "Acorns"
  );
  const needles = editor.locator("p").filter({ hasText: "New needles" });
  await expect(needles).toHaveAttribute("data-block-id", /\S/);
  const address = await needles.getAttribute("data-block-id");
  if (!address) throw new Error("The nested paragraph has no block address");

  for (const name of ["Boughs", "Shoots", "Pines", "Oaks"]) {
    await placeCaret(page, "after", name);
    await pressAndSeeRow(page, editor, "Escape", name);
    await page.keyboard.press("o");
    await expect(editor.locator("h1, h2").filter({ hasText: name })).toHaveAttribute(
      "data-outline-folded",
      ""
    );
  }

  await page.goto(`/issues/${issue.key}/spec#b-${encodeURIComponent(address)}`);
  await expect(needles).toBeInViewport();
  const folded = editor.locator("[data-outline-folded]");
  await expect(folded).toHaveText(["Boughs", "Oaks"]);
  await placeCaret(page, "after", "Pines");
  await pressAndSeeRow(page, editor, "Escape", "Pines");
  await pressAndPaint(page, editor, "Shift+ArrowRight", "[data-outline-folded]", ["Oaks"]);
  await expect(editor.getByText("Buds")).toBeVisible();

  await openSpec(page, issue.key, "Pines");
  await expect(folded).toHaveText(["Oaks"]);
  await expect(needles).toBeVisible();
  await expect(editor.getByText("Buds")).toBeVisible();
  await expect(editor.getByText("Acorns")).toBeHidden();
});

test("paragraph indentation syncs as nested bullets and keeps block IDs", async ({
  page,
  browser,
}) => {
  const { editor, issue } = await openOutline(page, "Conifers\n\nLarches\n\nCedars\n", "Cedars");
  const reader = await asUser(browser, "bob");
  try {
    const other = await reader.newPage();
    await openSpec(other, issue.key, "Cedars");
    const larch = editor.getByText("Larches", { exact: true });
    await expect(larch).toHaveAttribute("data-block-id", /.+/);
    const id = await larch.getAttribute("data-block-id");
    await placeCaret(page, "after", "Larches");
    await pressAndPaint(page, editor, "Tab", "li li > p", ["Larches"]);
    const selector = "li li > p";
    await expect(editor.locator(selector)).toHaveText("Larches");
    const remote = documentEditor(other).locator(selector);
    await expect.poll(() => documentTexts(remote)).toEqual(["Larches"]);
    expect(await remote.getAttribute("data-block-id")).toBe(id);
    await expect
      .poll(async () => (await getIssueArtifactText(issue.key, "spec")).markdown)
      .toMatch(/^[*-] Conifers\n+ +[*-] Larches/m);
    await pressAndPaint(page, editor, "Shift+Tab", "li li > p", []);
    await expect
      .poll(() => documentTexts(documentEditor(other).locator("li > p")))
      .toEqual(["Conifers", "Larches"]);
  } finally {
    await reader.close();
  }
});

test("a row keeps its ID when split at its start and joins with exact text @phone", async ({
  page,
  browser,
}) => {
  const { editor, issue } = await openOutline(page, "Pineapple\n\nCoconut\n", "Coconut");
  const reader = await asUser(browser, "bob");
  try {
    const other = await reader.newPage();
    await openSpec(other, issue.key, "Coconut");
    const paragraph = editor.getByText("Pineapple", { exact: true });
    await expect(paragraph).toHaveAttribute("data-block-id", /.+/);
    const id = await paragraph.getAttribute("data-block-id");
    await placeCaret(page, "before", "Pineapple");
    await pressAndPaint(page, editor, "Enter", ":scope > p", ["", "Pineapple", "Coconut"]);
    const peerRows = documentEditor(other).locator(":scope > p");
    await expect.poll(() => documentTexts(peerRows)).toEqual(["", "Pineapple", "Coconut"]);
    expect(await paragraph.getAttribute("data-block-id")).toBe(id);
    expect(
      await paragraph.evaluate((element) => {
        const selection = element.ownerDocument.getSelection();
        return selection?.isCollapsed && element.contains(selection.anchorNode)
          ? selection.anchorOffset
          : null;
      }),
      "the caret stays at the start of the original row"
    ).toBe(0);
    await placeCaret(page, "after", "Pine");
    await pressAndPaint(page, editor, "Enter", ":scope > p", ["", "Pine", "apple", "Coconut"]);
    await expect.poll(() => documentTexts(peerRows)).toEqual(["", "Pine", "apple", "Coconut"]);
    await pressAndPaint(page, editor, "Backspace", ":scope > p", ["", "Pineapple", "Coconut"]);
    await expect.poll(() => documentTexts(peerRows)).toEqual(["", "Pineapple", "Coconut"]);
    expect(await paragraph.getAttribute("data-block-id")).toBe(id);
  } finally {
    await reader.close();
  }
});

test("outline rows keep a saved fold when a peer splits a list continuation @phone", async ({
  page,
  browser,
}) => {
  const { editor, issue } = await openOutline(
    page,
    "- Parent words\n\n  Morethicket\n\n  - Child words\n- Sibling\n\nTail note\n",
    "Tail note"
  );
  const parent = editor.locator(":scope > ul > li").first();
  await expect(parent).toHaveAttribute("data-block-id", /.+/);
  const id = await parent.getAttribute("data-block-id");
  await placeCaret(page, "after", "Parent words");
  await pressAndPaint(page, editor, "Escape", "[data-outline-selected] > p", [
    "Parent words",
    "Morethicket",
  ]);
  await pressAndPaint(page, editor, "ArrowLeft", "[data-outline-folded] > p:first-of-type", [
    "Parent words",
  ]);
  await openSpec(page, issue.key, "Tail note");
  await expect(parent).toHaveAttribute("data-outline-folded", "");
  await page.goto("about:blank");

  const reader = await asUser(browser, "bob");
  try {
    const peer = await reader.newPage();
    await openSpec(peer, issue.key, "Tail note");
    const peerEditor = documentEditor(peer);
    await placeCaret(peer, "after", "More", peerEditor.getByText("Morethicket", { exact: true }));
    const paragraphs = ":scope > ul > li:first-child > p";
    await pressAndPaint(peer, peerEditor, "Enter", paragraphs, ["Parent words", "More", "thicket"]);
    await expect
      .poll(async () => (await getIssueArtifactText(issue.key, "spec")).markdown)
      .toMatch(/^ +thicket$/m);

    await openSpec(page, issue.key, "Tail note");
    await expect(parent).toHaveAttribute("data-block-id", id ?? "");
    await expect(parent).toHaveAttribute("data-outline-folded", "");
    const descendants = parent.locator(":scope > p:not(:first-of-type), :scope > ul > li > p");
    await expect.poll(() => documentTexts(descendants)).toEqual(["More", "thicket", "Child words"]);
    await expect(descendants.filter({ visible: true })).toHaveCount(0);
    await expect(editor.getByText("Sibling", { exact: true })).toBeVisible();
  } finally {
    await reader.close();
  }
});

for (const { kind, spec, selector, foldSelector } of [
  {
    kind: "list item",
    spec: "- Parentword\n  - Child words\n- Sibling\n\nTail note\n",
    selector: ":scope > ul > li > p:first-of-type",
    foldSelector: "[data-outline-folded] > p:first-of-type",
  },
  {
    kind: "heading",
    spec: "# Parentword\n\nChild words\n\n## Deeper\n\nMore words\n\n# Sibling\n\nTail note\n",
    selector: ":scope > h1",
    foldSelector: "h1[data-outline-folded]",
  },
]) {
  test(`outline rows join a split ${kind} ahead of its hidden children @phone`, async ({
    page,
    browser,
  }) => {
    const { editor, issue } = await openOutline(page, spec, "Tail note");
    const title = editor.locator(selector).first();
    await expect(title).toHaveAttribute("data-block-id", /.+/);
    const id = await title.getAttribute("data-block-id");
    await placeCaret(page, "after", "Parentword");
    await page.keyboard.press("Escape");
    await pressAndPaint(page, editor, "ArrowLeft", foldSelector, ["Parentword"]);
    const child = editor.getByText("Child words", { exact: true });
    await expect(child).toBeHidden();
    const reader = await asUser(browser, "bob");
    try {
      const peer = await reader.newPage();
      await openSpec(peer, issue.key, "Tail note");
      const peerRows = documentEditor(peer).locator(selector);
      await placeCaret(page, "after", "Parent", title);
      await pressAndPaint(page, editor, "Enter", selector, ["Parent", "word", "Sibling"]);
      await expect.poll(() => documentTexts(peerRows)).toEqual(["Parent", "word", "Sibling"]);
      await pressAndPaint(page, editor, "Backspace", selector, ["Parentword", "Sibling"]);
      await expect.poll(() => documentTexts(peerRows)).toEqual(["Parentword", "Sibling"]);
      await expect(child).toBeHidden();
      await expect(title).toHaveAttribute("data-block-id", id ?? "");
      await expect
        .poll(async () => (await getIssueArtifactText(issue.key, "spec")).markdown)
        .toMatch(/Parentword$/m);
      await openSpec(page, issue.key, "Tail note");
      await expect(child).toHaveCount(1);
      await expect(child).toBeHidden();
      await expect(title).toHaveAttribute("data-block-id", id ?? "");
    } finally {
      await reader.close();
    }
  });
}

test("moving several outline rows keeps the word comment and undoes in one step", async ({
  page,
  browser,
}) => {
  const { editor, issue } = await openOutline(
    page,
    "# Marsh\n\nBlue heron\n\n# Woods\n\nTall pine\n\n# Dunes\n",
    "Dunes"
  );
  const reader = await asUser(browser, "bob");
  try {
    const other = await reader.newPage();
    await openSpec(other, issue.key, "Dunes");
    const peer = documentEditor(other);
    await selectEditorText(page, "Blue heron");
    await barAction(page, "Comment");
    const form = page.getByRole("form", { name: "Comment composer" });
    await form.getByLabel("Comment").fill("Check the field guide.");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    const mark = editor.locator('span[data-proof="comment"][data-id]');
    await expect(mark).toHaveText("Blue heron");
    const markId = await mark.getAttribute("data-id");
    const blockId = await editor
      .locator("p", { hasText: "Blue heron" })
      .getAttribute("data-block-id");
    expect(markId).toBeTruthy();
    expect(blockId).toBeTruthy();
    const mac = await page.evaluate(() => navigator.userAgent.includes("Mac"));
    const move = mac ? "Meta+Shift" : "Alt+Shift";
    await placeCaret(page, "after", "Marsh");
    await pressAndSeeRow(page, editor, "Escape", "Marsh");
    await page.keyboard.press("Shift+ArrowDown");
    await expect(rows(editor)).toHaveCount(2);
    await pressAndPaint(page, editor, `${move}+ArrowDown`, "h1", ["Woods", "Marsh", "Dunes"]);
    await expect.poll(() => documentTexts(peer.locator("h1"))).toEqual(["Woods", "Marsh", "Dunes"]);
    const remoteMark = peer.locator(`span[data-id="${markId}"]`);
    await expect(remoteMark).toHaveText("Blue heron");
    const movedBody = peer
      .getByRole("heading", { name: "Marsh" })
      .locator("xpath=following-sibling::*[1]");
    await expect(movedBody).toHaveAttribute("data-block-id", blockId ?? "");
    await expect(movedBody.locator(`span[data-id="${markId}"]`)).toHaveText("Blue heron");
    const anchor = { block_id: blockId, mark_id: markId, quote: "Blue heron" };
    await expect
      .poll(() => listComments(issue.key, issue.primary_artifact_id))
      .toEqual(
        expect.arrayContaining([
          expect.objectContaining({ anchor: expect.objectContaining(anchor) }),
        ])
      );
    await pressAndPaint(page, editor, "u", "h1", ["Marsh", "Woods", "Dunes"]);
    await expect.poll(() => documentTexts(peer.locator("h1"))).toEqual(["Marsh", "Woods", "Dunes"]);
    await expect(remoteMark).toHaveText("Blue heron");
    await expect(rows(editor)).toHaveText(["Marsh", "Blue heron"]);
    await placeCaret(page, "after", "Woods");
    await page.keyboard.press("Escape");
    await page.keyboard.press("Shift+ArrowDown");
    await pressAndPaint(page, editor, "Delete", "h1", ["Marsh", "Dunes"]);
    await expect.poll(() => documentTexts(peer.locator("h1"))).toEqual(["Marsh", "Dunes"]);
    await expect(peer.getByText("Tall pine")).toHaveCount(0);
    await pressAndPaint(page, editor, "u", "h1", ["Marsh", "Woods", "Dunes"]);
    await expect(peer.getByText("Tall pine")).toBeVisible();
  } finally {
    await reader.close();
  }
});

test("Enter edits a selected heading and Tab changes its level without taking its ID", async ({
  page,
  browser,
}) => {
  const { editor, issue } = await openOutline(
    page,
    "# Garden\n\nNotes\n\n| Seed | Count |\n| --- | --- |\n| Poppy | Twelve |\n",
    "Twelve"
  );
  const reader = await asUser(browser, "bob");
  try {
    const other = await reader.newPage();
    await openSpec(other, issue.key, "Twelve");
    const peer = documentEditor(other);
    const heading = editor.getByRole("heading", { name: "Garden" });
    await expect(heading).toHaveAttribute("data-block-id", /.+/);
    const id = await heading.getAttribute("data-block-id");
    await placeCaret(page, "before", "Garden");
    await pressAndSeeRow(page, editor, "Escape", "Garden");
    await pressAndPaint(page, editor, "Enter", "[data-outline-selected]", []);
    await page.keyboard.type(" beds");
    await expect(peer.getByRole("heading", { name: "Garden beds", level: 1 })).toBeVisible();
    await pressAndPaint(page, editor, "Tab", "h2", ["Garden beds"]);
    const moved = peer.getByRole("heading", { name: "Garden beds", level: 2 });
    await expect(moved).toBeVisible();
    expect(await moved.getAttribute("data-block-id")).toBe(id);
    await page.keyboard.press("Escape");
    await pressAndPaint(page, editor, "Shift+Tab", "h1", ["Garden beds"]);
    await expect(peer.getByRole("heading", { name: "Garden beds", level: 1 })).toBeVisible();

    await placeCaret(page, "after", "Poppy");
    await page.keyboard.press("Tab");
    await page.keyboard.type("Pots");
    await expect.poll(() => documentTexts(peer.locator("td"))).toEqual(["Poppy", "Pots"]);
  } finally {
    await reader.close();
  }
});

async function waitForRowPaint(row: Locator) {
  await expect(row).toBeVisible();
  await row.evaluate(
    () =>
      new Promise<void>((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(() => resolve()))
      )
  );
}

async function openWithOutlineLinkFocused(page: Page) {
  const { editor, issue } = await openOutline(
    page,
    "[Seed catalogue](https://example.com/seeds) and [Field guide](https://example.com/guide)\n\nPoppy",
    "Poppy"
  );
  await waitForRowPaint(editor.getByRole("link", { name: "Seed catalogue" }));
  await placeCaret(page, "after", "Seed catalogue");
  await pressAndSeeRow(page, editor, "Escape", "Seed catalogue and Field guide");
  for (const link of ["Seed catalogue", "Field guide", "Seed catalogue"]) {
    await page.keyboard.press("f");
    await expect(editor.getByRole("link", { name: link })).toBeFocused();
  }
  return { editor, issue };
}

test("selected rows hand link focus back and accept page chords @phone", async ({ page }) => {
  const { editor, issue } = await openWithOutlineLinkFocused(page);
  await pressAndSeeRow(page, editor, "j", "Poppy");
  await expect(editor).toBeFocused();
  await pressAndPaint(page, editor, "Enter", "[data-outline-selected]", []);
  await page.keyboard.press("Escape");
  await page.keyboard.press("t");
  await page.keyboard.press("v");
  await expect(page).toHaveURL(/\/activity(?:[?#]|$)/);
  await openSpec(page, issue.key, "Poppy");
  await waitForRowPaint(editor.getByText("Poppy", { exact: true }));
  await placeCaret(page, "after", "Poppy");
  await pressAndSeeRow(page, editor, "Escape", "Poppy");
  await page.keyboard.press("g");
  await page.keyboard.press("s");
  await expect(page).toHaveURL(/\/settings(?:[?#]|$)/);
});

test("outline rows detect a delayed frame after link focus @phone", async ({ page }, info) => {
  test.skip(
    info.project.name !== "webkit-iphone",
    "This control reproduces the iPhone WebKit delay."
  );
  const { editor } = await openWithOutlineLinkFocused(page);
  await editor.getByText("Poppy", { exact: true }).evaluate((row) => {
    const observer = new MutationObserver(() => {
      if (!row.hasAttribute("data-outline-selected")) return;
      observer.disconnect();
      queueMicrotask(() => {
        let now = performance.now();
        const end = now + 550;
        while (now < end) now = performance.now();
      });
    });
    observer.observe(row, { attributeFilter: ["data-outline-selected"] });
  });
  await expect(pressAndSeeRow(page, editor, "j", "Poppy")).rejects.toThrow(
    'j shows ["Poppy"] within 200 ms'
  );
});

test("Enter opens focused outline links and f cycles through a resolved reference", async ({
  page,
}) => {
  await createProject({ key: "GROVE", name: "Grove" });
  const target = await createIssue({
    project: "GROVE",
    spec: "Planting notes.",
    title: "Field guide",
  });
  const source = await createIssue({
    project: "GROVE",
    spec: `[Seed catalogue](/issues/${target.key}) or dispatch://${target.key}\n\nPoppy`,
    title: "Field notes",
  });
  const address = new RegExp(`/issues/${target.key}(?:[/?#]|$)`);
  const selectFirst = async () => {
    await openSpec(page, source.key, "Poppy");
    const editor = documentEditor(page);
    await expect(editor.locator("a.dispatch-reference")).toBeVisible();
    await placeCaret(page, "after", "Seed catalogue");
    await page.keyboard.press("Escape");
    await expect(rows(editor)).toHaveCount(1);
    return editor;
  };

  const editor = await selectFirst();
  const catalogue = editor.getByRole("link", { name: "Seed catalogue" });
  await page.keyboard.press("f");
  await expect(catalogue).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(address);

  const reopened = await selectFirst();
  const reference = reopened.locator("a.dispatch-reference");
  await page.keyboard.press("f");
  await page.keyboard.press("f");
  await expect(reference).toBeFocused();
  await page.keyboard.press("f");
  await expect(catalogue).toBeFocused();
  await page.keyboard.press("f");
  await page.keyboard.press("Escape");
  await expect(reopened).toBeFocused();
  await page.keyboard.press("f");
  await page.keyboard.press("f");
  await expect(reference).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(address);
});
