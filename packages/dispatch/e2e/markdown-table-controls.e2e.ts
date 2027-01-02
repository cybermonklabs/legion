/** @stack real Independently signed-in readers open stored documents and comments. */
import { mkdir } from "node:fs/promises";
import {
  createComment,
  createIssue,
  createProject,
  editArtifact,
  getArtifact,
  getArtifactText,
  getComment,
  getCommentHistory,
  patchIssue,
} from "./api";
import { runDispatch } from "./dispatch-cli";
import { withPeer } from "./document-pages";
import {
  actionBar,
  connectedDot,
  documentEditor,
  editorDocument,
  installEditorHandles,
  openFromSidebar,
  placeCaret,
  placeCaretAtEnd,
  selectTextIn,
} from "./editor";
import { listTrigger, pickFromList } from "./filters";
import {
  COMMENT_MIXED_VALUES,
  COMMENT_TABLE_HEADERS,
  seedWideComment,
  tableMarkdown,
} from "./markdown-table-fixtures";
import { engineTables } from "./read-back";
import { isPhone } from "./reading-pane";
import { conversationTurn, expandedComment, expectIssueReference } from "./reference-surfaces";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { pressFinger } from "./touch";
import { assertPageFits } from "./unclipped";

function cellsOf(markdown: string): string {
  return markdown
    .replace(/<span data-proof="authored"[^>]*>(.*?)<\/span>/g, "$1")
    .replace(/ +\|/g, " |");
}

const source = `| Item | Note |
| --- | ---: |
| 10 | ten |
| item-1075 | late |
| | empty |
| Banana | fruit |
| 9 | nine |
| item-998 | early |
| apple | fruit |
`;

const sourceOrder = ["10", "item-1075", "", "Banana", "9", "item-998", "apple"];

// SLOW(>=2s): opens one stored document in two browser contexts and reads back the saved text.
test("a document table sorts both ways and returns to document order @phone @webkit @firefox", async ({
  browser,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: source, title: "Release checks" });
  const artifactId = issue.primary_artifact_id;
  const before = (await getArtifactText(artifactId)).markdown;
  const versions = (await getArtifact(artifactId)).versions;
  const url = `/issues/${issue.key}/spec`;
  await withPeer(browser, async (peer) => {
    await Promise.all([page.goto(url), peer.goto(url)]);
    const table = documentEditor(page).locator("table");
    const other = documentEditor(peer).locator("table");
    const values = table.locator("tr:visible > td:first-child");
    const otherValues = other.locator("tr:visible > td:first-child");
    await expect(values).toHaveText(sourceOrder);
    await expect(otherValues).toHaveText(sourceOrder);

    const header = table.getByRole("columnheader", { name: /Item/ });
    const sort = header.getByRole("button", { name: /Sort/ });
    const next = [
      {
        direction: "ascending",
        values: ["9", "10", "apple", "Banana", "item-998", "item-1075", ""],
      },
      {
        direction: "descending",
        values: ["item-1075", "item-998", "Banana", "apple", "10", "9", ""],
      },
      { direction: null, values: sourceOrder },
    ];
    for (const order of next) {
      await sort.click();
      await expect(values).toHaveText(order.values);
      await expect(table.locator("tr:visible > td:nth-child(2)").first()).toHaveCSS(
        "text-align",
        "right"
      );
      await expect(otherValues).toHaveText(sourceOrder);
      if (order.direction === null) {
        await expect(header).not.toHaveAttribute("aria-sort");
      } else {
        await expect(header).toHaveAttribute("aria-sort", order.direction);
      }
    }
    await sort.click();
    const note = table.getByRole("columnheader", { name: /Note/ });
    await note.getByRole("button", { name: "Sort by Note" }).click();
    await expect(header).not.toHaveAttribute("aria-sort");
    await expect(note).toHaveAttribute("aria-sort", "ascending");
    await expect(otherValues).toHaveText(sourceOrder);
  });
  expect((await getArtifactText(artifactId)).markdown).toBe(before);
  expect((await getArtifact(artifactId)).versions).toEqual(versions);
});

function filterFixture(references: readonly string[]): string {
  const header = "| At limit | Above limit | Large list | Status | Milestone | Reference |";
  const alignment = "| --- | --- | --- | --- | --- | --- |";
  const rows = Array.from({ length: 30 }, (_, row) => {
    const status = row < 3 ? "Open" : row < 15 ? "Done" : "Waiting";
    const words = row < 3 ? "Traffic review" : "Cache check";
    const ref = references[row % references.length];
    return `| Group ${(row % 20) + 1} | Check ${(row % 21) + 1} | Batch ${(row % 25) + 1} | ${status} | ${words} | dispatch://${ref} |`;
  });
  return [header, alignment, ...rows].join("\n");
}

// SLOW(>=2s): opens a read-only document and drives both shared column filter modes.
test("a read-only document supports search and filter at the 20-value boundary @phone", async ({
  browser,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const first = await createIssue({ project: "CORE", title: "Zulu shipment" });
  const second = await createIssue({ project: "CORE", title: "Middle shipment" });
  const third = await createIssue({ project: "CORE", title: "Alpha shipment" });
  const issue = await createIssue({
    project: "CORE",
    spec: filterFixture([third.key, second.key, first.key]),
    title: "Release stages",
  });
  await patchIssue(issue.key, { status: "done" });
  const url = `/issues/${issue.key}/spec`;
  await withPeer(browser, async (peer) => {
    await Promise.all([page.goto(url), peer.goto(url)]);
    const editor = documentEditor(page);
    const frame = editor.locator("[data-markdown-table-frame]");
    const table = editor.locator("table");
    const rows = table.locator("tr:visible:has(> td)");
    const peerEditor = documentEditor(peer);
    const peerRows = peerEditor.locator("table tr:visible:has(> td)");
    const peerChips = peerEditor.locator('[data-control="chip"]');
    const search = frame.getByRole("searchbox", { name: "Search this table" });
    const columnFilters = table.locator('[data-control="column-filter"]');
    const chips = frame.locator('[data-control="chip"]');
    await expect(editor).toHaveAttribute("contenteditable", "false");
    await expect(rows).toHaveCount(30);
    await expect(search).toHaveCount(0);
    await expect(columnFilters).toHaveCount(0);
    await expect(peerRows).toHaveCount(30);

    await frame.getByRole("button", { exact: true, name: "Search and filter" }).click();
    await expect(frame.locator('[data-control="control-row"]')).toHaveCount(1);
    await expect(search).toHaveAttribute("data-control", "search-box");
    await expect(columnFilters).toHaveCount(6);
    await search.fill("TRAFFIC OPEN");
    await expect(rows).toHaveCount(3);
    await expect(frame.getByText("3 of 30 rows", { exact: true })).toBeVisible();
    await expect(peerRows).toHaveCount(30);
    await table.getByRole("button", { exact: true, name: "Filter Status" }).click();
    await expect(page.getByRole("option", { name: /^Open.*3 rows$/ })).toBeVisible();
    await expect(page.getByRole("option", { name: /^Done.*12 rows$/ })).toBeVisible();
    await expect(page.getByRole("option", { name: /^Waiting.*15 rows$/ })).toBeVisible();
    await page.getByLabel("Search Status", { exact: true }).fill("open");
    await expect(page.getByRole("option")).toHaveCount(1);
    await page.getByRole("option", { name: /^Open.*3 rows$/ }).click();
    await page.keyboard.press("Escape");
    await expect(chips).toHaveCount(1);
    await expect(peerChips).toHaveCount(0);
    await chips.getByText(/Open/).click();
    await expect(chips).toHaveCount(0);

    await table.getByRole("button", { exact: true, name: "Filter At limit" }).click();
    await page.getByLabel("Search At limit", { exact: true }).fill("Group 2");
    await page.getByRole("option", { name: /^Group 2.*2 rows$/ }).click();
    await page.keyboard.press("Escape");
    await expect(rows).toHaveCount(1);
    await expect(rows).toContainText("Check 2");
    await table.getByRole("button", { name: "Filter Above limit", exact: true }).click();
    await page.getByRole("textbox", { name: "Filter Above limit" }).fill("CHECK 3");
    await expect(rows).toHaveCount(0);
    await page.keyboard.press("Escape");
    const clear = frame.getByRole("button", { exact: true, name: "Clear" });
    await clear.click();
    await expect(rows).toHaveCount(30);
    await expect(search).toHaveValue("");

    await table.getByRole("button", { exact: true, name: "Filter Large list" }).click();
    await page.getByRole("textbox", { name: "Filter Large list" }).fill("BATCH 25");
    await expect(rows).toHaveCount(1);
    await page.keyboard.press("Escape");
    await clear.click();
    await search.fill(first.key.toLowerCase());
    await expect(rows).toHaveCount(10);
    await table.getByRole("button", { exact: true, name: "Filter Reference" }).click();
    for (const { key } of [first, second, third]) {
      await expect(
        page.getByRole("option", { name: new RegExp(`^${key}.*10 rows$`) })
      ).toBeVisible();
    }
    await page.keyboard.press("Escape");
    await clear.click();
    await table.getByRole("button", { exact: true, name: "Sort by Reference" }).click();
    const links = table.locator(
      "tr:visible td:last-child a:is([data-dispatch-ref], [data-dispatch-href])"
    );
    const order = [first, second, third].flatMap(({ key }) =>
      Array.from({ length: 10 }, () => `dispatch://${key}`)
    );
    const addresses = () =>
      links.evaluateAll((found) =>
        found.map(
          (link) =>
            link.getAttribute("data-dispatch-ref") ?? link.getAttribute("data-dispatch-href")
        )
      );
    await expect.poll(addresses).toEqual(order);
    await expect(links.first()).toHaveAttribute("aria-label", /Zulu shipment/);
    await expect(links.last()).toHaveAttribute("aria-label", /Alpha shipment/);
    await expect.poll(addresses).toEqual(order);
    await expect(peerRows).toHaveCount(30);
    await expect(peerRows.first().locator("a.dispatch-reference")).toHaveAttribute(
      "aria-label",
      /Alpha shipment/
    );
    await expect(peerChips).toHaveCount(0);
    await frame.getByRole("button", { exact: true, name: "Close" }).click();
    await expect(search).toHaveCount(0);
    await expect(columnFilters).toHaveCount(0);
    await expect(rows.first()).toContainText("Check 1");
  });
});

// SLOW(>=2s): the approved observation window is ten seconds and the remote edit uses two live readers.
test("a sorted document takes no edits and shows peer changes", async ({
  browser,
  context,
  page,
}, info) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await installEditorHandles(page);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `Words before the table.\n\n${source}\nWords after the table.\n`,
    title: "Two readers of release checks",
  });
  const artifactId = issue.primary_artifact_id;
  const url = `/issues/${issue.key}/spec`;
  const cliHome = info.outputPath("cli-home");
  await mkdir(cliHome, { recursive: true });
  const command = ["doc-read", "--issue", issue.key, "--artifact", "spec"];
  await withPeer(browser, async (peer) => {
    await Promise.all([page.goto(url), peer.goto(url)]);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(connectedDot(peer)).toHaveText("connected");
    const editor = documentEditor(page);
    const table = editor.locator("table");
    const frame = editor.locator("[data-markdown-table-frame]");
    const visible = table.locator("tr:visible > td:last-child");
    await expect(visible).toHaveText(["ten", "late", "empty", "fruit", "nine", "early", "fruit"]);
    const original = table.getByText("nine", { exact: true });
    await placeCaret(page, "after", "nine", original);
    await page.keyboard.type(" done");
    await expect
      .poll(async () => (await getArtifactText(artifactId)).markdown)
      .toContain("nine done");
    await expect
      .poll(async () => (await getArtifact(artifactId)).versions?.length)
      .toBeGreaterThan(1);

    const before = (await editorDocument(editor)).markdown;
    const stored = (await getArtifactText(artifactId)).markdown;
    const versions = (await getArtifact(artifactId)).versions;
    const savedBefore = await runDispatch(command, cliHome);
    expect(savedBefore.code, savedBefore.stderr).toBe(0);
    expect(savedBefore.stdout).toContain("nine done");
    await table.getByRole("button", { name: "Sort by Item", exact: true }).click();
    await expect(visible.first()).toHaveText("nine done");
    const clearSort = frame.getByRole("button", { name: /^Sorted by Item, A to Z/ });
    await expect(clearSort).toBeVisible();
    const sourceCell = table
      .locator("[data-markdown-table-content] td")
      .filter({ visible: false })
      .getByText("nine done", { exact: true });
    await expect(sourceCell).toHaveCount(1);
    await page.evaluate(() => navigator.clipboard.writeText("pasted words"));
    for (const key of [
      "x",
      "Backspace",
      "Delete",
      "Enter",
      "ControlOrMeta+Enter",
      "Shift+Enter",
      "ControlOrMeta+z",
      "ControlOrMeta+Shift+z",
      "ControlOrMeta+v",
    ]) {
      await placeCaret(page, "after", "nine done", sourceCell);
      await page.keyboard.press(key);
      expect((await editorDocument(editor)).markdown, key).toBe(before);
      await expect(clearSort).toBeVisible();
    }
    await editor.focus();
    await page.keyboard.press("ControlOrMeta+a");
    expect((await editorDocument(editor)).selection.empty).toBe(false);
    await page.keyboard.press("Delete");
    expect((await editorDocument(editor)).markdown).toBe(before);
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("ControlOrMeta+x");
    expect((await editorDocument(editor)).markdown).toBe(before);
    await visible.first().click();
    await page.keyboard.type("new text");
    expect((await editorDocument(editor)).markdown).toBe(before);
    await frame.getByRole("button", { name: "Search and filter", exact: true }).click();
    const search = frame.getByRole("searchbox", { name: "Search this table" });
    await search.fill("9 done!");
    await search.press("Backspace");
    await expect(visible).toHaveText(["nine done"]);
    await page.waitForTimeout(10_000);
    expect((await getArtifactText(artifactId)).markdown).toBe(stored);
    expect((await getArtifact(artifactId)).versions).toEqual(versions);
    const savedAfter = await runDispatch(command, cliHome);
    expect(savedAfter.code, savedAfter.stderr).toBe(0);
    expect(savedAfter.stdout).toBe(savedBefore.stdout);

    const theirCell = documentEditor(peer).getByText("nine done", { exact: true });
    await placeCaret(peer, "after", "nine done", theirCell);
    await peer.keyboard.type(" together");
    await expect(visible).toHaveText(["nine done together"], { timeout: 5_000 });
    await frame.getByRole("button", { name: "Clear", exact: true }).click();
    await expect(visible).toHaveText([
      "ten",
      "late",
      "empty",
      "fruit",
      /^nine done together(?:\u2060bob\u2060)?$/,
      "early",
      "fruit",
    ]);
    await placeCaret(page, "after", "nine done together", visible.nth(4));
    await page.keyboard.type(" today");
    await expect
      .poll(async () => (await getArtifactText(artifactId)).markdown)
      .toContain("nine done together today");
  });
});

