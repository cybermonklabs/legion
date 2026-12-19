/** The value test for stubbed browser answers (`bun run e2e:stub:values`).
 *
 *  Starts one harness stack (`startStacks(1)`), then for each state in `states.ts`: resets the
 *  database, clears any armed fault points, builds the state on the real server, checks declared
 *  `ancestors` relations against `GET /api/v1/issues/{key}`'s `parent` chain, and compares every
 *  entry of `inventory.ts` (HTTP JSON/bytes/204, `/ws/live` subscriptions, and `/ws/doc` syncs)
 *  against the server's live answer. Then runs the table of writes' named-read proofs and the row
 *  check over every row with a 2xx write.
 *
 *  Writes raw 204 answers under `$DISPATCH_E2E_STUB_CAPTURES` when that environment variable is
 *  set.
 *
 *  Not a `*.e2e.ts` file and not under `e2e/__tests__/`: CI runs it as the step test
 *  `//packages/dispatch:e2e_stub_values` (packages/dispatch/BUILD.bazel). */
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { LiveServerFrame } from "@legion/contracts";
import { LIVE_SOCKET_WEB_BUILD_PARAM } from "@legion/contracts/dispatch-api-limits";
import { Y } from "@legion/proof-editor/sync-wire";
import * as encoding from "lib0/encoding";

import shippedBlockSchemaJson from "../../../../envoy/internal/dispatch/pmdoc/schema/blocks.json" with {
  type: "json",
};
import { startStacks, stopStacks } from "../../harness-pool";
import { armsStopListener } from "../../signal-ignores";
import {
  applyDocSyncFrame,
  buildDocState,
  decodeHocuspocusFrame,
  decodeYjsUpdateToProseMirrorJson,
  encodeSyncStep1Frame,
} from "./builders/doc";
import { withSubscriptionId } from "./builders/live";
import {
  compareAnswer,
  compareJsonValue,
  failLine,
  fieldChanges,
  type ObservedRead,
  observedRead,
  parseBody,
  passLine,
  resolveJsonPointer,
  type ServerAnswer,
  summariseRun,
} from "./compare";
import { FAULT_POINTS, writeFaultPoint } from "./faults";
import { inventory, inventoryById } from "./inventory";
import { findWriteLine } from "./readback";
import {
  checkDeclaredAncestors,
  judgeRowCheck,
  type RowCheck,
  type RowCheckRead,
  rowChecks,
} from "./rowcheck";
import { rows } from "./rows";
import { type RegisteredState, stateById, states, statesById } from "./states";
import type {
  DocInventoryEntry,
  HttpEntryRequest,
  HttpInventoryEntry,
  IdMap,
  InventoryEntry,
  LiveInventoryEntry,
  RequestPrincipal,
  StateHarness,
} from "./types";
import {
  buildRequestUrl,
  captureFilename,
  format204Capture,
  partitionStateEntries,
  planTableNamedReads,
  resolveAnswerBoundReads,
} from "./values-helpers";
import { WRITES_TABLE } from "./writes";

// Bun's WebSocket client accepts request headers; the DOM WebSocket type does not.
const BunWebSocket = WebSocket as unknown as new (
  url: string,
  options: { readonly headers: Record<string, string> }
) => WebSocket;

const SOCKET_TIMEOUT_MS = 10_000;
const HOCUSPOCUS_AUTH_MESSAGE = 2;
const HOCUSPOCUS_AUTH_TOKEN_SUBTYPE = 0;
const SCHEMA_VERSION = String(shippedBlockSchemaJson.version);

interface RawHttpResult {
  readonly server: ServerAnswer;
  readonly contentLength: string | null;
}

/** Loads the harness helper namespaces only AFTER `startStacks(1)` has populated `process.env`,
 *  because `e2e/api.ts` and sibling modules read ports and base URLs at import time. */
