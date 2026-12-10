import { expect, jest, spyOn, test } from "bun:test";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE, type Sleep, sleep } from "@legion/contracts";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import {
  onlineManager,
  QueryClient,
  type QueryFunctionContext,
  QueryObserver,
} from "@tanstack/react-query";
import { IDBFactory } from "fake-indexeddb";

import { onFakeClock } from "../__tests__/fake-clock";
import { runningPage } from "../__tests__/running-page";
import { blockQuery, issueSummaryQuery } from "../features/refs/reference-target";
import { deploymentChanged } from "../features/shell/DeploymentResilience";
import {
  ADMISSION_CAPACITY,
  ADMISSION_DATABASE,
  ADMISSION_KEY,
  ADMISSION_REFILL_MS,
  ADMISSION_STORE,
  type Admission,
  type AdmissionRecord,
  type AdmissionRequest,
  BackgroundAdmission,
} from "./background-admission";
import {
  ApiError,
  createApiClient,
  type FetchImplementation,
  isNoRoute,
  MissingReadContextError,
  type ReadAdmission,
  type UploadImplementation,
} from "./client";
import { eventRefreshTargets } from "./event-refresh";
import { DispatchQueryClient, queryRetry } from "./query-client";
import {
  MIN_REFETCH_INTERVAL_MS,
  type RefreshTarget,
  refreshQueries,
  trackQueryFetches,
} from "./query-refresh";
import {
  BACKGROUND_READ,
  INTERACTIVE_READ,
  openPageLoadScope,
  READ_SCOPE_QUIET_MS,
  readerOf,
  readInBackground,
} from "./read-purpose";
import { type WebReadKind, webBrowserIdentifier, webTabIdentifier } from "./request-context";
import type { DispatchEvent } from "./types";

// While a release rolls out, an older Dispatch process answers a route only the newer build serves
// with this 404. No handler ran, so the page sends the request again, and the next attempt may
// reach the newer process.
function noRoute(method: string, path: string): Response {
  return Response.json(
    {
      code: "NOT_FOUND",
      error: `no route for ${method} ${path}`,
      hint: "GET /api/v1 lists every route",
    },
    { status: 404 }
  );
}

/** A fetch that answers each request with the next of `answers`, recording what it was sent. */
function scriptedFetch(answers: readonly (() => Response)[]): {
  fetch: FetchImplementation;
  requests: { path: string; init: RequestInit | undefined }[];
} {
  const requests: { path: string; init: RequestInit | undefined }[] = [];
  return {
    fetch: async (input, init) => {
      requests.push({ path: input.toString(), init });
      const answer = answers[requests.length - 1];
      if (answer === undefined) throw new Error(`unexpected request ${requests.length}`);
      return answer();
    },
    requests,
  };
}

/** A sleep that returns at once and records each wait it was asked for. */
function recordedSleep(): { sleep: (ms: number) => Promise<void>; waits: number[] } {
  const waits: number[] = [];
  return {
    sleep: async (ms) => {
      waits.push(ms);
    },
    waits,
  };
}

test("a no-route answer is sent again, and the next answer resolves the request", async () => {
  const stub = scriptedFetch([
    () => noRoute("GET", "/auth/whoami"),
    () => Response.json({ event_head: "0", kind: "user", login: "alice" }),
  ]);
  const wait = recordedSleep();
  const api = createApiClient(stub.fetch, undefined, wait.sleep);

  expect(await api.whoAmI()).toEqual({ event_head: "0", kind: "user", login: "alice" });
  expect(stub.requests.map((request) => request.path)).toEqual(["/auth/whoami", "/auth/whoami"]);
  // One wait of a second, jittered by a quarter either way.
  expect(wait.waits).toHaveLength(1);
  expect(wait.waits[0]).toBeGreaterThanOrEqual(750);
  expect(wait.waits[0]).toBeLessThanOrEqual(1_250);
});

// An older process answers an `/api/v2` path it has no route for `404 NO_ROUTE` rather than
// `404 NOT_FOUND` (`writeNoRoute`): the same no-route answer, sent again the same way. The
// comment editor's body read is such a route, which a release before it does not serve.
test("an /api/v2 route answered 404 NO_ROUTE is sent again, and the next answer resolves the request", async () => {
  const stub = scriptedFetch([
    () =>
      Response.json(
        {
          code: "NO_ROUTE",
          error: "no route for GET /api/v2/comments/c-1/body",
          hint: "GET /api/v2 lists every route",
        },
        { status: 404 }
      ),
    () =>
      Response.json(
        { blocks: [], body: "Alpha", id: "c-1", indexed: false },
        { headers: { ETag: '"3"' } }
      ),
  ]);
  const api = createApiClient(stub.fetch, undefined, recordedSleep().sleep);

  expect(await api.getCommentBody("c-1")).toEqual({
    answer: { blocks: [], body: "Alpha", id: "c-1", indexed: false },
    etag: '"3"',
  });
  expect(stub.requests.map((request) => request.path)).toEqual([
    "/api/v2/comments/c-1/body",
    "/api/v2/comments/c-1/body",
  ]);
});

test("four no-route answers throw the message that a release is in progress", async () => {
  const stub = scriptedFetch(Array.from({ length: 4 }, () => () => noRoute("GET", "/auth/whoami")));
  const wait = recordedSleep();
  const api = createApiClient(stub.fetch, undefined, wait.sleep);

  const error = await api.whoAmI().catch((thrown: unknown) => thrown);
  expect(error).toBeInstanceOf(ApiError);
  expect(error).toMatchObject({
    code: "NOT_FOUND",
    message: NO_ROUTE_ROLLING_RELEASE_MESSAGE,
    status: 404,
  });
  expect(NO_ROUTE_ROLLING_RELEASE_MESSAGE).toBe(
    "The Dispatch process that answered does not offer this action yet, because a new release " +
      "of Dispatch is in progress. Try again in one minute."
  );
  expect(isNoRoute(error)).toBe(false);
  expect(stub.requests).toHaveLength(4);
  // Waits of 1 s, 2 s and 4 s, each jittered by a quarter either way.
  expect(wait.waits).toHaveLength(3);
  for (const [index, base] of [1_000, 2_000, 4_000].entries()) {
    expect(wait.waits[index]).toBeGreaterThanOrEqual(base * 0.75);
    expect(wait.waits[index]).toBeLessThanOrEqual(base * 1.25);
  }
});

