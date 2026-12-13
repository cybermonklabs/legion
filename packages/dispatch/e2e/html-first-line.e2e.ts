/** A paragraph that opens with inline HTML whose line would open a block of HTML, saved from the
 *  two editors whose writings Dispatch stores: a document, whose room Go renders to its stored
 *  text, and a priority's description, which stores the live editor's `getMarkdown()`. Each writer
 *  puts `[]()` right before such a node, so the text it stores reads back as the tree it wrote.
 *
 *  An Enter right after `Ctrl` in the corpus file `inline-html-split-in-a-list-item` (line 1,
 *  column 17, before the node `</kbd>`) moves `Bravo` under a new item that opens with `</kbd>`.
 *  Each guarded original tree (`html-first-line-fixtures.ts`) goes into the editor through its own
 *  import (`setDocumentJSON`). Each such row saves through the page. Every native reading of the
 *  stored text, the headless engine's and Go's strict and display readers', must be the authored
 *  tree, block ids and attributes at their declared defaults aside (`DocumentShape`). The
 *  durable state, the room's `doc_updates` decoded or the description's row, and the editor after
 *  a reload must hold the tree the editor held, once settled, before the save. A description must
 *  then still be whole to Dispatch's reader and editable: a `!` typed at its end is saved, and its
 *  native readings, durable row and reload must be the authored tree with that `!`. The stored
 *  bytes come last, so a build without the guard fails on a reading or on the structure, not on
 *  a bullet marker. Each row marks the phase it enters with an `html-first-line` annotation and
 *  its fixture with `html-first-line-key`, which
 *  `scripts/e2e/dispatch-html-first-line.sh` reads. Two more rows write trees through the live
 *  editor of a document whose socket is cut: every guarded tree and the Enter tree, held to the
 *  browser bytes the fixtures pin, and every input of the unit grid, held to its browser golden.
 *
 *  @stack real each row saves through the page, reads back the text and the durable state the
 *  server stored, and draws the editor again from the store after a reload
 */
import { writeFileSync } from "node:fs";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type { Browser, BrowserContext, Page, TestInfo } from "@playwright/test";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import type {} from "../web/src/features/doc/editor";
import { createIssue, createPriority, createProject, getArtifactText, listPriorities } from "./api";
import {
  connectedDot,
  documentEditor,
  documentTransport,
  openSpec,
  placeCaretAtEnd,
  placeCaretIn,
} from "./editor";
import type { DocumentShape, TreeReading } from "./engine-reading";
import {
  decodeStoredUpdates,
  ENTER,
  enterTitle,
  GUARDED,
  type GuardedFixture,
  gridInputs,
  readMarkdown,
  SEED,
  SURFACES,
  type Surface,
  treeTitle,
} from "./html-first-line-fixtures";
import { listItems } from "./list-items";
import { sql } from "./psql";
import { engineShapes } from "./read-back";
import { sqlLiteral } from "./seed";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

/** The editor's document and its writing, as the handle answers them. */
interface Capture {
  tree: DocumentJSON;
  markdown: string;
}

/** What the server keeps durably for a surface, read past its HTTP answer, and its tree. */
interface Durable {
  decoded: TreeReading;
  rows?: { version: number; hex: string }[];
  text?: string;
}

/** A surface open on the corpus file, signed in as alice. */
interface Opened {
  surface: Surface;
  page: Page;
  editor: Locator;
  stored: () => Promise<string>;
  durable: () => Promise<Durable>;
  save: () => Promise<void>;
  /** What the page sent the server for its saves: a document's socket frames, as hex, or a
   *  description's request bodies. */
  submissions: unknown[];
  /** The description a save last sent; a document sends Yjs frames, not text. */
  submitted: () => string | undefined;
  /** Whether Dispatch's reader takes the stored description whole (`description_tree_exact`),
   *  which decides whether the page edits it; a document answers no such flag. */
  exact: () => Promise<boolean | undefined>;
  /** Go's display reading of the stored text, as the server answers it with `Dispatch-Trees`: the
   *  document's `markdown_tree`, or the description's `description_tree`. */
  goTree: () => Promise<DocumentJSON | undefined>;
}

/** The words of a save's checks and the prefix of its attachments: the first save, and the
 *  description's save of an edit typed after the reload. */