async function loadHarness(): Promise<StateHarness> {
  const [
    api,
    seed,
    agents,
    decisionBodies,
    reviewSeed,
    layoutSeed,
    inboxThreads,
    fakeGithub,
    fakeBroker,
    fakeEmbedder,
  ] = await Promise.all([
    import("../../api"),
    import("../../seed"),
    import("../../agents"),
    import("../../decision-bodies"),
    import("../../review-seed"),
    import("../../layout-seed"),
    import("../../inbox-threads"),
    import("../../fake-github-helpers"),
    import("../../fake-broker-helpers"),
    import("../../fake-embedder-helpers"),
  ]);
  return {
    api,
    seed,
    agents,
    decisionBodies,
    reviewSeed,
    layoutSeed,
    inboxThreads,
    fakeGithub,
    fakeBroker,
    fakeEmbedder,
  };
}

/** Clears both server fault points (which survive database resets) and truncates/resets the DB.
 *  `e2e/reset.ts` is imported here, after `startStacks`, for the reason `loadHarness` gives. */
async function resetForState(harness: StateHarness): Promise<void> {
  await Promise.all(FAULT_POINTS.map((point) => writeFaultPoint(harness.api, "DELETE", point)));
  const { resetDatabase } = await import("../../reset");
  await resetDatabase();
}

/** Runs one unit of the value test (a state, an entry, a write, a row). An error it throws is one
 *  FAIL line naming the unit, so the rest of the run still reports instead of ending on the
 *  first unit that could not be set up. */
async function attempt(label: string, unit: () => Promise<boolean>): Promise<boolean> {
  try {
    return await unit();
  } catch (error) {
    console.log(`FAIL ${label}: ${error instanceof Error ? error.message : String(error)}`);
    return false;
  }
}

/** Builds headers carrying the web client's `Dispatch-Trees: 1` and dashboard `Origin` plus
 *  credentials for `principal`. */
async function principalHeaders(
  api: StateHarness["api"],
  principal: RequestPrincipal
): Promise<Record<string, string>> {
  const base: Record<string, string> = {
    "Dispatch-Trees": "1",
    Origin: api.dashboardOrigin,
  };
  if (principal.kind === "anonymous") {
    return base;
  }
  if (principal.kind === "agent") {
    return {
      ...base,
      Authorization: `Bearer ${api.e2eAgentToken}`,
    };
  }
  if (principal.kind === "user") {
    const auth = await api.userHeaders(principal.login);
    return { ...base, ...auth };
  }
  // `loggedOutUser`: mint a session cookie for `login`, sign it out via POST /auth/logout, and
  // send the now-revoked cookie, which the server answers 401 (the signed-out bulk snooze of
  // `inventory/keyboard-inbox.ts`).
  const signInUrl = new URL(api.devSignInPath(principal.login), api.baseUrl);
  const signInRes = await fetch(signInUrl, { redirect: "manual" });
  const cookiePair = api.sessionCookieFrom(signInRes);
  if (signInRes.status !== 302 || cookiePair === undefined) {
    throw api.devSignInError(principal.login, signInRes.status, await signInRes.text());
  }
  const logoutRes = await fetch(new URL("/auth/logout", api.baseUrl), {
    method: "POST",
    headers: { Cookie: cookiePair, Origin: api.dashboardOrigin },
  });
  if (!logoutRes.ok) {
    throw new Error(
      `POST /auth/logout for loggedOutUser(${principal.login}) failed: ${logoutRes.status} ${await logoutRes.text()}`
    );
  }
  return { ...base, Cookie: cookiePair };
}

/** Sends one HTTP request against the real server and returns its raw bytes and headers. */
async function sendHttp(
  api: StateHarness["api"],
  req: HttpEntryRequest
): Promise<{ readonly url: string; readonly raw: RawHttpResult }> {
  const url = buildRequestUrl(api.baseUrl, req.path, req.query);
  const headers: Record<string, string> = {
    ...(await principalHeaders(api, req.principal)),
    ...(req.headers ?? {}),
  };
  let body: string | undefined;
  if (req.body !== undefined) {
    headers["Content-Type"] = "application/json";
    body = JSON.stringify(req.body);
  }
  const response = await fetch(url, {
    method: req.method,
    headers,
    body,
  });
  const bytes = new Uint8Array(await response.arrayBuffer());
  return {
    url,
    raw: {
      server: {
        status: response.status,
        contentType: response.headers.get("content-type"),
        body: bytes,
      },
      contentLength: response.headers.get("content-length"),
    },
  };
}