// SLOW(>=2s): sorts and filters a stored document, copies through Chromium's clipboard and saves the paste.
test("copy from a sorted and filtered document preserves only its seven visible rows", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await createProject({ key: "CORE", name: "Core" });
  const reference = await createIssue({ project: "CORE", title: "Shipment witness" });
  const body = Array.from({ length: 30 }, (_, row) => {
    const item = row + 1;
    return `| ${item} | ${item % 4 === 0 ? "**Shipment**" : "Hold"} | [Witness](dispatch://${reference.key}) |`;
  });
  const issue = await createIssue({
    project: "CORE",
    spec: ["| Item | Stage | Note |", "| --- | --- | ---: |", ...body].join("\n"),
    title: "Shipment checks",
  });
  const receiver = await createIssue({
    project: "CORE",
    spec: "Pasted release checks follow.\n",
    title: "A copy of the shipment checks",
  });
  await page.goto(`/issues/${issue.key}/spec`);
  const editor = documentEditor(page);
  const table = editor.locator("table");
  const frame = editor.locator("[data-markdown-table-frame]");
  const values = table.locator("tr:visible > td:first-child");
  await expect(values).toHaveCount(30);
  const sort = table.getByRole("button", { exact: true, name: "Sort by Item" });
  await sort.click();
  await expect(values.first()).toHaveText("1");
  await sort.click();
  await expect(values.first()).toHaveText("30");
  await frame.getByRole("button", { exact: true, name: "Search and filter" }).click();
  await frame.getByRole("searchbox", { name: "Search this table" }).fill("Shipment");
  const order = ["28", "24", "20", "16", "12", "8", "4"];
  await expect(values).toHaveText(order);
  await editor.focus();
  await table.evaluate((element) => {
    const selection = element.ownerDocument.getSelection();
    if (!selection) throw new Error("The document has no selection");
    selection.selectAllChildren(element);
  });
  await page.keyboard.press("ControlOrMeta+c");
  const clipboard = await page.evaluate(async () => {
    const [item] = await navigator.clipboard.read();
    if (!item) throw new Error("The clipboard has no item");
    return {
      html: await (await item.getType("text/html")).text(),
      text: await (await item.getType("text/plain")).text(),
    };
  });
  const plainTables = engineTables(clipboard.text);
  expect(plainTables).toHaveLength(1);
  expect(plainTables[0]?.map((row) => row[0])).toEqual(["Item", ...order]);
  expect(clipboard.text).toContain(`dispatch://${reference.key}`);
  expect(clipboard.text).toContain("**Shipment**");
  expect(clipboard.text).not.toMatch(/Search and filter|of 30 rows|Sorted by/);
  expect(clipboard.html).toContain("<table");
  expect(clipboard.html).not.toContain("<button");

  await page.goto(`/issues/${receiver.key}/spec`);
  await expect(connectedDot(page)).toHaveText("connected");
  await placeCaretAtEnd(editor);
  await page.keyboard.press("Enter");
  await page.keyboard.press("ControlOrMeta+v");
  await expect
    .poll(async () => {
      const saved = (await getArtifactText(receiver.primary_artifact_id)).markdown;
      return engineTables(saved)[0]?.map((row) => row[0]);
    })
    .toEqual(["Item", ...order]);
});

const milestoneSizes = [55, 78, 54, 144];

function milestoneTables(): string {
  return milestoneSizes
    .map((size, table) => {
      const rows = Array.from({ length: size }, (_, index) => {
        const checkpoint = size - index;
        const status = checkpoint % 3 === 0 ? "Pending" : "Complete";
        const day = String((checkpoint % 28) + 1).padStart(2, "0");
        return `| Project ${table + 1} | 2030-01-${day} | Checkpoint ${checkpoint} | ${status} | Reader ${index % 4} |`;
      });
      return [
        `## Release group ${table + 1}`,
        "",
        "| Project | Due | Milestone | Status | Agent |",
        "| --- | --- | --- | --- | --- |",
        ...rows,
      ].join("\n");
    })
    .join("\n\n");
}

// SLOW(>=2s): two separate readers open four synthetic milestone tables totaling 331 rows.
test("a reader can sort, search and filter four milestone tables in both document views @phone", async ({
  browser,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: milestoneTables(),
    title: "Scheduled release checkpoints",
  });
  const artifactId = issue.primary_artifact_id;
  await editArtifact(artifactId, {
    ops: [{ after: "end", markdown: "These checkpoints are ready for review.", op: "insert" }],
  });
  const saved = (await getArtifactText(artifactId)).markdown;
  const url = `/issues/${issue.key}/spec`;
  await withPeer(browser, async (peer) => {
    await peer.goto(url);
    const peerTables = documentEditor(peer).locator("table");
    await expect(peerTables).toHaveCount(4);
    const views = [
      [url, "true"],
      [`/issues/${issue.key}/artifacts/spec?v=1`, "false"],
    ] as const;
    for (const [path, editable] of views) {
      await page.goto(path);
      const editor = documentEditor(page);
      await expect(editor).toHaveAttribute("contenteditable", editable);
      const frames = editor.locator("[data-markdown-table-frame]");
      await expect(frames).toHaveCount(4);
      for (const [index, size] of milestoneSizes.entries()) {
        await expect(frames.nth(index).locator("tr:visible:has(> td)")).toHaveCount(
          Math.min(size, 50)
        );
        await expect(peerTables.nth(index).locator("tr:visible:has(> td)")).toHaveCount(
          Math.min(size, 50)
        );
      }
      const selected = frames.nth(3);
      await selected.getByRole("button", { exact: true, name: "Sort by Milestone" }).click();
      const cells = selected.locator("tr:visible > td:nth-child(3)");
      await expect(cells.first()).toHaveText("Checkpoint 1");
      await selected.getByRole("button", { exact: true, name: "Search and filter" }).click();
      await selected.getByRole("searchbox", { name: "Search this table" }).fill("PENDING");
      await expect(cells).toHaveCount(48);
      await expect(cells.first()).toHaveText("Checkpoint 3");
      await selected.getByRole("button", { exact: true, name: "Filter Agent" }).click();
      await page.getByRole("option", { name: /^Reader 0.*36 rows$/ }).click();
      await expect(cells).toHaveCount(12);
      await expect(cells.first()).toHaveText("Checkpoint 12");
      await expect(cells.last()).toHaveText("Checkpoint 144");
      await expect(frames.nth(0).locator("tr:visible > td:nth-child(3)").first()).toHaveText(
        "Checkpoint 55"
      );
      await expect(peerTables.nth(3).locator("tr:visible > td:nth-child(3)").first()).toHaveText(
        "Checkpoint 144"
      );
      const viewport = await page.evaluate(() => ({
        displayed: window.innerWidth,
        scroll: document.documentElement.scrollWidth,
      }));
      expect(viewport.scroll).toBeLessThanOrEqual(viewport.displayed);
    }
    expect((await getArtifactText(artifactId)).markdown).toBe(saved);
  });
});

