import { readFileSync } from "node:fs";
import { DISPATCH_AS_OF_ABSENT_HEADER, parseAsOfAbsent } from "@legion/contracts";
import { artifactRow, type HeldArtifact } from "../artifact-list";
import { textReadOf, versionRead, versionReadOf } from "../document-reads";
import { onlyAsked, withoutVersions } from "../issue-answers";

const PRODUCER_COMMIT = "0d1dbd8b19ef7fbd0911654cf2b0534aa8dabaa3";
export const BASE_COMMIT = "ad514705991b18e8d0997ff5c80fca92e62a7c39";

export const SCENARIO_NAMES = ["bytes", "picture", "typeless"] as const;
export type ScenarioName = (typeof SCENARIO_NAMES)[number];

export const READER_CASES = [
  "bytes-latest",
  "bytes-version",
  "typeless-latest",
  "bytes-issue",
  "picture-issue",
  "typeless-issue",
  "project-list",
  "inbox",
] as const;
export type ReaderCase = (typeof READER_CASES)[number];

export interface Exchange {
  readonly commit: string;
  readonly source: string;
  readonly method: string;
  readonly route: string;
  readonly request_body_base64: string;
  readonly request_headers: readonly [string, string][];
  readonly status: number;
  readonly status_text: string;
  readonly http_version: string;
  readonly headers: readonly string[];
  readonly body_base64: string;
}

export interface Scenario {
  readonly project: string;
  readonly issue: string;
  readonly primary: string;
  readonly artifact: string;
  readonly slug: string;
  readonly name: string;
  readonly data: string;
}

export interface ReaderRun {
  readonly argv: readonly string[];
  readonly dispatch_url: string;
  readonly code: number;
  readonly signal: string | null;
  readonly stdout_base64: string;
  readonly stderr_base64: string;
  readonly picture_lines: readonly string[];
  readonly requests: readonly string[];
  readonly exchanges: readonly number[];
}

export interface Capture {
  readonly format: 1;
  readonly database: string;
  readonly server: {
    readonly commit: string;
    readonly binary_sha256: string;
    readonly web_index_sha256: string;
    readonly health: number;
  };
  readonly base_reader: { readonly commit: string; readonly bundle_sha256: string };
  readonly cut: string;
  readonly scenarios: Readonly<Record<ScenarioName, Scenario>>;
  readonly seeds: readonly {
    readonly helper: string;
    readonly statement: string;
    readonly rows: readonly string[];
    readonly parameters: readonly unknown[];
  }[];
  readonly exchanges: readonly Exchange[];
  readonly reads: Readonly<Record<string, number>>;
  readonly runs: Readonly<Record<string, ReaderRun>>;
}

const REGENERATE =
  "KIND_AT_CUT_BASE_BUILD=<stamped-base-build-dir> LEGION_PROOF_DEADLINE_MS=<epoch-ms> " +
  "DISPATCH_TEST_DATABASE_URL=<test-postgres-url> bash packages/envoy-client/test/kind-at-cut/capture.sh " +
  "--server <stamped-build-dir> --out <dir>";

function regenerationError(problem: string, options?: ErrorOptions): Error {
  return new Error(`${problem}. Regenerate with:\n${REGENERATE}`, options);
}

export function loadCaptureFile(path: string | URL): Capture {
  let capture: Capture;
  try {
    capture = JSON.parse(readFileSync(path, "utf8")) as Capture;
  } catch (cause) {
    throw regenerationError(`Cannot read real kind-at-cut capture ${path}`, { cause });
  }
  if (capture.format !== 1 || capture.base_reader.commit !== BASE_COMMIT) {
    throw regenerationError(`Capture ${path} has another format or base reader`);
  }
  if (capture.exchanges.some((exchange) => exchange.commit !== capture.server.commit)) {
    throw regenerationError(`Capture ${path} mixes serving commits`);
  }
  const health = capture.exchanges[capture.server.health];
  if (
    health === undefined ||
    health.route !== "/healthz" ||
    health.status !== 200 ||
    jsonBody<{ commit: string }>(health).commit !== capture.server.commit
  ) {
    throw regenerationError(`Capture ${path} has no matching /healthz build marker`);
  }
  for (const name of READER_CASES) {
    if (capture.runs[name] === undefined) {
      throw regenerationError(`Capture ${path} has no base command ${name}`);
    }
  }
  return capture;
}

export function loadCapture(which: "producer" | "base"): Capture {
  const path = new URL(`./captured/${which}.json`, import.meta.url);
  const capture = loadCaptureFile(path);
  const wanted = which === "producer" ? PRODUCER_COMMIT : BASE_COMMIT;
  if (capture.server.commit !== wanted) {
    throw regenerationError(`Capture ${path} is from ${capture.server.commit}, not ${wanted}`);
  }
  return capture;
}

