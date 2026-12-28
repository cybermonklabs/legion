import { readFileSync } from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { runDispatchCli } from "@legion/envoy-client/dispatch-cli";
import { FRAGMENT_NAME } from "@legion/proof-editor/roots";
import { Y } from "@legion/proof-editor/sync-wire";
import { type Browser, expect, type Page } from "@playwright/test";
import { readRegistryForPhase } from "../acceptance/production-read";
import {
  isUpdateVersion,
  record,
  type ScenarioDocument,
  UnknownEvidence,
} from "../acceptance/production-read-evidence";
import {
  type RegistryBeforePhase,
  type RegistryEvidence,
  type RegistryPhase,
  registryAfterPhase,
  registryAfterProblem,
  registryEvidenceFresh,
  registryEvidenceOrdered,
} from "../acceptance/production-registry-evidence";
import { openBearerContext } from "../bearer-browser";
import { documentFrame } from "../document-frames";
import { connectedDot, documentEditor } from "../editor";
import { keptEditsPanel, storedRows } from "../kept-edits";
import { admits, servedSchemaNumbers } from "../schema-admission";
import {
  type RawSocketEvidence,
  rawDocumentSocket,
  updateReceiptHeader,
  updateReceiptsHeader,
  versionReceipt,
} from "../tools/raw-document-socket";
import { authenticationOutcome, watchDocumentSockets } from "../witness/doc-wire";

const uuid = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/u;
const limit = 15_000;
const seed = "Starting paragraph for the delete check.";

export class ScenarioSetupError extends Error {}

export type SafeDeleteScenarioContext = {
  origin: string;
  project: string;
  bearer: string;
  session: string;
  runId: string;
  directory: string;
};

type ScenarioMode = "deployment" | "test" | "staging";
type EditorRegistry = {
  site: SafeDeleteScenarioContext;
  phase: RegistryBeforePhase;
  deployment: boolean;
};

type HttpAnswer<T> = {
  status: number;
  code?: string;
  error?: string;
  body?: T;
  writeReceipts?: string[];
  recipientEnvelope?: boolean;
};
type LiveText = {
  markdown: string;
  unsettled: boolean;
  delete_count: number;
  document_delete: boolean;
};
type VersionText = { markdown: string };
type Check = { name: string; passed: boolean; observed: string };
type Texts = { A: string; B: string; C: string; D: string; E: string };
type Target = {
  artifactId: string;
  issueKey: string;
  slug: string;
  name: string;
  address: string;
  createdVersion: string;
};
type DocumentEvidence = {
  path: "page" | "cli";
  artifactId: string;
  issueKey: string;
  texts: Texts;
  checks: Check[];
  rawSocket: RawSocketEvidence;
  bReplay: RawSocketEvidence;
  registry?: ScenarioDocument["registry"];
  writeReceipts: string[];
  storage: "PENDING";
};
type IneligibleDocument = Pick<DocumentEvidence, "path" | "artifactId" | "issueKey" | "checks"> & {
  storage: "NOT_RUN";
};

function responseCode(body: { code?: unknown } | undefined): string | undefined {
  const code = body?.code;
  return typeof code === "string" && /^[A-Z][A-Z0-9_]{0,79}$/u.test(code) ? code : undefined;
}

async function http<T>(
  origin: string,
  path: string,
  init: RequestInit = {}
): Promise<HttpAnswer<T>> {
  try {
    const url = new URL(path, origin);
    if (url.origin !== origin) return { status: 0 };
    const response = await fetch(url, {
      ...init,
      redirect: "manual",
      signal: AbortSignal.timeout(limit),
    });
    const body = (await response.json().catch(() => undefined)) as
      | (T & { code?: unknown })
      | undefined;
    const wrote = response.headers.get(updateReceiptHeader)?.split(",");
    return {
      status: response.status,
      code: responseCode(body),
      body,
      ...(wrote?.every(isUpdateVersion) ? { writeReceipts: wrote } : {}),
    };
  } catch {
    return { status: 0 };
  }
}

function answerLine(answer: { status: number; code?: string }): string {
  return answer.status === 0
    ? "no response"
    : `HTTP ${answer.status}${answer.code === undefined ? "" : ` ${answer.code}`}`;
}

function authorized(bearer: string): Record<string, string> {
  return { Authorization: `Bearer ${bearer}`, [updateReceiptsHeader]: "1" };
}

function jsonWrite(method: string, headers: Record<string, string>, body: object): RequestInit {
  return {
    method,
    headers: { ...headers, "Content-Type": "application/json" },
    body: JSON.stringify(body),
  };
}

