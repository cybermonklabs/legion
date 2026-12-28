/** @stack real a page one build of Dispatch served talks to the other build's server, two processes
 *  behind the round-robin proxy. Each direction reads back its comment, answer and document edit;
 *  the issue's Legion view receives a snapshot, or the historical page receives no live frames
 *  after its backend refusal. */
import { spawnSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { mkdir } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";

import {
  DISPATCH_WEB_CAPABILITIES_HEADER,
  DOCUMENT_DELETED_CLOSE_CODE,
  LIVE_SOCKET_WEB_BUILD_PARAM,
  NO_ROUTE_MESSAGE_PREFIX,
  NO_ROUTE_RETRY_DELAYS_MS,
  WEB_CAPABILITIES_PARAM,
  WEB_CAPABILITY_DOCUMENT_DELETE,
} from "@legion/contracts";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import { writeVarUint, writeVarUint8Array } from "lib0/encoding";

import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import type { BlockSchema, LiveClientFrame, LiveServerFrame } from "../web/src/api/types";
import { schemaCreatable } from "../web/src/features/doc/schema-creatable";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { plannerMention, plannerSession, reviewerSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  baseUrl,
  changeIssueStatus,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  e2eAgentToken,
  editComment,
  getArtifactText,
  getAsk,
  getComment,
  getCommentBlocks,
  getIssueArtifactText,
  getIssueEvents,
  getMyState,
  listComments,
  putIssueState,
  rotateLiveSockets,
  userHeaders,
} from "./api";
import { installedSchema } from "./block-schema";
import { measureBrowserLoad } from "./browser-consumption";
import { expectBuildlessPageRefused } from "./cross-build-live";
import { waitingOf } from "./dashboard-support";
import { runDispatch } from "./dispatch-cli";
import { pinnedUser } from "./document-delete-processes";
import type { ClientClockRange } from "./document-frames";
import {
  connectedDot,
  type DocumentTransport,
  documentEditor,
  documentTransport,
  typeAtEnd,
} from "./editor";
import { expectTimeout } from "./expect-timeout";
import { harnessPorts } from "./harness-ports";
import {
  apiPinCookie,
  binaryB,
  type DispatchProcess,
  dispatchProcesses,
  entryChunkOf,
  harnessProcessCount,
  pagePinCookie,
  pinnedTo,
  processPinCookie,
  webDistOf,
} from "./harness-processes";
import { type HeldRequests, holdRequests } from "./held-press";
import { issuePage } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import {
  admissionMeets,
  admissionMeetsRemoval,
  answerOf,
  captureTypedRows,
  committedKeptEdits,
  hasSavedEdit,
  insertedText,
  keptEditEntry,
  keptEditsPanel,
  missingCount,
  missingRows,
  observeKeptEdits,
  olderBuildCopies,
  openedOffline,
  openKeptEditsFromInbox,
  REMOVED_TEXT,
  removeDocumentRow,
  removedDocument,
  rowName,
  rowsStay,
  type SavedEditDocument,
  type StoredEditRow,
  savedTextClocks,
  seedRows,
  storedRows,
  typedOffline,
} from "./kept-edits";
import {
  answerTo,
  dropFirstAnswer,
  holdFirstRequest,
  type KeyedAnswer,
  keepTabEntriesAtLoad,
  keptEntry,
  keptWrites,
  outage,
  pendingWrites,
  routedAnswers,
  tabEntries,
  tabEntriesAtLoad,
  watchAnswers,
  watchRoutedAnswers,
  watchWrites,
  watchWritesUnder,
} from "./keyed-writes";
import { forgetKilledProcess, liveProcesses } from "./killed-process";
import {
  connect,
  isLiveSocketUrl,
  type LiveSocketHandshakes,
  watchLiveSocketHandshakes,
  watchLiveSockets,
} from "./live-socket-watch";
import { killProcess, restoreProcesses, startProcess, stopProcess } from "./process-control";
import {
  documentSockets,
  isDocumentSocketUrl,
  matchProxyResponse,
  pageSockets,
  proxyRequests,
  proxySockets,
  socketStates,
} from "./proxy-client";
import { databaseUrl, sql } from "./psql";
import { refuseLabelSave } from "./refused-label-write";
import type {
  CapturedAnswers,
  ProxiedRequest,
  ProxiedSocket,
  RefusedUpgradeRecord,
} from "./round-robin-proxy";
import {
  deleteWrittenDocument,
  documentRemovalRequest,
  newestVersionMarkdown,
  observeStoredText,
  restoreWrittenDocument,
  seedUnknownIssueEvent,
  servesSafeDelete,
  setDocumentDeleteFlag,
  setSafeDeleteSwitches,
  setTestDocumentMark,
  storedHolds,
  storedText,
  withStoredDocument,
} from "./safe-delete";
import { assetsContain, pageWritable, readLiveFleet } from "./schema-admission";
import { restoreRetiredBuilds, retireTheStoppedBuild, sqlLiteral } from "./seed";
import { navigateInApp } from "./sends";
import {
  type APIResponse,
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type Request,
  test,
  type WebSocket,
} from "./test";
import { type Dist, pairVerdict, readDist } from "./two-builds-pair";
import { signIn } from "./users";
import {
  type AuthenticationOutcome,
  authenticatedWritable,
  authenticationOutcome,
  decodeFrame,
  frameBytes,
  installEarlierDocumentSendHold,
  type PageDocumentSocket,
  updateOf,
  updateText,
  watchDocumentSockets,
} from "./witness/doc-wire";
import { frameOf, manifestOf, openRoomProbe, type RoomProbe } from "./witness/room-probe";
import {
  clocksIn,
  documentText,
  documentTextWithUpdates,
  treeOf,
  updateMembership,
} from "./witness/shadow";
import { holdDocumentLock, type StoreGate } from "./witness/store-gate";

const builds: Record<DispatchProcess, string> = {
  a: "this tree's build (Dispatch A)",
  b: binaryB === undefined ? "this tree's build (Dispatch B)" : "the previous build (Dispatch B)",
};

const seedAgent = { kind: "session", id: "e2e-cross-build" } as const;

const envoyDir = fileURLToPath(new URL("../../envoy", import.meta.url));
const buildB = binaryB === undefined ? undefined : dirname(binaryB);
const schemaBuilds = {
  buildB,
  envoyDir,
  readCommit: readProcessCommit,
  tagManifestPath: process.env.RELEASE_SMOKE_TAG_MANIFEST,
};

async function readProcessCommit(target: DispatchProcess): Promise<string> {
  const { dispatch, dispatchA, dispatchB } = harnessPorts();
  const { port, variable } =
    target === "b" ? dispatchB : harnessProcessCount === 1 ? dispatch : dispatchA;
  const source = `Dispatch ${target.toUpperCase()}'s /healthz`;
  if (port === 0) throw new Error(`${variable} is unset, so ${source} cannot be read`);
  const response = await fetch(`http://127.0.0.1:${port}/healthz`, {
    headers: { Host: new URL(baseUrl).host },
    redirect: "error",
  });
  if (!response.ok) throw new Error(`${source} returned HTTP ${response.status}`);
  const health: unknown = await response.json();
  if (health !== null && typeof health === "object" && "commit" in health) {
    if (health.commit === null) return "";
    if (typeof health.commit === "string") return health.commit;
  }
  throw new Error(`${source} did not report a commit`);
}

if (binaryB === undefined && webDistOf("b") !== webDistOf("a")) {
  throw new Error(
    `DISPATCH_E2E_WEB_DIST_B names ${webDistOf("b")}, a web dist other than this tree's ` +
      `${webDistOf("a")}, and DISPATCH_E2E_BINARY_B is unset, so Dispatch B would serve that ` +
      "page from this tree's server. This spec reads a page of B by the build beside " +
      "DISPATCH_E2E_BINARY_B (its schema manifest and its page's bytes), so it would hold that " +
      "page to numbers that are not its own. Set DISPATCH_E2E_BINARY_B to that build's " +
      "envoy-dispatch, whose web/ is the dist B then serves, or unset DISPATCH_E2E_WEB_DIST_B."
  );
}

test.describe.configure({ timeout: 24_000 });

test.beforeEach(async () => {
  if (process.env.DISPATCH_E2E_PREVIOUS_PG_TEMPLATE) {
    console.error(`startup phase ${Date.now() / 1000} browser row entered`);
  }
  expect((await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" })).status).toBe(204);
});

async function splitContext(
  browser: Browser,
  page: DispatchProcess,
  api: DispatchProcess
): Promise<BrowserContext> {
  const context = await browser.newContext();
  await context.addCookies([
    { name: pagePinCookie, url: baseUrl, value: page },
    { name: apiPinCookie, url: baseUrl, value: api },
  ]);
  await signIn(context, "alice");
  return context;
}

const measuredDists: Partial<Record<DispatchProcess, Dist>> = {};

async function measuredLoad<T>(
  page: Page,
  pageProcess: DispatchProcess,
  apiProcess: DispatchProcess,
  navigate: () => Promise<T>
): Promise<T> {
  let dist = measuredDists[pageProcess];
  if (dist === undefined) {
    dist = readDist(webDistOf(pageProcess));
    measuredDists[pageProcess] = dist;
  }
  return measureBrowserLoad(
    page,
    {
      apiProcess,
      assetProcess: pageProcess,
      dist,
      origin: baseUrl,
      pageProcess,
      runtimeRum: binaryB === undefined,
      side: `${pageProcess} page / ${apiProcess} API`,
    },
    test.info(),
    navigate
  );
}

function watchLiveSocket(page: Page): { sent: LiveClientFrame[]; received: LiveServerFrame[] } {
  const frames = { received: [] as LiveServerFrame[], sent: [] as LiveClientFrame[] };
  page.on("websocket", (socket: WebSocket) => {
    if (!isLiveSocketUrl(new URL(socket.url()))) return;
    socket.on("framesent", ({ payload }) => {
      frames.sent.push(JSON.parse(String(payload)) as LiveClientFrame);
    });
    socket.on("framereceived", ({ payload }) => {
      frames.received.push(JSON.parse(String(payload)) as LiveServerFrame);
    });
  });
  return frames;
}

function proxiedRequests(): Promise<ProxiedRequest[]> {
  return proxyRequests(baseUrl);
}

function socketsProxied(): Promise<ProxiedSocket[]> {
  return proxySockets(baseUrl);
}

async function liveSocketsProxied(): Promise<ProxiedSocket[]> {
  return (await socketsProxied()).filter((socket) =>
    isLiveSocketUrl(new URL(socket.path, baseUrl))
  );
}

async function expectServedBy(
  page: Page,
  pageProcess: DispatchProcess,
  server: DispatchProcess,
  opened: number,
  what: string
): Promise<void> {
  await expect(
    page.locator('head > script[type="module"][src^="/assets/"]'),
    `${what}: the page is ${builds[pageProcess]}'s`
  ).toHaveAttribute("src", entryChunkOf(webDistOf(pageProcess)));
  await expect
    .poll(
      async () => [
        ...new Set(
          (await socketsProxied())
            .slice(opened)
            .filter((socket) => socket.path.startsWith("/ws/doc/"))
            .map((socket) => socket.upstream)
        ),
      ],
      { message: `${what}: the servers its document sockets opened on` }
    )
    .toEqual([server]);
}

function noRetiredTabOfB(): string | undefined {
  const distA = webDistOf("a");
  const dist = webDistOf("b");
  if (dist === distA || pairVerdict(readDist(distA), readDist(dist)).verdict === "one build") {
    return "one build: no tab of B is retired while A serves";
  }
  const assets = join(dist, "assets");
  const namesItsBuild = assetsContain(dist, LIVE_SOCKET_WEB_BUILD_PARAM);
  return namesItsBuild
    ? undefined
    : `B's page names no build on its live socket: no script of ${assets} holds the ` +
        `${LIVE_SOCKET_WEB_BUILD_PARAM} parameter, so its page never names its build on its live ` +
        "socket, and Dispatch retires no tab of it";
}

for (const pageProcess of dispatchProcesses) {
  const server: DispatchProcess = pageProcess === "a" ? "b" : "a";
  // If this test fails because it is brittle, delete it.
  test(`a page of ${builds[pageProcess]} works against the server of ${builds[server]}`, async ({
    browser,
  }) => {
    const on = { process: server };
    await createProject({ key: "XB", name: "Cross build" }, on);
    const issue = await createIssue(
      { project: "XB", spec: "# Cross build\n\nWritten before the edit.\n", title: "Two builds" },
      on
    );
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
      { ...on, actor: seedAgent, as: "agent" }
    );

    const context = await splitContext(browser, pageProcess, server);
    let handshakes: LiveSocketHandshakes | undefined;
    try {
      const page = await context.newPage();
      const live = watchLiveSocket(page);
      handshakes = await watchLiveSocketHandshakes(page);

      await measuredLoad(page, pageProcess, server, () => page.goto("/projects/XB/issues"));
      await page.locator(`a[data-issue-link][href="/issues/${issue.key}"]`).click();
      await expect(documentEditor(page)).toContainText("Written before the edit.");

      await page.goto(`/issues/${issue.key}/conversation`);
      const comment = `A comment from ${builds[pageProcess]}'s page`;
      const message = page
        .getByRole("form", { name: "Comment composer" })
        .getByRole("textbox", { name: "Comment" });
      await message.fill(comment);
      await message.press("Control+Enter");
      await expect(
        page.getByRole("list", { name: "Conversation turns" }).getByText(comment)
      ).toBeVisible();
      await expect
        .poll(async () =>
          (await listComments(issue.key, undefined, { process: pageProcess })).map(
            (written) => written.body
          )
        )
        .toContain(comment);

      const card = page.getByRole("region", { name: "Conversation" }).getByTestId(`ask-${ask.id}`);
      await card.getByRole("radio", { name: "Ship" }).check();
      await card.getByRole("button", { exact: true, name: "Answer" }).click();
      await expect(
        card.getByRole("list", { name: "Options" }).locator('li[data-selected="true"]')
      ).toContainText("Ship");
      await expect
        .poll(async () => ((await getAsk(ask.id, { process: pageProcess })).answers ?? []).length)
        .toBe(1);

      await page.goto(`/issues/${issue.key}/spec`);
      await expect(documentEditor(page)).toContainText("Written before the edit.");
      await expect(connectedDot(page)).toHaveText("connected");
      const edit = `Typed on ${builds[pageProcess]}'s page.`;
      const writable = await pageWritable(sql, pageProcess, server, schemaBuilds);
      if (writable) {
        await typeAtEnd(page, edit);
      } else {
        await expect(page.locator('.dispatch-doc[data-read-only="true"]')).toBeVisible();
      }
      for (const reader of [server, pageProcess]) {
        await expect
          .poll(
            async () =>
              (await getIssueArtifactText(issue.key, "spec", { process: reader })).markdown,
            { timeout: 30_000 }
          )
          .toContain(writable ? edit : "Written before the edit.");
        if (!writable) {
          const { markdown } = await getIssueArtifactText(issue.key, "spec", { process: reader });
          expect(markdown).not.toContain(edit);
        }
      }

      const namesItsBuild = assetsContain(webDistOf(pageProcess), LIVE_SOCKET_WEB_BUILD_PARAM);
      if (server === "a" && !namesItsBuild) {
        await expectBuildlessPageRefused(context, handshakes, live.received);
      } else {
        await page.goto(`/issues/${issue.key}/dashboard`);
        await expect(waitingOf(page.locator("#issue-dashboard-panel"))).toBeVisible();
        await expect
          .poll(() =>
            live.sent.flatMap((frame) => (frame.type === "subscribe" ? [frame.view.kind] : []))
          )
          .toContain("legion_issue");
        await expect
          .poll(() => {
            const legion = live.sent.flatMap((frame) =>
              frame.type === "subscribe" && frame.view.kind === "legion_issue" ? [frame.sub] : []
            );
            return live.received.some(
              (frame) => frame.type === "snapshot" && legion.includes(frame.sub)
            );
          })
          .toBe(true);
      }

      const assets = (await proxiedRequests()).filter((request) =>
        request.path.startsWith("/assets/")
      );
      expect(assets.length).toBeGreaterThan(0);
      expect(assets.filter((request) => request.upstream !== pageProcess)).toEqual([]);
      const sockets = (await (
        await fetch(new URL("/_proxy/sockets", baseUrl))
      ).json()) as ProxiedSocket[];
      for (const path of ["/ws/doc/", "/ws/live"]) {
        const attempted = sockets.filter((socket) => socket.path.startsWith(path));
        expect(attempted.length, `a ${path} socket was attempted`).toBeGreaterThan(0);
        expect(attempted.filter((socket) => socket.upstream !== server)).toEqual([]);
      }

      const loaded = await page
        .locator('head > script[type="module"][src^="/assets/"]')
        .getAttribute("src");
      expect(loaded, `the page was served by ${builds[pageProcess]}`).toBe(
        entryChunkOf(webDistOf(pageProcess))
      );

      const otherBuild = await splitContext(browser, server, pageProcess);
      try {
        const reading = await otherBuild.newPage();
        await measuredLoad(reading, server, pageProcess, () =>
          reading.goto(`/issues/${issue.key}/spec`)
        );
        await expect(documentEditor(reading)).toContainText(
          writable ? edit : "Written before the edit."
        );
      } finally {
        await otherBuild.close();
      }
    } finally {
      await handshakes?.stop();
      await context.close();
    }
  });
}

for (const pageProcess of dispatchProcesses) {
  const peer: DispatchProcess = pageProcess === "a" ? "b" : "a";
  // If this test fails because it is brittle, delete it.
  test(`an already-loaded page of ${builds[pageProcess]} lazy-loads from ${builds[peer]}`, async ({
    browser,
  }) => {
    const context = await splitContext(browser, pageProcess, pageProcess);
    try {
      const page = await context.newPage();
      const assets = new Map<string, number>();
      page.on("response", (response) => {
        const { pathname } = new URL(response.url());
        if (pathname.startsWith("/assets/")) assets.set(pathname, response.status());
      });
      await page.goto("/");
      const settings = page.getByRole("link", { exact: true, name: "Settings" });
      await expect(settings).toBeVisible();
      const entry = entryChunkOf(webDistOf(pageProcess));
      expect(assets.get(entry), "the original document loaded its own entry chunk").toBe(200);
      const alreadyLoaded = new Set(assets.keys());
      const previousRequests = await proxiedRequests();

      await context.addCookies([{ name: pagePinCookie, url: baseUrl, value: peer }]);
      const document = await page.evaluateHandle(() => window.document);
      await settings.click();
      await expect(
        page.getByRole("heading", { exact: true, level: 1, name: "Settings" })
      ).toBeVisible();
      expect(await document.evaluate((before) => before === window.document)).toBe(true);

      const requests = (await proxiedRequests())
        .slice(previousRequests.length)
        .filter(({ path }) => path.startsWith("/assets/"));
      expect(requests.length).toBeGreaterThan(0);
      expect(requests.filter(({ upstream }) => upstream !== peer)).toEqual([]);
      const newScripts = requests
        .map(({ path }) => new URL(path, baseUrl).pathname)
        .filter((path) => path.endsWith(".js") && !alreadyLoaded.has(path));
      expect(
        newScripts.length,
        "Settings loaded JavaScript the original page had not loaded"
      ).toBeGreaterThan(0);
      for (const path of newScripts) {
        expect(assets.get(path), path).toBe(200);
      }

      if (binaryB !== undefined) {
        expect(entry).not.toBe(entryChunkOf(webDistOf(peer)));
      }
      const crossBuild = await fetch(new URL(entry, baseUrl), { headers: pinnedTo(peer) });
      expect(crossBuild.status).toBe(200);
      expect(await crossBuild.text()).toBe(
        readFileSync(resolve(webDistOf(pageProcess), `.${entry}`), "utf8")
      );

      const missing = await page.evaluate(async () => {
        const response = await fetch("/assets/unpublished-cross-build.js", {
          headers: { accept: "text/html" },
        });
        return {
          contentType: response.headers.get("content-type"),
          status: response.status,
          text: await response.text(),
        };
      });
      expect(missing.status, builds[peer]).toBe(404);
      expect(missing.contentType, builds[peer]).toMatch(/^application\/json\b/);
      const body: unknown = JSON.parse(missing.text);
      if (peer === "a" || binaryB === undefined) {
        expect(body).toEqual({ code: "STATIC_NOT_FOUND", error: "not found" });
      } else {
        expect(body).toMatchObject({ error: "not found" });
      }
    } finally {
      await context.close();
    }
  });
}

function savedRow(
  artifactId: string,
  clientId: number,
  change: (tree: Y.XmlFragment) => void
): StoredEditRow {
  const doc = new Y.Doc({ gc: false });
  doc.clientID = clientId;
  const tree = doc.getXmlFragment("prosemirror");
  doc.transact(() => change(tree));
  return { artifactId, at: Date.now(), clientId, seq: 0, update: [...Y.encodeStateAsUpdate(doc)] };
}

async function storedClients(artifactId: string): Promise<Set<number>> {
  const rows = await sql(
    `select encode(update, 'hex') from doc_updates where artifact_id = '${artifactId}' order by version`
  );
  const clients = new Set<number>();
  for (const line of rows.split("\n").filter((row) => row !== "")) {
    for (const struct of Y.decodeUpdate(Buffer.from(line, "hex")).structs) {
      clients.add(struct.id.client);
    }
  }
  return clients;
}

// SLOW(>=2s): the lock is held for more than five seconds by design.
// If this test fails because it is brittle, delete it.
test("a compatible page syncs writable on Dispatch A while a writer holds the document's lock, and its saved rows are applied", async ({
  browser,
}) => {
  const onA = { process: "a" } as const;
  await createProject({ key: "XBL", name: "Cross build lock" }, onA);
  const issue = await createIssue(
    { project: "XBL", spec: "# Locked\n\nWritten before the lock.\n", title: "A held lock" },
    onA
  );
  const artifactId = issue.primary_artifact_id;
  const document = {
    id: artifactId,
    path: `/issues/${issue.key}/spec`,
    shows: "Written before the lock.",
  };
  const earlier = await predictDocumentScope("b", "a", document);
  const pageBuild = earlier.scope === "read-write" ? "b" : "a";

  const resident = await splitContext(browser, "a", "a");
  let tab: BrowserContext | undefined;
  let gate: StoreGate | undefined;
  try {
    if (pageBuild === "a") await letBuildAServeAlone();
    const prediction =
      pageBuild === "b" ? earlier : await predictDocumentScope("a", "a", document, ["a"]);
    expect(prediction.scope, `the lock probe needs a writable page for ${prediction.inputs}`).toBe(
      "read-write"
    );
    tab = await splitContext(browser, pageBuild, "a");
    const residentPage = await resident.newPage();
    await residentPage.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(residentPage)).toContainText("Written before the lock.");
    await expect(connectedDot(residentPage)).toHaveText("connected");

    const hidden = savedRow(artifactId, 0x5eed01, (tree) => {
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText("A hidden saved row.")]);
      tree.insert(0, [paragraph]);
      tree.delete(0, 1);
    });
    const visible = savedRow(artifactId, 0x5eed02, (tree) => {
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText("A visible saved row.")]);
      tree.insert(0, [paragraph]);
    });
    const page = await tab.newPage();
    await page.goto(`/projects/XBL/issues`);
    await seedRows(page, [hidden, visible]);
    const authentication = watchDocumentSockets(page, artifactId);
    const docSockets: { opened: number; closed?: number }[] = [];
    page.on("websocket", (socket) => {
      if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
      const record: { opened: number; closed?: number } = { opened: Date.now() };
      docSockets.push(record);
      socket.on("close", () => {
        record.closed = Date.now();
      });
    });

    const held = await holdDocumentLock(artifactId, Date.now() + 90_000);
    gate = held;
    try {
      await page.goto(`/issues/${issue.key}/spec`);
      await expect
        .soft(
          documentEditor(page),
          "the tab's editor, drawn once its socket syncs, while the lock is held"
        )
        .toBeVisible({ timeout: 15_000 });
      await expect
        .soft(connectedDot(page), "the tab's document socket, connected while the lock is held")
        .toHaveText("connected", { timeout: 1_000 });
      expect
        .soft(
          await page.locator('.dispatch-doc[data-read-only="true"]').count(),
          "read-only editors"
        )
        .toBe(0);
      const opened = docSockets[0]?.opened ?? Date.now();
      await page.waitForTimeout(Math.max(0, opened + 6_000 - Date.now()));
      expect(held.events.at(-1)?.what, "the document's lock, held through the checks").toBe(
        "acquired"
      );
      expect
        .soft(
          docSockets.map((socket) => (socket.closed === undefined ? "open" : "closed")),
          "the tab's document sockets, past five seconds of the held lock"
        )
        .toEqual(["open"]);
      await expectDocumentScope(
        page,
        () => authenticationOutcome(authentication[0], artifactId),
        prediction,
        { phase: "held document lock", document: artifactId, ...prediction.reading },
        "the socket under the lock gets its expected scope"
      );
    } finally {
      await held.commit();
    }

    await expect
      .poll(async () => (await storedClients(artifactId)).has(0x5eed01), {
        message: "the hidden saved row's items in the stored updates",
        timeout: 30_000,
      })
      .toBe(true);
    await expect
      .poll(async () => (await getIssueArtifactText(issue.key, "spec", onA)).markdown, {
        message: "the visible saved row's text in the stored document",
        timeout: 30_000,
      })
      .toContain("A visible saved row.");
  } finally {
    await gate?.close();
    await tab?.close();
    await resident.close();
    if (pageBuild === "a") await restoreProcesses();
  }
});

