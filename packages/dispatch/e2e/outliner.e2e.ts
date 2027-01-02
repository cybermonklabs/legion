/** @stack real the live document room relays two readers' moves, peer edits and Undo/Redo, and
 * stores the document whose token the rows read back */
import {
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifactText,
  listComments,
  patchIssue,
  uploadIssueFile,
} from "./api";
import {
  barAction,
  documentEditor,
  documentTexts,
  installEditorHandles,
  marginCard,
  openSpec,
  openSpecAndAwaitHeadingIds,
  paste,
  placeCaret,
  selectEditorQuote,
  selectEditorText,
} from "./editor";
import { versionPath } from "./file-kinds";
import { withFontlessPage } from "./fontless";
import { type Item, listItems } from "./list-items";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import {
  measureOutlineEnter,
  observeOutlinePaint,
  outlineTimingFixtures,
  setOutlineTimingViewport,
} from "./outline-timing";
import { settledValue, standingValue } from "./settled";
import { devices, expect, type Locator, type Page, test } from "./test";
import { pressFinger } from "./touch";
import { asUser, signIn } from "./users";

async function keys(page: Page) {
  const mac = await page.evaluate(() => navigator.userAgent.includes("Mac"));
  return {
    move: mac ? "Meta+Shift" : "Alt+Shift",
    mod: mac ? "Meta" : "Control",
  };
}

async function openOutliner(page: Page, spec: string, last: string) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title: "Outliner actions" });
  await openSpec(page, issue.key, last);
  return { editor: documentEditor(page), issue };
}

async function blockControl(
  page: Page,
  source: Locator,
  name?: string,
  { click = true }: { click?: boolean } = {}
) {
  if (click) await source.click();
  await source.hover();
  const controls = page.locator(".proof-outline-controls:visible");
  const id = await settledValue("source block ID", () =>
    source.evaluate((element) => (element.closest("li") ?? element).getAttribute("data-block-id"))
  );
  if (!id) throw new Error("The target block has no stable ID");
  await expect(controls).toHaveAttribute("data-outline-block-id", id);
  return name === undefined
    ? controls.locator('button[draggable="true"]')
    : controls.getByRole("button", { name, exact: true });
}

async function dragBlock(page: Page, source: Locator, target: Locator, edge: "before" | "after") {
  const coarse = await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches);
  if (coarse) await source.tap();
  const handle = await blockControl(page, source, undefined, { click: !coarse });
  const centerBoth = async () => {
    const targetElement = await target.elementHandle();
    try {
      await source.evaluate((element, other) => {
        const start = element.getBoundingClientRect();
        const end = other.getBoundingClientRect();
        for (let scroll = element.parentElement; scroll; scroll = scroll.parentElement) {
          if (
            scroll.contains(other) &&
            /^(auto|scroll)$/.test(getComputedStyle(scroll).overflowY) &&
            scroll.scrollHeight > scroll.clientHeight
          ) {
            const { top, bottom } = scroll.getBoundingClientRect();
            const center = (Math.max(0, top) + Math.min(innerHeight, bottom)) / 2;
            scroll.scrollBy({ behavior: "instant", top: (start.top + end.top) / 2 - center });
            return;
          }
        }
        window.scrollBy({ behavior: "instant", top: (start.top + end.top - innerHeight) / 2 });
      }, targetElement);
    } finally {
      await targetElement.dispose();
    }
  };
  await centerBoth();
  const pointHits = (locator: Locator, point: { x: number; y: number }) =>
    locator.evaluate(
      (element, { x, y }) => element.contains(document.elementFromPoint(x, y)),
      point
    );
  const readEndpoints = () =>
    standingValue("both drag endpoints hit visible elements", async () => {
      const [start, end] = await Promise.all([handle.boundingBox(), target.boundingBox()]);
      if (!start || !end) return null;
      const from = { x: start.x + start.width / 2, y: start.y + start.height / 2 };
      const to = {
        x: end.x + end.width / 2,
        y: edge === "before" ? end.y + 2 : end.y + end.height - 2,
      };
      const hit = await Promise.all([pointHits(handle, from), pointHits(target, to)]);
      return hit.every(Boolean) ? { end, from, start, to } : null;
    });
  const initial = await readEndpoints();
  const { start } = initial;
  let { end, from, to } = initial;
  expect(start.x).toBeGreaterThanOrEqual(0);
  if (coarse) expect(start.height).toBeGreaterThanOrEqual(44);
  const dropOffset = await target.evaluate((element, edge) => {
    const own = element.getBoundingClientRect();
    const row = (element.closest("li") ?? element).getBoundingClientRect();
    return edge === "before" ? row.top - own.top : row.bottom - own.top;
  }, edge);
  const textLeft = await source.evaluate((element) => {
    const left = element.getBoundingClientRect().left;
    return element.matches(".proof-outline-unindented-paragraph:not([data-proof-block-highlight])")
      ? left + Number.parseFloat(getComputedStyle(element).paddingLeft)
      : left;
  });
  expect(start.x + start.width).toBeLessThanOrEqual(textLeft);
  const line = page.locator(".proof-outline-drop-line");
  let lift: (() => Promise<void>) | undefined;
  if (coarse && page.context().browser()?.browserType().name() === "chromium") {
    const nativeDrag = await handle.evaluateHandle((button) => {
      const result = { started: false };
      button.addEventListener(
        "dragstart",
        () => {
          result.started = true;
        },
        { once: true }
      );
      return result;
    });
    const finger = await pressFinger(page, from);
    try {
      await finger.moveTo(to);
      if (await nativeDrag.evaluate((result) => result.started)) {
        lift = finger.lift;
      }
    } finally {
      if (lift === undefined) await finger.lift();
      await nativeDrag.dispose();
    }
    if (lift === undefined) {
      test.info().annotations.push({
        description: "Chromium touch movement did not start native HTML drag; used mouse.",
        type: "outline-input",
      });
      await blockControl(page, source, undefined, { click: false });
      await centerBoth();
      ({ end, from, to } = await readEndpoints());
    }
  }
  if (lift === undefined) {
    await page.mouse.move(from.x, from.y);
    await page.mouse.down();
  }
  try {
    if (lift === undefined) {
      await page.mouse.move(from.x + 10, from.y, { steps: 3 });
      await page.mouse.move(to.x, to.y, { steps: 12 });
    }
    await expect(line).toBeVisible();
    const indicator = await settledValue("drop indicator geometry", () => line.boundingBox());
    if (!indicator) throw new Error("Missing drop indicator");
    expect(Math.abs(indicator.y - (end.y + dropOffset))).toBeLessThan(3);
  } finally {
    if (lift) await lift();
    else await page.mouse.up();
  }
  await expect(line).toBeHidden();
}