test("a POST answered with no route is sent again with the same body", async () => {
  const stub = scriptedFetch([
    () => noRoute("POST", "/api/v1/issues"),
    () => Response.json({ key: "CORE-1" }, { status: 201 }),
  ]);
  const api = createApiClient(stub.fetch, undefined, recordedSleep().sleep);

  await api.createIssue({ project: "CORE", title: "Ship the widgets" }, { key: "write-1" });
  expect(stub.requests).toHaveLength(2);
  const [first, second] = stub.requests;
  expect(second?.path).toBe("/api/v1/issues");
  expect(second?.init?.method).toBe("POST");
  // The same intent, so the same key: no handler ran under the first attempt's no-route answer.
  expect(second?.init?.headers).toEqual(first?.init?.headers as HeadersInit);
  // The client sends its headers as pairs, and a header name is case-insensitive - Bun's own
  // Headers lower-cases every name while the DOM this suite preloads keeps the case it was given -
  // so the names are folded here rather than written as one runtime spells them.
  const headersOf = (init: RequestInit | undefined): Record<string, string> =>
    Object.fromEntries(
      [...new Headers(init?.headers).entries()].map(([name, value]) => [name.toLowerCase(), value])
    );
  expect(headersOf(second?.init)).toMatchObject({
    "content-type": "application/json",
    "idempotency-key": "write-1",
  });
  expect(JSON.parse(String(second?.init?.body))).toEqual({
    project: "CORE",
    title: "Ship the widgets",
  });
  expect(second?.init?.body).toBe(first?.init?.body);
});

test("a 404 NOT_FOUND for a resource the server does not know is not sent again", async () => {
  const stub = scriptedFetch([
    () => Response.json({ code: "NOT_FOUND", error: "issue not found" }, { status: 404 }),
  ]);
  const wait = recordedSleep();
  const api = createApiClient(stub.fetch, undefined, wait.sleep);

  await expect(api.getIssue("CORE-1")).rejects.toMatchObject({
    code: "NOT_FOUND",
    message: "issue not found",
    status: 404,
  });
  expect(stub.requests).toHaveLength(1);
  expect(wait.waits).toEqual([]);
});

// This server and the release before it answer a page of the issue list, a request that names
// `limit`, with the page object. A bare list there is a wrong answer, so the read rejects it, as a
// thread page's read does, rather than reading it as a page that holds every issue.
test("a page of the issue list answered with a bare list rejects, and is not read as every issue", async () => {
  const page = { issues: [], limit: 200, offset: 0, total: 0 };
  const stub = scriptedFetch([() => Response.json([]), () => Response.json(page)]);
  const api = createApiClient(stub.fetch, undefined, recordedSleep().sleep);
  const query = { advances: ["ship-it"], limit: 200, offset: 0 };

  const error = await api.listIssuePage(query).catch((thrown: unknown) => thrown);
  expect(error).toBeInstanceOf(ApiError);
  expect(error).toMatchObject({
    code: "NOT_FOUND",
    message: NO_ROUTE_ROLLING_RELEASE_MESSAGE,
    status: 404,
  });
  expect(await api.listIssuePage(query)).toEqual(page);
  expect(stub.requests).toHaveLength(2);
});

test("a request aborted during a no-route wait rejects at once with the abort and is not sent again", async () => {
  const stub = scriptedFetch([
    () => noRoute("GET", "/api/github/rest/user"),
    () => Response.json({ login: "alice" }),
  ]);
  const controller = new AbortController();
  const reason = new Error("a newer read replaced this one");
  // The shared wait, with the caller's abort arriving once the wait has begun.
  const wait: Sleep = (ms, signal) => {
    const waiting = sleep(ms, signal);
    controller.abort(reason);
    return waiting;
  };
  // `githubRest` hands the caller's init to the one request path every method shares, so the
  // caller's signal is the one the wait is given.
  const api = createApiClient(stub.fetch, undefined, wait);

  await expect(api.githubRest("user", { signal: controller.signal })).rejects.toBe(reason);
  expect(stub.requests).toHaveLength(1);
});

/** What a request names of the page, by header as Dispatch reads it, each absent one `null`. */
function attribution(init: RequestInit | undefined): Record<string, string | null> {
  const headers = new Headers(init?.headers);
  return Object.fromEntries(
    ["Dispatch-Web-Build", "Dispatch-Web-Browser", "Dispatch-Web-Tab", "Dispatch-Web-Read"].map(
      (name) => [name, headers.get(name)]
    )
  );
}

/** What a request of this page names: its build, this browser and this tab (the page's own
 *  identifiers, `request-context.ts`), and `read`. */
function named(read: WebReadKind, build: string | null): Record<string, string | null> {
  return {
    "Dispatch-Web-Build": build,
    "Dispatch-Web-Browser": webBrowserIdentifier(),
    "Dispatch-Web-Tab": webTabIdentifier(),
    "Dispatch-Web-Read": read,
  };
}

/** An upload transport that answers each upload as a stored artifact, recording what it was
 *  handed. */
function recordedUpload(): {
  upload: UploadImplementation;
  uploads: { path: string; init: RequestInit }[];
} {
  const uploads: { path: string; init: RequestInit }[] = [];
  return {
    upload: async (path, init) => {
      uploads.push({ path, init });
      return Response.json(
        { artifact: { id: "artifact-1", issue_key: "CORE-1", name: "notes.md", slug: "notes-md" } },
        { status: 201 }
      );
    },
    uploads,
  };
}

const notes = () => new File(["# Notes\n"], "notes.md", { type: "text/markdown" });

// Every physical attempt the page makes names its build, its browser, its tab and what it is for,
// so Dispatch's request line tells one browser's and one tab's requests from another's, and a
// person's reads from the page's own: a read, a write answered with no route and the attempt that
// sends it again, an upload, which goes through the upload transport rather than fetch, and the
// deployment builds check, which the shell sends with `fetch` itself.
test("every request names the build, the browser, the tab and its read", async () => {
  const script = runningPage("/assets/index-current.js");
  const stub = scriptedFetch([
    () => Response.json({ event_head: "0", kind: "user", login: "alice" }),
    () => noRoute("POST", "/api/v1/issues"),
    () => Response.json({ key: "CORE-1" }, { status: 201 }),
  ]);
  const { upload, uploads } = recordedUpload();
  function answerBuilds(): Promise<Response> {
    return Promise.resolve(
      Response.json({ serving: "/assets/index-current.js", live: ["/assets/index-current.js"] })
    );
  }
  answerBuilds.preconnect = () => {};
  const builds = spyOn(globalThis, "fetch").mockImplementation(answerBuilds);
  const api = createApiClient(stub.fetch, upload, recordedSleep().sleep);
  try {
    await api.whoAmI();
    await api.createIssue({ project: "CORE", title: "Ship the widgets" }, { key: "write-1" });
    await api.uploadArtifact(
      { issue: "CORE-1" },
      { file: notes(), name: "notes.md" },
      { key: "upload-1" }
    );
    expect(await deploymentChanged()).toBe(false);
    const build = "/assets/index-current.js";
    expect([
      ...stub.requests.map(({ init, path }) => [path, attribution(init)]),
      ...uploads.map(({ init, path }) => [`upload ${path}`, attribution(init)]),
      ...builds.mock.calls.map(([input, init]) => [String(input), attribution(init)]),
    ]).toEqual([
      ["/auth/whoami", named("initial", build)],
      ["/api/v1/issues", named("write", build)],
      ["/api/v1/issues", named("write", build)],
      ["upload /api/v1/issues/CORE-1/artifacts", named("write", build)],
      ["/api/v1/dashboard/builds", named("background", build)],
    ]);
  } finally {
    builds.mockRestore();
    script.remove();
  }
});

