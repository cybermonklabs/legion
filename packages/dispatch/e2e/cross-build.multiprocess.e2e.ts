/** @stack real a page one build of Dispatch served talks to the other build's server, two processes
 *  behind the round-robin proxy. Each direction reads back its comment, answer and document edit,
 *  and the issue's Legion view receives a snapshot. */
import { readFileSync } from "node:fs";
<<<<<<< branch
import { resolve } from "node:path";
import { NO_ROUTE_RETRY_DELAYS_MS } from "@legion/contracts";
import { Y } from "@legion/proof-editor/sync-wire";
import type { LiveClientFrame, LiveServerFrame } from "../web/src/api/types";
||||||| below both
import { dirname, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";

import {
  NO_ROUTE_RETRY_DELAYS_MS,
  WEB_CAPABILITIES_PARAM,
  WEB_CAPABILITY_DOCUMENT_DELETE,
} from "@legion/contracts";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import { writeVarUint, writeVarUint8Array } from "lib0/encoding";

import { logFields } from "../scripts/dispatch-log-line";
import type { BlockSchema, LiveClientFrame, LiveServerFrame } from "../web/src/api/types";
import { schemaCreatable } from "../web/src/features/doc/schema-creatable";
=======
import { dirname, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";

import {
  DISPATCH_WEB_CAPABILITIES_HEADER,
  NO_ROUTE_RETRY_DELAYS_MS,
  WEB_CAPABILITIES_PARAM,
  WEB_CAPABILITY_DOCUMENT_DELETE,
} from "@legion/contracts";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import { writeVarUint, writeVarUint8Array } from "lib0/encoding";

import { logFields } from "../scripts/dispatch-log-line";
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import type { BlockSchema, LiveClientFrame, LiveServerFrame } from "../web/src/api/types";
import { schemaCreatable } from "../web/src/features/doc/schema-creatable";
>>>>>>> main
import { plannerMention, plannerSession, reviewerSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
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
import {
  builds,
  expectDocumentScope,
  failedRegion,
  letBuildAServeAlone,
  measuredLoad,
  predictDocumentScope,
  proxiedRequests,
  resetCrossBuild,
  schemaBuilds,
  seedAgent,
  socketsProxied,
  splitContext,
} from "./cross-build-test-helpers";
import { waitingOf } from "./dashboard-support";
import { connectedDot, documentEditor, documentTransport, typeAtEnd } from "./editor";
import { expectTimeout } from "./expect-timeout";
import {
  apiPinCookie,
  binaryB,
  type DispatchProcess,
  dispatchProcesses,
  entryChunkOf,
  pagePinCookie,
  pinnedTo,
  processPinCookie,
  webDistOf,
} from "./harness-processes";
import { withIssuePage } from "./issue-page-option";
<<<<<<< branch
import { type StoredEditRow, seedRows } from "./kept-edits";
||||||| below both
import { type SavedEditDocument, type StoredEditRow, seedRows } from "./kept-edits";
=======
import {
  keptEditsPanel,
  rowName,
  rowsStay,
  type SavedEditDocument,
  type StoredEditRow,
  seedRows,
  storedRows,
} from "./kept-edits";
>>>>>>> main
import {
  answerTo,
  type KeyedAnswer,
  keptEntry,
  keptWrites,
  pendingWrites,
  tabEntries,
  watchAnswers,
  watchWrites,
} from "./keyed-writes";
import { connect, isLiveSocketUrl, watchLiveSockets } from "./live-socket-watch";
<<<<<<< branch
import { restoreProcesses, startProcess, stopProcess } from "./process-control";
||||||| below both
import { processLogLines, restoreProcesses, startProcess, stopProcess } from "./process-control";
=======
import {
  processLogLines,
  restoreAfterTerminalCase,
  restoreProcesses,
  startProcess,
  stopProcess,
} from "./process-control";
>>>>>>> main
import { sql } from "./psql";
import { refuseLabelSave } from "./refused-label-write";
<<<<<<< branch
import type { ProxiedSocket } from "./round-robin-proxy";
import { pageWritable } from "./schema-admission";
import { restoreRetiredBuilds, retireTheStoppedBuild, sqlLiteral } from "./seed";
||||||| below both
import type { ProxiedRequest, ProxiedSocket } from "./round-robin-proxy";
import {
  deleteDocument,
  restoreDocument,
  seedUnknownIssueEvent,
  setSafeDeleteSwitches,
  storedHolds,
  storedText,
} from "./safe-delete";
import { liveWindowSeconds, restoreRetiredBuilds, retireTheStoppedBuild, sqlLiteral } from "./seed";
=======
import type { ProxiedRequest, ProxiedSocket, RefusedUpgradeRecord } from "./round-robin-proxy";
import {
  deleteDocument,
  documentText,
  newestVersionMarkdown,
  restoreDocument,
  seedUnknownIssueEvent,
  setSafeDeleteSwitches,
  storedHolds,
  storedText,
} from "./safe-delete";
import { liveWindowSeconds, restoreRetiredBuilds, retireTheStoppedBuild, sqlLiteral } from "./seed";
>>>>>>> main
import { navigateInApp } from "./sends";
import { tearDown } from "./teardown-errors";
import {
<<<<<<< branch
||||||| below both
  type Browser,
=======
  type APIResponse,
  type Browser,
>>>>>>> main
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type Request,
  test,
  type WebSocket,
} from "./test";
import { pairVerdict, readDist } from "./two-builds-pair";
import { signIn } from "./users";
<<<<<<< branch
import { authenticationOutcome, decodeFrame, watchDocumentSockets } from "./witness/doc-wire";
||||||| below both
import { decodeFrame } from "./witness/doc-wire";
import { frameOf, openRoomProbe, type RoomProbe } from "./witness/room-probe";
=======
import { decodeFrame } from "./witness/doc-wire";
import { frameOf, openRoomProbe, type RoomProbe } from "./witness/room-probe";
import { readStored } from "./witness/shadow";
>>>>>>> main
import { holdDocumentLock, type StoreGate } from "./witness/store-gate";

test.describe.configure({ timeout: 24_000 });
test.use({ actionTimeout: 15_000, navigationTimeout: 15_000 });

<<<<<<< branch
test.beforeEach(resetCrossBuild);
||||||| below both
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
=======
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
  try {
    await context.addCookies([
      { name: pagePinCookie, url: baseUrl, value: page },
      { name: apiPinCookie, url: baseUrl, value: api },
    ]);
    await signIn(context, "alice");
  } catch (error) {
    // The caller never gets this context to close: tearDown closes it and throws the failure.
    return await tearDown({ error }, [
      ["the close of a context that was not set up", () => context.close()],
    ]);
  }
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
>>>>>>> main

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

async function liveSocketsProxied(): Promise<ProxiedSocket[]> {
  return (await socketsProxied()).filter((socket) =>
    isLiveSocketUrl(new URL(socket.path, baseUrl))
  );
}

function noRetiredTabOfB(): string | undefined {
  const distA = webDistOf("a");
  const dist = webDistOf("b");
  return dist === distA || pairVerdict(readDist(distA), readDist(dist)).verdict === "one build"
    ? "one build: no tab of B is retired while A serves"
    : undefined;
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
    try {
      const page = await context.newPage();
      const live = watchLiveSocket(page);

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
            {
              message: `the document read from Dispatch ${reader} answers with the expected text`,
              timeout: expectTimeout,
            }
          )
          .toContain(writable ? edit : "Written before the edit.");
        if (!writable) {
          const { markdown } = await getIssueArtifactText(issue.key, "spec", { process: reader });
          expect(markdown).not.toContain(edit);
        }
      }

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
      const pendingAssets = new Set<Request>();
      page.on("request", (request) => {
        if (new URL(request.url()).pathname.startsWith("/assets/")) pendingAssets.add(request);
      });
      page.on("response", (response) => {
        pendingAssets.delete(response.request());
        const { pathname } = new URL(response.url());
        if (pathname.startsWith("/assets/")) assets.set(pathname, response.status());
      });
      await page.goto("/");
      const settings = page.getByRole("link", { exact: true, name: "Settings" });
      await expect(settings).toBeVisible();
      const entry = entryChunkOf(webDistOf(pageProcess));
      expect(assets.get(entry), "the original document loaded its own entry chunk").toBe(200);
      await context.addCookies([{ name: pagePinCookie, url: baseUrl, value: peer }]);
      const document = await page.evaluateHandle(() => window.document);
      await Promise.all([...pendingAssets].map((request) => request.response()));
      const alreadyLoaded = new Set(assets.keys());
      const previousRequests = await proxiedRequests();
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

async function documentTokenAnswers(
  page: Page,
  artifactId: string
): Promise<{ scope: string; elapsedMs: number }[]> {
  const answers: { scope: string; elapsedMs: number }[] = [];
  const sent = new Map<string, number>();
  const network = await page.context().newCDPSession(page);
  network.on("Network.webSocketFrameSent", ({ requestId, timestamp, response }) => {
    if (response.opcode !== 2) return;
    const frame = decodeFrame(Buffer.from(response.payloadData, "base64"));
    if (frame.kind === "auth" && frame.document === artifactId && frame.subtype === "token") {
      sent.set(requestId, timestamp);
    }
  });
  network.on("Network.webSocketFrameReceived", ({ requestId, timestamp, response }) => {
    const start = sent.get(requestId);
    if (start === undefined || response.opcode !== 2) return;
    const frame = decodeFrame(Buffer.from(response.payloadData, "base64"));
    if (frame.kind !== "auth" || frame.document !== artifactId || frame.subtype === "token") return;
    answers.push({
      elapsedMs: (timestamp - start) * 1000,
      scope: frame.subtype === "authenticated" ? frame.text : frame.subtype,
    });
    sent.delete(requestId);
  });
  await network.send("Network.enable");
  return answers;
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

  const resident = await splitContext(browser, "a", "a");
  let tab: BrowserContext | undefined;
  let gate: StoreGate | undefined;
  try {
    await letBuildAServeAlone();
    const prediction = await predictDocumentScope("a", "a", document, ["a"]);
    expect(prediction.scope, `the lock probe needs a writable page for ${prediction.inputs}`).toBe(
      "read-write"
    );
    tab = await splitContext(browser, "a", "a");
    const residentPage = await resident.newPage();
    const residentAnswers = await documentTokenAnswers(residentPage, artifactId);
    await residentPage.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(residentPage)).toContainText("Written before the lock.");
    await expect(connectedDot(residentPage)).toHaveText("connected");
    await expect
      .poll(
        () => residentAnswers.map(({ scope }) => scope),
        `the resident socket authenticates writable: ${prediction.inputs}`
      )
      .toEqual(["read-write"]);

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
    const tokenAnswers = await documentTokenAnswers(page, artifactId);
    const docSockets: { opened: number; closed?: number }[] = [];
    page.on("websocket", (socket) => {
      if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
      const record: { opened: number; closed?: number } = { opened: Date.now() };
      docSockets.push(record);
      socket.on("close", () => {
        record.closed = Date.now();
      });
    });

    const held = await holdDocumentLock(artifactId, Date.now() + 20_000);
    gate = held;
    try {
      await page.goto(`/issues/${issue.key}/spec`);
      await expect
        .poll(
          () => tokenAnswers.map(({ scope }) => scope),
          `the held-lock socket authenticates writable: ${prediction.inputs}`
        )
        .toEqual(["read-write"]);
      for (const { elapsedMs, scope } of tokenAnswers) {
        console.log(`held-lock authentication reply: ${JSON.stringify({ elapsedMs, scope })}`);
        expect(
          elapsedMs,
          "the token answer arrives in under 100 ms with the lock held"
        ).toBeLessThan(100);
      }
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
      const socket = docSockets[0];
      if (socket === undefined) {
        throw new Error("UNKNOWN: the tab opened no document socket while the lock was held");
      }
      const socketWatchMs = 6_000;
      await page.waitForTimeout(
        Math.min(socketWatchMs, Math.max(0, socket.opened + socketWatchMs - Date.now()))
      );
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
        timeout: expectTimeout,
      })
      .toBe(true);
    await expect
      .poll(async () => (await getIssueArtifactText(issue.key, "spec", onA)).markdown, {
        message: "the visible saved row's text in the stored document",
        timeout: expectTimeout,
      })
      .toContain("A visible saved row.");
  } finally {
    await gate?.close();
    await tab?.close();
    await resident.close();
    await restoreProcesses();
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
      page.on("framenavigated", (frame) => {
        if (reloading && frame === page.mainFrame()) down = false;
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

const bodyReadMs =
  NO_ROUTE_RETRY_DELAYS_MS.reduce((total, wait) => total + wait, 0) * 1.25 + expectTimeout;

function commentCard(page: Page, id: string): Locator {
  return page.locator(`[data-turn="comment:${id}"]`);
}

async function storedBodies(id: string) {
  const [a, b] = await Promise.all(
    dispatchProcesses.map(async (process) => (await getComment(id, { process })).comment.body)
  );
  return { a, b };
}

function watchBodySaves(page: Page, path: string): unknown[] {
  const saves: unknown[] = [];
  page.on("request", (request) => {
    if (request.method() === "PUT" && new URL(request.url()).pathname === path) {
      saves.push(request.postDataJSON());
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

const noBodySaveTakeUp =
  binaryB === undefined
    ? "one build: Dispatch B runs this tree (DISPATCH_E2E_BINARY_B is unset), so no page of a " +
      "previous build takes up the save in row (e)"
    : undefined;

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
        (saves[0] as { blocks?: { id: string }[] } | undefined)?.blocks?.map(({ id }) => id),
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

// SLOW(>=2s): a Conversation page load, and a send that waits for its parties' states, which a B
// If this test fails because it is brittle, delete it.
test(`a page of ${builds.a} sends a comment naming a session and a role against the server of ${builds.b}`, async ({
  browser,
}) => {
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

<<<<<<< branch
||||||| below both
const savedEditText = "Written before the edits.";

async function savedEditDocument(title: string, name: string): Promise<SavedEditDocument> {
  const onA = { process: "a" } as const;
  await createProject({ key: "XB", name: "Cross build" }, onA);
  const issue = await createIssue({ project: "XB", title }, onA);
  const { artifact } = await createIssueArtifact(
    issue.key,
    { content: `# ${name}\n\n${savedEditText}\n`, name },
    onA
  );
  return {
    id: artifact.id,
    path: `/issues/${issue.key}/artifacts/${artifact.slug}`,
    shows: savedEditText,
  };
}

=======
const savedEditText = "Written before the edits.";

async function savedEditDocument(
  title: string,
  name: string,
  project = "XB"
): Promise<SavedEditDocument> {
  const onA = { process: "a" } as const;
  await createProject({ key: project, name: "Cross build" }, onA);
  const issue = await createIssue({ project, title }, onA);
  const { artifact } = await createIssueArtifact(
    issue.key,
    { content: `# ${name}\n\n${savedEditText}\n`, name },
    onA
  );
  return {
    id: artifact.id,
    path: `/issues/${issue.key}/artifacts/${artifact.slug}`,
    shows: savedEditText,
  };
}

>>>>>>> main
const noRollbackBuild =
  binaryB === undefined
    ? "one build: Dispatch B runs this tree (DISPATCH_E2E_BINARY_B is unset), so no rollback " +
      "puts a page of another build in front of this tree's data"
    : undefined;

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
<<<<<<< branch
||||||| below both

const crossProcessHeldMs = 8_000;

const crossProcessReleasedMs = 30_000;

const storeProbeBuildSuffix = binaryB === undefined ? sameBuildStoreSuffix : "";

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

interface StoreProbeDocument {
  readonly id: string;
  readonly since: number;
}

async function crossProcessDocument(title: string): Promise<StoreProbeDocument> {
  const onA = { process: "a" } as const;
  await createProject({ key: "XP", name: "Cross process" }, onA);
  const issue = await createIssue({ project: "XP", title }, onA);
  const content = `# ${title}\n\nWritten before the edit.\n`;
  const { artifact } = await createIssueArtifact(issue.key, { content, name: title }, onA);
  const { markdown } = await getIssueArtifactText(issue.key, artifact.slug, onA);
  expect(markdown.trimEnd(), "the stored fixture contains a heading and plain text").toBe(
    content.trimEnd()
  );
  return { id: artifact.id, since: 1 };
}

function schemaNumbers(
  schema: BlockSchema,
  source: string
): { version: number; creatable: number } {
  const creatable = schemaCreatable(schema);
  if (
    !Number.isSafeInteger(schema.version) ||
    !Number.isSafeInteger(creatable) ||
    creatable < 1 ||
    creatable > schema.version
  ) {
    throw new Error(`${source} declares invalid schema numbers ${schema.version}/${creatable}`);
  }
  return { version: schema.version, creatable };
}

type StoreProbeSchemas = Record<DispatchProcess, { version: number; creatable: number }>;

async function readStoreProbeSchemas(): Promise<StoreProbeSchemas> {
  const entries = dispatchProcesses.map((process) => entryChunkOf(webDistOf(process))).sort();
  await expect
    .poll(async () => (await liveDashboardProcesses()).map(({ entry }) => entry).sort(), {
      message: "the live fleet consists of Dispatch A and B",
    })
    .toEqual(entries);
  async function read(process: DispatchProcess) {
    const response = await fetch(new URL("/api/v1/schema/blocks", baseUrl), {
      headers: pinnedTo(process),
    });
    expect(response.status, `${builds[process]} reports its installed schema`).toBe(200);
    const attribution = JSON.parse(response.headers.get(responseAttributionHeader) ?? "{}") as {
      process?: DispatchProcess;
    };
    expect(attribution.process, `schema response pinned to ${builds[process]}`).toBe(process);
    const installed = schemaNumbers((await response.json()) as BlockSchema, builds[process]);
    expect(installed, `${builds[process]} serves its build's schema`).toEqual(
      schemaNumbers(manifestOf(process), builds[process])
    );
    return installed;
  }
  const [a, b] = await Promise.all([read("a"), read("b")]);
  return { a, b };
}

async function syncedProbe(
  browser: Browser,
  target: DispatchProcess,
  document: StoreProbeDocument,
  installed: StoreProbeSchemas,
  query: Readonly<Record<string, string>> = {}
): Promise<RoomProbe & { expectedScope: "read-write" | "readonly" }> {
  const name = `the raw socket on ${target}${query[WEB_CAPABILITIES_PARAM] === undefined ? "" : " with the capability"}`;
  let expectedScope: "read-write" | "readonly" | undefined;
  const probe = await openRoomProbe(browser, target, document.id, "alice", query, async () => {
    const live = await liveDashboardProcesses();
    const expected = dispatchProcesses.map((process) => ({
      entry: entryChunkOf(webDistOf(process)),
      ...installed[process],
    }));
    const [livePairs, expectedPairs] = [live, expected].map((rows) =>
      rows.map(({ entry, version, creatable }) => `${entry} ${version}/${creatable}`).sort()
    );
    const page = schemaNumbers(manifestOf(target), `${builds[target]}'s raw probe`);
    const serving = installed[target];
    const fleet = [serving, ...live];
    const highestCreatable = Math.max(...fleet.map(({ creatable }) => creatable));
    expectedScope =
      fleet.every(({ version }) => version >= page.creatable) &&
      page.creatable <= highestCreatable &&
      page.version >= highestCreatable &&
      page.version >= document.since
        ? "read-write"
        : "readonly";
    console.log(
      `store probe schema admission: ${JSON.stringify({
        documentSince: document.since,
        expected: expectedScope,
        installed,
        live,
        page,
        phase: name,
        serving,
      })}`
    );
    expect(livePairs, `the live registry before ${name}`).toEqual(expectedPairs);
  });
  try {
    await expect
      .poll(() => probe.synced() || probe.failure() !== undefined || probe.closes.length > 0, {
        message: `${name} authenticated and took the room's state`,
        timeout: 30_000,
      })
      .toBe(true);
    const scope = probe.scope();
    console.log(`store probe scope: ${JSON.stringify({ phase: name, observed: scope })}`);
    expect(probe.failure(), name).toBeUndefined();
    expect(probe.closes, name).toEqual([]);
    if (expectedScope === undefined) throw new Error(`${name} has no recorded admission inputs`);
    expect(scope, name).toBe(expectedScope);
    return { ...probe, expectedScope };
  } catch (error) {
    await probe.close();
    throw error;
  }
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

async function sendUpdate(
  probe: RoomProbe,
  artifactId: string,
  update: Uint8Array,
  step: "update" | "step2" = "update"
): Promise<void> {
  const frame = frameOf(artifactId, MessageType.Sync, (encoder) => {
    writeVarUint(encoder, step === "update" ? 2 : 1);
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

async function expectReadOnlyUpdateRefused(
  id: string,
  update: Uint8Array,
  gate: StoreGate,
  sender: RoomProbe,
  witnesses: Readonly<Record<string, RoomProbe>>
): Promise<void> {
  await expect
    .poll(() => receiptsOf(sender), {
      message: "the read-only socket refuses the update while the document lock is held",
    })
    .toEqual([false]);
  await gate.commit();
  const empty = new Y.Doc();
  try {
    await sendUpdate(sender, id, Y.encodeStateAsUpdate(empty), "step2");
  } finally {
    empty.destroy();
  }
  await expect
    .poll(() => receiptsOf(sender), {
      message: "the negative update receipt is followed by the empty SyncStep2 receipt",
    })
    .toEqual([false, true]);

  const sockets = { sender, ...witnesses };
  const take = () => crossProcessSample(id, update, sockets, { sender });
  const samples = await sampleUntil(Date.now() + crossProcessHeldMs, take);
  expect(samples.length, "samples after the refusal and the empty SyncStep2").toBeGreaterThan(5);
  expect(
    samples.filter(
      ({ stored, holds, receipts }) =>
        stored ||
        Object.values(holds).some(Boolean) ||
        receipts.sender?.length !== 2 ||
        receipts.sender[0] !== false ||
        receipts.sender[1] !== true
    ),
    "the rejected update stays out of the store and every socket after the lock is released"
  ).toEqual([]);
  for (const [name, socket] of Object.entries(sockets)) {
    expect(socket.closes, `${name} stays connected during the observation`).toEqual([]);
    expect(socket.failure(), `${name} has no socket error during the observation`).toBeUndefined();
  }
  console.log(
    `safe delete: read-only update: ${JSON.stringify({
      process: sender.process,
      receipts: receiptsOf(sender),
      samples: samples.length,
    })}`
  );
}

async function closeStoreProbes(gate: StoreGate | undefined, opened: readonly RoomProbe[]) {
  let gateFailure: { error: unknown } | undefined;
  try {
    await gate?.close();
  } catch (error) {
    gateFailure = { error };
  }
  const closes = await Promise.allSettled(opened.map((probe) => probe.close()));
  const failures = closes.flatMap((result) =>
    result.status === "rejected" ? [result.reason] : []
  );
  if (failures.length > 0) {
    throw new AggregateError(
      gateFailure === undefined ? failures : [gateFailure.error, ...failures],
      "closing the raw store probes"
    );
  }
  if (gateFailure !== undefined) throw gateFailure.error;
}

// SLOW(>=2s): four raw sockets, the document's lock held for crossProcessHeldMs, then the wait
test(`safe delete: store across processes: held append: no socket on B receives E before doc_updates holds E${storeProbeBuildSuffix}`, async ({
  browser,
}) => {
  await setSafeDeleteSwitches("b", {});
  const document = await crossProcessDocument("Held append");
  const { id } = document;
  const installed = await readStoreProbeSchemas();
  const opened: RoomProbe[] = [];
  let gate: StoreGate | undefined;
  try {
    const writer = await syncedProbe(browser, "a", document, installed, capableSocket);
    opened.push(writer);
    const capableOnB = await syncedProbe(browser, "b", document, installed, capableSocket);
    opened.push(capableOnB);
    const earlierOnB = await syncedProbe(browser, "b", document, installed);
    opened.push(earlierOnB);
    const edit = paragraphEdit(writer.state(), `Edit E ${randomUUID()}`);
    expect(await storedHolds(id, edit), "doc_updates before E is sent").toBe(false);
    gate = await holdDocumentLock(id, Date.now() + 60_000);
    const sentAt = Date.now();
    await sendUpdate(writer, id, edit);
    const freshOnB = await syncedProbe(browser, "b", document, installed, capableSocket);
    opened.push(freshOnB);
    if (writer.expectedScope === "readonly") {
      await expectReadOnlyUpdateRefused(id, edit, gate, writer, {
        capableOnB,
        earlierOnB,
        freshOnB,
      });
      return;
    }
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
    console.log(
      `safe delete: held append: ${JSON.stringify({ firstOnB, held, letGo, released, releasedAt, roomOfBHeldE, sentAt, writer: receiptsOf(writer) })}`
    );
  } finally {
    await closeStoreProbes(gate, opened);
  }
});

const receiptTest = test.extend<{ delayedSettlementOnB: undefined }>({
  delayedSettlementOnB: [
    async ({ freshDatabase: _resetFirst }, use, testInfo) => {
      const settleDelayMs = testInfo.timeout === 0 ? 60 * 60_000 : 2 * testInfo.timeout;
      try {
        await startProcess("b", { settleDelayMs });
        await use(undefined);
      } finally {
        await restoreProcesses();
      }
    },
    { timeout: 60_000 },
  ],
});

// SLOW(>=2s): restarts and restores B, opens four raw sockets, and holds the document lock for crossProcessHeldMs.
receiptTest(
  `safe delete: store across processes: receipt on B: a socket on B gets no receipt for its edit before doc_updates holds it, and none of 1 when B's append fails${storeProbeBuildSuffix}`,
  async ({ browser, delayedSettlementOnB: _delayedSettlementOnB }) => {
    const opened: RoomProbe[] = [];
    let gate: StoreGate | undefined;
    try {
      const document = await crossProcessDocument("Receipt on B");
      const { id } = document;
      const installed = await readStoreProbeSchemas();
      const replayer = await syncedProbe(browser, "b", document, installed, capableSocket);
      opened.push(replayer);
      const capableOnB = await syncedProbe(browser, "b", document, installed, capableSocket);
      opened.push(capableOnB);
      const earlierOnB = await syncedProbe(browser, "b", document, installed);
      opened.push(earlierOnB);
      const others = { capableOnB, earlierOnB };
      const names = Object.keys(others);
      const edit = paragraphEdit(replayer.state(), `Edit G ${randomUUID()}`);
      gate = await holdDocumentLock(id, Date.now() + 60_000);
      const sentAt = Date.now();
      await sendUpdate(replayer, id, edit);
      if (replayer.expectedScope === "readonly") {
        await expectReadOnlyUpdateRefused(id, edit, gate, replayer, others);
        return;
      }
      const take = () => crossProcessSample(id, edit, others, { replayer });
      const held = await sampleUntil(sentAt + crossProcessHeldMs, take);
      const letGo = Date.now();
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
      const timedReceipts = () =>
        replayer.received.flatMap(({ at, bytes }) => {
          const frame = decodeFrame(bytes);
          return frame.kind === "sync-status" ? [{ at, applied: frame.applied }] : [];
        });
      await expect
        .poll(() => timedReceipts().map(({ applied }) => applied), {
          message: "Chromium captured the socket's positive update receipt",
        })
        .toEqual([true]);
      const [receipt] = timedReceipts();
      expect(
        receipt?.at,
        "the first SyncStatus arrived after release began"
      ).toBeGreaterThanOrEqual(letGo);
      console.log(
        `safe delete: receipt on B: ${JSON.stringify({ held, letGo, receipt, released, releasedAt, sentAt })}`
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

      const answeredBefore = receiptsOf(replayer).length;
      const failed = paragraphEdit(replayer.state(), `Edit H ${randomUUID()}`);
      await setSafeDeleteSwitches("b", { fail_next_append: id });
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
      console.log(
        `safe delete: append failed on B: ${JSON.stringify({
          closes: Object.fromEntries(
            Object.entries({ replayer, ...others }).map(([name, probe]) => [
              name,
              probe.closes.map(({ code }) => code),
            ])
          ),
          receipts: receiptsOf(replayer).slice(answeredBefore),
        })}`
      );

      const retry = await syncedProbe(browser, "b", document, installed, capableSocket);
      opened.push(retry);
      await sendUpdate(retry, id, failed);
      await expect
        .poll(() => receiptsOf(retry), {
          message: "the fresh socket's receipt for its replay of H",
        })
        .toEqual([true]);
      expect(await storedHolds(id, failed), "doc_updates holds H after the replay's receipt").toBe(
        true
      );
    } finally {
      await closeStoreProbes(gate, opened);
    }
  }
);

function editBatch(text: string, count: number): Record<string, unknown> {
  return {
    delete_count: count,
    ops: [{ find: savedEditText, op: "replace", with: `${savedEditText} ${text}` }],
    summary: "A queued edit",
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

// SLOW(>=2s): stop and restore the second server and wait for both count-1 writes to be stored.
testWithAAlone(
  `safe delete: flag and capability: other callers: a page of ${builds.a} and a request with no page build store what they write to a restored document at count 1, and are refused DOCUMENT_DELETED_SINCE_READ at count 0`,
  async ({ browserWithAAlone: { admission, browser } }) => {
    const document = await savedEditDocument("A restored document", "Restored notes");
    const editsPath = `/api/v1/artifacts/${document.id}/edits`;
    await deleteDocument({ process: "a" }, document.id);
    await restoreDocument({ process: "a" }, document.id);
    const written = {
      pageAt0: `Page at count 0 ${randomUUID()}`,
      pageAt1: `Page at count 1 ${randomUUID().slice(0, 8)}`,
      requestAt0: `Request at count 0 ${randomUUID()}`,
      requestAt1: `Request at count 1 ${randomUUID()}`,
    };
    const context = await splitContext(browser, "a", "a");
    try {
      const page = await context.newPage();
      const pageEdits = await watchRoutedAnswers(page, "POST", editsPath);
      const held = await outage(page, `**${editsPath}`, "POST");
      const key = await seedQueuedWrite(page, editsPath, editBatch(written.pageAt0, 0));
      const tokenAnswers = await documentTokenAnswers(page, document.id);
      await page.goto(document.path);
      await expect(documentEditor(page)).toContainText(document.shows);
      await expect(connectedDot(page)).toHaveText("connected");
      await expect
        .poll(
          () => tokenAnswers.map(({ scope }) => scope),
          `A's page socket authenticates writable: ${admission}`
        )
        .toEqual(["read-write"]);
      await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
      await typeAtEnd(page, written.pageAt1);
      await expect
        .poll(() => storedText(document.id), {
          message: `doc_updates holds what ${builds.a}'s page typed at count 1`,
          timeout: 30_000,
        })
        .toContain(written.pageAt1);
      held.end();
      await expect
        .poll(() => answered(pageEdits), {
          message: `${builds.a}'s queued edit made at count 0`,
          timeout: 60_000,
        })
        .toContain("409 DOCUMENT_DELETED_SINCE_READ");
      expect((await keptWriteOf(page, key))?.state.status, "the page keeps its refused edit").toBe(
        "refused"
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
      expect(requested, "the request with no page build at count 1, then at count 0").toEqual([
        "200 (no code)",
        "409 DOCUMENT_DELETED_SINCE_READ",
      ]);
      const stored = await storedText(document.id);
      expect(stored, "doc_updates holds the request's edit at count 1").toContain(
        written.requestAt1
      );
      expect(stored, "doc_updates holds the page's edit at count 0").not.toContain(written.pageAt0);
      expect(stored, "doc_updates holds the request's edit at count 0").not.toContain(
        written.requestAt0
      );
    } finally {
      await context.close();
    }
  }
);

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
=======

const crossProcessHeldMs = 8_000;

const crossProcessReleasedMs = 30_000;

const storeProbeBuildSuffix = binaryB === undefined ? sameBuildStoreSuffix : "";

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

interface StoreProbeDocument {
  readonly id: string;
  readonly since: number;
}

async function crossProcessDocument(title: string): Promise<StoreProbeDocument> {
  const onA = { process: "a" } as const;
  await createProject({ key: "XP", name: "Cross process" }, onA);
  const issue = await createIssue({ project: "XP", title }, onA);
  const content = `# ${title}\n\nWritten before the edit.\n`;
  const { artifact } = await createIssueArtifact(issue.key, { content, name: title }, onA);
  const { markdown } = await getIssueArtifactText(issue.key, artifact.slug, onA);
  expect(markdown.trimEnd(), "the stored fixture contains a heading and plain text").toBe(
    content.trimEnd()
  );
  return { id: artifact.id, since: 1 };
}

function schemaNumbers(
  schema: BlockSchema,
  source: string
): { version: number; creatable: number } {
  const creatable = schemaCreatable(schema);
  if (
    !Number.isSafeInteger(schema.version) ||
    !Number.isSafeInteger(creatable) ||
    creatable < 1 ||
    creatable > schema.version
  ) {
    throw new Error(`${source} declares invalid schema numbers ${schema.version}/${creatable}`);
  }
  return { version: schema.version, creatable };
}

type StoreProbeSchemas = Record<DispatchProcess, { version: number; creatable: number }>;

async function readStoreProbeSchemas(): Promise<StoreProbeSchemas> {
  const entries = dispatchProcesses.map((process) => entryChunkOf(webDistOf(process))).sort();
  await expect
    .poll(async () => (await liveDashboardProcesses()).map(({ entry }) => entry).sort(), {
      message: "the live fleet consists of Dispatch A and B",
    })
    .toEqual(entries);
  async function read(process: DispatchProcess) {
    const response = await fetch(new URL("/api/v2/block-schema", baseUrl), {
      headers: pinnedTo(process),
    });
    expect(response.status, `${builds[process]} reports its installed schema`).toBe(200);
    const attribution = JSON.parse(response.headers.get(responseAttributionHeader) ?? "{}") as {
      process?: DispatchProcess;
    };
    expect(attribution.process, `schema response pinned to ${builds[process]}`).toBe(process);
    const installed = schemaNumbers((await response.json()) as BlockSchema, builds[process]);
    expect(installed, `${builds[process]} serves its build's schema`).toEqual(
      schemaNumbers(manifestOf(process), builds[process])
    );
    return installed;
  }
  const [a, b] = await Promise.all([read("a"), read("b")]);
  return { a, b };
}

async function syncedProbe(
  browser: Browser,
  target: DispatchProcess,
  document: StoreProbeDocument,
  installed: StoreProbeSchemas,
  query: Readonly<Record<string, string>> = {}
): Promise<RoomProbe & { expectedScope: "read-write" | "readonly" }> {
  const name = `the raw socket on ${target}${query[WEB_CAPABILITIES_PARAM] === undefined ? "" : " with the capability"}`;
  let expectedScope: "read-write" | "readonly" | undefined;
  const probe = await openRoomProbe(browser, target, document.id, "alice", query, async () => {
    const live = await liveDashboardProcesses();
    const expected = dispatchProcesses.map((process) => ({
      entry: entryChunkOf(webDistOf(process)),
      ...installed[process],
    }));
    const [livePairs, expectedPairs] = [live, expected].map((rows) =>
      rows.map(({ entry, version, creatable }) => `${entry} ${version}/${creatable}`).sort()
    );
    const page = schemaNumbers(manifestOf(target), `${builds[target]}'s raw probe`);
    const serving = installed[target];
    const fleet = [serving, ...live];
    const highestCreatable = Math.max(...fleet.map(({ creatable }) => creatable));
    expectedScope =
      fleet.every(({ version }) => version >= page.creatable) &&
      page.creatable <= highestCreatable &&
      page.version >= highestCreatable &&
      page.version >= document.since
        ? "read-write"
        : "readonly";
    console.log(
      `store probe schema admission: ${JSON.stringify({
        documentSince: document.since,
        expected: expectedScope,
        installed,
        live,
        page,
        phase: name,
        serving,
      })}`
    );
    expect(livePairs, `the live registry before ${name}`).toEqual(expectedPairs);
  });
  try {
    await expect
      .poll(() => probe.synced() || probe.failure() !== undefined || probe.closes.length > 0, {
        message: `${name} authenticated and took the room's state`,
        timeout: 30_000,
      })
      .toBe(true);
    const scope = probe.scope();
    console.log(`store probe scope: ${JSON.stringify({ phase: name, observed: scope })}`);
    expect(probe.failure(), name).toBeUndefined();
    expect(probe.closes, name).toEqual([]);
    if (expectedScope === undefined) throw new Error(`${name} has no recorded admission inputs`);
    expect(scope, name).toBe(expectedScope);
    return { ...probe, expectedScope };
  } catch (error) {
    await probe.close();
    throw error;
  }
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

async function sendUpdate(
  probe: RoomProbe,
  artifactId: string,
  update: Uint8Array,
  step: "update" | "step2" = "update"
): Promise<void> {
  const frame = frameOf(artifactId, MessageType.Sync, (encoder) => {
    writeVarUint(encoder, step === "update" ? 2 : 1);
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

async function expectReadOnlyUpdateRefused(
  id: string,
  update: Uint8Array,
  gate: StoreGate,
  sender: RoomProbe,
  witnesses: Readonly<Record<string, RoomProbe>>
): Promise<void> {
  await expect
    .poll(() => receiptsOf(sender), {
      message: "the read-only socket refuses the update while the document lock is held",
    })
    .toEqual([false]);
  await gate.commit();
  const empty = new Y.Doc();
  try {
    await sendUpdate(sender, id, Y.encodeStateAsUpdate(empty), "step2");
  } finally {
    empty.destroy();
  }
  await expect
    .poll(() => receiptsOf(sender), {
      message: "the negative update receipt is followed by the empty SyncStep2 receipt",
    })
    .toEqual([false, true]);

  const sockets = { sender, ...witnesses };
  const take = () => crossProcessSample(id, update, sockets, { sender });
  const samples = await sampleUntil(Date.now() + crossProcessHeldMs, take);
  expect(samples.length, "samples after the refusal and the empty SyncStep2").toBeGreaterThan(5);
  expect(
    samples.filter(
      ({ stored, holds, receipts }) =>
        stored ||
        Object.values(holds).some(Boolean) ||
        receipts.sender?.length !== 2 ||
        receipts.sender[0] !== false ||
        receipts.sender[1] !== true
    ),
    "the rejected update stays out of the store and every socket after the lock is released"
  ).toEqual([]);
  for (const [name, socket] of Object.entries(sockets)) {
    expect(socket.closes, `${name} stays connected during the observation`).toEqual([]);
    expect(socket.failure(), `${name} has no socket error during the observation`).toBeUndefined();
  }
  console.log(
    `safe delete: read-only update: ${JSON.stringify({
      process: sender.process,
      receipts: receiptsOf(sender),
      samples: samples.length,
    })}`
  );
}

async function closeStoreProbes(gate: StoreGate | undefined, opened: readonly RoomProbe[]) {
  let gateFailure: { error: unknown } | undefined;
  try {
    await gate?.close();
  } catch (error) {
    gateFailure = { error };
  }
  const closes = await Promise.allSettled(opened.map((probe) => probe.close()));
  const failures = closes.flatMap((result) =>
    result.status === "rejected" ? [result.reason] : []
  );
  if (failures.length > 0) {
    throw new AggregateError(
      gateFailure === undefined ? failures : [gateFailure.error, ...failures],
      "closing the raw store probes"
    );
  }
  if (gateFailure !== undefined) throw gateFailure.error;
}

// SLOW(>=2s): four raw sockets, the document's lock held for crossProcessHeldMs, then the wait
test(`safe delete: store across processes: held append: no socket on B receives E before doc_updates holds E${storeProbeBuildSuffix}`, async ({
  browser,
}) => {
  await setSafeDeleteSwitches("b", {});
  const document = await crossProcessDocument("Held append");
  const { id } = document;
  const installed = await readStoreProbeSchemas();
  const opened: RoomProbe[] = [];
  let gate: StoreGate | undefined;
  try {
    const writer = await syncedProbe(browser, "a", document, installed, capableSocket);
    opened.push(writer);
    const capableOnB = await syncedProbe(browser, "b", document, installed, capableSocket);
    opened.push(capableOnB);
    const earlierOnB = await syncedProbe(browser, "b", document, installed);
    opened.push(earlierOnB);
    const edit = paragraphEdit(writer.state(), `Edit E ${randomUUID()}`);
    expect(await storedHolds(id, edit), "doc_updates before E is sent").toBe(false);
    gate = await holdDocumentLock(id, Date.now() + 60_000);
    const sentAt = Date.now();
    await sendUpdate(writer, id, edit);
    const freshOnB = await syncedProbe(browser, "b", document, installed, capableSocket);
    opened.push(freshOnB);
    if (writer.expectedScope === "readonly") {
      await expectReadOnlyUpdateRefused(id, edit, gate, writer, {
        capableOnB,
        earlierOnB,
        freshOnB,
      });
      return;
    }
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
    console.log(
      `safe delete: held append: ${JSON.stringify({ firstOnB, held, letGo, released, releasedAt, roomOfBHeldE, sentAt, writer: receiptsOf(writer) })}`
    );
  } finally {
    await closeStoreProbes(gate, opened);
  }
});

const receiptTest = test.extend<{ delayedSettlementOnB: undefined }>({
  delayedSettlementOnB: [
    async ({ freshDatabase: _resetFirst }, use, testInfo) => {
      const settleDelayMs = testInfo.timeout === 0 ? 60 * 60_000 : 2 * testInfo.timeout;
      try {
        await startProcess("b", { settleDelayMs });
        await use(undefined);
      } finally {
        await restoreProcesses();
      }
    },
    { timeout: 60_000 },
  ],
});

// SLOW(>=2s): restarts and restores B, opens four raw sockets, and holds the document lock for crossProcessHeldMs.
receiptTest(
  `safe delete: store across processes: receipt on B: a socket on B gets no receipt for its edit before doc_updates holds it, and none of 1 when B's append fails${storeProbeBuildSuffix}`,
  async ({ browser, delayedSettlementOnB: _delayedSettlementOnB }) => {
    const opened: RoomProbe[] = [];
    let gate: StoreGate | undefined;
    try {
      const document = await crossProcessDocument("Receipt on B");
      const { id } = document;
      const installed = await readStoreProbeSchemas();
      const replayer = await syncedProbe(browser, "b", document, installed, capableSocket);
      opened.push(replayer);
      const capableOnB = await syncedProbe(browser, "b", document, installed, capableSocket);
      opened.push(capableOnB);
      const earlierOnB = await syncedProbe(browser, "b", document, installed);
      opened.push(earlierOnB);
      const others = { capableOnB, earlierOnB };
      const names = Object.keys(others);
      const edit = paragraphEdit(replayer.state(), `Edit G ${randomUUID()}`);
      gate = await holdDocumentLock(id, Date.now() + 60_000);
      const sentAt = Date.now();
      await sendUpdate(replayer, id, edit);
      if (replayer.expectedScope === "readonly") {
        await expectReadOnlyUpdateRefused(id, edit, gate, replayer, others);
        return;
      }
      const take = () => crossProcessSample(id, edit, others, { replayer });
      const held = await sampleUntil(sentAt + crossProcessHeldMs, take);
      const letGo = Date.now();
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
      const timedReceipts = () =>
        replayer.received.flatMap(({ at, bytes }) => {
          const frame = decodeFrame(bytes);
          return frame.kind === "sync-status" ? [{ at, applied: frame.applied }] : [];
        });
      await expect
        .poll(() => timedReceipts().map(({ applied }) => applied), {
          message: "Chromium captured the socket's positive update receipt",
        })
        .toEqual([true]);
      const [receipt] = timedReceipts();
      expect(
        receipt?.at,
        "the first SyncStatus arrived after release began"
      ).toBeGreaterThanOrEqual(letGo);
      console.log(
        `safe delete: receipt on B: ${JSON.stringify({ held, letGo, receipt, released, releasedAt, sentAt })}`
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

      const answeredBefore = receiptsOf(replayer).length;
      const failed = paragraphEdit(replayer.state(), `Edit H ${randomUUID()}`);
      await setSafeDeleteSwitches("b", { fail_next_append: id });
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
      console.log(
        `safe delete: append failed on B: ${JSON.stringify({
          closes: Object.fromEntries(
            Object.entries({ replayer, ...others }).map(([name, probe]) => [
              name,
              probe.closes.map(({ code }) => code),
            ])
          ),
          receipts: receiptsOf(replayer).slice(answeredBefore),
        })}`
      );

      const retry = await syncedProbe(browser, "b", document, installed, capableSocket);
      opened.push(retry);
      await sendUpdate(retry, id, failed);
      await expect
        .poll(() => receiptsOf(retry), {
          message: "the fresh socket's receipt for its replay of H",
        })
        .toEqual([true]);
      expect(await storedHolds(id, failed), "doc_updates holds H after the replay's receipt").toBe(
        true
      );
    } finally {
      await closeStoreProbes(gate, opened);
    }
  }
);

function editBatch(text: string, count: number | undefined): Record<string, unknown> {
  return {
    ...(count === undefined ? {} : { delete_count: count }),
    ops: [{ find: savedEditText, op: "replace", with: `${savedEditText} ${text}` }],
    summary: "A queued edit",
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

// SLOW(>=2s): stop and restore the second server and wait for both count-1 writes to be stored.
testWithAAlone(
  `safe delete: flag and capability: other callers: a page of ${builds.a} and a request with no page build store what they write to a restored document at count 1, and are refused DOCUMENT_DELETED_SINCE_READ at count 0`,
  async ({ browserWithAAlone: { admission, browser } }) => {
    const document = await savedEditDocument("A restored document", "Restored notes");
    const editsPath = `/api/v1/artifacts/${document.id}/edits`;
    await deleteDocument({ process: "a" }, document.id);
    await restoreDocument({ process: "a" }, document.id);
    const written = {
      pageAt0: `Page at count 0 ${randomUUID()}`,
      pageAt1: `Page at count 1 ${randomUUID().slice(0, 8)}`,
      requestAt0: `Request at count 0 ${randomUUID()}`,
      requestAt1: `Request at count 1 ${randomUUID()}`,
    };
    const context = await splitContext(browser, "a", "a");
    try {
      const page = await context.newPage();
      const pageEdits = await watchRoutedAnswers(page, "POST", editsPath);
      const held = await outage(page, `**${editsPath}`, "POST");
      const key = await seedQueuedWrite(page, editsPath, editBatch(written.pageAt0, 0));
      const tokenAnswers = await documentTokenAnswers(page, document.id);
      await page.goto(document.path);
      await expect(documentEditor(page)).toContainText(document.shows);
      await expect(connectedDot(page)).toHaveText("connected");
      await expect
        .poll(
          () => tokenAnswers.map(({ scope }) => scope),
          `A's page socket authenticates writable: ${admission}`
        )
        .toEqual(["read-write"]);
      await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
      await typeAtEnd(page, written.pageAt1);
      await expect
        .poll(() => storedText(document.id), {
          message: `doc_updates holds what ${builds.a}'s page typed at count 1`,
          timeout: 30_000,
        })
        .toContain(written.pageAt1);
      held.end();
      await expect
        .poll(() => answered(pageEdits), {
          message: `${builds.a}'s queued edit made at count 0`,
          timeout: 60_000,
        })
        .toContain("409 DOCUMENT_DELETED_SINCE_READ");
      expect((await keptWriteOf(page, key))?.state.status, "the page keeps its refused edit").toBe(
        "refused"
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
      expect(requested, "the request with no page build at count 1, then at count 0").toEqual([
        "200 (no code)",
        "409 DOCUMENT_DELETED_SINCE_READ",
      ]);
      const stored = await storedText(document.id);
      expect(stored, "doc_updates holds the request's edit at count 1").toContain(
        written.requestAt1
      );
      expect(stored, "doc_updates holds the page's edit at count 0").not.toContain(written.pageAt0);
      expect(stored, "doc_updates holds the request's edit at count 0").not.toContain(
        written.requestAt0
      );
    } finally {
      await context.close();
    }
  }
);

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

function skipSingleBuild(): void {
  if (webDistOf("b") !== webDistOf("a")) return;
  const reason =
    "UNKNOWN: the earlier-page precondition does not hold: Dispatch B serves this tree's page " +
    "(DISPATCH_E2E_WEB_DIST_B unset), which names the document-delete capability";
  if (binaryB !== undefined) throw new Error(reason);
  console.log(reason);
  test.info().annotations.push({ description: reason, type: "precondition" });
  test.skip(true, reason);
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

async function expectEarlierPage(page: Page, named: readonly string[]): Promise<void> {
  expect(
    await page.locator('head > script[type="module"][src^="/assets/"]').getAttribute("src"),
    "the earlier-page precondition: the page runs build B's entry chunk"
  ).toBe(entryChunkOf(webDistOf("b")));
  expect(
    named,
    "the earlier-page precondition: what the page sent that named the document-delete capability"
  ).toEqual([]);
}

async function expectWritableEarlierPage(): Promise<void> {
  expect(
    await pageWritable("b"),
    `the earlier-page precondition: ${builds.a}'s server admits ${builds.b}'s page writable`
  ).toBe(true);
}

async function openWritable(context: BrowserContext, document: SavedEditDocument): Promise<Page> {
  const page = await context.newPage();
  await page.goto(document.path);
  await expect(documentEditor(page)).toContainText(document.shows);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
  return page;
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

async function refusedDocumentUpgrades(id: string): Promise<string[]> {
  return (await refusedUpgrades())
    .filter((refused) => refused.path.startsWith(`/ws/doc/${id}?`))
    .map((refused) => `${refused.status} ${refused.body.split(":")[0]}`);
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

const EARLIER_LIST_STALE_AGE_MS = 31_000;

async function ageEarlierPageReads(page: Page): Promise<void> {
  await page.clock.setSystemTime(
    (await page.evaluate(() => Date.now())) + EARLIER_LIST_STALE_AGE_MS
  );
}

// Set by the targets that run one returning-tab case each (packages/dispatch/BUILD.bazel).
const terminalCase = process.env.DISPATCH_E2E_TERMINAL_CASE === "1";

// SLOW(>=2s): a page of B loads, types and queues an edit while offline, B stops, the document is
async function returningTab(browser: Browser, restored: boolean): Promise<void> {
  skipSingleBuild();
  const document = await savedEditDocument(
    restored ? "A tab that returns after a restore" : "A tab that returns to a deleted document",
    "Returning notes"
  );
  const editsPath = `/api/v1/artifacts/${document.id}/edits`;
  const textPath = `/api/v1/artifacts/${document.id}/text`;
  const queued = { a: `Queued by A ${randomUUID()}`, b: `Queued by B ${randomUUID()}` };
  const typed = { a: "Typed on A offline.", b: "Typed on B offline." };
  const contexts: Record<"a" | "b", BrowserContext | undefined> = { a: undefined, b: undefined };
  const needsBAlone = !(await pageWritable("b"));
  let failure: { readonly error: unknown } | undefined;
  try {
    if (needsBAlone) await stopProcess("a");
    contexts.b = await splitContext(browser, "b", "b");
    const named = watchCapability(contexts.b);
    const older = await contexts.b.newPage();
    await older.clock.install();
    const olderEdits = await watchRoutedAnswers(older, "POST", editsPath);
    const olderReads = await watchRoutedAnswers(older, "GET", textPath);
    const olderDown = await outage(older, `**${editsPath}`, "POST");
    await seedQueuedWrite(older, editsPath, editBatch(queued.b, undefined));
    const olderTransport = await documentTransport(older);
    await older.goto(document.path);
    await expect(documentEditor(older)).toContainText(document.shows);
    await expectEarlierPage(older, named);
    await expect(connectedDot(older)).toHaveText("connected");
    await expect(documentEditor(older)).toHaveAttribute("contenteditable", "true");
    olderTransport.hold();
    await olderTransport.sever();
    const olderRows = await typedRows(older, document.id, typed.b);
    await contexts.b.setOffline(true);
    expect(named, "what B's tab sent that named the capability").toEqual([]);
    await stopProcess("b");
    if (needsBAlone) await startProcess("a");

    let newer: { page: Page; key: string; release: () => Promise<number> } | undefined;
    let newerRows: StoredEditRow[] = [];
    let newerDown: { end: () => void } | undefined;
    let newerEdits: KeyedAnswer[] = [];
    if (restored) {
      contexts.a = await splitContext(browser, "a", "a");
      const page = await contexts.a.newPage();
      newerEdits = await watchRoutedAnswers(page, "POST", editsPath);
      newerDown = await outage(page, `**${editsPath}`, "POST");
      const key = await seedQueuedWrite(page, editsPath, editBatch(queued.a, 0));
      const transport = await documentTransport(page);
      await page.goto(document.path);
      await expect(documentEditor(page)).toContainText(document.shows);
      await expect(connectedDot(page)).toHaveText("connected");
      await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
      transport.hold();
      await transport.sever();
      newerRows = await typedRows(page, document.id, typed.a);
      await contexts.a.setOffline(true);
      newer = { key, page, release: transport.release };
    }
    await deleteDocument({ process: "a" }, document.id);
    if (restored) await restoreDocument({ process: "a" }, document.id);
    await setHandshake("passthrough");
    await ageEarlierPageReads(older);
    const returnedAt = Date.now();
    olderDown.end();
    await contexts.b.setOffline(false);
    const heldSockets = await olderTransport.release();
    await older.evaluate(() => {
      window.document.dispatchEvent(new Event("visibilitychange"));
      window.dispatchEvent(new Event("focus"));
    });

    if (restored) {
      await expect
        .poll(
          async () =>
            (await refusedDocumentUpgrades(document.id)).filter(
              (refused) => refused === "409 EARLIER_PAGE_REFUSED"
            ).length,
          {
            message: `${builds.b}'s socket upgrade, refused as a failed handshake`,
            timeout: 60_000,
          }
        )
        .toBeGreaterThan(heldSockets);
    }
    await expect
      .poll(() => answered(olderReads).length, {
        message: `${builds.b}'s reads of the text after it came back online`,
        timeout: 30_000,
      })
      .toBeGreaterThan(1);
    await rowsStay(older, document.id, olderRows, "the saved rows stay");
    const editRefusal = restored ? "409 EARLIER_PAGE_REFUSED" : "410 ARTIFACT_DELETED";
    await expect
      .poll(() => answered(olderEdits), {
        message: `${builds.b}'s queued edit, once it came back`,
        timeout: 60_000,
      })
      .toContain(editRefusal);
    if (!restored) {
      expect(
        answered(olderReads).slice(1),
        `${builds.b}'s page on its return: its open editor's text read gets 410 ARTIFACT_DELETED`
      ).toContain("410 ARTIFACT_DELETED");
    }

    if (newer !== undefined && contexts.a !== undefined && newerDown !== undefined) {
      newerDown.end();
      await contexts.a.setOffline(false);
      await newer.release();
      await expect
        .poll(() => answered(newerEdits), {
          message: `${builds.a}'s queued edit made at count 0`,
          timeout: 60_000,
        })
        .toContain("409 DOCUMENT_DELETED_SINCE_READ");
      const kept = await keptWriteOf(newer.page, newer.key);
      expect(kept?.state, `${builds.a}'s write store keeps the refused edit`).toMatchObject({
        refusal: { code: "DOCUMENT_DELETED_SINCE_READ", kind: "api", status: 409 },
        status: "refused",
      });
      await rowsStay(newer.page, document.id, newerRows, `the rows ${builds.a}'s tab saved`);
    }

    const stored = await storedText(document.id);
    const version = await newestVersionMarkdown(document.id);
    for (const text of [typed.b, queued.b, typed.a, queued.a]) {
      expect(stored, `doc_updates after the tabs came back holds "${text}"`).not.toContain(text);
      expect(version, `the newest version holds "${text}"`).not.toContain(text);
    }
    console.log(
      `safe delete: returning tab (${restored ? "restored" : "deleted"}): ${JSON.stringify({
        newerEdits: answered(newerEdits),
        olderEdits: answered(olderEdits),
        olderReads: answered(olderReads),
        refused: await refusedDocumentUpgrades(document.id),
        returnedAt,
      })}`
    );
  } catch (error) {
    failure = { error };
  }
  await tearDown(failure, [
    [
      // On a stack whose one case this is, B stays stopped: no later case needs it again.
      terminalCase
        ? "the reset of Dispatch A after the stack's terminal case"
        : "the reset of A and B",
      () => (terminalCase ? restoreAfterTerminalCase("b") : restoreProcesses()),
    ],
    [`the close of ${builds.a}'s context`, async () => await contexts.a?.close()],
    [`the close of ${builds.b}'s context`, async () => await contexts.b?.close()],
  ]);
}

async function typedRows(page: Page, id: string, text: string): Promise<StoredEditRow[]> {
  const before = new Set((await storedRows(page, id)).map(rowName));
  const typed = async () => (await storedRows(page, id)).filter((row) => !before.has(rowName(row)));
  await typeAtEnd(page, text);
  await expect
    .poll(async () => (await typed()).length, {
      message: "the store holds a row of the tab's for each character typed",
    })
    .toBeGreaterThanOrEqual(text.length);
  return typed();
}

test(`safe delete: flag and capability: returning tab: a page of ${builds.b} that comes back after a delete and a restore is refused its socket and its queued edit 409 EARLIER_PAGE_REFUSED and keeps its saved rows, and a page of ${builds.a} is refused its count-0 edit DOCUMENT_DELETED_SINCE_READ and keeps it`, async ({
  browser,
}) => {
  await returningTab(browser, true);
});

test(`safe delete: flag and capability: deleted on return: a page of ${builds.b} that comes back to a deleted document reads 410 ARTIFACT_DELETED, is refused its queued edit and keeps its saved rows`, async ({
  browser,
}) => {
  await returningTab(browser, false);
});

test(`safe delete: flag and capability: count 0: what a page of ${builds.b} types into a document never deleted is stored`, async ({
  browser,
}) => {
  skipSingleBuild();
  await expectWritableEarlierPage();
  const document = await savedEditDocument("A document never deleted", "Count zero notes");
  let opened: BrowserContext | undefined;
  let failure: { readonly error: unknown } | undefined;
  try {
    const context = await splitContext(browser, "b", "a");
    opened = context;
    const named = watchCapability(context);
    const page = await openWritable(context, document);
    await expectEarlierPage(page, named);
    const typed = `Typed at count 0 ${randomUUID().slice(0, 8)}`;
    await typeAtEnd(page, typed);
    await expect
      .poll(() => storedText(document.id), {
        message: `doc_updates holds what ${builds.b}'s page typed`,
        timeout: 30_000,
      })
      .toContain(typed);
    await expectEarlierPage(page, named);
  } catch (error) {
    failure = { error };
  }
  await tearDown(failure, [
    [`the close of ${builds.b}'s context`, async () => await opened?.close()],
  ]);
});

interface Typed {
  readonly pressed: readonly number[];
  readonly text: string;
  readonly shown: number;
}

function typeSteadily(page: Page, everyMs: number): { stop(): Promise<Typed> } {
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

async function earlierInput(browser: Browser, staleReconnect: boolean): Promise<void> {
  test.setTimeout(40_000);
  skipSingleBuild();
  await expectWritableEarlierPage();
  const document = await savedEditDocument(
    "An earlier page typing through a delete",
    "Typed notes",
    staleReconnect ? "XC" : "XB"
  );
  const issueKey = document.path.split("/")[2] ?? "";
  const issueListPaths = [`/api/v1/issues/${issueKey}`, `/api/v2/issues/${issueKey}`];
  let opened: BrowserContext | undefined;
  let typist: { stop(): Promise<Typed> } | undefined;
  let failure: { readonly error: unknown } | undefined;
  try {
    const context = await splitContext(browser, "b", "a");
    opened = context;
    const named = watchCapability(context);
    const page = await context.newPage();
    await page.clock.install();
    const transport = staleReconnect ? await documentTransport(page) : undefined;
    const textRead = new RegExp(`/api/v[12]/artifacts/${document.id}/text(?:\\?|$)`, "u");
    const textReads: { at: number; status: number }[] = [];
    if (staleReconnect) {
      let beforeDeleteText: APIResponse | undefined;
      await page.route(textRead, async (route) => {
        if (beforeDeleteText === undefined) {
          beforeDeleteText = await route.fetch();
          expect(beforeDeleteText.status(), "the original document text read").toBe(200);
        }
        await route.fulfill({ response: beforeDeleteText });
      });
    } else {
      page.on("response", (answer) => {
        if (answer.request().method() === "GET" && textRead.test(answer.url())) {
          textReads.push({ at: Date.now(), status: answer.status() });
        }
      });
    }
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
    await page.goto(document.path);
    await expect(documentEditor(page)).toContainText(document.shows);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
    await expectEarlierPage(page, named);
    const documentSockets = async () =>
      (await socketsProxied()).filter((socket) =>
        socket.path.startsWith(`/ws/doc/${document.id}?`)
      );
    const documentCloses = async () =>
      (await documentSockets()).flatMap((socket) =>
        socket.closed === undefined ? [] : [socket.closed.code]
      );
    typist = typeSteadily(page, 10);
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
          timeout: 14_000,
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
    transport?.hold();
    const deletedAt = await meet(() => deleteDocument({ process: "a" }, document.id), "delete");
    const socketsDuringDelete = async () =>
      (await documentSockets()).filter(
        ({ openedAt, upstream }) => upstream === "a" && openedAt >= deletedAt
      );
    if (!staleReconnect) {
      await expect
        .poll(
          async () => {
            const read = textReads.some(({ at, status }) => at >= deletedAt && status === 410);
            if (read && (await socketsDuringDelete()).length > 0) return true;
            await page.clock.fastForward(RECONNECT_SPREAD_MS);
            return false;
          },
          { message: "the earlier tab reads 410 from A and retries its socket before the restore" }
        )
        .toBe(true);
    }
    const trafficWhileDeleted = {
      sockets: await socketsDuringDelete(),
      textReads: textReads.filter(({ at }) => at >= deletedAt),
    };
    const restoredAt = await meet(() => restoreDocument({ process: "a" }, document.id), "restore");
    await transport?.release();
    const staleSockets = async () =>
      (await documentSockets()).filter(
        ({ openedAt, path, upstream }) =>
          upstream === "a" &&
          openedAt >= restoredAt &&
          (new URL(path, baseUrl).searchParams.get("delete_count") ?? "0") === "0"
      );
    if (staleReconnect) {
      await expect
        .poll(
          async () => {
            if ((await staleSockets()).length > 0) return true;
            await page.clock.fastForward(RECONNECT_SPREAD_MS);
            return false;
          },
          { message: "Dispatch A sees a count-0 socket after the restore", timeout: 12_000 }
        )
        .toBe(true);
    } else {
      await expect
        .poll(() => textReads.some(({ at, status }) => at >= restoredAt && status === 200), {
          message: "the earlier tab reads fresh text from Dispatch A after the restore",
        })
        .toBe(true);
    }
    await page.waitForTimeout(3_000);
    const typed = await typist.stop();
    typist = undefined;
    await expectEarlierPage(page, named);

    const closes = await documentCloses();
    const rows = await storedRows(page, document.id);
    const { doc: stored } = await readStored(document.id);
    const kept = new Y.Doc();
    let storedRun = 0;
    let keptRun = 0;
    try {
      storedRun = typedRun(documentText(stored), typed.text);
      Y.applyUpdate(kept, Y.encodeStateAsUpdate(stored));
      for (const row of rows) Y.applyUpdate(kept, new Uint8Array(row.update));
      keptRun = typedRun(documentText(kept), typed.text);
    } finally {
      stored.destroy();
      kept.destroy();
    }
    const beforeDelete = typed.pressed.filter((at) => at < deletedAt).length;
    const record = {
      beforeDelete,
      closes,
      keptRun,
      pressed: typed.pressed.length,
      readsAfter,
      readsBefore,
      staleReconnect,
      rows: rows.length,
      shown: typed.shown,
      staleSocketsAfterRestore: (await staleSockets()).map(({ path, closed }) => ({
        closed,
        path,
      })),
      storedRun,
      typedAfterTheDeleteAndSaved: Math.max(0, keptRun - beforeDelete),
      textReadsAfterRestore: textReads.filter(({ at }) => at >= restoredAt),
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
    expect(
      keptRun,
      `${builds.b}'s page kept something it typed after the delete, so what doc_updates holds of it judges something`
    ).toBeGreaterThan(beforeDelete);
    expect(
      storedRun,
      "doc_updates holds nothing that the page typed after the delete"
    ).toBeLessThanOrEqual(beforeDelete);

    if (staleReconnect) await page.unroute(textRead);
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
  } catch (error) {
    failure = { error };
  }
  await tearDown(failure, [
    [`the end of the typing on ${builds.b}'s page`, async () => await typist?.stop()],
    [`the close of ${builds.b}'s context`, async () => await opened?.close()],
  ]);
}

// SLOW(>=2s): keep typing while Dispatch acts on the delete and on the restore.
test(`safe delete: earlier page keeps its rows: a page of ${builds.b} typing through a delete and a restore gets no 4409 or 4410, keeps each character its document took in a saved row or doc_updates, and doc_updates holds nothing it typed after the delete`, async ({
  browser,
}) => {
  await earlierInput(browser, false);
});

// SLOW(>=2s): try the stale socket with the actual earlier text response during the same events.
test("safe delete: earlier page keeps its rows: stale count-0 reconnect after restore stores no typing from after the delete", async ({
  browser,
}) => {
  await earlierInput(browser, true);
});
>>>>>>> main
