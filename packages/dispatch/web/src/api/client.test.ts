import { expect, spyOn, test } from "bun:test";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE, type Sleep, sleep } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";

import { runningPage } from "../__tests__/running-page";
import { deploymentChanged } from "../features/shell/DeploymentResilience";
import {
  ApiError,
  createApiClient,
  type FetchImplementation,
  isNoRoute,
  MissingReadContextError,
  type UploadImplementation,
} from "./client";
import { DispatchQueryClient, queryRetry } from "./query-client";
import { readerOf } from "./read-purpose";
import { type WebReadKind, webBrowserIdentifier, webTabIdentifier } from "./request-context";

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