/** Reads every issue in the state and walks each issue's `parent` chain via
 *  `GET /api/v1/issues/{key}` for the relation check. */
async function collectServerParents(
  api: StateHarness["api"],
  declaredKeys: readonly string[]
): Promise<Map<string, string | null>> {
  const parents = new Map<string, string | null>();
  const authHeaders = await principalHeaders(api, { kind: "agent" });
  const listRes = await fetch(new URL("/api/v1/issues", api.baseUrl), { headers: authHeaders });
  if (!listRes.ok) {
    throw new Error(
      `GET /api/v1/issues for relation check failed: ${listRes.status} ${await listRes.text()}`
    );
  }
  const listed: unknown = await listRes.json();
  if (!Array.isArray(listed)) {
    throw new Error("GET /api/v1/issues answered a page where the whole list was asked for");
  }
  const queue: string[] = [];
  for (const item of listed) {
    const key = resolveJsonPointer(item, "/key");
    if (key.found && typeof key.value === "string") queue.push(key.value);
  }
  for (const key of declaredKeys) {
    if (!queue.includes(key)) queue.push(key);
  }
  const visited = new Set<string>();
  while (queue.length > 0) {
    const key = queue.shift();
    if (key === undefined || visited.has(key)) continue;
    visited.add(key);
    const res = await fetch(new URL(`/api/v1/issues/${encodeURIComponent(key)}`, api.baseUrl), {
      headers: authHeaders,
    });
    if (res.status === 404) continue;
    if (!res.ok) {
      throw new Error(
        `GET /api/v1/issues/${key} for relation check failed: ${res.status} ${await res.text()}`
      );
    }
    const issue: unknown = await res.json();
    const found = resolveJsonPointer(issue, "/parent");
    const parent =
      found.found && typeof found.value === "string" && found.value !== "" ? found.value : null;
    parents.set(key, parent);
    if (parent !== null && !visited.has(parent)) {
      queue.push(parent);
    }
  }
  return parents;
}

/** Subscribes a `live` entry's view on the real `/ws/live` and collects its opening frames. */
async function subscribeLiveEntry(
  api: StateHarness["api"],
  entry: LiveInventoryEntry,
  ids: IdMap
): Promise<LiveServerFrame[]> {
  const req = entry.request(ids);
  const ans = entry.answer(ids);
  const expectedCount = Math.max(ans.frames.length, 1);
  const expectsHeartbeat = ans.frames.some((frame) => frame.type === "heartbeat");
  const wsUrl = new URL("/ws/live", api.baseUrl);
  wsUrl.protocol = wsUrl.protocol === "https:" ? "wss:" : "ws:";
  // The value harness has no rolling dashboard fleet; identify its development client.
  wsUrl.searchParams.set(LIVE_SOCKET_WEB_BUILD_PARAM, "dev");
  const headers = await principalHeaders(api, req.principal);

  const collected: LiveServerFrame[] = [];
  const done = Promise.withResolvers<LiveServerFrame[]>();
  const socket = new BunWebSocket(wsUrl.href, { headers });
  const timer = setTimeout(
    () =>
      done.reject(
        new Error(
          `live entry ${entry.id} (${ans.view}): received ${collected.length} of ${expectedCount} frames within ${SOCKET_TIMEOUT_MS / 1000}s`
        )
      ),
    SOCKET_TIMEOUT_MS
  );

  socket.addEventListener("open", () => {
    socket.send(JSON.stringify(req.subscribe));
  });
  socket.addEventListener("message", (event) => {
    if (typeof event.data !== "string") return;
    let frame: LiveServerFrame;
    try {
      frame = JSON.parse(event.data) as LiveServerFrame;
    } catch {
      return;
    }
    if (frame.type === "heartbeat" && !expectsHeartbeat) return;
    if ("sub" in frame && frame.sub !== req.subscribe.sub) return;
    collected.push(frame);
    if (collected.length >= expectedCount || frame.type === "error" || frame.type === "ended") {
      done.resolve(collected);
    }
  });
  socket.addEventListener("error", () => {
    done.reject(new Error(`live socket ${wsUrl} failed for entry ${entry.id}`));
  });
  socket.addEventListener("close", (event) => {
    if (collected.length >= expectedCount) {
      done.resolve(collected);
    } else {
      done.reject(
        new Error(
          `live socket closed early for ${entry.id}: ${event.code} ${event.reason} (got ${collected.length} frames)`
        )
      );
    }
  });

  try {
    return await done.promise;
  } finally {
    clearTimeout(timer);
    socket.close();
  }
}