// SLOW(>=2s): Two real readers exchange a move, a peer edit, undo and redo through the document server.
test("selected blocks move by platform key, sync with their IDs, and undo without removing a peer edit", async ({
  page,
  browser,
}) => {
  const { editor, issue } = await openOutliner(
    page,
    "First\n\n## Heading\n\nThird\n\n## Peer text\n",
    "Peer text"
  );
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await openSpec(other, issue.key, "Peer text");
    const peer = documentEditor(other);
    const rows = editor.locator(":scope > p, :scope > h2");
    const peerRows = peer.locator(":scope > p, :scope > h2");
    const before = ["First", "Heading", "Third", "Peer text"];
    await expect.poll(() => documentTexts(rows)).toEqual(before);
    const ids = await rows.evaluateAll((nodes) =>
      nodes.map((node) => node.getAttribute("data-block-id"))
    );
    expect(ids.every(Boolean)).toBe(true);
    const key = await keys(page);
    await selectEditorQuote(page, "HeadingThird");
    await page.keyboard.press(`${key.move}+ArrowUp`);
    await expect
      .poll(() => documentTexts(rows))
      .toEqual(["Heading", "Third", "First", "Peer text"]);
    await expect
      .poll(() => documentTexts(peerRows))
      .toEqual(["Heading", "Third", "First", "Peer text"]);
    expect(
      await rows.evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-block-id")))
    ).toEqual([ids[1], ids[2], ids[0], ids[3]]);
    expect(await editor.evaluate(() => window.getSelection()?.toString())).toContain("Heading");
    await placeCaret(other, "after", "Peer text");
    await other.keyboard.type(" remotely");
    await expect(editor).toContainText("Peer text remotely");
    await editor.focus();
    await page.keyboard.press(`${key.mod}+z`);
    await expect
      .poll(() => documentTexts(rows))
      .toEqual(["First", "Heading", "Third", "Peer text remotely"]);
    await expect
      .poll(() => documentTexts(peerRows))
      .toEqual(["First", "Heading", "Third", "Peer text remotely"]);
    await page.keyboard.press(`${key.mod}+Shift+z`);
    await expect
      .poll(() => documentTexts(peerRows))
      .toEqual(["Heading", "Third", "First", "Peer text remotely"]);
    await page.keyboard.press(`${key.mod}+z`);
    await placeCaret(page, "after", "First");
    await page.keyboard.press(`${key.move}+ArrowUp`);
    await expect
      .poll(() => documentTexts(rows))
      .toEqual(["First", "Heading", "Third", "Peer text remotely"]);
    await placeCaret(page, "after", "Third");
    await page.keyboard.press("Control+Shift+ArrowUp");
    await expect
      .poll(() => documentTexts(rows))
      .toEqual(["First", "Heading", "Third", "Peer text remotely"]);
    expect(await editor.evaluate(() => window.getSelection()?.isCollapsed)).toBe(false);
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): Exercises a nested range, a real drag and each one-step undo in the live editor.
test("nested items move with their children by selection and by the gutter, never as the whole list", async ({
  page,
}) => {
  const { editor } = await openOutliner(
    page,
    "- Parent\n  - First\n  - **Second**\n    - Child\n  - Third\n- Outside\n",
    "Outside"
  );
  const flat: Item[] = [
    ["Parent", null],
    ["First", "Parent"],
    ["Second", "Parent"],
    ["Child", "Second"],
    ["Third", "Parent"],
    ["Outside", null],
  ];
  expect(await listItems(editor)).toEqual(flat);
  const second = editor.locator("li > p", { hasText: "Second" });
  const id = await second.getAttribute("data-block-id");
  expect(id).toBeTruthy();
  const key = await keys(page);
  await selectEditorQuote(page, "SecondChildThird");
  await page.keyboard.press(`${key.move}+ArrowUp`);
  expect(await listItems(editor)).toEqual([
    ["Parent", null],
    ["Second", "Parent"],
    ["Child", "Second"],
    ["Third", "Parent"],
    ["First", "Parent"],
    ["Outside", null],
  ]);
  await page.keyboard.press(`${key.mod}+z`);
  expect(await listItems(editor)).toEqual(flat);
  await dragBlock(page, second, editor.locator("li > p", { hasText: "First" }), "before");
  expect(await listItems(editor)).toEqual([
    ["Parent", null],
    ["Second", "Parent"],
    ["Child", "Second"],
    ["First", "Parent"],
    ["Third", "Parent"],
    ["Outside", null],
  ]);
  await expect(second).toHaveAttribute("data-block-id", id as string);
  await expect(second.locator("strong")).toHaveText("Second");
  await expect(editor.locator(":scope > ul")).toHaveCount(1);
  await page.keyboard.press(`${key.mod}+z`);
  expect(await listItems(editor)).toEqual(flat);
  await placeCaret(page, "after", "First");
  await page.keyboard.press(`${key.move}+ArrowUp`);
  expect(await listItems(editor)).toEqual(flat);
  await dragBlock(
    page,
    editor.locator("li > p", { hasText: "Child" }),
    editor.locator("li > p", { hasText: "First" }),
    "before"
  );
  expect(await listItems(editor)).toEqual([
    ["Parent", null],
    ["Child", "Parent"],
    ["First", "Parent"],
    ["Second", "Parent"],
    ["Third", "Parent"],
    ["Outside", null],
  ]);
  await expect(second.locator("..").locator(":scope > ul")).toHaveCount(0);
  await page.keyboard.press(`${key.mod}+z`);
  expect(await listItems(editor)).toEqual(flat);
});

// SLOW(>=2s): Two real readers exchange a root drag, a later edit inside the moved block, Undo and Redo.
test("a root gutter drag shows its exact destination, syncs, and has one undo step", async ({
  page,
  browser,
}) => {
  const { editor, issue } = await openOutliner(page, "Alpha\n\n## Heading\n\nOmega\n", "Omega");
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await openSpec(other, issue.key, "Omega");
    const rows = editor.locator(":scope > p, :scope > h2");
    const peerRows = documentEditor(other).locator(":scope > p, :scope > h2");
    let omega = "Omega";
    const key = await keys(page);
    for (const edge of ["before", "after"] as const) {
      await dragBlock(
        page,
        editor.locator(":scope > p", { hasText: "Omega" }),
        editor.locator(":scope > p", { hasText: "Alpha" }),
        edge
      );
      const moved = edge === "before" ? [omega, "Alpha", "Heading"] : ["Alpha", omega, "Heading"];
      await expect.poll(() => documentTexts(rows)).toEqual(moved);
      await expect.poll(() => documentTexts(peerRows)).toEqual(moved);
      await placeCaret(other, "after", omega);
      await other.keyboard.type(" plus peer");
      omega += " plus peer";
      const withPeer =
        edge === "before" ? [omega, "Alpha", "Heading"] : ["Alpha", omega, "Heading"];
      await expect.poll(() => documentTexts(rows)).toEqual(withPeer);
      await editor.focus();
      await page.keyboard.press(`${key.mod}+z`);
      await expect.poll(() => documentTexts(rows)).toEqual(["Alpha", "Heading", omega]);
      await expect.poll(() => documentTexts(peerRows)).toEqual(["Alpha", "Heading", omega]);
      await page.keyboard.press(`${key.mod}+Shift+z`);
      await expect.poll(() => documentTexts(rows)).toEqual(withPeer);
      await expect.poll(() => documentTexts(peerRows)).toEqual(withPeer);
      await page.keyboard.press(`${key.mod}+z`);
      await expect.poll(() => documentTexts(rows)).toEqual(["Alpha", "Heading", omega]);
      await expect.poll(() => documentTexts(peerRows)).toEqual(["Alpha", "Heading", omega]);
    }
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): Two real readers exchange whole heading sections by key and drag, with local folds and Undo.
test("heading sections move by key and drag whether folded or open, and keep their local fold", async ({
  page,
  browser,
}) => {
  const original = ["Alpha", "Alpha body", "Beta", "Beta body", "Gamma", "Gamma body"];
  const moved = ["Beta", "Beta body", "Alpha", "Alpha body", "Gamma", "Gamma body"];
  const { editor, issue } = await openOutliner(
    page,
    "# Alpha\n\nAlpha body\n\n# Beta\n\nBeta body\n\n# Gamma\n\nGamma body\n",
    "Gamma body"
  );
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await openSpec(other, issue.key, "Gamma body");
    const peer = documentEditor(other);
    const rows = editor.locator(":scope > h1, :scope > p");
    const peerRows = peer.locator(":scope > h1, :scope > p");
    const beta = editor.locator("h1", { hasText: "Beta" });
    const body = editor.locator(":scope > p", { hasText: "Beta body" });
    const key = await keys(page);
    for (const closed of [true, false]) {
      await (await blockControl(page, beta, closed ? "Fold block" : "Unfold block")).click();
      for (const method of ["key", "drag"]) {
        if (method === "key") {
          await placeCaret(page, "after", "Beta");
          await page.keyboard.press(`${key.move}+ArrowUp`);
        } else {
          await dragBlock(page, beta, editor.locator("h1", { hasText: "Alpha" }), "before");
        }
        await expect.poll(() => documentTexts(rows)).toEqual(moved);
        await expect.poll(() => documentTexts(peerRows)).toEqual(moved);
        if (closed) await expect(body).toHaveAttribute("hidden", "until-found");
        else await expect(body).not.toHaveAttribute("hidden");
        await expect(peer.locator("[data-outline-hidden]")).toHaveCount(0);
        await page.keyboard.press(`${key.mod}+z`);
        await expect.poll(() => documentTexts(rows)).toEqual(original);
        await expect.poll(() => documentTexts(peerRows)).toEqual(original);
        if (closed) await expect(body).toHaveAttribute("hidden", "until-found");
        else await expect(body).not.toHaveAttribute("hidden");
      }
    }
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): Two readers prove folds stay local while a peer edit still arrives in the folded view.
test("heading and list folds are reader-local and preserve remote edits", async ({
  page,
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Local folds",
    spec: "# Section\n\n- Parent\n  - Hidden needle\n\n## Subsection\n\nHidden body\n\n# End\n\nVisible\n",
  });
  await openSpecAndAwaitHeadingIds(page, issue.key, issue.primary_artifact_id, "Visible");
  const editor = documentEditor(page);
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await openSpec(other, issue.key, "Visible");
    const peer = documentEditor(other);
    const key = await keys(page);
    const before = await getArtifactText(issue.primary_artifact_id);
    await placeCaret(page, "after", "Parent");
    await page.keyboard.press(`${key.mod}+Alt+f`);
    const nested = editor.locator("li > ul");
    await expect(nested).toHaveAttribute("hidden", "until-found");
    await expect(nested, "the browser's Find reaches a folded list").toHaveCSS("display", "block", {
      timeout: 0,
    });
    await expect(nested).toHaveCSS("content-visibility", "hidden", { timeout: 0 });
    await expect(peer.locator("li > ul")).not.toHaveAttribute("hidden");
    const sectionFold = await blockControl(
      page,
      editor.locator("h1", { hasText: "Section" }),
      "Fold block"
    );
    await sectionFold.click();
    await expect(editor.locator(":scope > ul")).toHaveAttribute("hidden", "until-found");
    await expect(editor.locator("h2")).toHaveAttribute("hidden", "until-found");
    await expect(editor.locator("h1", { hasText: "End" })).not.toHaveAttribute("hidden");
    await expect(peer.locator("[hidden='until-found']")).toHaveCount(0);
    const after = await getArtifactText(issue.primary_artifact_id);
    expect(after.token).toBe(before.token);
    expect(after.markdown).toBe(before.markdown);
    await placeCaret(other, "after", "Visible");
    await other.keyboard.type(" remotely");
    await expect(editor).toContainText("Visible remotely");
    await expect(editor.locator(":scope > ul")).toHaveAttribute("hidden", "until-found");
    await placeCaret(page, "after", "Section");
    await page.keyboard.press(`${key.mod}+Alt+f`);
    await expect(editor.locator(":scope > ul")).not.toHaveAttribute("hidden");
    await expect(nested).toHaveAttribute("hidden", "until-found");
    const parentFold = await blockControl(
      page,
      editor.locator("li > p", { hasText: "Parent" }),
      "Unfold block"
    );
    await parentFold.click();
    await expect(nested).not.toHaveAttribute("hidden");
    await expect(editor.locator("li > p", { hasText: "Hidden needle" })).toBeVisible();
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): One reader folds and unfolds two list items by the gutter and by key in the live
test("a list item folded on its own by the gutter or by key shows its child list the moment it unfolds", async ({
  page,
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "List item folds",
    spec: "# Section\n\nIntro words\n\n- Parent\n  - Child item\n- Second item\n\n# Alone\n\n- Only item\n  - Only child\n\n# End\n\nVisible tail\n",
  });
  await openSpecAndAwaitHeadingIds(page, issue.key, issue.primary_artifact_id, "Visible tail");
  const editor = documentEditor(page);
  const key = await keys(page);
  const before = await getArtifactText(issue.primary_artifact_id);
  for (const [parent, child] of [
    ["Parent", "Child item"],
    ["Only item", "Only child"],
  ] as const) {
    const item = editor.locator("li > p", { hasText: parent });
    const nested = editor.locator("li", { hasText: parent }).locator(":scope > ul");
    const folded = async () => {
      await expect(nested).toHaveAttribute("hidden", "until-found");
      await expect(item).toBeVisible();
    };
    const unfolded = async () => {
      await expect(nested).not.toHaveAttribute("hidden");
      await expect(editor.locator("li > p", { hasText: child })).toBeVisible();
    };
    for (const click of [true, false]) {
      await (await blockControl(page, item, "Fold block")).click();
      await folded();
      await (await blockControl(page, item, "Unfold block", { click })).click();
      await unfolded();
    }
    await placeCaret(page, "after", parent);
    await page.keyboard.press(`${key.mod}+Alt+f`);
    await folded();
    await page.keyboard.press(`${key.mod}+Alt+f`);
    await unfolded();
  }
  await expect(editor.locator("[hidden='until-found']")).toHaveCount(0);
  const after = await getArtifactText(issue.primary_artifact_id);
  expect(after.token).toBe(before.token);
  expect(after.markdown).toBe(before.markdown);
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await openSpec(other, issue.key, "Visible tail");
    await expect(documentEditor(other).locator("[hidden='until-found']")).toHaveCount(0);
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): Two readers exchange both link writes and their separate undo steps.
test("Mod-K and URL paste link selected text, cancel restores focus, and empty-selection Mod-K stays search", async ({
  page,
  browser,
}) => {
  const { editor, issue } = await openOutliner(
    page,
    "Link these words and keep them.\n\nPeer text\n",
    "Peer text"
  );
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await openSpec(other, issue.key, "Peer text");
    const peer = documentEditor(other);
    const key = await keys(page);
    const dialog = page.getByRole("dialog", { name: "Link address", exact: true });
    await selectEditorQuote(page, "these words");
    await page.keyboard.press(`${key.mod}+k`);
    await expect(dialog.getByLabel("Address", { exact: true })).toBeFocused();
    await expect(page.getByRole("dialog", { name: "Search", exact: true })).toHaveCount(0);
    await dialog.getByLabel("Address", { exact: true }).fill("https://example.com/first");
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(editor).toBeFocused();
    await expect(editor.locator("a")).toHaveCount(0);
    await page.keyboard.press(`${key.mod}+k`);
    await dialog.getByLabel("Address", { exact: true }).fill("javascript:alert(1)");
    await dialog.getByRole("button", { name: "Apply", exact: true }).click();
    await expect(dialog).toBeVisible();
    await expect(editor.locator("a")).toHaveCount(0);
    await dialog.getByLabel("Address", { exact: true }).fill("https://example.com/first");
    await dialog.getByRole("button", { name: "Apply", exact: true }).click();
    await expect.poll(() => documentTexts(editor.locator("a"))).toEqual(["these words"]);
    await expect(peer.locator("a")).toHaveAttribute("href", "https://example.com/first");
    await selectEditorQuote(page, "these words");
    await page.keyboard.press(`${key.mod}+k`);
    await expect(dialog.getByLabel("Address", { exact: true })).toHaveValue(
      "https://example.com/first"
    );
    await page.keyboard.press("Escape");
    await page.keyboard.press(`${key.mod}+z`);
    await expect(editor.locator("a")).toHaveCount(0);
    await expect(peer.locator("a")).toHaveCount(0);
    await selectEditorQuote(page, "these words");
    await paste(page, { html: "", text: "https://example.com/pasted" });
    await expect.poll(() => documentTexts(editor.locator("a"))).toEqual(["these words"]);
    await expect(peer.locator("a")).toHaveAttribute("href", "https://example.com/pasted");
    await expect
      .poll(() => documentTexts(editor.locator(":scope > p").first()))
      .toEqual(["Link these words and keep them."]);
    await page.keyboard.press(`${key.mod}+z`);
    await expect(peer.locator("a")).toHaveCount(0);
    await placeCaret(page, "after", "keep them.");
    await page.keyboard.press(`${key.mod}+k`);
    await expect(page.getByRole("dialog", { name: "Search", exact: true })).toBeVisible();
    await expect(dialog).toHaveCount(0);
    await page.keyboard.press("Escape");
    await page.getByRole("link", { name: "Inbox", exact: true }).focus();
    await page.keyboard.press(`${key.mod}+k`);
    await expect(page.getByRole("dialog", { name: "Search", exact: true })).toBeVisible();
    await expect(dialog).toHaveCount(0);
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): Two readers prove task conversion, keyboard toggle, pointer toggle and separate undo steps.
test("task marker input and Mod-Enter reuse the live checkbox, sync and undo one action at a time", async ({
  page,
  browser,
}) => {
  const { editor, issue } = await openOutliner(page, "- Work item\n- Other item\n", "Other item");
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await openSpec(other, issue.key, "Other item");
    const peer = documentEditor(other);
    const key = await keys(page);
    await placeCaret(page, "before", "Work item");
    await page.keyboard.type("[ ] ");
    const checkbox = editor.locator('input[data-task-checkbox="true"]');
    const peerBox = peer.locator('input[data-task-checkbox="true"]');
    await expect(checkbox).toHaveCount(1);
    await expect(checkbox).not.toBeChecked();
    await expect(peerBox).not.toBeChecked();
    await expect.poll(() => documentTexts(editor.locator("li > p").first())).toEqual(["Work item"]);
    await placeCaret(page, "after", "Work item");
    await page.keyboard.press(`${key.mod}+Enter`);
    await expect(checkbox).toBeChecked();
    await expect(peerBox).toBeChecked();
    await page.keyboard.press(`${key.mod}+z`);
    await expect(checkbox).not.toBeChecked();
    await expect(peerBox).not.toBeChecked();
    await page.keyboard.press(`${key.mod}+z`);
    await expect(checkbox).toHaveCount(0);
    await expect(peerBox).toHaveCount(0);
    await expect
      .poll(() => documentTexts(editor.locator("li > p").first()))
      .toEqual(["[ ]Work item"]);
    await page.keyboard.press(`${key.mod}+Shift+z`);
    await expect(checkbox).not.toBeChecked();
    await checkbox.click();
    await expect(peerBox).toBeChecked();
    const stored = await getArtifactText(issue.primary_artifact_id);
    expect(stored.markdown).toContain("[x] Work item");
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): Opens a closed issue's real comment-access editor and checks stored state after all controls.
test("a closed issue cannot be changed by the new shortcuts, paste or gutter but still folds locally", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Read-only outliner",
    spec: "# Section\n\n- [ ] Task\n  - Child\n\nWords\n",
  });
  await patchIssue(issue.key, { status: "done" });
  await openSpec(page, issue.key, "Words");
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "false");
  const before = await getArtifactText(issue.primary_artifact_id);
  await editor.locator("h1").hover();
  await expect(page.getByRole("button", { name: "Move block", exact: true })).toHaveCount(0);
  const key = await keys(page);
  await selectEditorQuote(page, "Task");
  for (const chord of [`${key.move}+ArrowDown`, `${key.mod}+Enter`, `${key.mod}+k`]) {
    await page.keyboard.press(chord);
    await page.keyboard.press("Escape");
  }
  await paste(page, { html: "", text: "https://example.com/no-write" });
  await expect(editor.locator('input[data-task-checkbox="true"]')).not.toBeChecked();
  await expect(editor.locator("a")).toHaveCount(0);
  await expect(page.getByRole("dialog", { name: "Link address", exact: true })).toHaveCount(0);
  await (await blockControl(page, editor.locator("h1"), "Fold block")).click();
  await expect(editor.locator(":scope > ul")).toHaveAttribute("hidden", "until-found");
  const after = await getArtifactText(issue.primary_artifact_id);
  expect(after.token).toBe(before.token);
  expect(after.markdown).toBe(before.markdown);
});

// SLOW(>=2s): a closed issue's document opened, its fold handle pressed by key and by pointer.
test("outline rows reach the closed issue's fold button by Tab and act once per press @phone", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Heading\n\nBelow the heading.\n",
    title: "One press, one fold",
  });
  await patchIssue(issue.key, { status: "done" });
  await openSpec(page, issue.key, "Below the heading.");
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "false");
  const foldable = editor.getByRole("heading", { name: "Heading" });
  await expect(foldable).toHaveAttribute("data-outline-foldable");
  const handle = page.locator(".proof-outline-controls:visible").getByRole("button");
  for (let tab = 0; tab < 40; tab += 1) {
    if (
      await page.evaluate(() => document.activeElement?.matches(".proof-outline-controls button"))
    ) {
      break;
    }
    await page.keyboard.press("Tab");
  }
  await expect(handle).toBeFocused();
  await expect(handle).toHaveAccessibleName("Fold block");
  await handle.evaluate((button) => {
    const folds: string[] = [];
    new MutationObserver(() => {
      folds.push(button.getAttribute("aria-expanded") ?? "none");
      button.setAttribute("data-folds", folds.join(" "));
    }).observe(button, { attributeFilter: ["aria-expanded"] });
  });
  for (const _ of [1, 2, 3]) await page.keyboard.down("Enter");
  await page.keyboard.up("Enter");
  await expect(handle).toHaveAttribute("data-folds", "false");
  await expect(handle).toBeFocused();
  for (const _ of [1, 2, 3]) await page.keyboard.down("Space");
  await page.keyboard.up("Space");
  await expect(handle).toHaveAttribute("data-folds", "false true");
  await handle.click();
  await expect(handle).toHaveAttribute("data-folds", "false true false");
});

