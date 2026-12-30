import { randomUUID } from "node:crypto";
import { dirname } from "node:path";
import { Y } from "@legion/proof-editor/sync-wire";
import { baseUrl, userHeaders } from "./api";
import {
  checkedStoredDocument,
  checkFixtureText,
  documentTextRequest,
  expectDocumentScope,
  measuredLoad,
  note,
  type PageScope,
  paragraphEdit,
  pollReading,
  predictDocumentScope,
  savedEditText,
  storedReading,
  unknown,
} from "./cross-build-test-helpers";
import { connectedDot, type DocumentTransport, documentEditor, typeAtEnd } from "./editor";
import { expectTimeout } from "./expect-timeout";
import {
  binaryB,
  type DispatchProcess,
  entryChunkOf,
  harnessProcessCount,
  pinnedTo,
  webDistOf,
} from "./harness-processes";
import {
  captureTypedRows,
  insertedText,
  type SavedEditDocument,
  type StoredEditRow,
  seedRows,
  storedRows,
} from "./kept-edits";
import { tabEntries } from "./keyed-writes";
import { documentSockets, isDocumentSocketUrl, pageSockets } from "./proxy-client";
import type { ProxiedSocket, RefusedUpgradeRecord } from "./round-robin-proxy";
import { observeStoredText } from "./safe-delete";
import { releaseCommitAt, requireStageTyping } from "./schema-admission";
import { type BrowserContext, expect, type Page, test } from "./test";
import {
  type AuthenticationOutcome,
  authenticatedWritable,
  authenticationOutcome,
  type PageDocumentSocket,
  watchDocumentSockets,
} from "./witness/doc-wire";

export const onA = { process: "a" } as const;

export const replaySwitches = { capability_check_off: true, delete_count_fence_off: true } as const;

const v44Commit = "d8e9c87e2c6ca5d54643a1ab2a618ea4155d249a";

export const s1ReleaseCommit = "478c2b4f29fed284bdb155d5b744e3e5f3a62ac8";

export const inputControl = process.env.DISPATCH_E2E_EARLIER_INPUT_CONTROL;

export const restoreReplayControl = process.env.DISPATCH_E2E_RESTORE_REPLAY_CONTROL === "1";

export const generationControl = process.env.DISPATCH_E2E_GENERATION_CONTROL === "1";

export const openFlagControl = process.env.DISPATCH_E2E_OPEN_FLAG_CONTROL === "1";

export async function documentRead(
  id: string,
  target: DispatchProcess,
  token?: string
): Promise<Response> {
  const credential =
    token === undefined ? await userHeaders("alice", target) : { Authorization: `Bearer ${token}` };
  return fetch(new URL(`/api/v1/artifacts/${id}/text`, baseUrl), {
    headers: { ...credential, ...pinnedTo(target) },
  });
}

export async function expectDeletedRead(response: Response): Promise<void> {
  expect(response.status, "a deleted document reads 410").toBe(410);
  expect(await response.json()).toMatchObject({ code: "ARTIFACT_DELETED" });
}

export function checkedStoredText(
  document: SavedEditDocument,
  when: string,
  until?: (text: string) => boolean
): Promise<string> {
  if (until === undefined) return checkedStoredDocument(document, when, (_doc, text) => text);
  return storedReading(
    observeStoredText(document.id, (text) => until(checkFixtureText(text, document, when)))
  );
}

export function requireEarlierBuild(): void {
  if (binaryB === undefined) unknown("DISPATCH_E2E_BINARY_B is unset");
}

export async function openCurrentPage(
  page: Page,
  document: SavedEditDocument,
  liveBuilds?: readonly DispatchProcess[],
  transport?: DocumentTransport,
  phase?: string,
  scopeAssertion?: string
): Promise<{ scope: PageScope; inputs: string }> {
  const prediction = await predictDocumentScope("a", "a", document, liveBuilds);
  const sockets = transport === undefined ? watchDocumentSockets(page, document.id) : [];
  const observe = (): AuthenticationOutcome | undefined => {
    if (transport === undefined) return authenticationOutcome(sockets[0], document.id);
    const auth = transport
      .serverFrames()
      .find(({ document: id, auth }) => id === document.id && auth?.kind === 2)?.auth;
    return auth?.scope === undefined ? undefined : { kind: "authenticated", scope: auth.scope };
  };
  await page.goto(document.path);
  await expect(documentEditor(page)).toContainText(document.shows);
  await expect(connectedDot(page)).toHaveText(/^connected(?:$| · )/u);
  await expectDocumentScope(
    page,
    observe,
    prediction,
    phase === undefined ? undefined : { phase, document: document.id, ...prediction.reading },
    scopeAssertion
  );
  return prediction;
}