// SLOW(>=2s): sorts, filters, pages through and copies a stored document with 144 rows.
test("a long Markdown table sorts and filters all rows before paging", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await createProject({ key: "CORE", name: "Core" });
  const checkpoints = Array.from({ length: 144 }, (_, index) => 144 - index);
  const due = (checkpoint: number) => {
    const day = String(Math.floor((checkpoint - 1) / 24) + 1).padStart(2, "0");
    const hour = String((checkpoint - 1) % 24).padStart(2, "0");
    return `2030-01-${day} ${hour}:00 Pacific`;
  };
  const markdown = [
    "| Checkpoint | Priority | Due |",
    "| --- | --- | --- |",
    ...checkpoints.map(
      (number) => `| Checkpoint ${number} | ${number % 2 === 0 ? "P0" : "P1"} | ${due(number)} |`
    ),
  ].join("\n");
  const issue = await createIssue({
    project: "CORE",
    spec: markdown,
    title: "Checkpoint review queue",
  });
  const artifactId = issue.primary_artifact_id;
  const saved = (await getArtifactText(artifactId)).markdown;
  expect(engineTables(saved)[0]?.length).toBe(145);
  await patchIssue(issue.key, { status: "done" });
  await page.goto(`/issues/${issue.key}/spec`);
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "false");
  const table = editor.locator("table");
  const checkpointCells = table.locator("tr:visible > td:first-child");
  const frame = editor.locator("[data-markdown-table-frame]");
  const pager = frame.locator('[data-control="pager"]');
  await expect(checkpointCells.first()).toHaveText("Checkpoint 144");
  await expect(checkpointCells).toHaveCount(50);
  await expect(pager).toBeVisible();
  const pageSize = 50;
  const expectPages = async (numbers: readonly number[]) => {
    const pages = Math.ceil(numbers.length / pageSize);
    for (let index = 0; index < pages; index += 1) {
      await expect(pager.getByText(`Page ${index + 1} of ${pages}`, { exact: true })).toBeVisible();
      const shown = numbers.slice(index * pageSize, (index + 1) * pageSize);
      await expect(checkpointCells).toHaveText(shown.map((number) => `Checkpoint ${number}`));
      if (index + 1 < pages) await pager.getByRole("button", { name: /Next/ }).click();
    }
  };
  const p0 = checkpoints.filter((number) => number % 2 === 0);
  const p1 = checkpoints.filter((number) => number % 2 !== 0);
  const search = frame.getByRole("searchbox", { name: "Search this table" });
  const clear = frame.getByRole("button", { name: "Clear", exact: true });
  await test.step("search finds a row from the last source page while on the first", async () => {
    await frame.getByRole("button", { name: "Search and filter", exact: true }).click();
    await search.fill("CHECKPOINT 2030-01-01 00:00");
    await expect(checkpointCells).toHaveText(["Checkpoint 1"]);
    await clear.click();
    await expect(checkpointCells).toHaveCount(pageSize);
  });
  await test.step("priority order holds across all pages", async () => {
    await table.getByRole("button", { name: "Sort by Priority", exact: true }).click();
    await expectPages([...p0, ...p1]);
    await pager.getByRole("button", { name: /Previous/ }).click();
    await expect(checkpointCells.first()).toHaveText(`Checkpoint ${p0[50]}`);
  });
  await test.step("due order and the filter hold across all pages", async () => {
    await table.getByRole("button", { name: "Sort by Due", exact: true }).click();
    await search.fill("CHECKPOINT PACIFIC");
    await table.getByRole("button", { name: "Filter Priority", exact: true }).click();
    await page.getByRole("option", { name: /^P0.*72 rows$/ }).click();
    await page.keyboard.press("Escape");
    await expectPages(p0.toReversed());
    await expect(table.locator("tr:visible > td:last-child").last()).toHaveText(due(144));
  });
  await test.step("a whole-table copy retains all filtered rows from every page", async () => {
    await table.evaluate((element) => {
      const selection = element.ownerDocument.getSelection();
      if (!selection) throw new Error("The document has no selection");
      selection.selectAllChildren(element);
    });
    await page.keyboard.press("ControlOrMeta+c");
    const copied = await page.evaluate(() => navigator.clipboard.readText());
    expect(engineTables(copied)[0]?.map((row) => row[0])).toEqual([
      "Checkpoint",
      ...p0.toReversed().map((number) => `Checkpoint ${number}`),
    ]);
  });
  await clear.click();
  await expect(pager.getByText("Page 1 of 3", { exact: true })).toBeVisible();
  await expect(checkpointCells).toHaveText(
    checkpoints.slice(0, pageSize).map((number) => `Checkpoint ${number}`)
  );
  expect((await getArtifactText(artifactId)).markdown).toBe(saved);
  await test.step("paging a writable table protects the original Markdown", async () => {
    const editable = await createIssue({
      project: "CORE",
      spec: `${markdown}\n\nThe queue ends here.\n`,
      title: "Edit the checkpoints",
    });
    const before = (await getArtifactText(editable.primary_artifact_id)).markdown;
    await installEditorHandles(page);
    await page.goto(`/issues/${editable.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(editor).toHaveAttribute("contenteditable", "true");
    await expect(checkpointCells).toHaveCount(50);
    await expect(pager.getByText("Page 1 of 3", { exact: true })).toBeVisible();
    await placeCaret(page, "after", "Checkpoint 144", checkpointCells.first());
    await pager.getByRole("button", { name: /Next/ }).click();
    await expect(checkpointCells.first()).toHaveText("Checkpoint 94");
    const source = table
      .locator("[data-markdown-table-content] > tr > td:first-child")
      .filter({ visible: false })
      .getByText("Checkpoint 144", { exact: true });
    await expect(source).toHaveCount(1);
    await placeCaret(page, "after", "Checkpoint 144", source);
    const original = (await editorDocument(editor)).markdown;
    await page.keyboard.press("Backspace");
    expect((await editorDocument(editor)).markdown).toBe(original);
    expect((await getArtifactText(editable.primary_artifact_id)).markdown).toBe(before);
    await frame.getByRole("button", { name: "Edit table cells", exact: true }).click();
    await expect(checkpointCells).toHaveCount(144);
    await placeCaret(
      page,
      "after",
      "Checkpoint 100",
      checkpointCells.getByText("Checkpoint 100", { exact: true })
    );
    await page.keyboard.type(" edited");
    await expect
      .poll(async () => (await getArtifactText(editable.primary_artifact_id)).markdown)
      .toContain("| Checkpoint 100 edited |");
    await page.reload();
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(checkpointCells).toHaveCount(50);
    await expect(checkpointCells.nth(44)).toHaveText("Checkpoint 100 edited");
    await expect(
      frame.getByRole("button", { name: "Edit table cells", exact: true })
    ).toBeVisible();
  });
  await test.step("a writer's Tab or Shift+ArrowDown into a hidden row shows every row", async () => {
    const rowFifty = table.locator("[data-markdown-table-content] > tr:visible").nth(50);
    const byPage = frame.getByRole("button", { name: "Read by page", exact: true });
    await placeCaret(page, "after", due(95), rowFifty.locator("td").last());
    await page.keyboard.press("Tab");
    await expect(checkpointCells).toHaveCount(144);
    await page.keyboard.type("typed");
    expect(cellsOf((await editorDocument(editor)).markdown)).toContain("| typed |");
    await byPage.click();
    await expect(checkpointCells).toHaveCount(50);
    await placeCaret(page, "after", "Checkpoint 95", rowFifty.locator("td").first());
    await page.keyboard.press("Shift+ArrowDown");
    await expect(checkpointCells).toHaveCount(144);
    await byPage.click();
    await expect(checkpointCells).toHaveCount(50);
  });
  await test.step("a writer's selection from a shown row past the page shows every row before any change", async () => {
    const before = (await editorDocument(editor)).markdown;
    await placeCaret(page, "after", "Checkpoint 135", checkpointCells.nth(9));
    await page.keyboard.press("ControlOrMeta+Shift+End");
    await expect(checkpointCells).toHaveCount(144);
    expect((await editorDocument(editor)).markdown).toBe(before);
    await frame.getByRole("button", { name: "Read by page", exact: true }).click();
    await expect(checkpointCells).toHaveCount(50);
    await editor.focus();
    await page.keyboard.type("Z");
    await expect
      .poll(async () => cellsOf((await editorDocument(editor)).markdown))
      .toContain(`${due(95)}Z |`);
    await expect(checkpointCells).toHaveCount(50);
  });
  await test.step("a writer's select-all and cut on a first page removes every row", async () => {
    await editor.focus();
    await page.keyboard.press("ControlOrMeta+a");
    await expect(checkpointCells).toHaveCount(144);
    await page.keyboard.press("ControlOrMeta+x");
    await expect
      .poll(async () => (await editorDocument(editor)).markdown)
      .not.toContain("Checkpoint");
    const cut = await page.evaluate(() => navigator.clipboard.readText());
    const typedOver = `Checkpoint ${checkpoints[pageSize]}`;
    expect(new Set(cut.match(/Checkpoint \d+/g))).toEqual(
      new Set(
        checkpoints.map((number) => `Checkpoint ${number}`).filter((name) => name !== typedOver)
      )
    );
    expect(cut).toContain("typed");
  });
});

const shortStageTable = `| Stage | Owner |
| --- | --- |
| Prepare the shipment and record the verifier's observations in the release notes | Alice |
| Review the open items and confirm the next delivery date | Bob |
`;

// SLOW(>=2s): resizes by clicks and keys with a second reader and a ten-second save observation.
test("a reader resizes a column from Columns without a drag @phone", async ({ browser, page }) => {
  const viewport = isPhone(page) ? page.viewportSize() : { width: 1652, height: 900 };
  if (viewport === null) throw new Error("The resize row needs a fixed viewport");
  await page.setViewportSize(viewport);
  const { comment, issue } = await seedWideComment({ includeSpec: true });
  const artifactId = issue.primary_artifact_id;
  const before = (await getArtifactText(artifactId)).markdown;
  const versions = (await getArtifact(artifactId)).versions;
  const storedComment = (await getComment(comment.id)).comment.body;
  const history = await getCommentHistory(comment.id);

  await withPeer(browser, async (peer) => {
    await peer.setViewportSize(viewport);
    for (const place of ["document", "comment"] as const) {
      await test.step(place, async () => {
        const currentTable = async (reader: Page) => {
          if (place === "comment") {
            const card = await expandTableComment(reader, comment.id);
            return card.locator(POST_TABLE);
          }
          await expect(connectedDot(reader)).toHaveText("connected");
          return documentEditor(reader).locator("table");
        };
        const tab = place === "document" ? "spec" : "conversation";
        const url = `/issues/${issue.key}/${tab}`;
        await Promise.all([page.goto(url), peer.goto(url)]);
        const [table, other] = await Promise.all([currentTable(page), currentTable(peer)]);
        const startWidths = await resizeFromColumns(page, table, other);

        await page.reload();
        const restored = (await currentTable(page)).getByRole("columnheader");
        await expect(restored).toHaveCount(12);
        await page.evaluate(() => document.fonts.ready.then(() => undefined));
        await expect
          .poll(() => headerWidths(restored), { message: "reload restores all start widths" })
          .toEqual(startWidths);
      });
    }
  });

  expect((await getArtifactText(artifactId)).markdown).toBe(before);
  expect((await getArtifact(artifactId)).versions).toEqual(versions);
  expect((await getComment(comment.id)).comment.body).toBe(storedComment);
  expect(await getCommentHistory(comment.id)).toEqual(history);
});

function headerWidths(headers: Locator): Promise<number[]> {
  return headers.evaluateAll((cells) => cells.map((cell) => cell.getBoundingClientRect().width));
}

function headerContentBox(header: Locator): Promise<{ width: number; em: number }> {
  return header.evaluate((cell) => {
    const { promise, resolve } = Promise.withResolvers<{ width: number; em: number }>();
    const observer = new ResizeObserver(([entry]) => {
      if (entry === undefined) return;
      observer.disconnect();
      resolve({
        width: entry.contentRect.width,
        em: Number.parseFloat(getComputedStyle(cell).fontSize),
      });
    });
    observer.observe(cell);
    return promise;
  });
}

async function resizeFromColumns(page: Page, table: Locator, other: Locator): Promise<number[]> {
  const headers = table.getByRole("columnheader");
  const peerHeaders = other.getByRole("columnheader");
  await expect(headers).toHaveCount(12);
  await expect(peerHeaders).toHaveCount(12);
  await Promise.all(
    [page, other.page()].map((reader) =>
      reader.evaluate(() => document.fonts.ready.then(() => undefined))
    )
  );
  const stage = headers.nth(1);
  await expect(stage).toHaveAccessibleName(/^Stage\b/);
  const startWidths = await settledValue("reader's start widths", () => headerWidths(headers));
  const [, startWidth] = startWidths;
  if (startWidth === undefined) throw new Error("Stage has no measured start width");
  const peerWidths = await settledValue("second reader's widths", () => headerWidths(peerHeaders));
  const startContent = await headerContentBox(stage);
  expect(
    startContent.width - 3 * startContent.em,
    "fixture leaves room for a full Narrower step"
  ).toBeGreaterThan(25);

  const expectStageWidth = async (width: number, action: string) => {
    await expect
      .poll(() => headerWidth(stage).then((actual) => Math.abs(actual - width)), {
        message: `${action} leaves Stage ${width}px wide (within 1px)`,
      })
      .toBeLessThanOrEqual(1);
    expect(await headerWidths(peerHeaders), `second reader after ${action}`).toEqual(peerWidths);
  };
  const frame = tableFrame(table);
  const columns = frame.getByRole("button", { exact: true, name: "Columns" });
  const menu = page.getByRole("dialog", { exact: true, name: "Columns" });
  const narrower = menu.getByRole("button", { exact: true, name: "Make Stage narrower" });
  const wider = menu.getByRole("button", { exact: true, name: "Make Stage wider" });
  const reset = menu.getByRole("button", { exact: true, name: "Stage default width" });

  await test.step("change widths by clicks alone", async () => {
    const pointerMoves = await page.evaluateHandle(() => {
      const moves = { held: 0 };
      document.addEventListener(
        "pointermove",
        (event) => {
          if (event.buttons !== 0) moves.held += 1;
        },
        { capture: true }
      );
      return moves;
    });
    await expect(columns, "the resting table offers Columns").toBeVisible();
    await columns.click();
    await expect(narrower, "Columns offers a narrower width for Stage").toBeVisible();
    await narrower.click();
    await expectStageWidth(startWidth - 24, "clicking Narrower");
    await wider.click();
    await expectStageWidth(startWidth, "clicking Wider from the narrower width");
    await wider.click();
    await expectStageWidth(startWidth + 24, "clicking Wider from the start width");
    await reset.click();
    await expectStageWidth(startWidth, "clicking Default width");

    const maxPresses = Math.ceil(startWidth / 24);
    for (let press = 0; press < maxPresses && (await narrower.isEnabled()); press += 1) {
      await narrower.click();
    }
    const minimum = await headerContentBox(stage);
    expect(
      minimum.width,
      "the available Stage content width is at least 3em"
    ).toBeGreaterThanOrEqual(3 * minimum.em - 0.5);
    expect(
      minimum.width,
      "Narrower reaches 3em of available Stage content width"
    ).toBeLessThanOrEqual(3 * minimum.em + 2);
    await expect(narrower).toHaveAttribute("aria-disabled", "true");
    const floorWidth = await headerWidth(stage);
    await narrower.click({ force: true });
    await expectStageWidth(floorWidth, "clicking Narrower again at the floor");

    await reset.click();
    await expectStageWidth(startWidth, "resetting from the floor");
    await columns.click();
    await expect(columns).toBeFocused();
    await expect(menu).toHaveCount(0);
    expect(await pointerMoves.jsonValue(), "resizing by clicks makes no drag").toEqual({
      held: 0,
    });
    await pointerMoves.dispose();
  });

  await test.step("open Columns and change widths by keys alone", async () => {
    const search = frame.getByRole("button", { name: "Search and filter" });
    await page.keyboard.press("Tab");
    await expect(search).toBeFocused();
    await page.keyboard.press("Shift+Tab");
    await expect(columns).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(menu.getByRole("button", { name: "Make Recommendation narrower" })).toBeFocused();
    await page.keyboard.press("ArrowDown");
    await expect(narrower).toBeFocused();
    await page.keyboard.press("Enter");
    await expectStageWidth(startWidth - 24, "pressing Enter on Narrower");
    await page.keyboard.press("ArrowRight");
    await expect(wider, "ArrowRight from Narrower reaches Wider").toBeFocused();
    await page.keyboard.press("Enter");
    await expectStageWidth(startWidth, "pressing Enter on Wider from the narrower width");
    await page.keyboard.press("Enter");
    await expectStageWidth(startWidth + 24, "pressing Enter on Wider from the start width");
    await page.keyboard.press("ArrowRight");
    await expect(reset, "ArrowRight from Wider reaches Default width").toBeFocused();
    await page.keyboard.press("Enter");
    await expectStageWidth(startWidth, "pressing Enter on Default width");
    await page.keyboard.press("ArrowLeft");
    await expect(wider).toBeFocused();
    await page.keyboard.press("Enter");
    await expectStageWidth(startWidth + 24, "leaving a custom width before reloading");
  });

  await page.waitForTimeout(10_000);
  await expectStageWidth(startWidth + 24, "keeping the custom width open for ten seconds");
  return startWidths;
}

async function openShortTableAtTouchWidth(page: Page, width: number): Promise<Locator> {
  await page.setViewportSize({ height: 844, width });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: shortStageTable, title: "Phone table" });
  await page.goto(`/issues/${issue.key}/spec`);
  expect(
    await page.evaluate(() => ({
      coarse: matchMedia("(any-pointer: coarse)").matches,
      width: window.innerWidth,
    }))
  ).toEqual({ coarse: true, width });
  const frame = documentEditor(page).locator("[data-markdown-table-frame]");
  await expect(frame.getByRole("columnheader")).toHaveCount(2);
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  return frame;
}

// SLOW(>=2s): opens a stored document at phone width and mounts its React header filter.
test("a frame's controls keep their size on a phone @phone", async ({ hasTouch, page }) => {
  test.skip(!hasTouch, "Requires a coarse pointer");
  const frame = await openShortTableAtTouchWidth(page, 390);
  const header = frame.getByRole("columnheader", { name: /^Stage\b/ });
  const slot = header.locator("[data-markdown-table-header-controls]");
  const filter = columnFilter(header, "Stage");
  const readGeometry = () =>
    slot.evaluate((controls) => {
      const { height, width } = controls.getBoundingClientRect();
      return { height, width };
    });
  await expect(filter).toHaveCount(0);
  const before = await readGeometry();
  expect(before.width, "resting header controls slot width").toBeGreaterThanOrEqual(44);
  expect(before.height, "resting header controls slot height").toBeGreaterThanOrEqual(44);
  const sort = sortButton(header, "Stage");
  await expect(sort).toBeVisible();
  const restingWithoutSort = await slot.evaluate((controls) => {
    const button = controls.querySelector("button[data-markdown-table-sort]");
    if (!(button instanceof HTMLButtonElement)) throw new Error("Stage's slot has no sort button");
    const { style } = button;
    const display = style.getPropertyValue("display");
    const priority = style.getPropertyPriority("display");
    style.setProperty("display", "none", "important");
    try {
      const { width, height } = controls.getBoundingClientRect();
      return { width, height };
    } finally {
      if (display === "") style.removeProperty("display");
      else style.setProperty("display", display, priority);
    }
  });
  expect(
    restingWithoutSort.width,
    "the resting slot reserves width without the sort button"
  ).toBeGreaterThanOrEqual(44);
  expect(
    restingWithoutSort.height,
    "the resting slot reserves height without the sort button"
  ).toBeGreaterThanOrEqual(44);
  await expect(sort).toBeVisible();
  const stageWidth = await headerWidth(header);

  await frame.getByRole("button", { exact: true, name: "Search and filter" }).click();
  await expect(filter, "Search and filter mounts Stage's React header control").toBeVisible();
  const after = await readGeometry();
  expect(after.width, "mounted header controls slot width").toBeGreaterThanOrEqual(44);
  expect(after.height, "mounted header controls slot height").toBeGreaterThanOrEqual(44);
  expect(
    Math.abs((await headerWidth(header)) - stageWidth),
    "mounting the filter keeps the body-driven Stage column's width"
  ).toBeLessThanOrEqual(0.5);
});

// SLOW(>=2s): opens a stored document and measures the same Columns trigger through its handoff.
test("the resting Columns button keeps its geometry when its menu mounts @phone", async ({
  hasTouch,
  page,
}) => {
  test.skip(!hasTouch, "Requires a coarse pointer");
  const frame = await openShortTableAtTouchWidth(page, 390);
  const resting = frame.locator("[data-markdown-table-resting]");
  const columns = resting.getByRole("button", { exact: true, name: "Columns" });
  const builder = columns.and(resting.locator("[data-markdown-table-columns-button]"));
  const react = columns.and(resting.locator('[data-control="columns-menu"]'));
  const menu = page.getByRole("dialog", { exact: true, name: "Columns" });
  const readTrigger = (trigger: Locator) =>
    trigger.evaluate((button) => {
      const restingRow = button.closest("[data-markdown-table-resting]");
      if (restingRow === null) throw new Error("Columns is outside the resting row");
      const row = restingRow.getBoundingClientRect();
      const { height, left, top, width } = button.getBoundingClientRect();
      return { height, left: left - row.left, top: top - row.top, width };
    });

  await expect(builder).toBeVisible();
  await expect(react).toHaveCount(0);
  await expect(builder).toHaveAttribute("aria-expanded", "false");
  const before = await readTrigger(builder);
  await builder.tap();
  await expect(
    menu.getByRole("button", { name: "Make Stage narrower", exact: true })
  ).toBeVisible();
  await expect(react).toHaveAttribute("aria-expanded", "true");
  await expect(builder).toBeHidden();
  await expect(columns).toHaveCount(1);
  const after = await readTrigger(react);
  for (const edge of ["width", "height", "left", "top"] as const) {
    expect(after[edge], `Columns ${edge} in the same resting row`).toBeCloseTo(before[edge], 0);
  }
  await react.tap();
  await expect(menu).toHaveCount(0);
});

for (const width of [390, 1280]) {
  // SLOW(>=2s): opens Columns in a stored document and hit-tests its width actions.
  test(`a Columns width row keeps separate touch targets at ${width}px @phone`, async ({
    hasTouch,
    page,
  }) => {
    test.skip(!hasTouch, "Requires a coarse pointer");
    const frame = await openShortTableAtTouchWidth(page, width);
    await frame.getByRole("button", { exact: true, name: "Columns" }).tap();
    const menu = page.getByRole("dialog", { exact: true, name: "Columns" });
    const labels = ["Make Stage narrower", "Make Stage wider", "Stage default width"] as const;
    const row = menu.locator("[data-columns-menu-entry]").filter({
      has: page.getByRole("button", { exact: true, name: labels[0] }),
    });
    const buttons = row.getByRole("button");
    await expect(buttons).toHaveCount(3);
    await row.scrollIntoViewIfNeeded();

    await expect
      .poll(
        () =>
          buttons.evaluateAll((controls) =>
            controls.map((button) => {
              const { height, left, top, width } = button.getBoundingClientRect();
              const x = left + width / 2;
              const y = top + height / 2;
              const edge = Math.max(22, width / 2) - 1;
              const [leftHit, rightHit] = [x - edge, x + edge].map((point) =>
                document.elementFromPoint(point, y)?.closest("button")?.getAttribute("aria-label")
              );
              return { action: button.getAttribute("aria-label"), leftHit, rightHit };
            })
          ),
        { message: "each width action owns the left and right edges of its touch target" }
      )
      .toEqual(labels.map((action) => ({ action, leftHit: action, rightHit: action })));
  });
}

// SLOW(>=2s): stores a later version, opens the first and drives the table with the keyboard.
test("keyboard reaches search, sort and the scrolling table in an earlier document version", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const headings = Array.from({ length: 12 }, (_, index) => `Check ${index + 1}`);
  const paragraph = "Prepare the shipment and record the verifier's observations. ".repeat(7);
  const row = (cells: readonly string[]) => `| ${cells.join(" | ")} |`;
  const markdown = [
    "[Earlier words](https://example.invalid/earlier)",
    "",
    row(headings),
    row(headings.map(() => "---")),
    row(headings.map(() => paragraph)),
  ].join("\n");
  const issue = await createIssue({ project: "CORE", spec: markdown, title: "An earlier release" });
  await editArtifact(issue.primary_artifact_id, {
    ops: [{ after: "end", markdown: "A later version.", op: "insert" }],
  });
  await page.goto(`/issues/${issue.key}/artifacts/spec?v=1`);
  const editor = documentEditor(page);
  const frame = editor.locator("[data-markdown-table-frame]");
  const trigger = frame.getByRole("button", { exact: true, name: "Search and filter" });
  await expect(editor).toHaveAttribute("contenteditable", "false");
  await editor.getByRole("link", { name: "Earlier words" }).focus();
  await page.keyboard.press("Tab");
  await expect(frame.getByRole("button", { exact: true, name: "Columns" })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(trigger).toBeFocused();
  await page.keyboard.press("Enter");
  const search = frame.getByRole("searchbox", { name: "Search this table" });
  await expect(search).toBeFocused();
  await search.fill("shipment");
  await expect(frame.locator("tr:visible:has(> td)")).toHaveCount(1);
  const close = frame.getByRole("button", { exact: true, name: "Close" });
  await page.keyboard.press("Tab");
  await expect(frame.getByRole("button", { exact: true, name: "Clear" })).toBeFocused();
  await page.keyboard.press("Tab");
  const activeColumns = frame.getByRole("button", { exact: true, name: "Columns" });
  await expect(activeColumns).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog", { exact: true, name: "Columns" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(activeColumns).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(close).toBeFocused();
  await page.keyboard.press("Space");
  await expect(trigger).toBeFocused();
  await page.keyboard.press("Tab");
  const scroller = frame.getByLabel("Table, scrolls sideways", { exact: true });
  await expect(scroller).toHaveCount(1);
  await expect(scroller).toBeFocused();
  await page.keyboard.press("ArrowRight");
  await expect.poll(() => scroller.evaluate((element) => element.scrollLeft)).toBeGreaterThan(0);
  await page.keyboard.press("Tab");
  const firstSort = frame.getByRole("button", { exact: true, name: "Sort by Check 1" });
  await expect(firstSort).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(
    frame.getByRole("columnheader", { name: /Check 1 Sort by Check 1/ })
  ).toHaveAttribute("aria-sort", "ascending");
});

// SLOW(>=2s): opens an earlier document version and holds its lazy table frame chunk.
test("keyboard focus stays on Columns when a paged table loads @phone", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `[Before the table](https://example.invalid/before)\n\n${numberedTable(51)}\n`,
    title: "A paged checkpoint list",
  });
  await editArtifact(issue.primary_artifact_id, {
    ops: [{ after: "end", markdown: "A later version.", op: "insert" }],
  });

  const { promise: released, resolve: release } = Promise.withResolvers<void>();
  let chunkHeld = false;
  await page.route(/\/assets\/MarkdownTableFrame-[\w-]+\.js$/, async (route) => {
    chunkHeld = true;
    await released;
    await route.continue();
  });

  try {
    await page.goto(`/issues/${issue.key}/artifacts/spec?v=1`, { waitUntil: "commit" });
    const editor = documentEditor(page);
    const frame = editor.locator("[data-markdown-table-frame]");
    const resting = frame.locator("[data-markdown-table-resting]");
    const columns = resting.getByRole("button", { exact: true, name: "Columns" });
    const builder = resting.locator("[data-markdown-table-columns-button]");
    const replacement = columns.and(resting.locator('[data-control="columns-menu"]'));

    await expect(frame.locator("tr:visible:has(> td)")).toHaveCount(50);
    await expect.poll(() => chunkHeld, { message: "the frame chunk is held" }).toBe(true);
    await expect(builder).toBeVisible();
    await expect(replacement).toHaveCount(0);
    const beforeTable = editor.getByRole("link", { exact: true, name: "Before the table" });
    await beforeTable.focus();
    await expect(beforeTable).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(builder).toBeFocused();

    release();
    await expect(builder).toBeHidden();
    await expect(replacement).toBeVisible();
    await expect(columns).toHaveCount(1);
    await expect(replacement, "focus follows the original Columns button").toBeFocused();
  } finally {
    release();
    await page.unrouteAll({ behavior: "wait" });
  }
});