const ROUNDS = {
  first: { kept: "", reload: "a reload", save: "the save" },
  edit: { kept: "edited-", reload: "a second reload", save: "the second save" },
} as const;
type Round = (typeof ROUNDS)[keyof typeof ROUNDS];

/** The limit of each run of the headless engine (`engine-reading.ts`). */
const ENGINE_MS = 30_000;

/** Each tree's `DocumentShape`: block ids and attributes at their declared defaults aside. */
const shapes = (trees: readonly DocumentJSON[]) => engineShapes(trees, ENGINE_MS);

/** A reading's shape, or the refusal it holds. */
const readShape = (reading: TreeReading) =>
  "shape" in reading ? { shape: reading.shape } : reading;

/** Marks the phase that the assertions after it belong to. */
function phase(description: string): void {
  test.info().annotations.push({ type: "html-first-line", description });
}

/** Writes `value` under the row's output directory and attaches that file by its path. */
async function keep(testInfo: TestInfo, name: string, value: unknown): Promise<void> {
  const text = typeof value === "string";
  const path = testInfo.outputPath(`${name}.${text ? "md" : "json"}`);
  writeFileSync(path, text ? value : `${JSON.stringify(value, null, 2)}\n`);
  await testInfo.attach(name, { contentType: text ? "text/markdown" : "application/json", path });
}

async function keepCapture(testInfo: TestInfo, name: string, value: Capture): Promise<void> {
  await keep(testInfo, `${name}-tree`, value.tree);
  await keep(testInfo, `${name}-bytes`, value.markdown);
}

/** The handle `window.__dispatchEditorHandles` holds for `editor` is the view that draws it. */
async function drawnHandle(editor: Locator): Promise<void> {
  await expect(editor).toHaveCount(1);
  await expect
    .poll(() =>
      editor.evaluate((dom) => {
        const handle = window.__dispatchEditorHandles?.get(dom);
        return dom.isConnected && handle?.view.dom === dom;
      })
    )
    .toBe(true);
}

function capture(editor: Locator): Promise<Capture> {
  return editor.evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined || handle.view.dom !== dom) {
      throw new Error("the page's editor has no handle that draws it");
    }
    return { tree: handle.view.state.doc.toJSON() as DocumentJSON, markdown: handle.getMarkdown() };
  });
}

/** Loads `tree` through the editor's own import, which runs no parser, and captures the editor.
 *  The focus first makes a description save when the row leaves the editor. */
async function importTree(editor: Locator, tree: DocumentJSON): Promise<Capture> {
  await editor.focus();
  await editor.evaluate((dom, tree) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined || handle.view.dom !== dom) {
      throw new Error("the page's editor has no handle that draws it");
    }
    handle.setDocumentJSON(tree);
  }, tree);
  return capture(editor);
}

/** A context signed in as alice whose pages record each editor's handle. */
async function recordingContext(browser: Browser): Promise<BrowserContext> {
  const context = await asUser(browser, "alice");
  await context.addInitScript(() => {
    window.__dispatchEditorHandles = new WeakMap();
  });
  return context;
}

/** The server's build, as its health answer names it, and the page's own, the entry chunk its
 *  `index.html` loaded (`web/src/api/build.ts`, `runningBuild`). */
async function builds(page: Page): Promise<{ server: unknown; client: string[] }> {
  return {
    client: await page.evaluate(() =>
      Array.from(
        document.head.querySelectorAll<HTMLScriptElement>("script[src]"),
        (script) => new URL(script.src, location.href).pathname
      )
    ),
    server: await (await page.request.get("/healthz")).json(),
  };
}

/** The room's durable Yjs update log, read in version order and decoded independently of any
 *  HTTP display field. One statement sees one side of a compaction, which folds older rows into
 *  the row at its version and deletes them in one transaction. */
async function roomState(artifact: string): Promise<Durable> {
  const rows: { version: number; hex: string }[] = JSON.parse(
    await sql(`select coalesce(json_agg(json_build_object('version', version,
      'hex', encode(update, 'hex')) order by version), '[]'::json)
      from doc_updates where artifact_id = ${sqlLiteral(artifact)}`)
  );
  return { decoded: decodeStoredUpdates(rows.map(({ hex }) => hex)), rows };
}

/** Go's strict reading of a Markdown text: the tree its upload stores, or the upload's refusal,
 *  and Go's writing of that tree. */
interface StrictReading {
  reading: TreeReading;
  markdown?: string;
}