/** Syncs a `doc` entry on the real `/ws/doc/{artifact}` and decodes its ProseMirror JSON. */
async function syncDocEntry(
  api: StateHarness["api"],
  entry: DocInventoryEntry,
  ids: IdMap
): Promise<Record<string, unknown>> {
  const req = entry.request(ids);
  const wsUrl = `${api.baseUrl.replace(/^http/, "ws")}/ws/doc/${encodeURIComponent(req.artifactId)}?schema_version=${encodeURIComponent(SCHEMA_VERSION)}`;
  const headers = await principalHeaders(api, req.principal);

  const authEnc = encoding.createEncoder();
  encoding.writeVarString(authEnc, req.artifactId);
  encoding.writeVarUint(authEnc, HOCUSPOCUS_AUTH_MESSAGE);
  encoding.writeVarUint(authEnc, HOCUSPOCUS_AUTH_TOKEN_SUBTYPE);
  encoding.writeVarString(authEnc, SCHEMA_VERSION);
  const authFrame = encoding.toUint8Array(authEnc);

  const ydoc = new Y.Doc();
  const sync1Frame = encodeSyncStep1Frame(req.artifactId, ydoc);

  const done = Promise.withResolvers<Record<string, unknown>>();
  const socket = new BunWebSocket(wsUrl, { headers });
  socket.binaryType = "arraybuffer";
  const timer = setTimeout(
    () =>
      done.reject(
        new Error(
          `doc entry ${entry.id} (${req.artifactId}): no sync-step-2 within ${SOCKET_TIMEOUT_MS / 1000}s`
        )
      ),
    SOCKET_TIMEOUT_MS
  );

  socket.addEventListener("open", () => {
    socket.send(authFrame);
    socket.send(sync1Frame);
  });
  socket.addEventListener("message", (event) => {
    if (!(event.data instanceof ArrayBuffer)) return;
    const decoded = decodeHocuspocusFrame(new Uint8Array(event.data));
    applyDocSyncFrame(ydoc, decoded);
    if (decoded.kind === "sync-step-2") {
      done.resolve(decodeYjsUpdateToProseMirrorJson(Y.encodeStateAsUpdate(ydoc)));
    }
  });
  socket.addEventListener("error", () => {
    done.reject(new Error(`doc socket ${wsUrl} failed for entry ${entry.id}`));
  });
  socket.addEventListener("close", (event) => {
    done.reject(
      new Error(
        `doc socket closed before sync-step-2 for ${entry.id}: ${event.code} ${event.reason}`
      )
    );
  });

  try {
    return await done.promise;
  } finally {
    clearTimeout(timer);
    socket.close();
  }
}

/** Captures a raw 204 server answer when `$DISPATCH_E2E_STUB_CAPTURES` is set. */
function maybeCapture204(entryId: string, method: string, url: string, raw: RawHttpResult): void {
  const captureDir = process.env.DISPATCH_E2E_STUB_CAPTURES;
  if (!captureDir || raw.server.status !== 204) return;
  mkdirSync(captureDir, { recursive: true });
  const target = join(captureDir, captureFilename(entryId));
  writeFileSync(
    target,
    format204Capture(
      entryId,
      { method, url },
      {
        status: raw.server.status,
        contentType: raw.server.contentType,
        contentLength: raw.contentLength,
        body: raw.server.body,
      }
    ),
    "utf8"
  );
}

