/** @stack real the live document room relays two readers' moves, peer edits and Undo/Redo, and
 * stores the document whose token the rows read back */
import { createIssue, createProject, getArtifactText, listComments, patchIssue } from "./api";
import {
  barAction,
  documentEditor,
  documentTexts,
  marginCard,
  openSpec,
  openSpecAndAwaitHeadingIds,
  paste,
  placeCaret,
  selectEditorQuote,
  selectEditorText,
} from "./editor";
import { blankPlaces, withFontlessPage } from "./fontless";
import { type Item, listItems } from "./list-items";
import { settledValue } from "./settled";
import { devices, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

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
  const handle = await blockControl(page, source);
  await expect(handle).toHaveCount(1);
  const start = await settledValue("source handle geometry", () => handle.boundingBox());
  const end = await settledValue("destination block geometry", () => target.boundingBox());
  if (!start || !end) throw new Error("Missing visible drag endpoints");
  const coarse = await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches);
  expect(start.x).toBeGreaterThanOrEqual(0);
  expect(start.width).toBe(24);
  expect(start.height).toBe(coarse ? 44 : 24);
  const destination = await settledValue("destination line geometry", () =>
    target.evaluate((element) => {
      const rect = (element.closest("li") ?? element).getBoundingClientRect();
      return { top: rect.top, bottom: rect.bottom };
    })
  );
  const text = await settledValue("source text geometry", () => source.boundingBox());
  if (!text) throw new Error("Missing source text");
  expect(start.x + start.width).toBeLessThanOrEqual(text.x);
  await page.mouse.move(start.x + start.width / 2, start.y + start.height / 2);
  await page.mouse.down();
  await page.mouse.move(start.x + start.width / 2 + 10, start.y + start.height / 2, { steps: 3 });
  await page.mouse.move(
    end.x + end.width / 2,
    edge === "before" ? end.y + 2 : end.y + end.height - 2,
    { steps: 12 }
  );
  const line = page.locator(".proof-outline-drop-line");
  await expect(line).toBeVisible();
  const indicator = await settledValue("drop indicator geometry", () => line.boundingBox());
  if (!indicator) throw new Error("Missing drop indicator");
  expect(
    Math.abs(indicator.y - (edge === "before" ? destination.top : destination.bottom))
  ).toBeLessThan(3);
  await page.mouse.up();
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
test("a held Enter, a held Space and a click each fold or unfold a closed issue's heading once", async ({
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
  await editor.getByText("Heading", { exact: true }).hover();
  const handle = page.locator(".proof-outline-controls:visible").getByRole("button");
  await expect(handle).toHaveAccessibleName("Fold block");
  await handle.evaluate((button) => {
    const folds: string[] = [];
    new MutationObserver(() => {
      folds.push(button.getAttribute("aria-expanded") ?? "none");
      button.setAttribute("data-folds", folds.join(" "));
    }).observe(button, { attributeFilter: ["aria-expanded"] });
  });
  await handle.focus();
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
test("a coarse pointer keeps one 24 by 44 control on the caret block's first line", async ({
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
      `# ${headingText}\n\n${paragraphText}\n\nEnd\n`,
      "End"
    );
    expect(await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches)).toBe(true);
    const heading = editor.locator("h1", { hasText: headingText });
    const paragraph = editor.locator(":scope > p", { hasText: paragraphText });
    const controls = page.locator(".proof-outline-controls:visible");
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
          return {
            x: block.x,
            width: block.width,
            height: block.height,
            firstTop: first.top,
            firstBottom: first.bottom,
          };
        })
      );
      if (!target || !surface || !column) throw new Error("Missing phone control or page column");
      expect(target.width).toBe(24);
      expect(target.height).toBe(44);
      expect(surface).toEqual(target);
      expect(target.x).toBeGreaterThanOrEqual(column.x);
      expect(target.x + target.width).toBeLessThanOrEqual(text.x);
      expect(text.x).toBe(24);
      expect(text.width).toBe(342);
      expect(text.height).toBeGreaterThan(text.firstBottom - text.firstTop + 1);
      expect(
        Math.abs(target.y + target.height / 2 - (text.firstTop + text.firstBottom) / 2)
      ).toBeLessThan(1);
      if (name === "Fold block") {
        await paragraph.hover();
        await expect(
          controls.getByRole("button", { name: "Move block", exact: true })
        ).toBeVisible();
        await heading.tap();
        await expect(control).toBeVisible();
        await control.click();
        await expect(paragraph).toHaveAttribute("hidden", "until-found");
        const unfold = controls.getByRole("button", { name: "Unfold block", exact: true });
        await expect(unfold).toHaveAttribute("draggable", "true");
        await unfold.click();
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

// SLOW(>=2s): It opens a spec and reads the outline handle beside a paragraph and a heading, open and folded.
test("the outline handle draws a grip beside a block, a down chevron beside an open heading and a right chevron beside a folded one", async ({
  page,
}) => {
  const { editor } = await openOutliner(page, "# Section\n\nBody text\n", "Body text");
  const sign = (handle: Locator) =>
    handle.evaluate((element) =>
      [
        getComputedStyle(element, "::before").content,
        element.textContent,
        ...[...element.querySelectorAll("svg")]
          .filter((shape) => getComputedStyle(shape).display !== "none")
          .map((shape) => shape.getAttribute("data-icon")),
      ].join(" ")
    );
  const moveHandle = await blockControl(page, editor.getByText("Body text", { exact: true }));
  await expect.poll(() => sign(moveHandle)).toBe("none  grip");
  const fold = await blockControl(
    page,
    editor.getByRole("heading", { name: "Section" }),
    "Fold block"
  );
  await expect.poll(() => sign(fold)).toBe("none  chevron-down");
  await fold.click();
  const unfold = page
    .locator(".proof-outline-controls:visible")
    .getByRole("button", { name: "Unfold block", exact: true });
  await expect.poll(() => sign(unfold)).toBe("none  chevron-right");
});

// SLOW(>=2s): It opens a spec in a second Chromium launched with no font, where text has no size, so the caret picks each block, and reads the handle in each of its three signs.
test("the outline handle draws its grip and chevrons in a browser that has no font installed", async ({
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
    const controls = page.locator(".proof-outline-controls:not([hidden])");
    const caretIn = async (block: Locator) => {
      const id = await block.evaluate((element) => {
        element.ownerDocument.getSelection()?.collapse(element.firstChild ?? element, 0);
        return (element.closest("li") ?? element).getAttribute("data-block-id");
      });
      await expect(controls).toHaveAttribute("data-outline-block-id", id ?? "no block ID");
    };
    await editor.focus();
    await caretIn(editor.getByText("Body text", { exact: true }));
    const grip = await blankPlaces([
      ["the grip beside a block", controls.locator('button[draggable="true"]')],
    ]);
    await caretIn(editor.getByRole("heading", { name: "Section" }));
    const fold = controls.getByRole("button", { exact: true, name: "Fold block" });
    const open = await blankPlaces([["the down chevron beside an open heading", fold]]);
    await fold.dispatchEvent("click");
    const folded = await blankPlaces([
      [
        "the right chevron beside a folded heading",
        controls.getByRole("button", { exact: true, name: "Unfold block" }),
      ],
    ]);
    expect(
      [...grip, ...open, ...folded],
      "the handles whose sign draws nothing without a system font"
    ).toEqual([]);
  });
});
