/** Measures the first real document and entry response of a tested page/build side.
 *  Paths and environment values are join keys for native build/test-spawn evidence, not files a
 *  downstream reader opens. Equal body hashes identify bytes, not their source commit. */
import { createHash, randomUUID } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { expectTimeout } from "./expect-timeout";
import {
  type DispatchProcess,
  entryChunkIn,
  responseAttributionHeader,
  webDistOf,
} from "./harness-processes";
import type { ProxiedRequest } from "./round-robin-proxy";
import type { Page, Response, TestInfo } from "./test";
import { type Dist, distCommit } from "./two-builds-pair";

const workerInvocation = randomUUID();
const pages = new WeakMap<Page, string>();
const envoyDirectory = fileURLToPath(new URL("../../envoy", import.meta.url));

/** Preserve the original names and values, including unset inputs. Never copy the stack manifest:
 *  it contains database credentials. Native evidence supplies the build/source expectation. */
const environmentNames = [
  "TEST_TARGET",
  "TEST_BINARY",
  "TEST_WORKSPACE",
  "TEST_RUN_NUMBER",
  "TEST_ATTEMPT",
  "TEST_RANDOM_SEED",
  "TEST_SHARD_INDEX",
  "TEST_TOTAL_SHARDS",
  "TEST_UNDECLARED_OUTPUTS_DIR",
  "XML_OUTPUT_FILE",
  "GITHUB_RUN_ID",
  "GITHUB_RUN_ATTEMPT",
  "GITHUB_JOB",
  "GITHUB_SHA",
  "DISPATCH_PREVIOUS_BUILD",
  "DISPATCH_FIRST_ROLLOUT_BUILD",
  "FIRST_ROLLOUT_COMMIT",
  "DISPATCH_E2E_FIRST_ROLLOUT_COMMIT",
  "DISPATCH_E2E_BINARY_B",
  "DISPATCH_E2E_SERVER_BIN",
  "DISPATCH_E2E_WEB_DIST",
  "DISPATCH_E2E_WEB_DIST_B",
  "DISPATCH_E2E_RETENTION_BUILD",
] as const;

/** What ties a side's dist to a build, by the kind of dist the side serves. */
type SourceBinding =
  | "native-test-spawn-declared-input-digests"
  | "build-dispatch-build-directory-commit-file"
  | "none";

/** In a Bazel browser target, this tree's own dist (`webDistOf("a")`) is
 *  `//packages/dispatch:web_dist`, a Bazel build output and a declared input of the test spawn:
 *  Bazel records each of its files' digests among that spawn's inputs, and the build spawn that
 *  wrote it in the same execution log, so the dist is tied to the sources that build read. No
 *  browser target inherits `GITHUB_SHA`, so no expected commit comes from the test spawn's
 *  environment. A dist with a `COMMIT` beside it (`distCommit`) is a `build-dispatch-build.sh`
 *  directory, known by that file alone: a plain workflow step can write such a directory with no
 *  Bazel build spawn and no receipt, so its label claims neither. Any other dist has no binding.
 *  Neither label alone shows which sources were built. */
function sourceBindingOf(dir: string): SourceBinding {
  const resolved = resolve(dir);
  if (resolved === webDistOf("a")) return "native-test-spawn-declared-input-digests";
  return distCommit(resolved) === undefined ? "none" : "build-dispatch-build-directory-commit-file";
}

export interface BrowserBuildSide {
  readonly dist: Dist;
  readonly origin: string;
  readonly pageProcess: DispatchProcess;
  readonly assetProcess: DispatchProcess;
  readonly apiProcess: DispatchProcess;
  readonly runtimeRum: boolean;
  /** Distinguishes the given pair from a retention override on the same process. */
  readonly side: string;
}

interface Attribution {
  readonly id: string;
  readonly origin: string;
  readonly process: string;
}

interface RuntimeInsertion {
  readonly format: "dispatch-rum-config/application-json-v1";
  readonly offset: number;
  readonly bytes_base64: string;
}

