import { appendFileSync, mkdirSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";

import type { Ask, AskWithTrees, LiveEventFrame, LiveServerFrame } from "../web/src/api/types";
import type { ScopedSnapshot } from "../web/src/api/scoped-read-diagnostic";
import type { ScopedQueryTransition } from "../web/src/api/scoped-read-trace";
import {
  answerAsk,
  createAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifact,
  getArtifactText,
  getArtifactVersion,
  getIssueEvents,
  getIssueDecisions,
  listIssueAsks,
  rotateLiveSockets,
} from "./api";
import { indexedBlockAsk } from "./editor";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expect, type Page, type Request, type TestInfo, type WebSocketRoute } from "./test";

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
  if (frame.type !== "event" || typeof frame.event !== "object" || frame.event === null)
    return false;
  const event = frame.event;
  if (!("type" in event) || event.type !== type) return false;
  if ("issue_key" in event && event.issue_key === identity) return true;
  if (!("payload" in event) || typeof event.payload !== "object" || event.payload === null)
    return false;
  const payload = event.payload;
  return (
    ("id" in payload && payload.id === identity) ||
    ("artifact_id" in payload && payload.artifact_id === identity)
  );
}
export function observeScopedReads(
  page: Page,
  testInfo: TestInfo,
  issue: string
): ScopedObservation {
  const path = testInfo.outputPath("scoped-read-events.jsonl");
  let order = 0;
  const requests: string[] = [];
  const frames: {
    readonly at: number;
    readonly direction: string;
    readonly frame: Record<string, unknown>;
  }[] = [];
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
    if (message.text().startsWith("[i7396-scoped] "))
      record("browser-query", JSON.parse(message.text().slice("[i7396-scoped] ".length)));
  });
  page.on("pageerror", (error) =>
    record("pageerror", { message: error.message, stack: error.stack })
  );
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (!url.pathname.startsWith("/api/")) return;
    record("request", {
      method: request.method(),
      url: url.pathname + url.search,
      timing: request.timing(),
    });
    if (
      request.method() === "GET" &&
      ["/asks", "/decisions"].some((suffix) => url.pathname === `/api/v1/issues/${issue}${suffix}`)
    ) {
      requests.push(url.pathname + url.search);
      record("raw-scoped-request", { ordinal: requests.length, url: url.pathname + url.search });
    }
  });
  page.on("requestfailed", (request) =>
    record("requestfailed", {
      method: request.method(),
      url: request.url(),
      failure: request.failure(),
    })
  );
  page.on("response", (response) => {
    const url = new URL(response.url());
    if (
      url.pathname !== "/auth/whoami" &&
      !["/asks", "/decisions"].some((suffix) => url.pathname === `/api/v1/issues/${issue}${suffix}`)
    )
      return;
    const read = response.text().then(
      (body) => {
        record("scoped-response", {
          url: url.pathname + url.search,
          status: response.status(),
          body,
          timing: response.request().timing(),
        });
      },
      (error: unknown) => record("response-read-error", String(error))
    );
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
          record(
            "query-snapshot-final",
            await page.evaluate(() => window.__i7396Scoped?.snapshot() ?? null)
          );
        }
      } catch (error) {
        record("final-capture-error", String(error));
      }
      record("raw-scoped-requests-final", requests);
      try {
        await testInfo.attach("scoped read ordered causal sequence", {
          path,
          contentType: "application/x-ndjson",
        });
      } catch (error) {
        record("attachment-error", String(error));
      }
    },
  };
}