// SLOW(>=2s): navigates to the Inbox and back, then reloads the live document.
test("a live document table keeps its state through remount and resets on a reload", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: source,
    title: "Keep a local reading view",
  });
  await page.goto(`/issues/${issue.key}/spec`);
  const editor = documentEditor(page);
  const frame = editor.locator("[data-markdown-table-frame]");
  const table = editor.locator("table");
  const values = table.locator("tr:visible > td:first-child");
  await expect(values).toHaveText(sourceOrder);
  const originalEditor = await editor.elementHandle();
  const header = table.getByRole("columnheader", { name: /Item/ });
  const naturalWidth = await settledValue("the original column width", () => headerWidth(header));
  await dragResizeEdge(header, 80, "mouse");
  await expectWidth(header, naturalWidth + 80, "the resized column");
  const sort = table.getByRole("button", { name: "Sort by Item", exact: true });
  await sort.click();
  await sort.click();
  await frame.getByRole("button", { name: "Search and filter", exact: true }).click();
  const search = frame.getByRole("searchbox", { name: "Search this table" });
  await search.fill("a");
  await table.getByRole("button", { name: "Filter Note", exact: true }).click();
  await page.getByRole("option", { name: /^fruit.*2 rows$/ }).click();
  await page.keyboard.press("Escape");
  await expect(values).toHaveText(["Banana", "apple"]);
  const chip = frame.getByRole("button", { name: "Remove Note: fruit filter" });
  await expect(chip).toBeVisible();

  await openFromSidebar(page, "Inbox");
  await page.goBack();
  await expect(editor).toBeVisible();
  expect(await originalEditor?.evaluate((root) => root.isConnected)).toBe(false);
  await expectWidth(header, naturalWidth + 80, "the rebuilt editor reapplies the width");
  await expect(search).toHaveValue("a");
  await expect(chip).toBeVisible();
  await expect(values).toHaveText(["Banana", "apple"]);
  await chip.click();
  await expect(values).toHaveText(["item-1075", "item-998", "Banana", "apple"]);

  await page.reload();
  await expect(values).toHaveText(sourceOrder);
  await expectWidth(header, naturalWidth, "reload resets the width");
  await expect(search).toHaveCount(0);
});

