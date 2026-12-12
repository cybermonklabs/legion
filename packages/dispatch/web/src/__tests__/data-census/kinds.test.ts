import { describe, expect, test } from "bun:test";

import { CENSUS_KINDS, runCensus } from "../../../scripts/data-census/kinds";
import type { OpenApiDocument } from "../../../scripts/data-census/program";
import { createVirtualTree, type VirtualTreeOptions } from "./virtual-tree";

const SAMPLE_OPENAPI: OpenApiDocument = {
  components: {
    schemas: {
      IssueRow: {
        properties: {
          id: { type: "string" },
          key: { type: "string" },
          status: { type: "string" },
          title: { type: "string" },
        },
      },
    },
  },
  paths: {
    "/api/v1/issues": {
      get: {
        parameters: [
          { in: "query", name: "limit" },
          { in: "query", name: "offset" },
          { in: "query", name: "project" },
        ],
      },
    },
  },
};

describe("wire kinds", () => {
  test("assertion-of-any-or-unknown hits any, unknown, and Promise of either; misses typed values and as const", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          import { angleHit } from "./angle";
          export function hits(raw: unknown, response: Response, pUnknown: Promise<unknown>) {
            const a = JSON.parse("{}") as { x: number };
            const b = raw as string;
            const c = response.json() as Promise<{ ok: boolean }>;
            const d = pUnknown as Promise<string>;
            return [a, b, c, d, angleHit(raw)];
          }
          export function misses(s: string, pStr: Promise<string>) {
            const a = s as string;
            const b = ["a", "b"] as const;
            const c = pStr as Promise<string>;
            const d = (1 as number);
            return [a, b, c, d];
          }
        `,
        "web/src/angle.ts": `
          export function angleHit(raw: unknown) {
            return <number>raw;
          }
        `,
      },
    });

    const result = runCensus(tree, "wire");
    expect(result.counts["assertion-of-any-or-unknown"]).toBe(5);
    expect(result.hits["assertion-of-any-or-unknown"].map((h) => h.symbol)).toEqual([
      "<number>raw",
      'JSON.parse("{}") as { x: number }',
      "raw as string",
      "response.json() as Promise<{ ok: boolean }>",
      "pUnknown as Promise<string>",
    ]);
  });

  test("hand-written-wire-type hits matching interfaces and object type literals; misses generated heritage, intersections, 1-prop, and non-matching", () => {
    const tree = createVirtualTree({
      files: {
        "/virtual/packages/contracts/src/dispatch-api.generated.ts": `
          export interface GeneratedIssue {
            id: string;
            key: string;
            title: string;
            status: string;
          }
        `,
        "web/src/main.tsx": `
          import type { GeneratedIssue } from "../../../contracts/src/dispatch-api.generated";

          // Hits: 2+ properties all in IssueRow schema, no generated heritage
          export interface HandIssue {
            id: string;
            title: string;
          }
          // Hits: object type literal matching operation parameters
          export type HandQuery = {
            limit: number;
            project: string;
          };

          // Miss: only 1 property
          export interface SingleProp {
            id: string;
          }
          // Miss: heritage clause names generated type
          export interface ExtendedIssue extends GeneratedIssue {
            id: string;
            title: string;
          }
          // Miss: object type literal joined by & to generated type
          export type RefinedIssue = GeneratedIssue & {
            id: string;
            title: string;
          };
          // Miss: property not in any schema or parameter set
          export interface LocalState {
            id: string;
            localOnlyField: boolean;
          }
        `,
      },
      openapiDocs: [SAMPLE_OPENAPI],
    });

    const result = runCensus(tree, "wire");
    expect(result.counts["hand-written-wire-type"]).toBe(2);
    expect(result.hits["hand-written-wire-type"].map((h) => h.symbol)).toEqual([
      "HandIssue (IssueRow)",
      "HandQuery (/api/v1/issues get)",
    ]);
  });

  test("api-path-literal hits /api/v1 and /api/v2 outside web/src/api and misses inside web/src/api", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          import { insideApi } from "./api/client";
          import { outsideApi } from "./features/page";
          export const x = [insideApi, outsideApi];
        `,
        "web/src/api/client.ts": `
          export const insideApi = ["/api/v1/issues", "/api/v2/asks"];
        `,
        "web/src/features/page.ts": `
          export function outsideApi(id: string) {
            const a = "/api/v1/issues";
            const b = \`/api/v2/asks/\${id}\`;
            const c = "/api/github/checks";
            const d = "/healthz";
            return [a, b, c, d];
          }
        `,
      },
    });

    const result = runCensus(tree, "wire");
    expect(result.counts["api-path-literal"]).toBe(2);
    expect(result.hits["api-path-literal"].map((h) => h.file)).toEqual([
      "web/src/features/page.ts",
      "web/src/features/page.ts",
    ]);
  });

  test("api-path-literal counts a /api/v1 or /api/v2 path anywhere in a literal: a route glob, a whole URL, and a template's middle or tail part, once for a template", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          export function routes(origin: string, id: string) {
            const glob = "**/api/v1/broadcasts";
            const url = "https://example.com/api/v2/asks?limit=1";
            const middle = \`\${origin}/api/v2/asks/\${id}\`;
            const tail = \`\${origin}/api/v1/issues\`;
            const twice = \`/api/v1/issues/\${id}/api/v2/asks\`;
            return [glob, url, middle, tail, twice];
          }
        `,
      },
    });

    const result = runCensus(tree, "wire");
    expect(result.hits["api-path-literal"].map((h) => h.line)).toEqual([3, 4, 5, 6, 7]);
  });

  test("api-path-literal counts no longer word that holds the path's letters: /api/v10, /api/v1-beta, /api/v2.json, /myapi/v1 or /api/v2x", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          export function routes(origin: string) {
            return ["/api/v10/issues", "/api/v1-beta", "/api/v2.json", "/myapi/v1/issues", \`\${origin}/api/v2x\`];
          }
        `,
      },
    });

    expect(runCensus(tree, "wire").counts["api-path-literal"]).toBe(0);
  });

  test("e2e-api-route-literal hits /api/ and /auth/ only in e2e/api.ts", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `export const ok = 1;`,
        "e2e/api.ts": `
          export const r1 = "/api/v1/issues";
          export const r2 = (id: string) => \`/auth/login/\${id}\`;
          export const nonRoute = "/healthz";
        `,
        "e2e/other.ts": `
          export const other = "/auth/whoami";
        `,
      },
    });

    const result = runCensus(tree, "wire");
    expect(result.counts["e2e-api-route-literal"]).toBe(2);
    expect(result.hits["e2e-api-route-literal"].map((h) => h.file)).toEqual([
      "e2e/api.ts",
      "e2e/api.ts",
    ]);
  });

  test("e2e-api-route-literal counts an /api/ or /auth/ path anywhere in a literal of e2e/api.ts: a route glob and a template's middle or tail part, and no longer word", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `export const ok = 1;`,
        "e2e/api.ts": `
          export function routes(origin: string, id: string) {
            const glob = "**/auth/whoami";
            const middle = \`\${origin}/api/v1/issues/\${id}\`;
            const tail = \`\${origin}/auth/login\`;
            const longer = ["/myapi/issues", "/oauth/login", \`\${origin}/apis\`];
            return [glob, middle, tail, longer];
          }
        `,
      },
    });

    const result = runCensus(tree, "wire");
    expect(result.hits["e2e-api-route-literal"].map((h) => h.line)).toEqual([3, 4, 5]);
  });

  test("fetch-to-dispatch: excludes client.ts, counts tests, traces through 1 and 2 helpers, ignores non-Dispatch helper, inventories unreadable URLs", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          import { sendFromClient } from "./api/client";
          import { directCalls } from "./features/direct";
          export const x = [sendFromClient, directCalls];
        `,
        "web/src/api/client.ts": `
          export function sendFromClient() {
            return fetch("/api/v1/allowed-in-client");
          }
        `,
        "web/src/features/direct.ts": `
          export function directCalls(unknownUrl: string) {
            const a = window.fetch("/api/v1/window");
            const b = globalThis.fetch("/auth/whoami");
            const c = self.fetch("https://example.test/healthz");
            const d = fetch(unknownUrl);
            const localShadow = (fetch: (u: string) => void) => fetch("/api/v1/shadowed");
            return [a, b, c, d, localShadow];
          }
        `,
        "e2e/api.ts": `
          const baseUrl = "http://127.0.0.1:8080";
          function routeUrl(pattern: string): string {
            return pattern;
          }
          function oneHop(pattern: string) {
            const address = routeUrl(pattern);
            return fetch(new URL(address, baseUrl));
          }
          function inner(path: string) {
            return fetch(new URL(path, baseUrl));
          }
          function middle(pattern: string) {
            return inner(routeUrl(pattern));
          }
          function fakeOnly(path: string) {
            return fetch(\`http://127.0.0.1:9999\${path}\`);
          }
          export const callOne = () => oneHop("/api/v1/issues/{key}/artifacts");
          export const callTwo = () => middle("/api/v2/asks");
          export const callFake = () => fakeOnly("/_proxy/reset");
        `,
        "e2e/spec.e2e.ts": `
          export const specFetch = () => Bun.fetch("/api/v2/issues");
        `,
      },
    });

    const result = runCensus(tree, "wire");
    expect(result.counts["fetch-to-dispatch"]).toBe(5);
    expect(result.hits["fetch-to-dispatch"].map((h) => h.file).sort()).toEqual([
      "e2e/api.ts",
      "e2e/api.ts",
      "e2e/spec.e2e.ts",
      "web/src/features/direct.ts",
      "web/src/features/direct.ts",
    ]);
    expect(result.fetchUrlNotRead.map((h) => h.file)).toEqual(["web/src/features/direct.ts"]);
  });

  test("fetch-to-dispatch traces up to four call hops and stops before five", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          function h4(p: string) { return fetch(p); }
          function h3(p: string) { return h4(p); }
          function h2(p: string) { return h3(p); }
          function h1(p: string) { return h2(p); }
          export const fourHops = () => h1("/api/v1/four");

          function g5(p: string) { return fetch(p); }
          function g4(p: string) { return g5(p); }
          function g3(p: string) { return g4(p); }
          function g2(p: string) { return g3(p); }
          function g1(p: string) { return g2(p); }
          export const fiveHops = () => g1("/api/v1/five");
        `,
      },
    });

    const result = runCensus(tree, "wire");
    expect(result.counts["fetch-to-dispatch"]).toBe(1);
    expect(result.fetchUrlNotRead.length).toBe(1);
  });

  test("fetch-to-dispatch gives an unnamed callback a scope of its own: its parameters trace to neither the enclosing function's callers nor an outer binding of the same name, and its returns are not the enclosing function's", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          const xs: string[] = [];
          function f(x: string) {
            xs.map((u) => fetch(u));
            return x;
          }
          export const called = f("/api/v1/x");

          const url = "/api/v1/x";
          export const shadowed = xs.map((url) => fetch(url));

          function routeOf(ids: string[]) {
            ids.map((id) => {
              return "/api/v1/" + id;
            });
            return "https://example.test/healthz";
          }
          export const viaReturn = () => fetch(routeOf([]));
        `,
      },
    });

    const result = runCensus(tree, "wire");
    expect(result.hits["fetch-to-dispatch"]).toEqual([]);
    expect(result.fetchUrlNotRead.map((h) => h.symbol)).toEqual(["fetch(u)", "fetch(url)"]);
  });

  test("client-route-method counts public non-send methods of DispatchApiClient", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          import { DispatchApiClient } from "./api/client";
          export const c = new DispatchApiClient();
        `,
        "web/src/api/client.ts": `
          export class DispatchApiClient {
            constructor() {}
            private read() { return 1; }
            #internal() { return 2; }
            send() { return 3; }
            listIssues() { return 4; }
            public getIssue() { return 5; }
          }
        `,
      },
    });

    const result = runCensus(tree, "wire");
    expect(result.counts["client-route-method"]).toBe(2);
    expect(result.hits["client-route-method"].map((h) => h.symbol)).toEqual([
      "listIssues",
      "getIssue",
    ]);
  });

  test("api-types-export counts names exported by web/src/api/types.ts", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          import type { Alpha, Beta } from "./api/types";
          export type Pair = [Alpha, Beta];
        `,
        "web/src/api/types.ts": `
          type LocalOnly = string;
          export type Alpha = LocalOnly;
          export interface Beta { x: number }
          export const GAMMA = 1;
        `,
      },
    });

    const result = runCensus(tree, "wire");
    expect(result.counts["api-types-export"]).toBe(3);
    expect(result.hits["api-types-export"].map((h) => h.symbol).sort()).toEqual([
      "Alpha",
      "Beta",
      "GAMMA",
    ]);
  });

  test("zod-import and ajv-import count production imports of zod and ajv entry points, not generated checkers or tests", () => {
    const tree = createVirtualTree({
      files: {
        "/virtual/packages/dispatch/node_modules/zod/index.d.ts": `export const z: unknown;`,
        "/virtual/packages/dispatch/node_modules/zod/v4/index.d.ts": `export const z: unknown;`,
        "/virtual/packages/dispatch/node_modules/ajv/index.d.ts": `export default class Ajv {}`,
        "/virtual/packages/dispatch/node_modules/ajv/dist/2020.d.ts": `export default class Ajv2020 {}`,
        "web/src/main.tsx": `
          import { z } from "zod";
          import { z as z4 } from "zod/v4";
          import Ajv from "ajv";
          import Ajv2020 from "ajv/dist/2020";
          import { check } from "./generated-checker";
          export const used = [z, z4, Ajv, Ajv2020, check];
        `,
        "web/src/generated-checker.ts": `export const check = () => true;`,
        "web/src/main.test.ts": `
          import { z } from "zod";
          import Ajv from "ajv";
          export const testOnly = [z, Ajv];
        `,
      },
    });

    const result = runCensus(tree, "wire");
    expect(result.counts["zod-import"]).toBe(2);
    expect(result.counts["ajv-import"]).toBe(2);
  });
});

