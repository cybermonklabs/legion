import { request } from "node:http";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { baseUrl, e2eAgentToken } from "../api";
import { documentEditor } from "../editor";
import { harnessPorts } from "../harness-ports";
import { type DispatchProcess, harnessProcessCount, processPinCookie } from "../harness-processes";
import { settledValue } from "../settled";
import { type Browser, type BrowserContext, expect, type Page } from "../test";
import { keepDocumentView } from "../unread-caret";
import { signIn } from "../users";
import { type DocWire, installDocWire } from "./doc-wire";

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
  const deadline = AbortSignal.timeout(timeoutMs);
  const timedOut = `${method} ${path} on ${label} timed out`;
  const failed = (error: Error) =>
    reject(deadline.aborted ? new Error(timedOut, { cause: error }) : error);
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
      signal: deadline,
      timeout: timeoutMs,
    },
    (response) => {
      let text = "";
      response.setEncoding("utf8");
      response.on("data", (chunk: string) => {
        text += chunk;
      });
      response.on("end", () => resolve({ body: parsed(text), status: response.statusCode ?? 0 }));
      response.on("error", failed);
    }
  );
  call.on("timeout", () => call.destroy(new Error(timedOut)));
  call.on("error", failed);
  call.end(sent);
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
    return { context, label: options.label, page, process: options.process, wire };
  } catch (error) {
    await context.close().catch(() => undefined);
    throw error;
  }
}

export interface Admission {
  readonly connection: string | undefined;
  readonly scope?: string;
  readonly synced: boolean;
  readonly closed?: { readonly code?: number; readonly reason?: string; readonly means?: string };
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
      : { closed: { code: close.code, means: close.means, reason: close.reason } }),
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

export async function proxiedSockets(): Promise<unknown[]> {
  if (harnessProcessCount === 1) return [];
  const response = await fetch(new URL("/_proxy/sockets", baseUrl));
  return (await response.json()) as unknown[];
}