/** Go's strict reading of `markdown`, through a document upload, decoded from the document it
 *  stores. `force` passes only the duplicate check, not the Markdown reader; a refusal remains
 *  data so the assertion compares it with the authored expectation. */
async function strictReading(markdown: string, title: string): Promise<StrictReading> {
  try {
    const issue = await createIssue({ force: true, project: "CORE", spec: markdown, title });
    const stored = await roomState(issue.primary_artifact_id);
    const written = await getArtifactText(issue.primary_artifact_id);
    return { markdown: written.markdown, reading: stored.decoded };
  } catch (error) {
    return { reading: { error: String(error) } };
  }
}

/** Seeds the corpus file as a spec or a priority's description and opens it in a page. */
async function openSurface(context: BrowserContext, surface: Surface): Promise<Opened> {
  const input = fixture(SEED);
  const page = await context.newPage();
  await createProject({ key: "CORE", name: "Core" });
  if (surface === "document") {
    const issue = await createIssue({
      project: "CORE",
      spec: input.markdown,
      title: "Inline HTML",
    });
    const frames: string[] = [];
    page.on("websocket", (socket) => {
      if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
      socket.on("framesent", ({ payload }) => {
        frames.push(Buffer.from(payload).toString("hex"));
      });
    });
    await openSpec(page, issue.key, "Bravo");
    return {
      editor: documentEditor(page),
      page,
      surface,
      stored: async () => (await getArtifactText(issue.primary_artifact_id)).markdown,
      goTree: async () =>
        (
          await getArtifactText(issue.primary_artifact_id, {
            headers: { "Dispatch-Trees": "1" },
          })
        ).markdown_tree as DocumentJSON | undefined,
      durable: () => roomState(issue.primary_artifact_id),
      save: async () => {},
      submissions: frames,
      submitted: () => undefined,
      exact: async () => undefined,
    };
  }
  const priority = await createPriority({
    description: input.markdown,
    owner: "alice",
    title: "Inline HTML",
  });
  const bodies: { body: string; description: string }[] = [];
  page.on("request", (request) => {
    const body = request.postData();
    if (
      request.method() === "PATCH" &&
      new URL(request.url()).pathname === `/api/v1/priorities/${priority.id}` &&
      body !== null
    ) {
      const sent: { description?: unknown } = JSON.parse(body);
      if (typeof sent.description === "string")
        bodies.push({ body, description: sent.description });
    }
  });
  await page.goto(`/priorities/${priority.id}`);
  const editor = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(editor).toContainText("Bravo");
  const id = sqlLiteral(priority.id);
  return {
    editor,
    page,
    surface,
    stored: async () => {
      const found = (await listPriorities()).priorities?.find((one) => one.id === priority.id);
      if (found === undefined) throw new Error(`the priority ${priority.id} is not listed`);
      return found.description ?? "";
    },
    durable: async () => {
      const text: string = JSON.parse(
        await sql(`select to_json(attributes->>'description') from priority_nodes
          where kind = 'priority' and id = ${id}`)
      );
      return { decoded: readMarkdown(text), text };
    },
    save: () => editor.blur(),
    submissions: bodies,
    submitted: () => bodies.at(-1)?.description,
    exact: async () =>
      (await listPriorities({}, { headers: { "Dispatch-Trees": "1" } })).priorities?.find(
        (one) => one.id === priority.id
      )?.description_tree_exact,
    goTree: async () =>
      (await listPriorities({}, { headers: { "Dispatch-Trees": "1" } })).priorities?.find(
        (one) => one.id === priority.id
      )?.description_tree as DocumentJSON | undefined,
  };
}

/** Holds the editor to the corpus file, then puts the caret right after `Ctrl`, before the node
 *  `</kbd>`: what decides the scope of the Enter rows, asserted before any key. */
async function seedAndCaret(editor: Locator): Promise<Capture> {
  await drawnHandle(editor);
  const seeded = await capture(editor);
  const [got, want] = shapes([seeded.tree, fixture(SEED).pm_json]);
  expect(got, `the editor holds the corpus file ${SEED}`).toEqual(want);
  await placeCaretIn(editor, "after", "Ctrl");
  await expect
    .poll(() =>
      editor.evaluate((dom) => {
        const handle = window.__dispatchEditorHandles?.get(dom);
        if (handle === undefined) throw new Error("the page's editor has no handle");
        const { empty, $from } = handle.view.state.selection;
        const after = $from.nodeAfter;
        return {
          before: $from.nodeBefore?.text,
          empty,
          after: after === null ? null : { type: after.type.name, value: after.attrs.value },
        };
      })
    )
    .toEqual({ after: { type: "html", value: "</kbd>" }, before: "Ctrl", empty: true });
  return seeded;
}

