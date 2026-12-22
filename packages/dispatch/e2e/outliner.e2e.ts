/** These scenarios need the live document server: two readers exchange structural moves,
 * peer edits and Undo/Redo, and assertions compare the persisted document with both editors.
 * Local folds must leave the server's document token unchanged, including on closed issues.
 * @stack real the live document room relays two readers' moves, peer edits and Undo/Redo, and
 * stores the document whose token the rows read back */
import type { Issue } from "@legion/contracts";
import { createIssue, createProject, getArtifactText, listComments, patchIssue } from "./api";
import {
  barAction,
  documentEditor,
  documentTexts,
  marginCard,
  markSpan,
  openSpec,
  openSpecAndAwaitHeadingIds,
  paste,
  placeCaret,
  selectEditorQuote,
  selectEditorText,
} from "./editor";
import { type Item, listItems } from "./list-items";
import { settledValue } from "./settled";
import { devices, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

async function keys(page: Page) {
  // The context's user agent is fixed at creation; document loading cannot change this platform.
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
  // Clicking supplies the caret block on touch; hovering supplies the pointed-at block on desktop,
  // where a row may leave the click out and keep the caret where it was.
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
  // This context's pointer capabilities are fixed at creation; document layout cannot change them.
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
  // The handle is entirely to the left of its text, not an overlay on the words.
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
// editor, then a second reader opens the stored document.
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
  // A document change redraws a child list that an unfold left hidden, so the folds start once
  // the server holds the heading ids the editor writes as it opens the document.
  await openSpecAndAwaitHeadingIds(page, issue.key, issue.primary_artifact_id, "Visible tail");
  const editor = documentEditor(page);
  const key = await keys(page);
  const before = await getArtifactText(issue.primary_artifact_id);
  // The reader is alone until every unfold is read: a second reader's caret adds decorations of
  // its own, and a change to them would redraw such a list too.
  for (const [parent, child] of [
    // Beside a sibling item, after a paragraph of its section.
    ["Parent", "Child item"],
    // Alone in its section, straight after the heading.
    ["Only item", "Only child"],
  ] as const) {
    const item = editor.locator("li > p", { hasText: parent });
    const nested = editor.locator("li", { hasText: parent }).locator(":scope > ul");
    const folded = async () => {
      await expect(nested).toHaveAttribute("hidden", "until-found");
      await expect(item).toBeVisible();
    };
    // Read straight after the unfold, with no edit or selection change between them.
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
    // Context capabilities are fixed before the page opens, unlike the layout measured below.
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
        // The form follows the input in use: a mouse on a touch device serves the block under it,
        // and a tap serves the caret's block again.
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
    // A tap is the input in use, so the caret's block, the empty line, decides the control.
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
  // The navigation sidebar ends where the page column starts: no control is drawn over it.
  expect(controls.x).toBeGreaterThanOrEqual(column.x);
  expect(controls.x + controls.width).toBeLessThanOrEqual(text.x);
});

const REVIEW_PROPERTIES = "[data-margin-sidebar] [data-issue-sidebar]";

async function commentOnQuote(
  page: Page,
  issue: Pick<Issue, "key" | "primary_artifact_id">,
  quote: string,
  body: string
) {
  await selectEditorText(page, quote);
  await barAction(page, "Comment");
  const form = page.getByRole("form", { name: "Comment composer" });
  await form.getByLabel("Comment").fill(body);
  await form.getByRole("button", { exact: true, name: "Send" }).click();
  let saved: { id: string; markId: string } | undefined;
  await expect
    .poll(async () => {
      const comment = (await listComments(issue.key, issue.primary_artifact_id)).find(
        (candidate) => candidate.body === body
      );
      const markId = comment?.anchor?.mark_id;
      if (comment !== undefined && markId) saved = { id: comment.id, markId };
      return saved?.markId;
    })
    .toBeTruthy();
  if (saved === undefined) throw new Error("The saved comment has no anchor");
  const mark = markSpan(page, saved.markId);
  const region = page.getByRole("region", { name: "Anchored comments" });
  const card = region.locator(marginCard(page, saved.id));
  await expect(mark).toHaveText(quote);
  await expect(card).toBeVisible();
  return { card, mark, region };
}

const top = async (locator: Locator) =>
  (await settledValue("box", () => locator.boundingBox()))?.y ?? Number.NaN;

// SLOW(>=2s): Writes a comment through the margin, then folds and unfolds the section it is in.
test("a comment on a block a fold hides stands at the fold in the margin, not beside the visible blocks below it", async ({
  page,
}) => {
  // Keep both the long properties sidebar and the lower quote on screen during selection.
  await page.setViewportSize({ width: 1440, height: 1800 });
  const leadIn = Array.from({ length: 24 }, (_, index) => `Intro paragraph ${index + 1}.`);
  const { editor, issue } = await openOutliner(
    page,
    [
      ...leadIn,
      "# Folded",
      "- Item one\n- Item two\n- Item three target words",
      "Hidden para",
      "# Next",
      "Visible one",
      "Visible two",
      "Visible three\n",
    ].join("\n\n"),
    "Visible three"
  );
  await expect(page.locator(REVIEW_PROPERTIES)).toBeVisible();
  const item = editor.locator("li", { hasText: "Item three" });
  await expect(item, "the quote to select is inside the desktop viewport").toBeInViewport({
    ratio: 1,
  });
  const { card, mark, region } = await commentOnQuote(
    page,
    issue,
    "target words",
    "A note on a folded item."
  );
  const folded = editor.locator("h1", { hasText: "Folded" });
  const next = editor.locator("h1", { hasText: "Next" });
  const regionTop = await top(region);
  expect(await top(folded), "the fold starts below the anchored comments region").toBeGreaterThan(
    regionTop
  );
  expect(await top(mark), "the anchor starts below the anchored comments region").toBeGreaterThan(
    regionTop
  );
  const openCard = await top(card);
  expect(Math.abs(openCard - (await top(item)))).toBeLessThan(8);

  await (await blockControl(page, folded, "Fold block")).click();
  await expect(item).not.toBeVisible();
  // The fold closes above the next visible heading; the card stands there, not beside a block
  // the reader sees below it, and its place is read from the fold rather than the hidden text.
  await expect
    .poll(
      async () => {
        const cardTop = await top(card);
        return cardTop > (await top(region)) && cardTop <= (await top(next)) + 1;
      },
      { message: "the folded card is below the region start and no lower than the next heading" }
    )
    .toBe(true);

  await (await blockControl(page, folded, "Unfold block")).click();
  await expect(item).toBeVisible();
  await expect.poll(async () => Math.abs((await top(card)) - openCard) < 4).toBe(true);
});

// SLOW(>=2s): Writes an anchored comment on a short issue spec through the live document and margin.
test("an anchored comment above the Review comment region stays below the tabs and issue properties", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1200 });
  const quote = "Opening target words";
  const { issue } = await openOutliner(page, `${quote}\n`, quote);
  const properties = page.locator(REVIEW_PROPERTIES);
  const tabs = page
    .getByRole("tablist")
    .filter({ has: page.getByRole("tab", { name: "Pinned", exact: true }) });
  await expect(properties).toBeVisible();
  await expect(tabs.getByRole("tab", { name: "Comments", exact: true })).toBeVisible();
  const { card, mark, region } = await commentOnQuote(page, issue, quote, "A note on the opening.");

  const [anchorBox, regionBox, cardBox, tabsBox, propertiesBox] = await settledValue(
    "opening anchor, card and Review bounds",
    () =>
      Promise.all([mark, region, card, tabs, properties].map((locator) => locator.boundingBox()))
  );
  if (!anchorBox || !regionBox || !cardBox || !tabsBox || !propertiesBox) {
    throw new Error("Missing opening anchor, card or Review bounds");
  }
  expect(anchorBox.y, "the anchor starts above the anchored comments region").toBeLessThan(
    regionBox.y
  );
  expect(cardBox.y, "the card starts beneath the Review tabs").toBeGreaterThanOrEqual(
    tabsBox.y + tabsBox.height
  );
  expect(cardBox.y, "the card does not cover the issue properties").toBeGreaterThanOrEqual(
    propertiesBox.y + propertiesBox.height
  );
});
