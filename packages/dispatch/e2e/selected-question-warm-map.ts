import { randomUUID } from "node:crypto";

import { baseUrl, createProject, userHeaders } from "./api";
import { setHidden } from "./doc-links-page";
import type { DispatchProcess } from "./harness-processes";
import { pinnedTo } from "./harness-processes";
import type {
  MapSource,
  SelectedQuestionDecodeControl,
  SelectedQuestionDrawnCheck,
  SelectedQuestionException,
  SelectedQuestionFault,
  SelectedQuestionResponseWindow,
} from "./selected-question-links";
import {
  assertSelectedQuestionSurface,
  DECODE_CONTROL_HEADER,
  dropSelectedQuestionTextControl,
  expectSelectedQuestionSurfaceText,
  hasActiveDecodeControls,
  hideSelectedQuestionReferenceControl,
  installSelectedQuestionDecodeControl,
  logicalReads,
  mapSource,
  markSelectedQuestionResponses,
  record,
  releaseAfter,
  releaseAll,
  seedSelectedQuestionSurface,
  selectedQuestionFailures,
  selectedQuestionResponseWindow,
  selectedQuestionSurfaceBody,
  selectedQuestionSurfacePath,
  selectedQuestionSurfaceTextProblems,
  setSelectedQuestionSurfaceMissing,
  setSelectedQuestionSurfaceReserved,
  sourceRefusal,
  watchSelectedQuestionSurface,
} from "./selected-question-links";
import { navigateInApp } from "./sends";
import { settledValue } from "./settled";
import type { Page, Response, TestInfo } from "./test";
import { expect } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";
import { moveClockUntil, recordWireReads } from "./wire-reads";

const MAP_PATHS = [
  "/api/v1/references/questions",
  "/api/v2/asks",
  "/api/v1/reference-reads",
  "/api/v2/reference-reads",
];
const MAP_OBSERVER_STATE_KEY = "__selectedQuestionMapObserverState";

async function refreshMaps(project: string, destination: DispatchProcess): Promise<void> {
  const response = await fetch(new URL(`/api/v2/projects/${project}/access`, baseUrl), {
    method: "PUT",
    headers: {
      ...(await userHeaders("alice", destination)),
      ...pinnedTo(destination),
      "Content-Type": "application/json",
    },
    body: JSON.stringify({ visibility: "public" }),
  });
  expect(response.status, "the real access writer publishes the map refresh").toBe(200);
  expect(await response.json()).toMatchObject({ project, visibility: "public" });
}

interface MapErrorObserver {
  errors(): Promise<{ readonly kind: string; readonly path: string }[]>;
  stop(): Promise<void>;
}