// A client carries the read context its reads name (`reading`), and a client bound to another is
// another client over the same transports and the same wait: the client it was made from, and
// what the caller handed it, change nothing of it afterwards. A read through a client bound to
// no context names `initial`. A write names `write` whatever context its client carries.
test("an initial, an interactive, a background and a write read each name their own purpose", async () => {
  const whoAmI = () => Response.json({ event_head: "0", kind: "user", login: "alice" });
  const stub = scriptedFetch([
    whoAmI,
    whoAmI,
    whoAmI,
    () => noRoute("GET", "/auth/whoami"),
    whoAmI,
    () => Response.json({ key: "CORE-1" }, { status: 201 }),
    whoAmI,
  ]);
  const wait = recordedSleep();
  const { upload, uploads } = recordedUpload();
  const api = createApiClient(stub.fetch, upload, wait.sleep);
  const context: { purpose: "initial" | "interactive" } = { purpose: "interactive" };
  const interactive = api.reading(context);
  context.purpose = "initial";
  const background = interactive.reading({ origin: "targeted", purpose: "background" });

  await api.whoAmI();
  await api.reading({ purpose: "initial" }).whoAmI();
  await interactive.whoAmI();
  await background.whoAmI();
  await background.createIssue({ project: "CORE", title: "Ship the widgets" }, { key: "write-1" });
  await background.uploadArtifact(
    { issue: "CORE-1" },
    { file: notes(), name: "notes.md" },
    {
      key: "upload-1",
    }
  );
  await api.whoAmI();

  expect(interactive).not.toBe(api);
  expect(
    [...stub.requests.map(({ init }) => init), ...uploads.map(({ init }) => init)].map(
      (init) => attribution(init)["Dispatch-Web-Read"]
    )
  ).toEqual([
    "initial",
    "initial",
    "interactive",
    // The background read's no-route answer and the attempt that sends it again, after the wait
    // of the client it was made from.
    "background",
    "background",
    "write",
    "initial",
    // The upload, through the upload transport of the client it was made from.
    "write",
  ]);
  expect(wait.waits).toHaveLength(1);
});

// A page that names no entry chunk and has no build id - bun's test runner defines none - names no
// build, rather than an empty one.
test("a page with no build names none", async () => {
  const stub = scriptedFetch([
    () => Response.json({ event_head: "0", kind: "user", login: "alice" }),
  ]);
  await createApiClient(stub.fetch).whoAmI();
  expect(new Headers(stub.requests[0]?.init?.headers).get("Dispatch-Web-Build")).toBeNull();
});

// The migration guard: a client made to refuse a read bound to no read context - the page's
// shared client once every read is bound to one (task T4b) - fails such a read before it sends
// anything, with `MissingReadContextError`, which no query retries; so does a query function a
// client that binds nothing hands no client (`readerOf`, a plain `QueryClient`). The same read
// through the client `DispatchQueryClient` bound its fetch to goes out, and names the purpose of
// the call that started it in `Dispatch-Web-Read`: here a person's `fetchQuery`.
test("a query that reads through the shared raw client fails before transport, and its contextual equivalent names its purpose", async () => {
  const stub = scriptedFetch([
    () => Response.json({ event_head: "0", kind: "user", login: "alice" }),
  ]);
  const raw = createApiClient(stub.fetch, undefined, recordedSleep().sleep, "refuse");
  const queryClient = new DispatchQueryClient({
    api: raw,
    defaultOptions: { queries: { retry: queryRetry } },
  });
  const unbound = new QueryClient();
  try {
    const refused = await queryClient
      .fetchQuery({ queryFn: () => raw.whoAmI(), queryKey: ["whoami", "raw"] })
      .catch((error: unknown) => error);
    expect(refused).toBeInstanceOf(MissingReadContextError);
    expect(queryRetry(0, refused)).toBe(false);
    const handedNone = await unbound
      .fetchQuery({ queryFn: (context) => readerOf(context).whoAmI(), queryKey: ["whoami"] })
      .catch((error: unknown) => error);
    expect(handedNone).toBeInstanceOf(MissingReadContextError);
    expect(stub.requests).toHaveLength(0);

    const user = await queryClient.fetchQuery({
      queryFn: (context) => readerOf(context).whoAmI(),
      queryKey: ["whoami"],
    });
    expect(user).toEqual({ event_head: "0", kind: "user", login: "alice" });
    expect(stub.requests.map(({ init }) => attribution(init)["Dispatch-Web-Read"])).toEqual([
      "interactive",
    ]);
  } finally {
    queryClient.clear();
    unbound.clear();
  }
});

// A reference list's or a block's read that Dispatch answers 404 names a node that does not exist
// - here a block whose comment its author deleted - and a second try would only answer the same:
// under the app's retry policy (`queryRetry`) its fetch sends one request. A 404 of another route,
// an issue's summary, keeps the two retries every read has, and so does a reference read's 503.
test("a reference read answered 404 is sent once under the app's retry policy, and other failures keep their retries", async () => {
  const notFound = () =>
    Response.json(
      { code: "NOT_FOUND", error: "no block b2 in comment c-1: this comment is deleted" },
      { status: 404 }
    );
  const unavailable = () =>
    Response.json({ code: "UNAVAILABLE", error: "try again" }, { status: 503 });
  const stub = scriptedFetch([
    notFound,
    notFound,
    notFound,
    notFound,
    unavailable,
    unavailable,
    unavailable,
  ]);
  const queryClient = new DispatchQueryClient({
    api: createApiClient(stub.fetch, undefined, recordedSleep().sleep),
    defaultOptions: { queries: { retry: queryRetry, retryDelay: 0 } },
  });
  const block = blockQuery("dispatch://CORE-1/comment/c-1#b-b2");
  const routes = () => stub.requests.map(({ path }) => path.split("?", 1)[0]);
  try {
    const gone = await queryClient.fetchQuery(block).catch((error: unknown) => error);
    expect(gone).toBeInstanceOf(ApiError);
    expect(gone).toMatchObject({ path: "/api/v1/references", status: 404 });
    expect(routes()).toEqual(["/api/v1/references"]);

    await queryClient.fetchQuery(issueSummaryQuery("CORE-9")).catch(() => undefined);
    expect(routes().slice(1)).toEqual(Array(3).fill("/api/v1/issues/CORE-9/summary"));

    queryClient.removeQueries({ queryKey: block.queryKey });
    const refused = await queryClient.fetchQuery(block).catch((error: unknown) => error);
    expect(refused).toMatchObject({ path: "/api/v1/references", status: 503 });
    expect(routes().slice(4)).toEqual(Array(3).fill("/api/v1/references"));
  } finally {
    queryClient.clear();
  }
});

