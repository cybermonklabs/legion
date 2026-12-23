/** This build's page beside a process of the previous release, as
 *  packages/envoy/cmd/dispatch/twobuild_rollback_test.go runs one: Dispatch B is a process of the
 *  previous release and A one of this build, both serving this build's page.
 *
 *  Through a rollback of lists in the four typed blocks and the roll forward after it: before B
 *  starts, the harness leaves a row of the previous release's form in `dispatch-pending-edits`,
 *  and a writable page taken offline keeps a list it typed in a requirement as an unsent row; while
 *  both builds serve, a page is admitted read-only; once A has stopped and B serves alone, the
 *  offline page's row is in `dispatch-pending-rows`, which the previous release's page never opens,
 *  and `dispatch-pending-edits` is at version 1 without it; and once A serves alone again, the
 *  offline page sends its row and a page on the harness row's document sends that row.
 *
 *  A paragraph-only block of each of the four types, made and edited on this build's page while A
 *  serves alone, is stored with the bytes B stores, serving alone, for the same block made and
 *  edited through its own edits route.
 *
 *  @stack real two Dispatch processes over one Postgres, B the previous release's envoy-dispatch
 *  serving this build's dist (e2e/lists-rollback-run.sh), every page pinned to A */
import { realpathSync } from "node:fs";

import {
  createIssue,
  createProject,
  editArtifact,
  getArtifactText,
  listIssueArtifacts,
} from "./api";
import { builtSchemaVersion, installedVersion } from "./block-schema";
import { changeOf, clientDoc, contextOn, paragraphText, routedPage } from "./document-checks";
import { connectedDot, documentEditor, mountedEditorHandle, paste, placeCaret } from "./editor";
import { binaryB, entryChunkIn, entryChunkOf, webDistOf } from "./harness-processes";
import { keptKey, type StoredEditRow, seedPreviousReleaseRows } from "./kept-edits";
import { startProcess, stopProcess } from "./process-control";
import { processRequest, readTree, yjsStateOn } from "./process-hooks";
import { sql } from "./psql";
import { liveWindowSeconds } from "./seed";
import { expect, type Page, test } from "./test";
import {
  type ListRead,
  listsIn,
  pageShapes,
  requireBlock,
  shapesOfTree,
} from "./typed-block-trees";

const PROJECT = "ROLLBACK";

/** The database this build's page keeps its unsent rows in. */
const ROWS_DATABASE = "dispatch-pending-rows";

/** The database the previous release's page keeps its unsent rows in, and the only one it opens. */
const PREVIOUS_DATABASE = "dispatch-pending-edits";

/** The words the previous release's page typed into the harness row's document. */
const PREVIOUS_EDIT = " Typed on the previous release.";

/** The Yjs client of the previous release's page that typed `PREVIOUS_EDIT`. The pages of this
 *  run each draw a random 32-bit client of their own. */
const PREVIOUS_PAGE_CLIENT = 7;

/** The one item of the list the offline page types inside its requirement. */
const OFFLINE_ITEM = "a list typed offline inside the requirement";

/** The list the offline page holds in its requirement, as the editor and the store read it. */
const OFFLINE_LIST: ListRead[] = [
  { items: [{ checked: null, text: OFFLINE_ITEM }], list: "bullet_list" },
];

/** An issue of a document that never held widened content, whose words `word` names: its key,
 *  and its document's id, name and slug. */
interface PlainDocument {
  readonly key: string;
  readonly id: string;
  readonly name: string;
  readonly slug: string;
  readonly word: string;
}

/** Creates the issue of `PlainDocument` `word`, an opening paragraph, a requirement
 *  `r-<word>` and a closing paragraph. Each issue's words differ from another's by one word, a
 *  near copy the server refuses unforced (409 POSSIBLE_DUPLICATE), which no step here tests. */
async function plainDocument(word: string): Promise<PlainDocument> {
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: [
      `Opening paragraph of the ${word} document.`,
      `:::requirement{#r-${word}}\nRequirement words of the ${word} document.\n:::`,
      `Closing paragraph of the ${word} document.`,
    ].join("\n\n"),
    title: `The ${word} document`,
  });
  const artifact = (await listIssueArtifacts(issue.key)).find(
    (each) => each.id === issue.primary_artifact_id
  );
  if (artifact === undefined) throw new Error(`issue ${issue.key} lists no document of its own`);
  return { id: artifact.id, key: issue.key, name: artifact.name, slug: artifact.slug, word };
}