for (const pageProcess of ["b", "a"] as const) {
  const other: DispatchProcess = pageProcess === "a" ? "b" : "a";
  // SLOW(>=2s): the kept write is only observable across a real reload, so the row pays two
  // If this test fails because it is brittle, delete it.
  test(`a kept write a page of ${pageProcess.toUpperCase()} kept while Dispatch was unreachable lands once from a page of ${other.toUpperCase()} after a reload in the same tab`, async ({
    browser,
  }) => {
    const on = { process: other };
    await createProject({ key: "XB", name: "Cross build" }, on);
    const issue = await createIssue({ project: "XB", title: "A kept write" }, on);
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
      { ...on, actor: seedAgent, as: "agent" }
    );
    const path = `/api/v1/asks/${ask.id}/answer`;
    const issueApi = `/issues/${issue.key}`;

    const context = await splitContext(browser, pageProcess, other);
    try {
      const page = await context.newPage();
      const entry = page.locator('head > script[type="module"][src^="/assets/"]');
      const posts = watchWrites(page, "POST", path);
      const answers = watchAnswers(page, "POST", path);
      const prompts: string[] = [];
      page.on("dialog", (dialog) => {
        prompts.push(dialog.type());
        void dialog.accept();
      });
      let reloading = false;
      let down = true;
      let failed = 0;
      page.on("request", (request) => {
        if (reloading && request.isNavigationRequest() && request.frame() === page.mainFrame()) {
          down = false;
        }
      });
      await page.route(`**${path}`, (route) => {
        if (!down || route.request().method() !== "POST") return route.fallback();
        failed += 1;
        return route.abort("internetdisconnected");
      });

      await measuredLoad(page, pageProcess, other, () =>
        page.goto(`/issues/${issue.key}/conversation`)
      );
      const card = page.getByRole("region", { name: "Conversation" }).getByTestId(`ask-${ask.id}`);
      await expect(card.getByRole("radio", { name: "Ship" })).toBeVisible();
      await expect(entry, `the page is ${builds[pageProcess]}'s`).toHaveAttribute(
        "src",
        entryChunkOf(webDistOf(pageProcess))
      );
      const firstReads = (await proxiedRequests()).filter(
        (request) =>
          request.method === "GET" &&
          request.path.startsWith("/api/") &&
          request.path.includes(issueApi)
      );
      expect(firstReads.length, "the page read the issue").toBeGreaterThan(0);
      expect(
        firstReads.filter((request) => request.upstream !== other),
        `every read of the issue went to ${builds[other]}'s server`
      ).toEqual([]);

      await card.getByRole("radio", { name: "Ship" }).check();
      await card.getByRole("button", { exact: true, name: "Answer" }).click();
      await expect.poll(() => failed, "an attempt failed at the connection").toBeGreaterThan(0);
      const key = posts[0]?.key;
      expect(posts[0]).toEqual({
        input: expect.objectContaining({ selected: ["Ship"] }),
        key: expect.any(String),
      });
      const keptName = `dispatch.write:${key}`;
      await expect
        .poll(async () => Object.keys(await tabEntries(page, keptName)))
        .toEqual([keptName]);
      expect(await keptEntry(page, keptName)).toMatchObject({
        key,
        login: "alice",
        request: { body: expect.objectContaining({ selected: ["Ship"] }), method: "POST", path },
      });
      expect((await proxiedRequests()).filter((request) => request.path === path)).toEqual([]);
      for (const reader of dispatchProcesses) {
        expect(
          (await getAsk(ask.id, { process: reader })).answers ?? [],
          `${builds[reader]}'s server reads no answer`
        ).toEqual([]);
      }

      await context.addCookies([
        { name: pagePinCookie, url: baseUrl, value: other },
        { name: apiPinCookie, url: baseUrl, value: pageProcess },
      ]);
      const mark = (await proxiedRequests()).length;
      reloading = true;
      await measuredLoad(page, other, pageProcess, () => page.reload());
      expect(prompts, "the page asked before the tab left it").toEqual(["beforeunload"]);

      await expect.poll(() => answers.length, { timeout: 30_000 }).toBeGreaterThan(0);
      expect(answers).toEqual([expect.objectContaining({ key, status: 200 })]);
      expect(answers[0]?.replayed, "the answer Dispatch made, not a replay").toBeUndefined();
      expect(posts, "each failed attempt, then the reloaded page's").toHaveLength(failed + 1);
      for (const post of posts) expect(post).toEqual(posts[0]);
      await expect(entry, `the reloaded page is ${builds[other]}'s`).toHaveAttribute(
        "src",
        entryChunkOf(webDistOf(other))
      );
      const afterReload = (await proxiedRequests()).slice(mark);
      expect(
        afterReload
          .filter(
            (request) =>
              request.method === "GET" && request.path === `/issues/${issue.key}/conversation`
          )
          .map((request) => request.upstream),
        `the reloaded page came from ${builds[other]}`
      ).toEqual([other]);
      const reloadedReads = afterReload.filter(
        (request) =>
          request.method === "GET" &&
          request.path.startsWith("/api/") &&
          request.path.includes(issueApi)
      );
      expect(reloadedReads.length, "the reloaded page read the issue").toBeGreaterThan(0);
      expect(
        reloadedReads.filter((request) => request.upstream !== pageProcess),
        `every read of the issue went to ${builds[pageProcess]}'s server`
      ).toEqual([]);
      expect(
        afterReload.filter((request) => request.path === path).map((request) => request.upstream),
        `the one attempt that reached Dispatch went to ${builds[pageProcess]}'s server`
      ).toEqual([pageProcess]);

      for (const reader of dispatchProcesses) {
        expect(
          ((await getAsk(ask.id, { process: reader })).answers ?? []).map(({ selected, user }) => ({
            selected,
            user,
          })),
          `the answers ${builds[reader]}'s server reads`
        ).toEqual([{ selected: ["Ship"], user: "alice" }]);
      }
      expect(
        (await getIssueEvents(issue.key)).filter((event) => event.type === "ask.answered")
      ).toHaveLength(1);
      await expect(card).toContainText(/Answered by alice/);
      await expect.poll(() => keptWrites(page)).toBe(0);
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): a real stop and start of Dispatch B, two Conversation page loads, the reconnect's
// If this test fails because it is brittle, delete it.
test("a tab of a retired build keeps its refused write and its drafts through the reload Dispatch asks for, into build A", async ({
  browser,
}) => {
  const skipped = noRetiredTabOfB();
  if (skipped !== undefined) console.log(skipped);
  test.skip(skipped !== undefined, skipped);

  const onA = { process: "a" } as const;
  await createProject({ key: "XB", name: "Cross build" }, onA);
  const issue = await createIssue({ project: "XB", title: "A retired tab" }, onA);
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { ...onA, actor: seedAgent, as: "agent" }
  );
  const decided = await createAsk(
    issue.key,
    { question: "Which mirror?" },
    { ...onA, actor: seedAgent, as: "agent" }
  );
  await answerAsk(
    decided.id,
    { expected_edited_at: null, selected: [], text: "The left one." },
    { ...onA, login: "bob" }
  );
  const closing = await createIssue({ project: "XB", title: "Closed under a save" }, onA);
  const comment = "A comment the retired tab kept";
  const askDrafts = {
    answer: "An answer the retired tab kept",
    reply: "A reply the retired tab kept",
  };

  const context = await browser.newContext();
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: "b" }]);
  await signIn(context, "alice");
  let stopped = false;
  let retired = false;
  try {
    const page = await context.newPage();
    page.on("dialog", (dialog) => void dialog.accept());
    const entry = page.locator('head > script[type="module"][src^="/assets/"]');
    const sockets = watchLiveSockets(page);
    const closes: (number | undefined)[] = [];
    await page.routeWebSocket(isLiveSocketUrl, (route) => {
      const opened = closes.push(undefined) - 1;
      connect(route, (code) => {
        closes[opened] = code;
      });
    });
    const conversation = page.getByRole("region", { name: "Conversation" });
    const answerBox = conversation.getByTestId(`ask-${ask.id}`).locator("[data-ask-answer]");
    const composer = page
      .getByRole("form", { name: "Comment composer" })
      .getByRole("textbox", { name: "Comment" });
    const replyTurn = page.locator(`[data-turn="ask:${decided.id}"]`);
    const indicator = pendingWrites(page);

    await measuredLoad(page, "b", "b", () => page.goto(`/issues/${issue.key}/conversation`));
    await expect(answerBox).toBeVisible();
    await expect(entry, "the tab runs B's page").toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("b"))
    );
    await expect.poll(() => sockets.received.includes("events_start")).toBe(true);
    expect((await liveSocketsProxied()).map((socket) => socket.upstream)).toEqual(["b"]);

    const { refusedKey, refusedName, saves } = await refuseLabelSave(page, closing, onA);
    const refusedEntry = (await tabEntries(page, refusedName))[refusedName];

    await navigateInApp(page, `/issues/${issue.key}/conversation`);
    await composer.fill(comment);
    await answerBox.fill(askDrafts.answer);
    await replyTurn.getByRole("button", { name: "Write a reply" }).click();
    await replyTurn.getByLabel("Reply").fill(askDrafts.reply);
    for (const [store, text] of Object.entries(askDrafts)) {
      await expect
        .poll(
          async () =>
            Object.values(await tabEntries(page, `dispatch.draft:${store}:`)).filter((kept) =>
              kept.includes(text)
            ).length,
          `the ${store} store keeps its box's draft`
        )
        .toBe(1);
    }
    const kept = {
      ...Object.fromEntries(
        Object.entries(await tabEntries(page, "dispatch.draft:")).filter(([, value]) =>
          Object.values(askDrafts).some((text) => value.includes(text))
        )
      ),
      [refusedName]: refusedEntry,
    };
    expect(Object.keys(kept), "one entry for each ask draft, and the refused write").toHaveLength(
      3
    );
    expect((await tabEntries(page, refusedName))[refusedName], "the refused write as kept").toBe(
      refusedEntry
    );
    await expect(composer).toHaveValue(comment);

    stopped = true;
    await stopProcess("b");
    await expect.poll(() => closes[0], "B closed the tab's live socket as it stopped").toBe(1012);
    await expect
      .poll(async () => (await liveSocketsProxied()).map((socket) => socket.upstream), {
        timeout: 15_000,
      })
      .toEqual(["b", "a"]);
    await expect
      .poll(() => sockets.received.filter((type) => type === "events_start").length, {
        timeout: 15_000,
      })
      .toBe(2);

    retired = true;
    expect(await retireTheStoppedBuild(), "the one build the live registry names").toBe(
      entryChunkOf(webDistOf("a"))
    );
    await rotateLiveSockets();
    const notice = page.getByRole("status", { name: "A new version is available" });
    await expect(notice).toBeVisible();
    await expect
      .poll(() => closes, "the rotation's close, then the close of a retired build's page")
      .toEqual([1012, 4001, 4002]);
    expect((await liveSocketsProxied()).map((socket) => socket.upstream)).toEqual(["b", "a", "a"]);
    await page.waitForTimeout(3_000);
    expect(closes, "the page opened no live socket after the retired build's close").toHaveLength(
      3
    );
    expect(sockets.open.size).toBe(0);

    const atTheNotice = {
      ...(await tabEntries(page, "dispatch.write:")),
      ...(await tabEntries(page, "dispatch.draft:")),
    };
    expect(Object.fromEntries(Object.keys(kept).map((name) => [name, atTheNotice[name]]))).toEqual(
      kept
    );
    await expect(composer).toHaveValue(comment);

    const mark = (await proxiedRequests()).length;
    await measuredLoad(page, "a", "a", () =>
      notice.getByRole("button", { exact: true, name: "Reload" }).click()
    );
    await expect(entry, "the reloaded page is A's").toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("a"))
    );
    expect(
      (await proxiedRequests())
        .slice(mark)
        .filter(
          (request) =>
            request.method === "GET" && request.path === `/issues/${issue.key}/conversation`
        )
        .map((request) => request.upstream),
      "A served the reloaded page"
    ).toEqual(["a"]);
    await expect(indicator).toContainText(`Not saved: Labels of ${closing.key}`);
    await expect(indicator.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
    await expect(indicator.getByRole("button", { exact: true, name: "Discard" })).toBeVisible();
    expect(await keptEntry(page, refusedName)).toMatchObject({
      key: refusedKey,
      state: { refusal: { code: "ISSUE_CLOSED", kind: "api", status: 409 }, status: "refused" },
    });
    await expect(composer).toHaveValue(comment);
    await expect(answerBox).toHaveValue(askDrafts.answer);
    await replyTurn.getByRole("button", { name: "Write a reply" }).click();
    await expect(replyTurn.getByLabel("Reply")).toHaveValue(askDrafts.reply);
    expect(
      saves.map((write) => write.key),
      "nothing went out under the refused write's key"
    ).toEqual([refusedKey]);
  } finally {
    await context.close();
    if (retired) await restoreRetiredBuilds();
    if (stopped) await startProcess("b");
  }
});

// If this test fails because it is brittle, delete it.
test("a document holding newer content shows that state and no replace drop zone", async ({
  browser,
}) => {
  test.skip(
    binaryB !== undefined,
    "the newer-content hook is this tree's; Dispatch B runs the previous build (DISPATCH_E2E_BINARY_B)"
  );
  await createProject({ key: "NEW", name: "Newer content" }, { process: "a" });
  const issue = await createIssue(
    { project: "NEW", spec: "Written before the newer element.\n", title: "Newer content" },
    { process: "a" }
  );
  const injected = await fetch(
    new URL(`/api/v1/artifacts/${issue.primary_artifact_id}/_test/newer-content`, baseUrl),
    { headers: { Authorization: `Bearer ${e2eAgentToken}` }, method: "POST" }
  );
  expect(injected.status, await injected.text()).toBe(204);
  for (const target of dispatchProcesses) {
    const text = await fetch(
      new URL(`/api/v1/artifacts/${issue.primary_artifact_id}/text`, baseUrl),
      { headers: { Authorization: `Bearer ${e2eAgentToken}`, ...pinnedTo(target) } }
    );
    expect(text.status).toBe(409);
    expect(await text.text()).toContain('"code":"DOC_NEWER_CONTENT"');
  }

  for (const target of dispatchProcesses) {
    const context = await splitContext(browser, target, target);
    try {
      const page = await context.newPage();
      await measuredLoad(page, target, target, () => page.goto(`/issues/${issue.key}/spec`));
      const editor = page.getByRole("region", { name: "Document editor" });
      await expect(
        editor.getByRole("status").filter({
          hasText: "This document holds content this version of Dispatch cannot show yet.",
        })
      ).toBeVisible();
      await expect(
        editor.getByText("Upload markdown to replace and repair this document.")
      ).toHaveCount(0);
      await expect(editor.getByLabel("Upload artifact")).toHaveCount(0);
      await expect(documentEditor(page)).toBeHidden();
    } finally {
      await context.close();
    }
  }
});

const commentBodies = {
  edit: "The plan as the open editor would have it.",
  first: "The plan as alice first wrote it.",
  other: "The plan as alice changed it from another session.",
} as const;

const bodyReadMs =
  NO_ROUTE_RETRY_DELAYS_MS.reduce((total, wait) => total + wait, 0) * 1.25 + expectTimeout;

const noPreviousBuild =
  binaryB === undefined
    ? "one build: Dispatch B runs this tree (DISPATCH_E2E_BINARY_B is unset), so no page or " +
      "server of a build before the comment body routes takes part in the comment edit rows"
    : assetsContain(webDistOf("b"), "comment-body-save")
      ? "Dispatch B already carries the comment body routes and takes a kept body save back to its " +
        "editor. The comment edit rows need a build before those routes."
      : undefined;

const dropsKeptHeaders =
  noPreviousBuild === undefined && !assetsContain(webDistOf("b"), "Dispatch-Message-Source")
    ? "Dispatch B's page keeps only a kept request's body, method and path when it rewrites the " +
      "record, so it drops the If-Match this tree's page kept with the save, and this tree's " +
      "page then never sends the save. Row (d) needs a previous build whose page keeps a kept " +
      "request's headers."
    : undefined;

async function seedCommentEdit(process: DispatchProcess, title: string) {
  const on = { process };
  await createProject({ key: "XB", name: "Cross build" }, on);
  const issue = await createIssue({ project: "XB", title }, on);
  const comment = await createComment(issue.key, { body: commentBodies.first }, on);
  return { comment, issue };
}

function commentCard(page: Page, id: string): Locator {
  return page.locator(`[data-turn="comment:${id}"]`);
}

function commentRoutes(id: string): string[] {
  return [`/api/v1/comments/${id}`, `/api/v2/comments/${id}`];
}

async function storedBodies(id: string) {
  const [a, b] = await Promise.all(
    dispatchProcesses.map(async (process) => (await getComment(id, { process })).comment.body)
  );
  return { a, b };
}

interface ReadAnswer {
  readonly error: string | undefined;
  readonly status: number;
}

/**
 *  polls `answers` up to `sent`. */
async function watchReads(
  page: Page,
  path: string
): Promise<{ answers: ReadAnswer[]; sent: string[] }> {
  const sent: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "GET" && new URL(request.url()).pathname === path) {
      sent.push(request.url());
    }
  });
  const answers = await routedAnswers(page, "GET", path, (_request, answer, body) => ({
    error:
      body !== null && typeof body === "object" && "error" in body ? String(body.error) : undefined,
    status: answer.status(),
  }));
  return { answers, sent };
}