export async function traceScopedPage(page: Page) {
  await page.addInitScript(() => {
    window.__i7396ScopedTraceEnabled = true;
  });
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
  const { artifact: choices } = await createIssueArtifact(
    key,
    {
      name: "choices.md",
      content: `:::decision{#choice shaped="dispatch://${key}/spec#b-r1"}\nUse HTTP.\n:::\n`,
    },
    { as: "agent" }
  );
  await createIssueArtifact(
    key,
    {
      name: "unrelated.md",
      content: ":::decision{#unrelated}\nA decision on another matter.\n:::\n",
    },
    { as: "agent" }
  );
  const outside = await createAsk(key, {
    question: "An unrelated answered question?",
    options: [{ label: "Yes" }, { label: "No" }],
  });
  await answerAsk(outside.id, { expected_edited_at: null, selected: ["Yes"] });
  const open = await createAsk(key, { question: "An issue-wide open question?" });
  const specEdit = await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        { op: "replace", find: "Original Spec requirement.", with: "Revised Spec requirement." },
      ],
    },
    { as: "agent" }
  );
  const decisionEdit = await editArtifact(
    choices.id,
    {
      ops: [{ op: "replace", find: "Use HTTP.", with: "Use gRPC." }],
    },
    { as: "agent" }
  );
  expect(specEdit.version?.number).toBeDefined();
  expect(decisionEdit.version?.number).toBeDefined();
  const ship = await indexedBlockAsk(key, "ship");
  await expect
    .poll(
      async () => {
        const [spec, decision, specArtifact, decisionArtifact, indexedDecisions] =
          await Promise.all([
            getArtifactText(issue.primary_artifact_id),
            getArtifactText(choices.id),
            getArtifact(issue.primary_artifact_id),
            getArtifact(choices.id),
            getIssueDecisions(key),
          ]);
        const specLatest = Math.max(
          ...(specArtifact.versions ?? []).map((version) => version.number)
        );
        const decisionLatest = Math.max(
          ...(decisionArtifact.versions ?? []).map((version) => version.number)
        );
        return {
          specReady:
            !spec.unsettled &&
            spec.version !== null &&
            spec.version !== undefined &&
            spec.version >= (specEdit.version?.number ?? Infinity) &&
            spec.version === specLatest &&
            spec.markdown.includes("Revised Spec requirement.") &&
            (spec.asks ?? []).some((ask) => ask.block_id === "ship"),
          decisionReady:
            !decision.unsettled &&
            decision.version !== null &&
            decision.version !== undefined &&
            decision.version >= (decisionEdit.version?.number ?? Infinity) &&
            decision.version === decisionLatest &&
            decision.markdown.includes("Use gRPC."),
          decisionIndexed: indexedDecisions.entries.some(
            (entry) =>
              entry.text.includes("Use gRPC.") &&
              entry.shaped.some((link) => link.stale && link.to.block_id === "r1")
          ),
        };
      },
      { intervals: [50, 50, 100, 200, 500] }
    )
    .toEqual({ specReady: true, decisionReady: true, decisionIndexed: true });
  const [spec, decision] = await Promise.all([
    getArtifactText(issue.primary_artifact_id),
    getArtifactText(choices.id),
  ]);
  if (
    specEdit.version === null ||
    specEdit.version === undefined ||
    decisionEdit.version === null ||
    decisionEdit.version === undefined ||
    spec.version === null ||
    spec.version === undefined ||
    decision.version === null ||
    decision.version === undefined
  ) {
    throw new Error("The final indexed seed has no committed version.");
  }
  return {
    key,
    document: issue.primary_artifact_id,
    choices: choices.id,
    ship,
    open: open.id,
    outside: outside.id,
    finalSpecVersion: spec.version,
    finalDecisionVersion: decision.version,
    specEditVersion: specEdit.version.number,
    decisionEditVersion: decisionEdit.version.number,
    readyAt: Date.now(),
  };
}

export async function scopedSnapshot(page: Page) {
  return page.evaluate(() => {
    if (window.__i7396Scoped === undefined)
      throw new Error("The scoped observer diagnostic was not built.");
    return window.__i7396Scoped.snapshot();
  });
}

export async function untilScopedAnswers(page: Page) {
  await expect
    .poll(async () =>
      (await scopedSnapshot(page))?.queries.map((query) => ({
        status: query.status,
        fetchStatus: query.fetchStatus,
      }))
    )
    .toEqual([
      { status: "success", fetchStatus: "idle" },
      { status: "success", fetchStatus: "idle" },
    ]);
}

