import { expect, test } from "bun:test";
import type { Page, Route } from "@playwright/test";

import { apiPath, isApiPath, issueKeysOf } from "./api-path";
import { SOURCE_KINDS, stripQuestionDocuments } from "./question-documents";
import { recordMapRequests } from "./question-map-fixture";
import { listedRequests } from "./review-routes";
import { watchAnswers } from "./task-drawing/surfaces";
import { holdReads } from "./undo-updates";

const ROOTS = ["v1", "v2", "internal"] as const;
const origin = "http://127.0.0.1:4319";

interface Routed {
  readonly answer?: unknown;
  readonly method?: string;
  readonly path: string;
}

function routedPage() {
  let taken: { handler: (route: Route) => Promise<void>; matches: (url: URL) => boolean };
  const page = {
    route: async (matches: (url: URL) => boolean, handler: (route: Route) => Promise<void>) => {
      taken = { handler, matches };
    },
  };
  const send = async ({ answer = {}, method = "GET", path }: Routed) => {
    const url = new URL(path, origin);
    if (!taken.matches(url)) return "not routed";
    const outcomes: unknown[] = [];
    await taken.handler({
      fallback: async () => {
        outcomes.push("fell back");
      },
      fetch: async () => ({
        headers: () => ({ "content-type": "application/json" }),
        json: async () => answer,
        ok: () => true,
      }),
      fulfill: async ({ json }: { json?: unknown }) => {
        outcomes.push(json ?? "answered");
      },
      request: () => ({ method: () => method, url: () => url.href }),
    } as unknown as Route);
    return outcomes[0] ?? "held";
  };
  return { page: page as unknown as Page, send };
}

test("a path under each root is one of the API's, and no other path is", () => {
  for (const root of ROOTS) {
    expect(apiPath(`/api/${root}/me/inbox`)).toBe("me/inbox");
    expect(isApiPath(`/api/${root}/issues/CORE-1`)).toBe(true);
  }
  for (const path of [
    "/api/v3/issues",
    "/api/v1",
    "/api/internal",
    "/api/github/rest/user",
    "/auth/whoami",
    "/",
  ]) {
    expect(isApiPath(path), path).toBe(false);
  }
});

test("a read of one issue, of a document at its address and of issues by key names the issues", () => {
  for (const root of ROOTS) {
    const issues = `/api/${root}/issues`;
    for (const read of [
      "/CORE-1",
      "/CORE-1?as_of=1",
      "/CORE-1/artifacts?slug=spec",
      "?key=CORE-1",
    ]) {
      expect(issueKeysOf(`${issues}${read}`), `${root} ${read}`).toEqual(["CORE-1"]);
    }
    expect(issueKeysOf(`${issues}?key=CORE-1&key=CORE-2&limit=2`), root).toEqual([
      "CORE-1",
      "CORE-2",
    ]);
    for (const read of ["", "?q=CORE-1", "/CORE-1/events", "/CORE-1/artifacts", "/CORE-1/a/b"]) {
      expect(issueKeysOf(`${issues}${read}`), `${root} ${read}`).toEqual([]);
    }
  }
});

test("holdReads holds a read and passes a write", async () => {
  for (const root of ROOTS) {
    const { page, send } = routedPage();
    const reads = await holdReads(page);
    reads.hold();
    expect(await send({ path: `/api/${root}/issues/CORE-1` }), root).toBe("held");
    expect(reads.held(), root).toBe(1);
    expect(await send({ method: "PATCH", path: `/api/${root}/issues/CORE-1` })).toBe("fell back");
  }
});

test("stripQuestionDocuments strips an answer and leaves the question map alone", async () => {
  for (const root of ROOTS) {
    const { page, send } = routedPage();
    const removed = await stripQuestionDocuments(page, SOURCE_KINDS);
    const answer = { id: "one", question_document: "spec" };
    expect(await send({ answer, path: `/api/${root}/asks/one` }), root).toEqual({
      id: "one",
    });
    expect(removed.fields, root).toBe(1);
    expect(await send({ answer, path: `/api/${root}/asks?limit=1` }), root).toEqual({
      id: "one",
    });
  }
  const { page, send } = routedPage();
  await stripQuestionDocuments(page, SOURCE_KINDS);
  for (const path of ["/api/v1/references/questions", "/api/v2/asks?source=comment:one"]) {
    expect(await send({ path }), path).toBe("fell back");
  }
});

test("recordMapRequests keeps a question map sent alone or in a batch, in either form", async () => {
  const forms = [
    { list: "questions", read: "/api/v1/references/questions?id=one&kind=comment" },
    { list: "items", read: "/api/v2/asks?source=comment%3Aone" },
  ];
  for (const { list, read } of forms) {
    const map = { document: "spec", [list]: [] };
    const batch = (member: unknown) => ({ items: [{ body: member, read, status: 200 }] });
    const batched = ROOTS.map(
      (root) => `/api/${root}/reference-reads?${new URLSearchParams({ read })}`
    );
    const asked = [
      { answer: map, document: "spec", path: read, status: 200, via: "direct" },
      ...batched.map((path) => ({
        answer: batch(map),
        document: "spec",
        path,
        status: 200,
        via: "reference-reads",
      })),
      {
        answer: batch({ document: "spec" }),
        document: null,
        path: batched[0] ?? "",
        status: 200,
        via: "reference-reads",
      },
    ];
    for (const { answer, document, path, status, via } of asked) {
      const listeners = new Map<string, (request: unknown) => unknown>();
      const page = {
        on: (event: string, listener: (request: unknown) => unknown) =>
          listeners.set(event, listener),
      };
      const sent = recordMapRequests(page as unknown as Page);
      const request = {
        method: () => "GET",
        response: async () => ({ json: async () => answer, ok: () => true, status: () => 200 }),
        url: () => `${origin}${path}`,
      };
      await listeners.get("request")?.(request);
      await listeners.get("requestfinished")?.(request);
      expect(sent, path).toEqual([
        { answered: true, document, id: "one", kind: "comment", read, status, via },
      ] as unknown as typeof sent);
    }
  }
});

test("watchAnswers with isApiPath keeps the answer of a read", async () => {
  const listeners: ((request: unknown) => void)[] = [];
  const page = { on: (_event: string, listener: () => void) => listeners.push(listener) };
  const answers = watchAnswers(page as unknown as Page, isApiPath);
  const paths = [...ROOTS.map((root) => `/api/${root}/references`), "/auth/whoami"];
  for (const path of paths) {
    for (const listener of listeners) {
      listener({
        method: () => "GET",
        response: async () => ({ json: async () => ({}) }),
        timing: () => ({ responseEnd: 1, startTime: 0 }),
        url: () => `${origin}${path}`,
      });
    }
  }
  await answers.settled();
  expect(answers.answers.map(({ path }) => path)).toEqual([
    "/api/v1/references",
    "/api/v2/references",
    "/api/internal/references",
  ]);
});

test("the Inbox number waits for each read that feeds it", async () => {
  const frame = {};
  const asked = [
    ...ROOTS.flatMap((root) => [`/api/${root}/me/threads`, `/api/${root}/credential-requests`]),
    "/auth/whoami",
  ].map((path) => `${origin}${path}`);
  const page = {
    mainFrame: () => frame,
    requests: async () =>
      [...asked, `${origin}/api/v2/issues/CORE-1`].map((url) => ({
        existingResponse: () => null,
        failure: () => null,
        isNavigationRequest: () => false,
        response: () => new Promise(() => undefined),
        url: () => url,
      })),
  };
  expect(await listedRequests(page as unknown as Page).inFlight()).toEqual(asked);
});
