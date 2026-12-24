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
  type DispatchProcess,
  harnessProcessCount,
  pinnedTo,
  processPinCookie,
  responseAttributionHeader,
} from "../harness-processes";
import { settledValue } from "../settled";
import { type Browser, type BrowserContext, expect, type Page } from "../test";
import { keepDocumentView } from "../unread-caret";
import { signIn } from "../users";
import { type DocWire, installDocWire, summariseUpdate, type UpdateSummary } from "./doc-wire";
import type { CellContentRule } from "./judge";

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

function directPort(process: DispatchProcess): number {
  const ports = harnessPorts();
  if (harnessProcessCount === 1) return ports.dispatch.port;
  return process === "a" ? ports.dispatchA.port : ports.dispatchB.port;
}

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

interface HookTarget {
  readonly port: number;
  readonly host: string;
  readonly label: string;
}

function hookAt(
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

function parkedOf(answer: Answer, what: string): boolean {
  const parked = (answer.body as { parked?: unknown } | null)?.parked;
  if (answer.status !== 200 || typeof parked !== "boolean") {
    throw new Error(`${what} answered ${answer.status}: ${JSON.stringify(answer.body)}`);
  }
  return parked;
}

export async function armAppendPause(artifactId: string, process: DispatchProcess): Promise<void> {
  const answer = await processHook(process, "PUT", pausePath(artifactId));
  if (answer.status !== 204) {
    const body = JSON.stringify(answer.body);
    throw new Error(`arming ${process}'s append pause answered ${answer.status}: ${body}`);
  }
}

export async function appendParked(
  artifactId: string,
  process: DispatchProcess,
  wait: string
): Promise<boolean> {
  const path = `${pausePath(artifactId)}?wait=${wait}`;
  const answer = await processHook(process, "GET", path, { timeoutMs: 60_000 });
  return parkedOf(answer, `the wait for ${process}'s append pause`);
}

export async function releaseAppendPause(
  artifactId: string,
  process: DispatchProcess
): Promise<boolean> {
  const answer = await processHook(process, "DELETE", pausePath(artifactId));
  return parkedOf(answer, `releasing ${process}'s append pause`);
}

export function roomCounters(artifactId: string, process: DispatchProcess): Promise<Answer> {
  return processHook(process, "GET", `/api/v1/artifacts/${artifactId}/_test/room-counters`);
}

export interface SchemaRechecks {
  readonly passes: number;
  readonly closed: number;
  readonly live_window_ms: number;
}

export async function schemaRechecks(process: DispatchProcess): Promise<SchemaRechecks> {
  const answer = await processHook(process, "GET", "/api/v1/artifacts/_test/schema-rechecks");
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
  return {
    closed: body.closed,
    live_window_ms: body.live_window_ms,
    passes: body.passes,
  };
}

export interface TextRead {
  readonly status: number;
  readonly code?: string;
  readonly error?: string;
  readonly markdown?: string;
  readonly version?: number | null;
}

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

export interface VersionRead {
  readonly status: number;
  readonly number?: number;
  readonly markdown?: string;
}

async function agentGet(
  path: string,
  process: DispatchProcess
): Promise<Answer & { readonly upstream: unknown }> {
  const response = await fetch(new URL(path, baseUrl), {
    headers: { Authorization: `Bearer ${e2eAgentToken}`, ...pinnedTo(process) },
  });
  const attribution = parsed(response.headers.get(responseAttributionHeader) ?? "") as {
    process?: unknown;
  } | null;
  return {
    body: parsed(await response.text()),
    status: response.status,
    upstream: attribution?.process,
  };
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

export async function servingBuild(process: DispatchProcess) {
  const health = await agentGet("/healthz", process);
  const builds = await agentGet("/api/v1/dashboard/builds", process);
  const commit = (health.body as { commit?: unknown } | null)?.commit;
  const serving = (builds.body as { serving?: unknown } | null)?.serving;
  return {
    commit: typeof commit === "string" ? commit : null,
    dashboardEntry: typeof serving === "string" ? serving : null,
    dashboardStatus: builds.status,
    dashboardUpstream: builds.upstream,
    healthStatus: health.status,
    healthUpstream: health.upstream,
  };
}

interface HeadlessReader {
  readonly child: ChildProcessWithoutNullStreams;
  readonly owed: Map<number, { resolve(tree: DocumentJSON): void; reject(error: Error): void }>;
  next: number;
}

let reader: HeadlessReader | undefined;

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
    const answer = JSON.parse(line) as {
      id: number;
      tree?: DocumentJSON;
      error?: string;
    };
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
  child.unref();
  for (const pipe of [child.stdin, child.stdout, child.stderr]) {
    if ("unref" in pipe && typeof pipe.unref === "function") pipe.unref();
  }
  reader = started;
  return started;
}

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

export interface DocumentPage {
  readonly label: string;
  readonly process: DispatchProcess;
  readonly context: BrowserContext;
  readonly page: Page;
  readonly wire: DocWire;
}

export async function openDocumentPage(
  browser: Browser,
  options: {
    readonly label: string;
    readonly process: DispatchProcess;
    readonly login: string;
    readonly issueKey: string;
  }
): Promise<DocumentPage> {
  const context = await browser.newContext();
  try {
    await context.addCookies([{ name: processPinCookie, url: baseUrl, value: options.process }]);
    await signIn(context, options.login);
    const page = await context.newPage();
    const wire = await installDocWire(page, options.label);
    wire.expectNavigation();
    await page.goto(`/issues/${options.issueKey}/spec`);
    return {
      context,
      label: options.label,
      page,
      process: options.process,
      wire,
    };
  } catch (error) {
    await context.close().catch(() => undefined);
    throw error;
  }
}

export interface Admission {
  readonly connection: string | undefined;
  readonly scope?: string;
  readonly synced: boolean;
  readonly closed?: {
    readonly code?: number;
    readonly reason?: string;
    readonly means?: string;
  };
}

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
      : {
          closed: {
            code: close.code,
            means: close.means,
            reason: close.reason,
          },
        }),
  };
}