/** Raw served bytes and the build component they contain. Only the document can have the
 *  harness's runtime insertion; an entry's component hash is always its raw response hash. */
export interface BrowserBodyMeasurement {
  readonly url: string;
  readonly status: number;
  readonly body_bytes: number;
  readonly sha256: string;
  readonly body_base64: string | null;
  readonly component_sha256: string;
  readonly expected_component_sha256: string | null;
  readonly receipt_component_path: string;
  readonly runtime_insertion: RuntimeInsertion | null;
  readonly named_entry: string | null;
  readonly attribution: Attribution | null;
  readonly proxy_request: ProxiedRequest | null;
}

export interface BrowserResponseExpectation {
  readonly component: string;
  readonly sha256: string | undefined;
  readonly process: DispatchProcess;
  readonly runtimeRum: boolean;
}

async function proxyRequests(origin: string): Promise<ProxiedRequest[]> {
  const response = await fetch(new URL("/_proxy/requests", origin));
  if (response.status !== 200) throw new Error(`proxy request log answered ${response.status}`);
  return (await response.json()) as ProxiedRequest[];
}

/** servePage inserts just this inert runtime configuration before the last </head>. Preserve the
 *  raw document too, so a native reader can recompute both hashes without opening a runner path. */
function compiledDocument(bytes: Buffer): {
  readonly bytes: Buffer;
  readonly insertion: RuntimeInsertion;
} {
  const html = bytes.toString("utf8");
  const open = '<script id="dispatch-rum-config" type="application/json">';
  const start = html.indexOf(open);
  const end = html.indexOf("</script>\n", start);
  const after = end + "</script>\n".length;
  const head = html.lastIndexOf("</head>");
  if (
    start < 0 ||
    start !== html.lastIndexOf(open) ||
    end < 0 ||
    after !== (head < 0 ? html.length : head)
  ) {
    throw new Error("document has no single bounded runtime RUM insertion at the served position");
  }
  const config = JSON.parse(html.slice(start + open.length, end));
  if (
    Object.keys(config).sort().join(",") !== "applicationId,clientToken,env,proxy,site" ||
    !/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(
      config.applicationId
    ) ||
    !/^pub[0-9a-f]{32}$/.test(config.clientToken) ||
    config.env !== "rolling-release-e2e" ||
    config.site !== "us3.datadoghq.com" ||
    config.proxy !== "/api/v2/rum/forward"
  ) {
    throw new Error("document runtime RUM insertion differs from the harness fixture");
  }
  const offset = Buffer.byteLength(html.slice(0, start));
  const inserted = Buffer.from(html.slice(start, end + "</script>\n".length));
  const expected = `${open}${JSON.stringify({
    applicationId: config.applicationId,
    clientToken: config.clientToken,
    site: config.site,
    env: config.env,
    proxy: config.proxy,
  })}</script>\n`;
  if (!inserted.equals(Buffer.from(expected))) {
    throw new Error("document runtime RUM insertion is not the server's exact JSON encoding");
  }
  return {
    bytes: Buffer.concat([bytes.subarray(0, offset), bytes.subarray(offset + inserted.length)]),
    insertion: {
      format: "dispatch-rum-config/application-json-v1",
      offset,
      bytes_base64: inserted.toString("base64"),
    },
  };
}

/** Both the hash and attribution are read from this browser response, never from a second fetch.
 *  A fresh proxy log id is required: a cached or locally fulfilled response is not served evidence.
 *  Exported so the byte, runtime-insertion and attribution refusals have narrow controls. */