/** Evaluates one inventory entry against the real server and logs PASS or FAIL lines. */
async function checkInventoryEntry(
  api: StateHarness["api"],
  entry: InventoryEntry,
  ids: IdMap
): Promise<boolean> {
  if (entry.kind === "http") {
    const ans = entry.answer(ids);
    const req = entry.request(ids);
    const { url, raw } = await sendHttp(api, req);
    maybeCapture204(entry.id, req.method, url, raw);
    const diffs = compareAnswer(ans, entry, raw.server);
    if (diffs.length === 0) {
      console.log(passLine(entry.id, "http", ans));
      return true;
    }
    for (const diff of diffs) {
      console.log(failLine(entry.id, "http", diff));
    }
    return false;
  }

  if (entry.kind === "live") {
    const ans = entry.answer(ids);
    const req = entry.request(ids);
    const received = await subscribeLiveEntry(api, entry, ids);
    const expected = ans.frames.map((frame) => withSubscriptionId(frame, req.subscribe.sub));
    const diffs = compareJsonValue(ans.view, expected, entry, received);
    if (diffs.length === 0) {
      console.log(`PASS ${entry.id} live ${ans.view} -`);
      return true;
    }
    for (const diff of diffs) {
      console.log(failLine(entry.id, "live", diff));
    }
    return false;
  }

  const ans = entry.answer(ids);
  const req = entry.request(ids);
  const [built, serverPmJson] = await Promise.all([
    buildDocState(ans),
    syncDocEntry(api, entry, ids),
  ]);
  const route = `/ws/doc/${req.artifactId}`;
  const diffs = compareJsonValue(route, built.pmJson, entry, serverPmJson);
  if (diffs.length === 0) {
    console.log(`PASS ${entry.id} doc ${route} -`);
    return true;
  }
  for (const diff of diffs) {
    console.log(failLine(entry.id, "doc", diff));
  }
  return false;
}

/** Runs Phase 2: the table of writes' named-read proofs for every 2xx write entry in the
 *  inventory. */
async function runWritesTableProofs(harness: StateHarness): Promise<boolean> {
  let ok = true;
  // The table names route templates, not inventory entries. Use the request-local fields
  // declared by the inventory's GET entries of each template, never their minted fields.
  const variesByRoute = new Map<string, readonly string[]>();
  for (const entry of inventory) {
    if (entry.kind !== "http" || entry.varies === undefined) continue;
    const answer = entry.answer(stateById(entry.state).fixed);
    if (answer.method !== "GET") continue;
    variesByRoute.set(answer.route, [
      ...new Set([...(variesByRoute.get(answer.route) ?? []), ...entry.varies]),
    ]);
  }
  for (const entry of inventory) {
    if (entry.kind !== "http") continue;
    const state = statesById.get(entry.state);
    if (state === undefined) continue;
    const ans = entry.answer(state.fixed);
    if (ans.method === "GET" || ans.status < 200 || ans.status >= 300) {
      continue;
    }
    ok =
      (await attempt(`table ${entry.id}`, () => proveWrite(harness, entry, variesByRoute))) && ok;
  }
  return ok;
}

/** The named-read proof for one write entry: in a fresh reset and the entry's own state, before
 *  any other request is sent there, each read the table names for the write is read twice, the
 *  write is sent, and each read is read again. A named read whose counted fields did not change
 *  fails. */