function api<T>(
  site: SafeDeleteScenarioContext,
  path: string,
  body?: object
): Promise<HttpAnswer<T>> {
  const headers = authorized(site.bearer);
  return http<T>(
    site.origin,
    path,
    body === undefined ? { headers } : jsonWrite("POST", headers, body)
  );
}

async function prepare(site: SafeDeleteScenarioContext, name: string): Promise<Target> {
  const actor = { kind: "session", id: site.session };
  const issue = await api<{ key: string }>(site, "/api/v1/issues", {
    project: site.project,
    title: name,
    force: true,
    actor,
  });
  const issueKey = issue.body?.key;
  if (
    issue.status !== 201 ||
    typeof issueKey !== "string" ||
    !issueKey.startsWith(`${site.project}-`) ||
    !/^[A-Z0-9_]+-[1-9][0-9]*$/u.test(issueKey)
  ) {
    throw new ScenarioSetupError(`New scratch issue: ${answerLine(issue)}`);
  }
  const made = await api<{ artifact: { id: string; slug: string } }>(
    site,
    `/api/v1/issues/${issueKey}/artifacts`,
    {
      name,
      actor,
      content: `${seed}\n`,
    }
  );
  const artifact = made.body?.artifact;
  if (
    made.status !== 201 ||
    artifact === undefined ||
    !uuid.test(artifact.id) ||
    !/^[a-z0-9][a-z0-9-]*$/u.test(artifact.slug)
  ) {
    throw new ScenarioSetupError(`New scratch document: ${answerLine(made)}`);
  }
  if (made.writeReceipts?.length !== 1 || made.writeReceipts[0] !== "1") {
    throw new ScenarioSetupError(
      "New scratch document did not acknowledge its first stored update"
    );
  }
  const { id, slug } = artifact;
  return {
    artifactId: id,
    createdVersion: made.writeReceipts[0],
    issueKey,
    slug,
    name,
    address: `${site.origin}/issues/${issueKey}/artifacts/${slug}`,
  };
}

async function cli(
  site: SafeDeleteScenarioContext,
  target: Target,
  command: string,
  flags: string[] = []
) {
  const path = `/api/v1/artifacts/${target.artifactId}`;
  let answer: HttpAnswer<unknown> = { status: 0 };
  let output = "";
  const fetchImpl: typeof fetch = Object.assign(
    async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(input instanceof Request ? input.url : input);
      if (url.origin !== site.origin) throw new Error("CLI requested another origin");
      const headers = new Headers(
        init?.headers ?? (input instanceof Request ? input.headers : undefined)
      );
      if (command === "doc-edit") headers.set(updateReceiptsHeader, "1");
      const response = await fetch(input, { ...init, headers, redirect: "manual" });
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      const isRead = command === "doc-read" && method === "GET" && url.pathname === `${path}/text`;
      const isWrite =
        method !== "GET" && (url.pathname === path || url.pathname.startsWith(`${path}/`));
      if (isRead || isWrite) {
        const body = response.headers.get("Content-Type")?.includes("application/json")
          ? ((await response
              .clone()
              .json()
              .catch(() => undefined)) as
              | {
                  code?: unknown;
                  error?: unknown;
                  value?: unknown;
                  write_recipients?: { items?: unknown };
                }
              | undefined)
          : undefined;
        const wrote = response.headers.get(updateReceiptHeader)?.split(",");
        answer = {
          status: response.status,
          code: responseCode(body),
          ...(typeof body?.error === "string" ? { error: body.error } : {}),
          recipientEnvelope:
            body?.value === null &&
            Array.isArray(body.write_recipients?.items) &&
            response.headers.get("Preference-Applied") ===
              'return=representation; include="dispatch-recipients"',
          ...(wrote?.every(isUpdateVersion) ? { writeReceipts: wrote } : {}),
        };
      }
      return response;
    },
    { preconnect: fetch.preconnect }
  );
  const exit = await runDispatchCli(
    [command, "--issue", target.issueKey, "--artifact", target.slug, ...flags],
    {
      DISPATCH_HOST: "omp",
      HOME: join(site.directory, "cli-home"),
      DISPATCH_STATE_DIR: join(site.directory, "cli-state"),
      DISPATCH_URL: site.origin,
      DISPATCH_TOKEN: site.bearer,
      DISPATCH_SESSION_ID: site.session,
    },
    {
      cwd: site.directory,
      readText: (path) => readFileSync(path, "utf8"),
      fetchImpl,
      nearestAncestorNamed: () => undefined,
      stdout: (text) => {
        output += text;
      },
      stderr: () => undefined,
    }
  );
  return { answer, exit, output };
}