/** Refuses a run whose Dispatch B is not a process of the previous release serving this build's
 *  page: no `DISPATCH_E2E_BINARY_B`, a dist whose real path is not A's, an entry chunk at B's `/`
 *  other than A's, or a schema version at or above this build's. */
async function previousReleaseServesThisPage(): Promise<void> {
  if (binaryB === undefined) {
    throw new Error(
      "DISPATCH_E2E_BINARY_B names no envoy-dispatch of the previous release; run this row " +
        "through e2e/lists-rollback-run.sh"
    );
  }
  const ours = realpathSync(webDistOf("a"));
  const served = realpathSync(webDistOf("b"));
  if (served !== ours) {
    throw new Error(
      `Dispatch B serves the dist ${served}, not this build's ${ours}: the row opens this ` +
        "build's page on both processes, so B's web/ must link to A's dist"
    );
  }
  const index = await processRequest("b", "GET", "/");
  expect(index.status, "Dispatch B serves the dashboard").toBe(200);
  expect(
    entryChunkIn(index.body, "Dispatch B's /"),
    "Dispatch B serves this build's entry chunk"
  ).toBe(entryChunkOf(ours));
  expect(
    await installedVersion("b"),
    "Dispatch B serves a schema below this build's: it is a build of the previous release"
  ).toBeLessThan(builtSchemaVersion);
}

/** How many registry rows there are of the previous release, whose schema version is below this
 *  build's, and of this build, each counting every row or only the rows whose heartbeat is inside
 *  the registry's live window. A process that stops deletes its row as it exits. */
async function registry(): Promise<{
  readonly previous: number;
  readonly previousLive: number;
  readonly head: number;
}> {
  const [previous, previousLive, head] = (
    await sql(
      `select count(*) filter (where schema_version < ${builtSchemaVersion}),
              count(*) filter (where schema_version < ${builtSchemaVersion}
                and heartbeat_at > now() - make_interval(secs => ${liveWindowSeconds})),
              count(*) filter (where schema_version >= ${builtSchemaVersion})
       from server_processes`
    )
  )
    .split("|")
    .map(Number);
  return { head: head ?? 0, previous: previous ?? 0, previousLive: previousLive ?? 0 };
}

/** Each database of unsent edits of `page`'s origin, with the version it is at (0 for one that
 *  does not exist) and the first member of each row's key, the document's id in whichever key
 *  form the page that wrote the row chose. Each is opened at the version it is at, so the read
 *  raises none and makes none. */
function unsentDatabases(
  page: Page
): Promise<Record<string, { readonly version: number; readonly keys: readonly string[] }>> {
  return page.evaluate(
    async (names) => {
      const read: Record<string, { version: number; keys: string[] }> = {};
      const known = await indexedDB.databases();
      for (const name of names) {
        const version = known.find((database) => database.name === name)?.version ?? 0;
        read[name] = { keys: [], version };
        if (version === 0) continue;
        const open = indexedDB.open(name, version);
        const opened = Promise.withResolvers<IDBDatabase>();
        open.onsuccess = () => opened.resolve(open.result);
        open.onerror = () => opened.reject(open.error);
        const database = await opened.promise;
        try {
          if (!database.objectStoreNames.contains("edits")) continue;
          const all = database.transaction("edits", "readonly").objectStore("edits").getAllKeys();
          const done = Promise.withResolvers<IDBValidKey[]>();
          all.onsuccess = () => done.resolve(all.result);
          all.onerror = () => done.reject(all.error);
          read[name] = {
            keys: (await done.promise).map((key) => String((key as unknown[])[0])),
            version,
          };
        } finally {
          database.close();
        }
      }
      return read;
    },
    [ROWS_DATABASE, PREVIOUS_DATABASE]
  );
}