/** The most background attempts the browser's shared budget lets start in any rolling minute on
 *  a steady clock (`background-admission.ts`): four at once, then one each 570 ms. */
const CEILING = Math.floor(ADMISSION_CAPACITY + 60_000 / ADMISSION_REFILL_MS);

/** The most of `starts` any half-open minute `[t, t + 60 000 ms)` holds, wherever it falls - one
 *  that crosses a wall-clock minute among them: the busiest window can always be slid forward
 *  until it opens on a start without losing one, so the window that opens at each start finds
 *  it. */
function busiestMinute(starts: readonly number[]): number {
  const sorted = [...starts].sort((a, b) => a - b);
  let most = 0;
  let end = 0;
  for (let first = 0; first < sorted.length; first += 1) {
    while (end < sorted.length && sorted[end] < sorted[first] + 60_000) end += 1;
    most = Math.max(most, end - first);
  }
  return most;
}

/** The timed waits of one part of a row's page - an admission's waits for a token, a client's
 *  no-route waits - on the fake clock: the page's own `sleep`, with the time each wait out ends
 *  kept, so the row moves the clock from the end of one to the next (`runUntil`). */
interface TimedWaits {
  readonly sleep: Sleep;
  readonly ends: Set<{ readonly at: number }>;
}

function timedWaits(): TimedWaits {
  const ends = new Set<{ readonly at: number }>();
  return {
    ends,
    sleep: (ms, signal) => {
      const end = { at: Date.now() + ms };
      ends.add(end);
      return sleep(ms, signal).finally(() => {
        ends.delete(end);
      });
    },
  };
}

/** One tab of a browser whose tabs share one IndexedDB: the page's own coordinator of background
 *  starts over it, as the client asks it (`admission`), its timed waits for a token (`waits`), and
 *  how many of the tab's requests wait for their start. */
interface Tab {
  readonly admission: ReadAdmission;
  readonly waits: TimedWaits;
  waiting(): number;
}

/** Opens a tab over `shared` (`fake-indexeddb`): a `BackgroundAdmission` with no Web Locks -
 *  happy-dom has none, as a plain-HTTP origin has none - the fake clock, and a page that stays
 *  shown. */
function openTab(shared: IDBFactory): Tab {
  const waits = timedWaits();
  const coordinator = new BackgroundAdmission({
    indexedDB: shared,
    locks: undefined,
    now: () => Date.now(),
    visibility: { isFocused: () => true, subscribe: () => () => {} },
    wait: waits.sleep,
  });
  let waiting = 0;
  return {
    admission: {
      admit: (request) => {
        waiting += 1;
        return coordinator.admit(request).finally(() => {
          waiting -= 1;
        });
      },
    },
    waiting: () => waiting,
    waits,
  };
}

/** Writes the browser's budget as holding `tokens` as of now, as a tab that had just taken the
 *  rest would leave it: the record every tab of the browser reads and writes. */
async function budgetOf(shared: IDBFactory, tokens: number): Promise<void> {
  const opening = shared.open(ADMISSION_DATABASE, 1);
  const opened = Promise.withResolvers<IDBDatabase>();
  opening.onupgradeneeded = () => {
    opening.result.createObjectStore(ADMISSION_STORE);
  };
  opening.onsuccess = () => opened.resolve(opening.result);
  opening.onerror = () => opened.reject(opening.error);
  const database = await opened.promise;
  try {
    const transaction = database.transaction(ADMISSION_STORE, "readwrite");
    const record: AdmissionRecord = { tokens, updatedAt: Date.now() };
    transaction.objectStore(ADMISSION_STORE).put(record, ADMISSION_KEY);
    const committed = Promise.withResolvers<void>();
    transaction.oncomplete = () => committed.resolve();
    transaction.onabort = () => committed.reject(transaction.error);
    await committed.promise;
  } finally {
    database.close();
  }
}

/** Runs a row's page until `done` holds: real turns of the event loop - IndexedDB answers on them
 *  (`fake-indexeddb`), and the fake clock holds none - until each tab has no request waiting for
 *  its start or its claim waits for a token, then the clock moved to the end of the first of
 *  `waits` out, a client's no-route waits among them, and so on. */
async function runUntil(
  tabs: readonly Tab[],
  waits: readonly TimedWaits[],
  done: () => boolean,
  what: string
): Promise<void> {
  for (;;) {
    await turn();
    await turnsUntil(
      () => tabs.every((tab) => tab.waiting() === 0 || tab.waits.ends.size > 0),
      `every claim waiting for a token or over, on the way to ${what}`
    );
    if (done()) return;
    const ends = waits.flatMap((part) => [...part.ends].map(({ at }) => at));
    if (ends.length === 0) throw new Error(`nothing is left to wait for, and still not ${what}`);
    const next = Math.min(...ends);
    // Bun runs a wait of 0 ms 1 ms on, and a move of 0 ms moves the clock 1 ms.
    if (next > Date.now()) jest.advanceTimersByTime(next - Date.now());
    else jest.advanceTimersToNextTimer();
  }
}

/** The fake clock's pending timers, after the one happy-dom arms at zero delay each time the last
 *  of the page's timers ends - its own bookkeeping, which runs nothing of the page's - has run. */
function timersOut(): number {
  jest.advanceTimersByTime(1);
  return jest.getTimerCount();
}

/** An admission a row lets requests through by hand (`grant`, the oldest first): what the client
 *  asks before each attempt of a background read, seen from outside. A request whose signal aborts
 *  leaves it and rejects with the signal's reason, as the page's does. `starts` counts the starts
 *  the client said it handed to transport (`Admission.started`), once each. */
function heldAdmission() {
  const waiting: { readonly admit: (admission: Admission) => void }[] = [];
  const asked: AdmissionRequest[] = [];
  let starts = 0;
  const admission: ReadAdmission = {
    admit(request) {
      asked.push(request);
      const { signal } = request;
      if (signal?.aborted === true) return Promise.reject(signal.reason);
      const { promise, resolve, reject } = Promise.withResolvers<Admission>();
      const entry = { admit: resolve };
      waiting.push(entry);
      signal?.addEventListener(
        "abort",
        () => {
          const at = waiting.indexOf(entry);
          if (at === -1) return;
          waiting.splice(at, 1);
          reject(signal.reason);
        },
        { once: true }
      );
      return promise;
    },
  };
  return {
    admission,
    asked,
    grant: () => {
      let handed = false;
      waiting.shift()?.admit({
        started: () => {
          if (!handed) starts += 1;
          handed = true;
        },
      });
    },
    starts: () => starts,
    waiting: () => waiting.length,
  };
}

