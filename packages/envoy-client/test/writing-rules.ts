import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { settled } from "@legion/test-fixtures/wait";
import { keyedLayer } from "./keyed-layer";
import { routeAnswer } from "./route-answers";

export const RULES_SESSION = "rules-session";
export const RULES_MARKER = "The test reader requests short sentences: rules-marker-827.";
export const RULES_COMMENT = "/api/v1/issues/DSP-1/comments";
const TOKEN = fixtureSecret("dsp");
const entry = fileURLToPath(new URL("../bin/dispatch.ts", import.meta.url));

export interface RulesRequest {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

/** A current keyed Dispatch stand-in. Each test owns its instance and stops its server. */
export function writingRulesStandin() {
  const requests: RulesRequest[] = [];
  const state = {
    refusal: "on" as "on" | "off",
    settingsStatus: 200,
    rulesStatus: 200,
    rulesNoRoute: 0,
    origins: [] as string[],
    beforeRules: undefined as (() => void | Promise<void>) | undefined,
    beforeSettings: undefined as (() => void | Promise<void>) | undefined,
    beforeComment: undefined as (() => void | Promise<void>) | undefined,
    answer: undefined as ((request: RulesRequest) => Response | undefined) | undefined,
  };
  const noRoute = (method: string, path: string) =>
    Response.json(
      { code: "NOT_FOUND", error: `${NO_ROUTE_MESSAGE_PREFIX}${method} ${path}` },
      { status: 404 }
    );
  const fetchImpl = keyedLayer(async (request: Request) => {
    const path = new URL(request.url).pathname;
    const text = await request.text();
    const body: unknown =
      text === ""
        ? undefined
        : request.headers.get("content-type")?.startsWith("application/json")
          ? JSON.parse(text)
          : text;
    requests.push({ method: request.method, path, body });
    if (path === "/api/v1/whoami") {
      return Response.json({
        kind: "agent",
        owner: null,
        project: null,
        scopes: [],
        service: null,
        session: null,
        origins: [new URL(request.url).origin, ...state.origins],
      });
    }
    if (path === "/api/v1/settings/writing-rules") {
      await state.beforeSettings?.();
      if (state.settingsStatus === 404) return noRoute(request.method, path);
      if (state.settingsStatus !== 200)
        return Response.json(
          { code: "UNAVAILABLE", error: "settings unavailable" },
          { status: state.settingsStatus }
        );
      return Response.json({ refusal: state.refusal, extra: [] });
    }
    if (path === "/api/v1/writing-rules") {
      await state.beforeRules?.();
      if (state.rulesNoRoute-- > 0) return noRoute(request.method, path);
      if (state.rulesStatus !== 200)
        return Response.json(
          { code: "UNAVAILABLE", error: "rules unavailable" },
          { status: state.rulesStatus }
        );
      return Response.json(
        routeAnswer(
          "POST /api/v1/writing-rules",
          {
            reader: "reader@example.com",
            text: RULES_MARKER,
          },
          200
        )
      );
    }
    if (path === RULES_COMMENT && request.method === "POST") {
      await state.beforeComment?.();
      return Response.json(
        routeAnswer(
          "POST /api/v1/issues/{key}/comments",
          {
            id: "dd111111-1111-4111-8111-111111111111",
            issue_key: "DSP-1",
            advice: {
              issue_status: "in_progress",
              session_writes_since_human: 0,
              your_open_asks: [],
            },
          },
          201
        ),
        { status: 201 }
      );
    }
    if (path === "/api/v1/issues/DSP-1/artifacts") {
      if (request.method === "GET") return Response.json([]);
      return Response.json(
        routeAnswer(
          "POST /api/v1/issues/{key}/artifacts",
          {
            artifact: {
              id: "aa111111-1111-4111-8111-111111111111",
              issue_key: "DSP-1",
              name: "brief.md",
              slug: "brief-md",
            },
            version: { number: 1 },
          },
          201
        ),
        { status: 201 }
      );
    }
    if (
      path === "/api/v1/markdown/round-trip" &&
      typeof body === "object" &&
      body !== null &&
      "markdown" in body
    ) {
      return Response.json(
        routeAnswer("POST /api/v1/markdown/round-trip", { markdown: body.markdown }, 200)
      );
    }
    if (path === "/api/v1/asks/open")
      return Response.json({
        session_id: RULES_SESSION,
        as_of: "2026-11-15T00:00:00Z",
        opened_since: false,
        count: 0,
        waiting_on_human: 0,
        waiting_on_agent: 0,
        asks: [],
      });
    const answer = state.answer?.({ method: request.method, path, body });
    if (answer !== undefined) return answer;
    if (request.method === "GET") return Response.json({});
    return noRoute(request.method, path);
  });
  const fetch: typeof globalThis.fetch = Object.assign(
    (input: Parameters<typeof globalThis.fetch>[0], init?: RequestInit) => {
      if (input instanceof Request) {
        return fetchImpl(init === undefined ? input : new Request(input, init));
      }
      return fetchImpl(new Request(String(input), init));
    },
    { preconnect: globalThis.fetch.preconnect }
  );
  return {
    state,
    requests,
    fetch,
    asked: (path: string) => requests.filter((request) => request.path === path),
    posted: () =>
      requests.filter((request) => request.path === RULES_COMMENT && request.method === "POST"),
    serve() {
      const server = Bun.serve({ hostname: loopbackHost(), port: 0, fetch: fetchImpl });
      return { url: server.url.origin, stop: () => server.stop(true) };
    },
  };
}

export function writingRulesEnvironment(
  root: string,
  url: string,
  extra: Record<string, string> = {}
): Record<string, string> {
  return {
    PATH: process.env["PATH"] ?? "",
    HOME: root,
    TMPDIR: process.env["TMPDIR"] ?? root,
    ...bunCacheOff,
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: RULES_SESSION,
    DISPATCH_STATE_DIR: join(root, "state"),
    DISPATCH_URL: url,
    DISPATCH_TOKEN: TOKEN,
    ...extra,
  };
}

export const rulesArguments = [
  "comment",
  "--issue",
  "DSP-1",
  "--body",
  "The deploy finished.",
] as const;

/** A real CLI process, as both host tests run it. No session state is simulated. */
export async function rulesCliChild(root: string, url: string, env: Record<string, string> = {}) {
  const child = Bun.spawn([process.execPath, entry, ...rulesArguments], {
    cwd: root,
    env: writingRulesEnvironment(root, url, env),
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  const outcome = Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  try {
    const [code, stdout, stderr] = await settled("the written-rules CLI child to exit", outcome);
    return { code, stdout, stderr };
  } finally {
    if (child.exitCode === null) child.kill("SIGKILL");
    await child.exited;
  }
}
