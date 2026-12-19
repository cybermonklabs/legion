/**
 * What the rows of a document's saved edits share: the browser's store of them, read and written
 * raw, the removal of a document in SQL, the page's admission read held across that removal or
 * another change, the panel and the lines that show the rows a page keeps, the test hook that holds
 * its room's store, what Postgres holds of a row's edit, and what a page's document sockets
 * received. The delete mark, the safe-delete switches, issue events and the newest version's
 * Markdown are e2e/safe-delete.ts's, which the cross-build rows share.
 *
 * The store is the one `packages/proof-editor/src/pending-edits.ts` keeps: IndexedDB database
 * `dispatch-pending-edits`, object store `edits` at version 1, keyed `[artifactId, clientId, seq]`.
 * A build before the kept rows keys a row by the document's id, and the pages of the release that
 * keeps them key their own by `"\u0001"` and the id, a key `IDBKeyRange.bound([id], [id, []])`,
 * the range an older page deletes, never holds. A row read here is either form, so a row is known
 * by its client and its sequence number (`rowName`), whichever key the page that wrote it chose.
 * Each read and write of the store runs in a page of the origin that runs none of the app
 * (`originPage`), so a reload of a row's own page cannot end it.
 */
import { setTimeout as sleep } from "node:timers/promises";

import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import {
  type APIResponse,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type Response,
  type Route,
} from "@playwright/test";

import { baseUrl, userHeaders } from "./api";
import {
  connectedDot,
  documentEditor,
  documentTransport,
  holdFirstRequest,
  typeAtEnd,
} from "./editor";
import { sql } from "./psql";

/** One row of the store, its update as its bytes. */
export interface StoredEditRow {
  readonly artifactId: string;
  readonly clientId: number;
  readonly seq: number;
  readonly at: number;
  readonly update: readonly number[];
  readonly login?: string;
  readonly parked?: boolean;
}

/** The key a row of the release that keeps rows names its document by. */
export function keptKey(id: string): string {
  return `\u0001${id}`;
}

/** A row's own name, whichever key it is stored under: the client that wrote it and its place in
 *  that client's rows. */
export function rowName(row: Pick<StoredEditRow, "clientId" | "seq">): string {
  return `${row.clientId}:${row.seq}`;
}

/** The path of the document `originPage` opens, which no Dispatch route serves: the page's own
 *  route answers it, so its load reaches no server and no network. */
const ORIGIN_PAGE_PATH = "/__e2e-origin-page";

/** The page `originPage` opened for each origin of each browser context. */
const originPages = new WeakMap<BrowserContext, Map<string, Promise<Page>>>();

/**
 * A page of `page`'s origin in `page`'s browser context that runs none of the app, opened once per
 * context and origin: where this file reads and writes the browser's store, and a row reads the
 * origin's `localStorage`. Both are the origin's, the same through any of its pages, while `page`
 * may go in the middle of a read: the app reloads itself when a chunk it fetches fails to download
 * (`web/index.html`, `DeploymentResilience`), as Chromium fails each request in flight when the
 * machine's network changes (`net::ERR_NETWORK_CHANGED`), and a read run in `page` ends with the
 * document it ran in. This page loads a document its own route answers, and never navigates again.
 */
export function originPage(page: Page): Promise<Page> {
  const origin = new URL(page.url()).origin;
  const context = page.context();
  let pages = originPages.get(context);
  if (pages === undefined) {
    pages = new Map();
    originPages.set(context, pages);
  }
  let opened = pages.get(origin);
  if (opened === undefined) {
    opened = (async () => {
      const reader = await context.newPage();
      const url = `${origin}${ORIGIN_PAGE_PATH}`;
      await reader.route(url, (route) =>
        route.fulfill({ body: "<!doctype html><title>origin</title>", contentType: "text/html" })
      );
      await reader.goto(url);
      return reader;
    })();
    pages.set(origin, opened);
  }
  return opened;
}

/** Reads every row of the store of `page`'s origin, after writing `writes` into it (each update
 *  given as its bytes), in one script of the origin's page (`originPage`). The store is opened at
 *  version 1 and made where it does not exist, as the page makes it, so a read before any page
 *  wrote leaves no database a page cannot open. */