function rawEndpoint(origin: string, id: string): URL {
  const address = new URL(`/ws/doc/${id}`, origin);
  address.protocol = address.protocol === "https:" ? "wss:" : "ws:";
  return address;
}

function earlierUpdate(marker: string): Uint8Array {
  const doc = new Y.Doc();
  try {
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.setAttribute("blockId", crypto.randomUUID());
    paragraph.insert(0, [new Y.XmlText(marker)]);
    doc.getXmlFragment(FRAGMENT_NAME).push([paragraph]);
    return Y.encodeStateAsUpdate(doc);
  } finally {
    doc.destroy();
  }
}

function textInUpdate(update: Uint8Array): string {
  return Y.decodeUpdate(update)
    .structs.flatMap((item) =>
      item instanceof Y.Item && item.content instanceof Y.ContentString ? [item.content.str] : []
    )
    .join("");
}

async function waitFor<T>(read: () => Promise<T>, accepts: (value: T) => boolean): Promise<T> {
  const until = performance.now() + limit;
  for (;;) {
    const value = await read();
    if (accepts(value) || performance.now() >= until) return value;
    await sleep(150);
  }
}

async function drive<T>(action: () => Promise<T>): Promise<T | undefined> {
  try {
    return await action();
  } catch {
    return undefined;
  }
}

function trackWrites(page: Page, id: string) {
  const receipts: { text: string; status: number }[] = [];
  const writeReceipts: string[] = [];
  const addresses: URL[] = [];
  page.on("websocket", (socket) => {
    const address = new URL(socket.url());
    if (address.pathname !== `/ws/doc/${id}`) return;
    addresses.push(address);
    const replies: string[] = [];
    socket.on("framesent", ({ payload }) => {
      const frame = documentFrame(payload, "page", 0, 0);
      if (frame.update !== undefined) replies.push(textInUpdate(frame.update));
    });
    socket.on("framereceived", ({ payload }) => {
      const frame = documentFrame(payload, "server", 0, 0);
      if (frame.document !== id) return;
      const version = versionReceipt(frame.stateless);
      if (version !== undefined) writeReceipts.push(version);
      const { status } = frame;
      if (status === undefined) return;
      const text = replies.shift();
      if (text !== undefined) receipts.push({ text, status });
    });
  });
  return {
    addresses,
    writeReceipts,
    receipt(marker: string): boolean {
      return receipts.some(({ text, status }) => status === 1 && text.includes(marker));
    },
  };
}

async function typeMarker(page: Page, marker: string): Promise<void> {
  const editor = documentEditor(page);
  await editor.press("Control+End");
  await editor.press("Enter");
  await page.keyboard.insertText(marker);
}

async function openEditor(
  page: Page,
  address: string,
  marker: string,
  id: string,
  registry?: EditorRegistry
): Promise<RegistryEvidence | undefined> {
  const evidence =
    registry === undefined ? undefined : await readRegistry(registry.site, registry.phase);
  const checkTiming = registry?.deployment ? registryEvidenceOrdered : registryEvidenceFresh;
  const assertRegistryTiming = (observedAt: number) => {
    if (evidence !== undefined && !checkTiming(evidence, observedAt)) {
      throw new ScenarioSetupError(
        `UNKNOWN: ${evidence.snapshot.phase}: registry evidence is too old or has invalid timing`
      );
    }
  };
  assertRegistryTiming(Date.now());
  const sockets = evidence === undefined ? [] : watchDocumentSockets(page, id);
  const snapshot = evidence?.snapshot;
  const scope =
    snapshot === undefined
      ? undefined
      : admits(snapshot.served, snapshot.live, 1)
        ? "read-write"
        : "readonly";
  await page.goto(address, { waitUntil: "domcontentloaded" });
  if (evidence !== undefined && snapshot !== undefined) {
    await waitFor(
      async () => authenticationOutcome(sockets[0], id),
      (observed) => observed !== undefined
    );
    const observedAt = Date.now();
    assertRegistryTiming(observedAt);
    const socket = sockets[0];
    const observed = authenticationOutcome(socket, id);
    if (
      socket?.url.searchParams.get("schema_version") !== String(snapshot.served.version) ||
      socket?.url.searchParams.get("schema_creatable") !== String(snapshot.served.creatable) ||
      observed?.kind !== "authenticated" ||
      observed.scope !== scope
    ) {
      throw new ScenarioSetupError(
        `${snapshot.phase}: ${id}'s socket expected ${scope} at ${snapshot.served.version}/${snapshot.served.creatable}, observed ${JSON.stringify(observed ?? null)}`
      );
    }
    evidence.socket = {
      artifactId: id,
      version: Number(socket.url.searchParams.get("schema_version")),
      creatable: Number(socket.url.searchParams.get("schema_creatable")),
      observedAt,
      documentSince: 1,
      scope: observed.scope,
    };
    if (registry?.deployment) {
      const phase = registryAfterPhase(registry.phase);
      const after = await readRegistry(registry.site, phase, snapshot.served);
      const problem = registryAfterProblem(evidence, observedAt, after);
      if (problem !== undefined) throw new ScenarioSetupError(`UNKNOWN: ${phase}: ${problem}`);
      evidence.after = after;
    }
  }
  await expect(documentEditor(page)).toContainText(marker);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
  return evidence;
}

