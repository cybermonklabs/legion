/** Lists in the four typed blocks, made and edited on this build's stack: a person makes a
 *  bullet, an ordered and a task list in a requirement, a check, a plan task, a reading under a
 *  decision and a reading under an answered ask, with the keys and list commands a decision
 *  takes; Tab, Shift-Tab, Undo and Redo move an item there as in a decision, with its no-ops,
 *  Control+M's exit and the other keys a decision keeps; a reload, the Markdown route and the Go
 *  parser give the editor's trees back, and the API, an import, a Markdown replace, a move and an
 *  anchored insert make the same trees; each issue-page mount takes the same keys; and a
 *  paragraph-only block of each type is stored as it always was.
 *
 *  @stack real the document page and the issue page's editor box on the Dispatch server and its
 *  store */
import {
  baseUrl,
  createIssue,
  createIssueArtifact,
  createProject,
  documentBase,
  editArtifact,
  getArtifact,
  getArtifactBlocks,
  getArtifactText,
  userHeaders,
} from "./api";
import { answerAndAddReadings, withoutAskReadings } from "./content-shapes-corpus";
import { routedPage } from "./document-checks";
import { insertMenu } from "./document-pages";
import {
  blockId,
  connectedDot,
  type DocumentTransport,
  documentEditor,
  mountedEditorHandle,
  paste,
  placeCaret,
  placeCaretIn,
} from "./editor";
import { blockNode, focusRow, openIssue } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { type Item, listItems, selectionInEditor } from "./list-items";
import { readTree } from "./process-hooks";
import { type BrowserContext, expect, type Locator, type Page, test } from "./test";
import {
  expectBlockShape,
  itemsOfLists,
  type ListRead,
  listsIn,
  nestedItems,
  pageShapes,
  requireBlock,
  type Shape,
  shapesOfTree,
  textOf,
  widenedIn,
  withoutIds,
} from "./typed-block-trees";
import { asUser } from "./users";

const PROJECT = "LISTS";

/** A place a list now stands in: the block's id and what a row calls it. */
interface Place {
  readonly id: string;
  readonly name: string;
}

/** The four types, with a reading in each of its two legal parents. */
const PLACES: readonly Place[] = [
  { id: "r-lists", name: "a requirement" },
  { id: "c-lists", name: "a check" },
  { id: "t-lists", name: "a plan task" },
  { id: "g-lists", name: "a reading under a decision" },
  { id: "h-lists", name: "a reading under an answered ask" },
];

/** The decision whose keys each place's are held to. */
const DECISION: Place = { id: "d-lists", name: "a decision" };

/** The places that can be written in one piece: a reading in an ask stands only once a person
 *  answered it, so a new document's seed or a replacement holds none (`withoutAskReadings`). */
const SEEDED_PLACES = PLACES.filter((place) => place.id !== "h-lists");

/** A spec holding each place and the decision around `body(id)`, beside `extra` blocks. */
function placesSpec(body: (id: string) => string, extra: readonly string[] = []): string {
  return [
    "Opening paragraph of the lists.",
    `:::requirement{#r-lists}\n${body("r-lists")}\n:::`,
    `:::check{#c-lists}\n${body("c-lists")}\n:::`,
    `:::plan_task{#t-lists}\n${body("t-lists")}\n:::`,
    `::::decision{#d-under}\nDecided above the reading.\n\n:::reading{#g-lists}\n${body("g-lists")}\n:::\n::::`,
    `${ASK_OPENING}\nWhich reading of the lists?\n\n- First option of the ask\n- Second option of the ask\n\n:::reading{#h-lists}\n${body("h-lists")}\n:::\n::::`,
    `:::decision{#d-lists}\n${body("d-lists")}\n:::`,
    ...extra,
    "Closing paragraph of the lists.",
  ].join("\n\n");
}

/** The ask's opening line as a writer gives it, open and unanswered. */
const ASK_OPENING = '::::ask{#q-lists urgency="med" multiple="false"}';

/** Creates an issue whose spec is `spec`, answers its ask and writes the ask's reading, and
 *  answers the document's id and the issue's key. A row that seeds a second spec of the same
 *  places seeds a near copy of its first, which the server refuses unforced
 *  (409 POSSIBLE_DUPLICATE). */
async function seedSpec(spec: string, title: string): Promise<{ id: string; key: string }> {
  const seed = withoutAskReadings(spec);
  const issue = await createIssue({ force: true, project: PROJECT, spec: seed.markdown, title });
  await answerAndAddReadings(issue.key, issue.primary_artifact_id, seed.readings);
  return { id: issue.primary_artifact_id, key: issue.key };
}