async function installMapErrorObserver(page: Page, source: string): Promise<MapErrorObserver> {
  const observerId = randomUUID();
  await page.evaluate(
    ({ id, sourceUrl, stateKey }) => {
      interface ObserverState {
        readonly activeId: string;
        readonly errors: { readonly kind: string; readonly path: string }[];
        readonly originalFetch: typeof window.fetch;
        readonly originalJson: typeof Response.prototype.json;
        readonly wrappedFetch: typeof window.fetch;
        readonly wrappedJson: typeof Response.prototype.json;
      }
      const existing = Reflect.get(window, stateKey) as ObserverState | undefined;
      if (existing !== undefined) {
        if (window.fetch === existing.wrappedFetch) window.fetch = existing.originalFetch;
        if (Response.prototype.json === existing.wrappedJson)
          Response.prototype.json = existing.originalJson;
        Reflect.deleteProperty(window, stateKey);
      }
      const originalFetch = window.fetch;
      const originalJson = Response.prototype.json;
      const errors: { readonly kind: string; readonly path: string }[] = [];
      const readHeader = `X-Selected-Map-Read-${id}`;
      const wrappedFetch = new Proxy(originalFetch, {
        async apply(
          target,
          thisArg,
          [input, init]: Parameters<typeof window.fetch>
        ): Promise<globalThis.Response> {
          const path = new URL(input instanceof Request ? input.url : String(input), location.href);
          const logical = /^\/api\/v[12]\/reference-reads$/u.test(path.pathname)
            ? path.searchParams.getAll("read").map((read) => new URL(read, path).href)
            : [path.href];
          if (!logical.includes(sourceUrl)) return Reflect.apply(target, thisArg, [input, init]);
          try {
            const response: globalThis.Response = await Reflect.apply(target, thisArg, [
              input,
              init,
            ]);
            const headers = new Headers(response.headers);
            headers.set(readHeader, path.href);
            return new Response(response.body, {
              headers,
              status: response.status,
              statusText: response.statusText,
            });
          } catch (error) {
            errors.push({ kind: "transport", path: path.href });
            throw error;
          }
        },
      });
      const wrappedJson: typeof Response.prototype.json = async function (
        this: globalThis.Response
      ) {
        try {
          return await originalJson.call(this);
        } catch (error) {
          const path = this.headers.get(readHeader);
          if (path !== null && error instanceof SyntaxError) {
            errors.push({ kind: "malformed", path });
          }
          throw error;
        }
      };
      const state: ObserverState = {
        activeId: id,
        errors,
        originalFetch,
        originalJson,
        wrappedFetch,
        wrappedJson,
      };
      Reflect.set(window, stateKey, state);
      window.fetch = wrappedFetch;
      Response.prototype.json = wrappedJson;
    },
    { id: observerId, sourceUrl: source, stateKey: MAP_OBSERVER_STATE_KEY }
  );
  return {
    async errors(): Promise<{ readonly kind: string; readonly path: string }[]> {
      if (page.isClosed()) return [];
      return page.evaluate(
        ({ id, stateKey }) => {
          const state = Reflect.get(window, stateKey) as
            | { activeId: string; errors: { kind: string; path: string }[] }
            | undefined;
          return state?.activeId === id ? [...state.errors] : [];
        },
        { id: observerId, stateKey: MAP_OBSERVER_STATE_KEY }
      );
    },
    async stop(): Promise<void> {
      if (page.isClosed()) return;
      await page.evaluate(
        ({ id, stateKey }) => {
          const state = Reflect.get(window, stateKey) as
            | {
                readonly activeId: string;
                readonly originalFetch: typeof window.fetch;
                readonly originalJson: typeof Response.prototype.json;
                readonly wrappedFetch: typeof window.fetch;
                readonly wrappedJson: typeof Response.prototype.json;
              }
            | undefined;
          if (state?.activeId !== id) return;
          if (window.fetch === state.wrappedFetch) window.fetch = state.originalFetch;
          if (Response.prototype.json === state.wrappedJson)
            Response.prototype.json = state.originalJson;
          Reflect.deleteProperty(window, stateKey);
        },
        { id: observerId, stateKey: MAP_OBSERVER_STATE_KEY }
      );
    },
  };
}

function logicalMaps(urls: readonly string[]): MapSource[] {
  return urls.flatMap((read) => {
    const source = mapSource(new URL(read));
    return source === undefined ? [] : [source];
  });
}

interface CapturedMap {
  readonly url: string;
  readonly status: number;
  readonly headers: readonly { readonly name: string; readonly value: string }[];
  readonly rawBody: string;
  readonly inner: readonly {
    readonly read: string;
    readonly status: number;
    readonly retryAfter: unknown;
    readonly body: unknown;
  }[];
  readonly delivery: SelectedQuestionFault;
}

export interface SelectedQuestionWarmSeam {
  readonly destination: DispatchProcess;
  beforeLoad(): Promise<void>;
  switchAPI(startingResponses: SelectedQuestionResponseWindow): Promise<void>;
}