export async function tryReadOnlyInput(
  page: Page,
  document: SavedEditDocument,
  text: string
): Promise<void> {
  const rows = await storedRows(page, document.id);
  await documentEditor(page).click();
  await page.keyboard.insertText(text);
  await expect(documentEditor(page)).not.toContainText(text);
  expect(await checkedStoredText(document, "after read-only input")).not.toContain(text);
  const after = await storedRows(page, document.id);
  expect(insertedText(after)).not.toContain(text);
  expect(after, "read-only input leaves saved row keys and bytes unchanged").toEqual(rows);
}

export async function offlineCountZeroRows(
  page: Page,
  document: SavedEditDocument,
  text: string,
  scope: PageScope
): Promise<StoredEditRow[]> {
  if (scope === "read-write") return typedRows(page, document.id, text);
  await tryReadOnlyInput(page, document, text);
  const row = await seedCountZeroRow(page, document, text);
  note("saved row", "seeded a count-zero row after checking the read-only editor refused input");
  return [row];
}

export async function seedCountZeroRow(
  page: Page,
  document: SavedEditDocument,
  text: string
): Promise<StoredEditRow> {
  const row = await checkedStoredDocument(
    document,
    "while seeding a previously saved row",
    (doc) => {
      const update = paragraphEdit(Y.encodeStateAsUpdate(doc), text);
      const clientId = Y.decodeUpdate(update).structs[0]?.id.client;
      if (clientId === undefined) throw new Error("the saved row carries no text structures");
      return { artifactId: document.id, at: Date.now(), clientId, seq: 0, update: [...update] };
    }
  );
  await seedRows(page, [row]);
  return row;
}

export async function openParagraphWriter(
  context: BrowserContext,
  document: SavedEditDocument,
  text: string,
  writer: "first" | "restored"
): Promise<() => Promise<void>> {
  const page = await context.newPage();
  const textName = writer === "first" ? "A" : "C";
  const { scope } = await openCurrentPage(
    page,
    document,
    ["a"],
    undefined,
    `three texts ${writer} writer`,
    `the page of text ${textName} gets its expected scope`
  );
  requireStageTyping(scope, `staging text ${textName} while build A serves alone`);
  await typeAtEnd(page, text);
  return () => page.close();
}

export function requireV44ReplayControl(): void {
  let commit: string;
  try {
    commit = releaseCommitAt(dirname(webDistOf("b")));
  } catch (error) {
    unknown(`cannot read the earlier page for the dual-switch control: ${String(error)}`);
  }
  if (commit !== v44Commit) {
    unknown(
      `the dual-switch control needs the legion-envoy-v44.1.0 page (${v44Commit}), observed ${commit}`
    );
  }
}

export function watchCapability(context: BrowserContext): string[] {
  const named: string[] = [];
  context.on("request", (request) => {
    if (request.headers()["dispatch-web-capabilities"] !== undefined) {
      named.push(`${request.method()} ${new URL(request.url()).pathname}`);
    }
  });
  context.on("page", (page) =>
    page.on("websocket", (socket) => {
      const url = new URL(socket.url());
      if (url.searchParams.has("web_capabilities")) named.push(`socket ${url.pathname}`);
    })
  );
  return named;
}

export function expectEarlierPage(named: readonly string[]): void {
  if (named.length > 0) {
    unknown(`the page named a capability: ${named.join(", ")}`);
  }
}

