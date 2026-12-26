import { appendFileSync, mkdirSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";

import type { Ask, AskWithTrees } from "../web/src/api/types";
import type { ScopedSnapshot } from "../web/src/api/scoped-read-diagnostic";
import {
  answerAsk,
  createAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifact,
  getArtifactText,
  getIssueEvents,
  getIssueDecisions,
  listIssueAsks,
  rotateLiveSockets,
} from "./api";
import { indexedBlockAsk } from "./editor";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expect, type Page, type TestInfo, type WebSocketRoute } from "./test";

const originalRequests = [
  "/api/v1/issues/MARKS-1/asks?state=all&document=4994c2cc-8265-4077-9d85-5933d8bb6da6&include_issue_open=1",
  "/api/v1/issues/MARKS-1/decisions?view=spec-marks",
  "/api/v1/issues/MARKS-1/decisions?view=spec-marks",
  "/api/v1/issues/MARKS-1/asks?state=all&document=4994c2cc-8265-4077-9d85-5933d8bb6da6&include_issue_open=1",
];


export interface ScopedObservation {
  readonly frames: readonly {
    readonly at: number;
    readonly direction: string;
    readonly frame: Record<string, unknown>;
  }[];
  readonly requests: string[];
  record(kind: string, detail: unknown): void;
  finish(): Promise<void>;
}

export function carriesEvent(frame: Record<string, unknown>, type: string, identity: string) {
  if (frame.type !== "event" || typeof frame.event !== "object" || frame.event === null) return false;
  const event = frame.event;
  if (!("type" in event) || event.type !== type) return false;
  if ("issue_key" in event && event.issue_key === identity) return true;
  if (!("payload" in event) || typeof event.payload !== "object" || event.payload === null) return false;
  const payload = event.payload;
  return ("id" in payload && payload.id === identity) || ("artifact_id" in payload && payload.artifact_id === identity);
}
export function observeScopedReads(page: Page, testInfo: TestInfo, issue: string): ScopedObservation {
  const path = testInfo.outputPath("scoped-read-events.jsonl");
  let order = 0;
  const requests: string[] = [];
  const frames: { readonly at: number; readonly direction: string; readonly frame: Record<string, unknown> }[] = [];
  const pending = new Set<Promise<void>>();
  const record = (kind: string, detail: unknown) => {
    const entry = { order: ++order, at: Date.now(), kind, detail };
    const line = JSON.stringify(entry);
    appendFileSync(path, `${line}\n`);
    console.log(`[i7396-scoped-node] ${line}`);
  };
  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, "");
  record("binding", {
    integratedBase: "e8dbe378071892d19df03303667739bf93755eb1",
    originalHead: "ef573020af749c0895103207127a2fb9b7410bb8",
    originalExpectedCount: 2,
    originalActualRequests: originalRequests,
    diagnosticCommit: process.env.DISPATCH_TASK_FORM_COMMIT ?? process.env.GITHUB_SHA ?? null,
    diagnosticJob: process.env.DISPATCH_TASK_FORM_JOB ?? null,
    test: testInfo.title,
    project: testInfo.project.name,
  });
  page.on("console", (message) => {
    if (message.text().startsWith("[i7396-scoped] ")) record("browser-query", JSON.parse(message.text().slice("[i7396-scoped] ".length)));
  });
  page.on("pageerror", (error) => record("pageerror", { message: error.message, stack: error.stack }));
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (!url.pathname.startsWith("/api/")) return;
    record("request", { method: request.method(), url: url.pathname + url.search, timing: request.timing() });
    if (request.method() === "GET" && ["/asks", "/decisions"].some((suffix) => url.pathname === `/api/v1/issues/${issue}${suffix}`)) {
      requests.push(url.pathname + url.search);
      record("raw-scoped-request", { ordinal: requests.length, url: url.pathname + url.search });
    }
  });
  page.on("requestfailed", (request) => record("requestfailed", { method: request.method(), url: request.url(), failure: request.failure() }));
  page.on("response", (response) => {
    const url = new URL(response.url());
    if (url.pathname !== "/auth/whoami" && !["/asks", "/decisions"].some((suffix) => url.pathname === `/api/v1/issues/${issue}${suffix}`)) return;
    const read = response.text().then((body) => {
      record("scoped-response", { url: url.pathname + url.search, status: response.status(), body, timing: response.request().timing() });
    }, (error: unknown) => record("response-read-error", String(error)));
    pending.add(read);
    void read.finally(() => pending.delete(read));
  });
  page.on("websocket", (socket) => {
    if (!isLiveSocketUrl(new URL(socket.url()))) return;
    record("socket-open", socket.url());
    for (const direction of ["framereceived", "framesent"] as const) {
      socket.on(direction, ({ payload }) => {
        const raw = typeof payload === "string" ? payload : payload.toString("utf8");
        const frame = JSON.parse(raw) as Record<string, unknown>;
        frames.push({ at: Date.now(), direction, frame });
        record("live-frame", { direction, raw });
      });
    }
    socket.on("close", () => record("socket-close", socket.url()));
  });
  return {
    frames,
    requests,
    record,
    async finish() {
      await Promise.all([...pending]);
      try {
        record("final-server-issue-events", await getIssueEvents(issue));
        if (!page.isClosed()) {
          record("query-trace-final", await page.evaluate(() => window.__i7396ScopedTrace ?? null));
          record("query-snapshot-final", await page.evaluate(() => window.__i7396Scoped?.snapshot() ?? null));
        }
      } catch (error) {
        record("final-capture-error", String(error));
      }
      record("raw-scoped-requests-final", requests);
      try {
        await testInfo.attach("scoped read ordered causal sequence", { path, contentType: "application/x-ndjson" });
      } catch (error) {
        record("attachment-error", String(error));
      }
    },
  };
}