async function openStartingPage(
  page: Page,
  address: string,
  label: string,
  id: string,
  registry: EditorRegistry | undefined
): Promise<RegistryEvidence | undefined> {
  const evidence = await openEditor(page, address, seed, id, registry);
  if ((await page.context().cookies()).length !== 0) {
    throw new ScenarioSetupError(`${label} was not a cookie-free document page`);
  }
  return evidence;
}

async function isolateSecondPage(page: Page, origin: string, id: string) {
  let isolated = false;
  await page.route(
    (url) => url.origin === origin,
    (route) => (isolated ? route.abort("internetdisconnected") : route.continue())
  );
  await page.addInitScript((artifactId) => {
    let offline = false;
    const Native = window.WebSocket;
    const deferredClose: (() => void)[] = [];
    const delivered = new WeakSet<CloseEvent>();
    const closed: number[] = [];
    const isDocument = (url: string) =>
      new URL(url, location.href).pathname === `/ws/doc/${artifactId}`;
    window.addEventListener("dispatch-check-offline", () => {
      offline = true;
    });
    window.addEventListener("dispatch-check-online", () => {
      offline = false;
      for (const deliver of deferredClose.splice(0)) deliver();
    });
    window.addEventListener("dispatch-check-close-codes", (event) => {
      (event as CustomEvent<(codes: number[]) => void>).detail(closed.slice());
    });
    window.WebSocket = class extends Native {
      constructor(url: string | URL, protocols?: string | string[]) {
        super(url, protocols);
        this.addEventListener("message", (event) => {
          if (offline) event.stopImmediatePropagation();
        });
        if (isDocument(String(url)))
          this.addEventListener("close", (event) => {
            // The browser route can relay a real wire close as a script-created event.
            if (delivered.has(event)) return;
            closed.push(event.code);
            if (!offline) return;
            event.stopImmediatePropagation();
            deferredClose.push(() => {
              delivered.add(event);
              this.dispatchEvent(event);
            });
          });
      }
      override send(data: Parameters<WebSocket["send"]>[0]): void {
        if (!offline) super.send(data);
      }
    };
  }, id);
  return {
    async offline(): Promise<void> {
      isolated = true;
      await page.evaluate(() => window.dispatchEvent(new Event("dispatch-check-offline")));
    },
    async online(): Promise<void> {
      isolated = false;
      await page.evaluate(() => window.dispatchEvent(new Event("dispatch-check-online")));
    },
    closes: () =>
      page.evaluate(() => {
        let closed: number[] = [];
        window.dispatchEvent(
          new CustomEvent("dispatch-check-close-codes", {
            detail: (codes: number[]) => {
              closed = codes;
            },
          })
        );
        return closed;
      }),
  };
}

async function newest(site: SafeDeleteScenarioContext, path: string) {
  const head = await api<{ versions?: { number: number }[] }>(site, path);
  const versions = head.body?.versions;
  const version = Array.isArray(versions)
    ? Math.max(0, ...versions.map(({ number }) => number))
    : 0;
  if (head.status !== 200 || !Number.isSafeInteger(version) || version < 1) {
    return { status: head.status, version: 0, body: undefined };
  }
  return { version, ...(await api<VersionText>(site, `${path}/versions/${version}`)) };
}

function markerLine(markdown: string | undefined, texts: Texts): string {
  if (typeof markdown !== "string") return "no Markdown";
  const found = Object.entries(texts)
    .filter(([, text]) => markdown.includes(text))
    .map(([key]) => key);
  return `markers: ${found.join(", ") || "none"}`;
}