// SLOW(>=2s): leaves the live editor and waits for a new editor after Back.
test("a live document table keeps its state with only a width through remount", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: source, title: "Keep a column width" });
  await page.goto(`/issues/${issue.key}/spec`);
  const editor = documentEditor(page);
  const table = editor.locator("table");
  const values = shownColumn(table, 1);
  await expect(values).toHaveText(sourceOrder);
  const originalEditor = await editor.elementHandle();
  const header = table.getByRole("columnheader", { name: /^Item\b/ });
  const naturalWidth = await settledValue("the original column width", () => headerWidth(header));
  await dragResizeEdge(header, 80, "mouse");
  await expectWidth(header, naturalWidth + 80, "the column widened before leaving the editor");
  await openFromSidebar(page, "Inbox");
  await expect(editor).toHaveCount(0);
  await page.goBack();
  await expect(editor).toBeVisible();
  expect(await originalEditor.evaluate((root) => root.isConnected)).toBe(false);
  await expectWidth(header, naturalWidth + 80, "the rebuilt editor restores a width on its own");
  await expect(values).toHaveText(sourceOrder);
  await expect(tableSearch(tableFrame(table))).toHaveCount(0);
});

// SLOW(>=2s): saves a cell and header edit, deletes an empty row, and follows references in three views.
test("an inactive document table does today what it did before @phone", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const target = await createIssue({ project: "CORE", title: "Reference in a table" });
  const issue = await createIssue({
    project: "CORE",
    spec: [
      "| Stage | Priority | Note |",
      "| --- | ---: | --- |",
      `| Ready | 10 | dispatch://${target.key} |`,
      "| Ready | 9 | Remove this row |",
      "| Hold | 2 | Wait |",
      "",
      "After the table.",
    ].join("\n"),
    title: "Table editing and reference navigation",
  });
  const url = `/issues/${issue.key}/spec`;
  const editor = documentEditor(page);
  const table = editor.locator("table");
  const frame = editor.locator("[data-markdown-table-frame]");
  const artifactId = issue.primary_artifact_id;
  await page.goto(url);
  await expect(connectedDot(page)).toHaveText("connected");
  await placeCaret(page, "after", "Ready", table.locator("tr").nth(1).locator("td").first());
  await page.keyboard.type(" kept");
  await placeCaret(page, "after", "Stage", table.locator("th").first());
  await page.keyboard.type(" now");
  await expect
    .poll(async () => {
      const saved = (await getArtifactText(artifactId)).markdown;
      return engineTables(saved)[0]
        ?.slice(0, 2)
        .map((row) => row[0]);
    })
    .toEqual(["Stage now", "Ready kept"]);

  await placeCaret(page, "after", "Ready", table.locator("tr").nth(2).locator("td").first());
  await page.keyboard.press("Shift+ArrowRight");
  await page.keyboard.press("Shift+ArrowRight");
  await expect(table.locator(".selectedCell")).toHaveCount(3);
  await page.keyboard.press("Delete");
  await expect(table.locator("tr").nth(2).locator("td")).toHaveText(["", "", ""]);
  await page.keyboard.press("Backspace");
  await expect
    .poll(async () => {
      const saved = (await getArtifactText(artifactId)).markdown;
      return engineTables(saved)[0]?.map((row) => row[0]);
    })
    .toEqual(["Stage now", "Ready kept", "Hold"]);

  const address = `dispatch://${target.key}`;
  const reference = table.locator(
    `tr:visible a:is([data-dispatch-href="${address}"], [data-dispatch-ref="${address}"])`
  );
  const targetUrl = new RegExp(`/issues/${target.key}(?:[/?#]|$)`, "u");
  for (const view of ["original", "sorted", "filtered"]) {
    await test.step(view, async () => {
      if (view !== "original") await page.goto(url);
      await expect(connectedDot(page)).toHaveText("connected");
      if (view === "sorted") {
        await table.getByRole("button", { exact: true, name: "Sort by Priority" }).click();
        await expect(table.locator("tr:visible > td:first-child")).toHaveText([
          "Hold",
          "Ready kept",
        ]);
      }
      if (view === "filtered") {
        await frame.getByRole("button", { exact: true, name: "Search and filter" }).click();
        await frame.getByRole("searchbox", { name: "Search this table" }).fill("Ready kept");
        await expect(table.locator("tr:visible > td:first-child")).toHaveText(["Ready kept"]);
      }
      await expect(reference).toHaveCount(1);
      await reference.click();
      await expect(page).toHaveURL(targetUrl);
    });
  }
});

async function dragResizeEdge(
  header: Locator,
  delta: number,
  pointer: "mouse" | "pen" | "touch"
): Promise<void> {
  const page = header.page();
  const edge = header.locator("[data-markdown-table-resize]");
  await expect(edge).toBeVisible();
  const { from, onGrip } = await edge.evaluate((grip) => {
    grip.scrollIntoView({ block: "center", inline: "center", behavior: "instant" });
    const { x, y, width, height } = grip.getBoundingClientRect();
    const from = { x: x + width / 2, y: y + height / 2 };
    return { from, onGrip: document.elementFromPoint(from.x, from.y) === grip };
  });
  expect(onGrip, "the resize edge is unobscured at its center").toBe(true);
  const to = { x: from.x + delta, y: from.y };
  if (pointer === "touch") {
    const offset = await page.evaluate(() => ({
      x: visualViewport?.offsetLeft ?? 0,
      y: visualViewport?.offsetTop ?? 0,
    }));
    const touchStart = { x: from.x - offset.x, y: from.y - offset.y };
    const probe = await edge.evaluateHandle((grip) => {
      const controller = new AbortController();
      const down = {
        onGrip: false,
        trusted: false,
        pointer: "",
        target: "",
        label: "",
        bounds: "",
      };
      document.addEventListener(
        "pointerdown",
        (event) => {
          const element = event.target instanceof Element ? event.target : null;
          const button = element?.closest("button");
          down.onGrip = element === grip;
          down.trusted = event.isTrusted;
          down.pointer = event.pointerType;
          down.target = element?.localName ?? "";
          down.label = (button ?? element)?.getAttribute("aria-label") ?? "";
          down.bounds = JSON.stringify((button ?? element)?.getBoundingClientRect().toJSON());
        },
        { capture: true, once: true, signal: controller.signal }
      );
      return { controller, down };
    });
    try {
      const finger = await pressFinger(page, touchStart);
      try {
        const down = await probe.evaluate(({ down }) => down);
        expect(
          down,
          `a trusted touch starts on the resize edge\n${JSON.stringify(down)}`
        ).toMatchObject({
          onGrip: true,
          trusted: true,
          pointer: "touch",
        });
        await finger.moveTo({ x: touchStart.x + delta, y: touchStart.y });
      } finally {
        await finger.lift();
      }
    } finally {
      await probe.evaluate(({ controller }) => controller.abort());
      await probe.dispose();
    }
    return;
  }
  if (pointer === "pen") {
    const cdp = await page.context().newCDPSession(page);
    try {
      await cdp.send("Input.dispatchMouseEvent", {
        button: "left",
        buttons: 1,
        pointerType: "pen",
        type: "mousePressed",
        ...from,
      });
      await cdp.send("Input.dispatchMouseEvent", {
        button: "left",
        buttons: 1,
        pointerType: "pen",
        type: "mouseMoved",
        ...to,
      });
      await cdp.send("Input.dispatchMouseEvent", {
        button: "left",
        buttons: 0,
        pointerType: "pen",
        type: "mouseReleased",
        ...to,
      });
    } finally {
      await cdp.detach();
    }
    return;
  }
  await page.mouse.move(from.x, from.y);
  await page.mouse.down();
  await page.mouse.move(to.x, to.y, { steps: 10 });
  await page.mouse.up();
}

function headerWidth(header: Locator): Promise<number> {
  return header.evaluate((cell) => cell.getBoundingClientRect().width);
}

async function expectWidth(header: Locator, expected: number, message: string): Promise<void> {
  await expect
    .poll(async () => Math.abs((await headerWidth(header)) - expected), { message })
    .toBeLessThanOrEqual(2);
}

// SLOW(>=2s): opens both stored tables with two readers and observes storage ten seconds after the last drag.
test("a reader resizes a column with mouse, pen and touch @phone", async ({
  browser,
  page,
}, info) => {
  const phone = isPhone(page);
  if (!phone) await page.setViewportSize({ width: 1652, height: 900 });
  const {
    comment: { id },
    issue,
  } = await seedWideComment({ includeSpec: true });
  const artifactId = issue.primary_artifact_id;
  const cliHome = info.outputPath("cli-home");
  await mkdir(cliHome, { recursive: true });
  const command = ["doc-read", "--issue", issue.key, "--artifact", "spec"];
  const saved = await runDispatch(command, cliHome);
  expect(saved.code, saved.stderr).toBe(0);
  expect(saved.stdout).toContain("Preflight check step");
  const versions = (await getArtifact(artifactId)).versions;
  const post = (await getComment(id)).comment.body;
  const history = await getCommentHistory(id);
  const spec = async (reader: Page) => {
    await reader.goto(`/issues/${issue.key}/spec`);
    return documentEditor(reader).locator("table");
  };
  const expectInteractiveBar = async (header: Locator, pointer: "mouse" | "pen") => {
    await selectTextIn(page, header, "Stage");
    const bar = actionBar(page);
    await expect(bar).toBeVisible();
    const pointerEvents = await bar.evaluate((element) => getComputedStyle(element).pointerEvents);
    expect
      .soft(pointerEvents, `the action bar receives pointer input after a ${pointer} drag`)
      .toBe("auto");
    await placeCaret(page, "after", "Stage", header);
    await expect(bar).toBeHidden();
  };
  await withPeer(browser, async (peer) => {
    if (!phone) await peer.setViewportSize({ width: 1652, height: 900 });
    for (const [place, open] of [
      ["document", spec],
      [
        "comment",
        async (reader: Page) => (await openTableComment(reader, issue.key, id)).locator(POST_TABLE),
      ],
    ] as const) {
      await test.step(place, async () => {
        const table = await open(page);
        const other = await open(peer);
        const headers = table.getByRole("columnheader");
        const peerHeaders = other.getByRole("columnheader");
        await expect(headers).toHaveCount(12);
        await expect(peerHeaders).toHaveCount(12);
        await expect(shownColumn(table, 2)).toHaveCount(30);
        await expect(shownColumn(other, 2)).toHaveCount(30);
        const header = headers.nth(1);
        const peerHeader = peerHeaders.nth(1);
        const sibling = headers.first();
        await expect(header).toContainText("Stage");
        await expect(peerHeader).toContainText("Stage");
        await expect(sibling).toContainText("Recommendation");
        await page.evaluate(() => document.fonts.ready.then(() => undefined));
        await peer.evaluate(() => document.fonts.ready.then(() => undefined));
        if (phone) {
          await assertPageFits(page);
          expect(await page.evaluate(() => window.visualViewport?.scale)).toBe(1);
        }
        const initial = await settledValue("starting width", () => headerWidth(header));
        const otherInitial = await settledValue("other reader's width", () =>
          headerWidth(peerHeader)
        );
        const siblingInitial = await headerWidth(sibling);
        const minimum = await header.evaluate((cell) => {
          const style = getComputedStyle(cell);
          return (
            3 * Number.parseFloat(style.fontSize) +
            Number.parseFloat(style.paddingLeft) +
            Number.parseFloat(style.paddingRight)
          );
        });
        expect(initial).toBeGreaterThan(minimum + 24);
        const pointer = phone ? "touch" : "mouse";
        await dragResizeEdge(header, 80, pointer);
        await expectWidth(header, initial + 80, `the ${pointer} drag adds 80px`);
        if (place === "document" && pointer === "mouse") {
          await expectInteractiveBar(header, pointer);
        }
        await expectWidth(sibling, siblingInitial, "the drag keeps the other column's width");
        await expectWidth(peerHeader, otherInitial, "the second reader keeps the original width");
        await dragResizeEdge(header, -1_000, pointer);
        await expectWidth(header, minimum, "a long drag stops at 3em plus padding");
        const cell = shownColumn(table, 2).filter({ hasText: "Preflight check step" }).first();
        const lines = await cell.evaluate((element) => {
          const words = element.querySelector("p") ?? element;
          const range = element.ownerDocument.createRange();
          range.selectNodeContents(words);
          return new Set(Array.from(range.getClientRects(), ({ top }) => top)).size;
        });
        expect(lines, "the text wraps at the minimum width").toBeGreaterThan(1);
        if (!phone) {
          const narrow = await headerWidth(header);
          await dragResizeEdge(header, 80, "pen");
          await expectWidth(header, narrow + 80, "the pen drag adds 80px");
          if (place === "document") await expectInteractiveBar(header, "pen");
        }
        await expectWidth(sibling, siblingInitial, "narrowing preserves the other column's width");
        await expectWidth(peerHeader, otherInitial, "the other reader remains unchanged");
        if (phone) {
          const sort = sortButton(table, "Stage");
          await expect(header).not.toHaveAttribute("aria-sort");
          await sort.tap();
          await expect(header).toHaveAttribute("aria-sort", "ascending");
          await expect(peerHeader).not.toHaveAttribute("aria-sort");
          await expectWidth(header, minimum, "sorting preserves the resized width");
        }
        await page.reload();
        if (place === "comment") await expandTableComment(page, id);
        await expectWidth(header, initial, "reload restores the original width");
      });
    }
  });
  await page.waitForTimeout(10_000);
  const after = await runDispatch(command, cliHome);
  expect(after.code, after.stderr).toBe(0);
  expect(after.stdout, "a resize leaves the stored document text unchanged").toBe(saved.stdout);
  expect((await getArtifact(artifactId)).versions, "a resize creates no document versions").toEqual(
    versions
  );
  expect((await getComment(id)).comment.body, "a resize leaves the stored post unchanged").toBe(
    post
  );
  expect(await getCommentHistory(id), "a resize creates no post revisions").toEqual(history);
});