describe("reads kinds", () => {
  test("query-key-literal hits array literal queryKey (with or without as const) and misses non-array expressions", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          const shared = ["shared"];
          export const a = { queryKey: ["issues", 1] };
          export const b = { queryKey: ["inbox"] as const };
          export const c = { queryKey: shared };
        `,
      },
    });

    const result = runCensus(tree, "reads");
    expect(result.counts["query-key-literal"]).toBe(2);
  });

  test("query-key-literal counts each array-literal branch of a ?:, ?? or || that is a queryKey's value, and no branch that is not an array literal", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          export function keys(project: string | undefined, saved: string[] | undefined) {
            return [
              { queryKey: project === undefined ? ["issues", "all"] : ["issues", "one", project] },
              { queryKey: saved ?? ["saved"] },
              { queryKey: saved || (["fallback"] as const) },
              { queryKey: project === undefined ? saved : ["one"] },
              { queryKey: saved ?? project },
            ];
          }
        `,
      },
    });

    const result = runCensus(tree, "reads");
    expect(result.hits["query-key-literal"].map((h) => `${h.line} ${h.symbol}`)).toEqual([
      '4 ["issues", "all"]',
      '4 ["issues", "one", project]',
      '5 ["saved"]',
      '6 (["fallback"] as const)',
      '7 ["one"]',
    ]);
  });

  test("api-singleton-import hits production imports of api from client.ts and skips write-kind modules and other symbols", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          import { readIt } from "./features/reader";
          import { writeKind } from "./features/writes/my-write";
          import { errHelper } from "./features/errors";
          export const x = [readIt, writeKind, errHelper];
        `,
        "web/src/api/client.ts": `
          export const api = { get: () => 1 };
          export class ApiError extends Error {}
        `,
        "web/src/features/writes/write-store.ts": `
          export function defineWriteKind<T>(x: T): T { return x; }
        `,
        "web/src/features/reader.ts": `
          import { api } from "../api/client";
          export const readIt = () => api.get();
        `,
        "web/src/features/writes/my-write.ts": `
          import { api } from "../../api/client";
          import { defineWriteKind } from "./write-store";
          export const writeKind = defineWriteKind({ send: () => api.get() });
        `,
        "web/src/features/errors.ts": `
          import { ApiError } from "../api/client";
          export const errHelper = ApiError;
        `,
      },
    });

    const result = runCensus(tree, "reads");
    expect(result.counts["api-singleton-import"]).toBe(1);
    expect(result.hits["api-singleton-import"][0]?.file).toBe("web/src/features/reader.ts");
  });

  test("event-refresh-rule counts all four forms in event-refresh.ts and misses other files", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          import { handle } from "./api/event-refresh";
          import { other } from "./features/other";
          export const x = [handle, other];
        `,
        "web/src/api/event-refresh.ts": `
          type EventType = "comment.created" | "ask.opened";
          interface DispatchEvent { type: EventType }
          const TABLE: Partial<Record<EventType, true>> = {
            "comment.created": true,
            "ask.opened": true,
          };
          const NOT_EVENT_TABLE: Record<string, number> = {
            foo: 1,
          };
          export function handle(event: DispatchEvent) {
            if (event.type === "comment.created") {
              return { queryKey: ["comments"] };
            }
            switch (event.type) {
              case "ask.opened":
                return TABLE[event.type] ? NOT_EVENT_TABLE.foo : 0;
              default:
                return 0;
            }
          }
        `,
        "web/src/features/other.ts": `
          export function other(event: { type: string }) {
            if (event.type === "comment.created") return 1;
            return 0;
          }
        `,
      },
    });

    const result = runCensus(tree, "reads");
    // 2 record entries + 1 event.type comparison + 1 queryKey object + 1 case label = 5
    expect(result.counts["event-refresh-rule"]).toBe(5);
    const symbols = result.hits["event-refresh-rule"].map((h) => h.symbol);
    expect(symbols.some((s) => s.includes("record") && s.includes("TABLE"))).toBe(true);
    expect(symbols.some((s) => s.includes("event.type") && s.includes("handle"))).toBe(true);
    expect(symbols.some((s) => s.includes("queryKey") && s.includes("handle"))).toBe(true);
    expect(symbols.some((s) => s.includes("case") && s.includes("handle"))).toBe(true);
  });

  test("api-imports-feature counts value and type-only imports from features by web/src/api", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          import { a } from "./api/bridge";
          export const x = a;
        `,
        "web/src/features/inbox/state.ts": `
          export type State = { ok: boolean };
          export const initial = 1;
        `,
        "web/src/api/helper.ts": `export const h = 1;`,
        "web/src/api/bridge.ts": `
          import { initial } from "../features/inbox/state";
          import type { State } from "../features/inbox/state";
          import { h } from "./helper";
          export const a: State = { ok: initial === h };
        `,
      },
    });

    const result = runCensus(tree, "reads");
    expect(result.counts["api-imports-feature"]).toBe(2);
  });

  test("event-head-read hits property reads and destructuring; misses type declarations and object literals", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          interface WhoAmI { event_head: string }
          export const sample: WhoAmI = { event_head: "0" };
          export function readDirect(w: WhoAmI) { return w.event_head; }
          export function readDestructured(w: WhoAmI) { const { event_head } = w; return event_head; }
        `,
      },
    });

    const result = runCensus(tree, "reads");
    expect(result.counts["event-head-read"]).toBe(2);
  });

  test("timer-read lists refetchInterval (direct, spread factory, GitHub) and timer callbacks starting a read (including 61s via helper and ownQuery), skipping non-read timers", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          import { pollRoster, pollIssue, pollGithub, timerHelper, stepsCatchUp, uiOnlyTimer } from "./features/polls";
          export const x = [pollRoster, pollIssue, pollGithub, timerHelper, stepsCatchUp, uiOnlyTimer];
        `,
        "web/src/api/client.ts": `
          class DispatchApiClient {
            private read(path: string) { return Promise.resolve(path); }
            listAgents() { return this.read("/api/v1/agents"); }
            getIssue(key: string) { return this.read("/api/v1/issues/{key}"); }
            getGithubChecks() { return this.read("/api/github/checks"); }
          }
          export const api = new DispatchApiClient();
        `,
        "web/src/api/query-refresh.ts": `
          export function ownQuery(_client: unknown, _key: readonly unknown[], _fn: () => void) {
            return { read: () => {}, stop: () => {} };
          }
        `,
        "web/src/features/polls.ts": `
          import { api } from "../api/client";
          import { ownQuery } from "../api/query-refresh";

          function queryOptions<T>(o: T): T { return o; }
          function useQuery<T>(o: T): T { return o; }

          const agentsQuery = () => queryOptions({
            queryKey: ["agents"],
            queryFn: () => api.listAgents(),
          });
          const GITHUB = {
            meta: { github: true },
            refetchInterval: 30_000,
          } as const;

          export function pollRoster() {
            return useQuery({ ...agentsQuery(), refetchInterval: 15_000 });
          }
          export function pollIssue(id: string) {
            return useQuery({
              queryKey: ["issue", id],
              queryFn: () => api.getIssue(id),
              refetchInterval: 61_000,
            });
          }
          export function pollGithub() {
            return useQuery({
              ...GITHUB,
              queryKey: ["gh"],
              queryFn: () => api.getGithubChecks(),
            });
          }
          function runIssuePoll(key: string) {
            return api.getIssue(key);
          }
          export function timerHelper(key: string) {
            return setInterval(() => runIssuePoll(key), 61_000);
          }
          export function stepsCatchUp() {
            const owner = ownQuery(null, ["steps"], () => {});
            return window.setTimeout(owner.read, 5_000);
          }
          export function uiOnlyTimer(setDone: (v: boolean) => void) {
            return window.setTimeout(() => setDone(true), 1_000);
          }
        `,
      },
    });

    const result = runCensus(tree, "reads");
    expect(result.counts["timer-read"]).toBe(5);
    const symbols = result.hits["timer-read"].map((h) => h.symbol);
    expect(symbols.some((s) => s.includes("/api/v1/agents"))).toBe(true);
    expect(
      symbols.some((s) => s.includes("/api/v1/issues/{key}") && s.includes("refetchInterval"))
    ).toBe(true);
    expect(symbols.some((s) => s.includes("/api/github/checks") && s.includes("GitHub"))).toBe(
      true
    );
    expect(
      symbols.some((s) => s.includes("setInterval") && s.includes("/api/v1/issues/{key}"))
    ).toBe(true);
    expect(symbols.some((s) => s.includes("setTimeout") && s.includes("ownQuery"))).toBe(true);
  });

  test("timer-read lists no timer whose callback starts a write of the client, as a retry of a POST", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          import { retryOpenedHit, pollAgents } from "./features/timers";
          export const x = [retryOpenedHit, pollAgents];
        `,
        "web/src/api/client.ts": `
          class DispatchApiClient {
            private read(path: string) { return Promise.resolve(path); }
            private post(path: string, input: unknown) { return Promise.resolve([path, input]); }
            listAgents() { return this.read("/api/v1/agents"); }
            reportOpenedHit(id: string) {
              return this.post("/api/v1/search-records/{id}/opened-hits", { id });
            }
          }
          export const api = new DispatchApiClient();
        `,
        "web/src/features/timers.ts": `
          import { api } from "../api/client";
          export function retryOpenedHit(id: string) {
            return window.setTimeout(() => void api.reportOpenedHit(id), 5_000);
          }
          export function pollAgents() {
            return window.setInterval(() => void api.listAgents(), 61_000);
          }
        `,
      },
    });

    const result = runCensus(tree, "reads");
    const symbols = result.hits["timer-read"].map((h) => h.symbol);
    // The read on a timer is listed; the POST a timer retries is a write, no read on a timer.
    expect(symbols.some((s) => s.includes("/api/v1/agents"))).toBe(true);
    expect(symbols.filter((s) => s.includes("opened-hits"))).toEqual([]);
    expect(result.counts["timer-read"]).toBe(1);
  });
});