export async function traceScopedPage(page: Page) {
  await page.addInitScript(() => { window.__i7396ScopedTraceEnabled = true; });
}

export interface ScopedSeed {
  readonly key: string;
  readonly document: string;
  readonly choices: string;
  readonly ship: Ask;
  readonly open: string;
  readonly outside: string;
  readonly finalSpecVersion: number;
  readonly finalDecisionVersion: number;
  readonly specEditVersion: number;
  readonly decisionEditVersion: number;
  readonly readyAt: number;
}

export async function seedScopedReads(shaped: boolean): Promise<ScopedSeed> {
  await createProject({ key: "MARKS", name: "Scoped Spec reads" });
  const issue = await createIssue({
    project: "MARKS",
    title: "Spec marks and questions",
    spec: `:::requirement{#r1}\nOriginal Spec requirement.\n:::\n\n:::ask{#ship urgency="med" multiple="false"${shaped ? ' shaped="dispatch://MARKS-1/spec#b-r1"' : ""}}\nShould we ship now?\n\n- Yes: Ship it.\n- No: Wait.\n:::\n`,
  });
  const key = issue.key;
  expect(key).toBe("MARKS-1");
  const { artifact: choices } = await createIssueArtifact(key, {
    name: "choices.md",
    content: `:::decision{#choice shaped="dispatch://${key}/spec#b-r1"}\nUse HTTP.\n:::\n`,
  }, { as: "agent" });
  await createIssueArtifact(key, {
    name: "unrelated.md",
    content: ":::decision{#unrelated}\nA decision on another matter.\n:::\n",
  }, { as: "agent" });
  const outside = await createAsk(key, { question: "An unrelated answered question?", options: [{ label: "Yes" }, { label: "No" }] });
  await answerAsk(outside.id, { expected_edited_at: null, selected: ["Yes"] });
  const open = await createAsk(key, { question: "An issue-wide open question?" });
  const specEdit = await editArtifact(issue.primary_artifact_id, {
    ops: [{ op: "replace", find: "Original Spec requirement.", with: "Revised Spec requirement." }],
  }, { as: "agent" });
  const decisionEdit = await editArtifact(choices.id, {
    ops: [{ op: "replace", find: "Use HTTP.", with: "Use gRPC." }],
  }, { as: "agent" });
  expect(specEdit.version?.number).toBeDefined();
  expect(decisionEdit.version?.number).toBeDefined();
  const ship = await indexedBlockAsk(key, "ship");
  await expect.poll(async () => {
    const [spec, decision, specArtifact, decisionArtifact, indexedDecisions] = await Promise.all([
      getArtifactText(issue.primary_artifact_id), getArtifactText(choices.id),
      getArtifact(issue.primary_artifact_id), getArtifact(choices.id), getIssueDecisions(key),
    ]);
    const specLatest = Math.max(...(specArtifact.versions ?? []).map((version) => version.number));
    const decisionLatest = Math.max(...(decisionArtifact.versions ?? []).map((version) => version.number));
    return {
      specReady: !spec.unsettled && spec.version !== null && spec.version !== undefined && spec.version >= (specEdit.version?.number ?? Infinity) && spec.version === specLatest && spec.markdown.includes("Revised Spec requirement.") && (spec.asks ?? []).some((ask) => ask.block_id === "ship"),
      decisionReady: !decision.unsettled && decision.version !== null && decision.version !== undefined && decision.version >= (decisionEdit.version?.number ?? Infinity) && decision.version === decisionLatest && decision.markdown.includes("Use gRPC."),
      decisionIndexed: indexedDecisions.entries.some((entry) => entry.text.includes("Use gRPC.") && entry.shaped.some((link) => link.stale && link.to.block_id === "r1")),
    };
  }, { intervals: [50, 50, 100, 200, 500] }).toEqual({ specReady: true, decisionReady: true, decisionIndexed: true });
  const [spec, decision] = await Promise.all([getArtifactText(issue.primary_artifact_id), getArtifactText(choices.id)]);
  if (specEdit.version === null || specEdit.version === undefined || decisionEdit.version === null || decisionEdit.version === undefined || spec.version === null || spec.version === undefined || decision.version === null || decision.version === undefined) {
    throw new Error("The final indexed seed has no committed version.");
  }
  return {
    key, document: issue.primary_artifact_id, choices: choices.id, ship, open: open.id, outside: outside.id,
    finalSpecVersion: spec.version, finalDecisionVersion: decision.version,
    specEditVersion: specEdit.version.number, decisionEditVersion: decisionEdit.version.number,
    readyAt: Date.now(),
  };
}