export async function loadEarlierPage(
  page: Page,
  api: DispatchProcess,
  document: SavedEditDocument,
  named: readonly string[],
  {
    phase,
    liveBuilds,
    scopeAssertion,
    beforeOpen,
  }: {
    phase?: string;
    liveBuilds?: readonly DispatchProcess[];
    scopeAssertion?: string;
    beforeOpen?: (scope: PageScope) => Promise<void>;
  } = {}
): Promise<PageScope> {
  if (!process.env.DISPATCH_E2E_WEB_DIST_B) {
    unknown("DISPATCH_E2E_WEB_DIST_B is unset; the earlier dist was not selected");
  }
  const prediction = await predictDocumentScope("b", api, document, liveBuilds);
  await beforeOpen?.(prediction.scope);
  const sockets = watchDocumentSockets(page, document.id);
  const textRequest = documentTextRequest(page, document);
  let entry: string;
  try {
    entry = entryChunkOf(webDistOf("b"));
    const observed = await measuredLoad(page, "b", api, async () => {
      await page.goto(document.path, { waitUntil: "domcontentloaded" });
      return page
        .locator('head > script[type="module"][src^="/assets/"]')
        .getAttribute("src", { timeout: expectTimeout });
    });
    if (observed !== entry) throw new Error(`the page named ${observed}, expected ${entry}`);
  } catch (error) {
    unknown(`could not prove build B's served bundle: ${String(error)}`);
  }
  const request = await textRequest;
  if (request === undefined) unknown("the earlier page made no document text API request");
  const capability = await request.headerValue("Dispatch-Web-Capabilities");
  if (capability !== null) unknown(`the earlier page's document text request named ${capability}`);
  const socket = await waitForReading(
    () => sockets[0],
    "the earlier page opened no document socket"
  );
  const socketCapability = socket.url.searchParams.get("web_capabilities");
  if (socketCapability !== null)
    unknown(`the earlier page's document socket named ${socketCapability}`);
  note(
    "earlier page request",
    JSON.stringify({ path: new URL(request.url()).pathname, entry, capability, socketCapability })
  );
  expectEarlierPage(named);
  await expect(documentEditor(page)).toContainText(document.shows);
  await expect(connectedDot(page)).toHaveText(/^connected(?:$| · )/u);
  await expectDocumentScope(
    page,
    () => authenticationOutcome(socket, document.id),
    prediction,
    phase === undefined ? undefined : { phase, document: document.id, ...prediction.reading },
    scopeAssertion
  );
  return prediction.scope;
}

export async function waitForReading<T>(
  read: () => T | undefined | Promise<T | undefined>,
  why: string,
  timeout = expectTimeout
): Promise<T> {
  const value = await pollReading(read, timeout).catch((error: unknown) =>
    unknown(`${why}: ${String(error)}`)
  );
  return value === undefined ? unknown(why) : value;
}

export async function closeDocumentSocketOnOffline(page: Page, id: string): Promise<void> {
  await page.addInitScript((artifactId) => {
    const Native = window.WebSocket;
    window.WebSocket = class extends Native {
      constructor(address: string | URL, protocols?: string | string[]) {
        super(address, protocols);
        if (new URL(address, location.href).pathname !== `/ws/doc/${artifactId}`) return;
        const close = () => this.close(4000, "offline");
        window.addEventListener("offline", close);
        this.addEventListener("close", () => window.removeEventListener("offline", close), {
          once: true,
        });
      }
    };
  }, id);
}

export async function focusReturnedPage(page: Page): Promise<void> {
  await page.evaluate(() => {
    document.dispatchEvent(new Event("visibilitychange"));
    window.dispatchEvent(new Event("focus"));
  });
}

export async function documentCloses(id: string): Promise<number[]> {
  return (await documentSockets(baseUrl, id)).flatMap((socket) => socket.closed?.code ?? []);
}

function expectNoProhibitedCloses(sockets: readonly ProxiedSocket[], message: string): void {
  expect(
    sockets
      .flatMap((socket) => socket.closed?.code ?? [])
      .filter((code) => code === 4409 || code === 4410),
    message
  ).toEqual([]);
}

export async function expectNoDeleteCloses(id: string): Promise<void> {
  const sockets = await documentSockets(baseUrl, id);
  if (sockets.length === 0) unknown(`the proxy recorded no document socket for ${id}`);
  expectNoProhibitedCloses(sockets, "no 4409 and no 4410 close");
}