async function proveWrite(
  harness: StateHarness,
  entry: HttpInventoryEntry,
  variesByRoute: ReadonlyMap<string, readonly string[]>
): Promise<boolean> {
  let ok = true;
  const { api } = harness;
  const state = stateById(entry.state);
  await resetForState(harness);
  const ids = await state.make(harness);
  const req = entry.request(ids);
  const writeUrl = buildRequestUrl(api.baseUrl, req.path, req.query);
  const line = findWriteLine(WRITES_TABLE, req.method, writeUrl);
  if (line === undefined) {
    console.log(
      `FAIL table ${entry.id} ${req.method} ${req.path}: write route is not in e2e/stub/answers/writes.ts`
    );
    return false;
  }
  if (line.effect.changes === "nothing") {
    console.log(`PASS table ${entry.id} ${req.method} ${line.template} changes nothing`);
    return true;
  }

  const relations = state.relations(ids);
  const guardReq = { method: req.method, url: writeUrl, body: req.body };
  const { preReads, answerBound } = planTableNamedReads(line, guardReq, relations);

  // Pre-write reads: read each pre-bindable named read twice before the write.
  const preBefore: Array<{
    readonly template: string;
    readonly path: string;
    readonly query?: Readonly<Record<string, string>>;
    readonly before: readonly [ObservedRead, ObservedRead];
  }> = [];
  for (const item of preReads) {
    const readReq: HttpEntryRequest = {
      method: "GET",
      path: item.path,
      query: item.query,
      principal: req.principal,
    };
    const r1 = await sendHttp(api, readReq);
    const r2 = await sendHttp(api, readReq);
    preBefore.push({
      ...item,
      before: [observedRead(r1.raw.server), observedRead(r2.raw.server)],
    });
  }

  // For answer-bound comment reads (`GET /api/v1/comments/{id}`), capture existing comment ids
  // on the issue before the write.
  const preExistingCommentIds = new Set<string>();
  const hasCommentAnswerRead = answerBound.some((read) => read.route === "/api/v1/comments/{id}");
  if (hasCommentAnswerRead && line.params.key !== undefined) {
    const beforeComments = await sendHttp(api, {
      method: "GET",
      path: `/api/v1/issues/${encodeURIComponent(line.params.key)}/comments`,
      principal: req.principal,
    });
    const parsed = parseBody(beforeComments.raw.server.body);
    if (parsed.kind === "json" && Array.isArray(parsed.value)) {
      for (const item of parsed.value) {
        const id = resolveJsonPointer(item, "/id");
        if (id.found && typeof id.value === "string") preExistingCommentIds.add(id.value);
      }
    }
  }

  // Send the write itself.
  const writeRes = await sendHttp(api, req);
  if (writeRes.raw.server.status < 200 || writeRes.raw.server.status >= 300) {
    console.log(
      `FAIL table ${entry.id} ${req.method} ${req.path} status: expected 2xx got ${writeRes.raw.server.status}`
    );
    return false;
  }
  const parsedWrite = parseBody(writeRes.raw.server.body);
  const writeBody = parsedWrite.kind === "json" ? parsedWrite.value : undefined;

  // Post-write reads for every pre-bindable named read.
  for (const item of preBefore) {
    const afterRes = await sendHttp(api, {
      method: "GET",
      path: item.path,
      query: item.query,
      principal: req.principal,
    });
    const after = observedRead(afterRes.raw.server);
    const diff = fieldChanges(item.before, after, variesByRoute.get(item.template));
    if (diff.changed.length === 0) {
      console.log(
        `FAIL table ${entry.id} ${req.method} ${req.path} -> GET ${item.path}: no counted field changed (volatile: [${diff.volatile.join(", ")}])`
      );
      ok = false;
    } else {
      console.log(
        `PASS table ${entry.id} ${req.method} ${req.path} -> GET ${item.path} (${diff.changed.length} fields changed)`
      );
    }
  }

  // Post-write proof for answer-bound reads.
  if (answerBound.length > 0) {
    const resolved = resolveAnswerBoundReads(
      answerBound,
      line,
      guardReq,
      { status: writeRes.raw.server.status, body: writeBody },
      relations
    );
    if (resolved.length === 0) {
      console.log(
        `FAIL table ${entry.id} ${req.method} ${req.path}: answer-bound read yielded no resource from write answer`
      );
      ok = false;
    }
    for (const item of resolved) {
      const createdId = item.read.params.id;
      if (createdId !== undefined && preExistingCommentIds.has(createdId)) {
        console.log(
          `FAIL table ${entry.id} ${req.method} ${req.path} -> GET ${item.path}: returned id ${createdId} already existed before write`
        );
        ok = false;
        continue;
      }
      const afterRes = await sendHttp(api, {
        method: "GET",
        path: item.path,
        principal: req.principal,
      });
      const parsedAfter = parseBody(afterRes.raw.server.body);
      const afterBody = parsedAfter.kind === "json" ? parsedAfter.value : undefined;
      const commentId = resolveJsonPointer(afterBody, "/comment/id");
      const foundId = commentId.found ? commentId : resolveJsonPointer(afterBody, "/id");
      if (
        afterRes.raw.server.status < 200 ||
        afterRes.raw.server.status >= 300 ||
        (createdId !== undefined && (!foundId.found || foundId.value !== createdId))
      ) {
        console.log(
          `FAIL table ${entry.id} ${req.method} ${req.path} -> GET ${item.path}: expected 200 with created id ${createdId ?? ""}, got status ${afterRes.raw.server.status}`
        );
        ok = false;
      } else {
        console.log(
          `PASS table ${entry.id} ${req.method} ${req.path} -> GET ${item.path} (created resource present)`
        );
      }
    }
  }
  return ok;
}