export function assertInitialScopedData(snapshot: ScopedSnapshot | null, seed: ScopedSeed) {
  expect(snapshot?.asks?.map((ask) => ask.id)).toContain(seed.open);
  expect(snapshot?.asks?.map((ask) => ask.id)).not.toContain(seed.outside);
  expect(snapshot?.asks?.find((ask) => ask.block_id === "ship")?.question).toBe(
    "Should we ship now?"
  );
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
  return answerAsk(ship.id, {
    expected_edited_at: ship.edited_at,
    selected: ["Yes"],
    text: "Ship after both scoped projections refresh.",
  });
}

export async function assertChangedScopedData(page: Page, seed: ScopedSeed) {
  await expect
    .poll(async () => {
      const snapshot = await scopedSnapshot(page);
      const ask = snapshot?.asks?.find((row: AskWithTrees) => row.id === seed.ship.id);
      const decision = snapshot?.decisions?.entries?.find(
        (row) => row.kind !== "agent" && row.selected?.includes("Yes")
      );
      return {
        askState: ask?.state,
        askSelected: ask?.answer?.selected,
        decisionState: decision?.answer_state,
        decisionSelected: decision?.selected,
      };
    })
    .toEqual({
      askState: "answered",
      askSelected: ["Yes"],
      decisionState: "answered",
      decisionSelected: ["Yes"],
    });
  await page.clock.runFor(1);
  await expect(page.getByTestId("i7396-scoped-data")).toContainText(
    "Ship after both scoped projections refresh."
  );
}