const POST_TABLE = ".dispatch-markdown:not([data-markdown-preview]) table";
const PAGER = '[data-control="pager"]';

async function openTableComment(page: Page, issueKey: string, commentId: string): Promise<Locator> {
  await page.goto(`/issues/${issueKey}/conversation`);
  return expandTableComment(page, commentId);
}

async function expandTableComment(page: Page, id: string): Promise<Locator> {
  if (!isPhone(page)) return expandedComment(page, id);
  await conversationTurn(page, "comment", id)
    .getByRole("button", { name: "Expand thread" })
    .click();
  return page.getByRole("dialog", { name: "Thread" });
}

function tableFrame(table: Locator): Locator {
  return table.locator("xpath=ancestor::*[@data-markdown-table-frame][1]");
}

function shownColumn(table: Locator, column: number): Locator {
  return table.locator(`tr:visible > td:nth-child(${column})`);
}

function tableSearch(frame: Locator): Locator {
  return frame.getByRole("searchbox", { name: "Search this table" });
}

async function openTableSearch(frame: Locator): Promise<Locator> {
  await frame.getByRole("button", { name: "Search and filter", exact: true }).click();
  return tableSearch(frame);
}

function sortButton(table: Locator, heading: string): Locator {
  return table.getByRole("button", { name: `Sort by ${heading}`, exact: true });
}

function columnFilter(table: Locator, heading: string): Locator {
  return table.getByRole("button", { name: `Filter ${heading}`, exact: true });
}

function codes(numbers: readonly number[]): string[] {
  return numbers.map((number) => `delta-${number}`);
}

// SLOW(>=2s): reads the reference sort five seconds after titles arrive and checks a second reader.
test("a comment table sorts both ways and returns to the order of the comment @phone @webkit @firefox", async ({
  browser,
  page,
}) => {
  const { comment, issue, references } = await seedWideComment();
  const { comment: stored } = await getComment(comment.id);
  const keys = references.map(({ key }) => key);
  const keyIn = (url: string) => keys.filter((key) => new RegExp(`${key}(?![0-9])`, "u").test(url));
  const reads = new Set<string>();
  const { promise: released, resolve: release } = Promise.withResolvers<void>();
  await page.route(
    (url) => url.pathname.startsWith("/api/") && keyIn(decodeURIComponent(url.href)).length > 0,
    async (route) => {
      for (const key of keyIn(decodeURIComponent(route.request().url()))) reads.add(key);
      await released;
      await route.continue();
    }
  );
  try {
    await withPeer(browser, async (peer) => {
      const [card, peerCard] = await Promise.all([
        openTableComment(page, issue.key, comment.id),
        openTableComment(peer, issue.key, comment.id),
      ]);
      const table = card.locator(POST_TABLE);
      const other = peerCard.locator(POST_TABLE);
      const frame = tableFrame(table);
      const mixed = shownColumn(table, 7);
      const sourceOrder = [
        ...COMMENT_MIXED_VALUES,
        ...COMMENT_MIXED_VALUES,
        ...COMMENT_MIXED_VALUES,
        ...COMMENT_MIXED_VALUES,
        "item-1075",
        "item-998",
      ];
      await expect(mixed).toHaveText(sourceOrder);
      await expect(shownColumn(other, 7)).toHaveText(sourceOrder);
      const header = table.getByRole("columnheader", { name: /^Mixed\b/ });
      const sort = sortButton(table, "Mixed");
      const groups = [
        { value: "9", codes: [4, 11, 18, 25] },
        { value: "10", codes: [3, 10, 17, 24] },
        { value: "apple", codes: [6, 13, 20, 2] },
        { value: "Banana", codes: [7, 14, 21, 3] },
        { value: "item-998", codes: [2, 9, 16, 23, 5] },
        { value: "item-1075", codes: [1, 8, 15, 22, 4] },
      ];
      const empty = { value: "", codes: [5, 12, 19, 1] };
      for (const [direction, nonempty] of [
        ["ascending", groups],
        ["descending", groups.toReversed()],
      ] as const) {
        const ordered = [...nonempty, empty];
        await sort.click();
        await expect(header).toHaveAttribute("aria-sort", direction);
        await expect(table.locator("tr:visible").first().locator("th")).toHaveCount(12);
        await expect(mixed).toHaveText(
          ordered.flatMap(({ value, codes }) => codes.map(() => value))
        );
        await expect(shownColumn(table, 10)).toHaveText(
          codes(ordered.flatMap((group) => group.codes))
        );
        await expect(shownColumn(other, 7)).toHaveText(sourceOrder);
        await expect(other.locator("th[aria-sort]")).toHaveCount(0);
      }
      await sort.click();
      await expect(header).not.toHaveAttribute("aria-sort");
      await expect(mixed).toHaveText(sourceOrder);
      await expect(frame.locator('[data-control="chip"]')).toHaveCount(0);

      await sortButton(table, "Reference").click();
      const referenceHeader = table.getByRole("columnheader", { name: /^Reference\b/ });
      await expect(referenceHeader).toHaveAttribute("aria-sort", "ascending");
      const links = shownColumn(table, 8).locator("a");
      const addresses = () =>
        links.evaluateAll((found) =>
          found.map(
            (link) =>
              link.getAttribute("data-dispatch-ref") ?? link.getAttribute("data-dispatch-href")
          )
        );
      const expected = keys.flatMap((key) => Array<string>(10).fill(`dispatch://${key}`));
      await expect.poll(addresses).toEqual(expected);
      await expect.poll(() => [...reads].sort()).toEqual(keys.toSorted());
      release();
      for (const reference of references) {
        const address = `dispatch://${reference.key}`;
        await expectIssueReference(
          links
            .and(
              table.locator(`a[data-dispatch-ref="${address}"], a[data-dispatch-href="${address}"]`)
            )
            .first(),
          reference
        );
      }
      await page.waitForTimeout(5_000);
      expect(await addresses()).toEqual(expected);
      await expect(shownColumn(other, 7)).toHaveText(sourceOrder);

      await sortButton(table, "Team").click();
      await expect(referenceHeader).not.toHaveAttribute("aria-sort");
      const teamHeader = table.getByRole("columnheader", { name: /^Team\b/ });
      await expect(teamHeader).toHaveAttribute("aria-sort", "ascending");
      await expect(shownColumn(table, 9)).toHaveText([
        ...Array<string>(12).fill("Alpha"),
        ...Array<string>(10).fill("Beta"),
        ...Array<string>(8).fill("Gamma"),
      ]);
      await frame.getByRole("button", { name: /^Sorted by Team, A to Z/ }).click();
      await expect(teamHeader).not.toHaveAttribute("aria-sort");
      await expect(mixed).toHaveText(sourceOrder);
    });
  } finally {
    release();
  }
  expect((await getComment(comment.id)).comment).toMatchObject({
    body: stored.body,
    edited_at: stored.edited_at,
  });
});

// SLOW(>=2s): applies list and text filters over the stored 30-row comment in the browser.
test("a comment table searches and filters at the 20-value boundary @phone", async ({ page }) => {
  const { comment, issue, references } = await seedWideComment({ withBoundaryColumns: true });
  const { comment: before } = await getComment(comment.id);
  const card = await openTableComment(page, issue.key, comment.id);
  const table = card.locator(POST_TABLE);
  const frame = tableFrame(table);
  const rows = shownColumn(table, 10);
  const count = frame.locator("[data-markdown-table-count]:visible");
  const filters = table.locator('[data-control="column-filter"]');
  await expect(rows).toHaveCount(30);
  await expect(count).toHaveText("30 rows");
  await expect(tableSearch(frame)).toHaveCount(0);
  await expect(filters).toHaveCount(0);
  const search = await openTableSearch(frame);
  await expect(search).toHaveAttribute("data-control", "search-box");
  await expect(frame.locator('[data-control="control-row"]')).toHaveCount(1);
  await expect(filters).toHaveCount(14);
  await search.fill("COBALT LANTERN");
  await expect(rows).toHaveText(codes([3, 5, 11]));
  await expect(count).toHaveText("3 of 30 rows");

  await columnFilter(table, "Team").click();
  const team = page.getByRole("listbox", { name: "Team options" });
  const teamCounts = [
    ["Alpha", 12],
    ["Beta", 10],
    ["Gamma", 8],
  ] as const;
  for (const [name, total] of teamCounts) {
    await expect(
      team.getByRole("option", { name: `${name}, ${total} rows`, exact: true })
    ).toBeVisible();
  }
  await page.getByLabel("Search Team", { exact: true }).fill("ALP");
  await expect(team.getByRole("option")).toHaveCount(1);
  await team.getByRole("option", { name: "Alpha, 12 rows", exact: true }).click();
  await page.keyboard.press("Escape");
  await expect(rows).toHaveText(codes([3, 11]));
  await expect(count).toHaveText("2 of 30 rows");
  const chip = frame.getByRole("button", { name: "Remove Team: Alpha filter", exact: true });
  await expect(chip).toHaveAttribute("data-control", "chip");
  await chip.click();
  await expect(rows).toHaveText(codes([3, 5, 11]));

  await search.fill(references[0].key.toLowerCase());
  await expect(rows).toHaveText(codes([2, 5, 8, 11, 14, 17, 20, 23, 1, 4]));
  await search.fill("");
  await columnFilter(table, "At limit").click();
  const atLimit = page.getByRole("listbox", { name: "At limit options" });
  await expect(atLimit.getByRole("option")).toHaveCount(20);
  for (let group = 1; group <= 20; group += 1) {
    await expect(
      atLimit.getByRole("option", {
        name: `Group ${group}, ${group <= 10 ? "2 rows" : "1 row"}`,
        exact: true,
      })
    ).toBeVisible();
  }
  await page.getByLabel("Search At limit", { exact: true }).fill("GROUP 2");
  await expect(atLimit.getByRole("option")).toHaveCount(2);
  await atLimit.getByRole("option", { name: "Group 2, 2 rows", exact: true }).click();
  await page.keyboard.press("Escape");
  await expect(rows).toHaveText(codes([2, 22]));
  await expect(count).toHaveText("2 of 30 rows");
  const clear = frame.getByRole("button", { name: "Clear", exact: true });
  await clear.click();

  for (const example of [
    { heading: "Above limit", text: "CHECK 2", matchingCodes: [2, 20, 21, 23] },
    { heading: "Code", text: "TA-2", matchingCodes: [2, 20, 21, 22, 23, 24, 25, 2] },
  ]) {
    await columnFilter(table, example.heading).click();
    const input = page.getByRole("textbox", { name: `Filter ${example.heading}`, exact: true });
    await expect(input).toBeVisible();
    await expect(page.getByRole("listbox", { name: `${example.heading} options` })).toHaveCount(0);
    await input.fill(example.text);
    await page.keyboard.press("Escape");
    await expect(rows).toHaveText(codes(example.matchingCodes));
    await expect(count).toHaveText(`${example.matchingCodes.length} of 30 rows`);
    await clear.click();
  }
  await search.fill("COBALT LANTERN");
  await sortButton(table, "Mixed").click();
  await expect(table.locator("th[aria-sort]")).toHaveCount(1);
  await clear.click();
  await expect(search).toHaveValue("");
  await expect(table.locator("th[aria-sort]")).toHaveCount(0);
  await expect(frame.locator('[data-control="chip"]')).toHaveCount(0);
  await expect(rows).toHaveCount(30);
  await search.fill("COBALT LANTERN");
  await expect(rows).toHaveCount(3);
  await frame.getByRole("button", { name: "Close", exact: true }).click();
  await expect(search).toHaveCount(0);
  await expect(filters).toHaveCount(0);
  await expect(rows).toHaveCount(30);
  await expect(count).toHaveText("30 rows");
  expect((await getComment(comment.id)).comment).toMatchObject({
    body: before.body,
    edited_at: before.edited_at,
  });
});

interface CopyBoundary {
  readonly selector: string;
  readonly text: string;
  readonly offset: number;
}

async function copyCommentSelection(
  page: Page,
  contents: Locator,
  boundaries?: { readonly start: CopyBoundary; readonly end?: CopyBoundary }
) {
  await page.evaluate(() => navigator.clipboard.writeText("No table copied yet."));
  await contents.evaluate((element, boundaries) => {
    const document = element.ownerDocument;
    const focused = document.activeElement;
    if (focused instanceof HTMLElement) focused.blur();
    const selection = document.getSelection();
    if (!selection) throw new Error("The document has no selection");
    if (boundaries === undefined) {
      selection.selectAllChildren(element);
      return;
    }
    const point = ({ selector, text, offset }: CopyBoundary) => {
      const target = element.querySelector(selector);
      if (target === null) throw new Error(`No clipboard selection boundary matches ${selector}`);
      const walker = document.createTreeWalker(target, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        if (!(node instanceof Text)) continue;
        const start = node.data.indexOf(text);
        if (start >= 0) return { node, offset: start + offset };
      }
      throw new Error(`The clipboard selection boundary has no text ${text}`);
    };
    const range = document.createRange();
    range.selectNodeContents(element);
    const start = point(boundaries.start);
    range.setStart(start.node, start.offset);
    if (boundaries.end !== undefined) {
      const end = point(boundaries.end);
      range.setEnd(end.node, end.offset);
    }
    selection.removeAllRanges();
    selection.addRange(range);
  }, boundaries);
  await page.keyboard.press("ControlOrMeta+c");
  return page.evaluate(async () => {
    const [item] = await navigator.clipboard.read();
    if (!item) throw new Error("The clipboard has no item");
    const text = await (await item.getType("text/plain")).text();
    const html = await (await item.getType("text/html")).text();
    const document = new DOMParser().parseFromString(html, "text/html");
    const rows = Array.from(document.querySelectorAll("table tr"), (row) =>
      Array.from(row.querySelectorAll("th, td"), (cell) => cell.textContent?.trim() ?? "")
    );
    const links = Array.from(document.querySelectorAll("a[href]"), (link) =>
      link.getAttribute("href")
    );
    return { html, links, rows, text };
  });
}