// The browser's one budget of background starts (`background-admission.ts`) binds every physical
// attempt of a background read the page's client makes: 121 reads asked at once start four at once
// and then one each 570 ms, at most 109 in any rolling minute, minute boundaries included, and a
// read a process older than its route answers with no route is sent again only once the budget
// lets that attempt start too.
test("121 background reads through one client start at most 109 attempts in any rolling minute, their no-route retries counted", async () => {
  await onFakeClock(async () => {
    const tab = openTab(new IDBFactory());
    const noRouteWaits = timedWaits();
    const starts: number[] = [];
    const attempts = new Map<string, number>();
    // Every seventh issue is answered with no route at its first attempt, as a process older
    // than the route answers while a release rolls out, and is sent again after its wait.
    const client = createApiClient(
      async (input) => {
        const path = String(input);
        starts.push(Date.now());
        const attempt = (attempts.get(path) ?? 0) + 1;
        attempts.set(path, attempt);
        const issue = Number(path.split("-").at(-1));
        return attempt === 1 && issue % 7 === 0
          ? noRoute("GET", path)
          : Response.json({ key: `CORE-${issue}` });
      },
      undefined,
      noRouteWaits.sleep,
      "initial",
      tab.admission
    ).reading(BACKGROUND_READ);
    const answered: unknown[] = [];
    for (let issue = 1; issue <= 121; issue += 1) {
      void client.getIssue(`CORE-${issue}`).then(
        (answer) => answered.push(answer),
        (error: unknown) => answered.push(error)
      );
    }
    await runUntil(
      [tab],
      [tab.waits, noRouteWaits],
      () => answered.length === 121,
      "every read answered"
    );
    expect(answered.filter((answer) => answer instanceof Error)).toEqual([]);
    // 121 first attempts, and 17 sent again after a no-route answer.
    expect(starts).toHaveLength(121 + 17);
    expect(busiestMinute(starts)).toBeLessThanOrEqual(CEILING);
  });
});

// Two tabs of one browser - each its own page, with its own query client, client and coordinator
// - share the one record: 121 background reads in each, asked at once, start at most 109 times in
// any rolling minute between them, and every read of each tab starts.
test("two query clients over one record start at most 109 background reads in any rolling minute together, and both progress", async () => {
  await onFakeClock(async () => {
    const shared = new IDBFactory();
    const starts: { readonly tab: number; readonly at: number }[] = [];
    const tabs = [0, 1].map((index) => {
      const tab = openTab(shared);
      const api = createApiClient(
        async (input) => {
          starts.push({ at: Date.now(), tab: index });
          return Response.json({ key: String(input) });
        },
        undefined,
        sleep,
        "initial",
        tab.admission
      );
      const queryClient = new DispatchQueryClient({
        api,
        defaultOptions: { queries: { retry: false } },
      });
      return { queryClient, tab };
    });
    let answered = 0;
    try {
      for (const { queryClient } of tabs) {
        for (let issue = 1; issue <= 121; issue += 1) {
          const key = `CORE-${issue}`;
          void readInBackground(queryClient, () =>
            queryClient.prefetchQuery({
              queryFn: (context) => readerOf(context).getIssue(key),
              queryKey: ["issue", key],
            })
          ).then(() => {
            answered += 1;
          });
        }
      }
      await runUntil(
        tabs.map(({ tab }) => tab),
        tabs.map(({ tab }) => tab.waits),
        () => answered === 242,
        "every read of both tabs answered"
      );
      expect(busiestMinute(starts.map(({ at }) => at))).toBeLessThanOrEqual(CEILING);
      expect([0, 1].map((index) => starts.filter(({ tab }) => tab === index).length)).toEqual([
        121, 121,
      ]);
    } finally {
      for (const { queryClient } of tabs) queryClient.clear();
    }
  });
});

// Only a background read waits for the budget. While it holds no token, a read of the page's first
// load, a person's read, a person's prefetch and a write each start at once; a read mounted once
// the page's load is over is the page's own background read, which takes no exemption of the
// load's: it starts only once a token comes, 570 ms later.
test("initial, interactive and write requests start at once while the budget is empty, and a read mounted after the page's load waits for a token", async () => {
  await onFakeClock(async () => {
    const shared = new IDBFactory();
    const tab = openTab(shared);
    const sent: string[] = [];
    const api = createApiClient(
      async (input, init) => {
        const method = init?.method ?? "GET";
        sent.push(`${new Headers(init?.headers).get("Dispatch-Web-Read")} ${String(input)}`);
        return Response.json({ key: "CORE-9" }, { status: method === "POST" ? 201 : 200 });
      },
      undefined,
      sleep,
      "initial",
      tab.admission
    );
    const queryClient = new DispatchQueryClient({
      api,
      defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
    });
    const mount = (key: string) =>
      new QueryObserver(queryClient, {
        queryFn: (context: QueryFunctionContext) => readerOf(context).getIssue(key),
        queryKey: ["issue", key],
      }).subscribe(() => {});
    const observers: (() => void)[] = [];
    try {
      openPageLoadScope(queryClient);
      observers.push(mount("CORE-1"));
      await runUntil([tab], [tab.waits], () => sent.length === 1, "the page's first read sent");
      await turn();
      // The load is over once its reads have settled and none has joined them for a while.
      jest.advanceTimersByTime(READ_SCOPE_QUIET_MS);
      await budgetOf(shared, 0);
      const emptiedAt = Date.now();
      observers.push(mount("CORE-2"));
      void api.reading({ purpose: "initial" }).getIssue("CORE-3");
      void api.reading(INTERACTIVE_READ).getIssue("CORE-4");
      void queryClient.prefetchQuery({
        queryFn: (context) => readerOf(context).getIssue("CORE-5"),
        queryKey: ["issue", "CORE-5"],
      });
      void api.createIssue({ project: "CORE", title: "Ship the widgets" }, { key: "write-1" });
      await runUntil(
        [tab],
        [tab.waits],
        () => tab.waits.ends.size > 0,
        "the mount's read waiting for a token"
      );
      expect(sent).toEqual([
        "initial /api/v1/issues/CORE-1",
        "initial /api/v1/issues/CORE-3",
        "interactive /api/v1/issues/CORE-4",
        "interactive /api/v1/issues/CORE-5",
        "write /api/v1/issues",
      ]);
      await runUntil([tab], [tab.waits], () => sent.length === 6, "the mount's read sent");
      expect(sent.at(-1)).toBe("background /api/v1/issues/CORE-2");
      expect(Date.now() - emptiedAt).toBe(ADMISSION_REFILL_MS);
    } finally {
      for (const unsubscribe of observers) unsubscribe();
      queryClient.clear();
    }
  });
});