async function inStore(
  page: Page,
  writes: readonly StoredEditRow[]
): Promise<(Omit<StoredEditRow, "update"> & { update: number[] })[]> {
  return (await originPage(page)).evaluate(async (writes) => {
    const opened = Promise.withResolvers<IDBDatabase>();
    const request = indexedDB.open("dispatch-pending-edits", 1);
    request.onupgradeneeded = () => {
      request.result.createObjectStore("edits", { keyPath: ["artifactId", "clientId", "seq"] });
    };
    request.onsuccess = () => opened.resolve(request.result);
    request.onerror = () => opened.reject(request.error);
    const database = await opened.promise;
    try {
      const transaction = database.transaction("edits", "readwrite");
      const store = transaction.objectStore("edits");
      for (const row of writes) store.put({ ...row, update: new Uint8Array(row.update) });
      const read = store.getAll();
      const done = Promise.withResolvers<void>();
      transaction.oncomplete = () => done.resolve();
      transaction.onerror = () => done.reject(transaction.error);
      await done.promise;
      return (read.result as (StoredEditRow & { update: Uint8Array })[]).map((row) => ({
        ...row,
        update: [...row.update],
      }));
    } finally {
      database.close();
    }
  }, writes);
}

/** Every row of the document `id` the store of `page`'s origin holds, in either key form, in key
 *  order. */
export async function storedRows(page: Page, id: string): Promise<StoredEditRow[]> {
  return (await inStore(page, [])).filter(
    (row) => row.artifactId === id || row.artifactId === keptKey(id)
  );
}

/** Writes `rows` into the store of `page`'s origin as they are, each with its update's bytes. */
export async function seedRows(page: Page, rows: readonly StoredEditRow[]): Promise<void> {
  await inStore(page, rows);
}

/** A row of the browser's store of unsent document edits (`dispatch-pending-edits`,
 *  `packages/proof-editor/src/pending-edits.ts`), as a row reads it: its key, in whichever key
 *  form it is stored, the Yjs update it holds, when it was recorded, `kind` for a recovery row and
 *  `parked` for a row that parks, which no page sends. */
export interface PendingEditRow {
  readonly key: readonly [artifactId: string, clientId: number, seq: number];
  readonly update: Uint8Array;
  readonly at: number;
  readonly kind?: string;
  readonly parked?: true;
}

/** Writes `rows` into the page's store of unsent document edits as the next rows of Yjs client
 *  `clientId` of document `artifactId`, in order and in the shape `pending-edits.ts` stores them,
 *  in this build's key form (`keptKey`), in one transaction, and answers their keys. It is the
 *  browser suite's test-only path to an earlier page's unsent edits: `clientId` names that page's
 *  document, never the page's own, and a writable admission of the document then restores each row
 *  and sends it in an Update frame of its own (`pending-sync.ts`, `admit`). `page` must be on the
 *  dashboard's origin, and its document not admitted yet: a page that has admitted restores
 *  nothing more until it opens the document again. The rows are written in the origin's page
 *  (`originPage`). */
export async function seedPendingEdits(
  page: Page,
  artifactId: string,
  clientId: number,
  rows: readonly Uint8Array[]
): Promise<PendingEditRow["key"][]> {
  const storedId = keptKey(artifactId);
  const seqs = await (await originPage(page)).evaluate(
    async ({ clientId, rows, storedId }) => {
      const decoded = rows.map((row) => Uint8Array.from(atob(row), (char) => char.charCodeAt(0)));
      const open = indexedDB.open("dispatch-pending-edits", 1);
      // The store `pending-edits.ts` creates, for a browser that has not opened it yet.
      open.onupgradeneeded = () => {
        open.result.createObjectStore("edits", { keyPath: ["artifactId", "clientId", "seq"] });
      };
      const opened = Promise.withResolvers<IDBDatabase>();
      open.onsuccess = () => opened.resolve(open.result);
      open.onerror = () => opened.reject(open.error);
      const database = await opened.promise;
      try {
        const transaction = database.transaction("edits", "readwrite");
        const store = transaction.objectStore("edits");
        const committed = Promise.withResolvers<void>();
        transaction.oncomplete = () => committed.resolve();
        transaction.onerror = () => committed.reject(transaction.error);
        transaction.onabort = () =>
          committed.reject(transaction.error ?? new Error("the seed aborted"));
        const read = Promise.withResolvers<IDBCursor | null>();
        const request = store.openKeyCursor(
          IDBKeyRange.bound([storedId, clientId, 0], [storedId, clientId, Number.MAX_VALUE]),
          "prev"
        );
        request.onsuccess = () => read.resolve(request.result);
        request.onerror = () => read.reject(request.error);
        const last = await read.promise;
        const after = last === null ? 0 : (last.primaryKey as [string, number, number])[2];
        const seqs = decoded.map((update, index) => {
          const seq = after + index + 1;
          store.add({ artifactId: storedId, at: Date.now(), clientId, seq, update });
          return seq;
        });
        await committed.promise;
        return seqs;
      } finally {
        database.close();
      }
    },
    { clientId, rows: rows.map((row) => Buffer.from(row).toString("base64")), storedId }
  );
  return seqs.map((seq) => [storedId, clientId, seq] as const);
}