// SLOW(>=2s): Uses a real browser whose user agent selects the same Mac key convention as the shell.
test("the Mac platform uses Cmd-Shift arrows, not Alt-Shift arrows, to move a block", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice", {
    userAgent:
      "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/156.0.0.0 Safari/537.36",
  });
  try {
    const page = await context.newPage();
    const { editor } = await openOutliner(page, "First\n\nMove me\n\nLast\n", "Last");
    const rows = editor.locator(":scope > p");
    await placeCaret(page, "after", "Move me");
    await page.keyboard.press("Alt+Shift+ArrowUp");
    await expect(rows).toHaveText(["First", "Move me", "Last"]);
    await placeCaret(page, "after", "Move me");
    await page.keyboard.press("Meta+Shift+ArrowUp");
    await expect(rows).toHaveText(["Move me", "First", "Last"]);
    await page.keyboard.press("Meta+z");
    await expect(rows).toHaveText(["First", "Move me", "Last"]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): A touch editor lays out wrapped blocks, folds by its shared drag control and frees an empty margin.
test("outline rows keep one touch control on the caret bullet and leave the first text tappable @phone", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice", devices["iPhone 13"]);
  try {
    const page = await context.newPage();
    const headingText = "A heading long enough to wrap onto several lines on a phone";
    const paragraphText = "A paragraph with enough words to wrap over several rendered lines. "
      .repeat(3)
      .trim();
    const { editor } = await openOutliner(
      page,
      `# ${headingText}\n\n${paragraphText}\n\n# Second section\n\nEnd\n`,
      "End"
    );
    expect(await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches)).toBe(true);
    const heading = editor.locator("h1", { hasText: headingText });
    const paragraph = editor.locator(":scope > p", { hasText: paragraphText });
    const controls = page.locator(".proof-outline-controls:visible");
    const secondHeading = editor.getByRole("heading", { name: "Second section" });
    for (const idle of [heading, secondHeading]) {
      await idle.scrollIntoViewIfNeeded();
      const clip = await outlineMarkClip(idle, "::after");
      const paint = await page.screenshot({ animations: "disabled", clip });
      const without = await page.screenshot({
        animations: "disabled",
        clip,
        style: "[data-outline-foldable]::after { visibility: hidden !important; }",
      });
      expect(paint.equals(without), "an untouched foldable row paints a chevron").toBe(false);
    }
    for (const [source, name] of [
      [heading, "Fold block"],
      [paragraph, "Move block"],
    ] as const) {
      const control = await blockControl(page, source, name);
      await expect(controls.getByRole("button")).toHaveCount(1);
      await expect(control).toHaveAttribute("draggable", "true");
      await expect(control).toHaveAttribute("aria-description", /drag/i);
      const target = await settledValue("coarse control hit target", () => control.boundingBox());
      const surface = await settledValue("coarse control surface", () => controls.boundingBox());
      const column = await settledValue("phone page column", () =>
        page.getByRole("main").boundingBox()
      );
      const text = await settledValue("wrapped block's first rendered line", () =>
        source.evaluate((element) => {
          const block = element.getBoundingClientRect();
          const range = document.createRange();
          range.selectNodeContents(element);
          const first = range.getClientRects()[0];
          if (!first) throw new Error("Missing first rendered line");
          const chevron = getComputedStyle(element, "::after");
          const compact = element.matches(
            ".proof-outline-unindented-paragraph:not([data-proof-block-highlight])"
          );
          const style = getComputedStyle(element, compact ? null : "::before");
          const width = Number.parseFloat(compact ? style.paddingLeft : style.width);
          const height = Number.parseFloat(compact ? style.lineHeight : style.height);
          return {
            x: compact ? block.x + width : block.x,
            bulletX: block.x + (compact ? 0 : Number.parseFloat(style.left)) + width / 2,
            bulletY: block.y + (compact ? 0 : Number.parseFloat(style.top)) + height / 2,
            chevronRight:
              block.x + Number.parseFloat(chevron.left) + Number.parseFloat(chevron.width),
            height: block.height,
            firstTop: first.top,
            firstBottom: first.bottom,
          };
        })
      );
      if (!target || !surface || !column) throw new Error("Missing phone control or page column");
      expect(target.height).toBeGreaterThanOrEqual(44);
      expect(surface).toEqual(target);
      expect(target.x).toBeGreaterThanOrEqual(column.x);
      expect(target.x + target.width).toBeLessThanOrEqual(text.x);
      expect(target.x + target.width / 2).toBeCloseTo(text.bulletX, 0);
      expect(text.height).toBeGreaterThan(text.firstBottom - text.firstTop + 1);
      expect(Math.abs(target.y + target.height / 2 - text.bulletY)).toBeLessThan(1);
      if (name === "Fold block") {
        expect(
          target.x,
          "the drag control leaves the fold chevron uncovered"
        ).toBeGreaterThanOrEqual(text.chevronRight);
        await placeCaret(page, "after", headingText, heading);
        await expect(control).toBeVisible();
        await page.touchscreen.tap(text.x + 4, (text.firstTop + text.firstBottom) / 2);
        await expect
          .poll(() =>
            heading.evaluate((row) => {
              const selection = getSelection();
              return (
                selection?.isCollapsed === true &&
                row.contains(selection.anchorNode) &&
                selection.anchorOffset <= 1
              );
            })
          )
          .toBe(true);
        await expect(heading).not.toHaveAttribute("data-outline-folded");
        await expect(control).toBeVisible();
        await pressOutlineChevron(page, heading);
        await expect(paragraph).toHaveAttribute("hidden", "until-found");
        const clip = await outlineMarkClip(heading, "::before");
        const halo = await page.screenshot({ animations: "disabled", clip });
        const withoutHalo = await page.screenshot({
          animations: "disabled",
          clip,
          style: "[data-outline-folded]::before { background-color: transparent !important; }",
        });
        expect(halo.equals(withoutHalo), "a folded row paints the halo around its bullet").toBe(
          false
        );
        const unfold = controls.getByRole("button", { name: "Unfold block", exact: true });
        await expect(unfold).toHaveAttribute("draggable", "true");
        await pressOutlineChevron(page, heading);
        await expect(paragraph).not.toHaveAttribute("hidden");
      }
    }
    await editor.locator(":scope > p").last().tap();
    await placeCaret(page, "after", "End");
    await page.keyboard.press("Enter");
    await expect(editor.locator(":scope > p").last()).toHaveText("");
    await expect(controls).toHaveCount(0);
    await page.keyboard.type("Filled again");
    await expect(controls.getByRole("button", { name: "Move block", exact: true })).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): Reads the laid-out shell and the live editor's one set of controls on a desktop pointer.
test("on a desktop pointer the block controls sit in the page column's margin, not over the sidebar", async ({
  page,
}) => {
  const { editor } = await openOutliner(page, "Para text\n\n## Heading text\n\nBody\n", "Body");
  const heading = editor.locator("h2", { hasText: "Heading text" });
  await blockControl(page, heading);
  const column = await settledValue("page column geometry", () =>
    page.getByRole("main").boundingBox()
  );
  const controls = await settledValue("block controls geometry", () =>
    page.locator(".proof-outline-controls:visible").boundingBox()
  );
  const text = await settledValue("heading text geometry", () => heading.boundingBox());
  if (!column || !controls || !text) throw new Error("Missing page column, controls or text");
  expect(controls.x).toBeGreaterThanOrEqual(column.x);
  expect(controls.x + controls.width).toBeLessThanOrEqual(text.x);
});

// SLOW(>=2s): Writes a comment through the margin, then folds and unfolds the section it is in.
test("a comment on a block a fold hides stands at the fold in the margin, not beside the visible blocks below it", async ({
  page,
}) => {
  const { editor, issue } = await openOutliner(
    page,
    "Intro words\n\n# Folded\n\n- Item one\n- Item two\n- Item three target words\n\nHidden para\n\n# Next\n\nVisible one\n\nVisible two\n\nVisible three\n",
    "Visible three"
  );
  await selectEditorText(page, "target words");
  await barAction(page, "Comment");
  const form = page.getByRole("form", { name: "Comment composer" });
  await form.getByLabel("Comment").fill("A note on a folded item.");
  await form.getByRole("button", { exact: true, name: "Send" }).click();
  let commentId: string | undefined;
  await expect
    .poll(async () => {
      commentId = (await listComments(issue.key, issue.primary_artifact_id)).find(
        (candidate) => candidate.body === "A note on a folded item."
      )?.id;
      return commentId;
    })
    .toBeTruthy();
  const card = marginCard(page, commentId ?? "");
  const item = editor.locator("li", { hasText: "Item three" });
  const folded = editor.locator("h1", { hasText: "Folded" });
  const next = editor.locator("h1", { hasText: "Next" });
  const top = async (locator: Locator) =>
    (await settledValue("box", () => locator.boundingBox()))?.y ?? Number.NaN;
  await expect(card).toBeVisible();
  const openCard = await top(card);
  expect(Math.abs(openCard - (await top(item)))).toBeLessThan(8);

  await (await blockControl(page, folded, "Fold block")).click();
  await expect(item).not.toBeVisible();
  await expect.poll(async () => (await top(card)) <= (await top(next)) + 1).toBe(true);

  await (await blockControl(page, folded, "Unfold block")).click();
  await expect(item).toBeVisible();
  await expect.poll(async () => Math.abs((await top(card)) - openCard) < 4).toBe(true);
});

// SLOW(>=2s): Drives the single accessible button and reads the two fold chevrons in the live editor.
test("the outline handle overlays the row bullet and exposes the fold state", async ({ page }) => {
  const { editor } = await openOutliner(page, "# Section\n\nBody text\n", "Body text");
  const row = editor.getByRole("heading", { name: "Section" });
  const fold = await blockControl(page, row, "Fold block");
  await expect(row).toHaveAttribute("data-outline-foldable", "");
  await expect(fold).toHaveAttribute("aria-expanded", "true");
  await expect(fold.locator("svg")).toHaveCount(0);
  const chevron = () =>
    row.evaluate((element) => getComputedStyle(element, "::after").backgroundPosition);
  const open = await chevron();
  await fold.click();
  await expect(row).toHaveAttribute("data-outline-folded", "");
  await expect.poll(chevron).not.toBe(open);
  await expect(
    page.locator(".proof-outline-controls").getByRole("button", { name: "Unfold block" })
  ).toHaveAttribute("aria-expanded", "false");
});

// SLOW(>=2s): Opens a spec in a second Chromium and compares pixels in the bullet and chevron columns without fonts.
test("the outline paints its bullet and both chevrons in a browser that has no font installed", async ({
  baseURL,
  browserName,
  channel,
  headless,
  launchOptions,
  playwright,
}, testInfo) => {
  const launch = { baseURL, browserName, channel, headless, launchOptions, playwright };
  await withFontlessPage(launch, testInfo, { height: 900, width: 1440 }, async (page) => {
    const { editor } = await openOutliner(page, "# Section\n\nBody text\n", "Body text");
    const heading = editor.getByRole("heading", { name: "Section" });
    await expect(heading).toHaveAttribute("data-outline-foldable", "");
    await placeCaret(page, "after", "Section");
    const clip = await heading.evaluate((element) => {
      const rect = element.getBoundingClientRect();
      const marker = getComputedStyle(element, "::after");
      const left = Number.parseFloat(marker.left);
      return {
        x: Math.floor(rect.x + left),
        y: Math.floor(rect.y + Number.parseFloat(marker.top)),
        width: Math.floor(-left),
        height: Math.ceil(Number.parseFloat(marker.height)),
      };
    });
    const screenshot = (style?: string) => page.screenshot({ clip, style, animations: "disabled" });
    const blank =
      "[data-outline-row]::before, [data-outline-row]::after { visibility: hidden !important; }";
    const withoutBullet = "[data-outline-row]::before { visibility: hidden !important; }";
    const withoutChevron = "[data-outline-row]::after { visibility: hidden !important; }";
    const open = await screenshot();
    expect(open.equals(await screenshot(withoutBullet))).toBe(false);
    expect(open.equals(await screenshot(withoutChevron))).toBe(false);
    await pressOutlineChevron(page, heading);
    const closed = await screenshot();
    expect(closed.equals(await screenshot(blank))).toBe(false);
    expect(closed.equals(await screenshot(withoutChevron))).toBe(false);
    expect(closed.equals(open)).toBe(false);
  });
});

async function outlineMarkClip(row: Locator, pseudo: "::before" | "::after") {
  return row.evaluate((element, pseudo) => {
    const row = element.getBoundingClientRect();
    const compact =
      pseudo === "::before" &&
      element.matches(".proof-outline-unindented-paragraph:not([data-proof-block-highlight])");
    const mark = getComputedStyle(element, compact ? null : pseudo);
    const left = row.left + (compact ? 0 : Number.parseFloat(mark.left));
    const top = row.top + (compact ? 0 : Number.parseFloat(mark.top));
    const markerWidth = Number.parseFloat(compact ? mark.paddingLeft : mark.width);
    const markerHeight = Number.parseFloat(compact ? mark.lineHeight : mark.height);
    const textLeft = row.left + (compact ? markerWidth : 0);
    const x = Math.floor(left);
    const y = Math.floor(top);
    const width = Math.ceil(left + markerWidth) - x;
    const height = Math.ceil(top + markerHeight) - y;
    if (!(x >= 0 && y >= 0 && width > 0 && height > 0 && x + width <= textLeft + 1)) {
      throw new Error(
        `Outline marker outside the gutter: ${JSON.stringify({ x, y, width, height })}`
      );
    }
    return { x, y, width, height };
  }, pseudo);
}

async function pressOutlineChevron(page: Page, row: Locator, scroll = true) {
  await expect(row).toHaveAttribute("data-outline-foldable", "", { timeout: 2_000 });
  if (scroll) await row.scrollIntoViewIfNeeded();
  const { x, y } = await row.evaluate((element) => {
    const mark = getComputedStyle(element, "::after");
    const bounds = element.getBoundingClientRect();
    const left = bounds.left + Number.parseFloat(mark.left);
    const top = bounds.top + Number.parseFloat(mark.top);
    return {
      x: left + Number.parseFloat(mark.width) / 2,
      y: top + Number.parseFloat(mark.height) / 2,
    };
  });
  expect(Number.isFinite(x) && Number.isFinite(y)).toBe(true);
  if (await page.evaluate(() => matchMedia("(pointer: coarse)").matches)) {
    await page.touchscreen.tap(x, y);
  } else {
    await page.mouse.move(x, y);
    await expect
      .poll(() => row.evaluate((element) => getComputedStyle(element, "::after").opacity))
      .toBe("1");
    await page.mouse.click(x, y);
  }
}

// SLOW(>=2s): Opens two issues and switches accounts in one browser with real document rooms.
test("outline rows keep a four-level project's fold per account and issue after reload @phone", async ({
  page,
  context,
}) => {
  const projects = [
    "- Cloudberry garden",
    "  - Build the trellis",
    "    - Measure the timber",
    "      - Mark the middle post",
    "- Glasshouse model",
    "  - Choose the glazing",
    "",
    ":::requirement{#garden-rule}",
    "Brace the trellis.",
    "",
    "Use wooden stakes.",
    ":::",
    "",
  ].join("\n");
  const { editor, issue } = await openOutliner(page, projects, "Choose the glazing");
  const project = editor.locator("li", {
    has: page.getByText("Cloudberry garden", { exact: true }),
  });
  const childList = project.locator(":scope > ul");
  const otherProject = editor.getByText("Choose the glazing", { exact: true });
  const rule = editor.locator('[data-outline-row="requirement"]');
  const stakes = rule.getByText("Use wooden stakes.", { exact: true });
  await expect(rule).toHaveAttribute("data-block-id", "garden-rule");
  const fold = async () => {
    await pressOutlineChevron(page, project);
    await expect(childList).toHaveAttribute("hidden", "until-found");
    await expect(otherProject).toBeVisible();
  };
  await fold();
  await pressOutlineChevron(page, project);
  await expect(childList).not.toHaveAttribute("hidden");
  await expect(editor.getByText("Mark the middle post", { exact: true })).toBeVisible();
  await fold();
  await pressOutlineChevron(page, rule);
  await expect(stakes).toHaveAttribute("hidden", "until-found");
  await openSpec(page, issue.key, "Choose the glazing");
  await expect(childList).toHaveAttribute("hidden", "until-found");
  await expect(stakes).toHaveAttribute("hidden", "until-found");
  const second = await createIssue({
    force: true,
    project: "CORE",
    spec: projects,
    title: "Another garden",
  });
  await openSpec(page, second.key, "Choose the glazing");
  await expect(childList).not.toHaveAttribute("hidden");
  await expect(editor.getByText("Mark the middle post", { exact: true })).toBeVisible();
  await expect(rule).toHaveAttribute("data-block-id", "garden-rule");
  await expect(stakes).not.toHaveAttribute("hidden");
  await expect(stakes).toBeVisible();
  await pressOutlineChevron(page, project);
  await expect(childList).toHaveAttribute("hidden", "until-found");
  expect(
    await page.evaluate(
      (keys) =>
        keys.map((key) =>
          Object.keys(localStorage).some((entry) => entry.includes(`:${key}:doc:`))
        ),
      [issue.key, second.key]
    )
  ).toEqual([true, true]);
  await openSpec(page, issue.key, "Choose the glazing");
  await expect(childList).toHaveAttribute("hidden", "until-found");
  await expect(stakes).toHaveAttribute("hidden", "until-found");
  await signIn(context, "bob");
  await openSpec(page, issue.key, "Choose the glazing");
  await expect(childList).not.toHaveAttribute("hidden");
  await expect(editor.getByText("Mark the middle post", { exact: true })).toBeVisible();
  await expect(stakes).toBeVisible();
  const glasshouse = editor.locator("li", {
    has: page.getByText("Glasshouse model", { exact: true }),
  });
  await pressOutlineChevron(page, glasshouse);
  await expect(glasshouse.locator(":scope > ul")).toHaveAttribute("hidden", "until-found");
  await signIn(context, "alice");
  await openSpec(page, issue.key, "Choose the glazing");
  await expect(childList).toHaveAttribute("hidden", "until-found");
  await expect(otherProject).toBeVisible();
  await expect(stakes).toHaveAttribute("hidden", "until-found");
  await pressOutlineChevron(page, project);
  await openSpec(page, issue.key, "Choose the glazing");
  await expect(childList).not.toHaveAttribute("hidden");
});

// SLOW(>=2s): Splits a folded item at its end and reloads the saved document.
test("outline rows keep list children on native Enter at the end @webkit @phone", async ({
  page,
}, info) => {
  const { editor, issue } = await openOutliner(
    page,
    "- Parent words\n  - Child words\n",
    "Child words"
  );
  const items = editor.locator(":scope > ul > li");
  const first = items.first();
  const originalId = await first.getAttribute("data-block-id");
  if (!originalId) throw new Error("The original item needs a block ID before Enter");
  await pressOutlineChevron(page, first);
  await expect(first).toHaveAttribute("data-outline-folded", "");
  const child = editor.getByText("Child words", { exact: true });
  await expect(child).toBeHidden();

  await placeCaret(page, "after", "Parent words", first.locator(":scope > p"));
  const beforeInput = await editor.evaluateHandle((element) => {
    const events: InputEvent[] = [];
    element.addEventListener(
      "beforeinput",
      (event) => {
        if (event instanceof InputEvent) events.push(event);
      },
      { capture: true, once: true }
    );
    return events;
  });
  try {
    await page.keyboard.press("Enter");
    await expect(items).toHaveCount(2);
    if (info.project.name === "webkit-iphone") {
      const events = await beforeInput.evaluate((events) =>
        events.map(({ defaultPrevented, inputType, isTrusted }) => ({
          defaultPrevented,
          inputType,
          isTrusted,
        }))
      );
      expect(events).toContainEqual({
        defaultPrevented: false,
        inputType: "insertParagraph",
        isTrusted: true,
      });
    }
  } finally {
    await beforeInput.dispose();
  }
  await expect(first).toHaveAttribute("data-block-id", originalId);
  await expect(first).toHaveAttribute("data-outline-folded", "");
  await expect(first.getByText("Child words", { exact: true })).toHaveCount(1);
  await expect(first.getByText("Child words", { exact: true })).toBeHidden();
  await expect(items.nth(1).locator(":scope > p")).toBeEmpty();
  await expect(items.nth(1)).not.toHaveAttribute("data-block-id", originalId);
  await expect
    .poll(async () => {
      const { markdown } = await getArtifactText(issue.primary_artifact_id);
      return markdown.split("\n").filter((line) => line.startsWith("-")).length;
    })
    .toBe(2);

  await openSpec(page, issue.key, "Parent words");
  await expect(first).toHaveAttribute("data-block-id", originalId);
  await expect(first).toHaveAttribute("data-outline-folded", "");
  await expect(first.getByText("Child words", { exact: true })).toBeHidden();
});

// SLOW(>=2s): Two tabs share the fold store while the background one opens a revision without its row.
test("outline rows keep a front-tab fold when a background tab reads without the row @webkit @phone", async ({
  context,
  page,
}) => {
  const opening = "Labels on the first shelf.";
  const id = "shelf-rule";
  const body = "Save a packet for spring.";
  const section = `:::requirement{#${id}}\nKeep this tray.\n\n${body}\n:::`;
  const { editor, issue } = await openOutliner(page, `${opening}\n\n${section}\n`, body);
  const entry = `dispatch.tree-lines.v2:alice:${issue.key}:doc:${issue.primary_artifact_id}:folds`;
  const background = await context.newPage();
  try {
    await installEditorHandles(background);
    await background.addInitScript(() => {
      Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    });
    await openSpec(background, issue.key, body);
    await page.bringToFront();
    const row = editor.locator(`[data-block-id="${id}"]`);
    await pressOutlineChevron(page, row);
    const kept = () => page.evaluate((key) => JSON.parse(localStorage.getItem(key) ?? "[]"), entry);
    await expect.poll(kept).toEqual([id]);

    await editArtifact(
      issue.primary_artifact_id,
      { ops: [{ block: id, op: "delete" }] },
      { as: "agent" }
    );
    await expect(row).toHaveCount(0);
    expect(await kept(), "the front tab still holds the fold").toEqual([id]);
    await openSpec(background, issue.key, opening);
    const stale = documentEditor(background);
    await expect
      .poll(() => stale.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) === true))
      .toBe(true);
    await expect(stale.locator(`[data-block-id="${id}"]`)).toHaveCount(0);
    expect(await background.evaluate(() => document.visibilityState)).toBe("hidden");
    expect(await kept(), "the background read must preserve the front tab's fold").toEqual([id]);
    await page.bringToFront();
    await installEditorHandles(page);
    await openSpec(page, issue.key, opening);
    await expect
      .poll(() => editor.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) === true))
      .toBe(true);
    expect(await page.evaluate(() => document.visibilityState)).toBe("visible");
    expect(await kept(), "a foreground read also keeps the fold of an absent row").toEqual([id]);

    await editArtifact(
      issue.primary_artifact_id,
      { ops: [{ after: "end", markdown: section, op: "insert" }] },
      { as: "agent" }
    );
    for (const reader of [page, background]) {
      await openSpec(reader, issue.key, opening);
      const restored = documentEditor(reader).locator(`[data-block-id="${id}"]`);
      await expect(restored).toHaveAttribute("data-outline-folded", "");
      await expect(restored.locator("p").filter({ hasText: body })).toHaveAttribute(
        "hidden",
        "until-found"
      );
    }
    expect(await kept()).toEqual([id]);
  } finally {
    await background.close();
  }
});