/** The text of the first text node of `tree`, which a drawn editor shows. */
function firstText(tree: DocumentJSON): string | undefined {
  return tree.text ?? tree.content?.map(firstText).find((text) => text !== undefined);
}

/** The words of the item that holds the list item `Bravo`, as `listItems` reads them, or none. */
function bravoHolder(tree: DocumentJSON, holder?: string): string | undefined {
  let own: string | undefined;
  if (tree.type === "list_item") {
    own = (tree.content?.[0]?.content ?? [])
      .map((node) => node.text ?? (node.type === "html" ? String(node.attrs?.value) : ""))
      .join("");
    if (own === "Bravo") return holder;
  }
  for (const child of tree.content ?? []) {
    const found = bravoHolder(child, own ?? holder);
    if (found !== undefined) return found;
  }
  return undefined;
}

/** Where each `html` value of `tree` stands in `markdown`: its offset, its line and column from
 *  1, and whether the empty link stands right before it. */
function htmlPositions(markdown: string, tree: DocumentJSON) {
  const values = new Set<string>();
  const visit = (node: DocumentJSON): void => {
    if (node.type === "html") values.add(String(node.attrs?.value));
    node.content?.forEach(visit);
  };
  visit(tree);
  return [...values].flatMap((value) => {
    const found: { value: string; offset: number; line: number; column: number; link: boolean }[] =
      [];
    for (let at = markdown.indexOf(value); at >= 0; at = markdown.indexOf(value, at + 1)) {
      const before = markdown.slice(0, at);
      found.push({
        column: at - before.lastIndexOf("\n"),
        line: before.split("\n").length,
        link: before.endsWith("[]()"),
        offset: at,
        value,
      });
    }
    return found;
  });
}

/** The list items the editor draws hold `Bravo` once, under the item whose words are `holder`. */
async function expectBravoUnder(editor: Locator, holder: string, when: string): Promise<void> {
  await expect
    .poll(
      async () =>
        (await listItems(editor)).filter(([text]) => text === "Bravo").map(([, parent]) => parent),
      { message: `Bravo under its item after ${when}` }
    )
    .toEqual([holder]);
}

/** The editor's document and writing once two reads in a row agree, so that what the editor
 *  derives after a change has been applied. */
async function settled(editor: Locator): Promise<Capture> {
  const seen: { last?: string; capture?: Capture } = {};
  await expect
    .poll(async () => {
      seen.capture = await capture(editor);
      const now = JSON.stringify(seen.capture);
      const same = now === seen.last;
      seen.last = now;
      return same;
    })
    .toBe(true);
  if (seen.capture === undefined) throw new Error("the editor was never read");
  return seen.capture;
}

/** `tree` with `typed` at the end of its last text, where a caret placed at the end of the editor
 *  and a typed key put it. */
function typedAtEnd(tree: DocumentJSON, typed: string): DocumentJSON {
  const state = { done: false };
  const visit = (node: DocumentJSON): DocumentJSON => {
    if (node.content === undefined) return node;
    const content = [...node.content];
    for (let at = content.length - 1; at >= 0 && !state.done; at--) {
      const child = content[at];
      if (child === undefined) continue;
      if (child.type === "text" && child.text !== undefined) {
        content[at] = { ...child, text: child.text + typed };
        state.done = true;
      } else {
        content[at] = visit(child);
      }
    }
    return { ...node, content };
  };
  return visit(tree);
}

/** Saves what the editor holds as the page does. Holds every native reading of the stored text,
 *  the headless engine's and Go's, and of a description's durable row, to `authored`, the shape of
 *  the authored tree, and a document's durable room state to `liveShape`, the shape of the tree
 *  the editor held before the save. Answers the stored text. */