export function bytesOf(exchange: Exchange): Buffer<ArrayBuffer> {
  return Buffer.from(exchange.body_base64, "base64");
}

export function jsonBody<T>(exchange: Exchange): T {
  return JSON.parse(bytesOf(exchange).toString("utf8")) as T;
}

export function headerOf(exchange: Exchange, name: string): string | undefined {
  const values: string[] = [];
  for (let index = 0; index < exchange.headers.length; index += 2) {
    if (exchange.headers[index]?.toLowerCase() === name.toLowerCase()) {
      values.push(exchange.headers[index + 1] ?? "");
    }
  }
  return values.length === 0 ? undefined : values.join(",");
}

export function absentOf(exchange: Exchange): string[] {
  return parseAsOfAbsent(headerOf(exchange, DISPATCH_AS_OF_ABSENT_HEADER));
}

export function answer(capture: Capture, label: string): Exchange {
  const index = capture.reads[label];
  const exchange = index === undefined ? undefined : capture.exchanges[index];
  if (exchange === undefined) throw regenerationError(`Capture has no read ${label}`);
  return exchange;
}

export function outputOf(run: ReaderRun): { code: number; stdout: string; stderr: string } {
  return {
    code: run.code,
    stdout: Buffer.from(run.stdout_base64, "base64").toString("utf8"),
    stderr: Buffer.from(run.stderr_base64, "base64").toString("utf8"),
  };
}

export function pictureLines(stdout: string): string[] {
  return stdout
    .split("\n")
    .filter(
      (line) =>
        line === "Pictures:" || line.startsWith("- image ") || line.startsWith("- not shown:")
    );
}

function routeKey(method: string, route: string): string {
  const url = new URL(route, "http://dispatch.test");
  url.searchParams.sort();
  return `${method} ${url.pathname}${url.search}`;
}

const ISSUE_READ = /^\/api\/v2(\/issues\/[^/]+)$/;

function asIssueReadV2(exchange: Exchange, url: URL): Exchange {
  const read = issueReadV2(jsonBody<RecordedIssue>(exchange), url.searchParams);
  return {
    ...exchange,
    route: `${url.pathname}${url.search}`,
    body_base64: Buffer.from(JSON.stringify(read)).toString("base64"),
  };
}

interface RecordedIssue {
  readonly artifacts: readonly { readonly versions?: unknown }[];
  readonly approval_gate?: unknown;
  readonly children?: unknown;
  readonly open_asks?: unknown;
  readonly progress?: unknown;
}

function issueReadV2(issue: RecordedIssue, query: URLSearchParams) {
  return onlyAsked(
    { ...issue, artifacts: issue.artifacts.map(withoutVersions) },
    ["approval_gate", "artifacts", "children", "open_asks", "progress"],
    query
  );
}

function ownerList({ pathname, searchParams }: URL): string | undefined {
  if (pathname !== "/api/v2/artifacts") return undefined;
  const project = searchParams.get("project");
  return project === null
    ? `/issues/${searchParams.get("issue")}/artifacts`
    : `/projects/${project}/artifacts`;
}

function asArtifactList(exchange: Exchange, url: URL): Exchange {
  const read = jsonBody<HeldArtifact | HeldArtifact[]>(exchange);
  const items = (Array.isArray(read) ? read : [read]).map(artifactRow);
  const headers = exchange.headers.map((value, index) =>
    exchange.headers[index - 1]?.toLowerCase() === DISPATCH_AS_OF_ABSENT_HEADER.toLowerCase() &&
    !Array.isArray(read)
      ? parseAsOfAbsent(value)
          .map((pointer) => `/items/0${pointer}`)
          .join(",")
      : value
  );
  return {
    ...exchange,
    headers,
    route: `${url.pathname}${url.search}`,
    body_base64: Buffer.from(JSON.stringify({ items, total: items.length, next: null })).toString(
      "base64"
    ),
  };
}

function responseOf(exchange: Exchange): Response {
  const headers = new Headers();
  for (let index = 0; index < exchange.headers.length; index += 2) {
    headers.append(exchange.headers[index] ?? "", exchange.headers[index + 1] ?? "");
  }
  return new Response(
    exchange.status === 204 || exchange.status === 304 ? null : bytesOf(exchange),
    {
      status: exchange.status,
      statusText: exchange.status_text,
      headers,
    }
  );
}

function recordedTextRoute(route: string): string | undefined {
  const url = new URL(route, "http://dispatch.test");
  const id = textReadOf(url);
  if (id === undefined) return undefined;
  const query = url.searchParams;
  if (query.get("include") === "text,blocks") query.set("blocks", "true");
  query.delete("include");
  return `/api/v1/artifacts/${id}/text${query.size === 0 ? "" : `?${query}`}`;
}