async function clickWrite(
  page: Page,
  action: () => Promise<void>,
  method: string,
  path: string
): Promise<HttpAnswer<unknown>> {
  const pending = page
    .waitForResponse(
      (response) =>
        response.request().method() === method && new URL(response.url()).pathname === path,
      { timeout: limit }
    )
    .catch(() => undefined);
  await drive(action);
  const response = await pending;
  const body = (await response?.json().catch(() => undefined)) as { code?: unknown } | undefined;
  return { status: response?.status() ?? 0, code: responseCode(body) };
}

async function servedPair(site: SafeDeleteScenarioContext) {
  const manifest = await api<unknown>(site, "/api/v1/schema/blocks");
  if (manifest.status !== 200 || !record(manifest.body)) {
    throw new ScenarioSetupError(
      `UNKNOWN: the served block manifest answered ${answerLine(manifest)}`
    );
  }
  try {
    return await servedSchemaNumbers(manifest.body);
  } catch {
    throw new ScenarioSetupError("UNKNOWN: the served block manifest is invalid");
  }
}

async function readRegistry(
  site: SafeDeleteScenarioContext,
  phase: RegistryPhase,
  served?: Awaited<ReturnType<typeof servedPair>>
) {
  const pair = served ?? (await servedPair(site));
  try {
    return await readRegistryForPhase(site.runId, phase, pair);
  } catch (error) {
    const reason = error instanceof UnknownEvidence ? error.message : "the registry read failed";
    throw new ScenarioSetupError(`UNKNOWN: ${phase}: ${reason}`);
  }
}

