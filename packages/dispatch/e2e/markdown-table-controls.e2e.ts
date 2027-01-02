/** @stack real Two independently signed-in readers open the same stored document. */
import { mkdir } from "node:fs/promises";
import {
  createComment,
  createIssue,
  createProject,
  editArtifact,
  getArtifact,
  getArtifactText,
  patchIssue,
} from "./api";
import { runDispatch } from "./dispatch-cli";
import { withPeer } from "./document-pages";
import {
  connectedDot,
  documentEditor,
  editorDocument,
  installEditorHandles,
  openFromSidebar,
  openSpec,
  placeCaret,
  placeCaretAtEnd,
} from "./editor";
import { expectIssuePageDrawn, focusRow, READER, rowWords } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { expectLayout, readTable } from "./markdown-table-layout";
import { tableIn, visitBlockPlaces } from "./markdown-table-places";
import { engineTables } from "./read-back";
import { expandedComment } from "./reference-surfaces";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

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
  expect(engineTables(clipboard.text)[0]?.map((row) => row[0])).toEqual(["Item", ...order]);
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
  await expect(search).toHaveValue("a");
  await expect(chip).toBeVisible();
  await expect(values).toHaveText(["Banana", "apple"]);
  await chip.click();
  await expect(values).toHaveText(["item-1075", "item-998", "Banana", "apple"]);

  await page.reload();
  await expect(values).toHaveText(sourceOrder);
  await expect(search).toHaveCount(0);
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

const PLACE_VIEWPORT = { width: 1280, height: 900 };
const TABLE_SCROLL = "[data-markdown-table-scroll]";
const TABLE_SCROLL_NAME = "Table, scrolls sideways";

function markdownTable(headings: readonly string[], rows: readonly (readonly string[])[]): string {
  return [headings, headings.map(() => "---"), ...rows]
    .map((cells) => `|${cells.join("|")}|`)
    .join("\n");
}

function placeTable(citation?: string): string {
  const words = "Check the cache before opening the gate for traffic today ".repeat(6).trim();
  return markdownTable(
    ["Name", "Words", "Stage", "Note"],
    [
      ["Delta", citation === undefined ? words : `dispatch://${citation}`, "d", "1"],
      ["Charlie", "cobalt", "c", "2"],
      ["Foxtrot", "logs", "f", "3"],
      ["Alpha", "cobalt", "a", "4"],
      ["Echo", "cache", "e", "5"],
      ["Bravo", "build", "b", "6"],
    ]
  );
}

function tableFrame(table: Locator): Locator {
  return table.locator("xpath=ancestor::*[@data-markdown-table-frame][1]");
}