// SLOW(>=2s): a Conversation page load and two reads of the body, each sent again after each of
// If this test fails because it is brittle, delete it.
test(`a comment edit (a): a page of ${builds.a} against the server of ${builds.b} is answered no route for the comment's body, saves nothing over another session's body, and keeps the edit in the editor`, async ({
  browser,
}) => {
  if (noPreviousBuild !== undefined) console.log(noPreviousBuild);
  test.skip(noPreviousBuild !== undefined, noPreviousBuild);
  const { comment, issue } = await seedCommentEdit("b", "A comment edit with no body route");
  const bodyPath = `/api/v2/comments/${comment.id}/body`;

  const context = await splitContext(browser, "a", "b");
  try {
    const page = await context.newPage();
    const entry = page.locator('head > script[type="module"][src^="/assets/"]');
    const writes = watchWritesUnder(page, commentRoutes(comment.id));
    const reads = await watchReads(page, bodyPath);
    let intercepted = 0;
    await page.routeWebSocket(isLiveSocketUrl, (route) => {
      intercepted += 1;
      return route.close({ code: 1011, reason: "test network drop" });
    });
    await measuredLoad(page, "a", "b", () => page.goto(`/issues/${issue.key}/conversation`));
    await expect
      .poll(() => intercepted, { message: "the live socket the route closed" })
      .toBeGreaterThan(0);
    await expect(entry, `the page is ${builds.a}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("a"))
    );
    const card = commentCard(page, comment.id);
    await card.getByRole("button", { name: "Expand thread" }).click();
    await card.getByRole("button", { exact: true, name: "Edit" }).click();
    const field = card.getByLabel("Edit comment");
    await expect(field).toHaveValue(commentBodies.first);
    const save = card.getByRole("button", { exact: true, name: "Save" });
    await expect(save).toBeVisible({ timeout: bodyReadMs });
    const perRead = reads.sent.length;

    await editComment(comment.id, { body: commentBodies.other }, { process: "b" });

    await field.fill(commentBodies.edit);
    await save.click();
    await expect
      .poll(() => writes.length > 0 || (perRead > 0 && reads.sent.length >= 2 * perRead), {
        timeout: bodyReadMs,
      })
      .toBe(true);
    expect(writes, "no PATCH and no PUT of the comment left the page").toEqual([]);
    await expect.poll(() => reads.answers.length, { timeout: bodyReadMs }).toBe(reads.sent.length);
    expect(await storedBodies(comment.id), "the body each server holds").toEqual({
      a: commentBodies.other,
      b: commentBodies.other,
    });
    expect(perRead, "the attempts of the read as the editor opened").toBeGreaterThan(0);
    expect(reads.sent.length, "the press read the body again").toBeGreaterThan(perRead);
    expect(
      reads.answers.map(({ error, status }) => ({
        noRoute: error?.startsWith(`${NO_ROUTE_MESSAGE_PREFIX}GET ${bodyPath}`) === true,
        status,
      })),
      "every read of the body was answered 404 no route"
    ).toEqual(reads.answers.map(() => ({ noRoute: true, status: 404 })));
    expect(
      (await proxiedRequests())
        .filter((request) => request.path === bodyPath)
        .map((request) => request.upstream),
      `every read of the body went to ${builds.b}'s server`
    ).toEqual(reads.sent.map(() => "b"));
    const readFailed = card
      .getByRole("alert")
      .filter({ hasText: "Couldn't read this comment, so Save waits until it can." });
    await expect(readFailed.getByRole("button", { name: "Retry" })).toBeVisible();
    await expect(save).toBeVisible();
    await expect(field).toHaveValue(commentBodies.edit);
    await expect(field).toBeEditable();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three page loads in one tab - the previous build's page, this tree's and the
// If this test fails because it is brittle, delete it.
test(`a comment edit (b): an edit a page of ${builds.b} kept unsent is never sent by a page of ${builds.a} reloaded in the same tab, which shows it beside the body, and a page of ${builds.b} reloaded after it finds the record as it wrote it and makes the edit`, async ({
  browser,
}) => {
  if (noPreviousBuild !== undefined) console.log(noPreviousBuild);
  test.skip(noPreviousBuild !== undefined, noPreviousBuild);
  const { comment, issue } = await seedCommentEdit("b", "A comment edit kept unsent");
  const editPath = `/api/v1/comments/${comment.id}`;
  const bodyPath = `/api/v2/comments/${comment.id}/body`;

  const context = await splitContext(browser, "b", "b");
  try {
    const page = await context.newPage();
    page.on("dialog", (dialog) => void dialog.accept());
    const entry = page.locator('head > script[type="module"][src^="/assets/"]');
    const patches = watchWrites(page, "PATCH", editPath);
    const apiWrites = watchWritesUnder(page, ["/api"]);
    const commentWrites = watchWritesUnder(page, commentRoutes(comment.id));
    await keepTabEntriesAtLoad(page, "dispatch.write:");
    const reloaded = Promise.withResolvers<void>();
    const held = holdFirstRequest(page, `**${editPath}`, "PATCH", reloaded.promise);

    await measuredLoad(page, "b", "b", () => page.goto(`/issues/${issue.key}/conversation`));
    await expect(entry, `the page is ${builds.b}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("b"))
    );
    const card = commentCard(page, comment.id);
    await card.getByRole("button", { name: "Expand thread" }).click();
    await card.getByRole("button", { exact: true, name: "Edit" }).click();
    const field = card.getByLabel("Edit comment");
    await expect(field).toHaveValue(commentBodies.first);
    await field.fill(commentBodies.edit);
    await card.getByRole("button", { exact: true, name: "Save" }).click();
    await held;
    await expect.poll(() => patches.length).toBe(1);
    const key = patches[0]?.key;
    expect(patches[0], `${builds.b}'s page saves the edit with PATCH, under a key`).toEqual({
      input: expect.objectContaining({ body: commentBodies.edit }),
      key: expect.any(String),
    });
    const keptName = `dispatch.write:${key}`;
    await expect
      .poll(async () => Object.keys(await tabEntries(page, keptName)))
      .toEqual([keptName]);
    expect(await keptEntry(page, keptName)).toMatchObject({
      detail: { mutationKey: ["comment-edit", comment.id], request: { edit: { id: comment.id } } },
      key,
      kind: "composer",
      login: "alice",
    });
    expect(await storedBodies(comment.id), "no server holds the edit").toEqual({
      a: commentBodies.first,
      b: commentBodies.first,
    });
    expect(
      (await proxiedRequests()).filter(
        (request) => request.method === "PATCH" && request.path === editPath
      ),
      "the save reached neither server"
    ).toEqual([]);

    await context.addCookies([
      { name: pagePinCookie, url: baseUrl, value: "a" },
      { name: apiPinCookie, url: baseUrl, value: "a" },
    ]);
    const checked = answerTo(page, "GET", bodyPath);
    const rolled = {
      api: apiWrites.length,
      comment: commentWrites.length,
      proxied: (await proxiedRequests()).length,
    };
    await measuredLoad(page, "a", "a", () => page.reload());
    reloaded.resolve();
    await expect(entry, `the reloaded page is ${builds.a}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("a"))
    );
    const kept = (await tabEntriesAtLoad(page))[keptName];
    expect(kept, `the record ${builds.b}'s page left in the tab`).toEqual(expect.any(String));
    expect((await checked).status()).toBe(200);
    await card.getByRole("button", { name: "Expand thread" }).click();
    await expect(
      card.getByRole("status").filter({
        hasText:
          "An earlier version of this page kept your edit, and this comment does not hold it",
      })
    ).toContainText(commentBodies.edit);
    await expect(field).toHaveValue(commentBodies.first);
    await expect(field).not.toBeEditable();
    await expect(card.getByRole("button", { name: "Use my edit" })).toBeVisible();
    await expect(card.getByRole("button", { name: "Discard my edit" })).toBeVisible();
    expect(
      apiWrites.slice(rolled.api).filter((write) => write.key === key),
      `${builds.a}'s page sent nothing under the kept edit's key`
    ).toEqual([]);
    expect(
      commentWrites.slice(rolled.comment),
      `${builds.a}'s page sent no write of the comment`
    ).toEqual([]);
    const checks = (await proxiedRequests())
      .slice(rolled.proxied)
      .filter((request) => request.path === bodyPath);
    expect(checks.length, `${builds.a}'s page read the comment's body`).toBeGreaterThan(0);
    expect(
      checks.filter((request) => request.upstream !== "a"),
      `every read of the body went to ${builds.a}'s server`
    ).toEqual([]);

    await context.addCookies([
      { name: pagePinCookie, url: baseUrl, value: "b" },
      { name: apiPinCookie, url: baseUrl, value: "b" },
    ]);
    const made = answerTo(page, "PATCH", editPath);
    const rolledBack = commentWrites.length;
    await page.reload();
    await expect(entry, `the page rolled back to is ${builds.b}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("b"))
    );
    expect(
      (await tabEntriesAtLoad(page))[keptName],
      `the record as ${builds.b}'s page wrote it, under its own name`
    ).toBe(kept);
    const landed = await made;
    expect({
      key: landed.request().headers()["idempotency-key"],
      replayed: landed.headers()["idempotency-replayed"] ?? null,
      status: landed.status(),
    }).toEqual({ key, replayed: null, status: 200 });
    expect(
      commentWrites.slice(rolledBack),
      `${builds.b}'s page made the kept write, under its key`
    ).toEqual([{ key, method: "PATCH", path: editPath }]);
    expect(patches.at(-1), "with the body it sent first").toEqual(patches[0]);
    expect(await storedBodies(comment.id), "the body each server holds").toEqual({
      a: commentBodies.edit,
      b: commentBodies.edit,
    });
    await expect.poll(() => tabEntries(page, keptName), "the made write left the tab").toEqual({});
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two page loads in one tab, the previous build's page and this tree's, with the
// If this test fails because it is brittle, delete it.
test(`a comment edit (c): an edit a page of ${builds.b} kept after Dispatch stored it, its answer lost, is ended as made by a page of ${builds.a} reloaded in the same tab, which sends nothing`, async ({
  browser,
}) => {
  if (noPreviousBuild !== undefined) console.log(noPreviousBuild);
  test.skip(noPreviousBuild !== undefined, noPreviousBuild);
  const { comment, issue } = await seedCommentEdit("b", "A comment edit stored, its answer lost");
  const editPath = `/api/v1/comments/${comment.id}`;
  const bodyPath = `/api/v2/comments/${comment.id}/body`;

  const context = await splitContext(browser, "b", "b");
  try {
    const page = await context.newPage();
    page.on("dialog", (dialog) => void dialog.accept());
    const entry = page.locator('head > script[type="module"][src^="/assets/"]');
    const patches = watchWrites(page, "PATCH", editPath);
    const apiWrites = watchWritesUnder(page, ["/api"]);
    const commentWrites = watchWritesUnder(page, commentRoutes(comment.id));
    const reloaded = Promise.withResolvers<void>();
    const reached = dropFirstAnswer(page, `**${editPath}`, "PATCH", reloaded.promise);

    await measuredLoad(page, "b", "b", () => page.goto(`/issues/${issue.key}/conversation`));
    await expect(entry, `the page is ${builds.b}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("b"))
    );
    const card = commentCard(page, comment.id);
    await card.getByRole("button", { name: "Expand thread" }).click();
    await card.getByRole("button", { exact: true, name: "Edit" }).click();
    const field = card.getByLabel("Edit comment");
    await expect(field).toHaveValue(commentBodies.first);
    await field.fill(commentBodies.edit);
    await card.getByRole("button", { exact: true, name: "Save" }).click();
    expect(await reached, "Dispatch made the save").toBe(200);
    await expect.poll(() => patches.length).toBe(1);
    const key = patches[0]?.key;
    expect(patches[0], `${builds.b}'s page saves the edit with PATCH, under a key`).toEqual({
      input: expect.objectContaining({ body: commentBodies.edit }),
      key: expect.any(String),
    });
    const keptName = `dispatch.write:${key}`;
    await expect
      .poll(async () => Object.keys(await tabEntries(page, keptName)))
      .toEqual([keptName]);
    expect(await storedBodies(comment.id), "both servers hold the edit").toEqual({
      a: commentBodies.edit,
      b: commentBodies.edit,
    });

    await context.addCookies([
      { name: pagePinCookie, url: baseUrl, value: "a" },
      { name: apiPinCookie, url: baseUrl, value: "a" },
    ]);
    const checked = answerTo(page, "GET", bodyPath);
    const rolled = {
      api: apiWrites.length,
      comment: commentWrites.length,
      proxied: (await proxiedRequests()).length,
    };
    await measuredLoad(page, "a", "a", () => page.reload());
    reloaded.resolve();
    await expect(entry, `the reloaded page is ${builds.a}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("a"))
    );
    const read = await checked;
    expect({ body: (await read.json()).body, status: read.status() }).toEqual({
      body: commentBodies.edit,
      status: 200,
    });
    await expect
      .poll(() => tabEntries(page, keptName), "the write ended as made, its record gone")
      .toEqual({});
    expect(
      apiWrites.slice(rolled.api).filter((write) => write.key === key),
      `${builds.a}'s page sent nothing under the kept edit's key`
    ).toEqual([]);
    expect(
      commentWrites.slice(rolled.comment),
      `${builds.a}'s page sent no write of the comment`
    ).toEqual([]);
    const checks = (await proxiedRequests())
      .slice(rolled.proxied)
      .filter((request) => request.path === bodyPath);
    expect(checks.length, `${builds.a}'s page read the comment's body`).toBeGreaterThan(0);
    expect(
      checks.filter((request) => request.upstream !== "a"),
      `every read of the body went to ${builds.a}'s server`
    ).toEqual([]);
    expect(
      (await proxiedRequests()).filter(
        (request) => request.method === "PATCH" && request.path === editPath
      ),
      "the one save that reached Dispatch, before the roll"
    ).toHaveLength(1);
    await card.getByRole("button", { name: "Expand thread" }).click();
    await expect(card).toContainText(commentBodies.edit);
    await expect(field).toHaveCount(0);
    await expect(card.getByRole("button", { name: "Use my edit" })).toHaveCount(0);
    expect(await storedBodies(comment.id), "the body each server holds").toEqual({
      a: commentBodies.edit,
      b: commentBodies.edit,
    });
  } finally {
    await context.close();
  }
});

interface BodySave {
  readonly body: unknown;
  readonly ifMatch: string | undefined;
}

function watchBodySaves(page: Page, path: string): BodySave[] {
  const saves: BodySave[] = [];
  page.on("request", (request) => {
    if (request.method() === "PUT" && new URL(request.url()).pathname === path) {
      saves.push({ body: request.postDataJSON(), ifMatch: request.headers()["if-match"] });
    }
  });
  return saves;
}

async function keptBodySaves(page: Page, path: string): Promise<unknown[]> {
  return Object.values(await tabEntries(page, "dispatch.write:"))
    .map((json): unknown => JSON.parse(json))
    .filter(
      (kept) =>
        typeof kept === "object" &&
        kept !== null &&
        "request" in kept &&
        typeof kept.request === "object" &&
        kept.request !== null &&
        "path" in kept.request &&
        kept.request.path === path
    );
}

// SLOW(>=2s): three page loads in one tab, and the save's deadline (`SEND_DEADLINE_MS`, 30 s) of
// If this test fails because it is brittle, delete it.
test(`a comment edit (d): a save a page of ${builds.a} kept unsent is listed in the Pending changes of a page of ${builds.b} reloaded in the same tab, whose Retry is refused for want of If-Match, and a page of ${builds.a} reloaded after it sends the save held to the ETag the edit was made against`, async ({
  browser,
}) => {
  if (noPreviousBuild !== undefined) console.log(noPreviousBuild);
  test.skip(noPreviousBuild !== undefined, noPreviousBuild);
  if (dropsKeptHeaders !== undefined) console.log(dropsKeptHeaders);
  test.skip(dropsKeptHeaders !== undefined, dropsKeptHeaders);
  const { comment, issue } = await seedCommentEdit("a", "A comment edit kept through a rollback");
  const bodyPath = `/api/v2/comments/${comment.id}/body`;
  const proxiedSaves = async () =>
    (await proxiedRequests()).filter(
      (request) => request.method === "PUT" && request.path === bodyPath
    );

  const context = await splitContext(browser, "a", "a");
  try {
    const page = await context.newPage();
    await page.clock.install();
    page.on("dialog", (dialog) => void dialog.accept());
    const entry = page.locator('head > script[type="module"][src^="/assets/"]');
    const saves = watchBodySaves(page, bodyPath);
    const down = await outage(page, `**${bodyPath}`, "PUT");

    await measuredLoad(page, "a", "a", () => page.goto(`/issues/${issue.key}/conversation`));
    await expect(entry, `the page is ${builds.a}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("a"))
    );
    const card = commentCard(page, comment.id);
    await card.getByRole("button", { name: "Expand thread" }).click();
    const opening = answerTo(page, "GET", bodyPath);
    await card.getByRole("button", { exact: true, name: "Edit" }).click();
    const field = card.getByLabel("Edit comment");
    await expect(field).toHaveValue(commentBodies.first);
    const read = await opening;
    const etag = read.headers().etag;
    expect({ etag, status: read.status() }, "the editor read the body and its ETag").toEqual({
      etag: expect.any(String),
      status: 200,
    });
    const save = card.getByRole("button", { exact: true, name: "Save" });
    await expect(save).toBeVisible();
    await field.fill(commentBodies.edit);
    await save.click();
    await expect.poll(() => saves.length, "the page retried its blocked save").toBeGreaterThan(1);
    await page.clock.fastForward(SEND_DEADLINE_MS + 1);
    const stop = card.getByRole("button", { name: "Stop trying" });
    await expect(stop).toBeVisible({ timeout: SEND_DEADLINE_MS + expectTimeout });
    await stop.click();
    await expect
      .poll(() => keptBodySaves(page, bodyPath), { message: "the save the tab keeps, stopped" })
      .toEqual([
        expect.objectContaining({ state: { refusal: { kind: "stopped" }, status: "refused" } }),
      ]);
    expect(
      (await keptBodySaves(page, bodyPath))[0],
      `the save ${builds.a}'s page keeps, as a write the previous build's Pending changes lists`
    ).toMatchObject({
      detail: {
        mutationKey: ["comment-body-save", "comment-edit", comment.id],
        request: {
          edit: { base: commentBodies.first, id: comment.id },
          editSave: { ifMatch: etag },
        },
      },
      kind: "composer",
      login: "alice",
      presentation: "indicator",
      request: { ifMatch: etag, method: "PUT", path: bodyPath },
    });
    expect(saves.length, "the save was tried").toBeGreaterThan(0);
    expect(
      saves.map(({ ifMatch }) => ifMatch),
      "every attempt was held to the ETag the editor read"
    ).toEqual(saves.map(() => etag));
    expect(await proxiedSaves(), "no attempt of the save reached either server").toEqual([]);
    expect(await storedBodies(comment.id), "no server holds the edit").toEqual({
      a: commentBodies.first,
      b: commentBodies.first,
    });

    down.end();
    await context.addCookies([
      { name: pagePinCookie, url: baseUrl, value: "b" },
      { name: apiPinCookie, url: baseUrl, value: "a" },
    ]);
    const rolledBack = saves.length;
    await measuredLoad(page, "b", "a", () => page.reload());
    await expect(entry, `the page rolled back to is ${builds.b}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("b"))
    );
    const listed = pendingWrites(page).locator("li").filter({ hasText: "Not saved: Comment" });
    const retry = listed.getByRole("button", { exact: true, name: "Retry" });
    const discard = listed.getByRole("button", { exact: true, name: "Discard" });
    await expect(retry).toBeVisible();
    await expect(discard).toBeVisible();
    expect(
      saves.slice(rolledBack),
      `${builds.b}'s page sent nothing of the save before its Retry`
    ).toEqual([]);

    const retried = answerTo(page, "PUT", bodyPath);
    await retry.click();
    const refusal = await retried;
    expect(
      {
        code: (await refusal.json()).code,
        ifMatch: refusal.request().headers()["if-match"],
        status: refusal.status(),
      },
      `${builds.b}'s Retry, refused by ${builds.a}'s server`
    ).toEqual({ code: "PRECONDITION_REQUIRED", ifMatch: undefined, status: 400 });
    expect(
      saves.slice(rolledBack),
      "the Retry's one attempt, the kept PUT with no If-Match"
    ).toEqual([
      { body: expect.objectContaining({ body: commentBodies.edit }), ifMatch: undefined },
    ]);
    expect(
      (await proxiedSaves()).map((request) => request.upstream),
      `the Retry went to ${builds.a}'s server`
    ).toEqual(["a"]);
    expect(await storedBodies(comment.id), "the body stays as it was stored").toEqual({
      a: commentBodies.first,
      b: commentBodies.first,
    });
    await expect(listed).toContainText("Not saved: Comment");
    await expect(discard).toBeVisible();

    await editComment(comment.id, { body: commentBodies.other }, { process: "a" });

    await context.addCookies([
      { name: pagePinCookie, url: baseUrl, value: "a" },
      { name: apiPinCookie, url: baseUrl, value: "a" },
    ]);
    const rolled = saves.length;
    const takenUp = answerTo(page, "PUT", bodyPath);
    await page.reload();
    await expect(entry, `the reloaded page is ${builds.a}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("a"))
    );
    const made = await takenUp;
    expect(
      {
        code: (await made.json()).code,
        ifMatch: made.request().headers()["if-match"],
        status: made.status(),
      },
      `${builds.a}'s page sent the save held to the ETag its edit was made against`
    ).toEqual({ code: "PRECONDITION_FAILED", ifMatch: etag, status: 409 });
    expect(saves.slice(rolled), "the one save it sent, with the edit").toEqual([
      { body: expect.objectContaining({ body: commentBodies.edit }), ifMatch: etag },
    ]);
    expect(await storedBodies(comment.id), "the other session's body stays").toEqual({
      a: commentBodies.other,
      b: commentBodies.other,
    });
    await card.getByRole("button", { name: "Expand thread" }).click();
    const changedNote = "This comment changed since you wrote your edit.";
    const beside = card.getByRole("status").filter({ hasText: changedNote });
    await expect(beside).toContainText(commentBodies.edit);
    await expect(field).toHaveValue(commentBodies.other);
    await expect(field).not.toBeEditable();
    await expect(card.getByRole("button", { name: "Use my edit" })).toBeVisible();
    await expect(card.getByRole("button", { name: "Discard my edit" })).toBeVisible();
  } finally {
    await context.close();
  }
});

const noBodySaveTakeUp =
  binaryB === undefined
    ? "one build: Dispatch B runs this tree (DISPATCH_E2E_BINARY_B is unset), so no page of a " +
      "previous build takes up the save in row (e)"
    : assetsContain(webDistOf("b"), "comment-body-save")
      ? undefined
      : "Dispatch B is a build before the comment body routes, which never makes this tree's " +
        "kept save again; row (d) reads what its page does with it.";

const SHORT_BLOCKS = "One\n\nTwo\n\nSix";

for (const [ends, typedBefore, typedAfter] of [
  ["with whitespace at its ends", "   \n   \n", "!  "],
  ["with no whitespace at its ends (the control)", "", "!"],
] as const) {
  // SLOW(>=2s): two page loads in one tab, an editor's read of the body, and the save made again
  // If this test fails because it is brittle, delete it.
  test(`a comment edit (e): a save of an edit ${ends} a page of ${builds.a} kept unsent is made by a page of ${builds.b} reloaded in the same tab, as typed less its ends, each block keeping its id`, async ({
    browser,
  }) => {
    if (noBodySaveTakeUp !== undefined) console.log(noBodySaveTakeUp);
    test.skip(noBodySaveTakeUp !== undefined, noBodySaveTakeUp);
    const on = { process: "a" as const };
    await createProject({ key: "XB", name: "Cross build" }, on);
    const issue = await createIssue({ project: "XB", title: `A trimmed edit ${ends}` }, on);
    const comment = await createComment(issue.key, { body: SHORT_BLOCKS }, on);
    const bodyPath = `/api/v2/comments/${comment.id}/body`;
    const blocksOf = async () =>
      ((await getCommentBlocks(comment.id, on)).blocks ?? []).map(({ id, text }) => ({ id, text }));
    const before = await blocksOf();
    expect(before, "the comment's three blocks, each with an id").toEqual([
      { id: expect.any(String), text: "One" },
      { id: expect.any(String), text: "Two" },
      { id: expect.any(String), text: "Six" },
    ]);

    const context = await splitContext(browser, "a", "a");
    try {
      const page = await context.newPage();
      page.on("dialog", (dialog) => void dialog.accept());
      const entry = page.locator('head > script[type="module"][src^="/assets/"]');
      const saves = watchBodySaves(page, bodyPath);
      let reloading = false;
      let down = true;
      page.on("framenavigated", (frame) => {
        if (reloading && frame === page.mainFrame()) down = false;
      });
      await page.route(`**${bodyPath}`, (route) =>
        down && route.request().method() === "PUT"
          ? route.abort("internetdisconnected")
          : route.fallback()
      );
      await measuredLoad(page, "a", "a", () => page.goto(`/issues/${issue.key}/conversation`));
      await expect(entry, `the page is ${builds.a}'s`).toHaveAttribute(
        "src",
        entryChunkOf(webDistOf("a"))
      );
      const card = commentCard(page, comment.id);
      await card.getByRole("button", { name: "Expand thread" }).click();
      const opening = answerTo(page, "GET", bodyPath);
      await card.getByRole("button", { exact: true, name: "Edit" }).click();
      const field = card.getByLabel("Edit comment");
      await expect(field).toHaveValue(SHORT_BLOCKS);
      expect((await opening).status(), "the editor read the body and its blocks").toBe(200);
      const save = card.getByRole("button", { exact: true, name: "Save" });
      await expect(save).toBeVisible();
      await field.press("Control+End");
      await field.pressSequentially(typedAfter);
      await field.press("Control+Home");
      for (const character of typedBefore) {
        if (character === "\n") await field.press("Enter");
        else await field.pressSequentially(character);
      }
      const typed = `${typedBefore}${SHORT_BLOCKS}${typedAfter}`;
      await expect(field).toHaveValue(typed);
      await save.click();
      await expect
        .poll(() => keptBodySaves(page, bodyPath), { message: "the save the tab keeps" })
        .toHaveLength(1);
      await expect.poll(() => saves.length, { message: "the save was tried" }).toBeGreaterThan(0);
      expect(
        (saves[0]?.body as { blocks?: { id: string }[] } | undefined)?.blocks?.map(({ id }) => id),
        "the save carries each block's id"
      ).toEqual(before.map(({ id }) => id));
      expect(
        (await proxiedRequests()).filter(
          (request) => request.method === "PUT" && request.path === bodyPath
        ),
        "no attempt of the save reached either server"
      ).toEqual([]);

      await context.addCookies([
        { name: pagePinCookie, url: baseUrl, value: "b" },
        { name: apiPinCookie, url: baseUrl, value: "b" },
      ]);
      const madeAgain = answerTo(page, "PUT", bodyPath);
      reloading = true;
      await measuredLoad(page, "b", "b", () => page.reload());
      await expect(entry, `the page rolled back to is ${builds.b}'s`).toHaveAttribute(
        "src",
        entryChunkOf(webDistOf("b"))
      );
      const made = await madeAgain;
      const answer: unknown = await made.json().catch(() => null);
      expect(
        {
          code:
            answer !== null && typeof answer === "object" && "code" in answer
              ? answer.code
              : undefined,
          status: made.status(),
        },
        `${builds.b}'s page made the save again from the tab's record`
      ).toEqual({ code: undefined, status: 200 });
      const stored = typed.trim();
      expect(
        await storedBodies(comment.id),
        "the comment holds the edit as typed less its ends"
      ).toEqual({
        a: stored,
        b: stored,
      });
      expect(await blocksOf(), "each block keeps its id, the reworded one included").toEqual([
        { id: before[0]?.id, text: "One" },
        { id: before[1]?.id, text: "Two" },
        { id: before[2]?.id, text: "Six!" },
      ]);
    } finally {
      await context.close();
    }
  });
}

function noRoleMentions(): string | undefined {
  if (binaryB === undefined || readFileSync(binaryB).includes("dispatch://role/")) {
    return undefined;
  }
  return (
    `the server of ${builds.b} holds no dispatch://role/ in its binary, so its build resolves no ` +
    "role mention and stores a comment's session mention alone, whatever the page read"
  );
}

// SLOW(>=2s): a Conversation page load, and a send that waits for its parties' states, which a B
// If this test fails because it is brittle, delete it.
test(`a page of ${builds.a} sends a comment naming a session and a role against the server of ${builds.b}`, async ({
  browser,
}) => {
  const reason = noRoleMentions();
  if (reason !== undefined) console.log(reason);
  test.skip(reason !== undefined, reason);
  await setLiveSessions([plannerSession, reviewerSession]);
  const on = { process: "b" } as const;
  await createProject({ key: "XM", name: "Cross build mentions" }, on);
  const issue = await createIssue({ project: "XM", title: "Name a party" }, on);
  const role = "reviewer";
  const body = `Over to ${plannerMention} and [@${role}](dispatch://role/${role}).`;
  const context = await splitContext(browser, "a", "b");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const composer = page.getByRole("form", { name: "Comment composer" });
    const field = composer.getByRole("textbox", { name: "Comment" });
    await field.fill(body);
    await field.press("Control+Enter");
    await expect
      .poll(
        async () => {
          const comments = await listComments(issue.key, undefined, on);
          const sent = comments.find((comment) => comment.body === body);
          const mentions = (sent?.mentions ?? []).map(
            ({ delivery, target }) => `${target} ${delivery}`
          );
          return mentions.sort();
        },
        { message: `${builds.b} stores the comment with both mentions`, timeout: bodyReadMs }
      )
      .toEqual([`role:${role} aside`, `session:${plannerSession.session_id} aside`]);
    await expect(composer.getByText("Couldn't send")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

const noOlderSavedEdits =
  binaryB === undefined
    ? "one build: Dispatch B runs this tree (DISPATCH_E2E_BINARY_B is unset), so no page or " +
      "server of a build before the kept rows takes part in the saved-edit rows"
    : assetsContain(webDistOf("b"), "Unsent edits that could not be sent")
      ? "Dispatch B's page already keeps a removed document's saved edits and lists them. The " +
        "saved-edit rows need a build before the kept rows."
      : undefined;

const savedEditText = "Written before the edits.";

async function savedEditDocuments(
  title: string,
  names: readonly string[],
  project = "XB"
): Promise<SavedEditDocument[]> {
  const onA = { process: "a" } as const;
  await createProject(
    { key: project, name: project === "XB" ? "Cross build" : `Cross build ${project}` },
    onA
  );
  const issue = await createIssue({ project, title }, onA);
  const made: SavedEditDocument[] = [];
  for (const name of names) {
    const { artifact } = await createIssueArtifact(
      issue.key,
      { content: `# ${name}\n\n${savedEditText}\n`, name },
      onA
    );
    made.push({
      id: artifact.id,
      path: `/issues/${issue.key}/artifacts/${artifact.slug}`,
      shows: savedEditText,
    });
  }
  return made;
}

async function pinContext(
  context: BrowserContext,
  page: DispatchProcess,
  api: DispatchProcess
): Promise<void> {
  await context.addCookies([
    { name: pagePinCookie, url: baseUrl, value: page },
    { name: apiPinCookie, url: baseUrl, value: api },
  ]);
}

async function admissionAnswered(
  page: Page,
  document: { id: string },
  navigate: () => Promise<unknown>
): Promise<{ code: string; said: string }> {
  const answer = await admissionMeetsRemoval(page, document.id, navigate);
  const answered = await answerOf(answer);
  expect(answered.said, "the server's answer to the text read names a sentence").not.toBe("");
  await expect(page.getByText(answered.said, { exact: false }).first()).toBeVisible();
  return answered;
}

const controlClients = [4_000_000_001, 4_000_000_002] as const;

// SLOW(>=2s): two documents each typed into offline and removed under a page whose admission meets
// If this test fails because it is brittle, delete it.
test(`saved edits (c-text-404): a page of ${builds.b} keeps its saved edits of a document removed under the server of ${builds.a} and shows that server's sentence, where the same step under its own server deletes them`, async ({
  browser,
}) => {
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  const [control, removed] = await savedEditDocuments("Saved edits of a removed document", [
    "Removed under its own server",
    "Removed under the other server",
  ]);

  const own = await splitContext(browser, "b", "b");
  try {
    const { page, rows } = await typedOffline(own, control, "Typed under its own server");
    const answered = await admissionAnswered(page, control, () => page.reload());
    expect(answered.code, `${builds.b}'s answer to the removed document's text`).toBe(
      "404 ARTIFACT_NOT_FOUND"
    );
    await expect
      .poll(() => missingRows(page, control.id, rows), {
        message: `${builds.b}'s page under its own server deleted the rows it saved`,
      })
      .toHaveLength(rows.length);
  } finally {
    await own.close();
  }

  const other = await splitContext(browser, "b", "a");
  try {
    const { page, rows } = await typedOffline(other, removed, "Typed under the other server");
    const answered = await admissionAnswered(page, removed, () => page.reload());
    await rowsStay(
      page,
      removed.id,
      rows,
      `the rows ${builds.b}'s page saved, which it shows the answer of ${builds.a}'s server beside`
    );
    expect(answered, `${builds.a}'s answer to the removed document's text`).toEqual({
      code: "404 ARTIFACT_TEXT_NOT_FOUND",
      said: REMOVED_TEXT,
    });
  } finally {
    await other.close();
  }
});

async function hideFromAlice(key: string): Promise<void> {
  const left = await sql(`
    with unlisted as (delete from project_access where project_key = ${sqlLiteral(key)}),
         hidden as (update projects set owner = 'bob', visibility = 'private'
                    where key = ${sqlLiteral(key)} returning owner || ' ' || visibility as state)
    select state from hidden`);
  if (left !== "bob private") {
    throw new Error(`hiding project ${key} from alice left it ${JSON.stringify(left)}`);
  }
}

// SLOW(>=2s): B's page loaded and measured, a document typed into offline on a page of B against
// If this test fails because it is brittle, delete it.
test(`saved edits (hidden project): a page of ${builds.b} keeps its saved edits of a document whose project the server of ${builds.a} hides from its person, which answers its text read as it answers an id no document has`, async ({
  browser,
}) => {
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  const [document] = await savedEditDocuments("Saved edits of a hidden document", [
    "Hidden project notes",
  ]);
  if (document === undefined) throw new Error("one document");
  const against = `${builds.b}'s page against ${builds.a}'s server`;
  const context = await splitContext(browser, "b", "a");
  try {
    const first = await context.newPage();
    await measuredLoad(first, "b", "a", () => first.goto(document.path));
    await expect(documentEditor(first)).toContainText(document.shows);
    await first.close();
    const opened = (await socketsProxied()).length;
    const { page, rows } = await typedOffline(context, document, "Typed before it was hidden.");
    await expectServedBy(page, "b", "a", opened, against);
    expect(
      [...new Set(rows.map((row) => row.artifactId))],
      `the key ${against} saved its rows under, the one its delete on a 404 reaches`
    ).toEqual([document.id]);

    const mark = (await proxiedRequests()).length;
    const answer = await admissionMeets(
      page,
      document.id,
      () => page.reload(),
      () => hideFromAlice("XB")
    );
    await rowsStay(
      page,
      document.id,
      rows,
      `the rows ${against} saved, after the server answered its text read of the document hidden from its person`
    );
    const nowhere = `/api/v1/artifacts/${randomUUID()}/text`;
    const missing = await context.request.get(new URL(nowhere, baseUrl).toString());
    const missingText = "document not found";
    expect(await answerOf(missing), `${builds.a}'s answer to an id no document has`).toEqual({
      code: "404 ARTIFACT_TEXT_NOT_FOUND",
      said: missingText,
    });
    expect(
      { body: await answer.text(), status: answer.status() },
      `${builds.a}'s answer to the text read of the document hidden from its person, beside its answer to an id no document has`
    ).toEqual({ body: await missing.text(), status: missing.status() });
    const answeredBy = new Map<string, Set<DispatchProcess>>();
    for (const request of (await proxiedRequests()).slice(mark)) {
      const path = new URL(request.path, baseUrl).pathname;
      answeredBy.set(path, (answeredBy.get(path) ?? new Set()).add(request.upstream));
    }
    expect(
      {
        hidden: [...(answeredBy.get(`/api/v1/artifacts/${document.id}/text`) ?? [])],
        missing: [...(answeredBy.get(nowhere) ?? [])],
      },
      "the servers that answered the two text reads"
    ).toEqual({ hidden: ["a"], missing: ["a"] });
    await expect(
      page.locator('head > script[type="module"][src^="/assets/"]'),
      `${against}, reloaded: the page is ${builds.b}'s`
    ).toHaveAttribute("src", entryChunkOf(webDistOf("b")));
    await expect(page.getByText(missingText, { exact: false }).first()).toBeVisible();
    expect(
      (await getArtifactText(document.id, { login: "bob", process: "a" })).markdown,
      "the hidden document, read by its project's owner"
    ).toContain(savedEditText);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): another browser's edit that Dispatch A relays and loses when it is killed, a page of
// If this test fails because it is brittle, delete it.
test(`saved edits (c-pages, the root's test): neither the restore nor the read-only prune of a page of ${builds.b} deletes an edit a page of ${builds.a} typed on another browser's edit that failed to store, and a page of ${builds.a} shows it after a reload`, async ({
  browser,
}) => {
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  const [document] = await savedEditDocuments("Saved edits through a rollout", ["Rollout notes"]);
  if (document === undefined) throw new Error("one document");
  const issue = document.path.split("/")[2] ?? "";
  const elsewhere = " Typed in another browser.";
  const typed = " Typed on it.";
  const stored = " Typed and stored.";
  const context = await splitContext(browser, "a", "a");
  try {
    const other = await splitContext(browser, "a", "a");
    const storedUpdates = () =>
      sql(`select count(*) from doc_updates where artifact_id = '${document.id}'`);
    let heldFrom = "";
    let gate = undefined as StoreGate | undefined;
    let rows: StoredEditRow[];
    try {
      const otherPage = await other.newPage();
      const otherTransport = await documentTransport(otherPage);
      await otherPage.goto(document.path);
      await expect(documentEditor(otherPage)).toHaveAttribute("contenteditable", "true");
      await expect(connectedDot(otherPage)).toHaveText("connected");
      const ours = await openedOffline(context, document, async (page) => {
        // This fixture needs a dependency the browser saw before PostgreSQL stored it.
        await setSafeDeleteSwitches("a", { hold_off_artifact: document.id });
        try {
          gate = await holdDocumentLock(document.id, Date.now() + 60_000);
          heldFrom = await storedUpdates();
          await typeAtEnd(otherPage, elsewhere);
          await expect(documentEditor(page)).toContainText(elsewhere.trim());
        } finally {
          await setSafeDeleteSwitches("a", {});
        }
      });
      rows = await ours.type(typed);
      if (rows.length === 0)
        unknown("A's page did not return the original rows typed on the lost edit");
      await ours.page.close();
      otherTransport.hold();
      const liveAtKill = await liveProcesses();
      await killProcess("a");
      await other.close();
      const waiting = await sql(
        `select count(pg_terminate_backend(l.pid)) from pg_locks l
         cross join (select hashtext('${document.id}')::bigint as key) k
         where l.locktype = 'advisory' and not l.granted and l.objsubid = 1
           and l.classid::bigint = (k.key >> 32) & 4294967295
           and l.objid::bigint = k.key & 4294967295`
      );
      expect(
        Number(waiting),
        "A's sessions waiting on the document's lock at the kill"
      ).toBeGreaterThan(0);
      await gate?.close();
      await forgetKilledProcess(liveAtKill, await sql("select now()"));
    } finally {
      await gate?.close();
      await other.close();
    }
    expect(
      await storedUpdates(),
      "the document's stored updates, after A was killed holding the other browser's edit"
    ).toBe(heldFrom);

    const ours = await context.newPage();
    await ours.goto(document.path);
    await expect(documentEditor(ours)).toContainText(savedEditText);
    const originals = rows.map((row) => ({ ...row, artifactId: document.id }));
    const parkedMessage = `the rows ${builds.a}'s page typed on the lost edit, kept and marked parked`;
    expect(new Set(originals.map(rowName)).size, parkedMessage).toBe(originals.length);
    let parked: StoredEditRow[] = [];
    await expect
      .poll(
        async () => {
          parked = (await storedRows(ours, document.id)).filter((row) =>
            originals.some((original) => hasSavedEdit([row], original))
          );
          return originals.map((original) =>
            parked.filter((row) => hasSavedEdit([row], original)).map((row) => row.parked === true)
          );
        },
        { message: parkedMessage }
      )
      .toEqual(originals.map(() => [true]));
    await ours.close();

    const storedTab = await typedOffline(context, document, stored);
    await storedTab.page.close();
    const restoring = await context.newPage();
    await restoring.goto(document.path);
    await expect(connectedDot(restoring)).toHaveText("connected");
    await expect
      .poll(async () => (await getArtifactText(document.id, { process: "a" })).markdown)
      .toContain(stored.trim());
    await expect
      .poll(async () => Number(await storedUpdates()), {
        message: "the document's stored updates, after a page of A restored the stored tab's rows",
      })
      .toBeGreaterThan(Number(heldFrom));
    expect(
      (await getArtifactText(document.id, { process: "a" })).markdown,
      "the document, after the pages of A parked the rows typed on the lost edit"
    ).not.toContain(typed.trim());

    const restoredCopies = olderBuildCopies(document.id, parked, controlClients[0]);
    const prunedCopies = olderBuildCopies(document.id, storedTab.rows, controlClients[1]);
    let seeding = restoring;
    let older = restoring;
    for (const api of ["a", "b"] as const) {
      const against = `${builds.b}'s page against ${builds[api]}'s server`;
      if (api === "b") await changeIssueStatus(issue, { status: "backlog" }, { process: "a" });
      await seedRows(seeding, restoredCopies);
      await seeding.close();
      await pinContext(context, "b", api);
      older = await context.newPage();
      const admissions = documentAdmissions(older);
      let opened = (await socketsProxied()).length;
      const navigate = () => older.goto(document.path);
      await (api === "a" ? measuredLoad(older, "b", "a", navigate) : navigate());
      await expectServedBy(older, "b", api, opened, against);
      await expect(documentEditor(older)).toContainText(stored.trim());
      await expect(connectedDot(older)).toContainText("connected");
      await expect
        .poll(() => missingRows(older, document.id, restoredCopies), {
          message: `${against} restored the document and dropped the parked rows in its key`,
        })
        .toHaveLength(restoredCopies.length);
      await rowsStay(
        older,
        document.id,
        parked,
        `the rows ${builds.a}'s page parked, after ${against} restored the document`
      );

      await expect
        .poll(() => [...new Set(admissions)], {
          message: `${against}, the issue open, admitted`,
        })
        .toEqual(["read-write"]);
      const admittedOpen = admissions.length;
      await changeIssueStatus(issue, { status: "done" }, { process: "a" });
      await seedRows(older, prunedCopies);
      opened = (await socketsProxied()).length;
      await older.reload();
      await expectServedBy(older, "b", api, opened, `${against}, reloaded`);
      await expect(documentEditor(older)).toContainText(stored.trim());
      await expect
        .poll(() => [...new Set(admissions.slice(admittedOpen))], {
          message: `${against}, the issue closed, admitted`,
        })
        .toEqual(["readonly"]);
      await expect
        .poll(() => missingRows(older, document.id, prunedCopies), {
          message: `${against}, admitted read-only, pruned the rows in its key that change nothing`,
        })
        .toHaveLength(prunedCopies.length);
      await rowsStay(
        older,
        document.id,
        parked,
        `the rows ${builds.a}'s page parked, after ${against} was admitted read-only`
      );
      seeding = older;
    }

    await pinContext(context, "a", "a");
    const panel = await openKeptEditsFromInbox(older, document.id);
    await expect(
      panel.getByRole("heading", { name: "Saved edits that no longer fit this document" })
    ).toBeVisible();
    await expect(keptEditEntry(panel, typed)).toBeVisible();
  } finally {
    await context.close();
  }
});

async function residualPass(
  browser: Browser,
  residual: "R-1" | "R-2",
  closed: boolean,
  scope: "readonly" | "read-write",
  removed: "pruned" | "dropped"
): Promise<void> {
  const [document] = await savedEditDocuments(`Residual ${residual}`, [`${residual} notes`]);
  if (document === undefined) throw new Error("one document");
  const issue = document.path.split("/")[2] ?? "";
  const stored = " Typed once and stored.";
  const context = await splitContext(browser, "a", "a");
  let counted = 0;
  let seeded = 0;
  try {
    const tab = await typedOffline(context, document, stored);
    await tab.page.close();
    const sending = await context.newPage();
    await sending.goto(document.path);
    await expect(connectedDot(sending)).toHaveText("connected");
    await expect
      .poll(async () => (await getArtifactText(document.id, { process: "a" })).markdown)
      .toContain(stored.trim());
    const copies = olderBuildCopies(document.id, tab.rows, controlClients[0]);
    seeded = copies.length;
    await seedRows(sending, copies);
    await sending.close();

    if (closed) await changeIssueStatus(issue, { status: "done" }, { process: "a" });
    await pinContext(context, "b", "a");
    const older = await context.newPage();
    const admissions = documentAdmissions(older);
    const opened = (await socketsProxied()).length;
    await measuredLoad(older, "b", "a", () => older.goto(document.path));
    await expectServedBy(
      older,
      "b",
      "a",
      opened,
      `${builds.b}'s page against ${builds.a}'s server`
    );
    await expect(documentEditor(older)).toContainText(stored.trim());
    await expect
      .poll(() => [...new Set(admissions)], {
        message: `${builds.b}'s page against ${builds.a}'s server, admitted ${scope}`,
      })
      .toEqual([scope]);
    counted = await missingCount(older, document.id, copies);
  } finally {
    await context.close();
  }
  const words = `${removed} ${counted} of ${seeded} rows, ${builds.b}'s page admitted ${scope}`;
  reportResidual(residual, words, counted === 0);
  test.skip(counted === 0, `no row was ${removed}: this pass read nothing of ${residual}`);
}

function reportResidual(residual: "R-1" | "R-2" | "R-4", words: string, noResult: boolean): void {
  test.info().annotations.push({ description: words, type: `residual ${residual}` });
  console.log(`residual ${residual}: ${noResult ? "NORESULT, " : ""}${words}`);
}

// SLOW(>=2s): a document typed into offline, restored and sent, and a page of B admitted
// If this test fails because it is brittle, delete it.
test(`residual R-1: a page of ${builds.b} admitted read-only by the server of ${builds.a} prunes the rows of its own key that change nothing`, async ({
  browser,
}) => {
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  await residualPass(browser, "R-1", true, "readonly", "pruned");
});

function documentAdmissions(page: Page): string[] {
  const scopes: string[] = [];
  page.on("websocket", (socket) => {
    if (!/\/ws\/doc\//u.test(new URL(socket.url()).pathname)) return;
    socket.on("framereceived", ({ payload }) => {
      const frame = decodeFrame(typeof payload === "string" ? payload : frameBytes(payload));
      if (frame.kind !== "auth" || frame.subtype === "token") return;
      scopes.push(frame.subtype === "authenticated" ? frame.text : `denied: ${frame.text}`);
    });
  });
  return scopes;
}

// SLOW(>=2s): a document typed into offline, restored and sent, and a page of B admitted
// If this test fails because it is brittle, delete it.
test(`residual R-2: a page of ${builds.b} admitted writable by the server of ${builds.a} drops the rows of its own key whose text the document already holds`, async ({
  browser,
}) => {
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  await residualPass(browser, "R-2", false, "read-write", "dropped");
});

// SLOW(>=2s): a document typed into offline on a page of A that B serves, and that page reloaded
// If this test fails because it is brittle, delete it.
test(`saved edits (c-pages): a page of ${builds.a} answered 404 ARTIFACT_NOT_FOUND by the server of ${builds.b} keeps its saved edits and shows them in the removed-document view`, async ({
  browser,
}) => {
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  const [document] = await savedEditDocuments("Saved edits under the older server", [
    "Older server notes",
  ]);
  const typed = "Typed against the older server.";
  const context = await splitContext(browser, "a", "b");
  try {
    const { page, rows } = await typedOffline(context, document, typed);
    const answer = await admissionMeetsRemoval(page, document.id, () => page.reload());
    expect(
      (await answerOf(answer)).code,
      `${builds.b}'s answer to the removed document's text`
    ).toBe("404 ARTIFACT_NOT_FOUND");
    await rowsStay(
      page,
      document.id,
      rows,
      `the rows ${builds.a}'s page saved, after ${builds.b}'s server answered it 404`
    );
    const view = removedDocument(page);
    await expect(view).toBeVisible();
    await expect(documentEditor(page)).toHaveCount(0);
    await expect(keptEditEntry(keptEditsPanel(view), typed)).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a document typed into offline on a page of A, Dispatch A stopped, a page of B whose
// If this test fails because it is brittle, delete it.
test(`saved edits (rollback): with ${builds.b} serving alone, its page's 404 deletes the rows saved in its own key and none a page of ${builds.a} saved, which a page of ${builds.a} lists once A serves again`, async ({
  browser,
}) => {
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  const [document] = await savedEditDocuments("Saved edits through a rollback", ["Rollback notes"]);
  const typed = "Typed before the rollback.";
  const context = await splitContext(browser, "a", "a");
  try {
    const ours = await typedOffline(context, document, typed);
    const copies = olderBuildCopies(document.id, ours.rows, controlClients[0]);
    await seedRows(ours.page, copies);
    await ours.page.close();

    await stopProcess("a");
    const older = await context.newPage();
    try {
      await pinContext(context, "b", "b");
      const answered = await admissionAnswered(older, document, () => older.goto(document.path));
      expect(answered.code, `${builds.b}'s answer to the removed document's text`).toBe(
        "404 ARTIFACT_NOT_FOUND"
      );
      const deleted = await missingCount(older, document.id, copies);
      reportResidual(
        "R-4",
        `deleted ${deleted} of ${copies.length} rows, ${builds.b}'s page answered ` +
          `${answered.code} with ${builds.a} stopped`,
        false
      );
      expect(
        deleted,
        `${builds.b}'s page deleted none of the rows saved in its own key on the 404`
      ).toBeGreaterThan(0);
      await expect
        .poll(() => missingRows(older, document.id, copies), {
          message: `${builds.b}'s page deleted the rows saved in its own key on the 404`,
        })
        .toHaveLength(copies.length);
      await rowsStay(
        older,
        document.id,
        ours.rows,
        `the rows ${builds.a}'s page saved, after ${builds.b}'s page met the 404 with A stopped`
      );
    } finally {
      await restoreProcesses();
    }

    await pinContext(context, "a", "a");
    const panel = await openKeptEditsFromInbox(older, document.id);
    await expect(keptEditEntry(panel, typed)).toBeVisible();
  } finally {
    await context.close();
  }
});

const noRollbackBuild =
  binaryB === undefined
    ? "one build: Dispatch B runs this tree (DISPATCH_E2E_BINARY_B is unset), so no rollback " +
      "puts a page of another build in front of this tree's data"
    : undefined;

function failedRegion(page: Page): Locator {
  return page.getByText(/Something went wrong in |Could not load /u);
}

// SLOW(>=2s): a document page load whose references wait on the rolling-release waits (1, 2 and
// If this test fails because it is brittle, delete it.
test(`a page of ${builds.a} against the server of ${builds.b} reads its references as their targets' names`, async ({
  browser,
}) => {
  const on = { process: "b" } as const;
  await createProject({ key: "XF", name: "Cross build references" }, on);
  const named = await createIssue(
    { project: "XF", spec: "# Named\n\nThe target.\n", title: "The reference's target" },
    on
  );
  const host = await createIssue(
    {
      project: "XF",
      spec: `# Host\n\nIt names dispatch://${named.key} in its spec.\n`,
      title: "Names another issue",
    },
    on
  );
  const context = await splitContext(browser, "a", "b");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${host.key}/spec`);
    const editor = documentEditor(page);
    await expect(editor).toContainText("It names");
    await expect(
      editor.getByRole("link", { name: `${named.key}, Triage, ${named.title}` }),
      `the reference on ${builds.a}'s page against ${builds.b}`
    ).toBeVisible({ timeout: 60_000 });
    await expect(failedRegion(page), `${builds.a}'s page against ${builds.b}`).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): an issue written through A with a document removed, restores tried and a check's
// If this test fails because it is brittle, delete it.
test(`a rollback: with ${builds.b} serving alone, its page draws the Activity, the Pinned and the History of an issue whose documents ${builds.a} removed, whose restores it was asked for and whose check state it settled, with no failed region`, async ({
  browser,
}) => {
  if (noRollbackBuild !== undefined) console.log(noRollbackBuild);
  test.skip(noRollbackBuild !== undefined, noRollbackBuild);
  const stoppedB =
    `${builds.b} is stopped from before the issue exists until ${builds.a} has stopped and the ` +
    "issue's check.state_changed events are counted: a build that settles check states appends " +
    "that event in its own settler, and no column of a stored event names the process that " +
    "appended it (its actor is the one system actor both builds append as), so only a window in " +
    `which ${builds.a} alone ran counts the events it appended`;
  console.log(stoppedB);
  test.info().annotations.push({ description: stoppedB, type: "B stopped" });
  await stopProcess("b");
  try {
    const onA = { process: "a" } as const;
    await createProject({ key: "XB", name: "Cross build" }, onA);
    const issue = await createIssue(
      { project: "XB", spec: "# Rollback\n\nThe spec.\n", title: "Rolled back" },
      onA
    );
    const notes = await createIssueArtifact(
      issue.key,
      { content: "# Notes\n\nWritten before the rollback.\n", name: "Notes" },
      onA
    );
    const spare = await createIssueArtifact(issue.key, { content: "", name: "Spare" }, onA);
    const pinned = await createComment(
      issue.key,
      { body: "A comment pinned before the rollback." },
      onA
    );
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
      { ...onA, actor: seedAgent, as: "agent" }
    );
    const read = await getAsk(ask.id, onA);
    await answerAsk(
      ask.id,
      { expected_edited_at: read.ask.edited_at, selected: ["Ship"], text: "Ship." },
      onA
    );
    const head = "c0ffee5e2d9c1b8a7f6e5d4c3b2a1f0e9d8c7b6a";
    await createIssueArtifact(
      issue.key,
      {
        content:
          'How the rollback is proved.\n\n:::check{#k1 negative_control="Break the rollback and the row fails."}\nThe rollback draws every page.\n:::\n',
        name: "verification.md",
      },
      onA
    );
    await sql(`
      insert into pull_request_heads
        (repo, number, head_sha, state, issue_key, attribution_source, title, attribution_rule, checked_at)
      values ('acme/rollback', 70, ${sqlLiteral(head)}, 'open', ${sqlLiteral(issue.key)}, 'title_body',
              ${sqlLiteral(`${issue.key} the rollback`)}, 14, now())
    `);
    await expect
      .poll(
        () =>
          sql(`
            select coalesce((select state || '/' || reason from check_states
                             where issue_key = ${sqlLiteral(issue.key)} and head_sha = ${sqlLiteral(head)}
                               and check_block_id = 'k1'), 'none')
                   || ' ' || (select count(*) from check_states_owed
                              where issue_key = ${sqlLiteral(issue.key)} and due_at <= now())
          `),
        {
          message: `${builds.a}'s settler stored k1's state at the head and left no due mark of ${issue.key}`,
          timeout: 30_000,
        }
      )
      .toBe("no/no_result 0");
    const asAlice = { ...(await userHeaders("alice", "a")), ...pinnedTo("a") };
    const answers: string[] = [];
    for (const [method, path] of [
      ["DELETE", `/api/v1/artifacts/${spare.artifact.id}`],
      ["POST", `/api/v1/artifacts/${spare.artifact.id}/restores`],
      ["POST", `/api/v2/artifacts/${spare.artifact.id}/restores`],
      ["POST", `/api/v1/artifacts/${notes.artifact.id}/restores`],
      ["DELETE", `/api/v1/artifacts/${spare.artifact.id}`],
    ] as const) {
      const answer = await fetch(new URL(path, baseUrl), {
        body: method === "POST" ? "{}" : undefined,
        headers: { ...asAlice, "Content-Type": "application/json" },
        method,
      });
      answers.push(`${method} ${path}: ${answer.status}`);
    }
    test.info().annotations.push({ description: answers.join("; "), type: "A's answers" });
    const events = await getIssueEvents(issue.key, {}, onA);
    const state = (await getMyState("alice"))[issue.key];
    await putIssueState(
      issue.key,
      {
        dismissed: [
          `pinned_items:comment:${pinned.id}`,
          ...events.map((event) => `pinned_items:event:${event.id}`),
        ],
        seq: (state?.seq ?? 0) + 1,
      },
      { login: "alice", process: "a" }
    );

    await stopProcess("a");
    expect(
      await sql(
        `select count(*) from events where issue_key = ${sqlLiteral(issue.key)} and type = 'check.state_changed'`
      ),
      `the check.state_changed events of ${issue.key} that ${builds.a}'s settle appended`
    ).toBe("1");
    await startProcess("b");

    const tabs = await splitContext(browser, "b", "b");
    try {
      const page = await tabs.newPage();
      await page.goto(`/issues/${issue.key}/activity`);
      const activity = page.getByRole("list", { name: "Issue activity" });
      await expect(activity.or(failedRegion(page)).first()).toBeVisible();
      await expect(failedRegion(page), `${builds.b}'s Activity tab`).toHaveCount(0);
      await expect(activity).toContainText("Spare");

      await page.getByRole("tab", { exact: true, name: "Pinned" }).click();
      const pin = page.getByText("A comment pinned before the rollback.");
      await expect(pin.or(failedRegion(page)).first()).toBeVisible();
      await expect(failedRegion(page), `${builds.b}'s Pinned`).toHaveCount(0);
    } finally {
      await tabs.close();
    }

    const outline = await splitContext(browser, "b", "b");
    try {
      await withIssuePage(outline, "alice");
      const page = await outline.newPage();
      await page.goto(`/issues/${issue.key}/activity`);
      const history = page.getByText("Spare").first();
      await expect(history.or(failedRegion(page)).first()).toBeVisible();
      await expect(failedRegion(page), `${builds.b}'s History`).toHaveCount(0);
    } finally {
      await outline.close();
    }
  } finally {
    await restoreProcesses();
  }
});

// SLOW(>=2s): alice types into a document offline on a page of A and on a page of B, the document is
// If this test fails because it is brittle, delete it.
test(`saved edits (login): bob is shown none of the edits alice saved on a page of ${builds.a}, which stay stored, and is shown the edit a page of ${builds.b} saved, which names no login`, async ({
  browser,
}) => {
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  const [document] = await savedEditDocuments("Saved edits of two people", ["Shared notes"]);
  const alices = "Typed by alice on this tree's page.";
  const olders = "Typed on the older page.";
  const context = await splitContext(browser, "a", "a");
  try {
    const ours = await typedOffline(context, document, alices);
    await ours.page.close();
    await pinContext(context, "b", "a");
    const older = await typedOffline(context, document, olders);
    await older.page.close();
    await removeDocumentRow(document.id);

    await pinContext(context, "a", "a");
    await signIn(context, "bob");
    const page = await context.newPage();
    const panel = await openKeptEditsFromInbox(page, document.id);
    await expect(keptEditEntry(panel, olders)).toBeVisible();
    await expect(keptEditEntry(panel, alices), "bob is shown alice's saved edits").toHaveCount(0);
    await rowsStay(
      page,
      document.id,
      ours.rows,
      "the rows alice saved, after bob read the kept edits"
    );

    await signIn(context, "alice");
    await page.reload();
    await expect(keptEditEntry(panel, alices)).toBeVisible();
    await expect(keptEditEntry(panel, olders)).toBeVisible();
  } finally {
    await context.close();
  }
});

const crossProcessHeldMs = 8_000;

const crossProcessReleasedMs = 30_000;

const capableSocket = {
  [WEB_CAPABILITIES_PARAM]: WEB_CAPABILITY_DOCUMENT_DELETE,
  delete_count: "0",
} as const;

interface CrossProcessSample {
  readonly at: number;
  readonly holds: Readonly<Record<string, boolean>>;
  readonly receipts: Readonly<Record<string, readonly boolean[]>>;
  readonly stored: boolean;
}

async function skipWithoutTheHoldOnB(): Promise<void> {
  const reason = (await servesSafeDelete("b"))
    ? undefined
    : `${builds.b} serves no safe-delete switches, so it is a build before the hold; the ` +
      "store-across-processes rows run with both processes at this tree " +
      "(DISPATCH_E2E_BINARY_B unset, or this tree's own build)";
  if (reason !== undefined) console.log(reason);
  test.skip(reason !== undefined, reason);
}

async function crossProcessDocument(title: string): Promise<string> {
  const onA = { process: "a" } as const;
  await createProject({ key: "XP", name: "Cross process" }, onA);
  const issue = await createIssue({ project: "XP", title }, onA);
  const { artifact } = await createIssueArtifact(
    issue.key,
    { content: `# ${title}\n\nWritten before the edit.\n`, name: title },
    onA
  );
  return artifact.id;
}

async function syncedProbe(
  browser: Browser,
  target: DispatchProcess,
  artifactId: string,
  query: Readonly<Record<string, string>> = {}
): Promise<RoomProbe> {
  const probe = await openRoomProbe(browser, target, artifactId, "alice", query);
  const name = `the raw socket on ${target}${query[WEB_CAPABILITIES_PARAM] === undefined ? "" : " with the capability"}`;
  await expect
    .poll(() => probe.synced() || probe.failure() !== undefined || probe.closes.length > 0, {
      message: `${name} authenticated and took the room's state`,
      timeout: 30_000,
    })
    .toBe(true);
  expect(probe.failure(), name).toBeUndefined();
  expect(probe.closes, name).toEqual([]);
  expect(probe.scope(), name).toBe("read-write");
  return probe;
}

function paragraphEdit(state: Uint8Array, text: string): Uint8Array {
  const doc = new Y.Doc();
  try {
    Y.applyUpdate(doc, state);
    const before = Y.encodeStateVector(doc);
    doc.transact(() => {
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText(text)]);
      doc.getXmlFragment("prosemirror").push([paragraph]);
    });
    return Y.encodeStateAsUpdate(doc, before);
  } finally {
    doc.destroy();
  }
}

async function sendUpdate(probe: RoomProbe, artifactId: string, update: Uint8Array): Promise<void> {
  const frame = frameOf(artifactId, MessageType.Sync, (encoder) => {
    writeVarUint(encoder, 2);
    writeVarUint8Array(encoder, update);
  });
  const [page] = probe.context.pages();
  if (page === undefined) throw new Error(`the raw socket on ${probe.process} has no page`);
  await page.evaluate((bytes) => {
    const socket: unknown = Reflect.get(window, "witnessRoomProbe");
    if (!(socket instanceof WebSocket)) throw new Error("the page holds no raw document socket");
    socket.send(new Uint8Array(bytes));
  }, frame);
}

function receiptsOf(probe: RoomProbe): boolean[] {
  return probe.frames.flatMap(({ frame }) => (frame.kind === "sync-status" ? [frame.applied] : []));
}

async function crossProcessSample(
  artifactId: string,
  update: Uint8Array,
  sockets: Readonly<Record<string, RoomProbe>>,
  writers: Readonly<Record<string, RoomProbe>>
): Promise<CrossProcessSample> {
  const at = Date.now();
  const holds = Object.fromEntries(
    Object.entries(sockets).map(([name, probe]) => [name, probe.holds(update)])
  );
  const receipts = Object.fromEntries(
    Object.entries(writers).map(([name, probe]) => [name, receiptsOf(probe)])
  );
  return { at, holds, receipts, stored: await storedHolds(artifactId, update) };
}

async function sampleUntil(
  until: number,
  take: () => Promise<CrossProcessSample>,
  done: (sample: CrossProcessSample) => boolean = () => false,
  everyMs = 150
): Promise<CrossProcessSample[]> {
  const samples: CrossProcessSample[] = [];
  while (Date.now() < until) {
    const sample = await take();
    samples.push(sample);
    if (done(sample)) break;
    await sleep(everyMs);
  }
  return samples;
}

function firstReceiptHolding(probe: RoomProbe, update: Uint8Array): number | undefined {
  const doc = new Y.Doc();
  try {
    for (const { at, bytes } of probe.received) {
      const frame = decodeFrame(bytes);
      if (frame.kind !== "sync" || frame.step === "step1") continue;
      Y.applyUpdate(doc, new Uint8Array(Buffer.from(frame.payload.base64, "base64")));
      if (!Y.snapshotContainsUpdate(Y.snapshot(doc), update)) continue;
      if (at === undefined) {
        throw new Error(
          `Chromium did not time the frame that brought E to the socket on ${probe.process}`
        );
      }
      return at;
    }
    return undefined;
  } finally {
    doc.destroy();
  }
}

function heldBeforeStored(
  samples: readonly CrossProcessSample[],
  names: readonly string[]
): CrossProcessSample[] {
  return samples.filter((sample) => !sample.stored && names.some((name) => sample.holds[name]));
}

// SLOW(>=2s): four raw sockets, the document's lock held for crossProcessHeldMs, then the wait
test("safe delete: store across processes: held append: no socket on B receives E before doc_updates holds E", async ({
  browser,
}) => {
  await skipWithoutTheHoldOnB();
  const id = await crossProcessDocument("Held append");
  const writer = await syncedProbe(browser, "a", id, capableSocket);
  const capableOnB = await syncedProbe(browser, "b", id, capableSocket);
  const earlierOnB = await syncedProbe(browser, "b", id);
  const opened = [writer, capableOnB, earlierOnB];
  let gate: StoreGate | undefined;
  try {
    const edit = paragraphEdit(writer.state(), `Edit E ${randomUUID()}`);
    expect(await storedHolds(id, edit), "doc_updates before E is sent").toBe(false);
    gate = await holdDocumentLock(id, Date.now() + 60_000);
    const sentAt = Date.now();
    await sendUpdate(writer, id, edit);
    const freshOnB = await syncedProbe(browser, "b", id, capableSocket);
    opened.push(freshOnB);
    const roomOfBHeldE = freshOnB.holds(edit);
    const onB = { capableOnB, earlierOnB, freshOnB };
    const names = Object.keys(onB);
    const take = () => crossProcessSample(id, edit, onB, { writer });
    const held = await sampleUntil(sentAt + crossProcessHeldMs, take);
    const letGo = Date.now();
    await gate.commit();
    const releasedAt = Date.now();
    const released = await sampleUntil(
      releasedAt + crossProcessReleasedMs,
      take,
      (sample) => sample.stored && names.every((name) => sample.holds[name]),
      25
    );
    await expect
      .poll(
        () => Object.values(onB).every((probe) => probe.received.length >= probe.frames.length),
        {
          message: "Chromium's timed record of every frame each socket on B received",
        }
      )
      .toBe(true);
    const firstOnB = Object.fromEntries(
      Object.entries(onB).map(([name, probe]) => [name, firstReceiptHolding(probe, edit)])
    );
    console.log(
      `safe delete: held append: ${JSON.stringify({ firstOnB, held, letGo, released, releasedAt, roomOfBHeldE, sentAt, writer: receiptsOf(writer) })}`
    );
    expect(held.length, "samples while the store was held").toBeGreaterThan(5);
    expect(
      held.filter((sample) => sample.stored),
      "samples in which doc_updates held E while the store was held"
    ).toEqual([]);
    expect(
      heldBeforeStored([...held, ...released], names),
      "no socket on B receives E before doc_updates holds E"
    ).toEqual([]);
    expect(roomOfBHeldE, "B's room, read by a socket opened while E was not stored").toBe(false);
    expect(
      Object.entries(firstOnB).filter(([, at]) => at !== undefined && at < letGo),
      "sockets on B that got a frame holding E before the row let the store go"
    ).toEqual([]);
    expect(
      held.filter((sample) => (sample.receipts.writer ?? []).length > 0),
      "samples in which the writer on A had an answer while the store was held"
    ).toEqual([]);
    const last = released.at(-1);
    expect(last?.stored, "doc_updates holds E once the store is let go").toBe(true);
    for (const name of names) {
      expect(last?.holds[name], `the socket on B ${name} holds E once it is stored`).toBe(true);
    }
    expect(
      names.filter((name) => firstOnB[name] === undefined),
      "sockets on B whose frames, as Chromium timed them, never brought E"
    ).toEqual([]);
    await expect
      .poll(() => receiptsOf(writer), { message: "the writer on A's answer to E, once stored" })
      .toEqual([true]);
  } finally {
    await gate?.close();
    for (const probe of opened) await probe.close();
  }
});

// SLOW(>=2s): three raw sockets, the document's lock held for crossProcessHeldMs, then the wait for
test("safe delete: store across processes: receipt on B: a socket on B gets no receipt for its edit before doc_updates holds it, and none of 1 when B's append fails", async ({
  browser,
}) => {
  await skipWithoutTheHoldOnB();
  const id = await crossProcessDocument("Receipt on B");
  const replayer = await syncedProbe(browser, "b", id, capableSocket);
  const capableOnB = await syncedProbe(browser, "b", id, capableSocket);
  const earlierOnB = await syncedProbe(browser, "b", id);
  const opened = [replayer, capableOnB, earlierOnB];
  const others = { capableOnB, earlierOnB };
  const names = Object.keys(others);
  let gate: StoreGate | undefined;
  try {
    const edit = paragraphEdit(replayer.state(), `Edit G ${randomUUID()}`);
    gate = await holdDocumentLock(id, Date.now() + 60_000);
    const sentAt = Date.now();
    await sendUpdate(replayer, id, edit);
    const take = () => crossProcessSample(id, edit, others, { replayer });
    const held = await sampleUntil(sentAt + crossProcessHeldMs, take);
    await gate.commit();
    const releasedAt = Date.now();
    const released = await sampleUntil(
      releasedAt + crossProcessReleasedMs,
      take,
      (sample) =>
        sample.stored &&
        (sample.receipts.replayer ?? []).length > 0 &&
        names.every((name) => sample.holds[name]),
      25
    );
    console.log(
      `safe delete: receipt on B: ${JSON.stringify({ held, released, releasedAt, sentAt })}`
    );
    expect(held.length, "samples while the store was held").toBeGreaterThan(5);
    expect(
      held.filter((sample) => sample.stored),
      "samples in which doc_updates held G while the store was held"
    ).toEqual([]);
    expect(
      [...held, ...released].filter(
        (sample) => !sample.stored && (sample.receipts.replayer ?? []).length > 0
      ),
      "no receipt before doc_updates holds the edit"
    ).toEqual([]);
    expect(
      heldBeforeStored([...held, ...released], names),
      "no other socket on B receives G before doc_updates holds G"
    ).toEqual([]);
    const last = released.at(-1);
    expect(last?.stored, "doc_updates holds G once the store is let go").toBe(true);
    expect(last?.receipts.replayer, "the socket's answer to G, once stored").toEqual([true]);

    await setSafeDeleteSwitches("b", { fail_next_append: id });
    const failed = paragraphEdit(replayer.state(), `Edit H ${randomUUID()}`);
    const answeredBefore = receiptsOf(replayer).length;
    await sendUpdate(replayer, id, failed);
    for (const [name, probe] of Object.entries({ replayer, ...others })) {
      await expect
        .poll(() => probe.closes.map(({ code }) => code), {
          message: `the socket on B ${name}'s close, once B's append of H failed`,
          timeout: 30_000,
        })
        .toEqual([4412]);
    }
    expect(
      receiptsOf(replayer)
        .slice(answeredBefore)
        .filter((applied) => applied),
      "the socket's answers of 1 after it sent H"
    ).toEqual([]);
    expect(await storedHolds(id, failed), "doc_updates holds H after the failed append").toBe(
      false
    );
  } finally {
    await setSafeDeleteSwitches("b", {});
    await gate?.close();
    for (const probe of opened) await probe.close();
  }
});

const onA = { process: "a" } as const;
const replaySwitches = { capability_check_off: true, delete_count_fence_off: true } as const;
const v44Commit = "d8e9c87e2c6ca5d54643a1ab2a618ea4155d249a";
const s1ReleaseCommit = "478c2b4f29fed284bdb155d5b744e3e5f3a62ac8";
const inputControl = process.env.DISPATCH_E2E_EARLIER_INPUT_CONTROL;
const restoreReplayControl = process.env.DISPATCH_E2E_RESTORE_REPLAY_CONTROL === "1";
const generationControl = process.env.DISPATCH_E2E_GENERATION_CONTROL === "1";
const openFlagControl = process.env.DISPATCH_E2E_OPEN_FLAG_CONTROL === "1";

function note(type: string, description: string): void {
  console.log(`${test.info().title}: ${type}: ${description}`);
  test.info().annotations.push({ description, type });
}

function unknown(why: string): never {
  const reason = `UNKNOWN: ${why}`;
  note("precondition", reason);
  throw new Error(reason);
}

function storedReading<T>(reading: Promise<T>): Promise<T> {
  return reading.catch((error: unknown) => {
    if (error instanceof Error && error.message.startsWith("UNKNOWN: ")) {
      unknown(error.message.slice("UNKNOWN: ".length));
    }
    throw error;
  });
}

function checkFixtureText(text: string, document: SavedEditDocument, when: string): string {
  if (!text.includes(document.shows)) {
    unknown(`doc_updates did not return the original fixture text ${when}`);
  }
  return text;
}

function checkedStoredDocument<T>(
  document: SavedEditDocument,
  when: string,
  inspect: (doc: Y.Doc, text: string) => T
): Promise<T> {
  return storedReading(
    withStoredDocument(document.id, (doc) =>
      inspect(doc, checkFixtureText(documentText(doc), document, when))
    )
  );
}

function checkedStoredText(
  document: SavedEditDocument,
  when: string,
  until?: (text: string) => boolean
): Promise<string> {
  if (until === undefined) return checkedStoredDocument(document, when, (_doc, text) => text);
  return storedReading(
    observeStoredText(document.id, (text) => until(checkFixtureText(text, document, when)))
  );
}

function requireEarlierBuild(): void {
  if (binaryB === undefined) throw new Error("DISPATCH_E2E_BINARY_B is unset");
}

type PageScope = "read-write" | "readonly";

async function predictDocumentScope(
  pageBuild: DispatchProcess,
  server: DispatchProcess,
  document: SavedEditDocument,
  liveBuilds: readonly DispatchProcess[] = harnessProcessCount === 1 ? ["a"] : ["a", "b"]
) {
  if (!liveBuilds.includes(server)) unknown(`Dispatch ${server} is outside the serving fleet`);
  const processEnvTagCommit = process.env.RELEASE_SMOKE_TAG_COMMIT;
  const shippedManifest = (process: DispatchProcess): BlockSchema => {
    if (process !== "a" || processEnvTagCommit === undefined) return manifestOf(process);
    const path = schemaBuilds.tagManifestPath;
    if (path === undefined) unknown("the smoke tag's block schema manifest is missing");
    return JSON.parse(readFileSync(path, "utf8")) as BlockSchema;
  };
  const numbers = (manifest: BlockSchema) => ({
    version: manifest.version,
    creatable: schemaCreatable(manifest),
  });
  const page = numbers(shippedManifest(pageBuild));
  const [fleet, ...installed] = await Promise.all([
    readLiveFleet(sql),
    ...liveBuilds.map(async (process) => ({
      process,
      commit: await readProcessCommit(process),
      pair: numbers(await installedSchema(process)),
    })),
  ]);
  const registry = fleet.map(({ commit, schema_version, schema_creatable }) =>
    JSON.stringify([commit, schema_version, schema_creatable])
  );
  expect(registry.sort(), "live schema registry agrees with the installed manifests").toEqual(
    installed
      .map(({ commit, pair }) => JSON.stringify([commit, pair.version, pair.creatable]))
      .sort()
  );
  for (const { process, commit, pair } of installed) {
    const shipped = numbers(shippedManifest(process));
    if (shipped.version !== pair.version || shipped.creatable !== pair.creatable) {
      unknown(
        `Dispatch ${process.toUpperCase()} (${commit}) ships schema ${shipped.version}/${shipped.creatable} and serves ${pair.version}/${pair.creatable}`
      );
    }
  }
  const manifest = shippedManifest(server);
  const nodes = new Map(manifest.nodes?.map(({ name, since = 1 }) => [name, since]));
  const marks = new Map(manifest.marks?.map(({ name, since = 1 }) => [name, since]));
  function sinceOf(node: DocumentJSON): number {
    const since = nodes.get(node.type);
    if (since === undefined) {
      throw new Error(`the admission fixture contains an undeclared ${node.type} node`);
    }
    const markVersions = (node.marks ?? []).map(({ type }) => {
      const version = marks.get(type);
      if (version === undefined) {
        throw new Error(`the admission fixture contains an undeclared ${type} mark`);
      }
      return version;
    });
    return Math.max(since, ...markVersions, ...(node.content ?? []).map(sinceOf));
  }
  const documentSince = await checkedStoredDocument(document, "before socket admission", (doc) =>
    sinceOf(treeOf(doc))
  );
  const minVersion = Math.min(...fleet.map(({ schema_version }) => schema_version));
  const maxCreatable = Math.max(...fleet.map(({ schema_creatable }) => schema_creatable));
  const writable =
    page.creatable >= 1 &&
    page.creatable <= minVersion &&
    page.creatable <= maxCreatable &&
    page.version >= maxCreatable &&
    page.version >= documentSince;
  const scope: PageScope = writable ? "read-write" : "readonly";
  const servingCommit = installed.find(({ process }) => process === server)?.commit;
  const servingRows = fleet.filter(({ commit }) => commit === servingCommit);
  const servingInstance = servingRows.length === 1 ? servingRows[0]?.instance : undefined;
  const reading = {
    pageBuild,
    server,
    servingCommit,
    servingInstance,
    page,
    installed,
    live: fleet,
    documentSince,
  };
  const inputs = JSON.stringify(reading);
  note("schema admission prediction", `${scope} for ${inputs}`);
  return { scope, inputs, reading };
}

async function expectDocumentScope(
  page: Page,
  observe: () => AuthenticationOutcome | undefined,
  prediction: { scope: PageScope; inputs: string },
  receipt?: { phase: string; document: string } & Awaited<
    ReturnType<typeof predictDocumentScope>
  >["reading"],
  scopeAssertion = "socket authentication"
): Promise<PageScope> {
  const { scope, inputs } = prediction;
  const admission = await pollReading(observe, expectTimeout);
  note("observed socket authentication", JSON.stringify(admission ?? null));
  if (receipt !== undefined) {
    note("socket-schema", JSON.stringify({ ...receipt, expected: scope, observed: admission }));
  }
  expect(admission, `${scopeAssertion} for ${inputs}`).toEqual({
    kind: "authenticated",
    scope,
  });
  await expect(documentEditor(page)).toHaveAttribute(
    "contenteditable",
    String(scope === "read-write")
  );
  if (scope === "readonly")
    await expect(page.getByText("Reload to edit.", { exact: true })).toBeVisible();
  return scope;
}

async function openCurrentPage(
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

async function tryReadOnlyInput(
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

async function offlineCountZeroRows(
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

async function seedCountZeroRow(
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

async function openParagraphWriter(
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
  expect(scope, `the page of text ${textName} writes while build A serves alone`).toBe(
    "read-write"
  );
  await typeAtEnd(page, text);
  return () => page.close();
}

async function requireV44ReplayControl(): Promise<void> {
  const commit = await readProcessCommit("b").catch((error: unknown) =>
    unknown(`cannot read the earlier build for the dual-switch control: ${String(error)}`)
  );
  if (commit !== v44Commit) {
    unknown(`the dual-switch control needs legion-envoy-v44.1.0 (${v44Commit}), not ${commit}`);
  }
}

function watchCapability(context: BrowserContext): string[] {
  const named: string[] = [];
  context.on("request", (request) => {
    if (request.headers()[DISPATCH_WEB_CAPABILITIES_HEADER.toLowerCase()] !== undefined) {
      named.push(`${request.method()} ${new URL(request.url()).pathname}`);
    }
  });
  context.on("page", (page) =>
    page.on("websocket", (socket) => {
      const url = new URL(socket.url());
      if (url.searchParams.has(WEB_CAPABILITIES_PARAM)) named.push(`socket ${url.pathname}`);
    })
  );
  return named;
}

function expectEarlierPage(named: readonly string[]): void {
  if (named.length > 0) {
    unknown(`the page named a capability: ${named.join(", ")}`);
  }
}

async function loadEarlierPage(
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
  const prediction = await predictDocumentScope("b", api, document, liveBuilds);
  await beforeOpen?.(prediction.scope);
  const sockets = watchDocumentSockets(page, document.id);
  try {
    const entry = entryChunkOf(webDistOf("b"));
    let servedEntry: string | null = null;
    await measuredLoad(page, "b", api, async () => {
      await page.goto(document.path, { waitUntil: "domcontentloaded" });
      servedEntry = await page
        .locator('head > script[type="module"][src^="/assets/"]')
        .getAttribute("src", { timeout: expectTimeout });
    }).catch((error: unknown) => {
      throw new Error(
        `the page named ${servedEntry ?? "(not read)"}, expected ${entry}; ${String(error)}`
      );
    });
  } catch (error) {
    unknown(`could not prove build B's served bundle: ${String(error)}`);
  }
  if (!process.env.DISPATCH_E2E_WEB_DIST_B) {
    unknown("DISPATCH_E2E_WEB_DIST_B is unset; the earlier dist was not selected");
  }
  expectEarlierPage(named);
  await expect(documentEditor(page)).toContainText(document.shows);
  await expect(connectedDot(page)).toHaveText(/^connected(?:$| · )/u);
  return expectDocumentScope(
    page,
    () => authenticationOutcome(sockets[0], document.id),
    prediction,
    phase === undefined ? undefined : { phase, document: document.id, ...prediction.reading },
    scopeAssertion
  );
}

async function pollReading<T>(
  read: () => T | undefined | Promise<T | undefined>,
  timeout: number
): Promise<T | undefined> {
  const deadline = Date.now() + timeout;
  do {
    const value = await read();
    if (value !== undefined) return value;
    await sleep(100);
  } while (Date.now() < deadline);
  return undefined;
}

async function waitForReading<T>(
  read: () => T | undefined | Promise<T | undefined>,
  why: string,
  timeout = 30_000
): Promise<T> {
  const value = await pollReading(read, timeout).catch((error: unknown) =>
    unknown(`${why}: ${String(error)}`)
  );
  return value === undefined ? unknown(why) : value;
}

async function closeDocumentSocketOnOffline(page: Page, id: string): Promise<void> {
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

async function focusReturnedPage(page: Page): Promise<void> {
  await page.evaluate(() => {
    document.dispatchEvent(new Event("visibilitychange"));
    window.dispatchEvent(new Event("focus"));
  });
}

async function documentCloses(id: string): Promise<number[]> {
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

async function expectNoDeleteCloses(id: string): Promise<void> {
  const sockets = await documentSockets(baseUrl, id);
  if (sockets.length === 0) unknown(`the proxy recorded no document socket for ${id}`);
  expectNoProhibitedCloses(sockets, "no 4409 and no 4410 close");
}

async function checkNoLifecycleCloses(id: string): Promise<string | undefined> {
  const { doc, live } = await pageSockets(baseUrl, id);
  expectNoProhibitedCloses(doc, "no 4409 and no 4410 close on the document socket");
  expectNoProhibitedCloses(live, "no 4409 and no 4410 close on the live socket");
  if (doc.length === 0 || live.length === 0) {
    return `the proxy lost its socket records for ${id}: ${doc.length} document, ${live.length} live`;
  }
  return undefined;
}

async function witnessOldReplay(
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

async function checkEarlierRefusal(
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
              !url.searchParams.has(WEB_CAPABILITIES_PARAM)
            );
          })
        : undefined;
    const opened =
      sockets.status === "fulfilled"
        ? sockets.value.find(
            (socket) =>
              socket.upstream === "a" &&
              socket.openedAt >= returnedAt &&
              !new URL(socket.path, baseUrl).searchParams.has(WEB_CAPABILITIES_PARAM)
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

async function openWritable(context: BrowserContext, document: SavedEditDocument): Promise<Page> {
  const page = await context.newPage();
  await page.goto(document.path);
  await expect(documentEditor(page)).toContainText(document.shows);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
  return page;
}

async function expectDocumentSocket(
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

async function expectTypingRefused(page: Page, document: SavedEditDocument, text: string) {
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

async function setHandshake(mode: "eager" | "passthrough"): Promise<void> {
  const answer = await fetch(new URL(`/_proxy/handshake/${mode}`, baseUrl), { method: "POST" });
  expect(answer.status, `the proxy's ${mode} handshake`).toBe(204);
}

async function refusedUpgrades(): Promise<RefusedUpgradeRecord[]> {
  return (await (
    await fetch(new URL("/_proxy/refused-upgrades", baseUrl))
  ).json()) as RefusedUpgradeRecord[];
}

function editBatch(text: string, count: number | undefined): Record<string, unknown> {
  return {
    ops: [{ find: savedEditText, op: "replace", with: `${savedEditText} ${text}` }],
    summary: "A queued edit",
    ...(count === undefined ? {} : { delete_count: count }),
  };
}

async function seedQueuedWrite(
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

async function keptWriteOf(
  page: Page,
  key: string
): Promise<
  { readonly state: { readonly status: string; readonly refusal?: unknown } } | undefined
> {
  const kept = (await tabEntries(page, `dispatch.write:${key}`))[`dispatch.write:${key}`];
  return kept === undefined ? undefined : JSON.parse(kept);
}

function answered(answers: readonly { status: number; code?: string }[]): string[] {
  return answers.map(({ code, status }) => `${status} ${code ?? "(no code)"}`);
}

const EARLIER_LIST_STALE_AGE_MS = 31_000;

async function ageEarlierPageReads(page: Page): Promise<void> {
  await page.clock.setSystemTime(
    (await page.evaluate(() => Date.now())) + EARLIER_LIST_STALE_AGE_MS
  );
}

async function returningTab(browser: Browser, restored: boolean): Promise<void> {
  requireEarlierBuild();
  const heading = "Returning notes";
  const [document] = await savedEditDocuments(
    restored ? "A tab that returns after a restore" : "A tab that returns to a deleted document",
    [heading]
  );
  if (document === undefined) throw new Error("one document");
  const editsPath = `/api/v1/artifacts/${document.id}/edits`;
  const textPath = `/api/v1/artifacts/${document.id}/text`;
  const queued = { a: `Queued by A ${randomUUID()}`, b: `Queued by B ${randomUUID()}` };
  const typed = { a: "Typed on A offline.", b: "Typed on B offline." };
  const olderContext = await splitContext(browser, "b", "b");
  let newerContext: BrowserContext | undefined;
  try {
    await stopProcess("a");
    await setHandshake("passthrough");
    const named = watchCapability(olderContext);
    const older = await olderContext.newPage();
    const olderEdits = watchAnswers(older, "POST", editsPath);
    const olderDown = await outage(older, `**${editsPath}`, "POST");
    const keyB = await seedQueuedWrite(older, editsPath, editBatch(queued.b, undefined));
    await closeDocumentSocketOnOffline(older, document.id);
    const olderScope = await loadEarlierPage(older, "b", document, named, {
      phase: "returning tab staging",
      liveBuilds: ["b"],
    });
    expect(olderScope, "build B's page writes while its own server serves alone").toBe(
      "read-write"
    );
    await older.clock.install();
    await olderContext.setOffline(true);
    const olderRows = await typedRows(older, document.id, typed.b);
    await checkedStoredDocument(document, "before the cutover", (baseline, text) => {
      expect(text, "Postgres has not stored B's offline typing").not.toContain(typed.b);
      const inPostgres = updateMembership(baseline);
      expect(
        olderRows.filter((row) => inPostgres(Uint8Array.from(row.update))),
        "B's saved offline rows are absent from Postgres before the cutover"
      ).toEqual([]);
    });
    await stopProcess("b");
    await startProcess("a");
    await pinContext(olderContext, "b", "a");
    await setDocumentDeleteFlag("a", "on");

    let newer:
      | {
          page: Page;
          key: string;
          end: () => void;
          edits: KeyedAnswer[];
          rows: StoredEditRow[];
          transport: DocumentTransport;
        }
      | undefined;
    if (restored) {
      newerContext = await splitContext(browser, "a", "a");
      const page = await newerContext.newPage();
      const edits = watchAnswers(page, "POST", editsPath);
      const { end } = await outage(page, `**${editsPath}`, "POST");
      const key = await seedQueuedWrite(page, editsPath, editBatch(queued.a, 0));
      const transport = await documentTransport(page);
      const { scope, inputs } = await openCurrentPage(
        page,
        document,
        ["a"],
        transport,
        "returning tab current staging"
      );
      expect(scope, `build A must write while it serves alone for ${inputs}`).toBe("read-write");
      transport.hold();
      await transport.sever();
      await newerContext.setOffline(true);
      const rows = await typedRows(page, document.id, typed.a);
      newer = { edits, end, key, page, rows, transport };
    }
    if (restored && generationControl) {
      await setSafeDeleteSwitches("a", { generation_check_off: true });
    }
    await deleteWrittenDocument(onA, document.id);
    if (restored) await restoreWrittenDocument(onA, document.id);
    await ageEarlierPageReads(older);
    const markers = restored ? [queued.b, queued.a] : [queued.b];
    const offlineEdits = [
      { marker: typed.b, page: "B", rows: olderRows },
      ...(newer === undefined ? [] : [{ marker: typed.a, page: "A", rows: newer.rows }]),
    ].map((edit) => ({ ...edit, clocks: savedTextClocks(edit.rows, edit.marker) }));
    const missing: string[] = [];
    for (const { clocks, page } of offlineEdits) {
      if (clocks === undefined) missing.push(`build ${page}'s offline text had no item clocks`);
    }
    const checkStorage = async (when: string) => {
      const stored = await withStoredDocument(document.id, (doc) => ({
        offline: offlineEdits.map(({ clocks }) =>
          clocks === undefined ? [] : clocksIn(doc, clocks)
        ),
        text: documentText(doc),
      })).catch((error: unknown) => {
        if (!(error instanceof Error) || !error.message.startsWith("UNKNOWN: ")) throw error;
        missing.push(`${error.message.slice("UNKNOWN: ".length)} ${when}`);
        return undefined;
      });
      const version = await newestVersionMarkdown(document.id);
      for (const marker of markers) {
        if (stored !== undefined) {
          expect(stored.text, `the queued write is not stored: ${marker}`).not.toContain(marker);
        }
        expect(version, `the newest version lacks the queued write: ${marker}`).not.toContain(
          marker
        );
      }
      for (const [index, { marker, page }] of offlineEdits.entries()) {
        if (stored !== undefined) {
          expect(stored.offline[index], `doc_updates lacks ${page}'s offline typing`).toEqual([]);
          expect(stored.text, `doc_updates lacks ${page}'s offline typing`).not.toContain(marker);
        }
        expect(version, `the newest version lacks ${page}'s offline typing`).not.toContain(marker);
      }
      if (stored?.text) {
        expect(stored.text, `doc_updates holds only the original document ${when}`).toBe(
          `${heading}\n${document.shows}`
        );
      } else if (stored !== undefined) {
        missing.push(`doc_updates returned no document text ${when}`);
      }
      if (version === "") {
        missing.push(`the newest version returned no document text ${when}`);
      } else {
        expect(version, `the newest version still holds the original document ${when}`).toBe(
          `# ${heading}\n\n${document.shows}`
        );
      }
    };
    const readOnReturn = older
      .waitForResponse(
        (response) =>
          response.request().method() === "GET" && new URL(response.url()).pathname === textPath,
        { timeout: 30_000 }
      )
      .catch(() => undefined);
    const returnPrediction = restored
      ? await predictDocumentScope("b", "a", document, ["a"])
      : undefined;
    const returnedAt = Date.now();
    olderDown.end();
    await olderContext.setOffline(false);
    await focusReturnedPage(older);

    const checkTextOnReturn = async () => {
      const textAnswer = await readOnReturn;
      if (textAnswer === undefined) {
        return "build B's open editor did not read the text from build A after coming online";
      }
      const message = restored
        ? "its open editor reads the restored text"
        : "its open editor's text read gets 410 ARTIFACT_DELETED";
      expect(textAnswer.status(), message).toBe(restored ? 200 : 410);
      const body = await textAnswer.body().catch(() => undefined);
      if (body === undefined) return "could not read the body of build B's returning text response";
      expect(JSON.parse(body.toString("utf8")), message).toMatchObject(
        restored
          ? { markdown: expect.stringContaining(document.shows) }
          : { code: "ARTIFACT_DELETED" }
      );
      const capture = await proxiedRequests()
        .then((requests) =>
          matchProxyResponse(textAnswer, requests, { method: "GET", process: "a" })
        )
        .catch((error: unknown) => ({ error }));
      if ("error" in capture) return `could not read the returning text capture: ${capture.error}`;
      const { attribution, request: read } = capture;
      if (attribution === null) {
        return "build B's returning text read had no valid proxy attribution";
      }
      if (read === null) return "the proxy did not record build B's returning text read on A";
      note("returning text read", JSON.stringify({ read, status: textAnswer.status() }));
      return undefined;
    };
    const olderAnswer = await pollReading(
      () => olderEdits.find(({ key, status }) => key === keyB && status > 0),
      60_000
    );
    await checkStorage("after build B's queued edit answered");
    let newerAnswer: KeyedAnswer | undefined;
    if (newer !== undefined && newerContext !== undefined) {
      const context = newerContext;
      const { edits, end, key, page, transport } = newer;
      end();
      await expectPageReconnect(
        document,
        transport,
        "a",
        "a",
        async () => {
          await context.setOffline(false);
          await transport.release();
          await focusReturnedPage(page);
        },
        { serving: ["a"], phase: "returning tab current reconnect" }
      );
      newerAnswer = await pollReading(
        () => edits.find((answer) => answer.key === key && answer.status > 0),
        60_000
      );
    }
    note("returning edits", JSON.stringify({ olderAnswer, newerAnswer }));
    await checkStorage("after the tabs returned");
    const editRefusal = restored ? "409 EARLIER_PAGE_REFUSED" : "410 ARTIFACT_DELETED";
    if (olderAnswer === undefined) {
      missing.push("build B's queued edit did not receive an answer after the cutover");
    } else {
      expect(answered([olderAnswer]), `${builds.b}'s queued edit on return`).toEqual([editRefusal]);
    }
    if (newer !== undefined) {
      if (newerAnswer === undefined) {
        missing.push("build A's queued count-0 edit did not receive an answer after the restore");
      } else {
        expect(answered([newerAnswer]), `${builds.a}'s queued count-0 edit`).toEqual([
          "409 DOCUMENT_DELETED_SINCE_READ",
        ]);
        await expect
          .poll(() => keptWriteOf(newer.page, newer.key))
          .toMatchObject({
            state: {
              refusal: { code: "DOCUMENT_DELETED_SINCE_READ", kind: "api", status: 409 },
              status: "refused",
            },
          });
      }
      await rowsStay(newer.page, document.id, newer.rows, "A's saved rows stay");
    }
    await rowsStay(older, document.id, olderRows, "the saved rows stay");
    await checkStorage("after the saved rows were observed");
    const unread = await checkTextOnReturn();
    if (unread !== undefined) missing.push(unread);
    expectEarlierPage(named);
    if (returnPrediction !== undefined) {
      const missingUpgrade = await checkEarlierRefusal(document.id, returnedAt, {
        phase: "returning tab upgrade",
        ...returnPrediction.reading,
      });
      if (missingUpgrade !== undefined) missing.push(missingUpgrade);
    }
    if (missing.length > 0) unknown(missing.join("; "));
  } finally {
    await olderContext.close();
    await newerContext?.close();
    await restoreProcesses();
    if (restored && generationControl) await setSafeDeleteSwitches("a", {});
    await setDocumentDeleteFlag("a", "off");
    await setHandshake("eager");
  }
}

async function typedRows(page: Page, id: string, text: string): Promise<StoredEditRow[]> {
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

// SLOW(>=2s): two projects and real delete and restore requests at each flag setting.
test("safe delete: flag and capability: flag: off refuses both operations, project limits them, and on permits both projects", async ({
  browser,
}) => {
  const projectA = "XB";
  const projectB = "XC";
  const [liveA, markedA] = await savedEditDocuments(
    "First project's written documents",
    ["First live document", "First marked document"],
    projectA
  );
  const [liveB, markedB] = await savedEditDocuments(
    "Second project's written documents",
    ["Second live document", "Second marked document"],
    projectB
  );
  if (!liveA || !markedA || !liveB || !markedB) throw new Error("four written documents");
  const context = await splitContext(browser, "a", "a");
  const readStatus = async (id: string) =>
    (
      await context.request.get(new URL(`/api/v1/artifacts/${id}/text`, baseUrl).href, {
        headers: pinnedTo("a"),
      })
    ).status();
  const refused = async (action: "delete" | "restore", id: string, project: string) => {
    const answer = await documentRemovalRequest(onA, id, action);
    const body = await answer.text();
    expect(answer.status, `${action} refused in ${project}: ${body}`).toBe(409);
    expect(body, `${action} refusal names the gated project`).toContain(project);
    expect(body, `${action} refusal names the flag`).toContain("document_delete");
    expect(await readStatus(id), `refused ${action} did not change ${id}`).toBe(
      action === "delete" ? 200 : 410
    );
  };
  try {
    await setDocumentDeleteFlag("a", "on");
    for (const marked of [markedA, markedB]) await deleteWrittenDocument(onA, marked.id);
    await setDocumentDeleteFlag("a", "off");
    for (const [live, marked, project] of [
      [liveA, markedA, projectA],
      [liveB, markedB, projectB],
    ] as const) {
      await refused("delete", live.id, project);
      await refused("restore", marked.id, project);
    }
    await setDocumentDeleteFlag("a", `project:${projectA}`);
    await deleteWrittenDocument(onA, liveA.id);
    expect(await readStatus(liveA.id), "the selected project's delete marked its document").toBe(
      410
    );
    await restoreWrittenDocument(onA, markedA.id);
    expect(await readStatus(markedA.id), "the selected project's restore cleared the mark").toBe(
      200
    );
    await refused("delete", liveB.id, projectB);
    await refused("restore", markedB.id, projectB);
    await setDocumentDeleteFlag("a", "on");
    for (const document of [markedA, liveB]) {
      await deleteWrittenDocument(onA, document.id);
      expect(await readStatus(document.id), "on marks the written document").toBe(410);
    }
    for (const document of [liveA, markedB]) {
      await restoreWrittenDocument(onA, document.id);
      expect(await readStatus(document.id), "on clears the delete mark").toBe(200);
    }
  } finally {
    await context.close();
    await setDocumentDeleteFlag("a", "off");
  }
});

// SLOW(>=2s): an open earlier editor crosses a flag change and two mutations, then reconnects.
test("safe delete: flag and capability: already open: the flag does not reconnect either socket and the earlier page keeps its unsent edits across a delete and restore", async ({
  browser,
}) => {
  test.setTimeout(40_000);
  requireEarlierBuild();
  const heading = "Open notes";
  const [document] = await savedEditDocuments("An editor open before the flag changes", [heading]);
  if (document === undefined) throw new Error("one document");
  const context = await splitContext(browser, "b", "a");
  const editsPath = `/api/v1/artifacts/${document.id}/edits`;
  const typedWhileDeleted = "The old page keeps typing";
  const typed = `Already open ${randomUUID()}`;
  const queued = `Queued by the open page ${randomUUID()}`;
  let refreshes: HeldRequests | undefined;
  try {
    await setDocumentDeleteFlag("a", "off");
    await setHandshake("passthrough");
    if (openFlagControl) await setSafeDeleteSwitches("a", { count_check_open_flag_only: true });
    const named = watchCapability(context);
    const page = await context.newPage();
    const sockets = watchDocumentSockets(page, document.id);
    if (openFlagControl) await installEarlierDocumentSendHold(page, document.id);
    const edits = watchAnswers(page, "POST", editsPath);
    const { end } = await outage(page, `**${editsPath}`, "POST");
    const key = await seedQueuedWrite(page, editsPath, editBatch(queued, undefined));
    await closeDocumentSocketOnOffline(page, document.id);
    await observeKeptEdits(page, document.id);
    const scope = await loadEarlierPage(page, "a", document, named);
    await page.clock.install();
    const initial = await waitForReading(async () => {
      const { doc, live } = await pageSockets(baseUrl, document.id);
      return live.some(({ open }) => open) && doc.some(({ open }) => open)
        ? { doc, live }
        : undefined;
    }, "the page did not start with a live socket and an authenticated document socket");
    await setDocumentDeleteFlag("a", "project:XB");
    await sleep(1_000);
    const afterFlag = await pageSockets(baseUrl, document.id);
    expect(
      socketStates(afterFlag.live),
      "the flag left the same live socket open without reconnecting it"
    ).toEqual(socketStates(initial.live));
    expect(
      socketStates(afterFlag.doc),
      "the flag left the same document socket open without reconnecting it"
    ).toEqual(socketStates(initial.doc));
    if (scope === "readonly" && openFlagControl) {
      throw new Error("the open-flag control needs a writable original socket to send its edit");
    }
    if (openFlagControl) await page.evaluate(() => window.__earlierDocumentSends?.hold());
    const issueKey = document.path.split("/")[2] ?? "";
    const heldWhileDeleted: string[] = [];
    let isDeleted = false;
    refreshes = await holdRequests(
      page,
      "GET",
      new RegExp(
        `^https?://[^/]+/api/v[12]/(?:issues/${issueKey}(?:/artifacts(?:/[^/?]+)?)?|` +
          `artifacts/${document.id}(?:/(?:text|blocks))?)(?:\\?|$)`,
        "u"
      ),
      (request) => {
        const path = new URL(request.url()).pathname;
        if (isDeleted && /^\/api\/v[12]\/artifacts\//u.test(path)) {
          heldWhileDeleted.push(path);
        }
        return true;
      }
    );
    await deleteWrittenDocument(onA, document.id);
    isDeleted = true;
    if (scope === "read-write") await typeAtEnd(page, typedWhileDeleted);
    isDeleted = false;
    await restoreWrittenDocument(onA, document.id);
    note("held document reads while deleted", JSON.stringify(heldWhileDeleted));
    if (openFlagControl) {
      const delivered = await page.evaluate(() => window.__earlierDocumentSends?.release());
      if (delivered === undefined || delivered === 0) {
        unknown("the original socket closed before its held edits could be sent after restore");
      }
    }
    const restoredAt = Date.now();
    let rows: StoredEditRow[];
    if (scope === "read-write") {
      await typeAtEnd(page, typed);
      rows = await waitForReading(async () => {
        const saved = (await committedKeptEdits(page)).flatMap((edit) =>
          edit.operation === "add" ? [edit.row] : []
        );
        const text = insertedText(saved);
        return text.includes(typedWhileDeleted) && text.includes(typed) ? saved : undefined;
      }, "the earlier page did not save typing both while deleted and after the restore");
    } else {
      rows = [
        ...(await offlineCountZeroRows(page, document, typedWhileDeleted, scope)),
        ...(await offlineCountZeroRows(page, document, typed, scope)),
      ];
    }
    expectEarlierPage(named);
    if (openFlagControl) {
      const sent = await waitForReading(() => {
        const original = sockets[0];
        if (original === undefined || !authenticatedWritable(original)) return;
        const text = original.sent
          .filter(({ at }) => at >= restoredAt)
          .map(({ frame }) => updateText(frame))
          .join("");
        return text.includes(typed) ? text : undefined;
      }, "the original writable socket sent no decoded update with the text saved after the restore");
      note("post-restore send", JSON.stringify({ rows: rows.length, sent }));
    }
    if (openFlagControl) {
      await checkedStoredText(document, "after the restore", (text) => text.includes(typed));
    }
    const missing: string[] = [];
    const clocks = [typedWhileDeleted, typed].flatMap((marker) => {
      const found = savedTextClocks(rows, marker);
      if (found === undefined) {
        missing.push(`the saved rows did not contain item clocks for ${marker}`);
      }
      return found ?? [];
    });
    const checkStorage = async (when: string) => {
      await withStoredDocument(document.id, (doc) => {
        const text = documentText(doc);
        expect(text, "the queued write is not stored").not.toContain(queued);
        expect(text, "no update of the page is stored").not.toContain(typed);
        expect(text, "no update of the page is stored").not.toContain(typedWhileDeleted);
        expect(clocksIn(doc, clocks), "no update of the page is stored").toEqual([]);
        const inPostgres = updateMembership(doc);
        expect(
          rows.filter((row) => inPostgres(Uint8Array.from(row.update))),
          "no update of the page is stored"
        ).toEqual([]);
        if (text === "") {
          missing.push(`doc_updates returned no document text ${when}`);
        } else {
          expect(text, `doc_updates holds only the original document ${when}`).toBe(
            `${heading}\n${document.shows}`
          );
        }
      }).catch((error: unknown) => {
        if (!(error instanceof Error) || !error.message.startsWith("UNKNOWN: ")) throw error;
        missing.push(`${error.message.slice("UNKNOWN: ".length)} ${when}`);
      });
    };
    await checkStorage("after the restore");
    const missingOpenSockets = await checkNoLifecycleCloses(document.id);
    if (missingOpenSockets !== undefined) missing.push(missingOpenSockets);
    await rowsStay(page, document.id, rows, "the saved rows stay while still open");
    if (missing.length > 0) unknown(missing.join("; "));

    await context.setOffline(true);
    note("held editor refreshes", String(refreshes.count()));
    await refreshes.release();
    refreshes = undefined;
    await ageEarlierPageReads(page);
    const returnedAt = Date.now();
    end();
    await context.setOffline(false);
    await focusReturnedPage(page);
    const [answer, missingUpgrade] = await Promise.all([
      pollReading(() => edits.find((entry) => entry.key === key && entry.status > 0), 14_000),
      checkEarlierRefusal(document.id, returnedAt),
    ]);
    if (missingUpgrade !== undefined) missing.push(missingUpgrade);
    if (answer === undefined) {
      missing.push("the already-open page's queued edit did not receive an answer on return");
    } else {
      expect(answered([answer]), "the already-open page's queued edit on return").toEqual([
        "409 EARLIER_PAGE_REFUSED",
      ]);
    }
    const missingReturnedSockets = await checkNoLifecycleCloses(document.id);
    if (missingReturnedSockets !== undefined) missing.push(missingReturnedSockets);
    await rowsStay(page, document.id, rows, "the saved rows stay after the page returns");
    await checkStorage("after the page returned");
    expectEarlierPage(named);
    if (missing.length > 0) unknown(missing.join("; "));
  } finally {
    try {
      await refreshes?.release();
    } finally {
      await context.close();
      if (openFlagControl) await setSafeDeleteSwitches("a", {});
      await setDocumentDeleteFlag("a", "off");
      await setHandshake("eager");
    }
  }
});

// SLOW(>=2s): an offline tab returns after stopping B, and both tabs' HTTP edits are answered.
test(`safe delete: flag and capability: returning tab: a page of ${builds.b} that comes back after a delete and a restore is refused its socket and its queued edit 409 EARLIER_PAGE_REFUSED and keeps its saved rows, and a page of ${builds.a} is refused its count-0 edit DOCUMENT_DELETED_SINCE_READ and keeps it`, async ({
  browser,
}) => {
  await returningTab(browser, true);
});

// SLOW(>=2s): the earlier tab's text and queued write answers follow its cache window.
test(`safe delete: flag and capability: deleted on return: a page of ${builds.b} that comes back to a deleted document reads 410 ARTIFACT_DELETED, is refused its queued edit and keeps its saved rows`, async ({
  browser,
}) => {
  await returningTab(browser, false);
});

// SLOW(>=2s): the earlier page loads and connects before its typing reaches Postgres.
test(`safe delete: flag and capability: count 0: ${builds.b}'s page stores typing when writable and refuses it when read-only`, async ({
  browser,
}) => {
  test.setTimeout(40_000);
  requireEarlierBuild();
  const [document] = await savedEditDocuments("A document never deleted", ["Count zero notes"]);
  if (document === undefined) throw new Error("one document");
  const context = await splitContext(browser, "b", "a");
  const named = watchCapability(context);
  try {
    await setDocumentDeleteFlag("a", "on");
    const page = await context.newPage();
    const scope = await loadEarlierPage(page, "a", document, named, {
      phase: "count-zero page",
      scopeAssertion: "the page gets its expected scope",
    });
    const typed = `Typed at count 0 ${randomUUID().slice(0, 8)}`;
    if (scope === "read-write") {
      await typeAtEnd(page, typed);
      await expect
        .poll(() => storedText(document.id), {
          message: `doc_updates holds what ${builds.b}'s page typed`,
          timeout: 30_000,
        })
        .toContain(typed);
    } else {
      await expectTypingRefused(page, document, typed);
    }
    expectEarlierPage(named);
  } finally {
    await context.close();
    await setDocumentDeleteFlag("a", "off");
  }
});

async function letBuildAServeAlone(): Promise<void> {
  await stopProcess("b");
  const servingCommit = await readProcessCommit("a");
  await expect
    .poll(async () => (await readLiveFleet(sql)).map(({ commit }) => commit), {
      message: "only build A remains in the live registry",
      timeout: 16_000,
    })
    .toEqual([servingCommit]);
}

// SLOW(>=2s): a real restore, a current page's socket and HTTP edit, and two buildless requests.
test(`safe delete: flag and capability: other callers: a page of ${builds.a} and a request with no page build store what they write to a restored document at count 1, and are refused DOCUMENT_DELETED_SINCE_READ at count 0`, async ({
  browser,
}) => {
  test.setTimeout(40_000);
  const heading = "Restored notes";
  const [document] = await savedEditDocuments("A restored document", [heading]);
  if (document === undefined) throw new Error("one document");
  const editsPath = `/api/v1/artifacts/${document.id}/edits`;
  const written = {
    pageAt0: `Page at count 0 ${randomUUID()}`,
    pageAt1: `Page at count 1 ${randomUUID().slice(0, 8)}`,
    requestAt0: `Request at count 0 ${randomUUID()}`,
    requestAt1: `Request at count 1 ${randomUUID()}`,
  };
  const context = await splitContext(browser, "a", "a");
  try {
    await letBuildAServeAlone();
    await setDocumentDeleteFlag("a", "on");
    await deleteWrittenDocument(onA, document.id);
    await restoreWrittenDocument(onA, document.id);
    const page = await context.newPage();
    const pageEdits = await watchRoutedAnswers(page, "POST", editsPath);
    const held = await outage(page, `**${editsPath}`, "POST");
    const key = await seedQueuedWrite(page, editsPath, editBatch(written.pageAt0, 0));
    const { scope, inputs } = await openCurrentPage(
      page,
      document,
      ["a"],
      undefined,
      "other callers count 1",
      "the Other callers socket gets its expected scope"
    );
    expect(
      scope,
      `build A's page must write while A serves alone (computed ${scope} from ${inputs})`
    ).toBe("read-write");
    await typeAtEnd(page, written.pageAt1);
    await expect
      .poll(() => storedText(document.id), {
        message: `doc_updates holds what ${builds.a}'s page typed at count 1`,
        timeout: 14_000,
      })
      .toContain(written.pageAt1);
    held.end();
    const pageAnswer = pollReading(
      () => pageEdits.find((answer) => answer.key === key && answer.status > 0),
      14_000
    );

    const asAlice = {
      ...(await userHeaders("alice", "a")),
      ...pinnedTo("a"),
      "Content-Type": "application/json",
    };
    const requested: string[] = [];
    for (const [text, count] of [
      [written.requestAt1, 1],
      [written.requestAt0, 0],
    ] as const) {
      const answer = await fetch(new URL(editsPath, baseUrl), {
        body: JSON.stringify(editBatch(text, count)),
        headers: asAlice,
        method: "POST",
      });
      const body = (await answer.json().catch(() => ({}))) as { readonly code?: string };
      requested.push(answered([{ code: body.code, status: answer.status }])[0] ?? "");
    }
    const answer = await pageAnswer;
    if (answer === undefined)
      throw new Error("build A's queued count-0 edit did not receive an answer");
    expect(answered([answer]), `${builds.a}'s queued edit made at count 0`).toEqual([
      "409 DOCUMENT_DELETED_SINCE_READ",
    ]);
    await expect
      .poll(async () => (await keptWriteOf(page, key))?.state.status, {
        message: "the page keeps its refused edit",
      })
      .toBe("refused");
    expect(requested, "the request with no page build at count 1, then at count 0").toEqual([
      "200 (no code)",
      "409 DOCUMENT_DELETED_SINCE_READ",
    ]);
    const stored = await checkedStoredText(document, "after both HTTP paths answered");
    expect(stored, "doc_updates holds the request's edit at count 1").toContain(written.requestAt1);
    expect(stored, "doc_updates holds the page's edit at count 0").not.toContain(written.pageAt0);
    expect(stored, "doc_updates holds the request's edit at count 0").not.toContain(
      written.requestAt0
    );
    const expected = `${heading}\n${document.shows} ${written.requestAt1}`;
    expect(stored, "doc_updates holds only the original text and the admitted count-1 edits").toBe(
      `${expected}\n${written.pageAt1}`
    );
  } finally {
    await context.close();
    await restoreProcesses();
    await setDocumentDeleteFlag("a", "off");
  }
});

test("safe delete: unknown event type: a page of this tree's build draws an event of a type no build knows as a readable line naming the type in Pins, History and Activity, with no TypeError", async ({
  browser,
}) => {
  const onA = { process: "a" } as const;
  await createProject({ key: "XU", name: "Cross build events" }, onA);
  const issue = await createIssue(
    { project: "XU", spec: "# Events\n\nThe spec.\n", title: "An event of a type no build knows" },
    onA
  );
  const type = "safe_delete.unknown_type_probe";
  const eventId = await seedUnknownIssueEvent(issue.key, type, {
    note: "Seeded as a later build's row.",
  });
  const state = (await getMyState("alice"))[issue.key];
  await putIssueState(
    issue.key,
    { dismissed: [`pinned_items:event:${eventId}`], seq: (state?.seq ?? 0) + 1 },
    { login: "alice", process: "a" }
  );
  const typeErrors: string[] = [];
  const watchErrors = (page: Page) => {
    page.on("pageerror", (error) => {
      if (/TypeError/u.test(`${error.name} ${error.message}`)) typeErrors.push(error.message);
    });
    page.on("console", (message) => {
      if (message.type() === "error" && /TypeError/u.test(message.text())) {
        typeErrors.push(message.text());
      }
    });
  };
  const named = (region: Locator) => region.getByText(type, { exact: false });

  const today = await splitContext(browser, "a", "a");
  try {
    const page = await today.newPage();
    watchErrors(page);
    await page.goto(`/issues/${issue.key}/activity`);
    await expect(
      page.getByRole("tab", { exact: true, name: "Activity", selected: true })
    ).toBeVisible();
    const activity = page.getByRole("list", { name: "Issue activity" });
    await expect(activity.or(failedRegion(page)).first()).toBeVisible();
    await expect(named(activity), "a readable line that names the type, in Activity").toBeVisible();
    await page.getByRole("tab", { exact: true, name: "Pinned" }).click();
    const pin = page
      .locator("article")
      .filter({ has: page.getByRole("button", { name: "Unpin" }) })
      .filter({ hasText: type });
    await expect(pin, "a readable line that names the type, in the margin's Pinned").toBeVisible();
    await expect(failedRegion(page), "today's issue page").toHaveCount(0);
  } finally {
    await today.close();
  }

  const outline = await splitContext(browser, "a", "a");
  try {
    await withIssuePage(outline, "alice");
    const page = await outline.newPage();
    watchErrors(page);
    await page.goto(`/issues/${issue.key}/activity`);
    await expect(issuePage(page), "History is in the issue outline").toBeVisible();
    const history = page.getByRole("list", { name: "Issue activity" });
    await expect(history.or(failedRegion(page)).first()).toBeVisible();
    await expect(named(history), "a readable line that names the type, in History").toBeVisible();
    await expect(
      named(page.locator(`[data-pin="event:${eventId}"]`)),
      "a readable line that names the type, in the Pinned panel"
    ).toBeVisible();
    await expect(failedRegion(page), "the new issue page").toHaveCount(0);
  } finally {
    await outline.close();
  }
  expect(typeErrors, "TypeErrors the pages raised").toEqual([]);
});

interface Typed {
  readonly accepted: string;
  readonly pressed: number;
  readonly shown: string;
}

interface Typist {
  deleted(): void;
  stop(): Promise<Typed>;
}

async function typeSteadily(page: Page): Promise<Typist> {
  const input = await page.evaluateHandle(() => {
    let accepted = "";
    let shown = "";
    const take = (event: Event) => {
      if (
        !(event instanceof InputEvent) ||
        !event.isTrusted ||
        event.inputType !== "insertText" ||
        event.data === null ||
        !(event.target instanceof HTMLElement) ||
        !event.target.matches('[role="textbox"][aria-label="Document editor"]')
      ) {
        return;
      }
      accepted += event.data;
      // The browser can replace this editor after a list read, before another Playwright read.
      shown = Array.from(event.target.querySelectorAll("p")).at(-1)?.textContent ?? "";
    };
    document.addEventListener("input", take, true);
    return () => {
      document.removeEventListener("input", take, true);
      return { accepted, shown };
    };
  });
  let pressed = 1;
  let deleted = false;
  let typing = true;
  const presses = (async () => {
    await typeAtEnd(page, "a");
    while (typing) {
      await sleep(10);
      if (!typing) break;
      const alphabet = deleted ? "0123456789" : "abcdefghijklmnopqrstuvwxyz";
      await page.keyboard.insertText(alphabet.charAt(pressed % alphabet.length));
      pressed += 1;
    }
  })();
  return {
    deleted() {
      deleted = true;
    },
    async stop() {
      typing = false;
      try {
        await presses;
        return { ...(await input.evaluate((read) => read())), pressed };
      } finally {
        await input.dispose();
      }
    },
  };
}

async function originalEditor(page: Page): Promise<() => Promise<void>> {
  const editor = await documentEditor(page).elementHandle();
  let navigated = false;
  page.on("framenavigated", (frame) => {
    if (frame === page.mainFrame()) navigated = true;
  });
  return async () => {
    if (navigated || !(await editor.evaluate((node) => node.isConnected).catch(() => false))) {
      unknown("the earlier page did not keep its original editor through the restore");
    }
  };
}

// SLOW(>=2s): the earlier page types through two document-list refetches and then reloads.
test(`safe delete: earlier page keeps its rows: a page of ${builds.b} typing through a delete and a restore gets no 4409 or 4410, keeps each character its document took in a saved row or doc_updates, and doc_updates holds nothing it typed after the delete`, async ({
  browser,
}) => {
  test.setTimeout(40_000);
  requireEarlierBuild();
  const dual = inputControl === "replay";
  const s1Smoke = process.env.RELEASE_SMOKE_TAG_COMMIT === s1ReleaseCommit;
  if (dual) await requireV44ReplayControl();
  const [document] = await savedEditDocuments("An earlier page typing through a delete", [
    "Typed notes",
  ]);
  if (document === undefined) throw new Error("one document");
  const issueKey = document.path.split("/")[2] ?? "";
  const listRead = new RegExp(`^/api/v[12]/issues/${issueKey}(/artifacts)?(\\?|$)`, "u");
  const context = await splitContext(browser, "b", "a");
  const named = watchCapability(context);
  let typist: Typist | undefined;
  let refreshes: HeldRequests | undefined;
  try {
    if (!s1Smoke) await setDocumentDeleteFlag("a", "on");
    const page = await context.newPage();
    const sockets = watchDocumentSockets(page, document.id);
    let readonlyBaseline: { text: string; rows: StoredEditRow[] } | undefined;
    const scope = await loadEarlierPage(page, "a", document, named, {
      phase: "earlier input initial",
      scopeAssertion: "the socket gets its expected scope",
      beforeOpen: async (expected) => {
        if (expected === "read-write") return;
        if (dual) {
          const reason = "NORESULT: the count-0 replay needs the earlier page's writable socket";
          note("control", reason);
          throw new Error(reason);
        }
        const seedUrl = new URL("/__e2e-earlier-input-seed", baseUrl).href;
        await page.route(seedUrl, (route) =>
          route.fulfill({
            contentType: "text/html",
            body: "<!doctype html><title>Saved edit</title>",
          })
        );
        await page.goto(seedUrl);
        const row = await seedCountZeroRow(page, document, "An earlier saved edit");
        const rows = await storedRows(page, document.id);
        expect(rows, "a saved count-zero row exists before the read-only socket opens").toEqual([
          row,
        ]);
        readonlyBaseline = {
          text: await checkedStoredText(document, "before the read-only lifecycle"),
          rows,
        };
      },
    });
    const writable = scope === "read-write";
    const sameEditor = await originalEditor(page);
    if (dual || inputControl === "4410") {
      await setSafeDeleteSwitches("a", dual ? replaySwitches : { earlier_page_close_4410: true });
    }
    if (dual) {
      // Keep issue inventory, artifact metadata, text and blocks from replacing the
      // count-zero editor before its socket replays. The read probes still reach Dispatch.
      refreshes = await holdRequests(
        page,
        "GET",
        new RegExp(
          `^https?://[^/]+/api/v[12]/(?:issues/${issueKey}(?:/artifacts(?:/[^/?]+)?)?|` +
            `artifacts/${document.id}(?:/(?:text|blocks))?)(?:\\?|$)`,
          "u"
        ),
        (request) => request.headers()["x-e2e-replay-list-read"] !== "1"
      );
    }
    const rereadLists = async (action: string) => {
      const latestPageTime = await page.evaluate(() => Date.now());
      await page.clock.setFixedTime(latestPageTime + 31_000);
      await context.setOffline(true);
      await sleep(500);
      const mark = (await proxiedRequests()).length;
      if (dual) {
        await context.setOffline(false);
        await focusReturnedPage(page);
        const status = await page.evaluate(async (key) => {
          const response = await fetch(
            `/api/v1/issues/${key}?artifacts=documents&versions=latest`,
            {
              cache: "no-store",
              headers: { "x-e2e-replay-list-read": "1" },
            }
          );
          await response.arrayBuffer();
          return response.status;
        }, issueKey);
        const read = (await proxiedRequests())
          .slice(mark)
          .find(
            ({ method, path, upstream }) =>
              upstream === "a" && method === "GET" && listRead.test(path)
          );
        if (read === undefined || status !== 200) {
          unknown(`the control's list read after ${action} did not answer 200 from Dispatch A`);
        }
        note(`${action} list read (control)`, JSON.stringify(read));
        return;
      }
      const answer = page
        .waitForResponse(
          (response) => {
            const url = new URL(response.url());
            return (
              response.request().method() === "GET" &&
              listRead.test(`${url.pathname}${url.search}`) &&
              response.status() === 200
            );
          },
          { timeout: 14_000 }
        )
        .catch(() => undefined);
      await context.setOffline(false);
      await focusReturnedPage(page);
      const read = await waitForReading(
        async () =>
          (await proxiedRequests())
            .slice(mark)
            .find(
              (entry) =>
                entry.upstream === "a" && entry.method === "GET" && listRead.test(entry.path)
            ),
        `build B's page did not reread its document list after the ${action} and the online and focus events`,
        14_000
      );
      if ((await answer) === undefined) {
        unknown(`build B's list read after the ${action} did not return a readable answer`);
      }
      note(`${action} list read`, JSON.stringify(read));
    };
    if (writable) {
      typist = await typeSteadily(page);
      await expect(documentEditor(page).locator("p").last()).toHaveText(/^[a-z]+$/u);
    } else {
      await expectTypingRefused(page, document, "Input attempted on the earlier read-only page");
    }
    const prior = await documentSockets(baseUrl, document.id);
    const open = prior.filter((socket) => socket.upstream === "a" && socket.open);
    expect(
      open,
      "the proxy sees exactly one earlier document socket before the delete"
    ).toHaveLength(1);
    const initialID = open[0]?.id;
    if (s1Smoke) await setTestDocumentMark(onA, document.id, "mark");
    else await deleteWrittenDocument(onA, document.id);
    typist?.deleted();
    if (!dual) {
      const closed = await pollReading(
        async () =>
          (await documentSockets(baseUrl, document.id)).find(({ id }) => id === initialID)?.closed,
        expectTimeout
      );
      await expectNoDeleteCloses(document.id);
      expect(closed?.code, "the socket open when the delete starts receives 4412").toBe(4412);
    }
    await rereadLists("delete");
    if (s1Smoke) await setTestDocumentMark(onA, document.id, "clear");
    else await restoreWrittenDocument(onA, document.id);
    const restoredAt = Date.now();
    await rereadLists("restore");
    if (readonlyBaseline !== undefined) {
      expect(await checkedStoredText(document, "after the read-only lifecycle")).toBe(
        readonlyBaseline.text
      );
      expect(
        await storedRows(page, document.id),
        "read-only saved row keys and bytes stay"
      ).toEqual(readonlyBaseline.rows);
      expectEarlierPage(named);
      await expectNoDeleteCloses(document.id);
      return;
    }
    if (typist === undefined) throw new Error("the writable input sequence did not start");
    if (dual) {
      if (refreshes?.count() === 0) unknown("the control did not hold any editor refreshes");
      await sameEditor();
      expectEarlierPage(named);
      await witnessOldReplay(sockets, restoredAt, ({ sent }) =>
        sent.map(({ frame }) => updateText(frame)).find((text) => /\d/u.test(text))
      );
      await sameEditor();
      const stored = await checkedStoredText(document, "after the restore", (text) =>
        /\d/u.test(text)
      );
      expect(stored, "doc_updates holds nothing that the page typed after the delete").not.toMatch(
        /\d/u
      );
    }
    await page.waitForTimeout(3_000);
    const typed = await typist.stop();
    typist = undefined;
    expectEarlierPage(named);

    const closes = await documentCloses(document.id);
    const rows = await storedRows(page, document.id);
    const { keptText, storedTextBeforeReload } = await checkedStoredDocument(
      document,
      "after the earlier page typed",
      (stored, text) => ({
        keptText: documentTextWithUpdates(
          stored,
          rows.map(({ update }) => Uint8Array.from(update))
        ),
        storedTextBeforeReload: text,
      })
    );
    const { accepted, pressed, shown } = typed;
    const afterDelete = accepted.replace(/\D/gu, "");
    note(
      "what it typed",
      JSON.stringify({ accepted, closes, keptText, pressed, rows: rows.length, shown })
    );
    expect(
      storedTextBeforeReload,
      "doc_updates holds nothing that the page typed after the delete"
    ).not.toMatch(/\d/u);
    if (accepted !== "") {
      expect(
        keptText.split("\n"),
        "each character that reached the page's document is in a saved row or in doc_updates"
      ).toContain(accepted);
    }
    await expectNoDeleteCloses(document.id);
    if (afterDelete === "") unknown("the earlier editor did not take any typing after the delete");
    if (shown !== accepted) {
      unknown("the original typing paragraph did not show the full sequence of its input events");
    }

    await pinContext(context, "a", "a");
    await expectDocumentSocket(document, sockets, "a", "a", "earlier input current reload", () =>
      page.reload()
    );
    const line = page.getByRole("link", { name: "Unsent edits that could not be sent" });
    await expect(line).toBeVisible({ timeout: 30_000 });
    await line.click();
    await expect(page).toHaveURL(new RegExp(`/unsent-edits/${document.id}(?:\\?|$)`, "u"));
    const panel = keptEditsPanel(page);
    await expect(
      panel.getByRole("heading", { name: "Saved before this document's last delete" })
    ).toBeVisible();
    const previews = panel
      .locator('[data-kept-reason="before-delete"]')
      .locator('[data-testid="kept-edit"]:visible')
      .locator("p:visible")
      .filter({ hasText: /^Position unknown:/u });
    await expect
      .poll(async () => (await previews.allInnerTexts()).join("").replace(/\D/gu, ""), {
        message: "the kept panel shows the earlier page's captured post-delete typing",
      })
      .toBe(afterDelete);
  } finally {
    await typist?.stop().catch(() => undefined);
    await refreshes?.release();
    await context.close();
    if (dual || inputControl === "4410") await setSafeDeleteSwitches("a", {});
    if (!s1Smoke) await setDocumentDeleteFlag("a", "off");
  }
});

async function expectNoStoredTextB(
  document: SavedEditDocument,
  expected: string,
  clocks: readonly ClientClockRange[],
  when: string
): Promise<string> {
  return checkedStoredDocument(document, when, (stored, text) => {
    expect(clocksIn(stored, clocks), "text B is not in doc_updates").toEqual([]);
    expect(text, "text B is not in doc_updates").toBe(expected);
    return text;
  });
}

// SLOW(>=2s): a restore settles a stored draft before either editor opens its next socket.
test("safe delete: three texts: restore settles text A, keeps offline text B, and stores new text C", async ({
  browser,
}) => {
  test.setTimeout(40_000);
  requireEarlierBuild();
  if (restoreReplayControl) await requireV44ReplayControl();
  const heading = "Three texts";
  const [document] = await savedEditDocuments("Three texts across a restore", [heading]);
  if (document === undefined) throw new Error("one document");
  const versionedA = document.shows;
  const unsettledA = "Alpha stored before the delete";
  const versionedMarkdown = `# ${heading}\n\n${versionedA}`;
  const settledMarkdown = `${versionedMarkdown}\n\n${unsettledA}`;
  const textB = "Bravo typed only offline";
  const textC = "Charlie typed after the restore";
  const storedA = `${heading}\n${versionedA}\n${unsettledA}`;
  const storedAC = `${storedA}\n${textC}`;
  const newer = await splitContext(browser, "a", "a");
  const earlier = await splitContext(browser, "b", "b");
  let closeWriter: (() => Promise<void>) | undefined;
  try {
    await stopProcess("a");
    await setHandshake("passthrough");
    const named = watchCapability(earlier);
    const offline = await earlier.newPage();
    const sockets = watchDocumentSockets(offline, document.id);
    await closeDocumentSocketOnOffline(offline, document.id);
    const earlierScope = await loadEarlierPage(offline, "b", document, named, {
      phase: "three texts offline page",
      liveBuilds: ["b"],
    });
    expect(earlierScope, "the page of text B writes while build B serves alone").toBe("read-write");
    const sameEditor = await originalEditor(offline);
    await earlier.setOffline(true);
    const rows = await typedRows(offline, document.id, textB);
    const counts = rows.map((row) => ("deletes" in row ? (row.deletes ?? 0) : 0));
    if (counts.some((count) => count !== 0)) unknown(`text B was not saved at count 0: ${counts}`);
    const textBClocks = savedTextClocks(rows, textB);
    if (textBClocks === undefined) {
      unknown("the saved rows did not contain the offline text's item clocks");
    }
    note("text B saved offline", JSON.stringify({ counts, text: insertedText(rows) }));

    await stopProcess("b");
    await startProcess("a", { settleDelayMs: 8_000 });
    await setDocumentDeleteFlag("a", "on");
    await pinContext(earlier, "b", "a");
    if (restoreReplayControl) await setSafeDeleteSwitches("a", replaySwitches);
    closeWriter = await openParagraphWriter(newer, document, unsettledA, "first");
    await expect
      .poll(() => checkedStoredText(document, "before the delete"), {
        message: "the unsettled part of text A is in doc_updates before the delete",
      })
      .toContain(unsettledA);
    const before = await newestVersionMarkdown(document.id);
    if (!before.includes(versionedA) || before.includes(unsettledA)) {
      unknown("before delete, the newest version did not hold just the versioned part of text A");
    }
    expect(before, "before the delete, the version contains only text A as written").toBe(
      versionedMarkdown
    );
    await expectNoStoredTextB(document, storedA, textBClocks, "while B was offline");
    const openBeforeDelete = await waitForReading(async () => {
      const open = (await documentSockets(baseUrl, document.id)).filter((socket) => socket.open);
      return open.length > 0 ? open : undefined;
    }, "the proxy recorded no open document socket before the delete");
    const openIds = openBeforeDelete.map(({ id }) => id);
    note("open document sockets before delete", JSON.stringify(openIds));
    await deleteWrittenDocument(onA, document.id);
    await closeWriter();
    closeWriter = undefined;
    const beforeRestore = await waitForReading(async () => {
      const sockets = await documentSockets(baseUrl, document.id);
      const lost = openIds.filter((id) => !sockets.some((socket) => socket.id === id));
      return lost.length > 0 || sockets.every((socket) => !socket.open)
        ? { lost, sockets }
        : undefined;
    }, "a document socket was still open before the restore");
    if (beforeRestore.lost.length > 0) {
      unknown("the proxy lost its pre-delete document socket records before the restore");
    }
    note(
      "closed document sockets before restore",
      JSON.stringify(socketStates(beforeRestore.sockets))
    );
    const unsettled = await newestVersionMarkdown(document.id);
    if (unsettled.includes(unsettledA)) {
      unknown("text A was already settled before the restore");
    }
    if (unsettled === "")
      unknown("the newest version returned no document text before the restore");
    expect(unsettled, "before the restore, the version contains only text A as written").toBe(
      versionedMarkdown
    );
    await restoreWrittenDocument(onA, document.id);
    await expect
      .poll(() => newestVersionMarkdown(document.id), {
        message: "text A is in the newest version",
        timeout: 14_000,
      })
      .toContain(unsettledA);
    const settled = await newestVersionMarkdown(document.id);
    expect(settled, "the versioned part of text A still holds").toContain(versionedA);
    expect(settled, "the version settled by the restore contains only text A").toBe(
      settledMarkdown
    );

    await sameEditor();
    const returnPrediction = await predictDocumentScope("b", "a", document, ["a"]);
    if (restoreReplayControl && returnPrediction.scope === "readonly") {
      const reason = `NORESULT: text B cannot replay on a read-only socket for ${returnPrediction.inputs}`;
      note("control", reason);
      throw new Error(reason);
    }
    const returnedAt = Date.now();
    await earlier.setOffline(false);
    await focusReturnedPage(offline);
    if (restoreReplayControl) {
      await witnessOldReplay(sockets, returnedAt, ({ sent }) => {
        const updates = sent.flatMap(({ frame }) => {
          const update = updateOf(frame);
          return update === undefined ? [] : [update];
        });
        if (updates.length === 0) return;
        const replayed = insertedText([{ update: [...Y.mergeUpdates(updates)] }]);
        return replayed.includes(textB) ? replayed : undefined;
      }).catch((error: unknown) => {
        throw new Error(`NORESULT: ${String(error)}`, { cause: error });
      });
      await sameEditor();
      expectEarlierPage(named);
      await checkedStoredText(document, "after the replay", (text) => text.includes(textB));
      await expectNoStoredTextB(document, storedA, textBClocks, "after the replay");
    } else {
      const missing = await checkEarlierRefusal(document.id, returnedAt, {
        phase: "three texts earlier return",
        ...returnPrediction.reading,
      });
      if (missing !== undefined) unknown(missing);
    }
    expectEarlierPage(named);
    await rowsStay(offline, document.id, rows, "text B stays in the earlier page's saved rows");

    closeWriter = await openParagraphWriter(newer, document, textC, "restored");
    await expect
      .poll(() => checkedStoredText(document, "after the restore"), {
        message: "text C is in doc_updates",
      })
      .toContain(textC);
    await closeWriter();
    closeWriter = undefined;
    const stored = await expectNoStoredTextB(
      document,
      storedAC,
      textBClocks,
      "after text C was stored"
    );
    for (const text of [versionedA, unsettledA, textC]) {
      expect(stored, "A and C are in doc_updates").toContain(text);
    }
    await expect
      .poll(() => newestVersionMarkdown(document.id), {
        message: "text C is in the newest version after its tab closes",
        timeout: 14_000,
      })
      .toContain(textC);
    const version = await newestVersionMarkdown(document.id);
    expect(version, "text B is not in the newest version").not.toContain(textB);
    expect(version, "text B is not in the newest version").toBe(`${settledMarkdown}\n\n${textC}`);
    for (const text of [versionedA, unsettledA, textC]) {
      expect(version, "A and C are in the newest version").toContain(text);
    }
    await rowsStay(offline, document.id, rows, "text B stays in IndexedDB after C is stored");
    await offline.close();
    await stopProcess("a");
    await startProcess("a");
    const roomPrediction = await predictDocumentScope("a", "a", document, ["a"]);
    const room = await syncedProbe(browser, "a", document.id, {
      ...capableSocket,
      delete_count: "1",
      schema_version: String(roomPrediction.reading.page.version),
      schema_creatable: String(roomPrediction.reading.page.creatable),
    });
    const loaded = new Y.Doc();
    try {
      const observed = { kind: "authenticated", scope: room.scope() };
      note(
        "socket-schema",
        JSON.stringify({
          phase: "three texts reloaded room",
          document: document.id,
          ...roomPrediction.reading,
          expected: roomPrediction.scope,
          observed,
        })
      );
      expect(
        observed.scope,
        `the reloaded room socket gets its expected scope for ${roomPrediction.inputs}`
      ).toBe(roomPrediction.scope);
      Y.applyUpdate(loaded, room.state());
      const text = documentText(loaded);
      for (const marker of [versionedA, unsettledA, textC]) {
        expect(text, "A and C are in the room loaded from Postgres").toContain(marker);
      }
      expect(
        clocksIn(loaded, textBClocks),
        "text B is not in the room loaded from Postgres"
      ).toEqual([]);
      expect(text, "text B is not in the room loaded from Postgres").toBe(storedAC);
    } finally {
      loaded.destroy();
      await room.close();
    }
  } finally {
    await closeWriter?.();
    await earlier.close();
    await newer.close();
    await restoreProcesses();
    if (restoreReplayControl) await setSafeDeleteSwitches("a", {});
    await setDocumentDeleteFlag("a", "off");
    await setHandshake("eager");
  }
});

const rollbackB = { process: "b" } as const;

async function expectPreviousRelease(): Promise<void> {
  const expected = process.env.DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE;
  const actual = await readProcessCommit("b").catch((error: unknown) => String(error));
  const matched =
    binaryB !== undefined && /^[0-9a-f]{40}$/u.test(expected ?? "") && actual === expected;
  if (!matched) {
    throw new Error(
      `UNKNOWN: Dispatch B's /healthz commit read ${JSON.stringify(actual)}; ` +
        `DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE=${expected ?? "(unset)"}, ` +
        `DISPATCH_E2E_BINARY_B=${binaryB ?? "(unset)"}`
    );
  }
  note("previous release", actual);
}

async function documentRead(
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

async function expectDeletedRead(response: Response): Promise<void> {
  expect(response.status, "a deleted document reads 410").toBe(410);
  expect(await response.json()).toMatchObject({ code: "ARTIFACT_DELETED" });
}

function runVersions(binary: string) {
  const result = spawnSync(binary, ["versions"], {
    encoding: "utf8",
    env: { DATABASE_URL: databaseUrl(), PATH: process.env.PATH },
    timeout: 15_000,
  });
  const output = `${result.stdout ?? ""}${result.stderr ?? ""}`;
  console.log(
    `versions from ${binary} exited ${result.status ?? result.signal ?? "without an exit"}:\n${output}`
  );
  if (result.error !== undefined) throw result.error;
  return { output, status: result.status };
}

function versionsWithoutFiles(output: string): string[] {
  return Array.from(
    output.matchAll(/^versions: NO FILE version (\d+):/gmu),
    ([, version]) => version
  ).sort();
}

function expectS1MergeVersions(missingInRelease: readonly string[]): void {
  const binary = process.env.DISPATCH_E2E_VERSIONS_BINARY;
  const expected = process.env.DISPATCH_E2E_EXPECTED_S1_MERGE_CONTROL;
  if (binary === undefined && expected === undefined) return;
  if (!binary) throw new Error("DISPATCH_E2E_VERSIONS_BINARY must name the S1 merge executable");
  const merge =
    expected === undefined ? null : readFileSync(join(dirname(binary), "COMMIT"), "utf8").trim();
  if (expected !== undefined) {
    expect(merge, "the versions control uses the S1 merge commit").toBe(expected);
  }
  const versions = runVersions(binary);
  expect(versions.status, "the S1 merge's versions exits 1").toBe(1);
  expect(versions.output, "the S1 merge prints no REFUSED line").not.toMatch(
    /^versions: REFUSED/mu
  );
  const missing = versionsWithoutFiles(versions.output);
  const alsoAbsent = missing.filter((version) => !missingInRelease.includes(version));
  expect(alsoAbsent, "the S1 merge names a missing version that the release holds").toContain(
    "20261221025214"
  );
  const sha256 = createHash("sha256").update(readFileSync(binary)).digest("hex");
  note("rollback S1 merge control", JSON.stringify({ merge, sha256, missing, alsoAbsent }));
}

function rollbackMigrationDelta(servedHead: string) {
  const previous = process.env.DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE;
  if (previous === undefined || !/^[0-9a-f]{40}$/u.test(previous)) {
    throw new Error("UNKNOWN: the rollback migration comparison needs the full S1 release commit");
  }
  const input = process.env.DISPATCH_E2E_ROLLBACK_MIGRATION_DELTA;
  let paths: string;
  if (input === undefined) {
    const diff = spawnSync(
      "git",
      [
        "diff",
        "--diff-filter=A",
        "--name-only",
        previous,
        "HEAD",
        "--",
        "packages/envoy/internal/dispatch/store/migrations/*.up.sql",
      ],
      { cwd: join(envoyDir, "../.."), encoding: "utf8", timeout: 10_000 }
    );
    if (diff.status !== 0) {
      throw new Error(
        `UNKNOWN: cannot read the rollback migration delta: ${diff.error ?? diff.stderr}`
      );
    }
    paths = diff.stdout;
  } else {
    const [s1, s2, ...files] = readFileSync(input, "utf8").split("\n");
    expect(s1, "the delta uses the release served by Dispatch B").toBe(`S1 ${previous}`);
    expect(s2, "the delta names a full S2 commit").toMatch(/^S2 [0-9a-f]{40}$/u);
    if (servedHead !== "") {
      expect(s2, "the delta uses the commit served by Dispatch A").toBe(`S2 ${servedHead}`);
    }
    note("rollback migration commits", `${s1}; ${s2}`);
    paths = files.join("\n");
  }
  const migrations = paths
    .trimEnd()
    .split("\n")
    .filter(Boolean)
    .map((path) => {
      const version =
        /^packages\/envoy\/internal\/dispatch\/store\/migrations\/(\d+)_[^/]+\.up\.sql$/u.exec(
          path
        )?.[1];
      if (version === undefined) throw new Error(`UNKNOWN: invalid migration path ${path}`);
      return { path, version };
    });
  note("rollback migrations", JSON.stringify(migrations));
  return migrations;
}

// SLOW(>=2s): both Dispatch processes stop before the previous release checks the migrated database and starts again.
test("safe delete: rollback", async ({ browser }) => {
  test.setTimeout(40_000);
  await expectPreviousRelease();
  if (binaryB === undefined) throw new Error("Dispatch B has no versions executable");
  const servedHead = await readProcessCommit("a");
  await setDocumentDeleteFlag("a", "on");
  try {
    const [deleted, restored] = await savedEditDocuments("Rollback to the previous release", [
      "Deleted notes",
      "Restored notes",
    ]);
    if (deleted === undefined || restored === undefined) {
      throw new Error("rollback needs two written documents");
    }
    await deleteWrittenDocument(onA, deleted.id);
    await deleteWrittenDocument(onA, restored.id);
    await restoreWrittenDocument(onA, restored.id);

    await stopProcess("a");
    await stopProcess("b");
    const migrations = rollbackMigrationDelta(servedHead);
    const { status: versionsStatus, output: versionsOutput } = runVersions(binaryB);
    expect(versionsOutput, "versions prints no REFUSED line").not.toMatch(/^versions: REFUSED/mu);
    const missingInRelease = versionsWithoutFiles(versionsOutput);
    expect(missingInRelease, "the NO FILE version numbers equal the delta").toEqual(
      migrations.map(({ version }) => version).sort()
    );
    if (migrations.length === 0) {
      expect(versionsStatus, "versions exits 0 when the migration delta is empty").toBe(0);
    } else {
      expect(versionsStatus, "versions exits 1").toBe(1);
    }
    expectS1MergeVersions(missingInRelease);
    await startProcess("b");
    const gone = await documentRead(deleted.id, "b");
    note(
      "rollback S1 deleted read",
      `GET ${new URL(gone.url).pathname} ${gone.status} ${await gone.clone().text()}`
    );
    await expectDeletedRead(gone);
    const live = await documentRead(restored.id, "b");
    expect(live.status, "the restored document reads as live").toBe(200);
    expect((await live.json()).markdown).toContain(restored.shows);
    const refused = await documentRemovalRequest(rollbackB, deleted.id, "restore");
    expect(refused.status, "the previous release cannot restore the deleted document").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "RESTORE_NOT_AVAILABLE" });
    const context = await pinnedUser(browser, "alice", "b");
    try {
      await openWritable(context, restored);
    } finally {
      await context.close();
    }
  } finally {
    await restoreProcesses();
    await setDocumentDeleteFlag("a", "off");
  }
});

async function readCapturedEdits(path: string) {
  const response = await fetch(new URL("/_proxy/answers", baseUrl));
  expect(response.status, "the proxy's captured answers are readable").toBe(200);
  const capture: CapturedAnswers = await response.json();
  const matches = ({ method, path: requestPath }: ProxiedRequest) =>
    method === "POST" && requestPath === path;
  return { answers: capture.answers.filter(matches), waiting: capture.waiting.filter(matches) };
}

async function expectRestoreEventOfPreviousPage(
  browser: Browser,
  issue: string,
  name: string
): Promise<void> {
  for (const view of ["Activity", "History"]) {
    const context = await splitContext(browser, "b", "a");
    const errors: string[] = [];
    try {
      if (view === "History") await withIssuePage(context, "alice");
      const page = await context.newPage();
      page.on("pageerror", (error) => {
        if (error.name === "TypeError") errors.push(error.message);
      });
      page.on("console", (message) => {
        if (message.type() === "error" && /\bTypeError\b/u.test(message.text())) {
          errors.push(message.text());
        }
      });
      await measuredLoad(page, "b", "a", () => page.goto(`/issues/${issue}/activity`));
      await expect(
        failedRegion(page),
        `the previous page's ${view} has no failed region`
      ).toHaveCount(0);
      if (view === "History") {
        await expect(issuePage(page), "History is in the issue outline").toBeVisible();
      } else {
        await expect(
          page.getByRole("tab", { exact: true, name: "Activity", selected: true })
        ).toBeVisible();
      }
      const activity = page.getByRole("list", { name: "Issue activity" });
      await expect(activity, `the previous page draws ${view}`).toBeVisible();
      await expect(
        activity.getByText(new RegExp(`restored\\s+${name}`, "iu")),
        `the previous page draws the restore in ${view}`
      ).toBeVisible();
      expect(errors, `${view} raised no TypeError`).toEqual([]);
    } finally {
      await context.close();
    }
  }
}

async function expectPageReconnect(
  document: SavedEditDocument,
  transport: DocumentTransport,
  page: DispatchProcess,
  server: DispatchProcess,
  online: () => Promise<void>,
  {
    serving,
    phase = `${builds[page]} reconnects to ${builds[server]}`,
  }: {
    serving?: readonly DispatchProcess[];
    phase?: string;
  } = {}
): Promise<boolean> {
  const { reading, scope: expected } = await predictDocumentScope(page, server, document, serving);
  const sockets = () =>
    transport
      .connectedSockets()
      .filter(({ url }) => new URL(url).pathname === `/ws/doc/${document.id}`);
  const start = sockets().length;
  const prior = new Set((await documentSockets(baseUrl, document.id)).map(({ id }) => id));
  const inputs = { phase, document: document.id, ...reading };
  note("socket-schema-prediction", JSON.stringify({ ...inputs, expected }));
  await online();

  const first = await waitForReading(
    () => sockets()[start],
    `${phase}: no socket opened`,
    expectTimeout
  );
  const countOf = ({ url }: { url: string }) => new URL(url).searchParams.get("delete_count");
  const authenticated = (id: number) =>
    transport
      .serverFrames()
      .find(
        (frame) => frame.socket === id && frame.document === document.id && frame.auth?.kind === 2
      );
  let current = first;
  const firstCount = countOf(first);
  if (firstCount === "0" || firstCount === null) {
    const close = await waitForReading(
      () => transport.closes().find(({ socket }) => socket === first.id),
      `${phase}: the count-0 socket did not close`,
      expectTimeout
    );
    const auth = authenticated(first.id);
    note(
      "socket-schema",
      JSON.stringify({
        ...inputs,
        socket: first.id,
        count: firstCount,
        expected: null,
        observed: {
          kind: "closed-before-authentication",
          code: close.code,
          authenticated: auth !== undefined,
        },
      })
    );
    expect(
      close,
      `${phase}: the stale socket closes with 4410 before authentication`
    ).toMatchObject({
      by: "server",
      code: DOCUMENT_DELETED_CLOSE_CODE,
    });
    expect(auth, `${phase}: the stale socket receives no Authenticated frame`).toBeUndefined();
    current = await waitForReading(
      () => sockets()[start + 1],
      `${phase}: no fresh socket followed the stale close`,
      expectTimeout
    );
  }
  expect(countOf(current), `${phase}: the fresh socket names count 1`).toBe("1");
  const fresh = await waitForReading(
    () => authenticated(current.id),
    `${phase}: the fresh socket did not authenticate`,
    expectTimeout
  );
  const upstream = (await documentSockets(baseUrl, document.id)).filter(({ id }) => !prior.has(id));
  for (const attempt of first === current ? [current] : [first, current]) {
    const url = new URL(attempt.url);
    const matching = upstream.filter(({ path }) => path === `${url.pathname}${url.search}`);
    expect(matching, `${phase}: socket ${attempt.id} has one proxy record`).toHaveLength(1);
    const record = matching[0];
    expect(record?.upstream, `${phase}: socket ${attempt.id} went to Dispatch ${server}`).toBe(
      server
    );
    if (attempt !== current) {
      expect(
        record?.closed?.code,
        `${phase}: Dispatch ${server} closed the stale socket with 4410`
      ).toBe(DOCUMENT_DELETED_CLOSE_CODE);
    }
  }
  const observed = { kind: "authenticated", scope: fresh.auth?.scope };
  note(
    "socket-schema",
    JSON.stringify({ ...inputs, socket: current.id, count: 1, expected, observed })
  );
  expect(observed.scope, `${phase}: the page gets its expected scope`).toBe(expected);
  return expected === "read-write";
}

// SLOW(>=2s): both directions open writable editors, then resume the offline pages after a delete and restore.
test("safe delete: pages", async ({ browser }) => {
  test.setTimeout(40_000);
  const commit = await readProcessCommit("a");
  const fleet = await readLiveFleet(sql);
  note("initial live registry", JSON.stringify({ dispatchA: commit, fleet }));
  await expectPreviousRelease();
  const contexts: BrowserContext[] = [];
  try {
    const { issue, document, name } = await releaseSmokeDocument("Pages across releases");
    const originalText = `${name}\n${document.shows}`;
    const editsPath = `/api/v1/artifacts/${document.id}/edits`;
    const queued = `Queued before delete ${randomUUID()}`;
    expect(
      (await fetch(new URL("/_proxy/answers/start", baseUrl), { method: "POST" })).status
    ).toBe(204);
    let previous: { page: Page; key: string; release: () => void } | undefined;
    const offline = [];
    await stopProcess("a");
    for (const target of ["b", "a"] as const) {
      const api = target === "a" ? "b" : "a";
      if (target === "a") {
        await stopProcess("b");
        await startProcess("a");
        await setDocumentDeleteFlag("a", "on");
        if (generationControl) await setSafeDeleteSwitches("a", { generation_check_off: true });
      }
      const context = await splitContext(browser, target, target);
      contexts.push(context);
      const page = await context.newPage();
      const sockets = watchDocumentSockets(page, document.id);
      if (target === "b") {
        const held = await outage(page, `**${editsPath}`, "POST");
        const key = await seedQueuedWrite(page, editsPath, editBatch(queued, 0));
        previous = { page, key, release: held.end };
      }
      const transport = await documentTransport(page);
      const capability = page
        .waitForRequest((request) => {
          const advertised = request.headers()[DISPATCH_WEB_CAPABILITIES_HEADER.toLowerCase()];
          return (
            new URL(request.url()).pathname === `/api/v1/artifacts/${document.id}/text` &&
            advertised
              ?.split(",")
              .some((token) => token.trim() === WEB_CAPABILITY_DOCUMENT_DELETE) === true
          );
        })
        .catch(() => undefined);
      const writable = await expectDocumentSocket(
        document,
        sockets,
        target,
        target,
        `${builds[target]} serving alone`,
        () => page.goto(document.path),
        [target]
      );
      expect(writable, `${builds[target]}'s count-0 page serving alone can stage edits`).toBe(true);
      const entry = entryChunkOf(webDistOf(target));
      await expect(page.locator('head > script[type="module"][src^="/assets/"]')).toHaveAttribute(
        "src",
        entry
      );
      expect(
        await capability,
        `${builds[target]}'s page sent the document-delete capability`
      ).toBeDefined();
      await expect(documentEditor(page)).toContainText(document.shows);
      await expect(connectedDot(page)).toHaveText("connected");
      await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
      transport.hold();
      await transport.sever();
      await context.setOffline(true);
      const typed = `Offline typing from ${target.toUpperCase()}`;
      const rows = await typedRows(page, document.id, typed);
      expect(
        await checkedStoredText(document, "before the restore"),
        `Dispatch had not stored ${target}'s offline typing`
      ).not.toContain(typed);
      offline.push({ api, context, page, rows, sockets, target, transport, typed } as const);
    }
    expect(
      await readCapturedEdits(editsPath),
      "the queued batch did not reach the server before restore"
    ).toEqual({ answers: [], waiting: [] });
    await deleteWrittenDocument(onA, document.id);
    await restoreWrittenDocument(onA, document.id);
    await startProcess("b");
    await expectRestoreEventOfPreviousPage(browser, issue, name);

    const attempts = async (target: DispatchProcess) =>
      (await socketsProxied()).filter(
        ({ path, upstream }) => upstream === target && path.startsWith(`/ws/doc/${document.id}?`)
      ).length;
    const before = { a: await attempts("a"), b: await attempts("b") };
    if (previous === undefined) throw new Error("the previous page has no queued batch");
    const key = previous.key;
    const reply = previous.page
      .waitForResponse(
        (response) => {
          const request = response.request();
          return (
            request.method() === "POST" &&
            new URL(request.url()).pathname === editsPath &&
            request.headers()["idempotency-key"] === key &&
            (request.postData() ?? "").includes(queued)
          );
        },
        { timeout: 30_000 }
      )
      .catch(() => undefined);
    previous.release();
    const reconnected = [];
    for (const tab of offline) {
      const { api, context, target, transport } = tab;
      await pinContext(context, target, api);
      const writable = await expectPageReconnect(document, transport, target, api, async () => {
        await context.setOffline(false);
        await transport.release();
      });
      reconnected.push({ ...tab, writable });
    }
    const answer = await reply;
    if (answer === undefined) unknown("the previous page's queued count-0 batch did not answer");
    const { attribution, request: captured } = await matchProxyResponse(
      answer,
      (await readCapturedEdits(editsPath)).answers,
      { method: "POST", process: "a" }
    );
    if (attribution === null) {
      unknown("the previous page's queued count-0 batch had no valid proxy attribution");
    }
    expect(captured, "the proxy captured the seeded batch's answer from Dispatch A").toMatchObject({
      upstream: "a",
    });
    note("captured count-0 batch", JSON.stringify({ key, answer: captured }));
    const stored = await checkedStoredText(document, "after the queued batch answered");
    expect(stored, "doc_updates holds no stale write").toBe(originalText);
    expect(captured).toMatchObject({
      status: 409,
      text: expect.stringContaining("DOCUMENT_DELETED_SINCE_READ"),
    });
    for (const { api, page, rows, typed, writable } of reconnected) {
      await expect
        .poll(() => attempts(api), {
          message: `${typed}'s page attempted to reconnect to Dispatch ${api.toUpperCase()}`,
        })
        .toBeGreaterThan(before[api]);
      await expect(connectedDot(page)).toHaveText("connected");
      const present = await storedRows(page, document.id);
      if (!writable) {
        expect(present, "the read-only page keeps the original saved row keys and bytes").toEqual(
          expect.arrayContaining(
            rows.map(({ artifactId, clientId, seq, update }) =>
              expect.objectContaining({ artifactId, clientId, seq, update })
            )
          )
        );
        await expectTypingRefused(page, document, `Read-only reconnect from ${api.toUpperCase()}`);
      }
      await checkedStoredDocument(document, "after the page reconnected", (doc, text) => {
        expect(text, "doc_updates holds no stale write").toBe(originalText);
        const inPostgres = updateMembership(doc);
        for (const row of rows) {
          const stored = inPostgres(Uint8Array.from(row.update));
          expect(
            { held: hasSavedEdit(present, row) || stored, page: typed, row: rowName(row) },
            "the page's saved edit bytes are in IndexedDB or doc_updates"
          ).toMatchObject({ held: true });
          expect(stored, "doc_updates holds no stale write").toBe(false);
        }
      });
    }
  } finally {
    for (const context of contexts) await context.close();
    await restoreProcesses();
    await fetch(new URL("/_proxy/answers/stop", baseUrl), { method: "POST" });
    if (generationControl) await setSafeDeleteSwitches("a", {});
    await setDocumentDeleteFlag("a", "off");
  }
});

async function releaseSmokeDocument(name: string) {
  await createProject({ key: "SMOKE", name: "Safe delete smoke" }, onA);
  const issue = await createIssue({ project: "SMOKE", title: name }, onA);
  const { artifact } = await createIssueArtifact(
    issue.key,
    { content: `# ${name}\n\n${savedEditText}\n`, name },
    onA
  );
  return {
    document: {
      id: artifact.id,
      path: `/issues/${issue.key}/artifacts/${artifact.slug}`,
      shows: savedEditText,
    },
    issue: issue.key,
    name: artifact.name,
    slug: artifact.slug,
  };
}

// SLOW(>=2s): a real browser writes and waits for the store, deletes through the dialog, then restores through the deleted page.
test("safe delete: release smoke: page delete and restore", async ({ browser }) => {
  test.setTimeout(40_000);
  await setDocumentDeleteFlag("a", "on");
  try {
    const { document, name } = await releaseSmokeDocument("Page smoke notes");
    const context = await pinnedUser(browser, "alice", "a");
    try {
      const page = await context.newPage();
      const sockets = watchDocumentSockets(page, document.id);
      const writable = await expectDocumentSocket(
        document,
        sockets,
        "a",
        "a",
        "before delete",
        () => page.goto(document.path)
      );
      await expect(documentEditor(page)).toContainText(document.shows);
      const line = "The page wrote this line before the delete.";
      if (writable) {
        await typeAtEnd(page, line);
        await expect.poll(() => storedText(document.id)).toContain(line);
      } else {
        await expectTypingRefused(page, document, line);
      }
      await page
        .getByTestId("artifact-header")
        .getByRole("button", { exact: true, name: "Delete" })
        .click();
      const dialog = page.getByRole("dialog", { name: `Delete ${name}?` });
      const before = await documentRead(document.id, "a");
      expect(before.status).toBe(200);
      expect(await before.json()).toMatchObject({ document_delete: true });
      await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
      const deleted = page.getByTestId("deleted-document");
      await expect(deleted).toBeVisible();
      await expectDeletedRead(await documentRead(document.id, "a"));
      await expectDocumentSocket(document, sockets, "a", "a", "after restore", () =>
        deleted.getByRole("button", { exact: true, name: "Restore" }).click()
      );
      const restoredText = writable ? line : document.shows;
      await expect(documentEditor(page)).toContainText(restoredText);
      const live = await documentRead(document.id, "a");
      expect(live.status).toBe(200);
      expect(await live.json()).toMatchObject({
        delete_count: 1,
        markdown: expect.stringContaining(restoredText),
      });
    } finally {
      await context.close();
    }
  } finally {
    await setDocumentDeleteFlag("a", "off");
  }
});

// SLOW(>=2s): the checkout's CLI makes four separate invocations against the serving build, with its own personal token.
test("safe delete: release smoke: CLI delete and restore", async ({ browser }, info) => {
  test.setTimeout(40_000);
  await setDocumentDeleteFlag("a", "on");
  try {
    const { document, issue, slug } = await releaseSmokeDocument("CLI smoke notes");
    const context = await pinnedUser(browser, "alice", "a");
    try {
      const page = await context.newPage();
      const sockets = watchDocumentSockets(page, document.id);
      const writable = await expectDocumentSocket(
        document,
        sockets,
        "a",
        "a",
        "before CLI delete",
        () => page.goto(document.path)
      );
      if (!writable) await expectTypingRefused(page, document, "CLI smoke read-only input");
      await expect(documentEditor(page)).toContainText(document.shows);
    } finally {
      await context.close();
    }
    await stopProcess("b");
    const home = info.outputPath("dispatch-home");
    await mkdir(home, { recursive: true });
    const headers = { ...(await userHeaders("alice", "a")), ...pinnedTo("a") };
    const minted = await fetch(new URL("/api/v1/me/agent-tokens", baseUrl), {
      body: JSON.stringify({ name: "CLI delete smoke", scopes: ["person"] }),
      headers: { ...headers, "Content-Type": "application/json" },
      method: "POST",
    });
    expect(minted.status, "the CLI smoke minted a personal token").toBe(201);
    const { id, token } = (await minted.json()) as { id: string; token: string };
    try {
      const call = async (command: string, exit: number) => {
        const result = await runDispatch([command, "--issue", issue, "--artifact", slug], home, {
          token,
        });
        const output = result.stdout + result.stderr;
        expect(result.code, `${command} exit: ${output}`).toBe(exit);
        return output;
      };
      await call("artifact-delete", 0);
      expect(await call("doc-read", 1)).toContain("ARTIFACT_DELETED");
      await expectDeletedRead(await documentRead(document.id, "a", token));
      await call("artifact-restore", 0);
      const restored = await call("doc-read", 0);
      expect(restored).toContain(document.shows);
      expect(restored).toContain("Delete count: 1");
    } finally {
      const revoked = await fetch(new URL(`/api/v1/me/agent-tokens/${id}`, baseUrl), {
        headers,
        method: "DELETE",
      });
      expect(revoked.status, "the CLI smoke revoked its personal token").toBe(204);
    }
  } finally {
    await restoreProcesses();
    await setDocumentDeleteFlag("a", "off");
  }
});

interface StaleTyped {
  readonly pressed: readonly number[];
  readonly text: string;
  readonly shown: number;
}

function typeSteadilyDuringReconnect(page: Page, everyMs: number): { stop(): Promise<StaleTyped> } {
  const letters = "abcdefghijklmnopqrstuvwxyz";
  const pressed: number[] = [];
  let shown = 0;
  let typing = true;
  const typedText = () =>
    Array.from({ length: pressed.length }, (_, at) => letters[at % letters.length]).join("");
  const presses = (async () => {
    pressed.push(Date.now());
    await typeAtEnd(page, "a");
    while (typing) {
      await sleep(everyMs);
      const at = Date.now();
      await page.keyboard.press(letters[pressed.length % letters.length] ?? "a");
      pressed.push(at);
    }
  })();
  const reads = (async () => {
    while (typing) {
      const last = await documentEditor(page)
        .locator("p")
        .last()
        .textContent({ timeout: 500 })
        .catch(() => null);
      if (last !== null && last.length > shown && typedText().startsWith(last)) shown = last.length;
      await sleep(50);
    }
  })();
  return {
    async stop() {
      typing = false;
      await Promise.all([presses, reads]);
      return { pressed: [...pressed], shown, text: typedText() };
    },
  };
}

function typedRun(text: string, typed: string): number {
  return Math.max(
    0,
    ...text
      .split("\n")
      .filter((line) => typed.startsWith(line))
      .map((line) => line.length)
  );
}

async function onlineAndFocused(page: Page): Promise<void> {
  await page.context().setOffline(true);
  await page.waitForFunction(() => !navigator.onLine);
  await page.context().setOffline(false);
  await page.evaluate(() => {
    document.dispatchEvent(new Event("visibilitychange"));
    window.dispatchEvent(new Event("focus"));
  });
}

async function staleReconnectEarlierInput(browser: Browser): Promise<void> {
  test.setTimeout(40_000);
  requireEarlierBuild();
  const [document] = await savedEditDocuments(
    "An earlier page typing through a delete",
    ["StaleTyped notes"],
    "XC"
  );
  if (document === undefined) throw new Error("one document");
  const issueKey = document.path.split("/")[2] ?? "";
  const issueListPaths = [`/api/v1/issues/${issueKey}`, `/api/v2/issues/${issueKey}`];
  const context = await splitContext(browser, "b", "a");
  const named = watchCapability(context);
  const page = await context.newPage();
  let typist: { stop(): Promise<StaleTyped> } | undefined;
  try {
    await setDocumentDeleteFlag("a", "on");
    await page.clock.install();
    const transport = await documentTransport(page);
    const textRead = new RegExp(`/api/v[12]/artifacts/${document.id}/text(?:\\?|$)`, "u");
    let beforeDeleteText: APIResponse | undefined;
    await page.route(textRead, async (route) => {
      if (beforeDeleteText === undefined) {
        beforeDeleteText = await route.fetch();
        expect(beforeDeleteText.status(), "the original document text read").toBe(200);
      }
      await route.fulfill({ response: beforeDeleteText });
    });
    let latestListRead: Request | undefined;
    const pendingListReads = new Set<Request>();
    const listReadsAt: number[] = [];
    page.on("request", (request) => {
      const { pathname } = new URL(request.url());
      if (request.method() === "GET" && issueListPaths.includes(pathname)) {
        listReadsAt.push(Date.now());
        latestListRead = request;
        pendingListReads.add(request);
      }
    });
    const endListRead = (request: Request) => {
      pendingListReads.delete(request);
    };
    page.on("requestfinished", endListRead);
    page.on("requestfailed", endListRead);
    const scope = await loadEarlierPage(page, "a", document, named, {
      phase: "stale count-0 initial",
      scopeAssertion: "the stale reconnect page gets its expected scope",
    });
    if (scope === "readonly") {
      await tryReadOnlyInput(
        page,
        document,
        "The read-only page has no count-zero typing to replay"
      );
      expectEarlierPage(named);
      return;
    }
    expectEarlierPage(named);
    const documentSockets = async () =>
      (await socketsProxied()).filter((socket) =>
        socket.path.startsWith(`/ws/doc/${document.id}?`)
      );
    const documentCloses = async () =>
      (await documentSockets()).flatMap((socket) =>
        socket.closed === undefined ? [] : [socket.closed.code]
      );
    typist = typeSteadilyDuringReconnect(page, 10);
    await expect
      .poll(() => storedText(document.id), {
        message: "Dispatch has stored typing before the delete",
      })
      .toMatch(/\nabc/u);
    const readsBefore: { action: string; generation: number; ageMs: number }[] = [];
    const readsAfter: string[][] = [];
    const meet = async (change: () => Promise<void>, what: string): Promise<number> => {
      await expect
        .poll(() => pendingListReads.size, {
          message: `the earlier page has no issue list read in flight before ${what}`,
        })
        .toBe(0);
      const generation = listReadsAt.length;
      const response = await latestListRead?.response();
      if (!response?.ok()) {
        throw new Error(`the earlier page has no successful issue list read before ${what}`);
      }
      expect(
        await response.finished(),
        `the issue list response finished before ${what}`
      ).toBeNull();
      const observedAt = await page.evaluate(() => Date.now());
      await ageEarlierPageReads(page);
      const ageMs = (await page.evaluate(() => Date.now())) - observedAt;
      expect(listReadsAt.length, `no newer issue list read before ${what}`).toBe(generation);
      expect(ageMs, `the earlier page's issue list is stale before ${what}`).toBeGreaterThanOrEqual(
        EARLIER_LIST_STALE_AGE_MS
      );
      readsBefore.push({ action: what, generation, ageMs });
      await change();
      const changedAt = Date.now();
      await page.waitForTimeout(2_000);
      expect(
        (await documentCloses()).filter((code) => code === 4409 || code === 4410),
        "no 4409 and no 4410 close"
      ).toEqual([]);
      await ageEarlierPageReads(page);
      const mark = (await proxiedRequests()).length;
      const eventsAt = Date.now();
      await onlineAndFocused(page);
      await expect
        .poll(() => listReadsAt.at(-1) ?? 0, {
          message: `UNKNOWN: ${builds.b}'s page read no issue list after the events that followed the ${what}`,
          timeout: 10_000,
        })
        .toBeGreaterThanOrEqual(eventsAt);
      readsAfter.push(
        (await proxiedRequests())
          .slice(mark)
          .filter((read) => read.method === "GET")
          .map((read) => read.path)
      );
      return changedAt;
    };
    transport.hold();
    const deletedAt = await meet(() => deleteWrittenDocument(onA, document.id), "delete");
    const socketsDuringDelete = async () =>
      (await documentSockets()).filter(
        ({ openedAt, upstream }) => upstream === "a" && openedAt >= deletedAt
      );
    const trafficWhileDeleted = {
      sockets: await socketsDuringDelete(),
    };
    const restoredAt = await meet(() => restoreWrittenDocument(onA, document.id), "restore");
    await transport.release();
    const staleSockets = async () =>
      (await documentSockets()).filter(
        ({ openedAt, path, upstream }) =>
          upstream === "a" &&
          openedAt >= restoredAt &&
          (new URL(path, baseUrl).searchParams.get("delete_count") ?? "0") === "0"
      );
    await expect
      .poll(
        async () => {
          if ((await staleSockets()).length > 0) return true;
          await page.clock.fastForward(RECONNECT_SPREAD_MS);
          return false;
        },
        { message: "Dispatch A sees a count-0 socket after the restore", timeout: 8_000 }
      )
      .toBe(true);
    await page.waitForTimeout(3_000);
    const typed = await typist.stop();
    typist = undefined;
    expectEarlierPage(named);

    const closes = await documentCloses();
    const rows = await storedRows(page, document.id);
    const { storedRun, keptRun } = await withStoredDocument(document.id, (stored) => ({
      storedRun: typedRun(documentText(stored), typed.text),
      keptRun: typedRun(
        documentTextWithUpdates(
          stored,
          rows.map((row) => Uint8Array.from(row.update))
        ),
        typed.text
      ),
    }));
    const beforeDelete = typed.pressed.filter((at) => at < deletedAt).length;
    const record = {
      beforeDelete,
      closes,
      keptRun,
      pressed: typed.pressed.length,
      readsAfter,
      readsBefore,
      rows: rows.length,
      shown: typed.shown,
      staleSocketsAfterRestore: (await staleSockets()).map(({ path, closed }) => ({
        closed,
        path,
      })),
      storedRun,
      typedAfterTheDeleteAndSaved: Math.max(0, keptRun - beforeDelete),
      trafficWhileDeleted,
    };
    console.log(`safe delete: earlier page keeps its rows: ${JSON.stringify(record)}`);
    test.info().annotations.push({ description: JSON.stringify(record), type: "what it typed" });
    expect(
      closes.filter((code) => code === 4409 || code === 4410),
      "no 4409 and no 4410 close"
    ).toEqual([]);
    expect(
      keptRun,
      "each character that reached the page's document is in a saved row or in doc_updates"
    ).toBeGreaterThanOrEqual(typed.shown);
    expect(keptRun, "the earlier page kept typing after the delete").toBeGreaterThan(beforeDelete);
    expect(
      storedRun,
      "doc_updates holds nothing that the page typed after the delete"
    ).toBeLessThanOrEqual(beforeDelete);

    await page.unroute(textRead);
    await pinContext(context, "a", "a");
    await page.reload();
    const line = page.getByRole("link", { name: "Unsent edits that could not be sent" });
    await expect(line).toBeVisible({ timeout: 30_000 });
    await line.click();
    const panel = keptEditsPanel(page);
    await expect(
      panel.getByRole("heading", { name: "Saved before this document's last delete" })
    ).toBeVisible();
    await expect(panel.getByTestId("kept-edit").first()).toBeVisible();
  } finally {
    await typist?.stop().catch(() => undefined);
    await context.close();
    await setDocumentDeleteFlag("a", "off");
  }
}

// SLOW(>=2s): try the stale socket with the actual earlier text response during the same events.
test("safe delete: earlier page keeps its rows: stale count-0 reconnect after restore stores no typing from after the delete", async ({
  browser,
}) => {
  await staleReconnectEarlierInput(browser);
});