/** Document `id` as a fresh load of its stored history decodes it, read as shapes. */
async function storedShapesOf(id: string): Promise<Shape[]> {
  const response = await fetch(new URL(`/api/v1/artifacts/${id}/_test/yjs-state`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  if (response.status !== 200) {
    throw new Error(
      `GET .../_test/yjs-state of ${id} answered ${response.status}: ${await response.text()}`
    );
  }
  const { stored } = (await response.json()) as { stored: string | null };
  if (stored === null) throw new Error(`the store holds no history of ${id}`);
  return shapesOfTree(readTree(Uint8Array.from(Buffer.from(stored, "base64"))).tree);
}

/** Waits until the store holds each block of `ids` as the editor's `shapes` holds it. */
async function expectStoredAsEdited(
  id: string,
  shapes: readonly Shape[],
  ids: readonly string[]
): Promise<void> {
  for (const block of ids) {
    await expectBlockShape(
      () => storedShapesOf(id),
      block,
      requireBlock(shapes, block, "the editor"),
      `the store holds ${block} as the editor does`
    );
  }
}

/** Opens issue `key`'s spec in a page of `context` whose document sockets are routed, and waits
 *  until it shows `shows`, is connected, admitted writable and mounted. */
async function openRouted(
  context: BrowserContext,
  key: string,
  shows: string
): Promise<{ readonly page: Page; readonly transport: DocumentTransport }> {
  const { page, transport } = await routedPage(context);
  await page.goto(`/issues/${key}/spec`);
  await expect(documentEditor(page)).toContainText(shows);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page), "the page is admitted writable").toHaveAttribute(
    "contenteditable",
    "true"
  );
  await mountedEditorHandle(page);
  return { page, transport };
}

/** The block `id` of the page's document editor. */
function blockOn(page: Page, id: string): Locator {
  return documentEditor(page).locator(`[data-block-id="${id}"]`);
}

/** How many Update frames the page has written on its document sockets. */
function updatesSent(transport: DocumentTransport): number {
  return transport.clientFrames().filter((frame) => frame.sync === "update").length;
}

/** Types each list kind into a new paragraph after `Words of <id>.`: `- `, `1. ` and `- [ ] `,
 *  each item left by two Enters, then the bullet and ordered list commands over a typed line. */
async function typeEachList(page: Page, id: string): Promise<void> {
  await placeCaret(page, "after", `Words of ${id}.`);
  await page.keyboard.press("Enter");
  for (const [marker, kind] of [
    ["- ", "bullet"],
    ["1. ", "ordered"],
    ["- [ ] ", "task"],
  ] as const) {
    await page.keyboard.type(`${marker}${kind} of ${id}`);
    await page.keyboard.press("Enter");
    await page.keyboard.press("Enter");
  }
  for (const [digit, kind] of [
    ["7", "command ordered"],
    ["8", "command bullet"],
  ] as const) {
    await page.keyboard.type(`${kind} of ${id}`);
    await page.keyboard.press(`ControlOrMeta+Alt+${digit}`);
    await page.keyboard.press("Enter");
    await page.keyboard.press("Enter");
  }
  await page.keyboard.type(`After the lists of ${id}.`);
}

/** Types, after the lists of `id`, the shapes the first row makes in `r-shapes`: a list whose
 *  second item Tab nests under its first, then a quote holding a list, which ends the block. */
async function typeNestedAndQuotedLists(page: Page, id: string): Promise<void> {
  await placeCaret(page, "after", `After the lists of ${id}.`);
  await page.keyboard.press("Enter");
  await page.keyboard.type(`- outer item of ${id}`);
  await page.keyboard.press("Enter");
  await page.keyboard.press("Tab");
  await page.keyboard.type(`inner item of ${id}`);
  for (let exit = 0; exit < 3; exit++) await page.keyboard.press("Enter");
  await page.keyboard.type(`> quoted words of ${id}`);
  await page.keyboard.press("Enter");
  await page.keyboard.type(`- listed in the quote of ${id}`);
}

/** `lists` with the place's own id put as one word, so two places' lists compare. */
function sameWords(lists: readonly ListRead[], id: string): ListRead[] {
  return lists.map(({ list, items }) => ({
    items: items.map(({ checked, text }) => ({ checked, text: text.replaceAll(id, "PLACE") })),
    list,
  }));
}

/** The two extra requirements of the first row: one a list will fill, one for the nested list
 *  and the quote. */
const SHAPE_BLOCKS = [
  ":::requirement{#r-only}\nOnly words of the requirement.\n:::",
  ":::requirement{#r-shapes}\nShapes words of the requirement.\n:::",
];