async function saved(
  opened: Opened,
  round: Round,
  before: string,
  live: Capture,
  shapesOf: { authored: DocumentShape; live: DocumentShape },
  testInfo: TestInfo
): Promise<string> {
  const last: { stored?: string; durable?: Durable } = {};
  try {
    await opened.save();
    await expect
      .poll(
        async () => {
          last.stored = await opened.stored();
          return last.stored;
        },
        { message: `the stored text after ${round.save}`, timeout: 15_000 }
      )
      .not.toBe(before);
    const stored = last.stored ?? "";
    await keep(testInfo, `${round.kept}stored-positions`, htmlPositions(stored, live.tree));
    // A description submits Markdown, which is stored as sent; a document submits Yjs frames,
    // which Go renders to the stored text.
    const submitted = opened.surface === "priority description" ? live.markdown : undefined;
    const engineRead = {
      stored: readMarkdown(stored),
      ...(submitted === undefined ? {} : { submitted: readMarkdown(submitted) }),
    };
    await keep(testInfo, `${round.kept}stored-tree`, engineRead);
    const authoredReading = { shape: shapesOf.authored };
    expect(
      {
        stored: readShape(engineRead.stored),
        submitted: engineRead.submitted && readShape(engineRead.submitted),
      },
      `the engine's reading of the stored text after ${round.save}`
    ).toEqual({ stored: authoredReading, submitted: submitted && authoredReading });
    const storedStrict = await strictReading(stored, `Strict stored text after ${round.save}`);
    const submittedStrict =
      submitted === undefined || submitted === stored
        ? undefined
        : await strictReading(submitted, `Strict submitted text after ${round.save}`);
    const goTree = await opened.goTree();
    await keep(testInfo, `${round.kept}stored-go`, {
      display: goTree ?? null,
      storedStrict,
      submittedStrict: submittedStrict ?? null,
    });
    expect(
      {
        display: goTree === undefined ? null : shapes([goTree])[0],
        storedStrict: readShape(storedStrict.reading),
        submittedStrict: submittedStrict && readShape(submittedStrict.reading),
      },
      `Go's readings of the stored text after ${round.save}`
    ).toEqual({
      display: shapesOf.authored,
      storedStrict: authoredReading,
      submittedStrict: submittedStrict && authoredReading,
    });
    const durableWant = opened.surface === "document" ? shapesOf.live : shapesOf.authored;
    // A room's appends go through a pool of connections of their own, so its log in
    // `doc_updates` can trail the text the server answers: it is read until it holds the tree.
    await expect
      .poll(
        async () => {
          last.durable = await opened.durable();
          return readShape(last.durable.decoded);
        },
        { message: `the durable stored state after ${round.save}`, timeout: 15_000 }
      )
      .toEqual({ shape: durableWant });
    if (opened.surface === "priority description") {
      expect(last.durable?.text, `the description the database holds after ${round.save}`).toBe(
        stored
      );
      expect(opened.submitted(), `the description sent by ${round.save}`).toBe(live.markdown);
    }
    return stored;
  } finally {
    await keep(testInfo, `${round.kept}submitted`, opened.submissions);
    if (last.stored !== undefined) await keep(testInfo, `${round.kept}stored-bytes`, last.stored);
    await keep(testInfo, `${round.kept}stored-state`, last.durable ?? (await opened.durable()));
  }
}

/** Reloads the page and holds the editor, once it holds that tree or the wait ends, to `want`,
 *  with `Bravo` under the same item where `live`, the tree it held before the save, has it.
 *  Answers the reloaded editor. */
async function reloaded(
  opened: Opened,
  round: Round,
  live: Capture,
  want: DocumentShape,
  testInfo: TestInfo
): Promise<Capture> {
  const { editor, page } = opened;
  await page.reload();
  if (opened.surface === "document") {
    await expect(connectedDot(page), `the editor after ${round.reload}`).toHaveText("connected");
  }
  await expect(editor, `the editor after ${round.reload}`).toContainText(
    firstText(live.tree)?.trim() ?? ""
  );
  await drawnHandle(editor);
  const holder = bravoHolder(live.tree);
  const seen: { reloaded?: Capture } = {};
  try {
    if (holder !== undefined) await expectBravoUnder(editor, holder, round.reload);
    await expect
      .poll(
        async () => {
          seen.reloaded = await capture(editor);
          return shapes([seen.reloaded.tree])[0];
        },
        { message: `the tree after ${round.reload}`, timeout: 15_000 }
      )
      .toEqual(want);
  } finally {
    seen.reloaded ??= await capture(editor);
    await keepCapture(testInfo, `${round.kept}reloaded`, seen.reloaded);
  }
  if (seen.reloaded === undefined) throw new Error("the reloaded editor was never read");
  return seen.reloaded;
}