interface OutlineFrameRow {
  kind: string;
  hidden: string | null;
  left: number;
  top: number;
  width: number;
  height: number;
}

interface OutlineFrameGeometry {
  first: OutlineFrameRow[];
  settled: OutlineFrameRow[];
}

// SLOW(>=2s): Compares the first visible editor frame with the geometry after Mermaid renders.
test("outline rows restore a saved fold before the first visible frame @webkit @phone", async ({
  page,
}, testInfo) => {
  const following = "The next section";
  const markdown = [
    "# Greenhouse",
    "The hidden shelves hold seed trays.",
    `# ${following}`,
    "The path stays open.",
    [
      "```mermaid",
      "flowchart TD",
      ...Array.from({ length: 18 }, (_, index) => `N${index}[Bench ${index}] --> N${index + 1}`),
      "```",
    ].join("\n"),
    "| Tray | Seeds |\n| --- | --- |\n| Cedar | 12 |",
    "- Mark the pots",
    "> Leave the porch clear.",
    ...Array.from({ length: 300 }, (_, index) => `A row of garden tools ${index + 1}.`),
  ].join("\n\n");
  const { editor, issue } = await openOutliner(page, markdown, "A row of garden tools 300.");
  await pressOutlineChevron(page, editor.getByRole("heading", { name: "Greenhouse" }));
  await expect(editor.getByText("The hidden shelves hold seed trays.")).toHaveAttribute(
    "hidden",
    "until-found"
  );

  await page.addInitScript(() => {
    function read(): OutlineFrameRow[] | undefined {
      const surface = document.querySelector(".proof-editor[data-outline-rows] .ProseMirror");
      if (!surface?.querySelector(":scope > h1") || surface.getBoundingClientRect().height === 0)
        return;
      return Array.from(surface.children, (row) => {
        const { left, top, width, height } = row.getBoundingClientRect();
        const kind = row.matches(".proof-mermaid-block") ? "mermaid" : row.tagName;
        return { kind, hidden: row.getAttribute("hidden"), left, top, width, height };
      });
    }
    const measure = () => {
      const first = read();
      if (!first) {
        requestAnimationFrame(measure);
        return;
      }
      const firstAt = performance.now();
      Object.defineProperty(window, "__outlineFirstFrame", {
        value: () => {
          if (performance.now() - firstAt < 2_000) return undefined;
          const settled = read();
          return settled && { first, settled };
        },
      });
    };
    requestAnimationFrame(measure);
  });
  await openSpec(page, issue.key, "The path stays open.");
  await expect(editor.getByRole("img", { name: "Rendered Mermaid diagram" })).toBeVisible();
  const result = await page.waitForFunction(
    () => {
      const read = Reflect.get(window, "__outlineFirstFrame") as
        | (() => OutlineFrameGeometry | undefined)
        | undefined;
      return read?.();
    },
    undefined,
    { polling: "raf" }
  );
  const geometry = await result.jsonValue();
  await result.dispose();
  if (geometry === undefined) throw new Error("No editor frame geometry was captured");
  const { first, settled } = geometry;
  await testInfo.attach("first and settled editor block geometry", {
    body: JSON.stringify({ first, settled: settled.slice(0, first.length) }),
    contentType: "application/json",
  });
  expect(first.map(({ kind }) => kind)).toContain("mermaid");
  expect(first.length).toBeGreaterThanOrEqual(8);
  expect(first[1]).toMatchObject({ kind: "P", hidden: "until-found" });
  expect(settled.length).toBeGreaterThanOrEqual(first.length);
  for (const [index, initial] of first.entries()) {
    const final = settled[index];
    expect(final.kind).toBe(initial.kind);
    for (const axis of ["left", "top", "width", "height"] as const) {
      expect
        .soft(Math.abs(initial[axis] - final[axis]), `${initial.kind} row ${index + 1} ${axis}`)
        .toBeLessThan(1);
    }
  }
  await expect(editor.getByText("The hidden shelves hold seed trays.")).toHaveAttribute(
    "hidden",
    "until-found"
  );
});

