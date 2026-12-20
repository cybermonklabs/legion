/** What the witness reads of each process and each page: the room's verdict, the process's own
 *  test hooks, the Markdown it serves, a page's tree, read-only state and pending edits, and a
 *  fresh reader's admission and tree.
 *
 *  Every read names the process it reads. A read of the API goes through the round-robin proxy
 *  pinned to that process (`pinnedTo`, `e2e/harness-processes.ts`). A test hook does not: the
 *  proxy sends every `/_test/` request to both processes (`e2e/round-robin-proxy.ts`), so a hook
 *  of one process is read on that process's own port, with the dashboard's `Host`, which the
 *  server's host fence requires and a `fetch` cannot set, through `node:http`. A page is a
 *  browser context pinned to its process (`dispatch-e2e-process`), whose document socket runs
 *  through a `DocWire` (`doc-wire.ts`).
 *
 *  The agent bearer and the session cookies these reads carry never reach what they answer: a
 *  read answers statuses, codes, Markdown and trees, never a request's headers. */

import { type ChildProcessWithoutNullStreams, spawn } from "node:child_process";
import { request } from "node:http";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";

import { DISPATCH_ASKS_HEADER } from "@legion/contracts";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type { EditorView } from "@legion/proof-editor/testing";

import { baseUrl, e2eAgentToken } from "../api";
import { connectedDot, documentEditor } from "../editor";
import { harnessPorts } from "../harness-ports";
import {
  apiPinCookie,
  binaryB,
  type DispatchProcess,
  harnessProcessCount,
  pagePinCookie,
  pinnedTo,
  processPinCookie,
} from "../harness-processes";
import { settledValue } from "../settled";
import { type Browser, type BrowserContext, expect, type Page } from "../test";
import { keepDocumentView } from "../unread-caret";
import { signIn } from "../users";
import { type DocWire, installDocWire, summariseUpdate, type UpdateSummary } from "./doc-wire";
import type { CellContentRule } from "./judge";
import { pageOrigin } from "./page-origin";

/** What a hook or a read answered: its status and its body as JSON, or as text where it is none. */
export interface Answer {
  readonly status: number;
  readonly body: unknown;
}

function parsed(text: string): unknown {
  try {
    return text === "" ? null : JSON.parse(text);
  } catch {
    return text;
  }
}

/** The port `process` itself listens on: Dispatch A's or B's in two-process mode, the one
 *  server's otherwise. */
function directPort(process: DispatchProcess): number {
  const ports = harnessPorts();
  if (harnessProcessCount === 1) return ports.dispatch.port;
  return process === "a" ? ports.dispatchA.port : ports.dispatchB.port;
}

/** Calls the test hook at `path` on `process` alone, as the agent the harness seeds as, within
 *  `timeoutMs`, sending `body` as JSON where it is given. */
export function processHook(
  process: DispatchProcess,
  method: "GET" | "PUT" | "DELETE" | "POST",
  path: string,
  { body, timeoutMs = 30_000 }: { body?: object; timeoutMs?: number } = {}
): Promise<Answer> {
  return hookAt(
    { host: new URL(baseUrl).host, label: process, port: directPort(process) },
    method,
    path,
    { body, timeoutMs }
  );
}

/** A process-local hook's listener and the dashboard host its server accepts. */
export interface HookTarget {
  readonly port: number;
  readonly host: string;
  readonly label: string;
}

/** Calls a hook directly on the caller's port, without passing through the round-robin proxy. */
export function hookAt(
  { port, host, label }: HookTarget,
  method: "GET" | "PUT" | "DELETE" | "POST",
  path: string,
  { body, timeoutMs = 30_000 }: { body?: object; timeoutMs?: number } = {}
): Promise<Answer> {
  const sent = body === undefined ? undefined : JSON.stringify(body);
  const { promise, reject, resolve } = Promise.withResolvers<Answer>();
  const call = request(
    {
      headers: {
        Authorization: `Bearer ${e2eAgentToken}`,
        ...(sent === undefined ? {} : { "Content-Length": Buffer.byteLength(sent) }),
        "Content-Type": "application/json",
        Host: host,
      },
      host: "127.0.0.1",
      method,
      path,
      port,
      timeout: timeoutMs,
    },
    (response) => {
      let text = "";
      response.setEncoding("utf8");
      response.on("data", (chunk: string) => {
        text += chunk;
      });
      response.on("end", () => resolve({ body: parsed(text), status: response.statusCode ?? 0 }));
      response.on("error", reject);
    }
  );
  call.on("timeout", () => call.destroy(new Error(`${method} ${path} on ${label} timed out`)));
  call.on("error", reject);
  call.end(sent);
  return promise;
}