/** Every row of the page's store of unsent document edits that document `artifactId` holds, from
 *  every client and in either key form, in IndexedDB key order, read in the origin's page
 *  (`originPage`). */
export async function pendingEditRows(page: Page, artifactId: string): Promise<PendingEditRow[]> {
  const rows = await (await originPage(page)).evaluate(
    async (storedIds) => {
      const open = indexedDB.open("dispatch-pending-edits", 1);
      open.onupgradeneeded = () => {
        open.result.createObjectStore("edits", { keyPath: ["artifactId", "clientId", "seq"] });
      };
      const opened = Promise.withResolvers<IDBDatabase>();
      open.onsuccess = () => opened.resolve(open.result);
      open.onerror = () => opened.reject(open.error);
      const database = await opened.promise;
      try {
        const store = database.transaction("edits", "readonly").objectStore("edits");
        const forms = await Promise.all(
          storedIds.map((storedId) => {
            const read =
              Promise.withResolvers<
                {
                  artifactId: string;
                  at: number;
                  clientId: number;
                  kind?: string;
                  parked?: true;
                  seq: number;
                  update: Uint8Array;
                }[]
              >();
            const request = store.getAll(IDBKeyRange.bound([storedId], [storedId, []]));
            request.onsuccess = () => read.resolve(request.result);
            request.onerror = () => read.reject(request.error);
            return read.promise;
          })
        );
        return forms.flat().map(({ artifactId, at, clientId, kind, parked, seq, update }) => {
          let binary = "";
          for (const byte of update) binary += String.fromCharCode(byte);
          return { artifactId, at, clientId, kind, parked, seq, update: btoa(binary) };
        });
      } finally {
        database.close();
      }
    },
    [keptKey(artifactId), artifactId]
  );
  return rows.map(({ artifactId: storedId, at, clientId, kind, parked, seq, update }) => ({
    at,
    key: [storedId, clientId, seq] as const,
    update: Uint8Array.from(Buffer.from(update, "base64")),
    ...(kind === undefined ? {} : { kind }),
    ...(parked === true ? { parked } : {}),
  }));
}

/** The rows `rows` copied as a build before the kept rows writes them: keyed by the document's id
 *  under the client `clientId`, with only the members that build writes (`artifactId`, `clientId`,
 *  `seq`, `update`, `at`), so no login and no other member. The copies hold the same updates, so a
 *  page that sends them sends what the originals hold. */
export function olderBuildCopies(
  id: string,
  rows: readonly StoredEditRow[],
  clientId: number
): StoredEditRow[] {
  return rows.map(({ at, seq, update }) => ({ artifactId: id, at, clientId, seq, update }));
}

/** Deletes `rows` from the store of `page`'s origin, each by its exact key, as the person's
 *  Discard of them would, in the origin's page (`originPage`). */
export async function deleteRows(page: Page, rows: readonly StoredEditRow[]): Promise<void> {
  await (await originPage(page)).evaluate(
    async (keys) => {
      const opened = Promise.withResolvers<IDBDatabase>();
      const request = indexedDB.open("dispatch-pending-edits", 1);
      request.onsuccess = () => opened.resolve(request.result);
      request.onerror = () => opened.reject(request.error);
      const database = await opened.promise;
      try {
        const transaction = database.transaction("edits", "readwrite");
        for (const key of keys) transaction.objectStore("edits").delete(key);
        const done = Promise.withResolvers<void>();
        transaction.oncomplete = () => done.resolve();
        transaction.onerror = () => done.reject(transaction.error);
        await done.promise;
      } finally {
        database.close();
      }
    },
    rows.map((row) => [row.artifactId, row.clientId, row.seq])
  );
}