async function runSurface(
  browser: Browser,
  site: SafeDeleteScenarioContext,
  path: "page" | "cli",
  mode: ScenarioMode
): Promise<DocumentEvidence | IneligibleDocument> {
  const staging = mode === "staging";
  const editorRegistry = (phase: RegistryBeforePhase): EditorRegistry | undefined =>
    staging ? undefined : { site, phase, deployment: mode === "deployment" };
  const name = `Delete check ${path} ${site.runId}`;
  const target = await prepare(site, name);
  const { artifactId, issueKey, address } = target;
  const route = `/api/v1/artifacts/${artifactId}`;
  const textRoute = `${route}/text`;
  const checks: Check[] = [];
  const mark = (name: string, passed: boolean, observed: string) =>
    checks.push({ name, passed, observed });
  const reading = () => api<LiveText>(site, textRoute);
  const original = await reading();
  if (original.status !== 200 || original.body?.delete_count !== 0) {
    throw new ScenarioSetupError(
      `${path}: initial scratch document read did not show count 0 (${answerLine(original)})`
    );
  }
  if (original.body.document_delete !== true) {
    if (
      staging &&
      original.body.document_delete === false &&
      typeof original.body.markdown === "string"
    ) {
      mark(
        "selected document permits delete",
        false,
        `${answerLine(original)}; count ${original.body.delete_count}; document_delete: ${original.body.document_delete}`
      );
      return { path, artifactId, issueKey, checks, storage: "NOT_RUN" };
    }
    throw new ScenarioSetupError(`${path}: scratch document did not report delete enabled`);
  }

  const texts = {
    A: `A-${artifactId}`,
    B: `B-${artifactId}`,
    C: `C-${artifactId}`,
    D: `D-${artifactId}`,
    E: `E-${artifactId}`,
  };
  const writer = await openBearerContext(browser, {
    origin: site.origin,
    bearer: site.bearer,
    updateReceipts: true,
  });
  try {
    const returning = await openBearerContext(browser, {
      origin: site.origin,
      bearer: site.bearer,
      updateReceipts: true,
    });
    try {
      const first = await writer.newPage();
      const second = await returning.newPage();
      const opened = trackWrites(first, artifactId);
      const secondOpened = trackWrites(second, artifactId);
      const isolation = await isolateSecondPage(second, site.origin, artifactId);
      const step1 = await openStartingPage(
        first,
        address,
        `${path}: first page`,
        artifactId,
        editorRegistry(`${path}-step-1`)
      );

      const aTyped = await drive(() => typeMarker(first, texts.A).then(() => true));
      const beforeDelete = await waitFor(
        reading,
        (value) =>
          aTyped !== true ||
          (opened.receipt(texts.A) && value.body?.markdown?.includes(texts.A) === true)
      );
      const aReceipt = opened.receipt(texts.A);
      mark(
        "A stored before delete",
        aReceipt && beforeDelete.body?.markdown?.includes(texts.A) === true,
        `matching durable receipt: ${aReceipt}; ${answerLine(beforeDelete)}; ${markerLine(beforeDelete.body?.markdown, texts)}`
      );

      const step1Second = await openStartingPage(
        second,
        address,
        `${path}: second page`,
        artifactId,
        editorRegistry(`${path}-step-1-second`)
      );
      const initialSocket = secondOpened.addresses.find(
        (url) =>
          url.searchParams.get("delete_count") === "0" &&
          url.searchParams.get("web_capabilities")?.split(",").includes("document-delete")
      );
      if (initialSocket === undefined)
        throw new ScenarioSetupError(`${path}: second page opened no capable count-0 socket`);

      const counted = drive(() => cli(site, target, "doc-read"));
      const offline = await drive(() => isolation.offline().then(() => true));
      const bTyped =
        offline === true
          ? await drive(() => typeMarker(second, texts.B).then(() => true))
          : undefined;
      const rows =
        bTyped === true
          ? ((await drive(() =>
              waitFor(
                () => storedRows(second, artifactId),
                (saved) =>
                  saved.some((row) => textInUpdate(Uint8Array.from(row.update)).includes(texts.B))
              )
            )) ?? [])
          : [];
      const bRow = rows.find(
        (row) =>
          "deletes" in row &&
          row.deletes === 0 &&
          textInUpdate(Uint8Array.from(row.update)).includes(texts.B)
      );
      const bUpdates =
        bRow === undefined
          ? []
          : rows
              .filter(
                (row) =>
                  row.clientId === bRow.clientId &&
                  row.seq <= bRow.seq &&
                  "deletes" in row &&
                  row.deletes === 0
              )
              .map(({ update }) => Uint8Array.from(update));
      const beforeDeleteText = await reading();
      const bAbsent =
        typeof beforeDeleteText.body?.markdown === "string" &&
        !beforeDeleteText.body.markdown.includes(texts.B);
      mark(
        "B saved offline at count 0",
        bRow !== undefined && bAbsent,
        `send isolation: ${offline === true}; saved rows: ${rows.length}; marker row stamped 0: ${bRow !== undefined}; absent from server text: ${bAbsent}`
      );
      const notes = await counted;
      const deleteCount = /^Delete count: (\d+)$/mu.exec(notes?.output ?? "")?.[1];
      mark(
        "CLI read at count 0",
        notes?.exit === 0 && notes.answer.status === 200 && deleteCount === "0",
        `exit ${notes?.exit ?? "unknown"}; ${answerLine(notes?.answer ?? { status: 0 })}; delete count ${deleteCount ?? "missing"}`
      );

      const lifecycle = async (action: "delete" | "restore", click: () => Promise<void>) => {
        const isDelete = action === "delete";
        const result =
          path === "cli" ? await drive(() => cli(site, target, `artifact-${action}`)) : undefined;
        const answered =
          path === "page"
            ? await clickWrite(
                first,
                click,
                isDelete ? "DELETE" : "POST",
                isDelete ? route : `${route}/restores`
              )
            : (result?.answer ?? { status: 0 });
        const accepted =
          path === "page"
            ? answered.status === (isDelete ? 204 : 200)
            : result?.exit === 0 &&
              answered.status === 200 &&
              (!isDelete || result.answer.recipientEnvelope === true);
        mark(
          `${action} surface accepted`,
          accepted,
          path === "page"
            ? answerLine(answered)
            : `${answerLine(answered)}; CLI exit ${result?.exit ?? "unknown"}`
        );
      };
      await lifecycle("delete", async () => {
        await first
          .getByTestId("artifact-header")
          .getByRole("button", { name: "Delete", exact: true })
          .click();
        await first
          .getByRole("dialog", { name: `Delete ${name}?` })
          .getByRole("button", { name: "Delete", exact: true })
          .click();
      });
      const gone = await reading();
      mark(
        "deleted text read is 410",
        gone.status === 410 && gone.code === "ARTIFACT_DELETED",
        answerLine(gone)
      );
      if (gone.status === 410) {
        // Observe the room close before restore can make the room live again.
        // The editor gets that same event only when the second page comes online.
        await drive(() => waitFor(isolation.closes, (codes) => codes.includes(4410)));
      }

      await lifecycle("restore", async () => {
        await first.goto(address, { waitUntil: "domcontentloaded" });
        await first
          .getByTestId("deleted-document")
          .getByRole("button", { name: "Restore", exact: true })
          .click();
      });
      const restoredText = await reading();
      mark(
        "restored count is 1",
        restoredText.status === 200 && restoredText.body?.delete_count === 1,
        `${answerLine(restoredText)}; count ${Number.isSafeInteger(restoredText.body?.delete_count) ? restoredText.body?.delete_count : "missing"}`
      );
      mark(
        "restored text exactly matches its pre-delete text",
        beforeDeleteText.status === 200 &&
          restoredText.status === 200 &&
          typeof beforeDeleteText.body?.markdown === "string" &&
          restoredText.body?.markdown === beforeDeleteText.body.markdown,
        `${answerLine(beforeDeleteText)} before delete; ${answerLine(restoredText)} after restore`
      );
      mark(
        "restore returned A before C",
        restoredText.body?.markdown?.includes(texts.A) === true,
        markerLine(restoredText.body?.markdown, texts)
      );

      const afterReceipts: string[] = [];
      const after = await writer.newPage();
      let step3: RegistryEvidence | undefined;
      let cReceipt: boolean | undefined;
      try {
        const written = trackWrites(after, artifactId);
        step3 = await openEditor(
          after,
          address,
          seed,
          artifactId,
          editorRegistry(`${path}-step-3`)
        );
        cReceipt = await drive(async () => {
          await typeMarker(after, texts.C);
          return waitFor(async () => written.receipt(texts.C), Boolean);
        });
        afterReceipts.push(...written.writeReceipts);
      } finally {
        await after.close();
      }
      mark(
        "C stored after restore",
        cReceipt === true,
        `matching durable receipt: ${cReceipt === true}`
      );

      const closes = (await drive(isolation.closes)) ?? [];
      const online = await drive(() => isolation.online().then(() => true));
      mark(
        "second page socket closes with 4410",
        closes.includes(4410),
        `close codes: ${closes.join(", ") || "none"}`
      );
      const kept =
        online === true
          ? await drive(async () => {
              await second.goto(`${site.origin}/unsent-edits/${artifactId}`, {
                waitUntil: "domcontentloaded",
              });
              await expect(
                keptEditsPanel(second).getByTestId("kept-edit").filter({ hasText: texts.B })
              ).toBeVisible();
              return true;
            })
          : undefined;
      mark(
        "B is kept",
        kept === true,
        kept === true ? "the unsent edits panel shows B" : "B not visible in the unsent edits panel"
      );

      const missingSocket: RawSocketEvidence = { status: 0, sent: false, writeReceipts: [] };
      const bReplay =
        bUpdates.length === 0
          ? missingSocket
          : ((await drive(() =>
              rawDocumentSocket(
                site.origin,
                site.bearer,
                initialSocket,
                artifactId,
                Y.mergeUpdates(bUpdates)
              )
            )) ?? missingSocket);
      mark(
        "saved B replay refused at count 0",
        bReplay.closeCode === 4410 && !bReplay.sent,
        `${answerLine(bReplay)}; scope ${bReplay.scope ?? "none"}; sent ${bReplay.sent}; close ${bReplay.closeCode ?? "none"}; receipt ${bReplay.receipt ?? "none"}`
      );
      const earlier = rawEndpoint(site.origin, artifactId);
      const pair = await servedPair(site);
      earlier.searchParams.set("schema_version", String(pair.version));
      earlier.searchParams.set("schema_creatable", String(pair.creatable));
      const rawSocket =
        (await drive(() =>
          rawDocumentSocket(site.origin, site.bearer, earlier, artifactId, earlierUpdate(texts.D))
        )) ?? missingSocket;
      mark(
        "raw socket gets 409 EARLIER_PAGE_REFUSED",
        rawSocket.status === 409 && rawSocket.code === "EARLIER_PAGE_REFUSED" && !rawSocket.sent,
        `${answerLine(rawSocket)}; scope ${rawSocket.scope ?? "none"}; sent ${rawSocket.sent}; receipt ${rawSocket.receipt ?? "none"}`
      );

      const stale =
        deleteCount !== "0"
          ? undefined
          : await drive(() =>
              cli(site, target, "doc-edit", [
                "--delete-count",
                deleteCount,
                "--ops-json",
                JSON.stringify([{ op: "replace", find: seed, with: `${seed}\n\n${texts.E}` }]),
              ])
            );
      mark(
        "CLI edit gets 409 DOCUMENT_DELETED_SINCE_READ",
        stale !== undefined &&
          stale.exit !== 0 &&
          stale.answer.status === 409 &&
          stale.answer.code === "DOCUMENT_DELETED_SINCE_READ" &&
          /(?:^|\n)DOCUMENT_DELETED_SINCE_READ:/u.test(stale.output),
        `exit ${stale?.exit ?? "unknown"}; ${answerLine(stale?.answer ?? { status: 0 })}`
      );

      const settled = await waitFor(
        reading,
        ({ body }) =>
          body?.unsettled === false &&
          typeof body.markdown === "string" &&
          body.markdown.includes(texts.C)
      );
      const latest = await newest(site, route);
      const onlyAC = (value: string | undefined) =>
        typeof value === "string" &&
        value.includes(texts.A) &&
        value.includes(texts.C) &&
        ![texts.B, texts.D, texts.E].some((text) => value.includes(text));
      mark(
        "settled text has A and C only",
        settled.status === 200 &&
          settled.body?.unsettled === false &&
          onlyAC(settled.body.markdown),
        `${answerLine(settled)}; unsettled: ${typeof settled.body?.unsettled === "boolean" ? settled.body.unsettled : "unknown"}; ${markerLine(settled.body?.markdown, texts)}`
      );
      mark(
        "newest version has A and C only",
        latest.status === 200 && onlyAC(latest.body?.markdown),
        `version ${latest.version}; ${answerLine(latest)}; ${markerLine(latest.body?.markdown, texts)}`
      );
      const writeReceipts = [
        target.createdVersion,
        ...opened.writeReceipts,
        ...secondOpened.writeReceipts,
        ...afterReceipts,
        ...bReplay.writeReceipts,
        ...rawSocket.writeReceipts,
        ...(stale?.answer.writeReceipts ?? []),
      ].sort((a, b) => a.length - b.length || a.localeCompare(b));
      return {
        path,
        artifactId,
        issueKey,
        texts,
        checks,
        rawSocket,
        bReplay,
        ...(step1 === undefined || step1Second === undefined || step3 === undefined
          ? {}
          : { registry: [step1, step1Second, step3] }),
        writeReceipts,
        storage: "PENDING",
      };
    } finally {
      await returning.close();
    }
  } finally {
    await writer.close();
  }
}