async function expectCommentTablePaste(
  page: Page,
  contents: Locator,
  title: string,
  headings: readonly string[],
  identifyingColumn: number,
  values: readonly string[]
) {
  const receiver = await createIssue({
    project: "CORE",
    spec: `${title} follows.\n`,
    title,
  });
  const clipboard = await copyCommentSelection(page, contents);
  const frameWords =
    /Search and filter|Sorted by|Sort by|Rows per page|Page \d+ of \d+|\b\d+ (?:of \d+ )?rows?\b|\bColumns\b/u;
  expect({
    control: clipboard.html.match(/<(?:button|input)\b/u)?.[0],
    frame: clipboard.html.match(/\bdata-markdown-table-[\w-]+/u)?.[0],
    text: clipboard.text.match(frameWords)?.[0],
  }).toEqual({ control: undefined, frame: undefined, text: undefined });
  const expected = [headings[identifyingColumn], ...values];
  const plainTables = engineTables(clipboard.text);
  expect(plainTables).toHaveLength(1);
  expect(plainTables[0][0]).toEqual(headings);
  expect(plainTables[0].map((row) => row[identifyingColumn])).toEqual(expected);
  expect(clipboard.rows[0]).toEqual(headings);
  expect(clipboard.rows.map((row) => row[identifyingColumn])).toEqual(expected);
  expect(clipboard.html).not.toMatch(frameWords);

  await page.goto(`/issues/${receiver.key}/spec`);
  await expect(connectedDot(page)).toHaveText("connected");
  await placeCaretAtEnd(documentEditor(page));
  await page.keyboard.press("Enter");
  await page.keyboard.press("ControlOrMeta+v");
  const readPaste = async () => (await getArtifactText(receiver.primary_artifact_id)).markdown;
  await expect.poll(readPaste).toContain(headings[0]);
  const stored = await readPaste();
  const tables = engineTables(stored);
  expect(tables).toHaveLength(1);
  expect(tables[0][0]).toEqual(headings);
  expect(tables[0].map((row) => row[identifyingColumn])).toEqual(expected);
  expect(stored).not.toMatch(frameWords);
  return { clipboard, stored };
}

// SLOW(>=2s): copies three comments through Chromium and reads the saved pastes.
test("copy from a sorted and filtered comment preserves every row the view keeps", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const { comment, issue, references } = await seedWideComment();
  await test.step("paste a resting table with its surrounding prose and reference", async () => {
    const reference = references[0];
    const address = `dispatch://${reference.key}`;
    const headings = ["Check", "Result"];
    const tableText = tableMarkdown(
      headings,
      [["**Ready**", "[Release notes](https://example.invalid/release)"]],
      ["---", "---:"]
    );
    const shortComment = await createComment(issue.key, {
      body: `Before the table, see ${address}\n\n${tableText}\n\nAfter the table.`,
    });
    const card = await openTableComment(page, issue.key, shortComment.id);
    const body = card.locator(".dispatch-markdown:not([data-markdown-preview])").filter({
      has: page.getByRole("table"),
    });
    await expectIssueReference(body.locator(`a[data-dispatch-ref="${address}"]`), reference);
    await expect(
      tableFrame(body.getByRole("table")).getByText("1 row", { exact: true })
    ).toBeVisible();
    const { clipboard, stored } = await expectCommentTablePaste(
      page,
      body,
      "Copied resting release check",
      headings,
      0,
      ["Ready"]
    );
    expect(clipboard.text.trim()).toMatch(
      new RegExp(`^Before the table, see ${address}\\s+\\| Check[\\s\\S]*After the table\\.$`, "u")
    );
    expect(clipboard.text).toContain("**Ready**");
    expect(clipboard.text).toContain("[Release notes](https://example.invalid/release)");
    expect(clipboard.rows).toEqual([headings, ["Ready", "Release notes"]]);
    expect(clipboard.html).toContain(`<strong>Ready</strong>`);
    expect(clipboard.html).toContain('href="https://example.invalid/release"');
    expect(clipboard.html).toContain(`/issues/${reference.key}`);
    expect(stored).toContain("Before the table, see");
    expect(stored).toContain("After the table.");
    expect(stored).toContain("**Ready**");
  });

  await test.step("copy a partial table range and a single header without sort controls", async () => {
    const headerReference = references[0];
    const rowReference = references[1];
    const headerAddress = `dispatch://${headerReference.key}`;
    const rowAddress = `dispatch://${rowReference.key}`;
    const shortComment = await createComment(issue.key, {
      body: tableMarkdown(
        ["Check", headerAddress],
        [
          ["Selected item", rowAddress],
          ["Outside the selection", "Later"],
        ]
      ),
    });
    const card = await openTableComment(page, issue.key, shortComment.id);
    const table = card.locator(POST_TABLE);
    const headerLink = `a[data-dispatch-ref="${headerAddress}"]`;
    const rowLink = `a[data-dispatch-ref="${rowAddress}"]`;
    await expectIssueReference(table.locator(headerLink), headerReference);
    await expectIssueReference(table.locator(rowLink), rowReference);
    const headerHref = new URL(`/issues/${headerReference.key}`, page.url()).href;
    const rowHref = new URL(`/issues/${rowReference.key}`, page.url()).href;
    const frameMarkup = /<(?:button|input)\b|\bdata-markdown-table-[\w-]+/u;

    const partial = await copyCommentSelection(page, table, {
      start: {
        offset: 1,
        selector: "th:first-child [data-markdown-table-header-text]",
        text: "Check",
      },
      end: { offset: 1, selector: rowLink, text: rowReference.key },
    });
    expect.soft(partial.html, "clipboard markup from the partial table").not.toMatch(frameMarkup);
    expect(partial.text.trim()).toMatch(/^heck\b/u);
    expect(partial.text).toContain("Selected item");
    expect(partial.text).toContain(rowAddress);
    expect(partial.text).not.toContain("Outside the selection");
    expect(partial.links).toEqual([headerHref, rowHref]);

    const heading = await copyCommentSelection(page, table.getByRole("columnheader").nth(1), {
      start: { offset: 1, selector: headerLink, text: headerReference.key },
    });
    expect.soft(heading.html, "clipboard markup from a single header").not.toMatch(frameMarkup);
    expect(heading.text.trim()).toBe(headerAddress);
    expect(heading.links).toEqual([headerHref]);

    const bodyRow = await copyCommentSelection(
      page,
      table.getByRole("row").filter({ hasText: "Outside the selection" })
    );
    expect(bodyRow.rows, "native clipboard table markup from a single body row").toEqual([
      ["Outside the selection", "Later"],
    ]);
  });

  await test.step("paste the seven selected rows", async () => {
    const card = await openTableComment(page, issue.key, comment.id);
    const table = card.locator(POST_TABLE);
    const frame = tableFrame(table);
    const values = shownColumn(table, 10);
    await expect(values).toHaveCount(30);
    await sortButton(table, "Mixed").click();
    const search = await openTableSearch(frame);
    await search.fill("middle");
    await columnFilter(table, "Team").click();
    await page.getByRole("option", { name: "Gamma, 8 rows", exact: true }).click();
    await page.keyboard.press("Escape");
    const kept = codes([18, 10, 20, 3, 8, 4, 19]);
    await expect(values).toHaveText(kept);
    await expect(frame.getByText("7 of 30 rows", { exact: true })).toBeVisible();
    const { clipboard, stored } = await expectCommentTablePaste(
      page,
      table,
      "Seven copied release checks",
      COMMENT_TABLE_HEADERS,
      9,
      kept
    );
    const worded = `[Zebra link](dispatch://${references[0].key})`;
    expect(clipboard.text).toContain("**9**");
    expect(clipboard.text).toContain(worded);
    expect(clipboard.html).toContain("<strong>9</strong>");
    expect(stored).toContain("**9**");
    expect(stored).toContain(worded);
  });

  await test.step("paste all 55 matching rows from the second page", async () => {
    const headings = ["Item", "Stage"];
    const body = Array.from({ length: 60 }, (_, index) => {
      const item = index + 1;
      return [String(item), item % 12 === 0 ? "Hold" : "Shipment"];
    });
    const longComment = await createComment(issue.key, { body: tableMarkdown(headings, body) });
    const card = await openTableComment(page, issue.key, longComment.id);
    const table = card.locator(POST_TABLE);
    const frame = tableFrame(table);
    const values = shownColumn(table, 1);
    const pager = frame.locator(PAGER);
    await expect(values).toHaveCount(50);
    const sort = sortButton(table, "Item");
    await sort.click();
    const header = table.getByRole("columnheader", { name: /^Item\b/ });
    await expect(header).toHaveAttribute("aria-sort", "ascending");
    await sort.click();
    await openTableSearch(frame);
    await columnFilter(table, "Stage").click();
    await page.getByRole("option", { name: "Shipment, 55 rows", exact: true }).click();
    await page.keyboard.press("Escape");
    await expect(header).toHaveAttribute("aria-sort", "descending");
    await expect(frame.getByText("55 of 60 rows", { exact: true })).toBeVisible();
    await expect(pager.getByText("Page 1 of 2", { exact: true })).toBeVisible();
    await expect(values).toHaveCount(50);
    await expect(values.first()).toHaveText("59");
    await pager.getByRole("button", { name: /Next/ }).click();
    await expect(pager.getByText("Page 2 of 2", { exact: true })).toBeVisible();
    await expect(values).toHaveText(["5", "4", "3", "2", "1"]);
    const kept = [
      ...Array.from({ length: 11 }, (_, index) => 59 - index),
      ...Array.from({ length: 11 }, (_, index) => 47 - index),
      ...Array.from({ length: 11 }, (_, index) => 35 - index),
      ...Array.from({ length: 11 }, (_, index) => 23 - index),
      ...Array.from({ length: 11 }, (_, index) => 11 - index),
    ].map(String);
    await expectCommentTablePaste(
      page,
      table,
      "Fifty-five copied release checks",
      headings,
      0,
      kept
    );
  });
});

function numberedTable(size: number): string {
  return tableMarkdown(
    ["Checkpoint", "Note"],
    Array.from({ length: size }, (_, index) => [`Checkpoint ${index + 1}`, "Ready"])
  );
}

function chooseTablePageSize(pager: Locator, size: 25 | 50 | 100 | "All") {
  return pickFromList(
    listTrigger(pager, "Rows per page"),
    size === "All" ? "All rows" : `${size} per page`
  );
}

async function savePeerComment(page: Page, card: Locator, id: string, body: string) {
  await card.getByRole("button", { name: "Edit", exact: true }).click();
  await card.getByRole("textbox", { name: "Edit comment", exact: true }).fill(body);
  const saved = page.waitForResponse(
    (response) =>
      response.request().method() === "PUT" &&
      response.url().endsWith(`/api/v2/comments/${id}/body`)
  );
  await card.getByRole("button", { name: "Save", exact: true }).click();
  expect((await saved).ok()).toBe(true);
}