for (const cause of ["block link", "caret entry", "peer edit"] as const) {
  // SLOW(>=2s): Folds a live section and reopens the document after the temporary reveal.
  test(`outline rows restore a fold after ${cause} reveals it @webkit @phone`, async ({
    page,
    browser,
  }) => {
    const hiddenWords = "Roses grow behind the garden wall.";
    const following = "Tools by the gate.";
    const opening = [
      "The path starts by the house.",
      ...Array.from({ length: 35 }, (_, index) => `Paving stone ${index + 1}.`),
    ];
    const markdown = [...opening, "# Garden wall", hiddenWords, "# Gate", following].join("\n\n");
    const { editor, issue } = await openOutliner(page, markdown, following);
    const heading = editor.getByRole("heading", { name: "Garden wall" });
    const hidden = editor.locator(":scope > p").filter({ hasText: hiddenWords });
    await expect(hidden).toHaveAttribute("data-block-id", /\S/);
    await pressOutlineChevron(page, heading);
    await expect(hidden).toHaveAttribute("hidden", "until-found");
    let wordsAfter = hiddenWords;
    const peerWords = "A new shelf arrived.";
    const peerRow = editor.locator(":scope > p").filter({ hasText: peerWords });
    if (cause === "block link") {
      const id = await hidden.getAttribute("data-block-id");
      if (!id) throw new Error("The folded paragraph has no block address");
      await editor.locator(":scope > p").first().scrollIntoViewIfNeeded();
      await expect(heading).not.toBeInViewport();
      const foldedHeading = await heading.elementHandle();
      await page.goto(new URL(`#b-${encodeURIComponent(id)}`, page.url()).href);
      const headingRow = editor.locator("h1", { hasText: "Garden wall" });
      expect(await headingRow.evaluate((row, before) => row === before, foldedHeading)).toBe(true);
      await foldedHeading.dispose();
      await expect(hidden).toBeInViewport();
    } else if (cause === "caret entry") {
      await placeCaret(page, "after", hiddenWords, hidden);
      await expect(hidden).not.toHaveAttribute("hidden");
      await page.keyboard.press("x");
      wordsAfter += "x";
    } else {
      const bob = await asUser(browser, "bob");
      try {
        const peer = await bob.newPage();
        await openSpec(peer, issue.key, following);
        await placeCaret(peer, "after", hiddenWords);
        await peer.keyboard.press("Enter");
        await peer.keyboard.type(peerWords);
        await expect(peerRow).toBeVisible();
      } finally {
        await bob.close();
      }
    }
    await expect(hidden).not.toHaveAttribute("hidden");
    await expect(hidden).toBeVisible();
    await expect.poll(() => documentTexts(hidden)).toEqual([wordsAfter]);
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toContain(cause === "peer edit" ? peerWords : wordsAfter);
    await openSpec(page, issue.key, following);
    await expect(hidden).toHaveText(wordsAfter);
    await expect(hidden).toHaveAttribute("hidden", "until-found");
    if (cause === "peer edit") await expect(peerRow).toHaveAttribute("hidden", "until-found");
  });
}

// SLOW(>=2s): Opens an outline whose searchable paragraph starts outside the viewport.
test("outline rows keep offscreen paragraph text findable @webkit @phone", async ({ page }) => {
  const needle = "Copper clock from the observatory";
  const before = Array.from({ length: 80 }, (_, index) => `Shelf ${index + 1}.`);
  const after = Array.from({ length: 35 }, (_, index) => `Case ${index + 1}.`);
  const { editor } = await openOutliner(
    page,
    [...before, needle, ...after].join("\n\n"),
    "Case 35."
  );
  const row = editor.getByText(needle, { exact: true });
  await editor.getByText("Shelf 1.", { exact: true }).click();
  await expect(row).not.toBeInViewport();
  expect(
    await page.evaluate((query) => {
      if (!("find" in window) || typeof window.find !== "function")
        throw new Error("The browser lacks native find");
      return window.find(query) === true;
    }, needle)
  ).toBe(true);
  await expect(row).toBeInViewport();
  expect(await page.evaluate(() => window.getSelection()?.toString())).toBe(needle);
  await page.keyboard.press("ArrowRight");
  await page.keyboard.press("x");
  await expect(editor).toContainText(`${needle}x`);
});

// SLOW(>=2s): Opens a real empty document and compares the painted placeholder with the native caret line.
test("outline rows paint the empty placeholder on the caret line @webkit @phone", async ({
  page,
}) => {
  await installEditorHandles(page);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A blank notebook" });
  const { artifact } = await createIssueArtifact(issue.key, { content: "", name: "Notebook.md" });
  await page.goto(`/issues/${issue.key}/artifacts/${artifact.slug}`);
  const editor = documentEditor(page);
  const paragraph = editor.locator(':scope > p[data-outline-row="paragraph"].is-editor-empty');
  await expect(paragraph).toHaveAttribute("data-placeholder", /\S/);
  await paragraph.click();
  const line = await paragraph.evaluate((element) => {
    const editor = element.closest(".ProseMirror");
    const view = editor && window.__dispatchEditorHandles?.get(editor)?.view;
    if (!view?.hasFocus()) throw new Error("The empty editor has no focused caret");
    const caret = view.coordsAtPos(view.state.selection.from);
    const bounds = element.getBoundingClientRect();
    const placeholder = getComputedStyle(element, "::after");
    return {
      caret,
      x: bounds.left + Number.parseFloat(placeholder.left),
      y: bounds.top + Number.parseFloat(placeholder.top),
      width: Math.min(bounds.width, 120),
      height: Number.parseFloat(placeholder.lineHeight),
      content: placeholder.content,
    };
  });
  expect(line.content).not.toBe("none");
  expect(Math.abs(line.x - line.caret.left), "placeholder starts at the caret").toBeLessThan(1);
  expect(line.y, "placeholder line crosses the caret").toBeLessThan(line.caret.bottom);
  expect(line.y + line.height, "placeholder line crosses the caret").toBeGreaterThan(
    line.caret.top
  );
  const clip = { x: line.x, y: line.y, width: line.width, height: line.height };
  const painted = await page.screenshot({ clip, animations: "disabled" });
  const blank = await page.screenshot({
    clip,
    animations: "disabled",
    style: ".proof-editor p.is-editor-empty::after { visibility: hidden !important; }",
  });
  expect(painted.equals(blank), "placeholder ink paints on the caret line").toBe(false);
  await page.keyboard.press("x");
  await expect(editor).toHaveText("x");
  await expect(paragraph).toHaveCount(0);
});