export async function awaitAdmission(
  wire: DocWire,
  timeoutMs: number,
  replaced?: string
): Promise<Admission> {
  const after = replaced === undefined ? "" : ` on a connection after ${replaced}`;
  await expect
    .poll(
      () => {
        const admission = admissionOf(wire);
        if (replaced !== undefined && admission.connection === replaced) return false;
        const admitted = admission.scope !== undefined && admission.synced;
        return admitted || admission.closed !== undefined;
      },
      {
        intervals: [50, 100, 250, 500],
        message: `the server answered ${wire.page}'s document socket${after}`,
        timeout: timeoutMs,
      }
    )
    .toBe(true);
  return admissionOf(wire);
}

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

export interface PageAccess {
  readonly readOnly: string | null;
  readonly connected: number;
}

export async function pageAccess(page: Page): Promise<PageAccess> {
  const readOnly = await page
    .getByRole("article", { name: "Document" })
    .getAttribute("data-read-only", { timeout: 5_000 })
    .catch(() => null);
  const connected = await connectedDot(page).count();
  return { connected, readOnly };
}

export interface PendingRow {
  readonly clientId: number;
  readonly seq: number;
  readonly at: number;
  readonly update: UpdateSummary;
}

interface StoredEdit {
  readonly clientId: number;
  readonly seq: number;
  readonly at: number;
  readonly update: number[];
}

interface KeptEdit extends Omit<StoredEdit, "update"> {
  readonly update: Uint8Array;
}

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

export async function proxiedSockets(): Promise<unknown[]> {
  if (harnessProcessCount === 1) return [];
  const response = await fetch(new URL("/_proxy/sockets", baseUrl));
  return (await response.json()) as unknown[];
}