export async function runSafeDeleteScenario<T>(
  browser: Browser,
  site: SafeDeleteScenarioContext,
  mode: ScenarioMode,
  observe: (document: DocumentEvidence) => Promise<T>
): Promise<
  | { documents: [T, T]; ineligible?: never }
  | { documents: [IneligibleDocument] | [T, IneligibleDocument]; ineligible: true }
> {
  const page = await runSurface(browser, site, "page", mode);
  if (page.storage === "NOT_RUN") return { documents: [page], ineligible: true };
  const observedPage = await observe(page);
  const cli = await runSurface(browser, site, "cli", mode);
  if (cli.storage === "NOT_RUN") return { documents: [observedPage, cli], ineligible: true };
  return { documents: [observedPage, await observe(cli)] };
}

export async function probeStagingSmokeProject(
  site: SafeDeleteScenarioContext,
  flagOn: boolean,
  otherProject: string
) {
  const smoke = { ...site, project: otherProject };
  const target = await prepare(smoke, `Staging flag check ${site.runId}`);
  const address = `/api/v1/artifacts/${target.artifactId}/text`;
  const initial = await api<LiveText>(smoke, address);
  if (initial.status !== 200) {
    throw new ScenarioSetupError(`Initial read in ${otherProject}: ${answerLine(initial)}`);
  }
  const original = initial.body?.markdown;
  const hasText = typeof original === "string";
  const removed = await cli(smoke, target, "artifact-delete");
  const during = await api<LiveText>(smoke, address);
  const restored = await cli(smoke, target, "artifact-restore");
  const final = await api<LiveText>(smoke, address);
  return {
    artifactId: target.artifactId,
    issueKey: target.issueKey,
    initialMatches: initial.body?.document_delete === flagOn && hasText && original.includes(seed),
    deleteStatus: removed.answer.status,
    deleteCode: removed.answer.code,
    deleteExit: removed.exit,
    deleteRecipientsEnvelope: removed.answer.recipientEnvelope === true,
    deleteNamesProjectFlag:
      removed.answer.error?.includes("document_delete") === true &&
      removed.answer.error.split(/\W+/u).includes(otherProject),
    readAfterDeleteStatus: during.status,
    readAfterDeleteCode: during.code,
    textUnchangedAfterDeleteRefusal:
      during.status === 200 && hasText && during.body?.markdown === original,
    restoreStatus: restored.answer.status,
    restoreCode: restored.answer.code,
    restoreExit: restored.exit,
    finalReadStatus: final.status,
    finalTextMatches: final.status === 200 && hasText && final.body?.markdown === original,
  };
}