// A background read's wait for its start is no silence of Dispatch's: the read's deadline
// (`REQUEST_DEADLINE_MS`, 30 s) starts only once the budget lets it go, so a read that waited 20 s
// for its start and is answered 15 s after it was sent - 35 s after it was asked - is answered.
test("a background read that waits 20 s for its start and is answered within the deadline after it is sent is answered", async () => {
  await onFakeClock(async () => {
    const held = heldAdmission();
    const sent: number[] = [];
    const client = createApiClient(
      (_input, init) => {
        sent.push(Date.now());
        const { promise, resolve, reject } = Promise.withResolvers<Response>();
        const answer = setTimeout(() => resolve(Response.json({ key: "CORE-1" })), 15_000);
        const signal = init?.signal;
        signal?.addEventListener(
          "abort",
          () => {
            clearTimeout(answer);
            reject(signal.reason);
          },
          { once: true }
        );
        return promise;
      },
      undefined,
      sleep,
      "initial",
      held.admission
    ).reading(BACKGROUND_READ);
    const askedAt = Date.now();
    const outcome: Promise<unknown> = client.getIssue("CORE-1").then(
      (answer) => ({ answer }),
      (error: unknown) => ({ error })
    );
    await turn();
    jest.advanceTimersByTime(20_000);
    await turn();
    expect({ sent, waiting: held.waiting() }).toEqual({ sent: [], waiting: 1 });
    held.grant();
    await turn();
    jest.advanceTimersByTime(15_000);
    expect(await outcome).toEqual({ answer: { key: "CORE-1" } });
    expect(sent).toEqual([askedAt + 20_000]);
    expect(held.starts()).toBe(1);
  });
});

// A caller that calls its read off while the read waits for its start ends it there: the read
// rejects with the caller's reason, nothing is sent, then or once a token comes, and no timer is
// left behind - neither the budget's wait for a token nor the read's deadline, which never started.
test("a background read called off while it waits for its start sends nothing and leaves no timer", async () => {
  await onFakeClock(async () => {
    const shared = new IDBFactory();
    const tab = openTab(shared);
    await budgetOf(shared, 0);
    const sent: string[] = [];
    const client = createApiClient(
      async (input) => {
        sent.push(String(input));
        return Response.json({ login: "alice" });
      },
      undefined,
      sleep,
      "initial",
      tab.admission
    ).reading(BACKGROUND_READ);
    const controller = new AbortController();
    const reason = new Error("the reader went elsewhere");
    const outcome = client
      .githubRest("user", { signal: controller.signal })
      .catch((error: unknown) => error);
    await runUntil(
      [tab],
      [tab.waits],
      () => tab.waits.ends.size > 0,
      "the read waiting for a token"
    );
    controller.abort(reason);
    expect(await outcome).toBe(reason);
    expect(tab.waiting()).toBe(0);
    expect(timersOut()).toBe(0);
    jest.advanceTimersByTime(10_000);
    for (let round = 0; round < 20; round += 1) await turn();
    expect(sent).toEqual([]);
  });
});

// A query can leave the cache after the budget hands its start out but before the continuation
// hands its request to transport. It sends nothing then, and still releases the start: otherwise
// the next tab's claim would wait for a request that will never be sent.
test("a read released after admission but before transport sends nothing and releases its start", async () => {
  const held = heldAdmission();
  const released = new AbortController();
  const sent: string[] = [];
  const reason = new Error("the query left the cache");
  const client = createApiClient(
    async (input) => {
      sent.push(String(input));
      return Response.json({ key: "CORE-1" });
    },
    undefined,
    sleep,
    "initial",
    held.admission
  ).reading({
    origin: "targeted",
    purpose: "background",
    query: {
      composing: () => {},
      ended: new AbortController().signal,
      promoted: new AbortController().signal,
      released: released.signal,
      targeted: new AbortController().signal,
    },
  });
  const outcome = client.getIssue("CORE-1").catch((error: unknown) => error);
  held.grant();
  // The admission's await resumes before this task; the send's continuation resumes after it.
  queueMicrotask(() => released.abort(reason));
  expect(await outcome).toBe(reason);
  expect({ sent, starts: held.starts() }).toEqual({ sent: [], starts: 1 });
});

test("a transport that throws as it is called still releases its admitted start", async () => {
  const held = heldAdmission();
  const reason = new Error("transport failed before returning a promise");
  const client = createApiClient(
    () => {
      throw reason;
    },
    undefined,
    sleep,
    "initial",
    held.admission
  ).reading(BACKGROUND_READ);
  const outcome = client.getIssue("CORE-1").catch((error: unknown) => error);
  held.grant();
  expect(await outcome).toMatchObject({ cause: reason, name: "NetworkError" });
  expect(held.starts()).toBe(1);
});

/** One tab that replayed, as the rows below draw it: five issues (`keys`), each holding an answer
 *  and drawn through one query client over the tab's admission, while the browser's budget holds
 *  no token, so the whole-cache refresh after an incomplete replay fetches each again and each of
 *  those reads waits for its start. `sent` lists each request as transport took it, and
 *  `fetches` counts each issue's fetches. */
interface ReplayedTab {
  readonly tab: Tab;
  readonly queryClient: DispatchQueryClient;
  readonly keys: readonly string[];
  readonly sent: string[];
  readonly fetches: Record<string, number>;
}

/** Runs `row` on the fake clock over a `ReplayedTab`, and lets its queries go after it. */
async function onReplayedTab(row: (page: ReplayedTab) => Promise<void>): Promise<void> {
  await onFakeClock(async () => {
    const shared = new IDBFactory();
    const tab = openTab(shared);
    const sent: string[] = [];
    const api = createApiClient(
      async (input) => {
        sent.push(String(input));
        return Response.json({ key: String(input) });
      },
      undefined,
      sleep,
      "initial",
      tab.admission
    );
    const queryClient = new DispatchQueryClient({
      api,
      defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
    });
    trackQueryFetches(queryClient);
    const keys = ["CORE-1", "CORE-2", "CORE-3", "CORE-4", "CORE-5"];
    const fetches: Record<string, number> = {};
    // Each query holds an answer and is drawn, so the whole-cache refresh fetches each again.
    const observers = keys.map((key) => {
      queryClient.setQueryData(["issue", key], { key });
      return new QueryObserver(queryClient, {
        queryFn: (context: QueryFunctionContext) => {
          fetches[key] = (fetches[key] ?? 0) + 1;
          return readerOf(context).getIssue(key);
        },
        queryKey: ["issue", key],
      }).subscribe(() => {});
    });
    try {
      await budgetOf(shared, 0);
      await row({ fetches, keys, queryClient, sent, tab });
    } finally {
      for (const unsubscribe of observers) unsubscribe();
      queryClient.clear();
    }
  });
}

/** On `page`, the whole-cache refresh after an incomplete replay queues a read of each issue, and
 *  100 ms on, while each read still waits for its start, an event refreshes `target`. */
async function targetWhileRecoveryWaits(
  { queryClient, sent, tab }: ReplayedTab,
  target: RefreshTarget
): Promise<void> {
  refreshQueries(queryClient);
  await runUntil(
    [tab],
    [tab.waits],
    () => tab.waits.ends.size > 0,
    "the recovery reads waiting for a token"
  );
  expect({ sent, waiting: tab.waiting() }).toEqual({ sent: [], waiting: 5 });
  jest.advanceTimersByTime(100);
  refreshQueries(queryClient, [target]);
}