export async function measureBrowserResponse(
  response: Pick<Response, "body" | "headerValue" | "url" | "status" | "fromServiceWorker">,
  {
    component,
    sha256: expectedSha256,
    process: expectedProcess,
    runtimeRum,
  }: BrowserResponseExpectation,
  before: ReadonlySet<string>,
  requests: readonly ProxiedRequest[],
  problems: string[],
  capturedBytes?: Buffer
): Promise<BrowserBodyMeasurement> {
  const bytes = capturedBytes ?? (await response.body());
  const sha256 = createHash("sha256").update(bytes).digest("hex");
  const isDocument = component === "web/index.html";
  let componentSha256 = sha256;
  let insertion: RuntimeInsertion | null = null;
  let namedEntry: string | null = null;
  if (isDocument) {
    try {
      namedEntry = entryChunkIn(bytes.toString("utf8"), response.url());
      if (runtimeRum) {
        const compiled = compiledDocument(bytes);
        componentSha256 = createHash("sha256").update(compiled.bytes).digest("hex");
        insertion = compiled.insertion;
      }
    } catch (error) {
      problems.push(`${component}: ${String(error)}`);
    }
  }
  const raw = await response.headerValue(responseAttributionHeader);
  let attribution: Attribution | null = null;
  try {
    const parsed = JSON.parse(raw ?? "null");
    if (
      typeof parsed?.id !== "string" ||
      typeof parsed?.origin !== "string" ||
      typeof parsed?.process !== "string"
    ) {
      throw new Error("missing proxy attribution");
    }
    attribution = parsed;
  } catch {
    problems.push(`${component}: no valid ${responseAttributionHeader}`);
  }
  const url = new URL(response.url());
  const forwarded = requests.filter((request) => request.id === attribution?.id);
  if (
    attribution === null ||
    attribution.process !== expectedProcess ||
    before.has(attribution.id) ||
    forwarded.length !== 1 ||
    forwarded[0]?.upstream !== expectedProcess ||
    forwarded[0]?.method !== "GET" ||
    forwarded[0]?.path !== `${url.pathname}${url.search}` ||
    response.fromServiceWorker()
  ) {
    problems.push(`${component}: no fresh server response from Dispatch ${expectedProcess}`);
  }
  if (response.status() !== 200) problems.push(`${component}: answered ${response.status()}`);
  if (expectedSha256 === undefined || componentSha256 !== expectedSha256) {
    problems.push(
      `${component}: component sha256 ${componentSha256} differs from ${expectedSha256 ?? "absent expectation"}`
    );
  }
  return {
    url: response.url(),
    status: response.status(),
    body_bytes: bytes.length,
    sha256,
    body_base64: isDocument ? bytes.toString("base64") : null,
    component_sha256: componentSha256,
    expected_component_sha256: expectedSha256 ?? null,
    receipt_component_path: component,
    runtime_insertion: insertion,
    named_entry: namedEntry,
    attribution,
    proxy_request: forwarded[0] ?? null,
  };
}

/** Install before the navigation. Call once per page/build side, before any of its entry bytes
 *  could be cached. Later same-side navigations keep their existing compatibility assertions;
 *  their cached entries cannot replace this first served-body measurement. */