export async function installScopedAnswerPhases(
  page: Page,
  seed: ScopedSeed,
  diagnostic: ScopedObservation
) {
  await page.addInitScript(() => {
    window.__i7396ScopedPhasesEnabled = true;
  });
  diagnostic.record("answer-phases-source-binding", {
    originalDiagnosticCommit: "6fb2ae8c805dc1bd16840ff8bc07dae10567cb0b",
    originalDiagnosticTree: "192adda9eb11fecb645037c0ee9829dd1a6c1751",
    diagnosticCommit: process.env.DISPATCH_TASK_FORM_COMMIT ?? process.env.GITHUB_SHA ?? null,
    diagnosticTree: process.env.I7396_SCOPED_DIAGNOSTIC_TREE ?? null,
    diagnosticPatchSha256: process.env.I7396_SCOPED_PATCH_SHA256 ?? null,
  });
  const originals: {
    readonly ordinal: number;
    readonly connection: number;
    readonly receivedAt: number;
    readonly raw: string;
    readonly encoding: "utf8" | "base64";
    readonly frame: LiveServerFrame;
    deliveredAt?: number;
  }[] = [];
  const delivered: {
    ordinal: number;
    connection: number;
    raw: string;
    encoding: string;
    delayMs: number;
  }[] = [];
  const suffix: (() => void)[] = [];
  const reads: {
    readonly ordinal: number;
    readonly url: string;
    readonly startedAt: number;
    status?: number;
    finishedAt?: number;
    failure?: string;
  }[] = [];
  const byRequest = new Map<Request, (typeof reads)[number]>();
  let connections = 0;
  let armed = false;
  let holding = false;
  let released = false;
  let answerFrame: LiveEventFrame | undefined;
  let versionFrame: LiveEventFrame | undefined;
  let versionIdentity: { number: number; created_at: string } | undefined;
  let barrierOrdinal: number | undefined;
  let askComplete = false;
  let versionComplete = false;
  const asks = `/api/v1/issues/${seed.key}/asks?state=all&document=${seed.document}&include_issue_open=1`;
  const decisions = `/api/v1/issues/${seed.key}/decisions?view=spec-marks`;
  const askPhaseRequests = [asks, decisions, decisions, asks];
  const versionPhaseRequests = [...askPhaseRequests, decisions];
  const readState = () =>
    page.evaluate(() => ({
      browserAt: Date.now(),
      browserPerf: performance.now(),
      activity: window.__dispatchQueryActivity?.() ?? null,
      handled: window.__i7396ScopedHandled ?? [],
      transitions: window.__i7396ScopedQueryTransitions ?? [],
      snapshot: window.__i7396Scoped?.snapshot() ?? null,
    }));
  const matchesVersion = (frame: LiveServerFrame) =>
    frame.type === "event" &&
    frame.event.type === "artifact.version" &&
    frame.event.issue_key === seed.key &&
    frame.event.payload.artifact_id === seed.document &&
    frame.event.payload.version.number === versionIdentity?.number &&
    frame.event.payload.version.created_at === versionIdentity?.created_at;
  const flush = (reason: string) => {
    released = true;
    holding = false;
    const retained = suffix.splice(0);
    diagnostic.record("answer-suffix-release", {
      reason,
      retained: retained.length,
      barrierOrdinal,
    });
    const errors: string[] = [];
    for (const forward of retained) {
      try {
        forward();
      } catch (error) {
        errors.push(String(error));
      }
    }
    diagnostic.record("answer-suffix-release-result", { reason, errors });
    if (errors.length > 0)
      throw new Error(`The ordered suffix could not be delivered: ${errors.join("; ")}`);
  };
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    const connection = ++connections;
    const server = route.connectToServer();
    route.onMessage((raw) => {
      diagnostic.record("answer-client-frame", {
        connection,
        raw: typeof raw === "string" ? raw : raw.toString("base64"),
        encoding: typeof raw === "string" ? "utf8" : "base64",
      });
      server.send(raw);
    });
    server.onClose((code, reason) => {
      const close = () => {
        diagnostic.record("answer-server-close-delivered", { connection, code, reason });
        route.close({
          ...(code === undefined ? {} : { code }),
          ...(reason === undefined ? {} : { reason }),
        });
      };
      diagnostic.record("answer-server-close-original", {
        connection,
        code,
        reason,
        retained: holding,
      });
      if (holding) suffix.push(close);
      else close();
    });
    server.onMessage((raw) => {
      const frame = JSON.parse(String(raw)) as LiveServerFrame;
      const original: (typeof originals)[number] = {
        ordinal: originals.length + 1,
        connection,
        receivedAt: Date.now(),
        raw: typeof raw === "string" ? raw : raw.toString("base64"),
        encoding: typeof raw === "string" ? "utf8" : "base64",
        frame,
      };
      originals.push(original);
      diagnostic.record("answer-original-frame", original);
      if (
        armed &&
        frame.type === "event" &&
        frame.event.type === "ask.answered" &&
        frame.event.issue_key === seed.key &&
        frame.event.payload.id === seed.ship.id
      ) {
        answerFrame = frame;
      }
      if (
        armed &&
        !released &&
        frame.type === "event" &&
        frame.event.type === "artifact.version" &&
        frame.event.issue_key === seed.key &&
        frame.event.payload.artifact_id === seed.document &&
        frame.event.payload.version.number > seed.finalSpecVersion
      ) {
        if (!holding) {
          holding = true;
          barrierOrdinal = original.ordinal;
          diagnostic.record("answer-version-identity-barrier", original);
        }
      }
      const forward = () => {
        if (original.deliveredAt !== undefined)
          throw new Error(`Frame ${original.ordinal} was already delivered.`);
        route.send(raw);
        original.deliveredAt = Date.now();
        const delivery = {
          ordinal: original.ordinal,
          connection,
          raw: original.raw,
          encoding: original.encoding,
          delayMs: original.deliveredAt - original.receivedAt,
        };
        delivered.push(delivery);
        diagnostic.record("answer-delivered-frame", delivery);
      };
      if (holding) suffix.push(forward);
      else forward();
    });
  });
  page.on("request", (request) => {
    const url = new URL(request.url());
    const path = url.pathname + url.search;
    if (request.method() !== "GET" || ![asks, decisions].includes(path)) return;
    const read = { ordinal: reads.length + 1, url: path, startedAt: Date.now() };
    reads.push(read);
    byRequest.set(request, read);
  });
  page.on("response", (response) => {
    const read = byRequest.get(response.request());
    if (read !== undefined) read.status = response.status();
  });
  page.on("requestfinished", (request) => {
    const read = byRequest.get(request);
    if (read === undefined) return;
    read.finishedAt = Date.now();
    diagnostic.record("answer-requestfinished", { ...read, timing: request.timing() });
  });
  page.on("requestfailed", (request) => {
    const read = byRequest.get(request);
    if (read === undefined) return;
    read.failure = request.failure()?.errorText ?? "Request failed";
    diagnostic.record("answer-requestfailed", read);
  });
  const untilHandled = async (expected: LiveEventFrame) => {
    await expect
      .poll(async () =>
        (await readState()).handled.some(
          (entry) =>
            entry.kind === "event" &&
            entry.id === expected.id &&
            JSON.stringify(entry.event) === JSON.stringify(expected.event)
        )
      )
      .toBe(true);
    const witness = (await readState()).handled.find(
      (entry) =>
        entry.kind === "event" &&
        entry.id === expected.id &&
        JSON.stringify(entry.event) === JSON.stringify(expected.event)
    );
    if (witness === undefined)
      throw new Error(`Event ${expected.id} has no application-handler witness.`);
    expect(witness.cursor).toBe(expected.id);
    return witness;
  };
  const untilDeliveredHandled = async () => {
    await expect
      .poll(async () => {
        const handled = (await readState()).handled.filter((entry) => entry.kind === "event");
        const expected = originals.filter(
          (frame) => frame.deliveredAt !== undefined && frame.frame.type === "event"
        );
        return (
          expected.every((original, index) => {
            const frame = original.frame as LiveEventFrame;
            return (
              handled[index]?.id === frame.id &&
              JSON.stringify(handled[index]?.event) === JSON.stringify(frame.event)
            );
          }) && handled.length === expected.length
        );
      })
      .toBe(true);
  };
  const untilReadsFinished = async (count: number) => {
    await expect
      .poll(() => reads.filter((read) => read.finishedAt !== undefined).length)
      .toBe(count);
    expect(reads.map((read) => ({ status: read.status, failure: read.failure }))).toEqual(
      Array.from({ length: count }, () => ({ status: 200, failure: undefined }))
    );
  };
  const drain = async (phase: string, expectedRequests: readonly string[]) => {
    await untilDeliveredHandled();
    let advanced = 0;
    for (let step = 0; step <= 24; step += 1) {
      await expect
        .poll(async () => {
          const { activity } = await readState();
          if (reads.some((read) => read.failure !== undefined))
            throw new Error("A scoped phase request failed.");
          return (
            activity !== null &&
            activity.fetching === 0 &&
            activity.mutating === 0 &&
            reads.every((read) => read.finishedAt !== undefined)
          );
        })
        .toBe(true);
      const state = await readState();
      diagnostic.record("answer-phase-drain", { phase, step, advanced, ...state, reads });
      if (state.activity === null) throw new Error("The actual query-activity hook is absent.");
      if (state.activity.owed === 0 && state.activity.scheduled === 0) {
        expect(state.activity).toEqual({ fetching: 0, mutating: 0, owed: 0, scheduled: 0 });
        expect(diagnostic.requests).toEqual(expectedRequests);
        await untilReadsFinished(expectedRequests.length);
        await untilDeliveredHandled();
        const final = await readState();
        expect(final.activity).toEqual({ fetching: 0, mutating: 0, owed: 0, scheduled: 0 });
        expect(diagnostic.requests).toEqual(expectedRequests);
        return final;
      }
      const delta = state.activity.scheduled > 0 ? 1 : 100;
      if (step === 24 || advanced + delta > 2_000) break;
      await page.clock.runFor(delta);
      advanced += delta;
    }
    throw new Error(`${phase} did not drain within its finite page-clock steps.`);
  };
  const requireRefresh = (
    transitions: readonly ScopedQueryTransition[],
    after: number,
    queryKey: readonly string[]
  ) => {
    const changes = transitions.filter(
      (entry) => entry.order > after && JSON.stringify(entry.queryKey) === JSON.stringify(queryKey)
    );
    const invalidated = changes.find((entry) => entry.action === "invalidate");
    const fetched = changes.find(
      (entry) => entry.action === "fetch" && entry.order > (invalidated?.order ?? Infinity)
    );
    const succeeded = changes.find(
      (entry) => entry.action === "success" && entry.order > (fetched?.order ?? Infinity)
    );
    expect(invalidated).toBeDefined();
    expect(fetched).toBeDefined();
    expect(succeeded).toBeDefined();
    diagnostic.record("answer-phase-required-refresh", {
      queryKey,
      invalidated,
      fetched,
      succeeded,
    });
  };
  return {
    async untilReplayHandled() {
      await expect
        .poll(async () =>
          (await readState()).handled.some(
            (entry) => entry.kind === "start" && entry.replayComplete === true
          )
        )
        .toBe(true);
    },
    async answer() {
      armed = true;
      diagnostic.record("answer-phase-start", { phase: "ask-only", ...(await readState()) });
      const answer = await answerScopedShip(seed);
      expect(answer.id).toBe(seed.ship.id);
      expect(answer.state).toBe("answered");
      expect(answer.answer?.selected).toEqual(["Yes"]);
      await expect
        .poll(async () => {
          const text = await getArtifactText(seed.document);
          return (
            !text.unsettled &&
            text.version !== null &&
            text.version > seed.finalSpecVersion &&
            (text.asks ?? []).some(
              (ask) =>
                ask.block_id === "ship" &&
                ask.state === "answered" &&
                ask.answered_at === answer.answer?.at &&
                ask.selected?.includes("Yes") === true
            )
          );
        })
        .toBe(true);
      const artifact = await getArtifact(seed.document);
      const versions = (artifact.versions ?? []).filter(
        (version) => version.number > seed.finalSpecVersion
      );
      expect(versions).toHaveLength(1);
      const version = versions[0];
      if (version === undefined)
        throw new Error("The real answer has no dependent committed Spec version.");
      versionIdentity = { number: version.number, created_at: version.created_at };
      const content = await getArtifactVersion(seed.document, version.number);
      expect(content.created_at).toBe(version.created_at);
      expect(content.number).toBe(version.number);
      expect(content.markdown).toContain("Revised Spec requirement.");
      expect(content.markdown).toContain("Should we ship now?");
      diagnostic.record("answer-dependent-version-binding", {
        issue: seed.key,
        document: seed.document,
        answer,
        version,
        content,
      });
      await expect
        .poll(() => originals.filter(({ frame }) => matchesVersion(frame)).length)
        .toBe(1);
      const retained = originals.find(({ frame }) => matchesVersion(frame));
      if (retained === undefined || retained.frame.type !== "event")
        throw new Error("The bound version frame is absent.");
      versionFrame = retained.frame;
      expect(retained.ordinal).toBe(barrierOrdinal);
      expect(retained.deliveredAt).toBeUndefined();
      await expect.poll(() => answerFrame !== undefined).toBe(true);
      if (answerFrame === undefined) throw new Error("The real answer event is absent.");
      expect(BigInt(answerFrame.id)).toBeLessThan(BigInt(versionFrame.id));
      await untilHandled(answerFrame);
    },
    async finishAskPhase() {
      if (answerFrame === undefined || versionFrame === undefined)
        throw new Error("The two answer events are not bound.");
      const witness = await untilHandled(answerFrame);
      const state = await drain("ask-only", askPhaseRequests);
      expect(
        state.handled.some((entry) => entry.kind === "event" && entry.id === versionFrame?.id)
      ).toBe(false);
      expect(originals.find(({ frame }) => matchesVersion(frame))?.deliveredAt).toBeUndefined();
      expect(holding).toBe(true);
      requireRefresh(state.transitions, witness.order, [
        "asks",
        seed.key,
        "document",
        seed.document,
        "include-open",
      ]);
      requireRefresh(state.transitions, witness.order, ["decisions", seed.key, "spec-marks"]);
      askComplete = true;
      diagnostic.record("answer-phase-complete", {
        phase: "ask-only",
        answerWitness: witness,
        lastExpected: state.handled.at(-1),
        heldVersionId: versionFrame.id,
        ...state,
        reads,
      });
    },
    async releaseVersionPhase() {
      expect(askComplete).toBe(true);
      if (versionFrame === undefined) throw new Error("The dependent version has no identity.");
      diagnostic.record("answer-phase-start", {
        phase: "dependent-version",
        versionIdentity,
        ...(await readState()),
      });
      flush("dependent-version-phase");
      const witness = await untilHandled(versionFrame);
      await untilDeliveredHandled();
      await page.clock.runFor(100);
      const state = await drain("dependent-version", versionPhaseRequests);
      requireRefresh(state.transitions, witness.order, ["decisions", seed.key, "spec-marks"]);
      diagnostic.record("answer-version-refresh-finished", {
        versionWitness: witness,
        lastExpected: state.handled.at(-1),
        ...state,
        reads,
      });
    },
    async finishVersionPhase() {
      if (versionFrame === undefined) throw new Error("The dependent version has no identity.");
      const state = await drain("dependent-version-final", versionPhaseRequests);
      const witness = await untilHandled(versionFrame);
      expect(delivered.map(({ ordinal }) => ordinal)).toEqual(
        originals.map(({ ordinal }) => ordinal)
      );
      versionComplete = true;
      diagnostic.record("answer-phase-complete", {
        phase: "dependent-version",
        versionWitness: witness,
        lastExpected: state.handled.at(-1),
        ...state,
        reads,
      });
    },
    async cleanup() {
      let releaseError: unknown;
      try {
        flush("cleanup");
      } catch (error) {
        releaseError = error;
        versionComplete = false;
        diagnostic.record("answer-cleanup-release-error", String(error));
      } finally {
        diagnostic.record("answer-phases-outcome", {
          askComplete,
          versionComplete,
          incompletePhases: [
            !askComplete ? "ask-only" : null,
            !versionComplete ? "dependent-version" : null,
          ].filter((phase) => phase !== null),
          versionIdentity,
          barrierOrdinal,
          originals,
          delivered,
          reads,
          undeliveredOrdinals: originals
            .filter((frame) => frame.deliveredAt === undefined)
            .map(({ ordinal }) => ordinal),
        });
        if (!page.isClosed()) diagnostic.record("answer-cleanup-browser-state", await readState());
      }
      if (releaseError !== undefined) throw releaseError;
    },
  };
}