const pausePath = (artifactId: string) =>
  `/api/v1/artifacts/${artifactId}/_test/live-write-pauses/after-first-append`;

/** What a pause hook answered about a parked write: its `parked`, refused where the hook answered
 *  anything else. */
function parkedOf(answer: Answer, what: string): boolean {
  const parked = (answer.body as { parked?: unknown } | null)?.parked;
  if (answer.status !== 200 || typeof parked !== "boolean") {
    throw new Error(`${what} answered ${answer.status}: ${JSON.stringify(answer.body)}`);
  }
  return parked;
}

/** Arms `process`'s pause of the document's next live write after its first append, while that
 *  write's transaction holds the document's lock (`docs.PauseAfterFirstAppend`). */
export async function armAppendPause(artifactId: string, process: DispatchProcess): Promise<void> {
  const answer = await processHook(process, "PUT", pausePath(artifactId));
  if (answer.status !== 204) {
    const body = JSON.stringify(answer.body);
    throw new Error(`arming ${process}'s append pause answered ${answer.status}: ${body}`);
  }
}

/** Whether a write has parked at `process`'s armed pause within `wait` (a Go duration). */
export async function appendParked(
  artifactId: string,
  process: DispatchProcess,
  wait: string
): Promise<boolean> {
  const path = `${pausePath(artifactId)}?wait=${wait}`;
  const answer = await processHook(process, "GET", path, { timeoutMs: 60_000 });
  return parkedOf(answer, `the wait for ${process}'s append pause`);
}

/** Disarms `process`'s pause and lets a write parked there go on; answers whether one had. */
export async function releaseAppendPause(
  artifactId: string,
  process: DispatchProcess
): Promise<boolean> {
  const answer = await processHook(process, "DELETE", pausePath(artifactId));
  return parkedOf(answer, `releasing ${process}'s append pause`);
}

/** What `process` did with the document's rooms (`GET .../_test/room-counters`). */
export function roomCounters(artifactId: string, process: DispatchProcess): Promise<Answer> {
  return processHook(process, "GET", `/api/v1/artifacts/${artifactId}/_test/room-counters`);
}

/** What `process`'s schema-admission re-check did since it started
 *  (`GET /api/v1/artifacts/_test/schema-rechecks`): its passes, the writable document sockets they
 *  closed, and the live window that paces them, in milliseconds. */
export interface SchemaRechecks {
  readonly passes: number;
  readonly closed: number;
  readonly live_window_ms: number;
}

/** Reads `process`'s re-check counts (`SchemaRechecks`), or null where it serves none: a build
 *  before the count has no such route, which its router answers 404 or 405, as does a server whose
 *  test hooks are off. Any other answer is refused. */
export async function schemaRechecks(process: DispatchProcess): Promise<SchemaRechecks | null> {
  const answer = await processHook(process, "GET", "/api/v1/artifacts/_test/schema-rechecks");
  if (answer.status === 404 || answer.status === 405) return null;
  const body = answer.body as Partial<SchemaRechecks> | null;
  if (
    answer.status !== 200 ||
    typeof body?.passes !== "number" ||
    typeof body.closed !== "number" ||
    typeof body.live_window_ms !== "number"
  ) {
    throw new Error(
      `process ${process} answered its schema re-check counts ${answer.status} ${JSON.stringify(answer.body)}`
    );
  }
  return { closed: body.closed, live_window_ms: body.live_window_ms, passes: body.passes };
}