async function expectPlaceControls(place: string, table: Locator): Promise<void> {
  await expect(table, `${place}: the fixture table is visible`).toBeVisible();
  const frame = tableFrame(table);
  const framed = await frame.count();
  expect.soft(framed, `${place}: the table has its own frame`).toBe(1);
  if (framed !== 1) return;

  const bar = frame.locator("[data-markdown-table-bar]");
  await expect(frame.locator(TABLE_SCROLL), `${place}: the frame wraps a scroll box`).toBeVisible();
  const reading = await readTable(place, table);
  const layout = expectLayout(place, reading);
  if (place === "new issue page's editor box" || place === "agent-turn-text") {
    expect(layout, `${place}: the long column uses the frame's remaining width`).toBe("frame");
    const words = reading.columns[1];
    if (words === undefined) throw new Error(`${place}: the Words column is missing`);
    expect(
      words.content,
      `${place}: the Words column's content is wider than 24em`
    ).toBeGreaterThan(words.em24);
  }
  await expect(bar.getByText("6 rows", { exact: true }), `${place}: count at rest`).toBeVisible();

  const values = table.locator("tr:visible > td:first-child");
  await expect(values, `${place}: the fixture starts in source order`).toHaveText([
    "Delta",
    "Charlie",
    "Foxtrot",
    "Alpha",
    "Echo",
    "Bravo",
  ]);
  const name = table.getByRole("columnheader", { name: /^Name\b/u });
  await name.getByRole("button", { exact: true, name: "Sort by Name" }).click();
  await expect(values, `${place}: one press sorts by Name`).toHaveText([
    "Alpha",
    "Bravo",
    "Charlie",
    "Delta",
    "Echo",
    "Foxtrot",
  ]);
  await frame.getByRole("button", { exact: true, name: "Search and filter" }).click();
  await frame.getByRole("searchbox", { name: "Search this table" }).fill("cobalt");
  await expect(values, `${place}: search keeps the two matching rows in order`).toHaveText([
    "Alpha",
    "Charlie",
  ]);
  await expect(bar, `${place}: the frame counts the two matches`).toContainText("2 of 6 rows");
  await frame.getByRole("button", { exact: true, name: "Close" }).click();
  await expect(
    bar.getByText("6 rows", { exact: true }),
    `${place}: closing search restores the full count`
  ).toBeVisible();

  const grip = name.locator("[data-markdown-table-resize]");
  const grips = await grip.count();
  expect.soft(grips, `${place}: the Name column has a resize grip`).toBe(1);
  if (grips !== 1) return;

  await grip.scrollIntoViewIfNeeded();
  const box = await grip.boundingBox();
  if (box === null) throw new Error(`${place}: the resize grip has no laid-out bounds`);
  const before = await name.evaluate((cell) => cell.getBoundingClientRect().width);
  const { mouse } = table.page();
  const x = box.x + box.width / 2;
  const y = box.y + box.height / 2;
  await mouse.move(x, y);
  await mouse.down();
  await mouse.move(x + 80, y, { steps: 10 });
  await mouse.up();
  await expect
    .poll(
      async () =>
        Math.abs((await name.evaluate((cell) => cell.getBoundingClientRect().width)) - before - 80),
      { message: `${place}: an 80 px drag widens Name by 80 px` }
    )
    .toBeLessThanOrEqual(2);
}

// SLOW(>=2s): opens real records in every editor mount and drives the table controls.
test("each place draws the frame: editors", async ({ browser, page }, info) => {
  test.setTimeout(90_000);
  await page.setViewportSize(PLACE_VIEWPORT);
  await visitBlockPlaces(
    browser,
    page,
    info.project.name,
    "editors",
    placeTable,
    async (place, scope, mount, stored) => {
      if (stored === undefined) throw new Error(`${place}: the editor has no stored source reader`);
      const before = await stored();
      expect(before, `${place}: the stored source has the fixture table`).toContain("cobalt");
      await expectPlaceControls(place, tableIn(scope, mount));
      expect(await stored(), `${place}: the controls leave the stored Markdown unchanged`).toBe(
        before
      );
    },
    { everyMount: true }
  );
});

// SLOW(>=2s): opens each registered block post and its alternate mounts on the real stack.
test("each place draws the frame: posts", async ({ browser, page }, info) => {
  test.setTimeout(180_000);
  await page.setViewportSize(PLACE_VIEWPORT);
  await visitBlockPlaces(
    browser,
    page,
    info.project.name,
    "posts",
    placeTable,
    (place, scope, mount) => expectPlaceControls(place, tableIn(scope, mount)),
    { everyMount: true }
  );
});

const KEYBOARD_HEADERS = Array.from({ length: 12 }, (_, index) => `Check ${index + 1}`);
const KEYBOARD_LEAD = "[Before table](https://example.invalid/before-table)";
const KEYBOARD_TABLE = markdownTable(KEYBOARD_HEADERS, [
  KEYBOARD_HEADERS.map(() => "Prepare the shipment and record the observations. ".repeat(6).trim()),
  KEYBOARD_HEADERS.map(() => "One short row"),
]);