// SLOW(>=2s): Opens a tall document and exercises the gutter with both caret positions.
test("outline rows fold and unfold without scrolling with the caret inside or outside @webkit @phone", async ({
  page,
}, testInfo) => {
  await setOutlineTimingViewport(page);
  await installEditorHandles(page);
  const padding = (name: string) =>
    Array.from({ length: 35 }, (_, index) => `${name} ${index + 1}`).join("\n\n");
  const { editor } = await openOutliner(
    page,
    `${padding("Before")}\n\nOld pier\n\n# Brightwater\n\nSandy inlet\n\n# Cormorant\n\n${padding("After")}\n`,
    "After 35"
  );
  const heading = editor.getByRole("heading", { name: "Brightwater" });
  const inlet = editor.locator("p", { hasText: "Sandy inlet" });
  await expect(heading).toHaveAttribute("data-outline-foldable", "", { timeout: 2_000 });
  await placeCaret(page, "after", "Brightwater", heading);
  const place = () =>
    editor.evaluate((dom) => {
      const view = window.__dispatchEditorHandles?.get(dom)?.view;
      if (!view) throw new Error("The document has no editing view");
      const scroll = [];
      for (let element: Element | null = dom; element; element = element.parentElement) {
        scroll.push(element.scrollTop);
      }
      return {
        anchor: view.state.selection.anchor,
        head: view.state.selection.head,
        focused: view.hasFocus(),
        scroll: [window.scrollY, ...scroll],
      };
    });
  const headingEnd = await place();
  const afterPaint = () =>
    page.evaluate(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
      return promise;
    });
  const pressAndMeasure = async (folded: boolean) => {
    const observation = await observeOutlinePaint(inlet, { folded });
    try {
      await pressOutlineChevron(page, heading, false);
      const measured = await observation.evaluate(({ paint }) => paint);
      if (!measured || measured.inputAt === null) throw new Error("The fold change did not paint");
      const localMs = measured.paintAt - measured.inputAt;
      await testInfo.attach("outline chevron latency in milliseconds", {
        body: JSON.stringify({ folded, localMs }),
        contentType: "application/json",
      });
      const action = folded ? "fold" : "unfold";
      expect.soft(localMs, `${action} release-to-paint latency (ms)`).toBeGreaterThanOrEqual(0);
      expect.soft(localMs, `${action} release-to-paint latency (ms)`).toBeLessThan(200);
    } finally {
      await observation.dispose();
    }
  };
  for (const [caret, where] of [
    ["Old pier", "outside"],
    ["Sandy inlet", "inside"],
  ] as const) {
    await placeCaret(page, "after", caret);
    await heading.evaluate((row) => row.scrollIntoView({ behavior: "instant", block: "center" }));
    await expect(heading).toBeInViewport();
    await afterPaint();
    const before = await place();
    expect(before.focused).toBe(true);
    expect(
      before.scroll.some((offset) => offset > 0),
      `${where}: scrolled document`
    ).toBe(true);
    if (where === "inside") expect(before.anchor).not.toBe(headingEnd.anchor);
    const expected =
      where === "inside" ? { ...before, anchor: headingEnd.anchor, head: headingEnd.head } : before;
    await pressAndMeasure(true);
    await expect(inlet).toHaveAttribute("hidden", "until-found");
    await afterPaint();
    expect(await place(), `${where}: caret, focus and scroll after folding`).toEqual(expected);
    await pressAndMeasure(false);
    await expect(inlet).not.toHaveAttribute("hidden");
    await afterPaint();
    expect(await place(), `${where}: caret, focus and scroll after unfolding`).toEqual(expected);
  }
});

// SLOW(>=2s): Folds a host with no visible text and presses Delete at the resulting caret.
test("outline rows keep a folded callout when Delete follows a chevron press @phone", async ({
  page,
}) => {
  const { editor } = await openOutliner(
    page,
    ":::callout{#seed-packets}\n# Seed packets\n\nKeep the labels dry.\n:::",
    "Keep the labels dry."
  );
  const host = editor.locator('[data-outline-row="callout"]');
  const child = editor.getByText("Keep the labels dry.", { exact: true });
  await placeCaret(page, "after", "Keep the labels dry.", child);
  await pressOutlineChevron(page, host);
  await expect(child).toHaveAttribute("hidden", "until-found");
  await page.keyboard.press("Delete");
  await expect(host).toHaveAttribute("data-outline-folded");
  await pressOutlineChevron(page, host);
  await expect(child).toBeVisible();
});

// SLOW(>=2s): Uses a native checkbox drag and then both ways of checking the moved item.
test("outline rows move an unordered task by its checkbox and still let the checkbox toggle", async ({
  page,
}) => {
  const { editor } = await openOutliner(
    page,
    "- [ ] Pack seeds\n- Water sage\n- Mulch mint\n",
    "Mulch mint"
  );
  const task = editor.locator("li", { hasText: "Pack seeds" });
  const marker = task.getByRole("checkbox");
  const target = editor.locator("li > p", { hasText: "Mulch mint" });
  await marker.scrollIntoViewIfNeeded();
  const [from, to] = await Promise.all([marker.boundingBox(), target.boundingBox()]);
  if (!from || !to) throw new Error("The task and its drop target must both be visible");
  const x = from.x + from.width / 2;
  const y = from.y + from.height / 2;
  await page.mouse.move(x, y);
  await page.mouse.down();
  try {
    await page.mouse.move(x + 10, y, { steps: 3 });
    await page.mouse.move(to.x + 10, to.y + to.height - 2, { steps: 12 });
    await expect(page.locator(".proof-outline-drop-line")).toBeVisible({ timeout: 2_000 });
  } finally {
    await page.mouse.up();
  }
  await expect(editor.locator("li > p")).toHaveText(["Water sage", "Mulch mint", "Pack seeds"]);
  await expect(marker).not.toBeChecked();
  await marker.click();
  await expect(marker).toBeChecked();
  await marker.press("Space");
  await expect(marker).not.toBeChecked();
});

// SLOW(>=2s): Reads the live editor's markers, section indentation and table boundary at each width.
test("outline rows draw one marker per block and indent the section at desktop and phone widths @webkit @phone", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const assets = await createIssue({ project: "CORE", title: "Greenhouse photographs" });
  const { artifact, version } = await uploadIssueFile(assets.key, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "greenhouse.png",
  });
  const pictureName = "Greenhouse picture";
  const issue = await createIssue({
    project: "CORE",
    title: "Outline marker examples",
    spec: [
      "Pebbles",
      "# Shore",
      "Sand",
      "### Dunes",
      "Grass",
      "- Fern\n\n  Fronds along the path\n\n  - Bracken",
      "100. Sage\n101. [ ] Thyme",
      "- [ ] Water the pots",
      [
        "| Plant | Light | Seasonal watering | Soil mix | Planting depth | Spacing | Winter protection |",
        "| --- | --- | --- | --- | --- | --- | --- |",
        "| Aster | Sun | Every week | Loam | Shallow | 30 cm | Mulch |",
      ].join("\n"),
      "```txt\nprint(1)\n```",
      "```mermaid\ngraph TD\nSeed --> Sprout\n```",
      "> A quotation",
      "---",
      `![${pictureName}](dispatch://${assets.key}/artifact/${artifact.slug}@v${version.number})`,
      ":::requirement{#shade}\nKeep shade over the seedlings.\n:::",
      "# End",
    ].join("\n\n"),
  });
  await openSpec(page, issue.key, "End");
  const editor = documentEditor(page);
  const rows = editor.locator("[data-outline-row]");
  const ordered = editor.locator("ol[start='100'] > li[data-outline-row]");
  const checkbox = editor.locator('ul > li > input[data-task-checkbox="true"]');
  const orderedCheckbox = ordered.locator('input[data-task-checkbox="true"]');
  const picture = rows
    .filter({ has: page.getByRole("img", { exact: true, name: pictureName }) })
    .getByRole("img", { exact: true, name: pictureName });
  await expect(picture).toHaveAttribute("src", versionPath(artifact, version.number));
  await picture.scrollIntoViewIfNeeded();
  await expect
    .poll(() => picture.evaluate((image: HTMLImageElement) => image.naturalWidth))
    .toBeGreaterThan(0);
  const diagram = editor.locator("[data-outline-row].proof-mermaid-block");
  await checkbox.click();
  await expect(checkbox).toBeChecked();
  await checkbox.click();
  await expect(checkbox).not.toBeChecked();
  await orderedCheckbox.click();
  await expect(orderedCheckbox).toBeChecked();
  await orderedCheckbox.click();
  await expect(orderedCheckbox).not.toBeChecked();
  await page.addStyleTag({ content: "[data-outline-row] { scroll-margin-block-start: 120px; }" });
  if (process.env.OUTLINE_CLIP_TABLE_MARKER === "1") {
    await page.addStyleTag({
      content: '[data-outline-row="table"] { overflow: hidden !important; }',
    });
  }
  for (const width of [1440, 800, 390]) {
    await page.setViewportSize({ width, height: 900 });
    await expect(rows).toHaveCount(19, { timeout: 2_000 });
    await expect(ordered).toHaveCount(2);
    await expect(checkbox).toHaveCount(1);
    await expect(orderedCheckbox).toHaveCount(1);
    await expect(picture).toHaveCount(1);
    await expect(diagram).toHaveCount(1);
    await expect(diagram.getByRole("img", { name: "Rendered Mermaid diagram" })).toBeVisible();
    await page.evaluate(() => document.fonts.ready.then(() => undefined));
    const geometry = await rows.evaluateAll((elements) =>
      elements.map((element) => {
        const box = element.getBoundingClientRect();
        const opening = element.matches("li") ? element.querySelector(":scope > p") : element;
        const list = element.parentElement;
        const ordinal =
          list instanceof HTMLOListElement
            ? list.start + Array.from(list.children).indexOf(element)
            : undefined;
        return {
          x: box.x,
          name: opening?.textContent?.trim().slice(0, 40) || element.tagName,
          item: element.matches("li"),
          task: Array.from(element.querySelectorAll('input[data-task-checkbox="true"]')).some(
            (input) => input.closest("li") === element
          ),
          ordinal,
          quote: element.matches("blockquote"),
          fontSize: getComputedStyle(element).fontSize,
          fontWeight: Number(getComputedStyle(element).fontWeight),
          table: element.matches('[data-outline-row="table"]'),
        };
      })
    );
    const [intro, heading, child, subhead, grandchild] = geometry;
    expect(geometry.filter(({ name }) => name === "Fronds along the path")).toHaveLength(1);
    expect(geometry.filter(({ name }) => name === "Bracken")).toHaveLength(1);
    expect(heading.fontSize).toBe(intro.fontSize);
    expect(heading.fontWeight).toBeGreaterThan(intro.fontWeight);
    expect(child.x).toBeGreaterThan(heading.x);
    expect(subhead.x).toBe(child.x);
    expect(grandchild.x).toBeGreaterThan(subhead.x);
    const quote = geometry.find((row) => row.quote);
    expect(quote?.x).toBeGreaterThan(heading.x);
    if (width >= 800) expect(quote?.x).toBe(grandchild.x);
    expect(geometry.filter((row) => row.table)).toHaveLength(1);
    for (const [index, item] of geometry.entries()) {
      const row = rows.nth(index);
      const label = `${width}px, ${item.name}`;
      await row.evaluate((element) =>
        element.scrollIntoView({ behavior: "instant", block: "start" })
      );
      const clip = await outlineMarkClip(row, "::before");
      const shot = (style?: string) => page.screenshot({ animations: "disabled", clip, style });
      const painted = await shot();
      const hideBullet = `
        [data-outline-row]::before { visibility: hidden !important; }
        .ProseMirror > p[data-outline-row="paragraph"] { border-image-source: none !important; }
        .proof-outline-unindented-paragraph {
          background-image: none !important;
        }
      `;
      const withoutBullet = await shot(hideBullet);
      expect(painted.equals(withoutBullet), `${label}: outline marker paint`).toBe(
        item.task && item.ordinal === undefined
      );
      if (item.table && width === 390) {
        const scrollBox = row.locator(":scope > table, [data-markdown-table-scroll]");
        await expect(scrollBox).toHaveCSS("overflow-x", /^(auto|scroll)$/);
        const scroll = await scrollBox.evaluate((box) => {
          const cell = box.querySelector("th");
          if (!cell) throw new Error("The table body has no header cell");
          box.scrollLeft = 0;
          const before = cell.getBoundingClientRect().left;
          box.scrollLeft = box.scrollWidth;
          return { distance: box.scrollLeft, firstCell: cell.getBoundingClientRect().left, before };
        });
        expect(scroll.distance, `${label}: the table body scrolls`).toBeGreaterThan(0);
        expect(scroll.firstCell, `${label}: the first cell moves left`).toBeLessThan(scroll.before);
        expect(await outlineMarkClip(row, "::before")).toEqual(clip);
        expect(painted.equals(await shot()), `${label}: the table bullet stays painted`).toBe(true);
      }
      if (item.item) {
        expect(
          await row.evaluate((element) => getComputedStyle(element).listStyleType),
          `${label}: no extra native list marker`
        ).toBe("none");
      }
      if (item.task) {
        const taskCheckbox = row.locator('input[data-task-checkbox="true"]');
        const box = await taskCheckbox.boundingBox();
        if (!box) throw new Error("The task marker has no box");
        if (item.ordinal === undefined) {
          expect(
            box.x + box.width,
            `${label}: checkbox ends at the text column`
          ).toBeLessThanOrEqual(item.x + 1);
        } else {
          expect(
            box.x,
            `${label}: the ordered checkbox stays beside the text`
          ).toBeGreaterThanOrEqual(item.x - 1);
        }
        const hit = await taskCheckbox.evaluate((element) => {
          const { x, y, width, height } = element.getBoundingClientRect();
          return document.elementFromPoint(x + width / 2, y + height / 2) === element;
        });
        expect(hit, `${label}: checkbox is the usable marker`).toBe(true);
      }
      const ordinal = item.ordinal;
      if (ordinal !== undefined) {
        const position = ordinal - 99;
        const literal = await shot(
          `ol[start="100"] > li:nth-child(${position})[data-outline-row]::before { content: "${ordinal}" "." !important; }`
        );
        expect(painted.equals(literal), `${label}: paints ${ordinal}.`).toBe(true);
        const marker = `ol[start="100"] > li:nth-child(${position})[data-outline-row]`;
        const withoutDot = await shot(`${marker}::before { background-image: none !important; }`);
        expect(painted.equals(withoutDot), `${label}: no dot behind the number`).toBe(true);
        const withDot = await shot(
          `${marker}::before { background-image: var(--outline-dot-paint) !important; }`
        );
        expect(painted.equals(withDot), `${label}: a dot would change the pixels`).toBe(false);
        const textClip = { ...clip, x: Math.ceil(item.x), width: 8 };
        const textWithMarker = await page.screenshot({ animations: "disabled", clip: textClip });
        const textWithoutMarker = await page.screenshot({
          animations: "disabled",
          clip: textClip,
          style: hideBullet,
        });
        expect(textWithMarker.equals(textWithoutMarker), `${label}: number clears the text`).toBe(
          true
        );
      }
    }
  }
});