/** The keys of `read`'s database `name` that name document `id`, in any key form. */
function keysOf(
  read: Record<string, { readonly keys: readonly string[] }>,
  name: string,
  id: string
): string[] {
  return (read[name]?.keys ?? []).filter((key) => key.includes(id));
}

/** The lists the requirement `r-<word>` of `document` holds, as a fresh load of its stored
 *  history on Dispatch A decodes it. */
async function storedLists(document: PlainDocument): Promise<ListRead[]> {
  const { stored } = await yjsStateOn("a", document.id);
  if (stored === null) throw new Error(`Dispatch A loads no history of ${document.id}`);
  const shapes = shapesOfTree(readTree(stored).tree);
  return listsIn(requireBlock(shapes, `r-${document.word}`, "Dispatch A's store"));
}

/** The row the previous release's page writes for typing `PREVIOUS_EDIT` at the end of the
 *  opening paragraph of `document` while it is offline: an update of its own client built on the
 *  stored history, in that page's key form and with the members it writes. */
async function previousReleaseRow(document: PlainDocument): Promise<StoredEditRow> {
  const { stored } = await yjsStateOn("a", document.id);
  if (stored === null) throw new Error(`Dispatch A loads no history of ${document.id}`);
  const doc = clientDoc(PREVIOUS_PAGE_CLIENT, stored);
  const { update } = changeOf(doc, () => {
    const text = paragraphText(doc, `Opening paragraph of the ${document.word} document.`);
    text.insert(text.length, PREVIOUS_EDIT);
  });
  const { delete_count } = await getArtifactText(document.id);
  return {
    artifactId: keptKey(document.id),
    at: Date.now(),
    clientId: PREVIOUS_PAGE_CLIENT,
    ...(typeof delete_count === "number" ? { deletes: delete_count } : {}),
    document: { issue: document.key, name: document.name, slug: document.slug },
    login: "alice",
    seq: 1,
    update: [...update],
  };
}

/** Stops Dispatch B, the previous release, and waits until it has left the registry, so this
 *  build serves alone. */
async function thisBuildServesAlone(): Promise<void> {
  await stopProcess("b");
  await expect
    .poll(async () => (await registry()).previous, {
      message: "the previous release's stopped process deregistered",
      timeout: 60_000,
    })
    .toBe(0);
}