async function openAndCloseSearchByTab(table: Locator): Promise<void> {
  const frame = tableFrame(table);
  const { keyboard } = table.page();
  await keyboard.press("Tab");
  const columns = frame.getByRole("button", { exact: true, name: "Columns" });
  await expect(columns, "Tab from the text before the table reaches Columns").toBeFocused();
  await keyboard.press("Enter");
  const menu = table.page().getByRole("dialog", { exact: true, name: "Columns" });
  await expect(menu).toBeVisible();
  await keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  await expect(columns).toBeFocused();
  await keyboard.press("Tab");
  const trigger = frame.getByRole("button", { exact: true, name: "Search and filter" });
  await expect(trigger).toBeFocused();
  await keyboard.press("Space");
  const search = frame.getByRole("searchbox", { name: "Search this table" });
  await expect(search).toBeFocused();
  await keyboard.type("shipment");
  await expect(table.locator("tr:visible:has(> td)")).toHaveCount(1);
  for (const name of ["Clear", "Columns", "Close"]) {
    await keyboard.press("Tab");
    await expect(frame.getByRole("button", { exact: true, name })).toBeFocused();
  }
  await keyboard.press("Enter");
  await expect(trigger).toBeFocused();
}

// SLOW(>=2s): opens a stored comment and walks its real tab stops.
test("keyboard reaches search, sort and the scrolling table in a comment", async ({ page }) => {
  await page.setViewportSize(PLACE_VIEWPORT);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Keyboard table in a comment" });
  const comment = await createComment(issue.key, { body: `${KEYBOARD_LEAD}\n\n${KEYBOARD_TABLE}` });
  await page.goto(`/issues/${issue.key}/conversation`);
  const scope = await expandedComment(page, comment.id);
  const table = tableIn(scope, "post");
  await expect(table, "the stored comment opens with its table").toBeVisible();
  const frame = tableFrame(table);
  await expect(frame, "the comment table has a frame").toBeVisible();
  const scroller = frame.locator(TABLE_SCROLL);
  await expect(scroller).toHaveAccessibleName(TABLE_SCROLL_NAME);
  await expect(scroller).toHaveAttribute("tabindex", "0");
  const lead = scope.getByRole("link", { exact: true, name: "Before table" });
  await lead.focus();
  await expect(lead).toBeFocused();
  await openAndCloseSearchByTab(table);
  await page.keyboard.press("Tab");
  await expect(scroller).toBeFocused();
  await page.keyboard.press("ArrowRight");
  await expect.poll(() => scroller.evaluate((element) => element.scrollLeft)).toBeGreaterThan(0);
  for (const heading of KEYBOARD_HEADERS) {
    await page.keyboard.press("Tab");
    await expect(
      frame.getByRole("button", { exact: true, name: `Sort by ${heading}` })
    ).toBeFocused();
  }
  await page.keyboard.press("Enter");
  await expect(table.getByRole("columnheader", { name: /^Check 12\b/u })).toHaveAttribute(
    "aria-sort",
    "ascending"
  );
});