/** A package whose one production file is the entry point and holds nothing a kind counts. */
const MAIN_ONLY = { "web/src/main.tsx": "export const ok = 1;\n" };

const ZOD = {
  "/virtual/packages/dispatch/node_modules/zod/index.d.ts": "export const z: unknown;\n",
};

const AJV = {
  "/virtual/packages/dispatch/node_modules/ajv/dist/2020.d.ts": "export default class Ajv2020 {}\n",
  "/virtual/packages/dispatch/node_modules/ajv-formats/index.d.ts":
    "export default function addFormats(ajv: unknown): void;\n",
};

const TAB_STORAGE = {
  "web/src/features/writes/tab-storage.ts":
    "export const shape = { string: () => true };\nexport const readTabStorage = () => null;\n",
  "web/src/main.tsx": `export { consumer } from "./features/consumer";\n`,
};

const CLIENT_API = {
  "web/src/api/client.ts": "export const api = { get: () => 1 };\n",
  "web/src/main.tsx": `export { issues } from "./features/issues";\n`,
};

const REFRESH_RULE = `export function refresh(event: { type: string }) {
  return event.type === "comment.created" ? 1 : 0;
}
`;

/** For each breach kind of the census, by id: a package that plants one hit of the kind in
 *  `file`, and its near miss, a package that differs from it only across the line the kind draws
 *  and holds no hit of the kind. */