// SLOW(>=2s): reads three paging boundaries and waits for a second reader's edit and a reload.
test("a comment table pages at fifty rows", async ({ browser, page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The checkpoint pages" });
  const boundaryTables = `${numberedTable(50)}\n\n${numberedTable(51)}`;
  const longTable = numberedTable(120);
  const body = `${boundaryTables}\n\n${longTable}`;
  const comment = await createComment(issue.key, { body }, { login: "bob" });
  const card = await openTableComment(page, issue.key, comment.id);
  const tables = card.locator(POST_TABLE);
  await expect(tables).toHaveCount(3);
  const [fifty, fiftyOne, long] = [tables.nth(0), tables.nth(1), tables.nth(2)];
  const fiftyOnePager = tableFrame(fiftyOne).locator(PAGER);
  const longPager = tableFrame(long).locator(PAGER);
  const values = shownColumn(long, 1);
  await expect(shownColumn(fifty, 1)).toHaveCount(50);
  await expect(tableFrame(fifty)).toBeVisible();
  await expect(tableFrame(fifty).locator(PAGER)).toHaveCount(0);
  await expect(shownColumn(fiftyOne, 1)).toHaveCount(50);
  await expect(fiftyOnePager.getByText("Page 1 of 2", { exact: true })).toBeVisible();
  await fiftyOnePager.getByRole("button", { name: /Next/ }).click();
  await expect(shownColumn(fiftyOne, 1)).toHaveText(["Checkpoint 51"]);
  await chooseTablePageSize(fiftyOnePager, "All");
  await expect(shownColumn(fiftyOne, 1)).toHaveCount(51);

  await expect(values).toHaveCount(50);
  await expect(longPager.getByText("Page 1 of 3", { exact: true })).toBeVisible();
  await chooseTablePageSize(longPager, 25);
  await expect(values).toHaveCount(25);
  await longPager.getByRole("button", { name: /Next/ }).click();
  await expect(values.first()).toHaveText("Checkpoint 26");
  await expect(values.last()).toHaveText("Checkpoint 50");
  await expect(longPager.getByText("Page 2 of 5", { exact: true })).toBeVisible();
  const oldTable = await long.elementHandle();
  await withPeer(browser, async (peer) => {
    const peerCard = await openTableComment(peer, issue.key, comment.id);
    const updated = longTable.replace("| Checkpoint 26 | Ready |", "| Checkpoint 26 | Reviewed |");
    const edit = `${boundaryTables}\n\n${updated}`;
    expect(edit).not.toBe(body);
    await savePeerComment(peer, peerCard, comment.id, edit);
    await expect(shownColumn(long, 2).first()).toHaveText("Reviewed");
  });
  expect(await oldTable.evaluate((element) => element.isConnected)).toBe(false);
  await expect(longPager.getByText("Page 2 of 5", { exact: true })).toBeVisible();
  await expect(listTrigger(longPager, "Rows per page")).toHaveText("25 per page");
  await expect(values).toHaveCount(25);
  await expect(values.first()).toHaveText("Checkpoint 26");

  await chooseTablePageSize(longPager, 100);
  await expect(values).toHaveCount(100);
  await expect(values.first()).toHaveText("Checkpoint 1");
  await chooseTablePageSize(longPager, "All");
  await expect(values).toHaveCount(120);
  await expect(values.last()).toHaveText("Checkpoint 120");
  await chooseTablePageSize(longPager, 50);
  await expect(values).toHaveCount(50);
  await chooseTablePageSize(longPager, 25);
  await longPager.getByRole("button", { name: /Next/ }).click();
  await expect(longPager.getByText("Page 2 of 5", { exact: true })).toBeVisible();

  await page.reload();
  await expandTableComment(page, comment.id);
  await expect(longPager.getByText("Page 1 of 3", { exact: true })).toBeVisible();
  await expect(values).toHaveCount(50);
  await expect(values.first()).toHaveText("Checkpoint 1");
  await expect(shownColumn(long, 2).nth(25)).toHaveText("Reviewed");
  const sort = sortButton(long, "Checkpoint");
  await sort.click();
  await expect(long.getByRole("columnheader", { name: /^Checkpoint\b/ })).toHaveAttribute(
    "aria-sort",
    "ascending"
  );
  await sort.click();
  await expect(values.first()).toHaveText("Checkpoint 120");
});

// SLOW(>=2s): remounts a live spec and waits for a cell edit to reach the saved Markdown.
test("a document table's page size choice takes no edits until it is 50 again", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: numberedTable(60),
    title: "Edit a paged checkpoint list",
  });
  await installEditorHandles(page);
  await page.goto(`/issues/${issue.key}/spec`);
  await expect(connectedDot(page)).toHaveText("connected");
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "true");
  const table = editor.locator("table");
  const pager = tableFrame(table).locator(PAGER);
  const values = shownColumn(table, 1);
  const notes = shownColumn(table, 2);
  const read = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  await expect(values).toHaveCount(50);
  const stored = await read();
  await chooseTablePageSize(pager, 25);
  await expect(values).toHaveCount(25);
  const before = (await editorDocument(editor)).markdown;
  const sourceNote = table
    .locator("tbody[data-markdown-table-content] > tr > td:nth-child(2)")
    .first();
  await expect(sourceNote).toBeHidden();
  await placeCaret(page, "after", "Ready", sourceNote);
  const { caret, proposed, unchanged } = await sourceNote.evaluate((cell) => {
    const editor = cell.closest(".ProseMirror");
    const handle = editor === null ? undefined : window.__dispatchEditorHandles?.get(editor);
    const text = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT).nextNode();
    if (handle === undefined || text?.nodeValue !== "Ready") {
      throw new Error("The editor has no source text for Checkpoint 1's note");
    }
    const { view } = handle;
    const at = view.posAtDOM(text, text.nodeValue.length);
    const { doc, selection, tr } = view.state;
    if (selection.toJSON().type !== "text") throw new Error("The editor has no text caret");
    const TextSelection = selection.constructor as unknown as {
      create(target: typeof doc, anchor: number): typeof selection;
    };
    view.dispatch(tr.setSelection(TextSelection.create(doc, at)));
    const transaction = view.state.tr.insertText(" blocked");
    const proposed = transaction.doc.textBetween(at, at + " blocked".length);
    view.dispatch(transaction);
    return {
      caret: { empty: true, from: at, to: at },
      proposed,
      unchanged: view.state.doc.eq(doc),
    };
  });
  expect({ proposed, unchanged }).toEqual({ proposed: " blocked", unchanged: true });
  expect((await editorDocument(editor)).selection).toEqual(caret);
  await page.keyboard.type(" blocked");
  expect((await editorDocument(editor)).markdown).toBe(before);
  expect(await read()).toBe(stored);
  await expect(notes.first()).toHaveText("Ready");

  const originalEditor = await editor.elementHandle();
  await openFromSidebar(page, "Inbox");
  await expect(editor).toHaveCount(0);
  await page.goBack();
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(editor).toBeVisible();
  expect(await originalEditor.evaluate((element) => element.isConnected)).toBe(false);
  await expect(values).toHaveCount(25);
  await expect(pager.getByText("Page 1 of 3", { exact: true })).toBeVisible();
  await expect(listTrigger(pager, "Rows per page")).toHaveText("25 per page");
  await chooseTablePageSize(pager, 50);
  await expect(values).toHaveCount(50);
  await expect(pager.getByText("Page 1 of 2", { exact: true })).toBeVisible();
  await expect(values.first()).toHaveText("Checkpoint 1");
  await placeCaret(page, "after", "Ready", notes.first());
  await page.keyboard.type(" to ship");
  await expect.poll(read).toContain("Ready to ship");
  const saved = engineTables(await read());
  expect(saved[0]).toHaveLength(61);
  expect(saved[0][1]).toEqual(["Checkpoint 1", "Ready to ship"]);
  expect(saved[0].flat().join(" ")).not.toContain("blocked");
});

// SLOW(>=2s): waits for the author's edit on a second connection while the first reader searches.
test("a table keeps its state through repaint and reload @phone", async ({ browser, page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Two tables in one comment" });
  const siblingOrder = [
    "Zebra",
    "Apple",
    ...Array.from({ length: 180 }, (_, index) => `Sibling ${index + 1}`),
  ];
  const sibling = tableMarkdown(
    ["Item", "Note"],
    siblingOrder.map((item) => [item, "fruit"])
  );
  const siblingFirstPage = siblingOrder.slice(0, 50);
  const body = `${source}\n${sibling}`;
  const comment = await createComment(issue.key, { body }, { login: "bob" });
  const card = await openTableComment(page, issue.key, comment.id);
  const tables = card.locator(POST_TABLE);
  await expect(tables).toHaveCount(2);
  const first = tables.nth(0);
  const second = tables.nth(1);
  const frame = tableFrame(first);
  const values = shownColumn(first, 1);
  const siblingValues = shownColumn(second, 1);
  await expect(values).toHaveText(sourceOrder);
  await expect(siblingValues).toHaveText(siblingFirstPage);
  const header = first.getByRole("columnheader", { name: /^Item\b/ });
  const siblingHeader = second.getByRole("columnheader", { name: /^Item\b/ });
  const naturalWidth = await settledValue("the first comment table's width", () =>
    headerWidth(header)
  );
  const siblingWidth = await headerWidth(siblingHeader);
  await dragResizeEdge(header, 80, "mouse");
  await expectWidth(header, naturalWidth + 80, "the resized post column");
  await expectWidth(siblingHeader, siblingWidth, "the second table did not resize");

  const sort = sortButton(first, "Item");
  await sort.click();
  await expect(values).toHaveText(["9", "10", "apple", "Banana", "item-998", "item-1075", ""]);
  await expect(
    siblingValues,
    "sorting the first table leaves the second in source order"
  ).toHaveText(siblingFirstPage);
  await expect(second.locator("th[aria-sort]")).toHaveCount(0);
  const search = await openTableSearch(frame);
  await search.fill("a");
  await columnFilter(first, "Note").click();
  await page.getByRole("option", { name: "fruit, 2 rows", exact: true }).click();
  await page.keyboard.press("Escape");
  const chip = frame.getByRole("button", { name: "Remove Note: fruit filter", exact: true });
  await expect(chip).toBeVisible();
  await expect(values).toHaveText(["apple", "Banana"]);
  await search.focus();
  await search.evaluate((input) => (input as HTMLInputElement).setSelectionRange(0, 0));
  await expect(search).toBeFocused();
  const originalSearch = await search.elementHandle();
  const originalTable = await first.elementHandle();
  const focusedSearch = { caret: [0, 0], focused: true, sameInput: true };
  const searchState = (afterTwoFrames = false) =>
    search.evaluate(
      async (element, { original, afterTwoFrames }) => {
        if (afterTwoFrames) {
          const { promise, resolve } = Promise.withResolvers<void>();
          requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
          await promise;
        }
        const input = element as HTMLInputElement;
        return {
          caret: [input.selectionStart, input.selectionEnd],
          focused: input.ownerDocument.activeElement === input,
          sameInput: input === original,
        };
      },
      { original: originalSearch, afterTwoFrames }
    );

  await withPeer(browser, async (peer) => {
    const peerCard = await openTableComment(peer, issue.key, comment.id);
    await peerCard.getByRole("button", { name: "Edit", exact: true }).click();
    await peerCard
      .getByRole("textbox", { name: "Edit comment", exact: true })
      .fill(body.replace("| apple | fruit |", "| apricot | fruit |"));
    await search.focus();
    await search.evaluate((input) => (input as HTMLInputElement).setSelectionRange(0, 0));
    expect(await searchState(), "reader's search immediately before Save").toEqual(focusedSearch);
    const saved = peer.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        response.url().endsWith(`/api/v2/comments/${comment.id}/body`)
    );
    await peerCard.getByRole("button", { name: "Save", exact: true }).click();
    expect((await saved).ok()).toBe(true);
    await expect(values).toHaveText(["apricot", "Banana"]);
  });
  expect(await originalTable.evaluate((element) => element.isConnected)).toBe(false);
  await expectWidth(header, naturalWidth + 80, "the repainted table restores the width");
  await expectWidth(siblingHeader, siblingWidth, "the other table keeps its own width");
  await expect(search).toHaveValue("a");
  await expect(search).toBeFocused();
  expect(await searchState(), "reader's search after repaint").toEqual(focusedSearch);
  expect(await search.evaluate((element, original) => element === original, originalSearch)).toBe(
    true
  );
  expect(await searchState(true), "reader's search after two animation frames").toEqual(
    focusedSearch
  );
  await expect(chip).toBeVisible();
  await expect(first.getByRole("columnheader", { name: /^Item\b/ })).toHaveAttribute(
    "aria-sort",
    "ascending"
  );
  await expect(siblingValues).toHaveText(siblingFirstPage);
  await page.keyboard.press("End");
  await page.keyboard.type("p");
  await expect(search).toHaveValue("ap");
  await expect(values).toHaveText(["apricot"]);

  await page.reload();
  await expandTableComment(page, comment.id);
  await expect(values).toHaveText(["10", "item-1075", "", "Banana", "9", "item-998", "apricot"]);
  await expectWidth(header, naturalWidth, "a page reload clears the post width");
  await expect(siblingValues).toHaveText(siblingFirstPage);
  await expect(search).toHaveCount(0);
  await expect(chip).toHaveCount(0);
  await expect(tables.locator("th[aria-sort]")).toHaveCount(0);
});

// SLOW(>=2s): waits for a second reader's comment edit to replace the painted table.
test("a comment table keeps its state with only a width through repaint", async ({
  browser,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Keep a comment column width" });
  const comment = await createComment(issue.key, { body: source }, { login: "bob" });
  const card = await openTableComment(page, issue.key, comment.id);
  const table = card.locator(POST_TABLE);
  const values = shownColumn(table, 1);
  await expect(values).toHaveText(sourceOrder);
  const originalTable = await table.elementHandle();
  const header = table.getByRole("columnheader", { name: /^Item\b/ });
  const naturalWidth = await settledValue("the original column width", () => headerWidth(header));
  await dragResizeEdge(header, 80, "mouse");
  await expectWidth(header, naturalWidth + 80, "the column widened before the repaint");
  await withPeer(browser, async (peer) => {
    const peerCard = await openTableComment(peer, issue.key, comment.id);
    const body = source.replace("| apple | fruit |", "| apricot | fruit |");
    await savePeerComment(peer, peerCard, comment.id, body);
    await expect(values.last()).toHaveText("apricot");
  });
  expect(await originalTable.evaluate((element) => element.isConnected)).toBe(false);
  await expectWidth(header, naturalWidth + 80, "the repainted post restores a width on its own");
  await expect(table.locator("th[aria-sort]")).toHaveCount(0);
  await expect(tableSearch(tableFrame(table))).toHaveCount(0);
});