// SLOW(>=2s): opens the new issue outline and moves between a link and its table controls.
test("keyboard reaches table controls and search in a new issue row", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Keyboard table in an issue row",
  });
  const comment = await createComment(issue.key, { body: `${KEYBOARD_LEAD}\n\n${KEYBOARD_TABLE}` });
  const context = await asUser(browser, READER, { viewport: PLACE_VIEWPORT });
  try {
    await withIssuePage(context, READER);
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await expectIssuePageDrawn(page);
    const row = await focusRow(page, comment.id);
    const words = rowWords(row);
    const table = tableIn(words, "post");
    await expect(table, "the opened issue row draws its table").toBeVisible();
    const lead = words.getByRole("link", { exact: true, name: "Before table" });
    const frame = tableFrame(table);
    await expect(frame, "the issue row draws the table frame").toBeVisible();
    const stopBound = (await row.locator("a[href], button, input, summary").count()) + 1;
    for (let press = 0; press < stopBound; press += 1) {
      await page.keyboard.press("f");
      if (await lead.evaluate((element) => element === document.activeElement)) break;
    }
    await expect(lead, "the f key reaches the preceding link").toBeFocused();
    await page.keyboard.press("f");
    await expect(frame.getByRole("button", { exact: true, name: "Columns" })).toBeFocused();
    await page.keyboard.press("f");
    const trigger = frame.getByRole("button", { exact: true, name: "Search and filter" });
    await expect(trigger).toBeFocused();
    await page.keyboard.press("Enter");
    const search = frame.getByRole("searchbox", { name: "Search this table" });
    await expect(search).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(row).toBeFocused();
    const focused = page.locator(":focus");
    const stops: string[] = [];
    const openStopBound = (await row.locator("a[href], button, input, summary").count()) + 1;
    for (let press = 0; press < openStopBound; press += 1) {
      await page.keyboard.press("f");
      stops.push((await focused.getAttribute("aria-label")) ?? (await focused.innerText()));
      if (await search.evaluate((element) => element === document.activeElement)) break;
    }
    await expect(search, `the f key reaches search; stops: ${stops.join(", ")}`).toBeFocused();
    expect(stops, "the f key reaches a header sort").toContain("Sort by Check 1");
    expect(stops, "the f key reaches a header filter before wrapping to search").toContain(
      "Filter Check 1"
    );
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): opens a live editor and drives its table with Tab and arrow keys.
test("keyboard reaches live editor table controls and moves the caret to the last column", async ({
  page,
}) => {
  await page.setViewportSize(PLACE_VIEWPORT);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${KEYBOARD_LEAD}\n\n${KEYBOARD_TABLE}`,
    title: "Keyboard caret in a live document",
  });
  await openSpec(page, issue.key, "Before table");
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "true");
  const table = editor.locator("table");
  const scroller = tableFrame(table).locator(TABLE_SCROLL);
  await expect
    .poll(() => scroller.evaluate((box) => box.scrollWidth - box.clientWidth))
    .toBeGreaterThan(0);

  const first = table.getByRole("columnheader", { name: /^Check 1\b/u });
  const last = table.getByRole("columnheader", { name: /^Check 12\b/u });
  const containsCaret = (cell: Locator) =>
    cell.evaluate((element) => {
      const selection = document.getSelection();
      return selection?.isCollapsed === true && element.contains(selection.anchorNode);
    });
  await placeCaret(page, "before", "Check 1", first.locator("[data-markdown-table-header-text]"));
  await expect.poll(() => containsCaret(first)).toBe(true);
  await expect.poll(() => scroller.evaluate((box) => box.scrollLeft)).toBe(0);
  await expect
    .poll(
      async () => {
        await page.keyboard.press("ArrowRight");
        return containsCaret(last);
      },
      { intervals: [20], message: "the Right arrow reaches the last column", timeout: 15_000 }
    )
    .toBe(true);
  await expect
    .poll(
      () =>
        scroller.evaluate((box) => {
          const selection = document.getSelection();
          const caret = selection?.rangeCount
            ? selection.getRangeAt(0).getBoundingClientRect()
            : null;
          if (caret === null || box.scrollLeft === 0) return false;
          const bounds = box.getBoundingClientRect();
          return caret.left >= bounds.left - 1 && caret.right <= bounds.right + 1;
        }),
      { message: "the scroll box brings the caret into view" }
    )
    .toBe(true);
  await expect(editor).toBeFocused();
  await expect(scroller).not.toHaveAttribute("tabindex");

  await placeCaret(page, "before", "Before table");
  await expect(editor).toBeFocused();
  await openAndCloseSearchByTab(table);
  await page.keyboard.press("Tab");
  await expect(table.getByRole("button", { exact: true, name: "Sort by Check 1" })).toBeFocused();
});