// SLOW(>=2s): each process stopped and started again around a page held offline
test("a page's unsent list waits in dispatch-pending-rows through a rollback and is sent after the roll forward, with the previous release's row", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await test.step(
    "Dispatch B is a process of the previous release serving this build's page",
    previousReleaseServesThisPage
  );
  await test.step("the previous release stops, so this build serves alone", thisBuildServesAlone);

  await createProject({ key: PROJECT, name: "Rollback" });
  const harnessDocument = await plainDocument("harness");
  const offlineDocument = await plainDocument("offline");
  const readOnlyDocument = await plainDocument("readonly");
  const context = await contextOn(browser, "a");
  try {
    await test.step("the harness writes a row of the previous release's form into dispatch-pending-edits", async () => {
      // A page of the dashboard's origin that runs none of the app, so no page of this build has
      // opened either database before the previous release's row is there.
      const harness = await context.newPage();
      await harness.goto("/healthz");
      await seedPreviousReleaseRows(harness, [await previousReleaseRow(harnessDocument)]);
      const read = await unsentDatabases(harness);
      expect(
        {
          keys: keysOf(read, PREVIOUS_DATABASE, harnessDocument.id),
          version: read[PREVIOUS_DATABASE]?.version,
        },
        "dispatch-pending-edits holds the row at version 1"
      ).toEqual({ keys: [keptKey(harnessDocument.id)], version: 1 });
      await harness.close();
    });

    const { page: offline, transport } = await routedPage(context);
    await test.step("a writable page taken offline keeps a list typed in a requirement as an unsent row", async () => {
      await offline.goto(`/issues/${offlineDocument.key}/spec`);
      await expect(documentEditor(offline)).toContainText(
        "Closing paragraph of the offline document."
      );
      await expect(connectedDot(offline)).toHaveText("connected");
      await expect(
        documentEditor(offline),
        "this build alone admits the page writable"
      ).toHaveAttribute("contenteditable", "true");
      await mountedEditorHandle(offline);
      transport.hold();
      await transport.sever();
      await placeCaret(offline, "after", "Requirement words of the offline document.");
      await offline.keyboard.press("Enter");
      await offline.keyboard.type(`- ${OFFLINE_ITEM}`);
      expect(
        listsIn(requireBlock(await pageShapes(offline), "r-offline", "the page's editor")),
        "the page makes the list inside the requirement"
      ).toEqual(OFFLINE_LIST);
      await expect
        .poll(
          async () => {
            const read = await unsentDatabases(offline);
            return [ROWS_DATABASE, PREVIOUS_DATABASE].flatMap((name) =>
              keysOf(read, name, offlineDocument.id)
            ).length;
          },
          { message: "the browser keeps the list's rows unsent" }
        )
        .toBeGreaterThan(0);
    });

    await test.step("while both builds serve, a page on a document that never held widened content is read-only", async () => {
      await startProcess("b");
      await expect
        .poll(async () => (await registry()).previousLive, {
          message: "a process of the previous release is registered and live",
          timeout: 60_000,
        })
        .toBeGreaterThan(0);
      const page = await context.newPage();
      const presented: { schema_creatable: string | null; schema_version: string | null }[] = [];
      page.on("websocket", (socket) => {
        if (!/\/ws\/doc\//u.test(socket.url())) return;
        const parameters = new URL(socket.url()).searchParams;
        presented.push({
          schema_creatable: parameters.get("schema_creatable"),
          schema_version: parameters.get("schema_version"),
        });
      });
      await page.goto(`/issues/${readOnlyDocument.key}/spec`);
      await expect(documentEditor(page)).toContainText(
        "Closing paragraph of the readonly document."
      );
      await expect(connectedDot(page)).toHaveText("connected");
      test.info().annotations.push({
        description: JSON.stringify({
          fleet: await sql(
            `select schema_version, schema_creatable from server_processes
             where heartbeat_at > now() - make_interval(secs => ${liveWindowSeconds})
             order by schema_version`
          ),
          presented,
        }),
        type: "the page's numbers and the live fleet's",
      });
      await expect(
        page.locator('.dispatch-doc[data-read-only="true"]'),
        "this build's process admits the page read-only while the previous release is live"
      ).toBeVisible();
      await expect(documentEditor(page)).toHaveAttribute("contenteditable", "false");
      await page.close();
    });

    await test.step("this build's process stops cleanly and the previous release serves alone", async () => {
      await stopProcess("a");
      expect(await registry(), "only the previous release is registered").toEqual({
        head: 0,
        previous: 1,
        previousLive: 1,
      });
    });

    await test.step("the page's row is in dispatch-pending-rows, and dispatch-pending-edits stays at version 1 without it", async () => {
      const read = await unsentDatabases(offline);
      expect(
        {
          [`${ROWS_DATABASE} holds the page's rows`]:
            keysOf(read, ROWS_DATABASE, offlineDocument.id).length > 0,
          [`${PREVIOUS_DATABASE} rows of the page`]: keysOf(
            read,
            PREVIOUS_DATABASE,
            offlineDocument.id
          ),
          [`${PREVIOUS_DATABASE} rows of the harness`]: keysOf(
            read,
            PREVIOUS_DATABASE,
            harnessDocument.id
          ),
          [`${PREVIOUS_DATABASE} version`]: read[PREVIOUS_DATABASE]?.version,
        },
        "the page keeps its rows in a database the previous release's page never opens"
      ).toEqual({
        [`${ROWS_DATABASE} holds the page's rows`]: true,
        [`${PREVIOUS_DATABASE} rows of the page`]: [],
        [`${PREVIOUS_DATABASE} rows of the harness`]: [keptKey(harnessDocument.id)],
        [`${PREVIOUS_DATABASE} version`]: 1,
      });
    });

    await test.step("once this build serves again, the offline page sends its row and the list is stored", async () => {
      await startProcess("a");
      await stopProcess("b");
      await expect
        .poll(async () => (await registry()).previous, {
          message: "the previous release's stopped process deregistered",
          timeout: 60_000,
        })
        .toBe(0);
      await transport.release();
      await expect
        .poll(() => storedLists(offlineDocument), {
          message: "this build's process admits the page, which sends its row",
          timeout: 180_000,
        })
        .toEqual(OFFLINE_LIST);
    });

    await test.step("a page on the harness row's document sends that row and the paragraph edit is stored", async () => {
      const sending = await context.newPage();
      await sending.goto(`/issues/${harnessDocument.key}/spec`);
      await expect(connectedDot(sending)).toHaveText("connected");
      await expect
        .poll(async () => (await getArtifactText(harnessDocument.id)).markdown, {
          message: "the page sends the previous release's row",
          timeout: 60_000,
        })
        .toContain(`Opening paragraph of the harness document.${PREVIOUS_EDIT}`);
      await expect
        .poll(
          async () => {
            const read = await unsentDatabases(sending);
            return [ROWS_DATABASE, PREVIOUS_DATABASE].flatMap((name) =>
              keysOf(read, name, harnessDocument.id)
            );
          },
          { message: "the sent row leaves the browser's stores" }
        )
        .toEqual([]);
    });
  } finally {
    await context.close();
  }
});