export async function checkNoLifecycleCloses(id: string): Promise<string | undefined> {
  const { doc, live } = await pageSockets(baseUrl, id);
  expectNoProhibitedCloses(doc, "no 4409 and no 4410 close on the document socket");
  expectNoProhibitedCloses(live, "no 4409 and no 4410 close on the live socket");
  if (doc.length === 0 || live.length === 0) {
    return `the proxy lost its socket records for ${id}: ${doc.length} document, ${live.length} live`;
  }
  return undefined;
}

export async function witnessOldReplay(
  sockets: readonly PageDocumentSocket[],
  restoredAt: number,
  text: (socket: PageDocumentSocket) => string | undefined
): Promise<void> {
  const countZero = () =>
    sockets.filter(
      ({ openedAt, url }) => openedAt >= restoredAt && url.searchParams.get("delete_count") === "0"
    );
  try {
    await waitForReading(
      () => countZero()[0],
      "the original page opened no document socket at delete_count=0 after the restore"
    );
    await waitForReading(
      () => countZero().find(authenticatedWritable),
      "the original page's count-0 socket did not receive a read-write authentication answer"
    );
    const witness = await waitForReading(() => {
      for (const socket of countZero().filter(authenticatedWritable)) {
        const sent = text(socket);
        if (sent !== undefined) return { scope: "read-write", sent, url: socket.url.href };
      }
    }, "the original page's writable count-0 socket sent no decoded update with the stale text");
    note("old socket replay", JSON.stringify(witness));
  } finally {
    await test.info().attach("original page document socket frames", {
      body: JSON.stringify(sockets),
      contentType: "application/json",
    });
  }
}

export async function checkEarlierRefusal(
  id: string,
  returnedAt: number,
  receipt?: { phase: string } & Awaited<ReturnType<typeof predictDocumentScope>>["reading"]
): Promise<string | undefined> {
  const why = "build A did not answer the earlier page's document upgrade after it returned";
  const message = "build B's socket upgrade, refused as a failed handshake";
  const capture = await pollReading(async () => {
    const [upgrades, sockets] = await Promise.allSettled([
      refusedUpgrades(),
      documentSockets(baseUrl, id),
    ]);
    const refusal =
      upgrades.status === "fulfilled"
        ? upgrades.value.find((entry) => {
            const url = new URL(entry.path, baseUrl);
            return (
              entry.upstream === "a" &&
              entry.at >= returnedAt &&
              isDocumentSocketUrl(url, id) &&
              !url.searchParams.has("web_capabilities")
            );
          })
        : undefined;
    const opened =
      sockets.status === "fulfilled"
        ? sockets.value.find(
            (socket) =>
              socket.upstream === "a" &&
              socket.openedAt >= returnedAt &&
              !new URL(socket.path, baseUrl).searchParams.has("web_capabilities")
          )
        : undefined;
    if (opened !== undefined)
      expect("101 Switching Protocols", message).toBe("409 EARLIER_PAGE_REFUSED");
    if (refusal !== undefined) {
      expect(`${refusal.status} ${refusal.body.split(":")[0]}`, message).toBe(
        "409 EARLIER_PAGE_REFUSED"
      );
      if (receipt !== undefined) {
        note(
          "socket-schema",
          JSON.stringify({
            ...receipt,
            document: id,
            expected: null,
            observed: {
              kind: "upgrade-refused",
              status: refusal.status,
              code: "EARLIER_PAGE_REFUSED",
            },
          })
        );
      }
    }
    if (upgrades.status === "rejected") return { missing: `${why}: ${String(upgrades.reason)}` };
    if (sockets.status === "rejected") return { missing: `${why}: ${String(sockets.reason)}` };
    return refusal === undefined ? undefined : { missing: undefined };
  }, 14_000);
  return capture === undefined ? why : capture.missing;
}

export async function openWritable(
  context: BrowserContext,
  document: SavedEditDocument
): Promise<Page> {
  const page = await context.newPage();
  await page.goto(document.path);
  await expect(documentEditor(page)).toContainText(document.shows);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
  return page;
}