// SLOW(>=2s): types every list kind into six blocks, then reloads and reads the store twice
test("the editor makes each list kind in the four types and both readings as in a decision, and a reload, the Markdown route and the Go parser give the same trees", async ({
  context,
}) => {
  test.setTimeout(300_000);
  await createProject({ key: PROJECT, name: "Typed block lists" });
  const { id, key } = await seedSpec(
    placesSpec((place) => `Words of ${place}.`, SHAPE_BLOCKS),
    "Lists in the typed blocks"
  );
  const { page } = await openRouted(context, key, "Closing paragraph of the lists.");

  for (const place of [...PLACES, DECISION]) {
    await test.step(`each list kind in ${place.name}`, () => typeEachList(page, place.id));
  }
  await test.step("a block holding only a list, a nested list and a list in a quote", async () => {
    await placeCaret(page, "before", "Only words of the requirement.");
    await page.keyboard.type("- ");
    await placeCaret(page, "after", "Shapes words of the requirement.");
    await page.keyboard.press("Enter");
    await page.keyboard.type("- outer item of the shapes");
    await page.keyboard.press("Enter");
    await page.keyboard.press("Tab");
    await page.keyboard.type("inner item of the shapes");
    for (let exit = 0; exit < 3; exit++) await page.keyboard.press("Enter");
    await page.keyboard.type("> quoted words of the shapes");
    await page.keyboard.press("Enter");
    await page.keyboard.type("- listed in the quote");
  });

  const edited = await pageShapes(page);
  const decision = listsIn(requireBlock(edited, DECISION.id, "the editor"));
  for (const place of PLACES) {
    const lists = listsIn(requireBlock(edited, place.id, "the editor"));
    expect(
      sameWords(lists, place.id),
      `the same keys make the same lists in ${place.name} as in a decision`
    ).toEqual(sameWords(decision, DECISION.id));
    expect(itemsOfLists(lists), `${place.name} holds a bullet, an ordered and a task list`).toEqual(
      expect.arrayContaining([
        `bullet_list:null:bullet of ${place.id}`,
        `ordered_list:null:ordered of ${place.id}`,
        `bullet_list:false:task of ${place.id}`,
        `ordered_list:null:command ordered of ${place.id}`,
        `bullet_list:null:command bullet of ${place.id}`,
      ])
    );
  }
  const only = requireBlock(edited, "r-only", "the editor");
  expect(
    only.children.map((child) => child.name),
    "a requirement holding only a list"
  ).toEqual(["bullet_list"]);
  const shapesBlock = requireBlock(edited, "r-shapes", "the editor");
  expect(nestedItems(shapesBlock), "a nested list in a requirement").toEqual(
    expect.arrayContaining([
      ["outer item of the shapes", null],
      ["inner item of the shapes", "outer item of the shapes"],
    ])
  );
  const quote = shapesBlock.children.find((child) => child.name === "blockquote");
  expect(quote && listsIn(quote), "a list in a quote in a requirement").toEqual([
    { items: [{ checked: null, text: "listed in the quote" }], list: "bullet_list" },
  ]);
  const blocks = [...PLACES, DECISION].map((place) => place.id).concat(["r-only", "r-shapes"]);
  await expectStoredAsEdited(id, edited, blocks);

  await test.step("a reload gives the editor the same tree", async () => {
    await page.reload();
    await expect(documentEditor(page)).toContainText("Closing paragraph of the lists.");
    await expect(connectedDot(page)).toHaveText("connected");
    await mountedEditorHandle(page);
    expect((await pageShapes(page)).map(withoutIds)).toEqual(edited.map(withoutIds));
  });

  await test.step("the Markdown route's text, read by the Go parser, gives the same tree", async () => {
    const { markdown } = await getArtifactText(id);
    const reopened = markdown.replace(/^::::ask\{#q-lists[^\n]*$/mu, ASK_OPENING);
    const copy = await seedSpec(reopened, "The lists read back");
    const parsed = await storedShapesOf(copy.id);
    for (const block of blocks) {
      expect(
        withoutIds(requireBlock(parsed, block, "the Go parser's read of the Markdown route")),
        `the Go parser reads ${block} back from the Markdown route as the editor made it`
      ).toEqual(withoutIds(requireBlock(edited, block, "the editor")));
    }
  });
});

/** The Markdown of place `id` after its first paragraph in `markdown`, a document's text as the
 *  Markdown route answers it: what the editor typed there. */
function sectionOf(markdown: string, id: string): string {
  const lead = `Words of ${id}.\n\n`;
  const start = markdown.indexOf(lead);
  if (start < 0) throw new Error(`the document's Markdown holds no typed section in ${id}`);
  const from = start + lead.length;
  return markdown.slice(from, markdown.indexOf("\n:::", from));
}

// SLOW(>=2s): types every list kind, a nested list and a list in a quote into five blocks, then
// writes the same lists four ways
test("the API, an import and a Markdown replace make the trees the editor makes", async ({
  context,
}) => {
  test.setTimeout(300_000);
  await createProject({ key: PROJECT, name: "Typed block lists" });
  const paragraphs = (id: string) => `Words of ${id}.`;
  const edited = await seedSpec(placesSpec(paragraphs), "Lists typed");
  const { page } = await openRouted(context, edited.key, "Closing paragraph of the lists.");
  for (const place of PLACES) {
    await typeEachList(page, place.id);
    await typeNestedAndQuotedLists(page, place.id);
  }
  const shapes = await pageShapes(page);
  for (const place of PLACES) {
    const made = requireBlock(shapes, place.id, "the editor");
    expect(nestedItems(made), `the editor nests an item in ${place.name}`).toEqual(
      expect.arrayContaining([[`inner item of ${place.id}`, `outer item of ${place.id}`]])
    );
    const quote = made.children.find((child) => child.name === "blockquote");
    expect(quote && listsIn(quote), `the editor puts a list in a quote in ${place.name}`).toEqual([
      {
        items: [{ checked: null, text: `listed in the quote of ${place.id}` }],
        list: "bullet_list",
      },
    ]);
  }
  await expectStoredAsEdited(
    edited.id,
    shapes,
    PLACES.map((place) => place.id)
  );
  const { markdown } = await getArtifactText(edited.id);

  const compare = async (written: string, places: readonly Place[], how: string) => {
    const read = await storedShapesOf(written);
    for (const place of places) {
      const made = requireBlock(shapes, place.id, "the editor");
      const block = requireBlock(read, place.id, how);
      expect(
        nestedItems(block),
        `${how} keeps ${place.name}'s nested and quoted lists, item by item`
      ).toEqual(nestedItems(made));
      expect(withoutIds(block), `${how} makes ${place.name}'s tree as the editor made it`).toEqual(
        withoutIds(made)
      );
    }
  };

  await test.step("the edits route, given each place's lists after its paragraph", async () => {
    const api = await seedSpec(placesSpec(paragraphs), "Lists through the API");
    // Each place holds its paragraph alone, so an insert into it lands after that paragraph. The
    // reading the agent inserted under the ask holds a paragraph with no block id of its own.
    for (const place of PLACES) {
      await editArtifact(api.id, {
        ops: [{ into: `block:${place.id}`, markdown: sectionOf(markdown, place.id), op: "insert" }],
      });
    }
    await compare(api.id, PLACES, "the edits route");
  });

  const typed = (id: string) =>
    SEEDED_PLACES.some((place) => place.id === id)
      ? `Words of ${id}.\n\n${sectionOf(markdown, id)}`
      : paragraphs(id);
  const whole = withoutAskReadings(placesSpec(typed)).markdown;
  await test.step("an import of the editor's Markdown", async () => {
    const imported = await createIssueArtifact(edited.key, {
      content: whole,
      name: "imported-lists.md",
    });
    await compare(imported.artifact.id, SEEDED_PLACES, "an import");
  });

  await test.step("a Markdown replace of a document holding the paragraphs alone", async () => {
    const first = await createIssueArtifact(edited.key, {
      content: withoutAskReadings(placesSpec(paragraphs)).markdown,
      name: "replaced-lists.md",
    });
    await createIssueArtifact(edited.key, {
      content: whole,
      name: "replaced-lists.md",
      precondition: await documentBase(first.artifact.id),
    });
    await compare(first.artifact.id, SEEDED_PLACES, "a Markdown replace");
  });
});

/** The blocks the edits route moves a list into and inserts one into, each also typed into by the
 *  editor in a document of its own. */
const MOVE_TARGETS = [
  ":::requirement{#r-move}\nMove target words.\n:::",
  "::::decision{#d-move}\nDecided above the moved reading.\n\n:::reading{#g-move}\nReading target words.\n:::\n::::",
  ":::requirement{#r-insert}\nInsert target words.\n:::",
];

// SLOW(>=2s): moves and inserts three lists through the edits route, then types the same three
test("a move into a requirement and into a reading under a decision, and an insert anchored in a requirement, make the editor's trees", async ({
  context,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: PROJECT, name: "Typed block lists" });
  const typedDoc = await createIssue({
    project: PROJECT,
    spec: ["Opening paragraph of the moves.", ...MOVE_TARGETS].join("\n\n"),
    title: "Lists typed into the targets",
  });
  // The targets' words again, a near copy the server refuses unforced (409 POSSIBLE_DUPLICATE).
  const moved = await createIssue({
    force: true,
    project: PROJECT,
    spec: [
      "Opening paragraph of the moves.",
      "- moved into the requirement one\n- moved into the requirement two",
      "Between the moved lists.",
      "1. moved into the reading one\n2. moved into the reading two",
      ...MOVE_TARGETS,
    ].join("\n\n"),
    title: "Lists moved into the targets",
  });
  const id = moved.primary_artifact_id;
  const listBlock = async (type: string, words: string) => {
    const { markdown } = await getArtifactText(id);
    const block = (await getArtifactBlocks(id)).find(
      (candidate) =>
        candidate.type === type && markdown.slice(candidate.from, candidate.to).includes(words)
    );
    if (block === undefined) throw new Error(`no ${type} block of ${id} holds ${words}`);
    return block.id;
  };
  await editArtifact(id, {
    ops: [
      {
        after: `block:${await blockId(id, "Move target words.")}`,
        block: await listBlock("bullet_list", "moved into the requirement one"),
        op: "move",
      },
    ],
  });
  await editArtifact(id, {
    ops: [
      {
        after: `block:${await blockId(id, "Reading target words.")}`,
        block: await listBlock("ordered_list", "moved into the reading one"),
        op: "move",
      },
    ],
  });
  await editArtifact(id, {
    ops: [
      {
        after: `block:${await blockId(id, "Insert target words.")}`,
        markdown: "- inserted one\n- inserted two",
        op: "insert",
      },
    ],
  });
  const { page } = await openRouted(context, typedDoc.key, "Insert target words.");
  for (const [words, first, second] of [
    ["Move target words.", "- moved into the requirement one", "moved into the requirement two"],
    ["Reading target words.", "1. moved into the reading one", "moved into the reading two"],
    ["Insert target words.", "- inserted one", "inserted two"],
  ] as const) {
    await placeCaret(page, "after", words);
    await page.keyboard.press("Enter");
    await page.keyboard.type(first);
    await page.keyboard.press("Enter");
    await page.keyboard.type(second);
  }
  const shapes = await pageShapes(page);
  const targets = ["r-move", "g-move", "r-insert"];
  await expectStoredAsEdited(typedDoc.primary_artifact_id, shapes, targets);

  const written = await storedShapesOf(id);
  for (const [target, how] of [
    ["r-move", "a move into a requirement"],
    ["g-move", "a move into a reading under a decision"],
    ["r-insert", "an insert anchored inside a requirement"],
  ] as const) {
    expect(
      withoutIds(requireBlock(written, target, how)),
      `${how} makes the tree the editor makes`
    ).toEqual(withoutIds(requireBlock(shapes, target, "the editor")));
  }
});

/** Three items in each place and the decision. */
const threeItems = (id: string) => `- First of ${id}\n- Second of ${id}\n- Third of ${id}`;

/** The three items of place `id`, flat or with the second under the first. */
function itemsAt(id: string, nested: boolean): Item[] {
  return [
    [`First of ${id}`, null],
    [`Second of ${id}`, nested ? `First of ${id}` : null],
    [`Third of ${id}`, null],
  ];
}

/** Presses `key` and waits until the items of `scope` read `want`, the editor keeps the focus and
 *  the caret, and the page sent an update. */
async function pressAndSend(
  page: Page,
  transport: DocumentTransport,
  scope: Locator,
  key: string,
  want: Item[],
  what: string
): Promise<void> {
  const editor = documentEditor(page);
  const sent = updatesSent(transport);
  const caret = await selectionInEditor(editor);
  await page.keyboard.press(key);
  await expect.poll(() => listItems(scope), { message: `${what}: the items` }).toEqual(want);
  await expect(editor, `${what}: the editor keeps the focus`).toBeFocused();
  const after = await selectionInEditor(editor);
  if (key === "Tab" || key === "Shift+Tab") {
    expect(after, `${what}: the caret stays where it was`).toEqual(caret);
  } else {
    expect(
      want.map(([text]) => text),
      `${what}: the caret stays in the place`
    ).toContain(after.anchor?.[0]);
  }
  await expect
    .poll(() => updatesSent(transport), { message: `${what}: the page sends the update` })
    .toBeGreaterThan(sent);
}

// SLOW(>=2s): six keys and their sends in each of six blocks
test("Tab on a second item and Shift-Tab on an indented item move it in each place, and Undo and Redo of each keep focus, caret and the sent update", async ({
  context,
}) => {
  test.setTimeout(240_000);
  await createProject({ key: PROJECT, name: "Typed block lists" });
  const { key } = await seedSpec(placesSpec(threeItems), "Tab in the typed blocks");
  const { page, transport } = await openRouted(context, key, "Closing paragraph of the lists.");
  for (const place of [...PLACES, DECISION]) {
    await test.step(place.name, async () => {
      const scope = blockOn(page, place.id);
      const flat = itemsAt(place.id, false);
      const nested = itemsAt(place.id, true);
      await expect.poll(() => listItems(scope)).toEqual(flat);
      await placeCaret(page, "after", `Second of ${place.id}`);
      await pressAndSend(page, transport, scope, "Tab", nested, `Tab in ${place.name}`);
      await pressAndSend(page, transport, scope, "ControlOrMeta+z", flat, `Undo of the Tab`);
      await pressAndSend(
        page,
        transport,
        scope,
        "ControlOrMeta+Shift+z",
        nested,
        "Redo of the Tab"
      );
      await placeCaret(page, "after", `Second of ${place.id}`);
      await pressAndSend(page, transport, scope, "Shift+Tab", flat, `Shift-Tab in ${place.name}`);
      await pressAndSend(
        page,
        transport,
        scope,
        "ControlOrMeta+z",
        nested,
        "Undo of the Shift-Tab"
      );
      await pressAndSend(
        page,
        transport,
        scope,
        "ControlOrMeta+Shift+z",
        flat,
        "Redo of the Shift-Tab"
      );
    });
  }
});

// SLOW(>=2s): an answered ask and its reading on the document page
test("in the reading under the answered ask Tab and Shift-Tab move the reading's items, and the ask's own options take no indent", async ({
  context,
}) => {
  await createProject({ key: PROJECT, name: "Typed block lists" });
  const { key } = await seedSpec(placesSpec(threeItems), "Tab in an answered ask");
  const { page, transport } = await openRouted(context, key, "Closing paragraph of the lists.");
  const ask = blockOn(page, "q-lists");
  const options = async () =>
    (await listItems(ask)).filter(([text]) => text.endsWith("option of the ask"));
  const before = await options();
  expect(before, "the ask draws its options").toEqual([
    ["First option of the ask", null],
    ["Second option of the ask", null],
  ]);
  await placeCaret(page, "after", "Second option of the ask");
  await page.keyboard.press("Tab");
  expect(await options(), "Tab on the ask's second option indents nothing").toEqual(before);
  const reading = blockOn(page, "h-lists");
  await placeCaret(page, "after", "Second of h-lists");
  await pressAndSend(
    page,
    transport,
    reading,
    "Tab",
    itemsAt("h-lists", true),
    "Tab in the reading"
  );
  await placeCaret(page, "after", "Second of h-lists");
  await pressAndSend(
    page,
    transport,
    reading,
    "Shift+Tab",
    itemsAt("h-lists", false),
    "Shift-Tab in the reading"
  );
  await placeCaret(page, "after", "First option of the ask");
  await page.keyboard.press("Shift+Tab");
  expect(await options(), "Shift-Tab on the ask's first option outdents nothing").toEqual(before);
});

/** Two items, then a paragraph after the list, in each place and the decision. */
const itemsThenParagraph = (id: string) =>
  `- First of ${id}\n- Second of ${id}\n\nParagraph after the list of ${id}.`;

/** Whether the document editor holds the focus after `key` pressed with the caret after `words`,
 *  with the items of `scope` and the caret left as they were where it does. */
async function focusAfterKey(
  page: Page,
  scope: Locator,
  words: string,
  key: string,
  what: string
): Promise<boolean> {
  const editor = documentEditor(page);
  await placeCaret(page, "after", words);
  const items = await listItems(scope);
  const caret = await selectionInEditor(editor);
  await page.keyboard.press(key);
  expect(await listItems(scope), `${what} changes no item`).toEqual(items);
  // A Tab moves the focus in the keydown's default action, which ran before `press` resolved, so
  // the focus read now is where the key left it. Focus that leaves the text can land on a control
  // drawn inside the editor's element, a block's Referenced by button, so the editor holds it only
  // while it is the focused element itself.
  const focused = await editor.evaluate((dom) => dom === document.activeElement);
  if (focused) expect(await selectionInEditor(editor), `${what} keeps the caret`).toEqual(caret);
  return focused;
}

// SLOW(>=2s): eight keys in each of six blocks
test("Tab on a first item and Shift-Tab on an outer item change nothing and keep focus and caret, and Tab and Shift-Tab in a paragraph outside a list move focus as in a decision", async ({
  context,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: PROJECT, name: "Typed block lists" });
  const { key } = await seedSpec(placesSpec(itemsThenParagraph), "No-op keys");
  const { page } = await openRouted(context, key, "Closing paragraph of the lists.");
  const shapes = await pageShapes(page);
  const outside = async (place: Place) => ({
    shift: await focusAfterKey(
      page,
      blockOn(page, place.id),
      `Paragraph after the list of ${place.id}.`,
      "Shift+Tab",
      `Shift-Tab in ${place.name}'s paragraph`
    ),
    tab: await focusAfterKey(
      page,
      blockOn(page, place.id),
      `Paragraph after the list of ${place.id}.`,
      "Tab",
      `Tab in ${place.name}'s paragraph`
    ),
  });
  const decision = await outside(DECISION);
  expect(decision, "in a decision, Tab and Shift-Tab in a paragraph move the focus out").toEqual({
    shift: false,
    tab: false,
  });
  for (const place of [...PLACES, DECISION]) {
    await test.step(place.name, async () => {
      const scope = blockOn(page, place.id);
      expect(
        await focusAfterKey(
          page,
          scope,
          `First of ${place.id}`,
          "Tab",
          `Tab on ${place.name}'s first item`
        ),
        `Tab on ${place.name}'s first item keeps the focus`
      ).toBe(true);
      expect(
        await focusAfterKey(
          page,
          scope,
          `Second of ${place.id}`,
          "Shift+Tab",
          `Shift-Tab on ${place.name}'s outer item`
        ),
        `Shift-Tab on ${place.name}'s outer item keeps the focus`
      ).toBe(true);
      expect(
        await outside(place),
        `${place.name}'s paragraph moves the focus as a decision's`
      ).toEqual(decision);
    });
  }
  expect((await pageShapes(page)).map(withoutIds), "no key changed the document").toEqual(
    shapes.map(withoutIds)
  );
});