/** The description after its reload: whole to Dispatch's reader, editable, and `!` typed at its
 *  end saved and reloaded as the first save was. Its native readings and its reload are held to
 *  the authored tree with that `!`, built from the committed tree: the live editor's tree after a
 *  typed edit carries the label and type it derives for each item of an ordered list, which no
 *  reader of the stored text and no reloaded editor gives it, so that tree is kept beside the
 *  reloaded one as an observation. */
async function editedAgain(
  opened: Opened,
  stored: string,
  authored: DocumentJSON,
  testInfo: TestInfo
): Promise<void> {
  const { editor, page } = opened;
  const exact = await opened.exact();
  await keep(testInfo, "description-tree-exact", { description_tree_exact: exact ?? null });
  expect(exact, "the server takes the stored description whole").toBe(true);
  const editable = await editor.evaluate((dom) => ({
    attribute: dom.getAttribute("contenteditable"),
    view: window.__dispatchEditorHandles?.get(dom)?.view.editable ?? null,
  }));
  await keep(testInfo, "editable", editable);
  expect(editable, "the reloaded description is editable").toEqual({
    attribute: "true",
    view: true,
  });
  await placeCaretAtEnd(editor);
  await page.keyboard.type("!");
  const edited = await settled(editor);
  await keepCapture(testInfo, "edited", edited);
  expect(edited.markdown, "the edit changed the description").not.toBe(stored);
  const [authoredShape, liveShape] = shapes([typedAtEnd(authored, "!"), edited.tree]);
  const want = { authored: authoredShape, live: liveShape };
  await saved(opened, ROUNDS.edit, stored, edited, want, testInfo);
  const again = await reloaded(opened, ROUNDS.edit, edited, authoredShape, testInfo);
  const [againShape] = shapes([again.tree]);
  await keep(testInfo, "edited-live-against-reloaded", {
    equal: JSON.stringify(againShape) === JSON.stringify(liveShape),
    live: liveShape,
    reloaded: againShape,
  });
}

/** The phases every saving row runs after its edit, the stored bytes last. `live` is the settled
 *  editor before the save, which the row has held to `golden.tree`. */
async function savedAndReloaded(
  opened: Opened,
  before: string,
  live: Capture,
  golden: GuardedFixture,
  testInfo: TestInfo
): Promise<void> {
  const [authored, liveShape] = shapes([golden.tree, live.tree]);
  phase("stored read");
  const want = { authored, live: liveShape };
  const stored = await saved(opened, ROUNDS.first, before, live, want, testInfo);
  phase("after reload");
  await reloaded(opened, ROUNDS.first, live, liveShape, testInfo);
  if (opened.surface === "priority description") {
    phase("second save");
    await editedAgain(opened, stored, golden.tree, testInfo);
  }
  phase("stored bytes");
  expect(stored, "the stored bytes").toBe(
    opened.surface === "document" ? golden.go : golden.browser
  );
}