/** One read of the document's live text on one process: its status, the error code of a refusal,
 *  and the Markdown and version of an answer. */
export interface TextRead {
  readonly status: number;
  readonly code?: string;
  readonly error?: string;
  readonly markdown?: string;
  readonly version?: number | null;
}

/** Reads `GET /api/v1/artifacts/{id}/text` on `process`, as the dashboard reads it, answering a
 *  refusal as what it is rather than throwing: the room's verdict is the status and the code. */
export async function readText(artifactId: string, process: DispatchProcess): Promise<TextRead> {
  const response = await fetch(new URL(`/api/v1/artifacts/${artifactId}/text`, baseUrl), {
    headers: {
      Authorization: `Bearer ${e2eAgentToken}`,
      [DISPATCH_ASKS_HEADER]: "1",
      ...pinnedTo(process),
    },
  });
  const body = parsed(await response.text()) as Record<string, unknown> | string | null;
  const field = (name: string) =>
    typeof body === "object" && body !== null ? body[name] : undefined;
  const code = field("code");
  const error = field("error");
  const markdown = field("markdown");
  const version = field("version");
  return {
    status: response.status,
    ...(typeof code === "string" ? { code } : {}),
    ...(typeof error === "string" ? { error } : {}),
    ...(typeof markdown === "string" ? { markdown } : {}),
    ...(typeof version === "number" || version === null ? { version } : {}),
  };
}

/** The newest stored version of the document on `process`, with its Markdown, or the read's
 *  status where it refused. */
export interface VersionRead {
  readonly status: number;
  readonly number?: number;
  readonly markdown?: string;
}

async function agentGet(path: string, process: DispatchProcess): Promise<Answer> {
  const response = await fetch(new URL(path, baseUrl), {
    headers: { Authorization: `Bearer ${e2eAgentToken}`, ...pinnedTo(process) },
  });
  return { body: parsed(await response.text()), status: response.status };
}

export async function newestVersion(
  artifactId: string,
  process: DispatchProcess
): Promise<VersionRead> {
  const artifact = await agentGet(`/api/v1/artifacts/${artifactId}`, process);
  const versions = (artifact.body as { versions?: { number?: unknown }[] } | null)?.versions ?? [];
  const numbers = versions.map((version) => version.number).filter((n) => typeof n === "number");
  if (artifact.status !== 200 || numbers.length === 0) return { status: artifact.status };
  const newest = Math.max(...numbers);
  const version = await agentGet(`/api/v1/artifacts/${artifactId}/versions/${newest}`, process);
  const markdown = (version.body as { markdown?: unknown } | null)?.markdown;
  return {
    number: newest,
    status: version.status,
    ...(typeof markdown === "string" ? { markdown } : {}),
  };
}

/** What `process` answers it serves: the commit its `/healthz` names (null for a build nothing
 *  stamped, as `e2e/run-server.sh`'s is) and the entry chunk of the dashboard build it serves. */
export async function servingBuild(
  process: DispatchProcess
): Promise<{ readonly commit: string | null; readonly dashboardEntry: string | null }> {
  const health = await agentGet("/healthz", process);
  const builds = await agentGet("/api/v1/dashboard/builds", process);
  const commit = (health.body as { commit?: unknown } | null)?.commit;
  const serving = (builds.body as { serving?: unknown } | null)?.serving;
  return {
    commit: typeof commit === "string" ? commit : null,
    dashboardEntry: typeof serving === "string" ? serving : null,
  };
}

/** The worker's one headless reader (`markdown-tree.ts`, run with bun), with the reads it owes by
 *  request id. */
interface HeadlessReader {
  readonly child: ChildProcessWithoutNullStreams;
  readonly owed: Map<number, { resolve(tree: DocumentJSON): void; reject(error: Error): void }>;
  next: number;
}

/** The worker's reader: undefined until the first read, and again once the reader has exited. */
let reader: HeadlessReader | undefined;

/** Each Markdown this worker has read, with its tree: a fixture's Markdown is read once for every
 *  row of its case, and the engine answers one Markdown one way. */