export async function expectDocumentSocket(
  document: SavedEditDocument,
  sockets: readonly PageDocumentSocket[],
  page: DispatchProcess,
  server: DispatchProcess,
  phase: string,
  open: () => Promise<unknown>,
  serving: readonly DispatchProcess[] = harnessProcessCount === 1 ? ["a"] : ["a", "b"]
): Promise<boolean> {
  const { reading, scope: expected } = await predictDocumentScope(
    page,
    server,
    document,
    serving
  ).catch((error: unknown) => {
    note("socket-schema-unknown", String(error));
    throw error;
  });
  const start = sockets.length;
  await open();
  const observed = await pollReading(
    () => authenticationOutcome(sockets[start], document.id),
    expectTimeout
  );
  note(
    "socket-schema",
    JSON.stringify({
      phase,
      document: document.id,
      ...reading,
      expected,
      observed,
    })
  );
  expect(observed, `${phase}: document socket scope computed from the live registry`).toEqual({
    kind: "authenticated",
    scope: expected,
  });
  return expected === "read-write";
}

export async function expectTypingRefused(page: Page, document: SavedEditDocument, text: string) {
  const before = await checkedStoredText(document, "before the read-only input");
  const rows = await storedRows(page, document.id);
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "false");
  await expect(page.getByText("Reload to edit.", { exact: true })).toBeVisible();
  await editor.click();
  await page.keyboard.insertText(text);
  await expect(editor).not.toContainText(text);
  expect(await checkedStoredText(document, "after the read-only input")).toBe(before);
  expect(await storedRows(page, document.id)).toEqual(rows);
}

export async function setHandshake(mode: "eager" | "passthrough"): Promise<void> {
  const answer = await fetch(new URL(`/_proxy/handshake/${mode}`, baseUrl), { method: "POST" });
  expect(answer.status, `the proxy's ${mode} handshake`).toBe(204);
}

async function refusedUpgrades(): Promise<RefusedUpgradeRecord[]> {
  return (await (
    await fetch(new URL("/_proxy/refused-upgrades", baseUrl))
  ).json()) as RefusedUpgradeRecord[];
}

export function editBatch(text: string, count: number | undefined): Record<string, unknown> {
  return {
    delete_count: count,
    ops: [{ find: savedEditText, op: "replace", with: `${savedEditText} ${text}` }],
    summary: "A queued edit",
  };
}

export async function seedQueuedWrite(
  page: Page,
  path: string,
  body: Record<string, unknown>
): Promise<string> {
  const key = randomUUID();
  const entry = {
    carried: "POST",
    detail: null,
    issue: null,
    key,
    keyed: true,
    kind: "write",
    label: "A queued edit",
    login: "alice",
    made: "saved",
    presentation: "indicator",
    pressedAt: Date.now(),
    request: { body, method: "POST", path },
    sent: true,
    state: { status: "sending" },
    target: null,
    version: 1,
  };
  await page.addInitScript(
    ({ entry, key }) => {
      if (window !== window.top) return;
      const seeded = `dispatch-e2e-seeded:${key}`;
      if (window.sessionStorage.getItem(seeded) !== null) return;
      window.sessionStorage.setItem(seeded, "1");
      window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(entry));
    },
    { entry, key }
  );
  return key;
}

export async function keptWriteOf(
  page: Page,
  key: string
): Promise<
  { readonly state: { readonly status: string; readonly refusal?: unknown } } | undefined
> {
  const kept = (await tabEntries(page, `dispatch.write:${key}`))[`dispatch.write:${key}`];
  return kept === undefined ? undefined : JSON.parse(kept);
}

export function answered(answers: readonly { status: number; code?: string }[]): string[] {
  return answers.map(({ code, status }) => `${status} ${code ?? "(no code)"}`);
}

export async function typedRows(page: Page, id: string, text: string): Promise<StoredEditRow[]> {
  const typed = await captureTypedRows(page, id, text);
  return waitForReading(async () => {
    const rows = (await typed()).filter((row) =>
      Y.decodeUpdate(Uint8Array.from(row.update)).structs.some(
        (item) =>
          item instanceof Y.Item &&
          (item.content instanceof Y.ContentString || item.content instanceof Y.ContentType)
      )
    );
    return insertedText(rows).includes(text) ? rows : undefined;
  }, "IndexedDB did not save the text typed offline");
}