/** Runs `page` until it has sent `sends` requests, and on long past the second after the last
 *  fetch began, when a fetch an issue still owed would start. Answers each issue's fetches, the
 *  requests sent, and how many still wait for their start. */
async function afterSends(
  { fetches, sent, tab }: ReplayedTab,
  sends: number
): Promise<{ fetches: Record<string, number>; sent: string[]; waiting: number }> {
  await runUntil([tab], [tab.waits], () => sent.length === sends, `${sends} reads sent`);
  jest.advanceTimersByTime(2 * MIN_REFETCH_INTERVAL_MS);
  for (let round = 0; round < 20; round += 1) await turn();
  return { fetches, sent, waiting: tab.waiting() };
}

// In the tab that replayed, the whole-cache refresh after an incomplete replay queues a recovery
// read of every query the tab holds. An event that names one of those queries while its read
// still waits for its start moves that very read to `targeted` (`retargetFetchOut`): the budget
// admits it next, ahead of every recovery read asked before it. It had sent nothing, so its
// answer is composed after the event and pays the event's refresh: no second fetch of that query
// follows it.
test("in one tab, a targeted refresh of a query whose recovery read waits for its start makes that read the next admitted, and no second fetch follows it", async () => {
  await onReplayedTab(async (page) => {
    const { fetches, keys, sent, tab } = page;
    await targetWhileRecoveryWaits(page, { exact: true, queryKey: ["issue", "CORE-5"] });
    await runUntil([tab], [tab.waits], () => sent.length === 1, "the first read sent");
    expect(sent).toEqual(["/api/v1/issues/CORE-5"]);
    await runUntil([tab], [tab.waits], () => sent.length === keys.length, "every read sent");
    // Long past the second after CORE-5's fetch began, when a fetch it still owed would start.
    jest.advanceTimersByTime(2 * MIN_REFETCH_INTERVAL_MS);
    for (let round = 0; round < 20; round += 1) await turn();
    expect({ fetches, sent, waiting: tab.waiting() }).toEqual({
      fetches: { "CORE-1": 1, "CORE-2": 1, "CORE-3": 1, "CORE-4": 1, "CORE-5": 1 },
      sent: [
        "/api/v1/issues/CORE-5",
        "/api/v1/issues/CORE-1",
        "/api/v1/issues/CORE-2",
        "/api/v1/issues/CORE-3",
        "/api/v1/issues/CORE-4",
      ],
      waiting: 0,
    });
  });
});

// An event's target that tests the answer (`RefreshTarget.when`) of a query whose recovery read
// waits for its start does not wait for that read's answer: the read composes all of its answer
// after the event (`fetchOutComposesAfterNow`), so the test is judged on the answer the query
// holds, as for a query with no read out. Accepted, the read is moved to `targeted` as for a
// target with no test: the budget admits it next, and no second fetch of that query follows it.
test("in one tab, a targeted refresh whose test accepts the answer held by a query whose recovery read waits for its start makes that read the next admitted, and no second fetch follows it", async () => {
  await onReplayedTab(async (page) => {
    const { keys, sent, tab } = page;
    await targetWhileRecoveryWaits(page, {
      exact: true,
      queryKey: ["issue", "CORE-5"],
      when: (data) => data !== undefined,
    });
    await runUntil([tab], [tab.waits], () => sent.length === 1, "the first read sent");
    expect(sent).toEqual(["/api/v1/issues/CORE-5"]);
    expect(await afterSends(page, keys.length)).toEqual({
      fetches: { "CORE-1": 1, "CORE-2": 1, "CORE-3": 1, "CORE-4": 1, "CORE-5": 1 },
      sent: [
        "/api/v1/issues/CORE-5",
        "/api/v1/issues/CORE-1",
        "/api/v1/issues/CORE-2",
        "/api/v1/issues/CORE-3",
        "/api/v1/issues/CORE-4",
      ],
      waiting: 0,
    });
  });
});

// A targeted background read that waits for its start has composed nothing of its answer yet,
// like a recovery read that waits: an event that names its query while it waits is answered by
// that read, whose whole answer is composed after the event, so no second request of that query
// follows it once the second since its fetch began has passed.
test("a targeted background read waiting for admission pays an event's refresh debt without a second request", async () => {
  await onFakeClock(async () => {
    const held = heldAdmission();
    const sent: string[] = [];
    const api = createApiClient(
      async (input) => {
        sent.push(String(input));
        return Response.json({ key: "CORE-1" });
      },
      undefined,
      sleep,
      "initial",
      held.admission
    );
    const queryClient = new DispatchQueryClient({
      api,
      defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
    });
    trackQueryFetches(queryClient);
    const queryKey = ["issue", "CORE-1"];
    // The query holds an answer and is drawn, so a refresh that names it fetches it again.
    queryClient.setQueryData(queryKey, { key: "CORE-1" });
    const unsubscribe = new QueryObserver(queryClient, {
      queryFn: (context: QueryFunctionContext) => readerOf(context).getIssue("CORE-1"),
      queryKey,
    }).subscribe(() => {});
    try {
      const target: RefreshTarget = { exact: true, queryKey };
      refreshQueries(queryClient, [target]);
      await turnsUntil(() => held.waiting() === 1, "the targeted read waiting for its start");
      expect(sent).toEqual([]);
      jest.advanceTimersByTime(100);
      refreshQueries(queryClient, [target]);
      held.grant();
      await turnsUntil(
        () => sent.length === 1 && queryClient.getQueryState(queryKey)?.fetchStatus === "idle",
        "the targeted read answered"
      );
      // Long past the second after its fetch began, when a fetch the query still owed would
      // start, with each claim such a fetch makes let through, so it would reach transport.
      jest.advanceTimersByTime(2 * MIN_REFETCH_INTERVAL_MS);
      for (let round = 0; round < 20; round += 1) {
        await turn();
        held.grant();
      }
      expect({ sent, waiting: held.waiting() }).toEqual({
        sent: ["/api/v1/issues/CORE-1"],
        waiting: 0,
      });
    } finally {
      unsubscribe();
      queryClient.clear();
    }
  });
});

