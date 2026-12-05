import { createIssue, createProject, getArtifactText, patchIssue } from "./api";
import {
  documentEditor,
  documentTexts,
  openSpec,
  openSpecAndAwaitHeadingIds,
  paste,
  placeCaret,
  selectEditorQuote,
} from "./editor";
import { expect, type Locator, type Page, test } from "./test";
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

function listItems(editor: Locator): Promise<[string, string | null][]> {
  return editor.locator("li").evaluateAll((items) =>
    items.map((item) => {
      const text = (element: Element) => element.querySelector(":scope > p")?.textContent ?? "";
      const parent = item.parentElement?.closest("li");
      return [text(item), parent ? text(parent) : null];
    })
  );
}

async function dragBlock(page: Page, source: Locator, target: Locator, edge: "before" | "after") {
  const handle = source.getByRole("button", { name: "Move block", exact: true });
  await expect(handle).toHaveCount(1);
  const start = await handle.boundingBox();
  const end = await target.boundingBox();
  if (!start || !end) throw new Error("Missing visible drag endpoints");
  const destination = await target.evaluate((element) => {
    const rect = (element.closest("li") ?? element).getBoundingClientRect();
    return { top: rect.top, bottom: rect.bottom };
  });
  // The handle is entirely to the left of its text, not an overlay on the words.
  const text = await source.boundingBox();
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
  const indicator = await line.boundingBox();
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
    "First\n\n## Heading\n\nThird\n\nPeer text\n",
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
  const flat: [string, string | null][] = [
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

// SLOW(>=2s): Two real readers exchange a root-block drag and its undo.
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
    for (const edge of ["before", "after"] as const) {
      await dragBlock(
        page,
        editor.locator(":scope > p", { hasText: "Omega" }),
        editor.locator(":scope > p", { hasText: "Alpha" }),
        edge
      );
      const moved =
        edge === "before" ? ["Omega", "Alpha", "Heading"] : ["Alpha", "Omega", "Heading"];
      await expect.poll(() => documentTexts(rows)).toEqual(moved);
      await expect.poll(() => documentTexts(peerRows)).toEqual(moved);
      await page.keyboard.press(`${(await keys(page)).mod}+z`);
      await expect.poll(() => documentTexts(rows)).toEqual(["Alpha", "Heading", "Omega"]);
      await expect.poll(() => documentTexts(peerRows)).toEqual(["Alpha", "Heading", "Omega"]);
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
    await editor
      .locator("h1", { hasText: "Section" })
      .getByRole("button", { name: "Fold block", exact: true })
      .click();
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
    await editor
      .locator("li > p", { hasText: "Parent" })
      .getByRole("button", { name: "Unfold block", exact: true })
      .click();
    await expect(nested).not.toHaveAttribute("hidden");
    await expect(editor.locator("li > p", { hasText: "Hidden needle" })).toBeVisible();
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
  await expect(editor.getByRole("button", { name: "Move block", exact: true })).toHaveCount(0);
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
  await editor.locator("h1").getByRole("button", { name: "Fold block", exact: true }).click();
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
