/** A requirement, a check, a plan task and a reading read a list and other blocks inside them and
 *  this release creates none: a page of this build, served beside a process of main, adds no list
 *  to any of them however the person types, pastes or retypes, a block a store holds that way
 *  survives the reader editor's typing and every edit it declines, a shared Undo of the page's own
 *  insertion keeps the list another process wrote inside it, and a page holding the largest such
 *  document records its heap.
 *
 *  @stack real two Dispatch processes over one Postgres, the first a build of main where a row
 *  starts one or a process that creates what this build stages where a row restarts it so, each
 *  process's room and store read at its own port, and a schema change the store announces to both */
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { declinedEditWords } from "../web/src/features/doc/declined-edit-words";
import { baseUrl, createIssue, createProject, editArtifact } from "./api";
import {
  builtSchemaVersion,
  makeContentCapabilityCreatable,
  restoreContentCapability,
  servedContentCapability,
  shippedContentShape,
} from "./block-schema";
import {
  answerAndAddReadings,
  corpusMarkdown,
  largestCorpusFile,
  withoutAskReadings,
} from "./content-shapes-corpus";
import { contextOn, routedPage, servingCommits } from "./document-checks";
import { insertMenu } from "./document-pages";
import {
  connectedDot,
  type DocumentTransport,
  documentEditor,
  mountedEditorHandle,
  paste,
  placeCaret,
} from "./editor";
import type { DispatchProcess } from "./harness-processes";
import { liveHeapBytes } from "./live-views";
import { restoreProcesses, startProcess } from "./process-control";
import { processRequest, readTree, type TreeNode, treeText, yjsStateOn } from "./process-hooks";
import type { ProxiedSocket } from "./round-robin-proxy";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";

/** An envoy-dispatch built from `main`, which the first row runs as Dispatch A: a path, absolute
 *  or from packages/envoy. */
const mainBinary = process.env.DISPATCH_E2E_MAIN_BINARY;

const PROJECT = "LISTS";

/** The four types whose list-bearing content this release reads and never creates. */
const CONTENT_SHAPE_TYPES = ["requirement", "check", "plan_task", "reading"];

/** Each of the four types' blocks of the page row's document: its id and its one paragraph. */
const PAGE_BLOCKS = [
  { id: "r-page", words: "Requirement words on the page." },
  { id: "c-page", words: "Check words on the page." },
  { id: "t-page", words: "Task words on the page." },
  { id: "g-page", words: "Reading words under the decision." },
  { id: "h-page", words: "Reading words under the ask." },
] as const;

/** The page row's document: a paragraph-only block of each type, a reading under a decision and
 *  one under an ask, and a list at the document's level for the retype. */
const PAGE_SEED = [
  "Opening paragraph of the page.",
  ":::requirement{#r-page}\nRequirement words on the page.\n:::",
  ":::check{#c-page}\nCheck words on the page.\n:::",
  ":::plan_task{#t-page}\nTask words on the page.\n:::",
  "::::decision{#d-page}\nDecided on the page.\n\n:::reading{#g-page}\nReading words under the decision.\n:::\n::::",
  '::::ask{#q-page urgency="med" multiple="false"}\nWhich reading on the page?\n\n:::reading{#h-page}\nReading words under the ask.\n:::\n::::',
  "- A listed item at the document's level",
  "Closing paragraph of the page.",
].join("\n\n");

/** The list-bearing requirement the second row seeds, as the content-versions corpus holds it, and
 *  its id. */
const WIDENED_ID = "r-paragraph-then-list";

/** Each block of `tree` of the four types that holds a child other than a paragraph, as
 *  `type#blockId`: a block no writer of this release may store in a document that holds none. */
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

/** The block of the page's mounted editor whose id is `id`, as JSON: what an edit the editor
 *  declines leaves as it was. */
function editorBlock(page: Page, id: string): Promise<string | undefined> {
  return documentEditor(page).evaluate((dom, id) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the page's document editor has no handle");
    let found: string | undefined;
    handle.view.state.doc.descendants((node) => {
      if (node.attrs.blockId === id) found = JSON.stringify(node.toJSON());
    });
    return found;
  }, id);
}