/** Which of `rows` the store of `page`'s origin no longer holds, by name. */
export async function missingRows(
  page: Page,
  id: string,
  rows: readonly StoredEditRow[]
): Promise<string[]> {
  const held = new Set((await storedRows(page, id)).map(rowName));
  return rows.map(rowName).filter((name) => !held.has(name));
}

/** How long `missingCount` waits for every one of its rows to go: longer than a page's admission,
 *  its restore and its writes, so a deletion that lands late is counted. */
const MISSING_WAIT_MS = 15_000;

/**
 * How many of `rows` the store of `page`'s origin no longer holds, read once all of them have gone
 * or once MISSING_WAIT_MS has passed, whichever is first: a count that only reports, so it fails
 * on neither, but a deletion landing late is counted rather than read as fewer rows.
 */
export async function missingCount(
  page: Page,
  id: string,
  rows: readonly StoredEditRow[]
): Promise<number> {
  try {
    await expect
      .poll(async () => (await missingRows(page, id, rows)).length, {
        timeout: MISSING_WAIT_MS,
      })
      .toBe(rows.length);
  } catch {
    // Not every row went within the wait: the count read below reports how many did.
  }
  return (await missingRows(page, id, rows)).length;
}

/** How long `rowsStay` reads the store: longer than a page's admission, its restore and its
 *  answer to a read the server refused, so a row the page deletes has gone by its end. */
const ROWS_WATCH_MS = 3000;

/** Reads the store of `page`'s origin for ROWS_WATCH_MS, and fails the moment one of `rows` of the
 *  document `id` is gone: a page deletes a row within its admission with nothing on the page to
 *  say it has, so the rows are read for a time rather than once. */
export async function rowsStay(
  page: Page,
  id: string,
  rows: readonly StoredEditRow[],
  why: string
): Promise<void> {
  for (const deadline = Date.now() + ROWS_WATCH_MS; Date.now() < deadline; ) {
    expect(await missingRows(page, id, rows), why).toEqual([]);
    // A page deletes a saved row with nothing on the page to say so, so the store is read again
    // and again for ROWS_WATCH_MS; a tenth of a second between reads catches a deletion early.
    await sleep(100);
  }
}

/** A document a row types into: its id, its address, and a text it shows before anything is
 *  typed into it. */
export interface SavedEditDocument {
  readonly id: string;
  readonly path: string;
  readonly shows: string;
}

/** Opens `document` in `page` and settles once the page is admitted writable and connected. A
 *  route or script the row needs on the page is installed before this, its first navigation. */
export async function openWritable(page: Page, document: SavedEditDocument): Promise<void> {
  await page.goto(document.path);
  await expect(documentEditor(page)).toContainText(document.shows);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
}

/** Types `text` into `page`'s editor as a new paragraph at its end, and answers once the browser's
 *  store holds a row of document `id` for each character typed, with the rows the store did not
 *  hold just before the typing. */
export async function typeRows(page: Page, id: string, text: string): Promise<StoredEditRow[]> {
  const before = new Set((await storedRows(page, id)).map(rowName));
  const typed = async () => (await storedRows(page, id)).filter((row) => !before.has(rowName(row)));
  await typeAtEnd(page, text);
  await expect
    .poll(async () => (await typed()).length, {
      intervals: [50, 50, 100, 200, 500],
      message: "the store holds a row of the tab's for each character typed",
    })
    .toBeGreaterThanOrEqual(text.length);
  return typed();
}

/** Opens `document` in a new tab of `context`, admitted writable and connected, runs `online` -
 *  where the row has the tab take something over its socket first - and then cuts its document
 *  socket and holds every reconnect. Answers the tab and a `type` that types `text` into it
 *  (`typeRows`). A tab's writable admission restores every other tab's row it finds and sends it,
 *  so tabs whose rows must stay unsent each open before any of them types. */
export async function openedOffline(
  context: BrowserContext,
  document: SavedEditDocument,
  online: (page: Page) => Promise<void> = async () => {}
): Promise<{ page: Page; type: (text: string) => Promise<StoredEditRow[]> }> {
  const page = await context.newPage();
  const transport = await documentTransport(page);
  await openWritable(page, document);
  await online(page);
  transport.hold();
  await transport.sever();
  return { page, type: (text) => typeRows(page, document.id, text) };
}

/** `openedOffline` and its `type` of `text` in one: the tab, and the rows it saved. */
export async function typedOffline(
  context: BrowserContext,
  document: SavedEditDocument,
  text: string
): Promise<{ page: Page; rows: StoredEditRow[] }> {
  const { page, type } = await openedOffline(context, document);
  return { page, rows: await type(text) };
}

