import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { basename, isAbsolute, join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { type CDPSession, expect, type Page, type Request } from "@playwright/test";

import type { Artifact } from "../web/src/api/types";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import {
  type ChromeCallFrame,
  type ChromeStackTrace,
  enableNativeInitiatorStacks,
  NATIVE_STACK_LIMITS,
  type NativeInitiatorAncestry,
  nativeInitiatorStack,
} from "./backlink-count-native-stack";
import type { DrawnStamps } from "./drawn-watch";
import { webDistOf } from "./harness-processes";

const READ_LIMITS = {
  drawn_after_read_ms: "from the last re-read's answer to the drawn result",
  read_sent_ms: "from the save's answer to the first re-read the page sends",
  sign_ms: "from the click to the page showing it took the act",
} as const;

type PageClockKey = keyof typeof READ_LIMITS;
type ReviewedDocument = Pick<Artifact, "id" | "issue_key" | "project">;

/** Native evidence and the three intervals, in the document's performance.now() clock. */
export interface PageClockTimes {
  readonly limits: Readonly<Record<PageClockKey, number | null>>;
  readonly missing: Readonly<Partial<Record<PageClockKey, string>>>;
  readonly trace?: NativeClockTrace;
}

/** Observes before navigation, then times one Request changes submission. */
export interface PageClock {
  readonly observe: () => Promise<void>;
  readonly install: () => Promise<void>;
  readonly read: (drawn: DrawnStamps) => Promise<PageClockTimes>;
  readonly stop: () => Promise<void>;
}

interface RequestChangesRecord {
  readonly click: number | null;
  readonly closed: number | null;
  readonly document: string;
  readonly fault: string | null;
  readonly reason: string;
  readonly sign: number | null;
  readonly timeOrigin: number;
}

interface RequestChangesClockWindow extends Window {
  __dispatchRequestChangesClock?: {
    readonly record: RequestChangesRecord;
    readonly stop: () => void;
  };
}

interface SourceFrame {
  readonly ancestryDepth: number;
  readonly function: string;
  readonly url: string;
  readonly source: string | null;
  readonly line: number | null;
  readonly column: number | null;
  readonly verified: boolean;
}

interface NativeRequestTiming {
  readonly startTime: number;
  readonly domainLookupStart: number;
  readonly domainLookupEnd: number;
  readonly connectStart: number;
  readonly secureConnectionStart: number;
  readonly connectEnd: number;
  readonly requestStart: number;
  readonly responseStart: number;
  readonly responseEnd: number;
}

/** A Playwright Request identity, with its separately joined Chrome initiator record. */
export interface NativeRequestTrace {
  readonly id: number;
  readonly url: string;
  readonly method: string;
  readonly postData: string | null;
  readonly finished: boolean;
  readonly failed: string | null;
  readonly timing: NativeRequestTiming;
  readonly native: {
    readonly id: string;
    readonly startTime: number;
    readonly timingStartTime: number;
    readonly responseEnd: number | null;
    readonly timestamp: number;
    readonly wallTime: number;
    readonly loadingFinished: number | null;
    readonly requestTime: number | null;
    readonly initiator: string;
    readonly stack: readonly SourceFrame[];
    readonly ancestry: NativeInitiatorAncestry;
  } | null;
}

/** Standard network observations retained even when attribution is unresolved. */
export interface NativeClockTrace {
  readonly timeOrigin: number;
  readonly stackCapture: typeof NATIVE_STACK_LIMITS;
  readonly source: {
    readonly root: string;
    readonly file: string;
    readonly sha256: string;
    readonly callbackLine: number;
    readonly callLine: number;
    readonly refetch: {
      readonly file: string;
      readonly sha256: string;
      readonly callLine: number;
      readonly fetchLine: number;
      readonly followUpLine: number;
      readonly recurseLine: number;
      readonly transport: {
        readonly file: string;
        readonly sha256: string;
        readonly fetchLine: number;
      };
    };
  };
  observedBeforeDocument: boolean;
  readonly documentLoads: number;
  readonly problems: string[];
  readonly requests: NativeRequestTrace[];
  readonly unmatched: {
    readonly request: ChromeRequest;
    readonly response: ChromeResponseTrace | null;
    readonly loadingFinished: number | null;
    readonly loadingFinishedEvent: unknown;
  }[];
  attributed: number[];
}

export interface ChromeRequest {
  readonly requestId: string;
  readonly loaderId: string;
  readonly frameId?: string;
  readonly type?: string;
  readonly wallTime: number;
  readonly timestamp: number;
  readonly request: {
    readonly url: string;
    readonly method: string;
    readonly postData?: string;
    readonly hasPostData?: boolean;
  };
  readonly initiator: {
    readonly type: string;
    readonly stack?: ChromeStackTrace;
  };
}

/** Shared network-stack offsets, independent of a CDP session's wall-clock sample. */
export interface ChromeResponseTrace {
  readonly cached: boolean;
  readonly raw?: unknown;
  readonly timing: {
    readonly requestTime: number;
    readonly dnsStart: number;
    readonly dnsEnd: number;
    readonly connectStart: number;
    readonly sslStart: number;
    readonly connectEnd: number;
    readonly sendStart: number;
    readonly receiveHeadersEnd: number;
  } | null;
}

/** Joins only one exact request and response-timing fingerprint across native sessions. */
export function nativeRequestIdentity(
  request: Pick<NativeRequestTrace, "method" | "url" | "postData" | "timing">,
  candidates: readonly ChromeRequest[],
  responses: ReadonlyMap<string, ChromeResponseTrace>
): ChromeRequest | undefined {
  const matches = candidates.filter((event) => {
    const response = responses.get(event.requestId);
    const timing = response?.timing;
    return (
      response?.cached === false &&
      timing !== null &&
      timing !== undefined &&
      [
        request.timing.domainLookupStart,
        request.timing.domainLookupEnd,
        request.timing.connectStart,
        request.timing.secureConnectionStart,
        request.timing.connectEnd,
        request.timing.requestStart,
        request.timing.responseStart,
        timing.dnsStart,
        timing.dnsEnd,
        timing.connectStart,
        timing.sslStart,
        timing.connectEnd,
        timing.sendStart,
        timing.receiveHeadersEnd,
      ].every(Number.isFinite) &&
      event.request.method === request.method &&
      event.request.url === request.url &&
      (event.request.postData ?? null) === request.postData &&
      request.timing.domainLookupStart === timing.dnsStart &&
      request.timing.domainLookupEnd === timing.dnsEnd &&
      request.timing.connectStart === timing.connectStart &&
      request.timing.secureConnectionStart === timing.sslStart &&
      request.timing.connectEnd === timing.connectEnd &&
      request.timing.requestStart === timing.sendStart &&
      request.timing.responseStart === timing.receiveHeadersEnd
    );
  });
  return matches.length === 1 ? matches[0] : undefined;
}

interface SourceMap {
  readonly sources: readonly string[];
  readonly mappings: string;
}

const APPROVAL_SOURCE = "packages/dispatch/web/src/features/doc/ApprovalChip.tsx";
const LOCAL_SOURCE_ROOT = fileURLToPath(new URL("../web/src/", import.meta.url));
const QUERY_CLIENT_SOURCE = "packages/dispatch/web/src/api/query-client.ts";
const API_CLIENT_SOURCE = "packages/dispatch/web/src/api/client.ts";
const BASE64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

function originalFrame(
  map: SourceMap,
  wantedLine: number,
  wantedColumn: number
): Pick<SourceFrame, "source" | "line" | "column"> {
  let source = 0;
  let line = 0;
  let originalColumn = 0;
  let generatedLine = 0;
  for (const generated of map.mappings.split(";")) {
    let column = 0;
    let found: Pick<SourceFrame, "source" | "line" | "column"> = {
      column: null,
      line: null,
      source: null,
    };
    for (const segment of generated === "" ? [] : generated.split(",")) {
      const values: number[] = [];
      let value = 0;
      let shift = 0;
      for (const character of segment) {
        const digit = BASE64.indexOf(character);
        if (digit < 0) throw new Error("The source map has an invalid base64 digit");
        value += (digit & 31) * 2 ** shift;
        if ((digit & 32) !== 0) {
          shift += 5;
        } else {
          const magnitude = Math.floor(value / 2);
          values.push(value % 2 === 1 ? -magnitude : magnitude);
          value = 0;
          shift = 0;
        }
      }
      if (shift !== 0 || ![1, 4, 5].includes(values.length)) {
        throw new Error("The source map has an incomplete mapping segment");
      }
      const [columnDelta = 0, sourceDelta = 0, lineDelta = 0, originalColumnDelta = 0] = values;
      column += columnDelta;
      source += sourceDelta;
      line += lineDelta;
      originalColumn += originalColumnDelta;
      if (generatedLine === wantedLine && column <= wantedColumn) {
        found =
          values.length < 4
            ? { column: null, line: null, source: null }
            : { column: originalColumn, line: line + 1, source: map.sources[source] ?? null };
      }
    }
    if (generatedLine === wantedLine) return found;
    generatedLine += 1;
  }
  return { column: null, line: null, source: null };
}

export function requestChangesSource(
  sourceRoot: string = LOCAL_SOURCE_ROOT
): Pick<NativeClockTrace, "source" | "problems"> {
  if (!isAbsolute(sourceRoot))
    throw new Error("The Request changes source root must be an absolute web/src directory");
  const problems: string[] = [];
  const sourceBytes = readFileSync(join(sourceRoot, "features/doc/ApprovalChip.tsx"), "utf8");
  const sourceLines = sourceBytes.split("\n");
  const callbacks = sourceLines.flatMap((line, index) =>
    /^\s+onSuccess:/.test(line) ? [index] : []
  );
  const callback = callbacks[0] ?? -1;
  const call = sourceLines.findIndex(
    (line, index) =>
      index > callback &&
      index < callback + 12 &&
      line.trim() === "queryClient.invalidateQueries({ queryKey })"
  );
  if (callbacks.length !== 1 || call < 0)
    problems.push("ApprovalChip's unique onSuccess invalidation callsite is absent");
  const refetchBytes = readFileSync(join(sourceRoot, "api/query-client.ts"), "utf8");
  const transportBytes = readFileSync(join(sourceRoot, "api/client.ts"), "utf8");
  const uniqueLine = (lines: readonly string[], statement: string): number => {
    const matches = lines.flatMap((line, index) => (line.trim() === statement ? [index + 1] : []));
    if (matches.length !== 1) {
      problems.push(`No unique awaited-read source statement matches ${statement}`);
      return 0;
    }
    return matches[0] ?? 0;
  };
  const refetchLines = refetchBytes.split("\n");
  return {
    problems,
    source: {
      root: sourceRoot,
      callbackLine: callback + 1,
      callLine: call + 1,
      file: APPROVAL_SOURCE,
      sha256: createHash("sha256").update(sourceBytes).digest("hex"),
      refetch: {
        file: QUERY_CLIENT_SOURCE,
        sha256: createHash("sha256").update(refetchBytes).digest("hex"),
        callLine: uniqueLine(refetchLines, "const ended = this.#refetch(query, options);"),
        fetchLine: uniqueLine(
          refetchLines,
          "const fetched = query.fetch(undefined, { ...options, cancelRefetch: false });"
        ),
        followUpLine: uniqueLine(refetchLines, ".then(() => {"),
        recurseLine: uniqueLine(refetchLines, "return this.#refetch(query, options);"),
        transport: {
          file: API_CLIENT_SOURCE,
          sha256: createHash("sha256").update(transportBytes).digest("hex"),
          fetchLine: uniqueLine(
            transportBytes.split("\n"),
            "(...args) => Promise.resolve().then(() => fetch(...args)),"
          ),
        },
      },
    },
  };
}

/** Uses Request.timing() after requestfinished, never callback arrival or response headers. */
export function requestChangesClock(
  page: Page,
  reviewed: ReviewedDocument,
  sourceRoot: string = LOCAL_SOURCE_ROOT
): PageClock {
  const requests = new Map<
    Request,
    { readonly id: number; finished: boolean; failed: string | null }
  >();
  const chrome: ChromeRequest[] = [];
  const ancestries = new Map<ChromeRequest, Promise<NativeInitiatorAncestry>>();
  const responses = new Map<string, ChromeResponseTrace>();
  const completed = new Map<string, number>();
  const completionEvents = new Map<string, unknown>();
  const scripts = new Map<string, Request[]>();
  const documents = new Set<string>();
  const problems: string[] = [];
  let session: CDPSession | undefined;
  let observedBeforeDocument = false;
  let stopped = false;
  let installed = false;
  const onRequest = (request: Request) => {
    const url = new URL(request.url());
    if (url.pathname.startsWith("/api/")) {
      requests.set(request, { failed: null, finished: false, id: requests.size + 1 });
    } else if (request.resourceType() === "script") {
      const entries = scripts.get(request.url()) ?? [];
      entries.push(request);
      scripts.set(request.url(), entries);
    }
  };
  const onFinished = (request: Request) => {
    const entry = requests.get(request);
    if (entry !== undefined) entry.finished = true;
  };
  const onFailed = (request: Request) => {
    const entry = requests.get(request);
    if (entry !== undefined) entry.failed = request.failure()?.errorText ?? "Request failed";
  };
  const onChromeRequest = (event: ChromeRequest) => {
    if (event.type === "Document") documents.add(event.loaderId);
    if (!new URL(event.request.url).pathname.startsWith("/api/")) return;
    chrome.push(event);
    if (event.request.method === "GET" && relevantRead(new URL(event.request.url), reviewed)) {
      ancestries.set(
        event,
        nativeInitiatorStack(event.initiator.stack, async (stackTraceId) => {
          if (session === undefined) throw new Error("The native parent lookup has no CDP session");
          return (await session.send("Debugger.getStackTrace", { stackTraceId })).stackTrace;
        })
      );
    }
  };
  const stop = async () => {
    if (stopped) return;
    stopped = true;
    page.off("request", onRequest);
    page.off("requestfinished", onFinished);
    page.off("requestfailed", onFailed);
    try {
      if (installed && !page.isClosed()) {
        await page.evaluate(() => {
          const held = window as RequestChangesClockWindow;
          held.__dispatchRequestChangesClock?.stop();
          delete held.__dispatchRequestChangesClock;
        });
      }
    } finally {
      await session?.detach();
    }
  };
  return {
    observe: async () => {
      if (session !== undefined)
        throw new Error("Request changes network observation is already installed");
      page.on("request", onRequest);
      page.on("requestfinished", onFinished);
      page.on("requestfailed", onFailed);
      session = await page.context().newCDPSession(page);
      session.on("Network.requestWillBeSent", onChromeRequest);
      session.on("Network.responseReceived", (event) => {
        responses.set(event.requestId, {
          cached:
            event.response.fromDiskCache === true || event.response.fromServiceWorker === true,
          raw: event,
          timing: event.response.timing ?? null,
        });
      });
      session.on("Network.loadingFinished", (event) => {
        completed.set(event.requestId, event.timestamp);
        completionEvents.set(event.requestId, event);
      });
      await enableNativeInitiatorStacks(session);
      await session.send("Network.enable", { maxPostDataSize: 1_048_576 });
    },
    install: async () => {
      if (session === undefined) throw new Error("Observe Request changes before loading the page");
      const { frameTree } = await session.send("Page.getFrameTree");
      observedBeforeDocument = documents.has(frameTree.frame.loaderId);
      await page.evaluate(
        ({ close }) => {
          const named = '[role="dialog"][aria-label="Request changes"]';
          const dialog = document.querySelector(named);
          const reason = dialog?.querySelector('textarea[aria-label="Reason"]');
          if (dialog === null || !(reason instanceof HTMLTextAreaElement)) {
            throw new Error("No Request changes dialog with a Reason box is open to time");
          }
          const record = {
            click: null as number | null,
            closed: null as number | null,
            document: location.href,
            fault: null as string | null,
            reason: reason.value.trim(),
            sign: null as number | null,
            timeOrigin: performance.timeOrigin,
          };
          const signed = () =>
            reason.readOnly &&
            [...dialog.querySelectorAll("button")].some(
              (button) => button.textContent?.trim() === close
            );
          const onClick = (event: MouseEvent) => {
            const button = event.target instanceof Element ? event.target.closest("button") : null;
            if (
              record.click === null &&
              button !== null &&
              dialog.contains(button) &&
              button.textContent?.trim() === "Request changes"
            ) {
              record.click = event.timeStamp;
            } else if (record.click !== null && record.closed === null) {
              record.fault = "Another click followed the Request changes submit";
            }
          };
          const onKey = (event: KeyboardEvent) => {
            if (record.click !== null && record.closed === null && event.key === "Escape") {
              record.fault = "Escape followed the Request changes submit";
            }
          };
          const observer = new MutationObserver(() => {
            if (record.click === null) return;
            if (record.sign === null && signed()) record.sign = performance.now();
            if (
              record.closed === null &&
              !dialog.isConnected &&
              document.querySelector(named) === null
            ) {
              record.closed = performance.now();
            }
          });
          observer.observe(document.body, {
            attributes: true,
            characterData: true,
            childList: true,
            subtree: true,
          });
          document.addEventListener("click", onClick, { capture: true });
          document.addEventListener("keydown", onKey, { capture: true });
          (window as RequestChangesClockWindow).__dispatchRequestChangesClock = {
            record,
            stop: () => {
              observer.disconnect();
              document.removeEventListener("click", onClick, { capture: true });
              document.removeEventListener("keydown", onKey, { capture: true });
            },
          };
        },
        { close: CONTROL_LABELS.close }
      );
      installed = true;
    },
    read: async (drawn) => {
      try {
        const record = await page.evaluate(() => {
          const clock = (window as RequestChangesClockWindow).__dispatchRequestChangesClock;
          if (clock === undefined) throw new Error("The page holds no Request changes clock");
          if (clock.record.document !== location.href)
            throw new Error("The Request changes document navigated during the act");
          return clock.record;
        });
        if (session === undefined) throw new Error("Request changes has no network observation");
        const observed = [...requests.entries()];
        const pending = Promise.all(
          observed.map(async ([request]) => {
            const response = await request.response();
            await response?.finished();
          })
        ).catch(() => undefined);
        const completionWait = new AbortController();
        try {
          await Promise.race([pending, delay(5_000, undefined, { signal: completionWait.signal })]);
        } finally {
          completionWait.abort();
        }
        await session.send("Page.getFrameTree");
        const observedSource = requestChangesSource(sourceRoot);
        problems.push(...observedSource.problems);
        const chunks = new Map<string, Promise<SourceMap | null>>();
        const mapFrame = async (
          frame: ChromeCallFrame,
          ancestryDepth: number
        ): Promise<SourceFrame> => {
          const unmapped: SourceFrame = {
            ancestryDepth,
            column: null,
            function: frame.functionName,
            line: null,
            source: null,
            url: frame.url,
            verified: false,
          };
          if (frame.url === "" || !new URL(frame.url).pathname.startsWith("/assets/"))
            return unmapped;
          let chunk = chunks.get(frame.url);
          if (chunk === undefined) {
            chunk = (async () => {
              try {
                const candidates = scripts.get(frame.url) ?? [];
                const request = candidates.at(-1);
                const response = await request?.response();
                if (
                  response === null ||
                  response === undefined ||
                  response.status() !== 200 ||
                  response.fromServiceWorker()
                ) {
                  throw new Error(
                    "No successful browser script response identifies the executed chunk"
                  );
                }
                const served = await response.body();
                const name = basename(new URL(frame.url).pathname);
                const dist = webDistOf("a");
                const built = readFileSync(join(dist, "assets", name));
                if (!served.equals(built))
                  throw new Error(
                    "The browser's script bytes differ from the source map's dist chunk"
                  );
                return JSON.parse(
                  readFileSync(join(dist, "source-maps", `${name}.map`), "utf8")
                ) as SourceMap;
              } catch (error) {
                problems.push(`${frame.url}: ${String(error)}`);
                return null;
              }
            })();
            chunks.set(frame.url, chunk);
          }
          const map = await chunk;
          if (map === null) return unmapped;
          try {
            const position = originalFrame(map, frame.lineNumber, frame.columnNumber);
            return {
              ...unmapped,
              ...position,
              source:
                [APPROVAL_SOURCE, QUERY_CLIENT_SOURCE, API_CLIENT_SOURCE].find((source) =>
                  position.source?.endsWith(source)
                ) ?? position.source,
              verified: true,
            };
          } catch (error) {
            problems.push(`${frame.url}: ${String(error)}`);
            return unmapped;
          }
        };
        const used = new Set<ChromeRequest>();
        const trace: NativeClockTrace = {
          attributed: [],
          documentLoads: documents.size,
          observedBeforeDocument,
          problems,
          stackCapture: NATIVE_STACK_LIMITS,
          requests: [],
          unmatched: [],
          source: observedSource.source,
          timeOrigin: record.timeOrigin,
        };
        for (const [request, state] of observed) {
          const timing = { ...request.timing() };
          const { startTime } = timing;
          const match = nativeRequestIdentity(
            { method: request.method(), postData: request.postData(), timing, url: request.url() },
            chrome,
            responses
          );
          const event = match !== undefined && !used.has(match) ? match : undefined;
          if (event !== undefined) used.add(event);
          const finishedAt = event === undefined ? undefined : completed.get(event.requestId);
          const requestTime =
            event === undefined ? undefined : responses.get(event.requestId)?.timing?.requestTime;
          const ancestry = event === undefined ? undefined : await ancestries.get(event);
          if (
            state.finished &&
            requestTime !== undefined &&
            finishedAt !== undefined &&
            startTime + (finishedAt - requestTime) * 1_000 < record.timeOrigin + (record.click ?? 0)
          )
            continue;
          trace.requests.push({
            ...state,
            method: request.method(),
            native:
              event === undefined
                ? null
                : {
                    id: event.requestId,
                    initiator: event.initiator.type,
                    ancestry: ancestry ?? {
                      complete: false,
                      problem: "No native initiator ancestry was captured for this request",
                      segments: [],
                    },
                    stack:
                      request.method() === "GET" &&
                      relevantRead(new URL(request.url()), reviewed) &&
                      ancestry?.complete
                        ? await Promise.all(
                            ancestry.segments.flatMap((segment, depth) =>
                              segment.callFrames.map((frame) => mapFrame(frame, depth))
                            )
                          )
                        : [],
                    responseEnd:
                      finishedAt === undefined || requestTime === undefined
                        ? null
                        : startTime + (finishedAt - requestTime) * 1_000,
                    startTime:
                      requestTime === undefined
                        ? Number.NaN
                        : startTime + (event.timestamp - requestTime) * 1_000,
                    timingStartTime: startTime,
                    timestamp: event.timestamp,
                    wallTime: event.wallTime,
                    loadingFinished: finishedAt ?? null,
                    requestTime: requestTime ?? null,
                  },
            postData: request.postData(),
            timing,
            url: request.url(),
          });
        }
        for (const event of chrome) {
          if (used.has(event)) continue;
          trace.unmatched.push({
            loadingFinished: completed.get(event.requestId) ?? null,
            loadingFinishedEvent: completionEvents.get(event.requestId) ?? null,
            request: event,
            response: responses.get(event.requestId) ?? null,
          });
          if (
            event.wallTime * 1_000 >= record.timeOrigin + (record.click ?? 0) &&
            event.wallTime * 1_000 <= record.timeOrigin + (record.closed ?? 0) &&
            (relevantRead(new URL(event.request.url), reviewed) ||
              event.request.url ===
                `${new URL(record.document).origin}/api/v1/artifacts/${encodeURIComponent(reviewed.id)}/reviews`)
          ) {
            problems.push(
              `Chrome request ${event.requestId} ${event.request.method} ${event.request.url} has no unique Playwright Request identity`
            );
          }
        }
        const times = requestChangesTimes(trace, record, reviewed, drawn);
        if (
          process.env.DISPATCH_E2E_CORPUS === "1" ||
          process.env.DISPATCH_E2E_CLOCK_TRACE === "1"
        ) {
          console.log(
            JSON.stringify({ check: "c-page:awaited-read-trace", record, reviewed, ...times })
          );
        }
        return times;
      } finally {
        await stop();
      }
    },
    stop,
  };
}

function requestTiming(
  request: NativeRequestTrace,
  origin: number
): { start: number; end: number } | string {
  if (request.failed !== null) return `The transport failed: ${request.failed}`;
  if (!request.finished) return "No requestfinished event confirms a complete response body";
  if (request.native === null)
    return "No unique native Chrome request identity matches this Playwright Request";
  const { startTime, responseStart, responseEnd } = request.timing;
  const native = request.native;
  if (
    ![
      origin,
      startTime,
      responseStart,
      responseEnd,
      native.startTime,
      native.timingStartTime,
      native.responseEnd,
      native.timestamp,
      native.wallTime,
      native.loadingFinished,
      native.requestTime,
    ].every((value) => value !== null && Number.isFinite(value)) ||
    native.responseEnd === null ||
    startTime <= 0 ||
    responseStart < 0 ||
    responseEnd < responseStart ||
    startTime !== native.timingStartTime ||
    native.responseEnd < startTime ||
    Math.abs(native.responseEnd - native.startTime - responseEnd) > 0.01 ||
    native.loadingFinished === null ||
    native.requestTime === null ||
    Math.abs(
      native.responseEnd - (startTime + (native.loadingFinished - native.requestTime) * 1_000)
    ) > 0.01
  ) {
    return "The native completion and Playwright timing are missing, non-finite, reversed, or inconsistent";
  }
  return { end: native.responseEnd - origin, start: startTime - origin };
}

function relevantRead(url: URL, reviewed: ReviewedDocument): boolean {
  const artifact = `/api/v1/artifacts/${encodeURIComponent(reviewed.id)}`;
  const issue = `/api/v1/issues/${encodeURIComponent(reviewed.issue_key ?? "")}`;
  return (
    url.pathname === "/api/v1/inbox" ||
    url.pathname === artifact ||
    ["reviews", "text", "blocks", "asks", "comments"].some(
      (part) => url.pathname === `${artifact}/${part}`
    ) ||
    (url.pathname.startsWith(`${artifact}/versions/`) &&
      /^\d+$/.test(url.pathname.slice(`${artifact}/versions/`.length))) ||
    url.pathname === `/api/v2/artifacts/${encodeURIComponent(reviewed.id)}/versions` ||
    (reviewed.issue_key !== null &&
      (url.pathname === issue ||
        ["artifacts", "asks", "coverage", "results", "collaborators", "steps", "references"].some(
          (part) => url.pathname === `${issue}/${part}`
        )))
  );
}

function awaitedRefetchProblem(
  request: NativeRequestTrace,
  source: NativeClockTrace["source"]
): string | null {
  const native = request.native;
  if (native === null || native.initiator !== "script" || !native.ancestry.complete)
    return "No complete native script ancestry proves the awaited refetch path";
  const { refetch } = source;
  const segments = native.ancestry.segments;
  const at = (frame: SourceFrame, file: string, line: number) =>
    frame.verified && frame.source === file && frame.line === line;
  const callsite = native.stack.find((frame) => at(frame, source.file, source.callLine));
  if (callsite === undefined)
    return "No byte-verified invalidation callsite proves the awaited refetch path";
  for (let depth = 1; depth <= callsite.ancestryDepth; depth += 1) {
    if (segments[depth]?.description !== "Promise.then") {
      return `Native transition ${depth} (${segments[depth]?.description ?? "unlabelled"}) does not prove the awaited refetch path`;
    }
  }
  let depth = 0;
  let frames = native.stack.filter((frame) => frame.ancestryDepth === depth);
  if (
    frames.length === 1 &&
    frames[0] !== undefined &&
    at(frames[0], refetch.transport.file, refetch.transport.fetchLine)
  ) {
    depth = 1;
    frames = native.stack.filter((frame) => frame.ancestryDepth === depth);
    if (
      segments[depth]?.description !== "Promise.then" ||
      frames[0] === undefined ||
      !at(frames[0], refetch.transport.file, refetch.transport.fetchLine)
    )
      return "The native transport reaction does not prove the awaited refetch path";
  }
  const fetch = frames.findIndex((frame) => at(frame, refetch.file, refetch.fetchLine));
  if (fetch < 0) return "No byte-verified query.fetch call proves the awaited refetch path";
  const caller = frames.slice(fetch + 1).find((frame) => frame.source === refetch.file);
  if (caller !== undefined && at(caller, refetch.file, refetch.recurseLine)) {
    if (frames.some((frame) => at(frame, source.file, source.callLine)))
      return "The follow-up and invalidation share an unproved awaited refetch path";
    depth += 1;
    frames = native.stack.filter((frame) => frame.ancestryDepth === depth);
    if (
      segments[depth]?.description !== "Promise.then" ||
      frames[0] === undefined ||
      !at(frames[0], refetch.file, refetch.followUpLine)
    )
      return "The native follow-up reaction does not prove the awaited refetch path";
    return "The native follow-up has an awaited refetch path, but cannot prove that the invalidation adopted it rather than taking the paused-query branch";
  } else if (caller === undefined || !at(caller, refetch.file, refetch.callLine)) {
    return "The query.fetch caller does not prove the awaited refetch path";
  }
  const call = frames.findIndex((frame) => at(frame, refetch.file, refetch.callLine));
  const invalidation = frames.findIndex((frame) => at(frame, source.file, source.callLine));
  if (call < 0 || invalidation <= call || callsite.ancestryDepth !== depth)
    return "The native source frames do not prove the awaited refetch path";
  return null;
}

/** Refuses uncertainty rather than assigning unrelated or adopted reads to the review. */
export function requestChangesTimes(
  trace: NativeClockTrace,
  record: RequestChangesRecord,
  reviewed: ReviewedDocument,
  drawn: DrawnStamps
): PageClockTimes {
  const { click, closed, sign, timeOrigin } = record;
  const limits: Record<PageClockKey, number | null> = {
    drawn_after_read_ms: null,
    read_sent_ms: null,
    sign_ms: null,
  };
  const missing: Partial<Record<PageClockKey, string>> = {};
  const invalidReads = (why: string): PageClockTimes => {
    missing.drawn_after_read_ms = why;
    missing.read_sent_ms = why;
    return { limits, missing, trace };
  };
  if (
    click === null ||
    sign === null ||
    !Number.isFinite(click) ||
    !Number.isFinite(sign) ||
    sign < click
  ) {
    missing.sign_ms =
      "The click or read-only Reason and Close acknowledgement is absent, invalid, or reversed";
  } else {
    limits.sign_ms = sign - click;
  }
  if (
    click === null ||
    closed === null ||
    ![click, closed, drawn.drawn_at, timeOrigin].every(Number.isFinite) ||
    closed < click ||
    drawn.drawn_at < closed ||
    drawn.input !== "click" ||
    drawn.input_at !== click
  ) {
    return invalidReads(
      "The submit, dialog close, and result frame have missing or inconsistent timestamps"
    );
  }
  if (record.fault !== null) return invalidReads(record.fault);
  if (!trace.observedBeforeDocument)
    return invalidReads("Native network observation did not start before this document loaded");
  if (trace.timeOrigin !== timeOrigin || !Number.isFinite(trace.timeOrigin))
    return invalidReads(
      "The native trace and page observation have different performance.timeOrigin values"
    );
  if (trace.source.callbackLine <= 0 || trace.source.callLine <= trace.source.callbackLine) {
    return invalidReads("The reviewed ApprovalChip.onSuccess invalidation callsite is absent");
  }
  const { refetch } = trace.source;
  if (
    refetch === undefined ||
    ![
      refetch.callLine,
      refetch.fetchLine,
      refetch.followUpLine,
      refetch.recurseLine,
      refetch.transport?.fetchLine,
    ].every((line) => typeof line === "number" && Number.isSafeInteger(line) && line > 0) ||
    refetch.callLine >= refetch.fetchLine ||
    refetch.fetchLine >= refetch.followUpLine ||
    refetch.followUpLine >= refetch.recurseLine
  )
    return invalidReads(
      "The byte-verified awaited refetch source coordinates are absent or invalid"
    );
  const savePath = `/api/v1/artifacts/${encodeURIComponent(reviewed.id)}/reviews`;
  const saves = trace.requests.filter(
    (request) =>
      request.method === "POST" &&
      new URL(request.url).pathname === savePath &&
      request.timing.startTime - timeOrigin >= click &&
      request.timing.startTime - timeOrigin <= closed
  );
  const save = saves[0];
  if (save === undefined || saves.length !== 1)
    return invalidReads(`Expected one POST ${savePath} for this submit, observed ${saves.length}`);
  try {
    const body: unknown = JSON.parse(save.postData ?? "null");
    if (
      body === null ||
      typeof body !== "object" ||
      Reflect.get(body, "state") !== "changes_requested" ||
      Reflect.get(body, "reason") !== record.reason
    ) {
      return invalidReads(
        "The review save does not match the submitted reason and changes_requested state"
      );
    }
  } catch {
    return invalidReads("The review save has no readable JSON request body");
  }
  const saveTiming = requestTiming(save, timeOrigin);
  if (typeof saveTiming === "string") return invalidReads(`Review save ${save.id}: ${saveTiming}`);
  if (saveTiming.end > closed)
    return invalidReads("The review save answered after the dialog closed");
  const reads = trace.requests.filter((request) => {
    if (request.method !== "GET" || !relevantRead(new URL(request.url), reviewed)) return false;
    const start = request.timing.startTime - timeOrigin;
    const nativeStart =
      request.native === null ? Number.NaN : request.native.startTime - timeOrigin;
    return !(
      Number.isFinite(start) &&
      start > closed &&
      Number.isFinite(nativeStart) &&
      nativeStart > closed
    );
  });
  const direct = reads.filter((request) => awaitedRefetchProblem(request, trace.source) === null);
  trace.attributed = direct.map((request) => request.id);
  for (const read of direct) {
    const timing = requestTiming(read, timeOrigin);
    if (typeof timing === "string")
      return invalidReads(`Direct re-read ${read.id} ${read.url}: ${timing}`);
    if (timing.start < saveTiming.end)
      return invalidReads(`Direct re-read ${read.id} started before the complete save answer`);
    if (timing.end > closed)
      return invalidReads(`Direct re-read ${read.id} answered after the dialog closed`);
  }
  for (const read of reads) {
    if (direct.includes(read)) continue;
    const start = read.timing.startTime - timeOrigin;
    const timing = requestTiming(read, timeOrigin);
    if (!Number.isFinite(start) || typeof timing === "string" || timing.end >= click) {
      if (read.native !== null && !read.native.ancestry.complete)
        return invalidReads(
          `Relevant request ${read.id} ${read.url}: ${read.native.ancestry.problem ?? "The native initiator ancestry is incomplete"}`
        );
      if (
        read.native?.stack.some(
          (frame) =>
            frame.verified &&
            frame.source === trace.source.file &&
            frame.line === trace.source.callLine
        )
      )
        return invalidReads(
          `Relevant request ${read.id} ${read.url}: ${awaitedRefetchProblem(read, trace.source)}. Scheduling ancestry alone does not prove Promise adoption`
        );
      const why =
        start < click || start < saveTiming.end
          ? "in flight at the click or save answer"
          : "not rooted in ApprovalChip.onSuccess's exact invalidation callsite";
      const initiator = read.native?.stack.find((frame) => frame.source !== null);
      return invalidReads(
        `Competing relevant request ${read.id} ${read.url}: ${why}. Initiator: ${initiator === undefined ? "no mapped application frame" : `${initiator.source}:${initiator.line} ${initiator.function}`}. Deferred, adopted, or shared reads cannot be assigned to this review`
      );
    }
  }
  if (direct.length === 0)
    return invalidReads(
      `No native GET has a complete byte-verified native initiator chain at ${trace.source.file}:${trace.source.callLine}. Reads without that causal chain cannot be attributed`
    );
  if (trace.problems.length > 0) return invalidReads(trace.problems.join("; "));
  const timings = direct
    .map((read) => requestTiming(read, timeOrigin))
    .filter((timing): timing is { start: number; end: number } => typeof timing !== "string");
  limits.read_sent_ms = Math.min(...timings.map((timing) => timing.start)) - saveTiming.end;
  limits.drawn_after_read_ms = drawn.drawn_at - Math.max(...timings.map((timing) => timing.end));
  return { limits, missing, trace };
}

export function requireClockValues(run: string, { missing }: PageClockTimes): void {
  const lacking = Object.entries(missing);
  if (lacking.length > 0)
    throw new Error(
      `${run}: ${lacking.map(([key, why]) => `${key} cannot be computed: ${why}`).join("; ")}`
    );
}

export function expectReadLimits(run: string, { limits }: PageClockTimes): void {
  for (const [key, spans] of Object.entries(READ_LIMITS) as [PageClockKey, string][]) {
    const ms = limits[key] ?? Number.NaN;
    expect
      .soft(ms, `${run}: the limit ${key}, ${spans}, took ${ms.toFixed(1)} ms, want <= 200 ms`)
      .toBeLessThanOrEqual(200);
  }
}