/** The document each build makes its paragraph-only blocks in. */
const MADE_SPEC = "Opening paragraph of the made blocks.\n\nClosing paragraph of the made blocks.";

/** The paragraph-only block of each of the four types: its type, the id the page writes it with,
 *  the words of its paragraph and, for the reading, the id of the decision it stands in. */
const MADE_BLOCKS = [
  { id: "r-made", type: "requirement", words: "Requirement made on the page." },
  { id: "c-made", type: "check", words: "Check made on the page." },
  { id: "t-made", type: "plan_task", words: "Task made on the page." },
  { decision: "d-made", id: "g-made", type: "reading", words: "Reading made on the page." },
] as const;

/** What each block's words gain at their end, typed on the page and written by the previous
 *  release's edit. */
const EDITED = " Edited.";

/** The Markdown of a paragraph-only block of `type` with the id `id` holding `words`, inside a
 *  decision with the id `decision` where one is given. */
function paragraphOnly(type: string, id: string, words: string, decision?: string): string {
  const block = `:::${type}{#${id}}\n${words}\n:::\n`;
  return decision === undefined
    ? block
    : `::::decision{#${decision}}\nDecided on the page.\n\n${block}::::\n`;
}

/** A block of a stored document: its lines from its opening line to its closing line, as the store
 *  holds them, and the id its opening line names. */
interface StoredBlock {
  readonly id: string;
  readonly lines: string;
}

/** The block of `type` in `markdown` whose lines hold `words`. */
function storedBlock(markdown: string, type: string, words: string): StoredBlock | undefined {
  const lines = markdown.split("\n");
  const opening = new RegExp(`^(:{3,})${type}\\{#([^\\s}]+)`, "u");
  for (const [at, line] of lines.entries()) {
    const [, fence, id] = opening.exec(line) ?? [];
    if (fence === undefined || id === undefined) continue;
    const close = lines.indexOf(fence, at + 1);
    const block = lines.slice(at, close + 1).join("\n");
    if (close > at && block.includes(words)) return { id, lines: block };
  }
  return undefined;
}

/** The Markdown of the newest version of document `id` the store holds. */
async function storedMarkdown(id: string): Promise<string> {
  const read = await sql(
    `select to_json(markdown) from artifact_versions
     where artifact_id = '${id}' and markdown is not null order by number desc limit 1`
  );
  return read === "" ? "" : (JSON.parse(read) as string);
}

/** Each block of `MADE_BLOCKS` in the newest version of document `id`, by its type, and the
 *  reading's decision as `decision`, once that version holds each of them with its words edited. */
async function storedMadeBlocks(id: string, writer: string): Promise<Map<string, StoredBlock>> {
  const found = new Map<string, StoredBlock>();
  await expect
    .poll(
      async () => {
        const markdown = await storedMarkdown(id);
        found.clear();
        for (const block of MADE_BLOCKS) {
          const edited = `${block.words}${EDITED}`;
          const own = storedBlock(markdown, block.type, edited);
          if (own !== undefined) found.set(block.type, own);
          const decision =
            "decision" in block ? storedBlock(markdown, "decision", edited) : undefined;
          if (decision !== undefined) found.set("decision", decision);
        }
        return [...found.keys()].sort();
      },
      { message: `${writer} stores a version holding each block edited`, timeout: 60_000 }
    )
    .toEqual([...MADE_BLOCKS.map((block) => block.type), "decision"].sort());
  return found;
}