const trees = new Map<string, Promise<DocumentJSON>>();

function headlessReader(): HeadlessReader {
  if (reader !== undefined) return reader;
  const script = fileURLToPath(new URL("./markdown-tree.ts", import.meta.url));
  const child = spawn("bun", [script], { stdio: ["pipe", "pipe", "pipe"] });
  const started: HeadlessReader = { child, next: 0, owed: new Map() };
  let errors = "";
  const fail = (error: Error) => {
    if (reader === started) reader = undefined;
    for (const owed of started.owed.values()) owed.reject(error);
    started.owed.clear();
  };
  child.stderr.setEncoding("utf8");
  child.stderr.on("data", (chunk: string) => {
    errors += chunk;
  });
  createInterface({ input: child.stdout }).on("line", (line) => {
    const answer = JSON.parse(line) as { id: number; tree?: DocumentJSON; error?: string };
    const owed = started.owed.get(answer.id);
    started.owed.delete(answer.id);
    if (answer.tree === undefined)
      owed?.reject(new Error(`the Markdown tree read failed: ${answer.error}`));
    else owed?.resolve(answer.tree);
  });
  child.on("error", fail);
  child.on("exit", (code, signal) =>
    fail(new Error(`the Markdown reader exited ${code ?? signal}: ${errors.trim()}`))
  );
  child.stdin.on("error", () => {});
  // The reader lives as long as the worker, and ends at its stdin's end when the worker does: no
  // handle of it keeps the worker running.
  child.unref();
  for (const pipe of [child.stdin, child.stdout, child.stderr]) {
    if ("unref" in pipe && typeof pipe.unref === "function") pipe.unref();
  }
  reader = started;
  return started;
}

/** The headless engine's tree of `markdown`, as a page that loads it starts from, read by the
 *  worker's one headless reader within `timeoutMs`. A read past it ends the reader, whose other
 *  reads fail with it, and the next read starts another. */
export function markdownTree(markdown: string, timeoutMs = 60_000): Promise<DocumentJSON> {
  const kept = trees.get(markdown);
  if (kept !== undefined) return kept;
  const serving = headlessReader();
  const id = serving.next++;
  const { promise, reject, resolve } = Promise.withResolvers<DocumentJSON>();
  const timer = setTimeout(() => {
    serving.child.kill("SIGKILL");
    reject(new Error(`the Markdown tree read did not end within ${timeoutMs} ms`));
  }, timeoutMs);
  serving.owed.set(id, {
    reject: (error) => {
      clearTimeout(timer);
      reject(error);
    },
    resolve: (tree) => {
      clearTimeout(timer);
      resolve(tree);
    },
  });
  serving.child.stdin.write(`${JSON.stringify({ id, markdown })}\n`);
  trees.set(markdown, promise);
  promise.catch(() => trees.delete(markdown));
  return promise;
}

/** A page of the document, its context pinned to one process, its document socket on a wire. */
export interface DocumentPage {
  readonly label: string;
  readonly process: DispatchProcess;
  readonly context: BrowserContext;
  readonly page: Page;
  readonly wire: DocWire;
}

/** Opens issue `issueKey`'s spec as `login` in a fresh context pinned to `process`, its socket on
 *  a wire named `label`, installed before the first navigation. A fresh context holds no
 *  IndexedDB, so the page restores no pending edit. A context whose page could not be opened is
 *  closed before the failure is thrown. */
export async function openDocumentPage(
  browser: Browser,
  options: {
    readonly label: string;
    readonly process: DispatchProcess;
    /** Where the page assets come from; its socket and API still go to `process`. */
    readonly pageFrom?: DispatchProcess;
    readonly login: string;
    readonly issueKey: string;
  }
): Promise<DocumentPage> {
  const origin = pageOrigin(options.process, options.pageFrom, binaryB !== undefined);
  const context = await browser.newContext();
  try {
    await context.addCookies([
      { name: processPinCookie, url: baseUrl, value: options.process },
      { name: pagePinCookie, url: baseUrl, value: origin },
      { name: apiPinCookie, url: baseUrl, value: options.process },
    ]);
    await signIn(context, options.login);
    const page = await context.newPage();
    const wire = await installDocWire(page, options.label);
    wire.expectNavigation();
    await page.goto(`/issues/${options.issueKey}/spec`);
    return { context, label: options.label, page, process: options.process, wire };
  } catch (error) {
    await context.close().catch(() => undefined);
    throw error;
  }
}