for (const fixture of outlineTimingFixtures) {
  // SLOW(>=2s): Loads the largest document shape and types into the room with a peer connected.
  test(`outline rows type within 200 ms and sync in ${fixture.name} @webkit @phone`, async ({
    page,
    browser,
  }, testInfo) => {
    await setOutlineTimingViewport(page);
    const { editor, issue } = await openOutliner(
      page,
      `${fixture.body}\n\nTyping perch\n`,
      "Typing perch"
    );
    const bob = await asUser(browser, "bob", { viewport: page.viewportSize() });
    try {
      const other = await bob.newPage();
      await openSpec(other, issue.key, "Typing perch");
      const peer = documentEditor(other);
      for (const side of [editor, peer]) {
        await expect(side.locator("[data-outline-row]")).toHaveCount(fixture.rows, {
          timeout: 2_000,
        });
        if (fixture.rows === 2) await expect(side.locator("tr")).toHaveCount(620);
      }
      const paragraph = editor.locator(fixture.target).first();
      const typed = `${fixture.text}x`;
      const peerText = peer.locator(fixture.target).first();
      await paragraph.scrollIntoViewIfNeeded();
      await peerText.scrollIntoViewIfNeeded();
      await placeCaret(page, "after", fixture.text, paragraph);
      expect(await documentTexts(paragraph)).toEqual([fixture.text]);
      expect(await documentTexts(peerText)).toEqual([fixture.text]);
      await expect(paragraph).toBeInViewport();
      await expect(peerText).toBeInViewport();
      const [local, remote] = await Promise.all([
        observeOutlinePaint(paragraph, { input: "x", text: typed }),
        observeOutlinePaint(peerText, { text: typed }),
      ]);
      await page.keyboard.press("x");
      const [localPaint, peerPaint] = await Promise.all([
        local.evaluate(({ paint }) => paint),
        remote.evaluate(({ paint }) => paint),
      ]);
      await Promise.all([local.dispose(), remote.dispose()]);
      if (!localPaint || localPaint.inputAt === null)
        throw new Error("The local edit did not paint");
      if (!peerPaint) throw new Error("The peer edit did not arrive and paint");
      const localMs = localPaint.paintAt - localPaint.inputAt;
      const peerMs = peerPaint.paintAt - localPaint.inputAt;
      await testInfo.attach("outline character latency in milliseconds", {
        body: JSON.stringify({ localMs, peerMs }),
        contentType: "application/json",
      });
      expect(localMs, "local key-to-paint latency (ms)").toBeGreaterThanOrEqual(0);
      expect(localMs, "local key-to-paint latency (ms)").toBeLessThan(200);
      expect(peerMs, "peer key-to-paint latency (ms)").toBeGreaterThanOrEqual(0);
      await expect.poll(() => documentTexts(peerText)).toEqual([typed]);
    } finally {
      await bob.close();
    }
  });

  // SLOW(>=2s): Builds the complete document and splits a top-level paragraph on the live page.
  test(`outline rows paint Enter in a document with ${fixture.name} @webkit @phone`, async ({
    page,
  }, testInfo) => {
    await setOutlineTimingViewport(page);
    const spec =
      fixture.rows === 2 ? `Typing perch\n\n${fixture.body}` : `${fixture.body}\n\nTyping perch`;
    const { editor } = await openOutliner(page, spec, "Typing perch");
    const rows = editor.locator("[data-outline-row]");
    await expect(rows).toHaveCount(fixture.rows);
    if (fixture.rows === 2) await expect(editor.locator("tr")).toHaveCount(620);
    const paragraph = editor.locator(":scope > p").first();
    const watchNative = testInfo.project.name === "webkit-iphone";
    const localMs = await measureOutlineEnter(page, paragraph, fixture.splitText, {
      native: watchNative,
    });
    await testInfo.attach("outline Enter latency in milliseconds", {
      body: JSON.stringify({ localMs }),
      contentType: "application/json",
    });
    expect(localMs, "Enter key-to-paint latency (ms)").toBeGreaterThanOrEqual(0);
    if (!(watchNative && fixture.rows === 4_392))
      expect(localMs, "Enter key-to-paint latency (ms)").toBeLessThan(200);
    await expect(rows).toHaveCount(fixture.rows + 1);
  });
}