/** Two items and an item nested under the second, in each place and the decision. */
const nestedThird = (id: string) => `- First of ${id}\n- Second of ${id}\n  - Nested of ${id}`;

// SLOW(>=2s): two exits in each of six blocks
test("Control+M then Tab and Control+M then Shift-Tab move focus out of the editor as in a decision and change no indent", async ({
  context,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: PROJECT, name: "Typed block lists" });
  const { key } = await seedSpec(placesSpec(nestedThird), "Control+M in the typed blocks");
  const { page } = await openRouted(context, key, "Closing paragraph of the lists.");
  const editor = documentEditor(page);
  for (const place of [DECISION, ...PLACES]) {
    await test.step(place.name, async () => {
      const scope = blockOn(page, place.id);
      const items = await listItems(scope);
      for (const [words, key] of [
        [`Second of ${place.id}`, "Tab"],
        [`Nested of ${place.id}`, "Shift+Tab"],
      ] as const) {
        await placeCaret(page, "after", words);
        await page.keyboard.press("Control+m");
        await page.keyboard.press(key);
        await expect(
          editor,
          `Control+M then ${key} in ${place.name} moves the focus out of the editor`
        ).not.toBeFocused();
        expect(
          await listItems(scope),
          `Control+M then ${key} in ${place.name} changes no indent`
        ).toEqual(items);
      }
    });
  }
});