/** Removes the document `id` in the database itself, as a removal of it leaves the database: the
 *  rows whose key to `artifacts (id)` does not cascade (its versions, its stored updates, its
 *  snapshots and checkpoints), the rows of it no key reaches (its search rows, the compaction and
 *  search-term work owed on it, the Inbox threads on it), and its own row, which takes every
 *  cascading row with it. One statement, so the removal is whole or nothing: a `no action` key is
 *  checked at the statement's end, after every delete of it. A route that removes or marks is not
 *  used, so the document is gone the same way under every build of the server, the ones that mark
 *  a document deleted rather than remove it included. */
export async function removeDocumentRow(id: string): Promise<void> {
  if (!/^[0-9a-f-]{36}$/u.test(id)) throw new Error(`${id} is not a document id`);
  const removed = await sql(`
    with versions as (delete from artifact_versions where artifact_id = '${id}'),
         updates as (delete from doc_updates where artifact_id = '${id}'),
         snapshots as (delete from doc_snapshots where artifact_id = '${id}'),
         checkpoints as (delete from doc_checkpoints where artifact_id = '${id}'),
         search as (delete from document_search where artifact_id = '${id}'),
         compaction as (delete from doc_compaction_owed where artifact_id = '${id}'),
         terms as (delete from search_term_queue where artifact_id = '${id}'),
         threads as (delete from user_threads where artifact_id = '${id}'),
         gone as (delete from artifacts where id = '${id}' returning id)
    select id from gone`);
  if (removed !== id) throw new Error(`the removal of ${id} removed ${JSON.stringify(removed)}`);
}

/**
 * Opens the document `id` in `page` with `navigate` (a `goto` of its address or a reload) before
 * `meet` has run, and runs `meet` while the page's admission read of it - the first by-id text
 * read, `GET /api/v1/artifacts/{id}/text`, which the page makes once its address has found the
 * document - is held in the browser; that read then goes on to the server and meets what `meet`
 * changed. Answers the server's answer to that read. This is how a page meets a change at its
 * admission: one between the page's read of the document's address and its read of the text.
 *
 * The held read itself takes the server's answer (`route.fetch`), and that one answer is what the
 * page receives (`route.fulfill`) and what this returns: the row reads the answer the page got, from
 * the row's side. Read from the page's side instead, its body can be gone: a page done with the
 * read before Playwright asks the browser for the body leaves the browser none
 * (`Network.getResponseBody`: "No data found for resource with given identifier"), and the row then
 * read the answer as one with no code.
 */
export async function admissionMeets(
  page: Page,
  id: string,
  navigate: () => Promise<unknown>,
  meet: () => Promise<unknown>
): Promise<APIResponse> {
  const path = `/api/v1/artifacts/${id}/text`;
  const { held } = await holdFirstRequest(page, new RegExp(`${path}(\\?|$)`, "u"), {
    method: "GET",
  });
  await navigate();
  const route: Route = await held;
  await meet();
  const answer = await route.fetch();
  await route.fulfill({ response: answer });
  return answer;
}

/** `admissionMeets` with the removal of the document (`removeDocumentRow`): how a page meets a
 *  removal at its admission, the document standing while the page reads its address and gone when
 *  the page reads its text. */
export function admissionMeetsRemoval(
  page: Page,
  id: string,
  navigate: () => Promise<unknown>
): Promise<APIResponse> {
  return admissionMeets(page, id, navigate, () => removeDocumentRow(id));
}

/** The string `name` of a JSON body, or "" where the body holds none. */
function textField(body: unknown, name: "code" | "error"): string {
  if (body === null || typeof body !== "object" || !(name in body)) return "";
  const value: unknown = Reflect.get(body, name);
  return typeof value === "string" ? value : "";
}

/** An answer's status with its error code (`404 ARTIFACT_NOT_FOUND`, or the status and
 *  `(no code)` where its body names none), and its sentence (`error`, or ""). */
export async function answerOf(
  response: Pick<Response, "json" | "status">
): Promise<{ code: string; said: string }> {
  const body: unknown = await response.json().catch(() => undefined);
  const code = textField(body, "code");
  return {
    code: `${response.status()} ${code === "" ? "(no code)" : code}`,
    said: textField(body, "error"),
  };
}

/** The line the Inbox, a document's not-found page and a document's connection dot show while
 *  this browser keeps rows a page cannot send: a link to `/unsent-edits`. */