const PLANTED: Readonly<
  Record<
    string,
    {
      readonly file: string;
      readonly hit: VirtualTreeOptions;
      readonly nearMiss: VirtualTreeOptions;
    }
  >
> = {
  "api-imports-feature": {
    file: "web/src/api/bridge.ts",
    hit: {
      files: {
        "web/src/api/bridge.ts": `import { initial } from "../features/inbox/state";\nexport const bridge = initial;\n`,
        "web/src/features/inbox/state.ts": "export const initial = 1;\n",
        "web/src/main.tsx": `export { bridge } from "./api/bridge";\n`,
      },
    },
    // The import goes the other way, from a feature into web/src/api.
    nearMiss: {
      files: {
        "web/src/api/state.ts": "export const initial = 1;\n",
        "web/src/features/inbox/bridge.ts": `import { initial } from "../../api/state";\nexport const bridge = initial;\n`,
        "web/src/main.tsx": `export { bridge } from "./features/inbox/bridge";\n`,
      },
    },
  },
  "api-path-literal": {
    file: "web/src/main.tsx",
    hit: { files: { "web/src/main.tsx": `export const route = "/api/v1/issues";\n` } },
    // The same literal inside web/src/api.
    nearMiss: {
      files: {
        "web/src/api/routes.ts": `export const route = "/api/v1/issues";\n`,
        "web/src/main.tsx": `export { route } from "./api/routes";\n`,
      },
    },
  },
  "api-singleton-import": {
    file: "web/src/features/issues.ts",
    hit: {
      files: {
        ...CLIENT_API,
        "web/src/features/issues.ts": `import { api } from "../api/client";\nexport const issues = () => api.get();\n`,
      },
    },
    // The same import in a module that defines a write kind.
    nearMiss: {
      files: {
        ...CLIENT_API,
        "web/src/features/issues.ts": `import { api } from "../api/client";\nimport { defineWriteKind } from "./writes/write-store";\nexport const issues = defineWriteKind({ send: () => api.get() });\n`,
        "web/src/features/writes/write-store.ts":
          "export function defineWriteKind<T>(kind: T): T {\n  return kind;\n}\n",
      },
    },
  },
  "api-types-export": {
    file: "web/src/api/types.ts",
    hit: {
      files: {
        "web/src/api/types.ts": "export type One = string;\n",
        "web/src/main.tsx": `export type { One } from "./api/types";\n`,
      },
    },
    // The same export from another file of web/src/api.
    nearMiss: {
      files: {
        "web/src/api/wire.ts": "export type One = string;\n",
        "web/src/main.tsx": `export type { One } from "./api/wire";\n`,
      },
    },
  },
  "api-types-file": {
    file: "web/src/api/types.ts",
    hit: { files: { ...MAIN_ONLY, "web/src/api/types.ts": "export type One = string;\n" } },
    // A file of the same name outside web/src/api.
    nearMiss: { files: { ...MAIN_ONLY, "web/src/types.ts": "export type One = string;\n" } },
  },
  "ajv-import": {
    file: "web/src/main.tsx",
    hit: {
      files: {
        ...AJV,
        "web/src/main.tsx": `import Ajv2020 from "ajv/dist/2020";\nexport const used = Ajv2020;\n`,
      },
    },
    // A package whose name only starts with ajv.
    nearMiss: {
      files: {
        ...AJV,
        "web/src/main.tsx": `import addFormats from "ajv-formats";\nexport const used = addFormats;\n`,
      },
    },
  },
  "assertion-of-any-or-unknown": {
    file: "web/src/main.tsx",
    hit: {
      files: {
        "web/src/main.tsx":
          "export const parse = (text: string) => JSON.parse(text) as { a: string };\n",
      },
    },
    // An assertion whose operand has a type of its own.
    nearMiss: {
      files: { "web/src/main.tsx": "export const parse = (text: string) => text as string;\n" },
    },
  },
  "client-route-method": {
    file: "web/src/api/client.ts",
    hit: {
      files: {
        "web/src/api/client.ts":
          "export class DispatchApiClient {\n  send() {\n    return 1;\n  }\n  listIssues() {\n    return 2;\n  }\n}\n",
        "web/src/main.tsx": `export { DispatchApiClient } from "./api/client";\n`,
      },
    },
    // The same method, private.
    nearMiss: {
      files: {
        "web/src/api/client.ts":
          "export class DispatchApiClient {\n  send() {\n    return 1;\n  }\n  private listIssues() {\n    return 2;\n  }\n}\n",
        "web/src/main.tsx": `export { DispatchApiClient } from "./api/client";\n`,
      },
    },
  },
  "e2e-api-route-literal": {
    file: "e2e/api.ts",
    hit: { files: { ...MAIN_ONLY, "e2e/api.ts": `export const route = "/api/v1/issues";\n` } },
    // The same literal in another file of e2e/.
    nearMiss: {
      files: { ...MAIN_ONLY, "e2e/routes.ts": `export const route = "/api/v1/issues";\n` },
    },
  },
  "event-head-read": {
    file: "web/src/main.tsx",
    hit: {
      files: {
        "web/src/main.tsx":
          "export const head = (whoami: { event_head: string }) => whoami.event_head;\n",
      },
    },
    // The property named in a type and written in an object literal, never read.
    nearMiss: {
      files: {
        "web/src/main.tsx": `export const whoami: { event_head: string } = { event_head: "0" };\n`,
      },
    },
  },
  "event-refresh-rule": {
    file: "web/src/api/event-refresh.ts",
    hit: {
      files: {
        "web/src/api/event-refresh.ts": REFRESH_RULE,
        "web/src/main.tsx": `export { refresh } from "./api/event-refresh";\n`,
      },
    },
    // The same rule in another file.
    nearMiss: {
      files: {
        "web/src/features/refresh.ts": REFRESH_RULE,
        "web/src/main.tsx": `export { refresh } from "./features/refresh";\n`,
      },
    },
  },
  "fetch-to-dispatch": {
    file: "web/src/main.tsx",
    hit: { files: { "web/src/main.tsx": `export const load = () => fetch("/api/v1/issues");\n` } },
    // The same call in the client module.
    nearMiss: {
      files: {
        "web/src/api/client.ts": `export const load = () => fetch("/api/v1/issues");\n`,
        "web/src/main.tsx": `export { load } from "./api/client";\n`,
      },
    },
  },
  "hand-written-shapes-file": {
    file: "web/src/api/hand-written-shapes.md",
    hit: { extraExistingFiles: ["web/src/api/hand-written-shapes.md"], files: MAIN_ONLY },
    // A file of the same name outside web/src/api.
    nearMiss: { extraExistingFiles: ["web/src/hand-written-shapes.md"], files: MAIN_ONLY },
  },
  "hand-written-wire-type": {
    file: "web/src/main.tsx",
    hit: {
      files: {
        "web/src/main.tsx": "export interface HandIssue {\n  id: string;\n  title: string;\n}\n",
      },
      openapiDocs: [SAMPLE_OPENAPI],
    },
    // One property is no property of the schema.
    nearMiss: {
      files: {
        "web/src/main.tsx":
          "export interface LocalIssue {\n  id: string;\n  localOnly: boolean;\n}\n",
      },
      openapiDocs: [SAMPLE_OPENAPI],
    },
  },
  "query-key-literal": {
    file: "web/src/main.tsx",
    hit: { files: { "web/src/main.tsx": `export const issues = { queryKey: ["issues"] };\n` } },
    // The same key, named rather than written in place.
    nearMiss: {
      files: {
        "web/src/main.tsx": `const key = ["issues"];\nexport const issues = { queryKey: key };\n`,
      },
    },
  },
  "shared-worker": {
    file: "web/src/main.tsx",
    hit: {
      files: {
        "web/src/main.tsx": `export const worker = () => new SharedWorker("/worker.js");\n`,
      },
    },
    // The name in a string.
    nearMiss: { files: { "web/src/main.tsx": `export const worker = "SharedWorker";\n` } },
  },
  "tab-storage-shape-import": {
    file: "web/src/features/consumer.ts",
    hit: {
      files: {
        ...TAB_STORAGE,
        "web/src/features/consumer.ts": `import { shape } from "./writes/tab-storage";\nexport const consumer = shape;\n`,
      },
    },
    // Another name of the same module.
    nearMiss: {
      files: {
        ...TAB_STORAGE,
        "web/src/features/consumer.ts": `import { readTabStorage } from "./writes/tab-storage";\nexport const consumer = readTabStorage;\n`,
      },
    },
  },
  "zod-import": {
    file: "web/src/main.tsx",
    hit: {
      files: { ...ZOD, "web/src/main.tsx": `import { z } from "zod";\nexport const used = z;\n` },
    },
    // The same import in a unit test that the entry point reaches.
    nearMiss: {
      files: {
        ...ZOD,
        "web/src/main.test.ts": `import { z } from "zod";\nexport const used = z;\n`,
        "web/src/main.tsx": `export { used } from "./main.test";\n`,
      },
    },
  },
};

describe("each breach kind of the census", () => {
  for (const kind of CENSUS_KINDS.filter((each) => each.role === "breach")) {
    test(`${kind.id}: the census counts a planted hit once, in its file, and its near miss not at all`, () => {
      const planted = PLANTED[kind.id];
      if (planted === undefined) throw new Error(`no planted hit and near miss for ${kind.id}`);
      const hit = createVirtualTree(planted.hit);
      const nearMiss = createVirtualTree(planted.nearMiss);

      expect([hit.unknownReasons, nearMiss.unknownReasons]).toEqual([[], []]);
      expect(runCensus(hit, kind.group).hits[kind.id]?.map((each) => each.file)).toEqual([
        planted.file,
      ]);
      expect(runCensus(nearMiss, kind.group).counts[kind.id]).toBe(0);
    });
  }
});