/** A task item and a paragraph, in each place and the decision. */
const taskThenWords = (id: string) => `- [ ] Task of ${id}\n\nMenu words of ${id}`;

// SLOW(>=2s): a task's Mod-Enter and the insert menu in each of six blocks
test("each other send and close key keeps its action in each place as in a decision", async ({
  context,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: PROJECT, name: "Typed block lists" });
  const { key } = await seedSpec(placesSpec(taskThenWords), "Send and close keys");
  const { page } = await openRouted(context, key, "Closing paragraph of the lists.");
  const editor = documentEditor(page);
  let decided: ListRead[] | undefined;
  for (const place of [DECISION, ...PLACES]) {
    await test.step(place.name, async () => {
      await placeCaret(page, "after", `Task of ${place.id}`);
      await page.keyboard.press("ControlOrMeta+Enter");
      // An edit the key makes is dispatched and drawn in its keydown, before `press` resolves.
      const lists = sameWords(
        listsIn(requireBlock(await pageShapes(page), place.id, "the editor")),
        place.id
      );
      decided ??= lists;
      expect(lists, `Mod-Enter on ${place.name}'s task does what it does on a decision's`).toEqual(
        decided
      );
      await expect(editor).toBeFocused();
      await placeCaret(page, "after", `Menu words of ${place.id}`);
      await page.keyboard.press("Enter");
      await page.keyboard.press("/");
      await expect(insertMenu(page), `/ in ${place.name} opens the insert menu`).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(insertMenu(page), `Escape in ${place.name} closes the insert menu`).toBeHidden();
      await expect(editor, `Escape in ${place.name} leaves the focus in the editor`).toBeFocused();
      await page.keyboard.press("Backspace");
      await page.keyboard.press("Backspace");
    });
  }
});