export function keptEditsLine(page: Page): Locator {
  return page.getByTestId("kept-edits-line");
}

/** The panel of one document's kept rows. */
export function keptEditsPanel(scope: Page | Locator): Locator {
  return scope.locator('section[data-testid="kept-edits"]');
}

/** The panel's entry that shows `text` as its "Position unknown" text. */
export function keptEditEntry(panel: Locator, text: string): Locator {
  return panel.getByTestId("kept-edit").filter({ hasText: `Position unknown: “${text}”` });
}

/** Opens `/unsent-edits` through the line the Inbox draws, and from its list the kept edits of the
 *  document `id`. Answers that document's panel. */
export async function openKeptEditsFromInbox(page: Page, id: string): Promise<Locator> {
  await page.goto("/");
  await keptEditsLine(page).click();
  await expect(page).toHaveURL(/\/unsent-edits$/u);
  await expect(
    page.getByRole("heading", { level: 1, name: "Unsent edits that could not be sent" })
  ).toBeVisible();
  const link = page.locator(`a[href^="/unsent-edits/"][href*="${id}"]`);
  await expect(link).toHaveCount(1);
  await link.click();
  const panel = keptEditsPanel(page);
  await expect(panel).toBeVisible();
  return panel;
}

/** What a document page shows in the editor's place for a document that has gone: the server's
 *  sentence and the panel of the edits this browser kept of it. */
export function removedDocument(page: Page): Locator {
  return page.getByTestId("removed-document");
}

/** What the by-id text read answers a removed document with, which tells a tab of a build before
 *  the kept rows where its saved edits are. */
export const REMOVED_TEXT =
  "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them.";

/** Sends a test hook's write as alice, with the dashboard's `Origin` a cookie write needs, and
 *  fails unless it answers `answers`. A hook acts on the process its call reaches, the one process
 *  of a one-stack run. */
async function testHook(
  method: "POST" | "PUT",
  path: string,
  body: object,
  answers = 204
): Promise<void> {
  const response = await fetch(new URL(path, baseUrl), {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json", ...(await userHeaders("alice")) },
    method,
  });
  if (response.status !== answers) {
    throw new Error(`${method} ${path} answered ${response.status}: ${await response.text()}`);
  }
}

/** Holds every store of the browser edits the process's rooms of document `id` make for `ms` from
 *  now (`_test/hold-persistence`): the room applies an edit meanwhile, and relays it to the room's
 *  other sockets, and Postgres holds it, only once the hold ends, since no socket receives an edit
 *  before its store. */
export function holdPersistence(id: string, ms: number): Promise<void> {
  return testHook("POST", `/api/v1/artifacts/${id}/_test/hold-persistence`, {
    duration: `${ms}ms`,
  });
}

/** Each clock of an item a Yjs update holds, as `<client>:<clock>`. A typed character is one
 *  clock of its client, wherever an update that carries it splits or joins its items. */
function itemClocks(update: Uint8Array): string[] {
  const clocks: string[] = [];
  for (const struct of Y.decodeUpdate(update).structs) {
    if (!(struct instanceof Y.Item)) continue;
    for (let offset = 0; offset < struct.length; offset += 1) {
      clocks.push(`${struct.id.client}:${struct.id.clock + offset}`);
    }
  }
  return clocks;
}

/** Every update the document `id`'s `doc_updates` holds, in the order the room stored them. */
async function storedUpdates(id: string): Promise<Uint8Array[]> {
  if (!/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u.test(id)) {
    throw new Error(`storedUpdates reads a document by its id, a uuid, not ${JSON.stringify(id)}`);
  }
  const lines = await sql(
    `select encode(update, 'hex') from doc_updates where artifact_id = '${id}' order by version`
  );
  return lines
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => Uint8Array.from(Buffer.from(line, "hex")));
}

/** The item clocks each of `rows` holds. A row that holds no item would make an empty answer of
 *  the readers below say nothing, so it fails here. */
function rowClocks(rows: readonly Pick<StoredEditRow, "update">[]): string[] {
  const clocks = rows.map((row) => itemClocks(Uint8Array.from(row.update)));
  if (clocks.length === 0 || clocks.some((held) => held.length === 0)) {
    throw new Error("a row to look for holds no item, so no answer could fail");
  }
  return clocks.flat();
}