/** How the server answered a page's current connection: the scope it granted, whether it sent
 *  the room's state, and the close it sent instead, where it did. */
export interface Admission {
  readonly connection: string | undefined;
  readonly scope?: string;
  readonly synced: boolean;
  readonly closed?: { readonly code?: number; readonly reason?: string; readonly means?: string };
}

/** How the server has answered `wire`'s current connection so far. */
export function admissionOf(wire: DocWire): Admission {
  const connection = wire.current();
  const scope = wire.admissions
    .filter((admission) => admission.connection === connection)
    .at(-1)?.scope;
  const synced = wire.frames.some(
    (frame) =>
      frame.connection === connection &&
      frame.direction === "in" &&
      frame.frame.kind === "sync" &&
      frame.frame.step === "step2"
  );
  const close = wire.closes
    .filter((candidate) => candidate.connection === connection && candidate.by === "server")
    .at(-1);
  return {
    connection,
    synced,
    ...(scope === undefined ? {} : { scope }),
    ...(close === undefined
      ? {}
      : { closed: { code: close.code, means: close.means, reason: close.reason } }),
  };
}

/** Whether the server has answered `wire`'s current connection: admitted it and sent it the room's
 *  state, or closed it. `replaced` is a connection the page held before, which stays `current`
 *  until the page opens its next: while it does, no answer counts. */
export function admissionAnswered(wire: DocWire, replaced?: string): boolean {
  const admission = admissionOf(wire);
  if (replaced !== undefined && admission.connection === replaced) return false;
  return (admission.scope !== undefined && admission.synced) || admission.closed !== undefined;
}

/** Waits, within `timeoutMs`, until the server has admitted `wire`'s current connection and sent
 *  it the room's state, or closed it; answers how it answered. `replaced` is the connection the
 *  page held before a reload, which stays `current` until the reloaded page opens its own: the
 *  wait answers only for a connection other than it, a refused one included. */
export async function awaitAdmission(
  wire: DocWire,
  timeoutMs: number,
  replaced?: string
): Promise<Admission> {
  const after = replaced === undefined ? "" : ` on a connection after ${replaced}`;
  await expect
    .poll(() => admissionAnswered(wire, replaced), {
      intervals: [50, 100, 250, 500],
      message: `the server answered ${wire.page}'s document socket${after}`,
      timeout: timeoutMs,
    })
    .toBe(true);
  return admissionOf(wire);
}

/** The page's own document, as its ProseMirror view holds it (`keepDocumentView`, which reads the
 *  view through Chromium's DevTools protocol), read until two reads a poll apart agree. */
export async function pageTree(page: Page): Promise<DocumentJSON> {
  await expect(documentEditor(page)).toBeVisible();
  await keepDocumentView(page);
  return settledValue(`the document tree of ${page.url()}`, () =>
    page.evaluate(() => {
      const view = window.__unreadCaretView as unknown as
        | { state: { doc: { toJSON(): unknown } } }
        | undefined;
      if (view === undefined) throw new Error("no document view is kept on the page");
      return view.state.doc.toJSON() as DocumentJSON;
    })
  );
}

/** The live schema's cell rule, without constructing an invalid cell or dispatching anything.
 *  A second paragraph is tested through the content match, not by bypassing createChecked. */