export async function scopedSnapshot(page: Page) {
  return page.evaluate(() => {
    if (window.__i7396Scoped === undefined) throw new Error("The scoped observer diagnostic was not built.");
    return window.__i7396Scoped.snapshot();
  });
}

export async function untilScopedAnswers(page: Page) {
  await expect.poll(async () => (await scopedSnapshot(page))?.queries.map((query) => ({ status: query.status, fetchStatus: query.fetchStatus }))).toEqual([
    { status: "success", fetchStatus: "idle" },
    { status: "success", fetchStatus: "idle" },
  ]);
}

export function assertInitialScopedData(snapshot: ScopedSnapshot | null, seed: ScopedSeed) {
  expect(snapshot?.asks?.map((ask) => ask.id)).toContain(seed.open);
  expect(snapshot?.asks?.map((ask) => ask.id)).not.toContain(seed.outside);
  expect(snapshot?.asks?.find((ask) => ask.block_id === "ship")?.question).toBe("Should we ship now?");
  expect(snapshot?.decisions?.entries).toHaveLength(1);
  expect(snapshot?.staleBlocks).toContain("r1");
  expect(snapshot?.queries.map((query) => query.queryKey)).toEqual([
    ["asks", seed.key, "document", seed.document, "include-open"],
    ["decisions", seed.key, "spec-marks"],
  ]);
}

export function assertScopedRequests(requests: readonly string[], seed: ScopedSeed, count: number) {
  const asks = `/api/v1/issues/${seed.key}/asks?state=all&document=${seed.document}&include_issue_open=1`;
  const decisions = `/api/v1/issues/${seed.key}/decisions?view=spec-marks`;
  expect(requests).toHaveLength(count * 2);
  expect(requests.filter((url) => url === asks)).toHaveLength(count);
  expect(requests.filter((url) => url === decisions)).toHaveLength(count);
}

export async function answerScopedShip(seed: ScopedSeed) {
  const ship = (await listIssueAsks(seed.key)).find((ask) => ask.id === seed.ship.id);
  if (ship === undefined) throw new Error("The indexed ship ask is absent.");
  return answerAsk(ship.id, { expected_edited_at: ship.edited_at, selected: ["Yes"], text: "Ship after both scoped projections refresh." });
}

export async function assertChangedScopedData(page: Page, seed: ScopedSeed) {
  await expect.poll(async () => {
    const snapshot = await scopedSnapshot(page);
    const ask = snapshot?.asks?.find((row: AskWithTrees) => row.id === seed.ship.id);
    const decision = snapshot?.decisions?.entries?.find((row) => row.kind !== "agent" && row.selected?.includes("Yes"));
    return { askState: ask?.state, askSelected: ask?.answer?.selected, decisionState: decision?.answer_state, decisionSelected: decision?.selected };
  }).toEqual({ askState: "answered", askSelected: ["Yes"], decisionState: "answered", decisionSelected: ["Yes"] });
  await page.clock.runFor(1);
  await expect(page.getByTestId("i7396-scoped-data")).toContainText("Ship after both scoped projections refresh.");
}

export async function installReplayControl(page: Page, replayComplete: boolean) {
  let armed = false;
  let held: WebSocketRoute | undefined;
  const release = Promise.withResolvers<void>();
  const frames: { readonly connection: number; readonly original: Record<string, unknown>; readonly delivered: Record<string, unknown> }[] = [];
  let connections = 0;
  await page.routeWebSocket(isLiveSocketUrl, async (route) => {
    connections += 1;
    const connection = connections;
    if (armed) {
      held = route;
      await release.promise;
    }
    const server = route.connectToServer();
    server.onClose((code, reason) => route.close({ ...(code === undefined ? {} : { code }), ...(reason === undefined ? {} : { reason }) }));
    server.onMessage((raw) => {
      const frame = JSON.parse(String(raw)) as Record<string, unknown>;
      if (armed && frame.type === "events_start" && !replayComplete) {
        frames.push({ connection, original: frame, delivered: { ...frame, replay_complete: false } });
        route.send(JSON.stringify({ ...frame, replay_complete: false }));
      } else {
        frames.push({ connection, original: frame, delivered: frame });
        route.send(raw);
      }
    });
  });
  return {
    frames,
    async rotate() {
      armed = true;
      await rotateLiveSockets();
      await expect.poll(async () => {
        await page.clock.runFor(250);
        return held !== undefined;
      }).toBe(true);
      release.resolve();
      await expect.poll(() => frames.some(({ connection, delivered }) => connection >= 2 && delivered.type === "events_start" && delivered.replay_complete === replayComplete)).toBe(true);
    },
  };
}