// SLOW(>=2s): a real editor seeded, then a save, engine and Go reads and a reload in each row.
test.describe(() => {
  for (const surface of SURFACES) {
    test(enterTitle(surface), async ({ browser }, testInfo) => {
      test.setTimeout(180_000);
      test.info().annotations.push({ type: "html-first-line-key", description: ENTER.key });
      const context = await recordingContext(browser);
      try {
        const opened = await openSurface(context, surface);
        await keep(testInfo, "builds", await builds(opened.page));
        await keepCapture(testInfo, "input", await seedAndCaret(opened.editor));
        const before = await opened.stored();
        phase("after Enter");
        await opened.page.keyboard.press("Enter");
        const live = await settled(opened.editor);
        // The description saves at rest after 500 ms. Judge the drawn list before a slow
        // headless read can let that save redraw a missing-guard build's live tree.
        await expectBravoUnder(opened.editor, "</kbd>", "Enter");
        await keepCapture(testInfo, "live", live);
        const [got, want] = shapes([live.tree, ENTER.tree]);
        expect(got, "the live tree after Enter").toEqual(want);
        await savedAndReloaded(opened, before, live, ENTER, testInfo);
      } finally {
        await context.close();
      }
    });

    for (const golden of GUARDED) {
      test(treeTitle(surface, golden.key), async ({ browser }, testInfo) => {
        test.setTimeout(180_000);
        test.info().annotations.push({ type: "html-first-line-key", description: golden.key });
        const context = await recordingContext(browser);
        try {
          const opened = await openSurface(context, surface);
          await drawnHandle(opened.editor);
          await keep(testInfo, "builds", await builds(opened.page));
          await keep(testInfo, "authored-tree", golden.tree);
          const before = await opened.stored();
          const imported = await importTree(opened.editor, golden.tree);
          const [got, want] = shapes([imported.tree, golden.tree]);
          expect(got, "the editor holds the authored tree").toEqual(want);
          await keepCapture(testInfo, "imported", imported);
          const live = await settled(opened.editor);
          await keepCapture(testInfo, "input", live);
          await savedAndReloaded(opened, before, live, golden, testInfo);
        } finally {
          await context.close();
        }
      });
    }
  }

  test("the live editor writes every guarded tree and the Enter tree as the pinned browser bytes", async ({
    browser,
  }, testInfo) => {
    const goldens = [...GUARDED, ENTER];
    const writings = await offlineWritings(
      browser,
      testInfo,
      goldens.map(({ tree }) => tree)
    );
    await keep(
      testInfo,
      "writings",
      goldens.map(({ browser, key }, index) => ({ key, markdown: writings[index], want: browser }))
    );
    const soft = expect.configure({ soft: true });
    for (const [index, { browser, key }] of goldens.entries()) {
      soft(writings[index], `${key}: the live editor's writing`).toBe(browser);
    }
    expect(writings, "a writing for every tree").toHaveLength(goldens.length);
  });

  test("the live editor writes every input of the HTML first-line grid as the browser golden pins it", async ({
    browser,
  }, testInfo) => {
    test.setTimeout(1_800_000);
    const inputs = gridInputs();
    const writings = await offlineWritings(
      browser,
      testInfo,
      inputs.map(({ tree }) => tree)
    );
    const differ = inputs.flatMap(({ live, name }, index) =>
      writings[index] === live ? [] : [{ live, name, writing: writings[index] }]
    );
    await keep(testInfo, "grid-writings", { differ, inputs: inputs.length });
    expect(writings, "a writing for every grid input").toHaveLength(inputs.length);
    expect(
      { count: differ.length, first: differ.slice(0, 50) },
      "the grid inputs whose live writing is not the browser golden's"
    ).toEqual({ count: 0, first: [] });
  });
});

/** Each tree's writing by the live editor of a spec opened offline: its document socket is cut
 *  and every reconnect held, never released, since Chromium's offline switch leaves a document
 *  socket open; so no writing reaches the server, and the stored spec must keep its text. The
 *  trees cross to the page and the writings back as JSON text, a hundred a call: Chromium's
 *  DevTools protocol refuses an argument nested past its bound, and a deep tree is one. A tree
 *  the editor refuses writes as `refused: <error>`. */
async function offlineWritings(
  browser: Browser,
  testInfo: TestInfo,
  trees: readonly DocumentJSON[]
): Promise<string[]> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: fixture(SEED).markdown,
    title: "Offline writings",
  });
  const storedSpec = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const before = await storedSpec();
  const context = await recordingContext(browser);
  const writings: string[] = [];
  try {
    const page = await context.newPage();
    const transport = await documentTransport(page);
    await openSpec(page, issue.key, "Bravo");
    const editor = documentEditor(page);
    await drawnHandle(editor);
    await keep(testInfo, "builds", await builds(page));
    transport.hold();
    await transport.sever();
    await expect(connectedDot(page)).toHaveCount(0);
    for (let at = 0; at < trees.length; at += 100) {
      const answer = await editor.evaluate(
        (dom, text) => {
          const handle = window.__dispatchEditorHandles?.get(dom);
          if (handle === undefined || handle.view.dom !== dom) {
            throw new Error("the page's editor has no handle that draws it");
          }
          return JSON.stringify(
            (JSON.parse(text) as DocumentJSON[]).map((tree) => {
              try {
                handle.setDocumentJSON(tree);
                return handle.getMarkdown();
              } catch (error) {
                return `refused: ${error instanceof Error ? error.message : String(error)}`;
              }
            })
          );
        },
        JSON.stringify(trees.slice(at, at + 100))
      );
      writings.push(...(JSON.parse(answer) as string[]));
    }
  } finally {
    await context.close();
  }
  expect(await storedSpec(), "the stored spec after the offline writings").toBe(before);
  return writings;
}