/** Runs Phase 3: the row check over every row in `rows.ts` that carries a 2xx write. */
async function runRowChecks(harness: StateHarness): Promise<boolean> {
  let ok = true;
  for (const check of rowChecks(rows, inventoryById, statesById)) {
    const label = `rowcheck ${check.file} › ${check.title}`;
    ok = (await attempt(label, () => checkRow(harness, check))) && ok;
  }
  return ok;
}

/** The row check for one 2xx write of one row: in a fresh reset and the row's own state, every GET
 *  entry of the row is read twice, the write is sent as its entry states it, and every GET entry is
 *  read again; a GET whose counted fields changed and which the guard does not match fails. */
async function checkRow(harness: StateHarness, check: RowCheck): Promise<boolean> {
  let ok = true;
  const { api } = harness;
  const state = stateById(check.state);
  await resetForState(harness);
  const ids = await state.make(harness);
  const writeReq = check.write.request(ids);
  const writeUrl = buildRequestUrl(api.baseUrl, writeReq.path, writeReq.query);

  const beforeReads: Array<{
    readonly req: HttpEntryRequest;
    readonly url: string;
    readonly varies?: readonly string[];
    readonly before: readonly [ObservedRead, ObservedRead];
  }> = [];
  for (const getEntry of check.gets) {
    const getReq = getEntry.request(ids);
    const r1 = await sendHttp(api, getReq);
    const r2 = await sendHttp(api, getReq);
    beforeReads.push({
      req: getReq,
      url: r1.url,
      varies: getEntry.varies,
      before: [observedRead(r1.raw.server), observedRead(r2.raw.server)],
    });
  }

  const writeRes = await sendHttp(api, writeReq);
  if (writeRes.raw.server.status < 200 || writeRes.raw.server.status >= 300) {
    console.log(
      `FAIL rowcheck ${check.file} › ${check.title}: write ${writeReq.method} ${writeReq.path} answered ${writeRes.raw.server.status}, expected 2xx`
    );
    return false;
  }
  const parsedWrite = parseBody(writeRes.raw.server.body);
  const writeBody = parsedWrite.kind === "json" ? parsedWrite.value : undefined;

  const reads: RowCheckRead[] = [];
  for (const item of beforeReads) {
    const afterRes = await sendHttp(api, item.req);
    reads.push({
      url: item.url,
      varies: item.varies,
      before: item.before,
      after: observedRead(afterRes.raw.server),
    });
  }

  const result = judgeRowCheck({
    file: check.file,
    title: check.title,
    write: { method: writeReq.method, url: writeUrl, body: writeReq.body },
    answer: { status: writeRes.raw.server.status, body: writeBody },
    relations: state.relations(ids),
    reads,
  });
  if (result.failures.length > 0) {
    for (const failure of result.failures) {
      console.log(`FAIL rowcheck ${failure}`);
    }
    ok = false;
  } else {
    console.log(
      `PASS rowcheck ${check.file} › ${check.title} (${writeReq.method} ${writeReq.path}, ${check.gets.length} GETs)`
    );
  }
  return ok;
}

/** Phase 1 for one state: resets, makes the state, checks its declared relations
 *  against the server's `parent` chains, then compares each of its inventory entries. Reads and
 *  refused writes run first, since they change nothing; each 2xx write after the first gets a
 *  fresh reset and state of its own, and entries that sign the reader out run last. */