/** The requirement each mount draws: a list of two items. */
const MOUNT_SPEC = [
  "The mount's anchor paragraph.",
  ":::requirement{#r-mount}\nThe mount's requirement words.\n\n- First of the mount\n- Second of the mount\n:::",
  "Closing paragraph of the mount.",
].join("\n\n");

/** The flat and nested items of the mount's list. */
const MOUNT_FLAT: Item[] = [
  ["First of the mount", null],
  ["Second of the mount", null],
];
const MOUNT_NESTED: Item[] = [
  ["First of the mount", null],
  ["Second of the mount", "First of the mount"],
];

/** Tab and Shift-Tab move the second item, and Tab on the first item and Shift-Tab on an outer
 *  item change nothing, in the mounted editor `editor`, each keeping the focus there. */
async function mountKeys(page: Page, editor: Locator, mount: string): Promise<void> {
  const requirement = editor.locator('[data-block-id="r-mount"]');
  await expect.poll(() => listItems(requirement)).toEqual(MOUNT_FLAT);
  for (const [words, key, want, what] of [
    ["Second of the mount", "Tab", MOUNT_NESTED, "Tab on the second item moves it"],
    ["Second of the mount", "Shift+Tab", MOUNT_FLAT, "Shift-Tab on the indented item moves it"],
    ["First of the mount", "Tab", MOUNT_FLAT, "Tab on the first item changes nothing"],
    ["Second of the mount", "Shift+Tab", MOUNT_FLAT, "Shift-Tab on an outer item changes nothing"],
  ] as const) {
    await placeCaretIn(editor, "after", words);
    const caret = await selectionInEditor(editor);
    await page.keyboard.press(key);
    await expect.poll(() => listItems(requirement), { message: `${mount}: ${what}` }).toEqual(want);
    await expect(editor, `${mount}: ${what}, keeping the focus`).toBeFocused();
    expect(await selectionInEditor(editor), `${mount}: ${what}, keeping the caret`).toEqual(caret);
  }
}