/** The block `key` of `blocks`, which `storedMadeBlocks` found. */
function madeBlock(blocks: ReadonlyMap<string, StoredBlock>, key: string): StoredBlock {
  const block = blocks.get(key);
  if (block === undefined) throw new Error(`the store holds no made ${key}`);
  return block;
}

// SLOW(>=2s): the page's four pastes and edits, then each process stopped and started again
test("a paragraph-only block of each type is made, edited and stored with the bytes the previous release stores for it", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await test.step(
    "Dispatch B is a process of the previous release serving this build's page",
    previousReleaseServesThisPage
  );
  await test.step("the previous release stops, so this build serves alone", thisBuildServesAlone);

  await createProject({ key: PROJECT, name: "Rollback" });
  const made = await createIssue({
    project: PROJECT,
    spec: MADE_SPEC,
    title: "Paragraph-only blocks",
  });
  const ours =
    await test.step("this build's page makes and edits a paragraph-only block of each type, and this build stores them", async () => {
      const context = await contextOn(browser, "a");
      try {
        const { page } = await routedPage(context);
        await page.goto(`/issues/${made.key}/spec`);
        await expect(documentEditor(page)).toContainText("Closing paragraph of the made blocks.");
        await expect(connectedDot(page)).toHaveText("connected");
        await expect(
          documentEditor(page),
          "this build alone admits the page writable"
        ).toHaveAttribute("contenteditable", "true");
        await mountedEditorHandle(page);
        for (const block of MADE_BLOCKS) {
          const decision = "decision" in block ? block.decision : undefined;
          await placeCaret(page, "after", "Opening paragraph of the made blocks.");
          await page.keyboard.press("Enter");
          await paste(page, {
            html: "",
            text: paragraphOnly(block.type, block.id, block.words, decision),
          });
        }
        for (const block of MADE_BLOCKS) {
          await placeCaret(page, "after", block.words);
          await page.keyboard.type(EDITED);
        }
        return await storedMadeBlocks(made.primary_artifact_id, "this build");
      } finally {
        await context.close();
      }
    });

  await test.step("the previous release starts and this build's process stops, so the previous release serves alone", async () => {
    await startProcess("b");
    await stopProcess("a");
    await expect
      .poll(registry, { message: "only the previous release is registered", timeout: 60_000 })
      .toEqual({ head: 0, previous: 1, previousLive: 1 });
  });

  const theirs =
    await test.step("the previous release makes the same blocks and edits them through its edits route", async () => {
      const onB = { process: "b" } as const;
      // The same title and words as this build's issue, a near copy the server refuses unforced
      // (409 POSSIBLE_DUPLICATE).
      const issue = await createIssue(
        { force: true, project: PROJECT, spec: MADE_SPEC, title: "Paragraph-only blocks" },
        onB
      );
      const id = issue.primary_artifact_id;
      for (const block of MADE_BLOCKS) {
        // Each block under the id this build stored it with, so its opening line can be the same.
        const decision = "decision" in block ? madeBlock(ours, "decision").id : undefined;
        const markdown = paragraphOnly(
          block.type,
          madeBlock(ours, block.type).id,
          block.words,
          decision
        );
        await editArtifact(id, { ops: [{ after: "end", markdown, op: "insert" }] }, onB);
        await editArtifact(
          id,
          { ops: [{ find: block.words, op: "replace", with: `${block.words}${EDITED}` }] },
          onB
        );
      }
      return await storedMadeBlocks(id, "the previous release");
    });

  for (const block of MADE_BLOCKS) {
    expect(
      madeBlock(ours, block.type).lines,
      `this build stores the ${block.type} its page made and edited with the bytes the previous release stores for it`
    ).toBe(madeBlock(theirs, block.type).lines);
  }
});