export async function measureBrowserLoad<T>(
  page: Page,
  side: BrowserBuildSide,
  info: TestInfo,
  navigate: () => Promise<T>
): Promise<T> {
  const origin = new URL(side.origin).origin;
  const before = new Set((await proxyRequests(origin)).map((request) => request.id));
  const bodies = new Map<Response, Promise<PromiseSettledResult<Buffer>[]>>();
  const captureBody = (response: Response) => {
    const request = response.request();
    const url = new URL(response.url());
    if (
      request.frame() === page.mainFrame() &&
      url.origin === origin &&
      (request.isNavigationRequest() ||
        (request.resourceType() === "script" && url.pathname === side.dist.entry))
    ) {
      bodies.set(response, Promise.allSettled([response.body()]));
    }
  };
  page.on("response", captureBody);
  const documentResponse = page.waitForResponse(
    (response) =>
      response.request().isNavigationRequest() &&
      response.request().frame() === page.mainFrame() &&
      new URL(response.url()).origin === origin,
    { timeout: expectTimeout }
  );
  const entryResponse = page.waitForResponse(
    (response) =>
      response.request().frame() === page.mainFrame() &&
      response.request().resourceType() === "script" &&
      new URL(response.url()).origin === origin &&
      new URL(response.url()).pathname === side.dist.entry,
    { timeout: expectTimeout }
  );
  const problems: string[] = [];
  const [document, entry, navigated] = await Promise.allSettled([
    documentResponse,
    entryResponse,
    Promise.resolve().then(navigate),
  ]);
  page.off("response", captureBody);
  let requests: ProxiedRequest[] = [];
  try {
    requests = await proxyRequests(origin);
  } catch (error) {
    problems.push(`proxy log: ${String(error)}`);
  }
  let documentBody: BrowserBodyMeasurement | null = null;
  let entryBody: BrowserBodyMeasurement | null = null;
  for (const [kind, result] of [
    ["document", document],
    ["entry", entry],
  ] as const) {
    if (result.status === "rejected") {
      problems.push(`${kind}: ${String(result.reason)}`);
      continue;
    }
    try {
      const captured = bodies.get(result.value);
      if (captured === undefined) throw new Error("response body was not captured");
      const [bytes] = await captured;
      if (bytes.status === "rejected") throw bytes.reason;
      const body = await measureBrowserResponse(
        result.value,
        {
          component: kind === "document" ? "web/index.html" : `web${side.dist.entry}`,
          sha256:
            kind === "document" ? side.dist.indexSha256 : side.dist.files.get(side.dist.entry),
          process: kind === "document" ? side.pageProcess : side.assetProcess,
          runtimeRum: side.runtimeRum,
        },
        before,
        requests,
        problems,
        bytes.value
      );
      if (kind === "document") {
        documentBody = body;
        if (body.named_entry !== side.dist.entry) {
          problems.push(`document: names ${body.named_entry}, not ${side.dist.entry}`);
        }
      } else {
        entryBody = body;
      }
    } catch (error) {
      problems.push(`${kind}: ${String(error)}`);
    }
  }
  if (navigated.status === "rejected") problems.push(`navigation: ${String(navigated.reason)}`);
  let sourceBinding: SourceBinding = "none";
  try {
    sourceBinding = sourceBindingOf(side.dist.dir);
  } catch (error) {
    problems.push(`artifact: ${String(error)}`);
  }
  let pageId = pages.get(page);
  if (pageId === undefined) {
    pageId = randomUUID();
    pages.set(page, pageId);
  }
  const id = randomUUID();
  const record = {
    schema: "dispatch-browser-consumption/v1",
    id,
    measured_at: new Date().toISOString(),
    invocation: {
      worker_id: workerInvocation,
      pid: process.pid,
      cwd: process.cwd(),
      envoy_directory: envoyDirectory,
      environment: Object.fromEntries(
        environmentNames.map((name) => [name, process.env[name] ?? null])
      ),
    },
    test: {
      id: info.testId,
      file: info.file,
      title_path: info.titlePath,
      project: info.project.name,
      retry: info.retry,
      repeat_each_index: info.repeatEachIndex,
      worker_index: info.workerIndex,
      parallel_index: info.parallelIndex,
      output_directory: info.outputDir,
    },
    page: {
      id: pageId,
      side: side.side,
      origin,
      page_process: side.pageProcess,
      asset_process: side.assetProcess,
      api_process: side.apiProcess,
    },
    artifact: {
      web_dist: side.dist.dir,
      resolved_web_dist: resolve(side.dist.dir),
      index_path: join(resolve(side.dist.dir), "index.html"),
      entry_path: join(resolve(side.dist.dir), side.dist.entry.slice(1)),
      source_binding: sourceBinding,
    },
    document: documentBody,
    entry: entryBody,
    valid: problems.length === 0,
    problems,
  };
  const name = `browser-consumption-${id}.json`;
  const path = process.env.TEST_UNDECLARED_OUTPUTS_DIR
    ? join(process.env.TEST_UNDECLARED_OUTPUTS_DIR, "browser-consumption", name)
    : info.outputPath(name);
  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, `${JSON.stringify(record, null, 2)}\n`);
  await info.attach(name, { contentType: "application/json", path });
  if (problems.length > 0 || navigated.status === "rejected") {
    throw new Error(`browser consumption ${id}:\n${problems.join("\n")}`);
  }
  return navigated.value;
}