// SLOW(>=2s): two mounts, each opened from its own page
test("each issue-page body and editor mount takes Tab, Shift-Tab and their no-ops in a requirement's list", async ({
  browser,
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: PROJECT, name: "Typed block lists" });
  const issue = await createIssue({ project: PROJECT, spec: MOUNT_SPEC, title: "List mounts" });

  await test.step("the document page", async () => {
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("Closing paragraph of the mount.");
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
    await mountKeys(page, documentEditor(page), "the document page");
    // Open, its caret would be drawn in the next mount's list as another person's, named alice.
    await page.close();
  });

  await test.step("the issue page's editor box", async () => {
    const outline = await asUser(browser, "alice");
    try {
      await withIssuePage(outline, "alice");
      const outlinePage = await outline.newPage();
      const { slug } = await getArtifact(issue.primary_artifact_id);
      await openIssue(outlinePage, issue.key);
      const row = await focusRow(outlinePage, blockNode(slug, "r-mount"));
      await outlinePage.keyboard.press("Enter");
      const editor = row.locator('[data-editor-box] [contenteditable="true"]');
      await expect(editor).toBeFocused();
      await mountKeys(outlinePage, editor, "the issue page's editor box");
    } finally {
      await outline.close();
    }
  });
});

/** The paragraph-only block of each type a page makes, pasted as Markdown, and the words then
 *  typed into it. */