/** Of the item clocks `rows` hold, the ones no update of the document `id`'s `doc_updates` holds:
 *  none where Postgres holds every edit of the rows. */
export async function clocksNotStored(
  id: string,
  rows: readonly Pick<StoredEditRow, "update">[]
): Promise<string[]> {
  const wanted = rowClocks(rows);
  const stored = new Set((await storedUpdates(id)).flatMap(itemClocks));
  return wanted.filter((clock) => !stored.has(clock));
}

/** Of `rows`, the ones holding an item no update of the document `id`'s `doc_updates` holds: the
 *  rows a page that applies them takes something new from, and so records again as its own. */
export async function rowsNotStored<Row extends Pick<StoredEditRow, "update">>(
  id: string,
  rows: readonly Row[]
): Promise<Row[]> {
  const stored = new Set((await storedUpdates(id)).flatMap(itemClocks));
  return rows.filter((row) =>
    itemClocks(Uint8Array.from(row.update)).some((clock) => !stored.has(clock))
  );
}

/** Of the item clocks `rows` hold, the ones neither the document `id`'s `doc_updates` nor any row
 *  the store of `page`'s origin holds of it, of any client, holds: none where each edit of the
 *  rows is stored or saved. A row a page records again holds the same items under their own
 *  client, so its copy counts. */
export async function clocksNotKept(
  page: Page,
  id: string,
  rows: readonly Pick<StoredEditRow, "update">[]
): Promise<string[]> {
  const wanted = rowClocks(rows);
  const kept = new Set([
    ...(await storedUpdates(id)).flatMap(itemClocks),
    ...(await storedRows(page, id)).flatMap((row) => itemClocks(Uint8Array.from(row.update))),
  ]);
  return wanted.filter((clock) => !kept.has(clock));
}

/** Holds every by-id text read `page` makes of document `id` from now until `release`, which lets
 *  the held reads and every later one through. A page that meets a 4410 reads the text again at
 *  once (`readAfterRefusal`), so a row that changes the document between that close and the read
 *  holds the read here. */
export async function holdTextReads(
  page: Page,
  id: string
): Promise<{ held: () => number; release: () => Promise<void> }> {
  const pattern = new RegExp(`/api/v1/artifacts/${id}/text(\\?|$)`, "u");
  const held: Route[] = [];
  let releasing = false;
  const handler = async (route: Route) => {
    if (releasing || route.request().method() !== "GET") await route.continue();
    else held.push(route);
  };
  await page.route(pattern, handler);
  return {
    held: () => held.length,
    release: async () => {
      releasing = true;
      for (const route of held.splice(0)) await route.continue();
      await page.unroute(pattern, handler);
    },
  };
}

/** The document `id` as the updates its `doc_updates` holds build it. */
export async function storedDocument(id: string): Promise<Y.Doc> {
  const doc = new Y.Doc();
  for (const update of await storedUpdates(id)) Y.applyUpdate(doc, update);
  return doc;
}

/** The document's tree as the updates its `doc_updates` holds build it, as Yjs writes the tree
 *  out: each block's text with its tags, so a typed run of text reads as one string. */
export async function storedTree(id: string): Promise<string> {
  return (await storedDocument(id)).getXmlFragment("prosemirror").toString();
}

/** The text `rows` insert, each row's in its order, joined: what a person typed into them. */
export function insertedText(rows: readonly Pick<StoredEditRow, "update">[]): string {
  return rows
    .flatMap((row) => Y.decodeUpdate(Uint8Array.from(row.update)).structs)
    .map((struct) =>
      struct instanceof Y.Item && struct.content instanceof Y.ContentString
        ? struct.content.str
        : ""
    )
    .join("");
}

/** What one of a page's document sockets carried, as `recordDocumentSockets` records it. */
export interface DocumentSocketRecord {
  readonly url: string;
  /** The Yjs update of each Update frame the page sent on the socket, as hex, in order. */
  readonly sentUpdates: readonly string[];
  /** Each SyncStatus answer the socket received, in order: 1 applied, 0 not applied. */
  readonly statuses: readonly number[];
  /** The code the socket closed with, or null while it is open. */
  readonly closedWith: number | null;
}

declare global {
  interface Window {
    __documentSocketRecords?: DocumentSocketRecord[];
    /** Text `recordDocumentSockets` types into the focused editor in the task in which the next
     *  document socket closes, before any other listener of that close runs. */
    __typeOnDocumentSocketClose?: string;
    /** Text `recordDocumentSockets` types into the focused editor in the task in which the live
     *  socket delivers the next `artifact.removed` event, before the page's own listener of that
     *  frame runs. */
    __typeOnDocumentRemovedEvent?: string;
  }
}