export async function proveSelectedQuestionWarmMap(
  page: Page,
  info: TestInfo,
  project: string,
  reader: "alice" | "bob",
  exception: SelectedQuestionException,
  fault: SelectedQuestionFault | undefined,
  seam: SelectedQuestionWarmSeam
) {
  const fixture = await seedSelectedQuestionSurface("comment-body", project);
  const refreshProject = `${project}R`;
  await createProject({ key: refreshProject, name: "Map refresh signal" }, { login: "alice" });
  const traffic = await watchLoad(page);
  const wire = await recordWireReads(page);
  const session = await page.context().newCDPSession(page);
  const pending: Promise<void>[] = [];
  const captured: CapturedMap[] = [];
  const observed = watchSelectedQuestionSurface(page, fixture);
  let intervalFrom = markSelectedQuestionResponses(observed);
  const intervals: {
    readonly phase: string;
    readonly from: number;
    readonly to: number;
    readonly interrupted?: boolean;
  }[] = [];
  let openInterval = { phase: "starting-load", gap: false };
  const finishInterval = (
    phase: string,
    empty = false,
    interrupted = false
  ): SelectedQuestionResponseWindow => {
    const through = markSelectedQuestionResponses(observed);
    const window = selectedQuestionResponseWindow(observed, intervalFrom, through);
    intervals.push({
      phase,
      from: intervalFrom.requested,
      to: through.requested,
      ...(interrupted ? { interrupted: true } : {}),
    });
    intervalFrom = through;
    openInterval = { phase: `after-${phase}`, gap: true };
    if (empty)
      expect(
        window.requested,
        `${phase} permits no source, document, substitute or retry read`
      ).toEqual([]);
    return window;
  };
  let mapErrors: MapErrorObserver | undefined;
  let decodeControl: SelectedQuestionDecodeControl | undefined;
  let reserved = false;
  let missing = false;
  let armed: SelectedQuestionFault | undefined;
  let intercepting = false;
  const drainPending = async (): Promise<void> => {
    const failures: unknown[] = [];
    for (let cursor = 0; cursor < pending.length; ) {
      const batch = pending.slice(cursor);
      cursor = pending.length;
      for (const result of await Promise.allSettled(batch)) {
        if (result.status === "rejected") failures.push(result.reason);
      }
    }
    if (failures.length === 1) throw failures[0];
    if (failures.length > 1)
      throw selectedQuestionFailures(failures, "multiple warmed-map response observations failed");
  };
  let destinationActive = false;
  const transitions: unknown[] = [];
  const destinationETags: string[] = [];
  const onResponse = (response: Response) => {
    if (!destinationActive || response.status() !== 200) return;
    if (mapSource(new URL(response.url()))?.id !== fixture.source.id) return;
    pending.push(
      response.headerValue("etag").then((tag) => {
        if (tag !== null) destinationETags.push(tag);
      })
    );
  };
  page.on("response", onResponse);
  const intercept = async (paused: {
    requestId: string;
    request: { url: string };
    responseStatusCode?: number;
    responseHeaders?: { name: string; value: string }[];
  }) => {
    const url = new URL(paused.request.url);
    const requested = logicalReads(url);
    if (
      armed === undefined ||
      !requested.some((read) => mapSource(read)?.id === fixture.source.id)
    ) {
      await session.send("Fetch.continueRequest", { requestId: paused.requestId });
      return;
    }
    const leg = armed;
    armed = undefined;
    const raw = await session.send("Fetch.getResponseBody", { requestId: paused.requestId });
    const rawBody = raw.base64Encoded ? Buffer.from(raw.body, "base64").toString("utf8") : raw.body;
    expect(paused.responseStatusCode, "the fault captures the actual accepted outer response").toBe(
      200
    );
    const decoded: unknown = JSON.parse(rawBody);
    const wrapped = /^\/api\/v[12]\/reference-reads$/u.test(url.pathname);
    const members = wrapped ? record(decoded)?.items : undefined;
    if (wrapped) {
      expect(Array.isArray(members)).toBe(true);
      expect(members).toHaveLength(requested.length);
      for (const [index, member] of (members as unknown[]).entries()) {
        expect(new URL(String(record(member)?.read), url).href).toBe(requested[index]?.href);
      }
    }
    const candidates: (Record<string, unknown> | undefined)[] = wrapped
      ? (members as unknown[]).map(record)
      : [{ read: url.href, status: paused.responseStatusCode, body: decoded }];
    const selected = candidates.filter(
      (member) =>
        typeof member?.read === "string" &&
        mapSource(new URL(member.read, url))?.id === fixture.source.id
    );
    expect(selected).toHaveLength(1);
    expect(selected[0]?.status).toBe(200);
    expect(record(selected[0]?.body)?.document).toBe(fixture.document);
    captured.push({
      rawBody,
      delivery: leg,
      headers: paused.responseHeaders ?? [],
      status: paused.responseStatusCode ?? 0,
      url: url.href,
      inner: selected.map((member) => ({
        read: String(member?.read),
        status: Number(member?.status),
        retryAfter: member?.retry_after,
        body: structuredClone(member?.body),
      })),
    });
    if (leg === "transport") {
      await session.send("Fetch.failRequest", {
        requestId: paused.requestId,
        errorReason: "ConnectionFailed",
      });
      return;
    }
    const headers = [
      ...(paused.responseHeaders ?? []).filter(
        ({ name }) => !/^(?:content-length|content-encoding|cache-control)$/iu.test(name)
      ),
      { name: "Cache-Control", value: "no-store" },
    ];
    if (leg === "silent-decode") {
      if (decodeControl === undefined)
        throw new Error("the silent-decode fault has no active decode control");
      const fallback: unknown = JSON.parse(rawBody);
      if (wrapped) {
        const fallbackMembers = record(fallback)?.items;
        const target = Array.isArray(fallbackMembers)
          ? fallbackMembers
              .map(record)
              .find(
                (member) =>
                  typeof member?.read === "string" &&
                  mapSource(new URL(member.read, url))?.id === fixture.source.id
              )
          : undefined;
        if (target === undefined) throw new Error("the captured wrapper lost its selected member");
        target.body = { questions: [] };
      }
      const token = await decodeControl.register(wrapped ? fallback : { questions: [] });
      headers.push({ name: DECODE_CONTROL_HEADER, value: token });
    }
    await session.send("Fetch.fulfillRequest", {
      requestId: paused.requestId,
      responseCode: 200,
      responseHeaders: headers,
      body: Buffer.from(`${rawBody.slice(0, -1)}!`).toString("base64"),
    });
  };
  session.on("Fetch.requestPaused", (event) => {
    const task = intercept(event);
    pending.push(task);
    void task.catch(() => undefined);
  });
  return await releaseAfter(
    async () => {
      await session.send("Network.enable");
      await seam.beforeLoad();
      await navigateInApp(page, selectedQuestionSurfacePath(fixture));
      const drawn = await selectedQuestionSurfaceBody(page, fixture);
      const document = await page.evaluateHandle(() => window.document);
      const mounted = await drawn.body.elementHandle();
      if (mounted === null) throw new Error("the actual omitted HTTP source has no mounted text");
      const checkFor = (linked: boolean): SelectedQuestionDrawnCheck => ({
        async immediate(): Promise<string[]> {
          const problems = await selectedQuestionSurfaceTextProblems(drawn, fixture, linked);
          if (!(await document.evaluate((kept) => kept === window.document))) {
            problems.push("the browser document was replaced during map transitions");
          }
          if (!(await mounted.evaluate((kept) => kept.isConnected))) {
            problems.push(
              "the original mounted source element was detached during map transitions"
            );
          }
          return problems;
        },
        async ordinary(): Promise<void> {
          await expectSelectedQuestionSurfaceText(drawn, fixture, linked);
          expect(
            await document.evaluate((kept) => kept === window.document),
            "map transitions keep the same browser document"
          ).toBe(true);
          expect(
            await mounted.evaluate((kept) => kept.isConnected),
            "map transitions keep the original source mounted"
          ).toBe(true);
        },
      });
      await expectNothingLater(page, traffic, () => checkFor(true).ordinary());
      await wire.settle(MAP_PATHS);
      await observed.settled();
      await checkFor(true).ordinary();
      expect(
        await settledValue("the starting omitted source after all drains", () =>
          checkFor(true).immediate()
        ),
        "the starting omitted UI holds after all drains"
      ).toEqual([]);
      await observed.settled();
      const starting = finishInterval("starting-load");
      openInterval = { phase: "handoff", gap: false };
      await assertSelectedQuestionSurface(starting, fixture, fixture.document, "omitted");
      const source = starting.accepted.filter(
        (answer) => mapSource(new URL(answer.read))?.id === fixture.source.id
      );
      expect(source).toHaveLength(1);
      const initial = source[0];
      if (initial === undefined)
        throw new Error("the actual omission reader never consumed its source map");
      const sourceURL = initial.read;
      const wrapped = /^\/api\/v[12]\/reference-reads$/u.test(new URL(initial.outer).pathname);
      expect(
        initial.status,
        "the starting server warms this exact source map before the API switch"
      ).toBe(200);
      transitions.push({ phase: "starting-omitted-readable", observations: starting.evidence() });
      await seam.switchAPI(starting);
      const destinationFrom = markSelectedQuestionResponses(observed);
      const reads = selectedQuestionResponseWindow(observed, destinationFrom);
      traffic.reset();
      destinationActive = true;
      const errorObserver = await installMapErrorObserver(page, sourceURL);
      mapErrors = errorObserver;
      finishInterval("handoff", true);
      const settled = async (linked: boolean) => {
        await expectNothingLater(page, traffic, () => checkFor(linked).ordinary());
        await wire.settle(MAP_PATHS);
        await reads.settled();
        expect(
          reads.requested.filter((read) => mapSource(new URL(read)) === undefined),
          "map refreshes do not replace the accepted omitted source response"
        ).toEqual([]);
        expect(
          reads.requested
            .filter((read) => mapSource(new URL(read))?.id === fixture.source.id)
            .every((read) => read === sourceURL),
          "every refresh reads the original source-map identity"
        ).toBe(true);
        await checkFor(linked).ordinary();
        expect(
          await settledValue("the warmed source after all drains", () =>
            checkFor(linked).immediate()
          ),
          "final complete text, destination or absence, document and mounted source hold after all drains"
        ).toEqual([]);
      };
      const refresh = async (
        phase: string,
        linked: boolean,
        artifactLimit: "exactly-one" | "at-most-one" = "exactly-one"
      ) => {
        openInterval = { phase: `before-${phase}`, gap: true };
        finishInterval(`before-${phase}`, true);
        openInterval = { phase, gap: false };
        const before = reads.requested.length;
        const acceptedBefore = reads.accepted.length;
        const failedBefore = reads.evidence().failed.length;
        const unreadableBefore = reads.evidence().unreadable.length;
        await refreshMaps(refreshProject, seam.destination);
        await moveClockUntil(
          page,
          wire,
          {
            pathnames: MAP_PATHS,
            stepMs: 100,
            withinMs: 5_000,
            failure: () => `the real access event did not refresh source ${fixture.source.id}`,
          },
          () =>
            reads.requested
              .slice(before)
              .some((read) => mapSource(new URL(read))?.id === fixture.source.id)
        );
        await settled(linked);
        const phaseMaps = logicalMaps(reads.requested.slice(before));
        expect(
          phaseMaps.length,
          "every request recorded in this map refresh phase is a logical map read"
        ).toBe(reads.requested.slice(before).length);
        expect(
          phaseMaps.filter((item) => item.kind !== "artifact"),
          "one source read per deliberate refresh, without a retry"
        ).toEqual([{ id: fixture.source.id, kind: "comment" }]);
        const phaseArtifacts = phaseMaps.filter((item) => item.kind === "artifact");
        expect(
          phaseArtifacts.every((item) => item.id === fixture.document),
          "a refresh never requests a substitute document map"
        ).toBe(true);
        if (artifactLimit === "exactly-one")
          expect(phaseArtifacts).toEqual([{ id: fixture.document, kind: "artifact" }]);
        else
          expect(
            phaseArtifacts.length,
            "a transition reads its original document at most once"
          ).toBeLessThanOrEqual(1);
        if (phase === fault) {
          if (fault === "transport") {
            expect(
              reads.evidence().failed.slice(failedBefore).length,
              "transport fault records the failed map request"
            ).toBeGreaterThan(0);
          } else {
            expect(
              reads.evidence().unreadable.slice(unreadableBefore).length,
              "malformed wire body is recorded as unreadable"
            ).toBeGreaterThan(0);
          }
          expect(
            reads.accepted
              .slice(acceptedBefore)
              .filter((answer) => mapSource(new URL(answer.read))?.id === fixture.source.id)
          ).toEqual([]);
        } else {
          expect(reads.evidence().failed.slice(failedBefore)).toEqual([]);
          expect(reads.evidence().unreadable.slice(unreadableBefore)).toEqual([]);
          if (phase !== "selected-target-changed") {
            const answers = reads.accepted
              .slice(acceptedBefore)
              .filter((answer) => mapSource(new URL(answer.read))?.id === fixture.source.id);
            expect(
              answers,
              "successful refresh and recovery require this source's new accepted answer"
            ).toHaveLength(1);
            expect(answers[0]?.status).toBe(200);
            expect(record(answers[0]?.body)?.document).toBe(fixture.document);
          }
        }
        finishInterval(phase);
        transitions.push({ phase, observations: structuredClone(reads.evidence()) });
      };
      await session.send("Network.setExtraHTTPHeaders", {
        headers: { "Cache-Control": "no-cache", "If-None-Match": "" },
      });
      await refresh("destination-readable", true);
      await Promise.all(pending);
      const hadDestinationETag = destinationETags.length > 0;
      const mark = wire.mark();
      await session.send("Network.setExtraHTTPHeaders", {
        headers: { "Cache-Control": "no-cache" },
      });
      const acceptedFrom = reads.accepted.length;
      await refresh("destination-refreshed", true);
      const refreshed = reads.accepted
        .slice(acceptedFrom)
        .filter((answer) => mapSource(new URL(answer.read))?.id === fixture.source.id);
      expect(refreshed).toHaveLength(1);
      expect(refreshed[0]?.status).toBe(200);
      expect(record(refreshed[0]?.body)?.document).toBe(fixture.document);
      expect(
        /^\/api\/v[12]\/reference-reads$/u.test(
          new URL(refreshed[0]?.outer ?? "http://invalid.test").pathname
        ),
        "the mounted reader keeps its actual map transport"
      ).toBe(wrapped);
      if (!wrapped && hadDestinationETag) {
        expect(
          wire
            .answers(new URL(sourceURL).pathname, mark)
            .filter((read) => mapSource(read.url)?.id === fixture.source.id)
            .map((read) => read.status),
          "a direct conditional reader that received a destination ETag observes its actual wire 304 revalidation"
        ).toEqual([304]);
      }
      if (fault !== undefined) {
        const leg = fault;
        await releaseAfter(
          async () => {
            if (leg === "silent-decode")
              decodeControl = await installSelectedQuestionDecodeControl(page);
            intercepting = true;
            await session.send("Fetch.enable", {
              patterns: MAP_PATHS.map((path) => ({
                urlPattern: `*${path}*`,
                requestStage: "Response" as const,
              })),
            });
            await session.send("Network.setExtraHTTPHeaders", {
              headers: { "Cache-Control": "no-cache", "If-None-Match": "" },
            });
            armed = leg;
            await refresh(
              leg,
              leg !== "silent-decode",
              leg === "silent-decode" ? "at-most-one" : "exactly-one"
            );
            await Promise.all(pending);
            expect(captured).toHaveLength(1);
            if (leg === "silent-decode") {
              const obs = await decodeControl?.observation();
              expect(
                obs?.registered.length,
                "this installation registered its own decode control"
              ).toBeGreaterThan(0);
              expect(obs?.used, "this installation's exact decode control ran").toEqual(
                obs?.registered
              );
              const retainedProblems = await settledValue(
                "the silenced source after its decode control ran",
                () => checkFor(true).immediate()
              );
              expect(
                retainedProblems.length,
                "silencing a decode failure fails the ordinary retained-link predicate"
              ).toBeGreaterThan(0);
            } else {
              expect(await errorObserver.errors()).toContainEqual({
                kind: leg,
                path: captured[0]?.url,
              });
              await expect(
                reads.healthy(),
                "malformed and transport failures are not no-document verdicts"
              ).rejects.toThrow(leg === "transport" ? "transport failure" : "decode failure");
            }
          },
          () =>
            releaseAll([
              async () => {
                armed = undefined;
                await session.send("Fetch.disable");
                intercepting = false;
              },
              drainPending,
              async () => {
                await decodeControl?.stop();
                decodeControl = undefined;
              },
            ])
        );
        expect(
          await hasActiveDecodeControls(page),
          "stopping the warm-map fault control removes all active decode fallbacks and used flags"
        ).toBe(false);
        await refresh("fault-recovered", true, "at-most-one");
      }
      await session.send("Network.setExtraHTTPHeaders", {
        headers: { "Cache-Control": "no-cache" },
      });
      if (exception === "missing") {
        await setSelectedQuestionSurfaceMissing(fixture, true);
        missing = true;
      } else {
        await setSelectedQuestionSurfaceReserved(fixture, true);
        reserved = true;
      }
      const denied = exception === "missing" || reader === "bob";
      const from = reads.accepted.length;
      await refresh("selected-target-changed", !denied, "at-most-one");
      const refusal = reads.accepted
        .slice(from)
        .filter((answer) => mapSource(new URL(answer.read))?.id === fixture.source.id);
      expect(refusal).toHaveLength(1);
      if (denied) {
        openInterval = { phase: "refusal-focus", gap: false };
        sourceRefusal(refusal[0], { ...fixture.source, text: fixture.text });
        const count = reads.requested.length;
        const acceptedCount = reads.accepted.length;
        const failedCount = reads.evidence().failed.length;
        const unreadableCount = reads.evidence().unreadable.length;
        await dropSelectedQuestionTextControl(drawn.body, checkFor(false));
        await hideSelectedQuestionReferenceControl(drawn.body, checkFor(false));
        await setHidden(page, true);
        await setHidden(page, false);
        await settled(false);
        expect(
          logicalMaps(reads.requested.slice(count)),
          "focus after refusal makes neither a source retry nor an artifact or substitute lookup"
        ).toEqual([]);
        expect(
          reads.requested.slice(count),
          "focus after refusal issues no watched request"
        ).toEqual([]);
        expect(reads.accepted.slice(acceptedCount)).toEqual([]);
        expect(reads.evidence().failed.slice(failedCount)).toEqual([]);
        expect(reads.evidence().unreadable.slice(unreadableCount)).toEqual([]);
        finishInterval("refusal-focus", true);
        transitions.push({
          phase: "refusal-focus",
          observations: structuredClone(reads.evidence()),
        });
      } else {
        expect(refusal[0]?.status).toBe(200);
        expect(record(refusal[0]?.body)?.document).toBe(fixture.document);
      }
      if (reserved) {
        await setSelectedQuestionSurfaceReserved(fixture, false);
        reserved = false;
      }
      if (missing) {
        await setSelectedQuestionSurfaceMissing(fixture, false);
        missing = false;
      }
      const recoveredFrom = reads.accepted.length;
      await refresh("original-destination-restored", true, "at-most-one");
      expect(
        reads.accepted
          .slice(recoveredFrom)
          .filter((answer) => mapSource(new URL(answer.read))?.id === fixture.source.id)
          .map((answer) => record(answer.body)?.document)
      ).toEqual([fixture.document]);
      const allMaps = logicalMaps(reads.requested);
      const allSources = allMaps.filter((item) => item.kind !== "artifact");
      const allArtifacts = allMaps.filter((item) => item.kind === "artifact");
      const expectedPhases = fault === undefined ? 4 : 6;
      expect(
        allMaps.length,
        "every destination request recorded by the map watcher is a logical map read"
      ).toBe(reads.requested.length);
      expect(allSources, "one source read per deliberate refresh, no retry").toHaveLength(
        expectedPhases
      );
      expect(
        allSources.every((item) => item.kind === "comment" && item.id === fixture.source.id)
      ).toBe(true);
      expect(
        allArtifacts.every((item) => item.id === fixture.document),
        "every destination artifact map read targets the original selected document"
      ).toBe(true);
      const minArtifacts = fault === undefined || fault === "silent-decode" ? 2 : 3;
      expect(
        allArtifacts.length,
        "destination artifact map reads stay within exact phase bounds"
      ).toBeGreaterThanOrEqual(minArtifacts);
      expect(
        allArtifacts.length,
        "destination artifact map reads never exceed one per phase"
      ).toBeLessThanOrEqual(expectedPhases);
      return {
        captured,
        responses: reads,
        controls: {
          errorDistinct: fault === "malformed" || fault === "transport",
          silentDecodeRejected: fault === "silent-decode",
          completeTextRejected: denied,
          hiddenReferenceRejected: denied,
          staleMapCleared: denied,
        },
        restoration: {
          before: denied ? ("no-document" as const) : ("readable" as const),
          after: "original-destination" as const,
        },
        requestCounts: {
          logical: reads.requested.length,
          physical: traffic.total(),
          questionMaps: allMaps.length,
          sourceMaps: allSources.length,
        },
      };
    },
    () =>
      releaseAll([
        async () => {
          if (!openInterval.gap) finishInterval(openInterval.phase, false, true);
          openInterval = { phase: "final-settlement", gap: true };
        },
        async () => {
          armed = undefined;
          if (intercepting) {
            await session.send("Fetch.disable");
            intercepting = false;
          }
        },
        async () => {
          page.off("response", onResponse);
        },
        drainPending,
        async () => {
          await decodeControl?.stop();
        },
        async () => {
          await mapErrors?.stop();
        },
        () => observed.settled(),
        async () => {
          observed.stop();
        },
        async () => {
          finishInterval("final-settlement", true);
        },
        async () => {
          if (reserved) await setSelectedQuestionSurfaceReserved(fixture, false);
        },
        async () => {
          if (missing) await setSelectedQuestionSurfaceMissing(fixture, false);
        },
        () =>
          info.attach(
            `selected-question-omitted-map-${project}-${reader}-${exception}-${fault ?? "404"}-${randomUUID()}`,
            {
              body: JSON.stringify(
                {
                  captured,
                  destinationETags,
                  exception,
                  fault,
                  fixture,
                  observations: observed.evidence(),
                  intervals,
                  transitions,
                  wire: MAP_PATHS.flatMap((path) => wire.sent(path)),
                },
                null,
                2
              ),
              contentType: "application/json",
            }
          ),
        async () => {
          await session.detach();
        },
      ])
  );
}