// A no-route attempt has already handed the recovery fetch to transport. Its retry waits behind
// an older unrelated recovery read, and a comment edit must move that retry ahead immediately,
// without waiting for its answer.
for (const family of ["comments", "asks"] as const) {
  test(`a project-document comment edit moves its queued recovery ${family} retry ahead of an older unrelated recovery read`, async () => {
    await onFakeClock(async () => {
      const shared = new IDBFactory();
      const tab = openTab(shared);
      const sent: string[] = [];
      const documentPath = `/api/v1/artifacts/artifact-1/${family}${family === "asks" ? "?state=all" : ""}`;
      const api = createApiClient(
        async (input) => {
          const path = String(input);
          sent.push(path);
          if (path === documentPath) {
            return sent.length === 1 ? noRoute("GET", path) : Response.json([]);
          }
          return Response.json({ key: "OTHER-1" });
        },
        undefined,
        recordedSleep().sleep,
        "initial",
        tab.admission
      );
      const queryClient = new DispatchQueryClient({
        api,
        defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
      });
      trackQueryFetches(queryClient);
      const observers: (() => void)[] = [];
      try {
        queryClient.setQueryData(["artifact", "artifact-1", family], []);
        queryClient.setQueryData(["issue", "OTHER-1"], { key: "OTHER-1" });
        observers.push(
          // Comments and asks answer different types; the row reads only HTTP order, not data.
          new QueryObserver<unknown>(queryClient, {
            queryFn: (context: QueryFunctionContext) =>
              family === "comments"
                ? readerOf(context).listArtifactComments("artifact-1")
                : readerOf(context).listArtifactAsks("artifact-1"),
            queryKey: ["artifact", "artifact-1", family],
          }).subscribe(() => {})
        );
        observers.push(
          new QueryObserver(queryClient, {
            queryFn: (context: QueryFunctionContext) => readerOf(context).getIssue("OTHER-1"),
            queryKey: ["issue", "OTHER-1"],
          }).subscribe(() => {})
        );
        await budgetOf(shared, 1);
        refreshQueries(queryClient);
        // Move no clock: the only token starts the document read, and the unrelated read is
        // already waiting when the no-route answer queues the document's retry.
        await turnsUntil(
          () => sent.length === 1 && tab.waiting() === 2,
          "the unrelated recovery read and document retry waiting for admission"
        );
        expect(sent).toEqual([documentPath]);

        const actor = { id: "alice", kind: "user" } as const;
        const edited: DispatchEvent = {
          actor,
          artifact_id: "artifact-1",
          created_at: "2026-12-08T00:00:00Z",
          id: 1,
          issue_key: null,
          notify: true,
          payload: {
            anchor: null,
            answers: null,
            artifact_id: "artifact-1",
            artifact_name: "Plan",
            artifact_slug: "plan",
            ask_id: null,
            author: actor,
            body: "Edited discussion",
            created_at: "2026-12-07T00:00:00Z",
            deleted_at: null,
            deleted_by: null,
            deliveries: [],
            edited_at: "2026-12-08T00:00:00Z",
            id: "11111111-2222-4333-8444-555555555555",
            issue_key: null,
            mentions: [],
            project_key: "CORE",
            reply_block: null,
            reply_to: null,
            resolved: false,
            resolved_at: null,
            resolved_by: null,
            suggestion: null,
            turn: null,
          },
          project: "CORE",
          seq: 1,
          type: "comment.edited",
        };
        refreshQueries(queryClient, eventRefreshTargets(edited));
        await runUntil(
          [tab],
          [tab.waits],
          () => sent.length === 2,
          "the next physical request sent"
        );
        expect(sent).toEqual([documentPath, documentPath]);
      } finally {
        for (const unsubscribe of observers) unsubscribe();
        queryClient.clear();
      }
    });
  });
}

// The same target, whose test rejects the answer the query holds, moves nothing: the read keeps
// its place behind the recovery reads asked before it. Its test would accept any other answer,
// the one that read brings among them, but that answer is composed after the event, so no test
// judges it, and no second fetch of that query follows it.
test("in one tab, a targeted refresh whose test rejects the answer held by a query whose recovery read waits for its start moves nothing, and no second fetch follows that read", async () => {
  await onReplayedTab(async (page) => {
    const held = page.queryClient.getQueryData(["issue", "CORE-5"]);
    await targetWhileRecoveryWaits(page, {
      exact: true,
      queryKey: ["issue", "CORE-5"],
      when: (data) => data !== held,
    });
    expect(await afterSends(page, page.keys.length)).toEqual({
      fetches: { "CORE-1": 1, "CORE-2": 1, "CORE-3": 1, "CORE-4": 1, "CORE-5": 1 },
      sent: [
        "/api/v1/issues/CORE-1",
        "/api/v1/issues/CORE-2",
        "/api/v1/issues/CORE-3",
        "/api/v1/issues/CORE-4",
        "/api/v1/issues/CORE-5",
      ],
      waiting: 0,
    });
  });
});

// Offline, TanStack pauses each fetch of the whole-cache refresh as it starts, before its query
// function runs, so no read is decided for it yet. An event that names one of those queries marks
// its fetch (`retargetFetchOut`), and once the network returns that fetch's read is decided as a
// recovery read already moved to `targeted`: the budget admits it ahead of the recovery reads
// whose requests were asked before it. It may be given up before it ever runs, so it pays
// nothing of the event's refresh: a targeted fetch of that query follows it, once the second
// since the paused fetch began has passed, and the budget admits that one ahead of them too.
test("in one tab, a recovery fetch the network paused as it started, which a targeted refresh reached, is admitted before the recovery reads asked before it once the network returns", async () => {
  await onReplayedTab(async (page) => {
    const { fetches, keys, queryClient, sent, tab } = page;
    // A mounted client resumes its paused fetches when the network returns, as the page's does
    // (`QueryClientProvider` mounts it).
    queryClient.mount();
    onlineManager.setOnline(false);
    try {
      refreshQueries(queryClient);
      jest.advanceTimersByTime(100);
      refreshQueries(queryClient, [{ exact: true, queryKey: ["issue", "CORE-5"] }]);
      for (let round = 0; round < 20; round += 1) await turn();
      expect({
        fetches,
        fetchStatus: keys.map((key) => queryClient.getQueryState(["issue", key])?.fetchStatus),
        sent,
        waiting: tab.waiting(),
      }).toEqual({ fetches: {}, fetchStatus: keys.map(() => "paused"), sent: [], waiting: 0 });
      onlineManager.setOnline(true);
      await turnsUntil(() => tab.waiting() === keys.length, "every read waiting for its start");
      // Their functions ran in the cache's order, so CORE-5's request was asked last.
      expect(Object.keys(fetches)).toEqual([...keys]);
      await runUntil([tab], [tab.waits], () => sent.length === 1, "the first read sent");
      expect(sent).toEqual(["/api/v1/issues/CORE-5"]);
      expect(await afterSends(page, keys.length + 1)).toEqual({
        fetches: { "CORE-1": 1, "CORE-2": 1, "CORE-3": 1, "CORE-4": 1, "CORE-5": 2 },
        sent: [
          "/api/v1/issues/CORE-5",
          "/api/v1/issues/CORE-5",
          "/api/v1/issues/CORE-1",
          "/api/v1/issues/CORE-2",
          "/api/v1/issues/CORE-3",
          "/api/v1/issues/CORE-4",
        ],
        waiting: 0,
      });
    } finally {
      onlineManager.setOnline(true);
      queryClient.unmount();
    }
  });
});