/** y-protocols' `messageYjsUpdate`, the sync message an Update frame carries; the package is the
 *  editor's, which this package does not resolve. */
const SYNC_UPDATE = 2;

/** Reads what each document socket of a page carried so far (`recordDocumentSockets`). */
export type DocumentSocketReader = () => Promise<DocumentSocketRecord[]>;

/**
 * Records, from before `page` loads, what each document socket it opens carries: the updates the
 * page sends, the SyncStatus answers it receives and the code it closes with
 * (`DocumentSocketRecord`), read with the reader this answers. The page's sockets are subclasses
 * of the `WebSocket` they find when their connection opens (`createDocumentConnection`), so the
 * subclass installed here sees each frame the page sends, each frame it receives before the
 * provider does, and its close first. Where `window.__typeOnDocumentSocketClose` holds text, that
 * close types it into the focused editor (`document.execCommand("insertText")`, the input a key
 * makes) in the close's own task: a character typed in the same browser task as the close. Where
 * `window.__typeOnDocumentRemovedEvent` holds text, the live socket's frame that carries an
 * `artifact.removed` event types it the same way, in that frame's own task, before the page reads
 * the frame.
 */
export async function recordDocumentSockets(page: Page): Promise<DocumentSocketReader> {
  await page.addInitScript(
    (types: { sync: number; syncStatus: number; update: number }) => {
      type Record = {
        closedWith: number | null;
        sentUpdates: string[];
        statuses: number[];
        url: string;
      };
      const records: Record[] = [];
      window.__documentSocketRecords = records;
      // A frame is the document's name, a varString, then its message type and its fields.
      const reader = (bytes: Uint8Array) => {
        let at = 0;
        const varUint = (): number => {
          let value = 0;
          for (let shift = 0; ; shift += 7) {
            const byte = bytes[at] ?? 0;
            at += 1;
            value += (byte & 0x7f) * 2 ** shift;
            if (byte < 0x80) return value;
          }
        };
        const field = (): Uint8Array => {
          const length = varUint();
          at += length;
          return bytes.subarray(at - length, at);
        };
        return { field, varUint };
      };
      const hex = (bytes: Uint8Array) =>
        Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
      const Native = window.WebSocket;
      window.WebSocket = class extends Native {
        readonly record: Record | undefined;
        constructor(url: string | URL, protocols?: string | string[]) {
          super(url, protocols);
          if (new URL(String(url), location.href).pathname === "/ws/live") {
            this.addEventListener("message", (event: MessageEvent) => {
              const typed = window.__typeOnDocumentRemovedEvent;
              if (typed === undefined || !String(event.data).includes('"artifact.removed"')) return;
              window.__typeOnDocumentRemovedEvent = undefined;
              document.execCommand("insertText", false, typed);
            });
          }
          if (!new URL(String(url), location.href).pathname.startsWith("/ws/doc/")) return;
          const record: Record = {
            closedWith: null,
            sentUpdates: [],
            statuses: [],
            url: String(url),
          };
          this.record = record;
          records.push(record);
          this.addEventListener("message", (event: MessageEvent) => {
            if (!(event.data instanceof ArrayBuffer)) return;
            const frame = reader(new Uint8Array(event.data));
            frame.field();
            if (frame.varUint() === types.syncStatus) record.statuses.push(frame.varUint());
          });
          this.addEventListener("close", (event: CloseEvent) => {
            record.closedWith = event.code;
            const typed = window.__typeOnDocumentSocketClose;
            if (typed === undefined) return;
            window.__typeOnDocumentSocketClose = undefined;
            document.execCommand("insertText", false, typed);
          });
        }

        override send(data: Parameters<WebSocket["send"]>[0]): void {
          super.send(data);
          if (this.record === undefined || !(data instanceof Uint8Array)) return;
          const frame = reader(data);
          frame.field();
          if (frame.varUint() === types.sync && frame.varUint() === types.update) {
            this.record.sentUpdates.push(hex(frame.field()));
          }
        }
      };
    },
    { sync: MessageType.Sync, syncStatus: MessageType.SyncStatus, update: SYNC_UPDATE }
  );
  return () => page.evaluate(() => window.__documentSocketRecords ?? []);
}