function underTheNewCode(exchange: Exchange): Exchange {
  const recorded = bytesOf(exchange).toString("utf8");
  const body = recorded.replace('"FILE_STORE_UNAVAILABLE"', '"FILE_STORE_UNCONFIGURED"');
  return { ...exchange, body_base64: Buffer.from(body).toString("base64") };
}

const NAMED_BY_SLUG = /^\/api\/v1\/(?:issues|projects)\/[^/]+\/artifacts\/[^/]+$/;

function namesArtifact(exchange: Exchange, id: string, cut: string | null): boolean {
  const url = new URL(exchange.route, "http://dispatch.test");
  return (
    exchange.status === 200 &&
    NAMED_BY_SLUG.test(url.pathname) &&
    url.searchParams.get("as_of") === cut &&
    jsonBody<{ id?: string }>(exchange).id === id
  );
}

function versionAnswer(
  route: string,
  exchanges: readonly Exchange[],
  recorded: (route: string) => Exchange
): Exchange | undefined {
  const url = new URL(route, "http://dispatch.test");
  const [id, number] = versionReadOf(url)?.split("@") ?? [];
  if (id === undefined) return undefined;
  const cut = url.searchParams.get("as_of");
  const at = cut === null ? "" : `?as_of=${encodeURIComponent(cut)}`;
  const artifact =
    exchanges.find((exchange) => namesArtifact(exchange, id, cut)) ??
    recorded(`/api/v1/artifacts/${id}${at}`);
  const { versions, ...row } = jsonBody<{ versions: { number: number; sha256?: string }[] }>(
    artifact
  );
  const version = versions.find((candidate) => String(candidate.number) === number);
  if (version === undefined) throw regenerationError(`${route} names no captured version`);
  if (version.sha256 === undefined)
    return underTheNewCode(recorded(`/api/v1/artifacts/${id}/versions/${number}${at}`));
  const body = JSON.stringify({
    ...row,
    ...versionRead(version, undefined, versions.at(-1)?.number),
  });
  return { ...artifact, body_base64: Buffer.from(body).toString("base64") };
}

export function replay(
  capture: Capture,
  runName?: string
): {
  readonly fetch: typeof fetch;
  readonly requests: string[];
  exchange(method: string, route: string): Exchange;
} {
  if (runName !== undefined && capture.runs[runName] === undefined) {
    throw regenerationError(`Capture has no command ${runName}`);
  }
  const indexes = [
    ...(runName === undefined ? [] : (capture.runs[runName]?.exchanges ?? [])),
    ...Object.values(capture.reads),
    ...capture.exchanges.map((_, index) => index),
  ];
  const recorded = new Map<string, Exchange>();
  for (const index of indexes) {
    const exchange = capture.exchanges[index];
    if (exchange === undefined || exchange.method !== "GET") continue;
    const key = routeKey(exchange.method, exchange.route);
    if (!recorded.has(key)) recorded.set(key, exchange);
  }
  const lookup = (method: string, route: string): Exchange => {
    const url = new URL(route, "http://dispatch.test");
    const issueRead = ISSUE_READ.exec(url.pathname)?.[1];
    if (issueRead !== undefined && !recorded.has(routeKey(method, route))) {
      const query = new URLSearchParams(url.searchParams);
      query.delete("include");
      query.delete("exclude");
      return asIssueReadV2(lookup(method, `/api/v1${issueRead}?${query}`), url);
    }
    const list = ownerList(url);
    if (list !== undefined && !recorded.has(routeKey(method, route))) {
      const slug = url.searchParams.get("slug");
      const query = new URLSearchParams(slug === null ? { unlinked: "true" } : {});
      const cut = url.searchParams.get("as_of");
      if (cut !== null) query.set("as_of", cut);
      const named = slug === null ? list : `${list}/${slug}`;
      return asArtifactList(lookup(method, `/api/v1${named}?${query}`), url);
    }
    const version =
      method === "GET"
        ? versionAnswer(route, [...recorded.values()], (stored) => lookup("GET", stored))
        : undefined;
    if (version !== undefined) return version;
    const text = method === "GET" ? recordedTextRoute(route) : undefined;
    const key = routeKey(method, text ?? route);
    const exchange = recorded.get(key);
    if (exchange === undefined) {
      throw regenerationError(`No captured HTTP response for ${key}`);
    }
    return text === undefined ? exchange : underTheNewCode(exchange);
  };
  const requests: string[] = [];
  const fetchImpl = (async (input: string | URL | Request, init?: RequestInit) => {
    const request = new Request(input, init);
    const url = new URL(request.url);
    requests.push(`${request.method} ${url.pathname}${url.search}`);
    return responseOf(lookup(request.method, `${url.pathname}${url.search}`));
  }) as typeof fetch;
  return { fetch: fetchImpl, requests, exchange: lookup };
}