export async function cellContentRule(page: Page): Promise<CellContentRule> {
  await keepDocumentView(page);
  return settledValue("the document editor's cell content rule", () =>
    page.evaluate(() => {
      const view = window.__unreadCaretView as unknown as EditorView | undefined;
      if (view === undefined) throw new Error("no document view is kept on the page");
      const { table_cell: cell, paragraph } = view.state.schema.nodes;
      if (cell === undefined || paragraph === undefined) {
        throw new Error("the cell schema is absent");
      }
      const one = cell.contentMatch.matchType(paragraph);
      const two = one?.matchType(paragraph);
      return {
        content: cell.spec.content ?? null,
        oneParagraph: one?.validEnd ?? false,
        twoParagraphs: two?.validEnd ?? false,
      };
    })
  );
}

/** A page's `data-read-only` on its document (`ProofDocument.tsx`), null where it drew none, and
 *  how many connection dots it draws that read connected, at the moment of the read. */
export interface PageAccess {
  readonly readOnly: string | null;
  readonly connected: number;
}

/** The page's access to its document now (`PageAccess`). */
export async function pageAccess(page: Page): Promise<PageAccess> {
  const readOnly = await page
    .getByRole("article", { name: "Document" })
    .getAttribute("data-read-only", { timeout: 5_000 })
    .catch(() => null);
  const connected = await connectedDot(page).count();
  return { connected, readOnly };
}

/** One edit the page's IndexedDB store still holds (`packages/proof-editor/src/pending-edits.ts`):
 *  its key, when it was recorded, and the update. */
export interface PendingRow {
  readonly clientId: number;
  readonly seq: number;
  readonly at: number;
  readonly update: UpdateSummary;
}

/** A pending-edit row as the page reads it out of IndexedDB, its update as bytes. */
interface StoredEdit {
  readonly clientId: number;
  readonly seq: number;
  readonly at: number;
  readonly update: number[];
}

/** A pending-edit row as IndexedDB holds it (`PendingRow` of `pending-edits.ts`). */
interface KeptEdit extends Omit<StoredEdit, "update"> {
  readonly update: Uint8Array;
}

/** Every edit of `artifactId` the page's pending-edit store holds, from every client, in either
 *  key form: a build before the kept rows keys a row by the document's id, and this tree's pages
 *  by `"\u0001"` and the id (`pending-edits.ts`). A page that never opened the store holds none,
 *  and the read opens no database it would then find empty of the store its own open creates. */
export async function pendingRows(page: Page, artifactId: string): Promise<PendingRow[]> {
  const rows = await page.evaluate(async (id): Promise<StoredEdit[]> => {
    const name = "dispatch-pending-edits";
    const known = await indexedDB.databases();
    if (!known.some((database) => database.name === name)) return [];
    const opened = Promise.withResolvers<IDBDatabase>();
    const opening = indexedDB.open(name);
    opening.onerror = () => opened.reject(opening.error);
    opening.onsuccess = () => opened.resolve(opening.result);
    const database = await opened.promise;
    try {
      if (!database.objectStoreNames.contains("edits")) return [];
      const store = database.transaction("edits", "readonly").objectStore("edits");
      const forms = [id, `\u0001${id}`].map((storedId) => {
        const read = Promise.withResolvers<StoredEdit[]>();
        const reading = store.getAll(IDBKeyRange.bound([storedId], [storedId, []]));
        reading.onerror = () => read.reject(reading.error);
        reading.onsuccess = () => {
          const found = reading.result as KeptEdit[];
          read.resolve(
            found.map((row) => ({
              at: row.at,
              clientId: row.clientId,
              seq: row.seq,
              update: Array.from(row.update),
            }))
          );
        };
        return read.promise;
      });
      return (await Promise.all(forms)).flat();
    } finally {
      database.close();
    }
  }, artifactId);
  return rows.map((row) => ({
    at: row.at,
    clientId: row.clientId,
    seq: row.seq,
    update: summariseUpdate(Uint8Array.from(row.update)),
  }));
}

/** Every websocket the round-robin proxy relayed, with the process it went to; none with one
 *  process, which runs no proxy. */
export async function proxiedSockets(): Promise<unknown[]> {
  if (harnessProcessCount === 1) return [];
  const response = await fetch(new URL("/_proxy/sockets", baseUrl));
  return (await response.json()) as unknown[];
}