async function checkState(
  harness: StateHarness,
  state: RegisteredState,
  stateEntries: readonly InventoryEntry[],
  ranIds: string[]
): Promise<boolean> {
  let ok = true;
  const { api } = harness;
  await resetForState(harness);
  let ids = await state.make(harness);

  const relations = state.relations(ids);
  const parents = await collectServerParents(api, Object.keys(relations.ancestors ?? {}));
  const relationFailures = checkDeclaredAncestors({ state: state.id, relations, parents });
  if (relationFailures.length > 0) {
    for (const message of relationFailures) console.log(`FAIL relation ${message}`);
    ok = false;
  } else {
    console.log(`PASS relation state ${state.id} (${parents.size} issues)`);
  }

  const run = async (entry: InventoryEntry): Promise<void> => {
    ranIds.push(entry.id);
    const label = `${entry.id} ${entry.kind}`;
    ok = (await attempt(label, () => checkInventoryEntry(api, entry, ids))) && ok;
  };
  const partitioned = partitionStateEntries(stateEntries, state);
  for (const entry of partitioned.reads) await run(entry);
  for (const entry of partitioned.refusedWrites) await run(entry);
  for (const [index, entry] of partitioned.okWrites.entries()) {
    if (index > 0) {
      await resetForState(harness);
      ids = await state.make(harness);
    }
    await run(entry);
  }
  for (const entry of partitioned.loggedOut) await run(entry);
  return ok;
}

/** Kept outside `main` so fatal errors and signals report the inventory entries attempted. */
const ranIds: string[] = [];

/** Prints the run's summary, whose last line is `ran <k> of <n> inventory entries`, and
 *  answers whether the run compared exactly the inventory's ids. */
function printSummary(): boolean {
  const summary = summariseRun(
    ranIds,
    inventory.map((entry) => entry.id)
  );
  for (const line of summary.lines) {
    console.log(line);
  }
  return summary.ok;
}

/** Runs the three phases on one harness stack and answers whether any unit failed. */
async function main(): Promise<boolean> {
  // An inventory of 0 entries proves nothing: the summary prints UNKNOWN and fails, and no stack
  // starts.
  if (inventory.length === 0) return true;

  // Group inventory entries by state id, preserving `states.ts` order.
  const entriesByState = new Map<string, InventoryEntry[]>();
  const unknownStateEntries: InventoryEntry[] = [];
  for (const entry of inventory) {
    if (!statesById.has(entry.state)) {
      unknownStateEntries.push(entry);
      continue;
    }
    const list = entriesByState.get(entry.state) ?? [];
    list.push(entry);
    entriesByState.set(entry.state, list);
  }

  for (const signal of ["SIGINT", "SIGHUP", "SIGQUIT"] as const) {
    if (armsStopListener(signal)) {
      process.on(signal, () => {
        void stopStacks(false)
          .catch((error) => {
            console.log(
              `FAIL value test: ${error instanceof Error ? error.message : String(error)}`
            );
          })
          .finally(() => {
            printSummary();
            process.exit(1);
          });
      });
    }
  }

  const [stack] = await startStacks(1);
  let failed = false;

  try {
    Object.assign(process.env, stack.env);
    const harness = await loadHarness();

    for (const entry of unknownStateEntries) {
      console.log(`FAIL ${entry.id} ${entry.kind} state: unknown state ${entry.state}`);
      failed = true;
    }

    // Phase 1: Per-state relation check and inventory value checks.
    for (const state of states) {
      const stateEntries = entriesByState.get(state.id) ?? [];
      if (stateEntries.length === 0) continue;
      const passed = await attempt(`state ${state.id}`, () =>
        checkState(harness, state, stateEntries, ranIds)
      );
      if (!passed) failed = true;
    }

    // Phase 2: Table of writes named-read proofs.
    if (!(await runWritesTableProofs(harness))) {
      failed = true;
    }

    // Phase 3: Row check over every row carrying a 2xx write.
    if (!(await runRowChecks(harness))) {
      failed = true;
    }
  } finally {
    await stopStacks(false);
  }
  return failed;
}

let runFailed: boolean;
try {
  runFailed = await main();
} catch (error) {
  console.log(`FAIL value test: ${error instanceof Error ? error.message : String(error)}`);
  runFailed = true;
}
const comparedInventory = printSummary();
if (runFailed || !comparedInventory) {
  process.exit(1);
}