const MADE_BLOCKS = [
  {
    markdown: ":::requirement{#r-made}\nRequirement made on the page.\n:::\n",
    type: "requirement",
    words: "Requirement made on the page.",
  },
  {
    markdown: ":::check{#c-made}\nCheck made on the page.\n:::\n",
    type: "check",
    words: "Check made on the page.",
  },
  {
    markdown: ":::plan_task{#t-made}\nTask made on the page.\n:::\n",
    type: "plan_task",
    words: "Task made on the page.",
  },
  {
    markdown:
      "::::decision{#d-made}\nDecided on the page.\n\n:::reading{#g-made}\nReading made on the page.\n:::\n::::\n",
    type: "reading",
    words: "Reading made on the page.",
  },
] as const;

/** The Markdown a block of `type` holding the one paragraph `words` is stored as, by this release
 *  and the one before it: its opening line, the paragraph and its closing line. */
function paragraphOnlyMarkdown(type: string, words: string): RegExp {
  const escaped = words.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&");
  return new RegExp(`(^|\\n):::${type}\\{#[^}\\n]+\\}\\n${escaped}\\n:::(\\n|$)`, "u");
}

// SLOW(>=2s): four pastes and edits on the document page, then the store
test("a paragraph-only block of each type is made, edited and stored as the previous release stores it", async ({
  context,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: PROJECT, name: "Typed block lists" });
  const issue = await createIssue({
    project: PROJECT,
    spec: "Opening paragraph of the made blocks.\n\nClosing paragraph of the made blocks.",
    title: "Paragraph-only blocks",
  });
  const id = issue.primary_artifact_id;
  const { page } = await openRouted(context, issue.key, "Closing paragraph of the made blocks.");
  for (const block of MADE_BLOCKS) {
    await placeCaret(page, "after", "Opening paragraph of the made blocks.");
    await page.keyboard.press("Enter");
    await paste(page, { html: "", text: block.markdown });
  }
  for (const block of MADE_BLOCKS) {
    await placeCaret(page, "after", block.words);
    await page.keyboard.type(" Edited.");
  }
  for (const block of MADE_BLOCKS) {
    await expect
      .poll(async () => (await getArtifactText(id)).markdown, {
        message: `the ${block.type} is stored with the bytes a paragraph-only ${block.type} always had`,
        timeout: 30_000,
      })
      .toMatch(paragraphOnlyMarkdown(block.type, `${block.words} Edited.`));
  }
  // The stored history takes the room's last edit a moment after the Markdown route answers it.
  for (const block of MADE_BLOCKS) {
    await expect
      .poll(
        async () =>
          (await storedShapesOf(id))
            .flatMap(function every(shape): Shape[] {
              return [shape, ...shape.children.flatMap(every)];
            })
            .filter(
              (shape) => shape.name === block.type && textOf(shape) === `${block.words} Edited.`
            )
            .map((shape) => shape.children.map((child) => child.name)),
        { message: `the store holds the ${block.type} as one paragraph`, timeout: 30_000 }
      )
      .toEqual([["paragraph"]]);
  }
  expect(widenedIn(await storedShapesOf(id)), "the store holds no widened block").toEqual([]);
});