// SLOW(>=2s): Creates a real word comment, then folds and moves its section.
test("outline rows preserve the block ID and word comment through keyboard fold and handle drag @phone", async ({
  page,
}) => {
  const { editor, issue } = await openOutliner(
    page,
    "# Hazel\n\nFirst bank\n\n# Juniper\n\nNotes for the tide\n\n# Willow\n\nLast bank\n",
    "Last bank"
  );
  const heading = editor.getByRole("heading", { name: "Juniper" });
  await expect(heading).toHaveAttribute("data-outline-foldable", "", { timeout: 2_000 });
  await selectEditorText(page, "the tide");
  await barAction(page, "Comment");
  const form = page.getByRole("form", { name: "Comment composer" });
  await form.getByLabel("Comment").fill("Read the tide before crossing.");
  await form.getByRole("button", { exact: true, name: "Send" }).click();
  const body = editor.locator("p", { hasText: "Notes for the tide" });
  const mark = body.locator('span[data-proof="comment"][data-id]');
  await expect(mark).toHaveText("the tide");
  const markId = await mark.getAttribute("data-id");
  const blockId = await body.getAttribute("data-block-id");
  if (!markId || !blockId) throw new Error("The comment and its paragraph must have stable IDs");
  const anchor = {
    block_id: blockId,
    mark_id: markId,
    orphaned: false,
    quote: "the tide",
  };
  const storedComment = async () =>
    (await listComments(issue.key, issue.primary_artifact_id)).find(
      (comment) => comment.anchor?.mark_id === markId
    );
  await expect
    .poll(storedComment)
    .toMatchObject({ anchor, body: "Read the tide before crossing." });
  const commentId = (await storedComment())?.id;
  expect(commentId).toBeTruthy();
  await placeCaret(page, "after", "Juniper");
  const key = await keys(page);
  await page.keyboard.press(`${key.mod}+Alt+f`);
  await expect(body).toHaveAttribute("hidden", "until-found");
  await dragBlock(page, heading, editor.getByRole("heading", { name: "Hazel" }), "before");
  await expect(editor.locator("h1")).toHaveText(["Juniper", "Hazel", "Willow"]);
  await expect(body).toHaveAttribute("hidden", "until-found");
  await pressOutlineChevron(page, heading);
  await expect(body).not.toHaveAttribute("hidden");
  await expect(body).toHaveText("Notes for the tide");
  await expect(body).toHaveAttribute("data-block-id", blockId);
  await expect(mark).toHaveAttribute("data-id", markId);
  await expect(mark).toHaveText("the tide");
  await expect
    .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
    .toMatch(/# Juniper[\s\S]*# Hazel[\s\S]*# Willow/);
  await openSpec(page, issue.key, "Last bank");
  await expect(body).toHaveAttribute("data-block-id", blockId);
  await expect(heading.locator("xpath=following-sibling::*[1]")).toHaveText("Notes for the tide");
  await expect(mark).toHaveAttribute("data-id", markId);
  await expect(mark).toHaveText("the tide");
  await expect.poll(storedComment).toMatchObject({
    anchor,
    body: "Read the tide before crossing.",
    id: commentId,
  });
});

async function checkOutlineTable(page: Page, sorted: boolean) {
  await installEditorHandles(page);
  const { editor } = await openOutliner(
    page,
    "# Before\n\nHandbook\n\n# Seed list\n\n| Plant | Bags |\n| --- | --- |\n| Yarrow | 2 |\n| Aster | 1 |\n\n# After\n\nIndex\n",
    "Index"
  );
  const heading = editor.getByRole("heading", { name: "Seed list" });
  await expect(heading).toHaveAttribute("data-outline-foldable", "", { timeout: 2_000 });
  const frame = editor.locator("[data-markdown-table-frame]");
  await expect(frame).toHaveAttribute("data-outline-row", "table");
  const table = frame.locator("table");
  await expect(table).not.toHaveAttribute("data-outline-row");
  const widthColumn = table.locator("tr > :is(th, td):first-child");
  const header = widthColumn.first();
  await widthColumn.evaluateAll((cells) => {
    const root = cells[0]?.closest(".ProseMirror");
    const view = root && window.__dispatchEditorHandles?.get(root)?.view;
    if (!view || cells.length !== 3) throw new Error("Cannot set a width on all three table cells");
    const transaction = view.state.tr;
    for (const cell of cells) {
      const position = view.posAtDOM(cell, 0) - 1;
      const node = transaction.doc.nodeAt(position);
      if (node?.type.name !== "table_header" && node?.type.name !== "table_cell") {
        throw new Error("Table column width must be stored on the cell");
      }
      transaction.setNodeMarkup(position, undefined, { ...node.attrs, colwidth: [116] });
    }
    view.dispatch(transaction);
  });
  await expect(header).toHaveAttribute("data-colwidth", "116");
  const bags = frame.getByRole("cell", { name: "2", exact: true });
  await placeCaret(page, "after", "2", bags);
  await page.keyboard.press("7");
  await expect(frame.getByRole("cell", { name: "27", exact: true })).toBeVisible();
  if (sorted) await header.getByRole("button", { name: "Sort by Plant" }).click();
  const cells = table.locator("tr:visible > td > p");
  const content = sorted ? ["Aster", "1", "Yarrow", "27"] : ["Yarrow", "27", "Aster", "1"];
  await expect(cells).toHaveText(content);
  const readCellIds = () =>
    editor.evaluate((root) => {
      const view = window.__dispatchEditorHandles?.get(root)?.view;
      if (!view) throw new Error("Missing editor view for the table");
      const ids: (string | null)[] = [];
      view.state.doc.descendants((node) => {
        if (node.type.name !== "table_cell") return;
        const id: unknown = node.firstChild?.attrs.blockId;
        ids.push(typeof id === "string" ? id : null);
        return false;
      });
      return ids;
    });
  const cellIds = await readCellIds();
  expect(cellIds.every(Boolean)).toBe(true);
  expect(new Set(cellIds).size).toBe(content.length);
  const width = await header.evaluate((element) => element.getBoundingClientRect().width);
  expect(width).toBeGreaterThan(0);
  const originalFrame = await frame.elementHandle();
  const originalTable = await table.elementHandle();
  const expectKeptTable = async () => {
    expect(await frame.evaluate((element, original) => element === original, originalFrame)).toBe(
      true
    );
    expect(await table.evaluate((element, original) => element === original, originalTable)).toBe(
      true
    );
    await expect(cells).toHaveText(content);
    expect(await readCellIds()).toEqual(cellIds);
    if (sorted) await expect(header).toHaveAttribute("aria-sort", "ascending");
    await expect(header).toHaveAttribute("data-colwidth", "116");
    expect(await header.evaluate((element) => element.getBoundingClientRect().width)).toBe(width);
  };
  try {
    await pressOutlineChevron(page, heading);
    await expect(frame).toHaveAttribute("hidden", "until-found");
    await pressOutlineChevron(page, heading);
    await expect(frame).not.toHaveAttribute("hidden");
    await expectKeptTable();
    await dragBlock(
      page,
      editor.getByRole("heading", { name: "Before" }),
      editor.getByRole("heading", { name: "After" }),
      "before"
    );
    await expect(editor.locator("h1")).toHaveText(["Seed list", "Before", "After"]);
    await expect(heading.locator("xpath=following-sibling::*[1]")).toHaveAttribute(
      "data-outline-row",
      "table"
    );
    await expectKeptTable();
    if (sorted) {
      await dragBlock(page, heading, editor.getByRole("heading", { name: "After" }), "after");
      await expect(editor.locator("h1")).toHaveText(["Seed list", "Before", "After"]);
      await expectKeptTable();
    }
  } finally {
    await Promise.all([originalFrame.dispose(), originalTable.dispose()]);
  }
}

// SLOW(>=2s): Folds a real plain table and moves the heading before it with the drag handle.
test("outline rows preserve a plain table when its section folds and a heading is dragged @phone", async ({
  page,
}) => {
  await checkOutlineTable(page, false);
});

// SLOW(>=2s): Requires the table controls integration fixture to sort a real table before moving a heading.
test("outline rows preserve a sorted table when its section folds and a heading is dragged @outline-tables @phone", async ({
  page,
}) => {
  await checkOutlineTable(page, true);
});

// SLOW(>=2s): Filters a live table, tries to move its section, and repeats the drag after clearing the filter.
test("outline rows refuse to move a heading with a filtered table @phone", async ({ page }) => {
  const { editor } = await openOutliner(
    page,
    "# Seed list\n\n| Plant | Bags |\n| --- | --- |\n| Yarrow | 2 |\n| Aster | 1 |\n\n# After\n\nIndex",
    "Index"
  );
  const heading = editor.getByRole("heading", { name: "Seed list" });
  const after = editor.getByRole("heading", { name: "After" });
  const frame = editor.locator("[data-markdown-table-frame]");
  const plants = frame.locator("tr:visible > td:first-child");
  await frame.getByRole("button", { name: "Search and filter", exact: true }).click();
  await frame.getByRole("button", { name: "Filter Plant", exact: true }).click();
  await page.getByRole("option", { name: /^Yarrow.*1 row$/ }).click();
  await page.keyboard.press("Escape");
  await expect(plants).toHaveText(["Yarrow"]);
  await dragBlock(page, heading, after, "after");
  await expect(editor.locator("h1")).toHaveText(["Seed list", "After"]);
  await expect(plants).toHaveText(["Yarrow"]);

  await frame.getByRole("button", { name: "Remove Plant: Yarrow filter", exact: true }).click();
  await expect(plants).toHaveText(["Yarrow", "Aster"]);
  await dragBlock(page, heading, after, "after");
  await expect(editor.locator("h1")).toHaveText(["After", "Seed list"]);
  await expect(heading.locator("xpath=following-sibling::*[1]")).toHaveAttribute(
    "data-outline-row",
    "table"
  );
});

interface SavedFoldPicture {
  folded: string[];
  hidden: string[];
}

function savedFoldItem(editor: Locator, words: string) {
  return editor.locator(`xpath=.//li[p[normalize-space(.)="${words}"]]`);
}

function savedFoldPicture(editor: Locator): Promise<SavedFoldPicture> {
  return editor.evaluate((root) => {
    const label = (element: Element) =>
      (element.matches("li")
        ? element.querySelector(":scope > p")
        : element
      )?.textContent?.trim() ?? "";
    const blocks = new Set<Element>();
    for (const hidden of root.querySelectorAll('[hidden="until-found"]')) {
      if (hidden.matches("p, h1, h2, h3, h4, h5, h6")) blocks.add(hidden);
      for (const block of hidden.querySelectorAll("p, h1, h2, h3, h4, h5, h6")) blocks.add(block);
    }
    return {
      folded: [...root.querySelectorAll("[data-outline-folded]")].map(label),
      hidden: [...root.querySelectorAll("p, h1, h2, h3, h4, h5, h6")]
        .filter((block) => blocks.has(block))
        .map((block) => block.textContent?.trim() ?? ""),
    };
  });
}

async function steadySavedFoldPicture(editor: Locator): Promise<SavedFoldPicture> {
  let previous = "";
  let steady = 0;
  await expect
    .poll(
      async () => {
        const now = JSON.stringify(await savedFoldPicture(editor));
        steady = now === previous ? steady + 1 : 0;
        previous = now;
        return steady;
      },
      { intervals: [150], message: "the folded rows did not settle" }
    )
    .toBeGreaterThanOrEqual(4);
  return JSON.parse(previous) as SavedFoldPicture;
}

async function markdownOf(issue: { primary_artifact_id: string }) {
  return (await getArtifactText(issue.primary_artifact_id)).markdown;
}

async function openSavedFolds(
  page: Page,
  editor: Locator,
  issue: { key: string },
  wait: string,
  step: string
): Promise<SavedFoldPicture> {
  await openSpec(page, issue.key, wait);
  const saved = await steadySavedFoldPicture(editor);
  await test.info().attach(`saved folds after ${step}`, {
    body: JSON.stringify(saved),
    contentType: "application/json",
  });
  return saved;
}

async function reopenSavedFolds(
  page: Page,
  editor: Locator,
  issue: { key: string },
  wait: string,
  step: string
): Promise<SavedFoldPicture> {
  const live = await steadySavedFoldPicture(editor);
  await test.info().attach(`live folds before ${step}`, {
    body: JSON.stringify(live),
    contentType: "application/json",
  });
  return openSavedFolds(page, editor, issue, wait, step);
}

async function splitAsPeer(
  browser: Parameters<typeof asUser>[0],
  issue: { key: string; primary_artifact_id: string },
  edge: "before" | "after",
  quote: string,
  words: string
) {
  const original = await markdownOf(issue);
  const context = await asUser(browser, "bob");
  try {
    const peer = await context.newPage();
    await openSpec(peer, issue.key, "Tail note");
    const row = savedFoldItem(documentEditor(peer), words).locator(":scope > p");
    await placeCaret(peer, edge, quote, row);
    await peer.keyboard.press("Enter");
    await expect.poll(() => markdownOf(issue)).not.toBe(original);
  } finally {
    await context.close();
  }
}

const savedFoldList = "- Parent words\n  - Child words\n- Sibling\n\nTail note\n";

// SLOW(>=2s): Folds an item, splits it at its start, nests it under the new item and reloads.
test("outline rows keep a saved fold on its row after the reader splits it at the start and nests it @phone", async ({
  page,
}) => {
  const { editor, issue } = await openOutliner(page, savedFoldList, "Tail note");
  const parent = savedFoldItem(editor, "Parent words");
  await pressOutlineChevron(page, parent);
  await expect(parent).toHaveAttribute("data-outline-folded", "");
  await placeCaret(page, "before", "Parent words", parent.locator(":scope > p"));
  await page.keyboard.press("Enter");
  await savedFoldItem(editor, "").first().locator(":scope > p").click();
  await page.keyboard.type("New");
  await placeCaret(page, "before", "Parent words", parent.locator(":scope > p"));
  await page.keyboard.press("Tab");
  await expect.poll(() => markdownOf(issue)).toMatch(/^[-*] New\n\s+[-*] Parent words/m);

  const after = await reopenSavedFolds(page, editor, issue, "Tail note", "the reload");
  expect(after.folded, "the reader never folded New").not.toContain("New");
  expect(after, "Enter at a folded row's start leaves that row folded").toEqual({
    folded: ["Parent words"],
    hidden: ["Child words"],
  });
});

// SLOW(>=2s): A second reader splits the folded item while its reader is away; the reader nests and reloads.
test("outline rows keep a saved fold on its row after a peer splits it while the reader is away @phone", async ({
  browser,
  page,
}) => {
  const { editor, issue } = await openOutliner(page, savedFoldList, "Tail note");
  const parent = savedFoldItem(editor, "Parent words");
  await pressOutlineChevron(page, parent);
  await expect(parent).toHaveAttribute("data-outline-folded", "");
  await page.goto("about:blank");
  await splitAsPeer(browser, issue, "before", "Parent words", "Parent words");

  const reopened = await openSavedFolds(page, editor, issue, "Tail note", "the reopen");
  expect(reopened, "the peer's split leaves the fold on the row the reader folded").toEqual({
    folded: ["Parent words"],
    hidden: ["Child words"],
  });
  await savedFoldItem(editor, "").first().locator(":scope > p").click();
  await page.keyboard.type("New");
  await placeCaret(page, "before", "Parent words", parent.locator(":scope > p"));
  await page.keyboard.press("Tab");
  await expect.poll(() => markdownOf(issue)).toMatch(/^[-*] New\n\s+[-*] Parent words/m);

  const after = await reopenSavedFolds(page, editor, issue, "Tail note", "the reload");
  expect(after.folded, "the reader never folded New").not.toContain("New");
  expect(after).toEqual({ folded: ["Parent words"], hidden: ["Child words"] });
});

// SLOW(>=2s): An agent deletes a paragraph inside a folded section below an opening paragraph; the reader reloads.
test("outline rows keep a saved heading fold when a peer deletes a paragraph in its section @phone", async ({
  page,
}) => {
  const { editor, issue } = await openOutliner(
    page,
    "Intro\n\n# Orchard\n\nBark\n\nShade\n\n# Shore\n\nTail note\n",
    "Tail note"
  );
  const orchard = editor.getByRole("heading", { name: "Orchard", exact: true });
  const bark = await editor.getByText("Bark", { exact: true }).getAttribute("data-block-id");
  expect(bark).toBeTruthy();
  await pressOutlineChevron(page, orchard);
  await expect(orchard).toHaveAttribute("data-outline-folded", "");
  await editArtifact(
    issue.primary_artifact_id,
    { ops: [{ block: bark as string, op: "delete" }] },
    { as: "agent" }
  );
  await expect(editor.getByText("Bark", { exact: true })).toHaveCount(0);

  const after = await reopenSavedFolds(page, editor, issue, "Tail note", "the reload");
  expect(after, "a peer's edit in the section keeps the saved fold").toEqual({
    folded: ["Orchard"],
    hidden: ["Shade"],
  });
});

// SLOW(>=2s): Splits a folded heading in the middle, types under its first half and reloads.
test("outline rows keep a saved heading fold when Enter splits the folded heading in the middle @phone", async ({
  page,
}) => {
  const { editor, issue } = await openOutliner(
    page,
    "# Orchard\n\nShade\n\n# Shore\n\nTail note\n",
    "Tail note"
  );
  const orchard = editor.getByRole("heading", { name: "Orchard", exact: true });
  await pressOutlineChevron(page, orchard);
  await expect(orchard).toHaveAttribute("data-outline-folded", "");
  await placeCaret(page, "after", "Orc", orchard);
  await page.keyboard.press("Enter");
  const first = editor.getByRole("heading", { name: "Orc", exact: true });
  await expect(first).toHaveCount(1);
  await placeCaret(page, "after", "Orc", first);
  await page.keyboard.press("Enter");
  await page.keyboard.type("Typed later");
  await expect.poll(() => markdownOf(issue)).toContain("Typed later");

  const after = await reopenSavedFolds(page, editor, issue, "Tail note", "the reload");
  expect(after.folded, "only the reader's own toggle changes a saved fold").toEqual(["Orc"]);
  expect(after.hidden, "the first half keeps the whole section").toEqual(["Typed later", "Shade"]);
  await expect(editor.getByRole("heading", { name: "hard", exact: true })).toBeVisible();
});

// SLOW(>=2s): A second reader splits the folded item in the middle while its reader is away; the reader nests and reloads.
test("outline rows keep a saved fold when a peer splits the item in the middle while the reader is away @phone", async ({
  browser,
  page,
}) => {
  const { editor, issue } = await openOutliner(
    page,
    "- Applepie\n  - Child words\n- Sibling\n\nTail note\n",
    "Tail note"
  );
  const apple = savedFoldItem(editor, "Applepie");
  await pressOutlineChevron(page, apple);
  await expect(apple).toHaveAttribute("data-outline-folded", "");
  await page.goto("about:blank");
  await splitAsPeer(browser, issue, "after", "Apple", "Applepie");
  await expect.poll(() => markdownOf(issue)).toMatch(/^[-*] Apple$/m);

  const reopened = await openSavedFolds(page, editor, issue, "Tail note", "the reopen");
  expect(reopened, "the first half keeps the row's children and its fold").toEqual({
    folded: ["Apple"],
    hidden: ["Child words"],
  });
  await placeCaret(page, "before", "pie", savedFoldItem(editor, "pie").locator(":scope > p"));
  await page.keyboard.press("Tab");
  await expect.poll(() => markdownOf(issue)).toMatch(/^\s+[-*] pie$/m);

  const after = await reopenSavedFolds(page, editor, issue, "Tail note", "the reload");
  expect(after.folded).toEqual(["Apple"]);
  expect(after.hidden).toContain("Child words");
});
