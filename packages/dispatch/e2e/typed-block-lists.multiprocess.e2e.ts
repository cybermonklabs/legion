/** A requirement, a check, a plan task and a reading hold a list and other blocks inside them on
 *  two processes of this build: such a block a store holds survives the editor's typing beside it
 *  and inside it, and a page holding the largest such document records its heap.
 *
 *  @stack real two Dispatch processes of this build over one Postgres, each process's room and
 *  store read at its own port */
import { createIssue, createProject } from "./api";
import {
  answerAndAddReadings,
  corpusMarkdown,
  largestCorpusFile,
  withoutAskReadings,
} from "./content-shapes-corpus";
import { contextOn, routedPage } from "./document-checks";
import { connectedDot, documentEditor, mountedEditorHandle, placeCaret } from "./editor";
import type { DispatchProcess } from "./harness-processes";
import { liveHeapBytes } from "./live-views";
import { readTree, type TreeNode, treeText, yjsStateOn } from "./process-hooks";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";

const PROJECT = "LISTS";

/** The four types whose content may go past their paragraph-only base rule. */
const CONTENT_SHAPE_TYPES = ["requirement", "check", "plan_task", "reading"];

/** The id of the corpus's list-bearing requirement (`corpusMarkdown`'s paragraph-then-list),
 *  which the editor row seeds. */
const WIDENED_ID = "r-paragraph-then-list";

/** Each block of `tree` of the four types that holds a child other than a paragraph, as
 *  `type#blockId`. */
function widenedIn(tree: readonly TreeNode[]): string[] {
  const found: string[] = [];
  const walk = (nodes: readonly TreeNode[]) => {
    for (const node of nodes) {
      if (!("name" in node)) continue;
      if (
        CONTENT_SHAPE_TYPES.includes(node.name) &&
        node.children.some((child) => !("name" in child) || child.name !== "paragraph")
      ) {
        found.push(`${node.name}#${String(node.attrs.blockId)}`);
      }
      walk(node.children);
    }
  };
  walk(tree);
  return found;
}

/** The element of `tree` whose block id is `id`. */
function blockOf(tree: readonly TreeNode[], id: string): TreeNode | undefined {
  for (const node of tree) {
    if (!("name" in node)) continue;
    if (node.attrs.blockId === id) return node;
    const inside = blockOf(node.children, id);
    if (inside !== undefined) return inside;
  }
  return undefined;
}

/** The text of `node` and every node under it, in document order. */
function textOf(node: TreeNode): string {
  if (!("name" in node)) {
    return node.text.map(({ insert }) => (typeof insert === "string" ? insert : "")).join("");
  }
  return node.children.map(textOf).join("");
}

/** The text of each list item of `node`, in document order. */
function itemTexts(node: TreeNode): string[] {
  if (!("name" in node)) return [];
  if (node.name === "list_item") return [textOf(node)];
  return node.children.flatMap(itemTexts);
}

/** `node`'s element names, in document order, with no text: its structure. */
function shapeOf(node: TreeNode): unknown {
  return "name" in node ? [node.name, node.children.map(shapeOf)] : "text";
}

/** What each process holds of document `id`: its live room, where it has one, and a fresh load of
 *  the stored history, each read as a tree. */
async function heldOn(
  id: string
): Promise<{ readonly where: string; readonly tree: readonly TreeNode[] }[]> {
  const held: { where: string; tree: TreeNode[] }[] = [];
  for (const target of ["a", "b"] as const satisfies readonly DispatchProcess[]) {
    const { live, stored } = await yjsStateOn(target, id);
    if (stored === null)
      throw new Error(`Dispatch ${target.toUpperCase()} loads no history of ${id}`);
    held.push({
      tree: readTree(stored).tree,
      where: `the store, loaded by ${target.toUpperCase()}`,
    });
    if (live !== null) {
      held.push({ tree: readTree(live).tree, where: `${target.toUpperCase()}'s room` });
    }
  }
  return held;
}

/** The text of document `id` in a fresh load of its stored history on Dispatch `target`. */
async function storedText(target: DispatchProcess, id: string): Promise<string> {
  const { stored } = await yjsStateOn(target, id);
  return stored === null ? "" : treeText(stored);
}

/** Every widened block of the page's mounted editor, as `widenedIn` names them. */
function widenedInEditor(page: Page): Promise<string[]> {
  return documentEditor(page).evaluate((dom, types) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the page's document editor has no handle");
    const found: string[] = [];
    handle.view.state.doc.descendants((node) => {
      let other = false;
      node.forEach((child) => {
        if (child.type.name !== "paragraph") other = true;
      });
      if (types.includes(node.type.name) && other) {
        found.push(`${node.type.name}#${String(node.attrs.blockId)}`);
      }
    });
    return found;
  }, CONTENT_SHAPE_TYPES);
}

/** Opens issue `issueKey`'s spec as alice on Dispatch `target`, and waits until its editor shows
 *  `text`, is connected, admitted writable and mounted. */
async function openOn(
  browser: Browser,
  target: DispatchProcess,
  issueKey: string,
  text: string
): Promise<{ readonly context: BrowserContext; readonly page: Page }> {
  const context = await contextOn(browser, target);
  const { page } = await routedPage(context);
  await page.goto(`/issues/${issueKey}/spec`);
  await expect(documentEditor(page)).toContainText(text);
  await expect(connectedDot(page)).toHaveText("connected");
  // The fleet admits read-only a page that creates more than every live process reads and
  // creates (`schemaFleet.admits`, docs/schema_admission.go), and such a page takes no keys.
  await expect(documentEditor(page), "the page is admitted writable").toHaveAttribute(
    "contenteditable",
    "true"
  );
  await mountedEditorHandle(page);
  return { context, page };
}