/** The id of the first top-level node of type `type` in the page's mounted editor. */
function topLevelBlockId(page: Page, type: string): Promise<string | undefined> {
  return documentEditor(page).evaluate((dom, type) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the page's document editor has no handle");
    let found: string | undefined;
    handle.view.state.doc.forEach((node) => {
      if (found === undefined && node.type.name === type) found = String(node.attrs.blockId);
    });
    return found;
  }, type);
}

/** Opens issue `issueKey`'s spec as alice on Dispatch `target`, and waits until its editor shows
 *  `text`, is connected, admitted writable and mounted. */
async function openOn(
  browser: Browser,
  target: DispatchProcess,
  issueKey: string,
  text: string
): Promise<{
  readonly context: BrowserContext;
  readonly page: Page;
  readonly transport: DocumentTransport;
}> {
  const context = await contextOn(browser, target);
  const { page, transport } = await routedPage(context);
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
  return { context, page, transport };
}

/** The words of `markdown` a reader reads: every run of letters, digits and inner dashes or
 *  apostrophes, outside the directive's fence lines. */
function wordsOf(markdown: string): string[] {
  return markdown
    .split("\n")
    .filter((line) => !line.startsWith(":::"))
    .flatMap((line) => line.match(/[\p{L}\p{N}][\p{L}\p{N}'-]*/gu) ?? []);
}

/** Waits until both processes serve `creatableSince` as the creatable_since of the content shape. */
async function servedOnBoth(creatableSince: number | null): Promise<void> {
  await expect
    .poll(() => Promise.all([servedContentCapability("a"), servedContentCapability("b")]), {
      message: `both processes serve the content shape's creatable_since ${creatableSince}`,
    })
    .toEqual([creatableSince, creatableSince]);
}

/** Puts the four types' list-bearing shape back to the creatable_since blocks.json ships it with,
 *  never created at this build's head, and waits until both processes serve it so. The second row
 *  has the store create the shape while it seeds (`makeContentCapabilityCreatable`), and the reset
 *  keeps the schema's own nodes (e2e/reset.ts), so every row does this before and after as well:
 *  a row that failed before its end must not leave the next one on a store that creates the
 *  shape. */
async function shipContentCapability(): Promise<void> {
  await restoreContentCapability();
  await servedOnBoth(shippedContentShape().creatable_since);
}

test.beforeEach(shipContentCapability);
test.afterEach(shipContentCapability);

// SLOW(>=2s): two processes and a seeded schema change
test("a reader page adds no list through either build", async ({ browser }, testInfo) => {
  test.skip(
    mainBinary === undefined || mainBinary === "",
    "DISPATCH_E2E_MAIN_BINARY names no envoy-dispatch built from main to run beside this build"
  );
  if (mainBinary === undefined) return;
  test.setTimeout(420_000);
  const binary = resolve(fileURLToPath(new URL("../../envoy", import.meta.url)), mainBinary);
  try {
    await startProcess("a", { binary });
    testInfo.annotations.push({
      description: JSON.stringify(await servingCommits()),
      type: "serving commits, main as A",
    });
    await createProject({ key: PROJECT, name: "Typed block lists" });
    const seed = withoutAskReadings(PAGE_SEED);
    const issue = await createIssue({
      project: PROJECT,
      spec: seed.markdown,
      title: "A reader page",
    });
    const id = issue.primary_artifact_id;
    await answerAndAddReadings(issue.key, id, seed.readings);
    const { context, page } = await openOn(
      browser,
      "b",
      issue.key,
      "Opening paragraph of the page."
    );
    try {
      const handle = await mountedEditorHandle(page);
      for (const block of PAGE_BLOCKS) {
        await test.step(`the editor keys inside ${block.id}`, async () => {
          await placeCaret(page, "after", block.words);
          await page.keyboard.press("Enter");
          await page.keyboard.type(`- dash words ${block.id}`);
          await page.keyboard.press("Enter");
          await page.keyboard.type(`1. numbered words ${block.id}`);
          await page.keyboard.press("Enter");
          await page.keyboard.press("/");
          await expect(insertMenu(page)).toBeVisible();
          for (const label of ["Bullet list", "Numbered list", "Task list"]) {
            await expect(
              insertMenu(page).getByRole("menuitem", { exact: true, name: label }),
              `the insert menu inside ${block.id} offers no ${label}`
            ).toHaveCount(0);
          }
          // Backspace takes the slash back, which closes the menu and leaves the caret in the
          // editor. No Tab follows: outside a list item the editor leaves Tab to the page, which
          // moves the focus out of the editor.
          await page.keyboard.press("Backspace");
          await expect(insertMenu(page)).toBeHidden();
          expect(await widenedInEditor(page), `the keys inside ${block.id}`).toEqual([]);
        });
      }
      const plain = corpusMarkdown("requirement", "paragraph-then-list");
      const html =
        '<section data-proof-block-type="requirement"><p>Pasted html requirement words</p>' +
        "<ul><li><p>pasted-html-item-word</p></li></ul></section>";
      await test.step("a plain and an HTML paste of a list-bearing requirement", async () => {
        await placeCaret(page, "after", "Closing paragraph of the page.");
        await page.keyboard.press("Enter");
        await paste(page, { html: "", text: plain });
        await page.keyboard.press("Enter");
        await paste(page, { html, text: "" });
        expect(await widenedInEditor(page), "the pastes").toEqual([]);
      });
      await test.step("a retype of a list into a requirement", async () => {
        const list = await topLevelBlockId(page, "bullet_list");
        expect(list, "the document holds a list at its level").toBeDefined();
        const retyped = await handle.evaluate(
          (mounted, list) => mounted.retypeBlock(list, "requirement"),
          list ?? ""
        );
        testInfo.annotations.push({ description: String(retyped), type: "retypeBlock answered" });
        expect(await widenedInEditor(page), "the retype").toEqual([]);
      });
      await test.step("a paragraph-only requirement is created and edited", async () => {
        await placeCaret(page, "after", "Opening paragraph of the page.");
        await page.keyboard.press("Enter");
        await paste(page, {
          html: "",
          text: ":::requirement{#r-made}\nA requirement the page made.\n:::\n",
        });
        await placeCaret(page, "after", "A requirement the page made.");
        await page.keyboard.type(" Edited on the page.");
        await placeCaret(page, "after", "Requirement words on the page.");
        await page.keyboard.type(" Edited too.");
      });
      await handle.dispose();

      const typed = [
        ...PAGE_BLOCKS.flatMap((block) => [
          `- dash words ${block.id}`,
          `1. numbered words ${block.id}`,
        ]),
        "A requirement the page made. Edited on the page.",
        "Requirement words on the page. Edited too.",
        "pasted-html-item-word",
        ...wordsOf(plain),
      ];
      for (const target of ["a", "b"] as const) {
        await expect
          .poll(
            async () => {
              const text = await storedText(target, id);
              return typed.filter((words) => !text.includes(words));
            },
            {
              message: `every word the page typed and pasted is stored, read on ${target.toUpperCase()}`,
              timeout: 30_000,
            }
          )
          .toEqual([]);
      }
      for (const { where, tree } of await heldOn(id)) {
        expect(widenedIn(tree), `${where} holds no widened block`).toEqual([]);
        const made = tree.flatMap((node) =>
          "name" in node &&
          node.name === "requirement" &&
          textOf(node).includes("A requirement the page made.")
            ? [node]
            : []
        );
        expect(made, `${where} holds the requirement the page made, paragraph-only`).toHaveLength(
          1
        );
      }
      for (const target of ["a", "b"] as const) {
        const read = await processRequest(target, "GET", `/api/v1/artifacts/${id}/text`);
        expect(read.status, `${target.toUpperCase()} reads the document`).toBe(200);
        expect(read.body, `${target.toUpperCase()}'s read holds the typed words`).toContain(
          "Edited on the page."
        );
      }
    } finally {
      await context.close();
    }
  } finally {
    await restoreProcesses();
  }
});

/** The page row's seed of the second row: enough paragraphs that the widened requirement stands
 *  below the first screen, the requirement, and a paragraph after it. */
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

// SLOW(>=2s): two processes and a seeded schema change
test("a seeded widened block survives the reader editor", async ({ browser }) => {
  test.setTimeout(240_000);
  const requirement = corpusMarkdown("requirement", "paragraph-then-list");
  await createProject({ key: PROJECT, name: "Typed block lists" });
  await makeContentCapabilityCreatable();
  await servedOnBoth(builtSchemaVersion);
  const issue = await createIssue({
    project: PROJECT,
    spec: widenedSeed(requirement),
    title: "A seeded widened block",
  });
  await shipContentCapability();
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

    const typedBlock = await editorBlock(page, WIDENED_ID);
    const storedBlock = JSON.stringify(await blockBefore("b"));
    const first = items[0] ?? "";
    const second = items[1] ?? "";
    for (const [name, place, key] of [
      ["Enter", () => placeCaret(page, "after", first.slice(0, 30)), "Enter"],
      ["Backspace", () => placeCaret(page, "before", second.slice(0, 30)), "Backspace"],
      ["Shift-Tab", () => placeCaret(page, "after", second.slice(0, 30)), "Shift+Tab"],
    ] as const) {
      await test.step(`${name} inside the block is declined`, async () => {
        await place();
        await page.keyboard.press(key);
        expect(await editorBlock(page, WIDENED_ID), `${name} leaves the editor's block`).toBe(
          typedBlock
        );
      });
    }
    await test.step("select-all then Delete is declined, with the notice in view", async () => {
      await placeCaret(page, "after", "A neighbouring paragraph after the widened block.");
      await page.keyboard.press("ControlOrMeta+a");
      await page.keyboard.press("Delete");
      const notice = page.getByTestId("declined-edit");
      await expect(notice).toHaveText(declinedEditWords({ kind: "deletion", node: "requirement" }));
      await expect(notice).toBeInViewport();
      await expect(block).toBeInViewport();
      expect(await editorBlock(page, WIDENED_ID), "the deletion leaves the editor's block").toBe(
        typedBlock
      );
    });
    for (const target of ["a", "b"] as const) {
      expect(
        JSON.stringify(await blockBefore(target)),
        `the declined edits leave the stored block, read on ${target.toUpperCase()}`
      ).toBe(storedBlock);
      const text = await storedText(target, id);
      expect(
        wordsOf(requirement).filter((word) => !text.includes(word)),
        `every word of the block stays stored, read on ${target.toUpperCase()}`
      ).toEqual([]);
    }
  } finally {
    await context.close();
  }
});

/** The Undo row's document: two paragraphs, the page's requirement going between them. */
const UNDO_SEED = ["Opening paragraph of the Undo row.", "Closing paragraph of the Undo row."].join(
  "\n\n"
);

/** The words of the paragraph-only requirement the Undo row's page inserts. */
const UNDO_WORDS = "Requirement words the page inserted.";

/** The items of the list the Undo row's second process writes inside that requirement. */
const UNDO_LIST = [
  "first listed item the other process wrote",
  "second listed item the other process wrote",
];

/** Every document socket of document `id` the round-robin proxy relayed, in the order they opened,
 *  each with its path and the query the page presented on it. */
async function documentSocketsOf(id: string): Promise<ProxiedSocket[]> {
  const response = await fetch(new URL("/_proxy/sockets", baseUrl));
  expect(response.status, "GET /_proxy/sockets").toBe(200);
  return ((await response.json()) as ProxiedSocket[]).filter(
    ({ path }) => new URL(path, baseUrl).pathname === `/ws/doc/${id}`
  );
}

// SLOW(>=2s): two processes, one restarted to write a list this build reads and never creates
test("an Undo of the requirement the page inserted keeps the list another process wrote inside it", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await startProcess("a", { createStaged: true });
  try {
    await createProject({ key: PROJECT, name: "Typed block lists" });
    const issue = await createIssue({
      project: PROJECT,
      spec: UNDO_SEED,
      title: "An Undo beside another writer's list",
    });
    const id = issue.primary_artifact_id;
    const { context, page, transport } = await openOn(
      browser,
      "b",
      issue.key,
      "Opening paragraph of the Undo row."
    );
    try {
      await test.step("the page inserts a paragraph-only requirement", async () => {
        await placeCaret(page, "after", "Opening paragraph of the Undo row.");
        await page.keyboard.press("Enter");
        await paste(page, { html: "", text: `:::requirement{#r-undo}\n${UNDO_WORDS}\n:::\n` });
      });
      // The paste's event ran inside the evaluate above, which applied and stamped the block.
      const requirement = await topLevelBlockId(page, "requirement");
      expect(requirement, "the editor holds the requirement the page inserted").toBeDefined();
      if (requirement === undefined) return;
      await expect
        .poll(
          async () => {
            const { stored } = await yjsStateOn("a", id);
            return stored !== null && blockOf(readTree(stored).tree, requirement) !== undefined;
          },
          {
            message: "the store holds the requirement the page inserted, read on A",
            timeout: 30_000,
          }
        )
        .toBe(true);

      await test.step("the second process writes a list inside the requirement", async () => {
        await editArtifact(
          id,
          {
            ops: [
              {
                into: `block:${requirement}`,
                markdown: UNDO_LIST.map((item) => `- ${item}`).join("\n"),
                op: "insert",
              },
            ],
          },
          { as: "agent", process: "a" }
        );
      });
      const block = documentEditor(page).locator(
        `[data-proof-block-type="requirement"][data-block-id="${requirement}"]`
      );
      await expect(
        block.locator("li"),
        "the page draws the list inside the requirement"
      ).toHaveCount(UNDO_LIST.length);
      for (const item of UNDO_LIST) await expect(block).toContainText(item);
      await expect(block).toContainText(UNDO_WORDS);
      const held = await editorBlock(page, requirement);

      await test.step("the page holds the manifest and the admission it loaded with", async () => {
        const sockets = await documentSocketsOf(id);
        expect(
          sockets.map(({ upstream }) => upstream),
          "the page opened one document socket, on B, and no other since"
        ).toEqual(["b"]);
        expect(transport.closes(), "no document socket of the page closed").toEqual([]);
        const presented = new URL(sockets[0]?.path ?? "/", baseUrl).searchParams.get(
          "schema_creatable"
        );
        expect(presented, "the page presents its creatable version").toMatch(/^[1-9][0-9]*$/);
        expect(
          Number(presented),
          "the page creates nothing from the version that reads the list-bearing shape"
        ).toBeLessThan(shippedContentShape().since);
        await servedOnBoth(null);
      });

      await placeCaret(page, "after", "Closing paragraph of the Undo row.");
      await page.keyboard.press("ControlOrMeta+z");
      // One read, not a poll: once the backstop keeps the frame of an Undo that deleted the list,
      // the page loads the document again with the list in it, so a retried read passes after the
      // loss. That reload can come before even this read, so the socket read below shows the trip.
      expect(
        await editorBlock(page, requirement),
        "the Undo leaves the requirement, its words and the list in the editor"
      ).toBe(held);
      expect(transport.closes(), "the declined Undo closed no document socket").toEqual([]);
      const notice = page.getByTestId("declined-edit");
      await expect(notice, "the notice names Undo and the requirement").toHaveText(
        declinedEditWords({ kind: "undo", node: "requirement" })
      );

      // The page's frames reach a process in the order it wrote them, so once a later edit is
      // stored, a deletion the Undo sent would be stored too.
      await placeCaret(page, "after", "Closing paragraph of the Undo row.");
      await page.keyboard.type(" Typed after the Undo.");
      for (const target of ["a", "b"] as const) {
        const where = target.toUpperCase();
        await expect
          .poll(() => storedText(target, id), {
            message: `the edit typed after the Undo is stored, read on ${where}`,
            timeout: 30_000,
          })
          .toContain("Typed after the Undo.");
        const { stored } = await yjsStateOn(target, id);
        const kept = stored === null ? undefined : blockOf(readTree(stored).tree, requirement);
        expect(
          kept && itemTexts(kept),
          `the stored requirement keeps the list, read on ${where}`
        ).toEqual(UNDO_LIST);
        expect(
          kept && textOf(kept),
          `the stored requirement keeps its words, read on ${where}`
        ).toContain(UNDO_WORDS);
        const read = await processRequest(target, "GET", `/api/v1/artifacts/${id}/text`);
        expect(read.status, `${where} reads the document`).toBe(200);
        for (const words of [UNDO_WORDS, ...UNDO_LIST]) {
          expect(read.body, `${where}'s read of the document holds "${words}"`).toContain(words);
        }
      }
    } finally {
      await context.close();
    }
  } finally {
    await restoreProcesses();
  }
});

// SLOW(>=2s): two processes and a seeded schema change
test("a page holding the largest corpus file records its heap", async ({ browser }, testInfo) => {
  test.setTimeout(240_000);
  const { markdown, name } = largestCorpusFile();
  await createProject({ key: PROJECT, name: "Typed block lists" });
  await makeContentCapabilityCreatable();
  await servedOnBoth(builtSchemaVersion);
  const seed = withoutAskReadings(markdown);
  const issue = await createIssue({
    project: PROJECT,
    spec: seed.markdown,
    title: "The largest corpus file",
  });
  await answerAndAddReadings(issue.key, issue.primary_artifact_id, seed.readings);
  await shipContentCapability();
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