export async function installReplayControl(page: Page, replayComplete: boolean) {
  let armed = false;
  let held: WebSocketRoute | undefined;
  const release = Promise.withResolvers<void>();
  const frames: {
    readonly connection: number;
    readonly original: Record<string, unknown>;
    readonly delivered: Record<string, unknown>;
  }[] = [];
  let connections = 0;
  await page.routeWebSocket(isLiveSocketUrl, async (route) => {
    connections += 1;
    const connection = connections;
    if (armed) {
      held = route;
      await release.promise;
    }
    const server = route.connectToServer();
    server.onClose((code, reason) =>
      route.close({
        ...(code === undefined ? {} : { code }),
        ...(reason === undefined ? {} : { reason }),
      })
    );
    server.onMessage((raw) => {
      const frame = JSON.parse(String(raw)) as Record<string, unknown>;
      if (armed && frame.type === "events_start" && !replayComplete) {
        frames.push({
          connection,
          original: frame,
          delivered: { ...frame, replay_complete: false },
        });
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
      await expect
        .poll(async () => {
          await page.clock.runFor(250);
          return held !== undefined;
        })
        .toBe(true);
      release.resolve();
      await expect
        .poll(() =>
          frames.some(
            ({ connection, delivered }) =>
              connection >= 2 &&
              delivered.type === "events_start" &&
              delivered.replay_complete === replayComplete
          )
        )
        .toBe(true);
    },
  };
}