/** The editor row's seed: enough paragraphs that the widened requirement stands below the first
 *  screen, the requirement, and a paragraph after it. */
function widenedSeed(requirement: string): string {
  const lead = Array.from(
    { length: 40 },
    (_, index) =>
      `Lead paragraph ${index + 1} of the page, which keeps the block below the first screen.`
  );
  return [...lead, requirement.trim(), "A neighbouring paragraph after the widened block."].join(
    "\n\n"
  );
}

// SLOW(>=2s): two processes and a seeded list-bearing document
test("a seeded widened block survives the reader editor", async ({ browser }) => {
  test.setTimeout(240_000);
  const requirement = corpusMarkdown("requirement", "paragraph-then-list");
  await createProject({ key: PROJECT, name: "Typed block lists" });
  const issue = await createIssue({
    project: PROJECT,
    spec: widenedSeed(requirement),
    title: "A seeded widened block",
  });
  const id = issue.primary_artifact_id;

  const blockBefore = async (target: DispatchProcess) => {
    const { stored } = await yjsStateOn(target, id);
    return stored === null ? undefined : blockOf(readTree(stored).tree, WIDENED_ID);
  };
  const before = await blockBefore("a");
  expect(before, "the store holds the seeded widened requirement").toBeDefined();
  if (before === undefined) return;

  const { context, page } = await openOn(browser, "b", issue.key, "Lead paragraph 1 of the page");
  try {
    const block = documentEditor(page).locator(
      `[data-proof-block-type="requirement"][data-block-id="${WIDENED_ID}"]`
    );
    await expect(block, "the widened block stands below the first screen").not.toBeInViewport();
    await block.scrollIntoViewIfNeeded();
    await expect(block.locator("li"), "the block is drawn typed, with its list").toHaveCount(
      itemTexts(before).length
    );
    for (const item of itemTexts(before)) await expect(block).toContainText(item);

    await test.step("an edit in a neighbouring paragraph", async () => {
      await placeCaret(page, "after", "A neighbouring paragraph after the widened block.");
      await page.keyboard.type(" Neighbour edit.");
      for (const target of ["a", "b"] as const) {
        await expect
          .poll(() => storedText(target, id), { timeout: 30_000 })
          .toContain("Neighbour edit.");
        expect(
          JSON.stringify(await blockBefore(target)),
          `the widened block's stored tree, read on ${target.toUpperCase()}, after the neighbour's edit`
        ).toBe(JSON.stringify(before));
      }
    });

    const items = itemTexts(before);
    const last = items.at(-1) ?? "";
    await test.step("typing inside an item", async () => {
      await placeCaret(page, "after", last.trim());
      await page.keyboard.type(" typed-in-item");
      const want = [...items.slice(0, -1), `${last} typed-in-item`];
      for (const target of ["a", "b"] as const) {
        await expect
          .poll(
            async () => {
              const after = await blockBefore(target);
              return after === undefined ? undefined : itemTexts(after);
            },
            { timeout: 30_000 }
          )
          .toEqual(want);
        const after = await blockBefore(target);
        expect(after && shapeOf(after), "the block keeps its structure").toEqual(shapeOf(before));
      }
    });
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two processes and a seeded list-bearing document
test("a page holding the largest corpus file records its heap", async ({ browser }, testInfo) => {
  test.setTimeout(240_000);
  const { markdown, name } = largestCorpusFile();
  await createProject({ key: PROJECT, name: "Typed block lists" });
  const seed = withoutAskReadings(markdown);
  const issue = await createIssue({
    project: PROJECT,
    spec: seed.markdown,
    title: "The largest corpus file",
  });
  await answerAndAddReadings(issue.key, issue.primary_artifact_id, seed.readings);
  const prose = markdown
    .split("\n")
    .filter((line) => line.trim() !== "" && !line.startsWith(":::") && !line.startsWith("```"));
  const first = prose[0] ?? "";
  // The last line's words as the editor shows them, past any quote and list markers.
  const last = (prose.at(-1) ?? "").replace(/^(>\s*)*([-*+]\s+|\d+\.\s+)?/u, "");
  const { context, page } = await openOn(browser, "b", issue.key, first);
  try {
    // Every write of the file was answered before the page opened, so one read of the store is
    // what it holds while the page loads.
    const [stored] = await heldOn(issue.primary_artifact_id);
    const widened = widenedIn(stored?.tree ?? []);
    expect(widened, "the file holds a block with a list").not.toEqual([]);
    await expect(documentEditor(page), "the editor holds the file's last line").toContainText(last);
    await expect
      .poll(() => widenedInEditor(page), { message: "the editor holds every block with a list" })
      .toEqual(widened);
    const heap = await liveHeapBytes(page);
    testInfo.annotations.push({
      description: JSON.stringify({ file: name, heapBytes: heap }),
      type: "heap of a page holding the largest corpus file",
    });
    expect(heap, "Chromium reports the page's heap").toBeGreaterThan(0);
  } finally {
    await context.close();
  }
});
