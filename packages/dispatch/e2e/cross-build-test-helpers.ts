import { dirname, join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { Y } from "@legion/proof-editor/sync-wire";
import type { BlockSchema } from "../web/src/api/types";
import { baseUrl, createIssue, createIssueArtifact, createProject } from "./api";
import { installedSchema } from "./block-schema";
import { measureBrowserLoad } from "./browser-consumption";
import { documentEditor } from "./editor";
import { expectTimeout } from "./expect-timeout";
import { harnessPorts } from "./harness-ports";
import {
  apiPinCookie,
  binaryB,
  type DispatchProcess,
  harnessProcessCount,
  pagePinCookie,
  pinnedTo,
  responseAttributionHeader,
  webDistOf,
} from "./harness-processes";
import type { SavedEditDocument } from "./kept-edits";
import { registeredInstance, stopProcess } from "./process-control";
import { proxyRequests, proxySockets } from "./proxy-client";
import { sql } from "./psql";
import type { ProxiedRequest, ProxiedSocket } from "./round-robin-proxy";
import { withStoredDocument } from "./safe-delete";
import {
  admits,
  manifestNumbers,
  readLiveFleet,
  readSchemaManifest,
  releaseCommitAt,
  releasePageFrom,
} from "./schema-admission";
import { settlesWithin } from "./settled";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { type Dist, readDist } from "./two-builds-pair";
import { signIn } from "./users";
import type { AuthenticationOutcome } from "./witness/doc-wire";
import { openRoomProbe, type RoomProbe } from "./witness/room-probe";
import { documentText, treeOf } from "./witness/shadow";

export const builds: Record<DispatchProcess, string> = {
  a: "this tree's build (Dispatch A)",
  b: binaryB === undefined ? "this tree's build (Dispatch B)" : "the previous build (Dispatch B)",
};

export const seedAgent = { kind: "session", id: "e2e-cross-build" } as const;

export const envoyDir = fileURLToPath(new URL("../../envoy", import.meta.url));

const buildB = binaryB === undefined ? undefined : dirname(binaryB);

export const schemaBuilds = {
  buildB,
  envoyDir,
  readCommit: readProcessCommit,
  tagManifestPath: process.env.RELEASE_SMOKE_TAG_MANIFEST,
};

export async function readProcessCommit(target: DispatchProcess): Promise<string> {
  const { dispatch, dispatchA, dispatchB } = harnessPorts();
  const { port, variable } =
    target === "b" ? dispatchB : harnessProcessCount === 1 ? dispatch : dispatchA;
  const source = `Dispatch ${target.toUpperCase()}'s /healthz`;
  if (port === 0) throw new Error(`${variable} is unset, so ${source} cannot be read`);
  const response = await fetch(`http://127.0.0.1:${port}/healthz`, {
    headers: { Host: new URL(baseUrl).host },
    redirect: "error",
  });
  if (!response.ok) throw new Error(`${source} returned HTTP ${response.status}`);
  const health: unknown = await response.json();
  if (health !== null && typeof health === "object" && "commit" in health) {
    if (health.commit === null) return "";
    if (typeof health.commit === "string") return health.commit;
  }
  throw new Error(`${source} did not report a commit`);
}

if (binaryB === undefined && webDistOf("b") !== webDistOf("a")) {
  throw new Error(
    `DISPATCH_E2E_WEB_DIST_B names ${webDistOf("b")}, a web dist other than this tree's ` +
      `${webDistOf("a")}, and DISPATCH_E2E_BINARY_B is unset, so Dispatch B would serve that ` +
      "page from this tree's server. Set DISPATCH_E2E_BINARY_B to the selected release's " +
      "envoy-dispatch or unset DISPATCH_E2E_WEB_DIST_B."
  );
}

export async function pinContext(
  context: BrowserContext,
  page: DispatchProcess,
  api: DispatchProcess
): Promise<void> {
  await context.addCookies([
    { name: pagePinCookie, url: baseUrl, value: page },
    { name: apiPinCookie, url: baseUrl, value: api },
  ]);
}

export async function splitContext(
  browser: Browser,
  page: DispatchProcess,
  api: DispatchProcess
): Promise<BrowserContext> {
  const context = await browser.newContext();
  await pinContext(context, page, api);
  await signIn(context, "alice");
  return context;
}

const measuredDists: Partial<Record<DispatchProcess, Dist>> = {};

export async function measuredLoad<T>(
  page: Page,
  pageProcess: DispatchProcess,
  apiProcess: DispatchProcess,
  navigate: () => Promise<T>
): Promise<T> {
  let dist = measuredDists[pageProcess];
  if (dist === undefined) {
    dist = readDist(webDistOf(pageProcess));
    measuredDists[pageProcess] = dist;
  }
  return measureBrowserLoad(
    page,
    {
      apiProcess,
      assetProcess: pageProcess,
      dist,
      origin: baseUrl,
      pageProcess,
      runtimeRum: binaryB === undefined,
      side: `${pageProcess} page / ${apiProcess} API`,
    },
    test.info(),
    navigate
  );
}

export function documentTextRequest(page: Page, document: SavedEditDocument) {
  const path = new RegExp(`^/api/v[12]/artifacts/${document.id}/text$`, "u");
  return page
    .waitForRequest(
      (request) => request.method() === "GET" && path.test(new URL(request.url()).pathname),
      { timeout: expectTimeout }
    )
    .catch(() => undefined);
}

export function proxiedRequests(): Promise<ProxiedRequest[]> {
  return proxyRequests(baseUrl);
}

export function socketsProxied(): Promise<ProxiedSocket[]> {
  return proxySockets(baseUrl);
}

export const savedEditText = "Written before the edits.";

export async function savedEditDocuments(
  title: string,
  names: readonly string[],
  project = "XB"
): Promise<SavedEditDocument[]> {
  const onA = { process: "a" } as const;
  await createProject(
    { key: project, name: project === "XB" ? "Cross build" : `Cross build ${project}` },
    onA
  );
  const issue = await createIssue({ project, title }, onA);
  const made: SavedEditDocument[] = [];
  for (const name of names) {
    const { artifact } = await createIssueArtifact(
      issue.key,
      { content: `# ${name}\n\n${savedEditText}\n`, name },
      onA
    );
    made.push({
      id: artifact.id,
      path: `/issues/${issue.key}/artifacts/${artifact.slug}`,
      shows: savedEditText,
    });
  }
  return made;
}

export function failedRegion(page: Page): Locator {
  return page.getByText(/Something went wrong in |Could not load /u);
}

export const capableSocket = {
  web_capabilities: "document-delete",
  delete_count: "0",
} as const;

export async function syncedProbe(
  browser: Browser,
  target: DispatchProcess,
  artifactId: string,
  query: Readonly<Record<string, string>> = {},
  scope: PageScope = "read-write"
): Promise<RoomProbe> {
  const probe = await openRoomProbe(browser, target, artifactId, "alice", query);
  const name = `the raw socket on ${target}${query.web_capabilities === undefined ? "" : " with the capability"}`;
  try {
    await expect
      .poll(() => probe.synced() || probe.failure() !== undefined || probe.closes.length > 0, {
        message: `${name} authenticated and took the room's state`,
        timeout: expectTimeout,
      })
      .toBe(true);
    expect(probe.failure(), name).toBeUndefined();
    expect(probe.closes, name).toEqual([]);
    expect(probe.scope(), name).toBe(scope);
    return probe;
  } catch (error) {
    await probe.close();
    throw error;
  }
}

export function paragraphEdit(state: Uint8Array, text: string): Uint8Array {
  const doc = new Y.Doc();
  try {
    Y.applyUpdate(doc, state);
    const before = Y.encodeStateVector(doc);
    doc.transact(() => {
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText(text)]);
      doc.getXmlFragment("prosemirror").push([paragraph]);
    });
    return Y.encodeStateAsUpdate(doc, before);
  } finally {
    doc.destroy();
  }
}

export function note(type: string, description: string): void {
  console.log(`${test.info().title}: ${type}: ${description}`);
  test.info().annotations.push({ description, type });
}

export function unknown(why: string): never {
  const reason = `UNKNOWN: ${why}`;
  note("precondition", reason);
  throw new Error(reason);
}

export function storedReading<T>(reading: Promise<T>): Promise<T> {
  return reading.catch((error: unknown) => {
    if (error instanceof Error && error.message.startsWith("UNKNOWN: ")) {
      unknown(error.message.slice("UNKNOWN: ".length));
    }
    throw error;
  });
}

export function checkFixtureText(text: string, document: SavedEditDocument, when: string): string {
  if (!text.includes(document.shows)) {
    unknown(`doc_updates did not return the original fixture text ${when}`);
  }
  return text;
}

export function checkedStoredDocument<T>(
  document: SavedEditDocument,
  when: string,
  inspect: (doc: Y.Doc, text: string) => T
): Promise<T> {
  return storedReading(
    withStoredDocument(document.id, (doc) =>
      inspect(doc, checkFixtureText(documentText(doc), document, when))
    )
  );
}

export type PageScope = "read-write" | "readonly";

/** A schema pair: the schema version a page or a build reads, and the version of the newest
 *  element it creates. */
export interface SchemaNumbers {
  readonly version: number;
  readonly creatable: number;
}

/** A live server_processes row, as readLiveFleet reads it. */
export interface RegistryRow {
  readonly instance: string;
  readonly commit: string;
  readonly schema_version: number;
  readonly schema_creatable: number;
}

/** The scope the admission rule (admits) gives a page with these schema numbers in this fleet. */
export function pageScopeIn(
  page: SchemaNumbers,
  live: readonly Pick<RegistryRow, "schema_version" | "schema_creatable">[],
  documentSince = 1
): PageScope {
  return admits(page, live, documentSince) ? "read-write" : "readonly";
}

/** A live build as its own reads give it: the commit its /healthz names, the schema numbers it
 *  ships and serves, and, where its log is read, the registry instance it registered. */
export interface InstalledBuild {
  readonly process: DispatchProcess;
  readonly commit: string;
  readonly pair: SchemaNumbers;
  readonly shipped: BlockSchema;
  readonly instance?: string | undefined;
}

function shippedManifest(target: DispatchProcess): Promise<BlockSchema> {
  return readSchemaManifest(
    target === "b" && buildB !== undefined
      ? join(buildB, "pmdoc/schema/blocks.json")
      : (schemaBuilds.tagManifestPath ??
          join(envoyDir, "internal/dispatch/pmdoc/schema/blocks.json"))
  );
}

/** Each live build's commit, read on its own port, and the schema numbers it ships, which must be
 *  the numbers it serves to `served`. `instanceOf` names the registry instance each build logged. */
export function readInstalledBuilds(
  liveBuilds: readonly DispatchProcess[],
  served: (target: DispatchProcess) => Promise<BlockSchema> = installedSchema,
  instanceOf?: (target: DispatchProcess) => string
): Promise<InstalledBuild[]> {
  const tagCommit = process.env.RELEASE_SMOKE_TAG_COMMIT;
  return Promise.all(
    liveBuilds.map(async (target) => {
      const [commit, shipped, installed] = await Promise.all([
        readProcessCommit(target),
        shippedManifest(target),
        served(target),
      ]);
      const expectedCommit =
        target === "b" && buildB !== undefined ? releaseCommitAt(buildB) : tagCommit;
      if (expectedCommit !== undefined && expectedCommit !== commit) {
        throw new Error(
          `Dispatch ${target.toUpperCase()} reports ${commit}, expected ${expectedCommit}`
        );
      }
      const pair = manifestNumbers(shipped);
      const observed = manifestNumbers(installed);
      if (observed.version !== pair.version || observed.creatable !== pair.creatable) {
        throw new Error(
          `Dispatch ${target.toUpperCase()} (${commit}) ships schema ${pair.version}/${pair.creatable} and serves ${observed.version}/${observed.creatable}`
        );
      }
      return { process: target, commit, pair, shipped, instance: instanceOf?.(target) };
    })
  );
}

/** GET /api/v1/schema/blocks pinned to `target`, refused unless the proxy names `target` as the
 *  process that answered it. */
export async function attributedSchema(target: DispatchProcess): Promise<BlockSchema> {
  const response = await fetch(new URL("/api/v1/schema/blocks", baseUrl), {
    headers: pinnedTo(target),
  });
  if (response.status !== 200) {
    throw new Error(`${builds[target]} answered GET /api/v1/schema/blocks ${response.status}`);
  }
  const attribution: unknown = JSON.parse(response.headers.get(responseAttributionHeader) ?? "{}");
  const answeredBy =
    attribution !== null && typeof attribution === "object" && "process" in attribution
      ? attribution.process
      : undefined;
  if (answeredBy !== target) {
    throw new Error(
      `the schema read pinned to ${builds[target]} was answered by ${JSON.stringify(answeredBy ?? null)}`
    );
  }
  return (await response.json()) as BlockSchema;
}

/** The live registry rows matched one to one with the builds: each row to the build whose reads
 *  give its commit and schema numbers, and its instance where the build's log names one. It is
 *  undefined when no such matching exists. */
export function attributeLiveRows<Row extends RegistryRow>(
  installed: readonly Pick<InstalledBuild, "process" | "commit" | "pair" | "instance">[],
  live: readonly Row[]
): Partial<Record<DispatchProcess, Row>> | undefined {
  if (live.length !== installed.length) return undefined;
  const left = [...live];
  const attributed: Partial<Record<DispatchProcess, Row>> = {};
  // A build that names its instance has one row it can take, so it takes it first; the rows the
  // other builds match match them alike, so any order of those finds a matching if one exists.
  const named = [...installed].sort(
    (x, y) => Number(x.instance === undefined) - Number(y.instance === undefined)
  );
  for (const build of named) {
    const index = left.findIndex(
      (row) =>
        (build.instance === undefined || row.instance === build.instance) &&
        row.commit === build.commit &&
        row.schema_version === build.pair.version &&
        row.schema_creatable === build.pair.creatable
    );
    const [row] = index === -1 ? [] : left.splice(index, 1);
    if (row === undefined || attributed[build.process] !== undefined) return undefined;
    attributed[build.process] = row;
  }
  return attributed;
}

/** The live registry and the build each of its rows belongs to. */
export interface AttributedFleet {
  readonly fleet: RegistryRow[];
  readonly attributed: Partial<Record<DispatchProcess, RegistryRow>>;
}

/** The live registry, once each of its rows is one build's own (attributeLiveRows). */
export async function attributedFleet(
  installed: readonly InstalledBuild[]
): Promise<AttributedFleet> {
  const named = installed.some(({ instance }) => instance !== undefined);
  const key = (instance: string | null, commit: string, version: number, creatable: number) =>
    JSON.stringify(named ? [instance, commit, version, creatable] : [commit, version, creatable]);
  const expectedRegistry = installed
    .map(({ instance, commit, pair }) =>
      key(instance ?? null, commit, pair.version, pair.creatable)
    )
    .sort();
  let registry: string[] = [];
  const reading = await pollReading(async () => {
    const live = await readLiveFleet(sql).catch((error: unknown) =>
      unknown(`cannot read the live schema registry: ${String(error)}`)
    );
    registry = live
      .map(({ instance, commit, schema_version, schema_creatable }) =>
        key(instance, commit, schema_version, schema_creatable)
      )
      .sort();
    const attributed = attributeLiveRows(installed, live);
    return attributed === undefined ? undefined : { fleet: live, attributed };
  }, expectTimeout);
  if (reading === undefined) {
    unknown(
      `live schema registry ${registry.join(", ")} differs from manifests ${expectedRegistry.join(", ")}`
    );
  }
  return reading;
}

export async function predictDocumentScope(
  pageBuild: DispatchProcess,
  server: DispatchProcess,
  document: SavedEditDocument,
  liveBuilds: readonly DispatchProcess[] = harnessProcessCount === 1 ? ["a"] : ["a", "b"]
) {
  if (!liveBuilds.includes(server)) unknown(`Dispatch ${server} is outside the serving fleet`);
  const commonPage = webDistOf(pageBuild) === webDistOf("a");
  const pageInput = await (commonPage
    ? shippedManifest("a").then((manifest) => ({
        commit: undefined,
        pair: manifestNumbers(manifest),
      }))
    : releasePageFrom(webDistOf(pageBuild))
  ).catch((error: unknown) =>
    unknown(`cannot read ${builds[pageBuild]}'s page schema: ${String(error)}`)
  );
  const page = pageInput.pair;
  const installed = await readInstalledBuilds(liveBuilds).catch((error: unknown) =>
    unknown(`cannot read the serving schema inputs: ${String(error)}`)
  );
  const { fleet } = await attributedFleet(installed);
  const manifest = installed.find(({ process }) => process === server)?.shipped;
  if (manifest === undefined) unknown(`Dispatch ${server} has no serving manifest`);
  const nodes = new Map(manifest.nodes?.map(({ name, since = 1 }) => [name, since]));
  const marks = new Map(manifest.marks?.map(({ name, since = 1 }) => [name, since]));
  function sinceOf(node: DocumentJSON): number {
    const since = nodes.get(node.type);
    if (since === undefined) {
      throw new Error(`the admission fixture contains an undeclared ${node.type} node`);
    }
    const markVersions = (node.marks ?? []).map(({ type }) => {
      const version = marks.get(type);
      if (version === undefined) {
        throw new Error(`the admission fixture contains an undeclared ${type} mark`);
      }
      return version;
    });
    return Math.max(since, ...markVersions, ...(node.content ?? []).map(sinceOf));
  }
  const documentSince = await checkedStoredDocument(document, "before socket admission", (doc) =>
    sinceOf(treeOf(doc))
  );
  const scope = pageScopeIn(page, fleet, documentSince);
  const servingCommit = installed.find(({ process }) => process === server)?.commit;
  const servingRows = fleet.filter(({ commit }) => commit === servingCommit);
  const servingInstance = servingRows.length === 1 ? servingRows[0]?.instance : undefined;
  const reading = {
    pageBuild,
    server,
    servingCommit,
    servingInstance,
    page,
    pageCommit: pageInput.commit ?? installed.find(({ process }) => process === "a")?.commit,
    installed: installed.map(({ process, commit, pair }) => ({ process, commit, pair })),
    live: fleet,
    documentSince,
  };
  const inputs = JSON.stringify(reading);
  note("schema admission prediction", `${scope} for ${inputs}`);
  return { scope, inputs, reading };
}

export async function expectDocumentScope(
  page: Page,
  observe: () => AuthenticationOutcome | undefined,
  prediction: { scope: PageScope; inputs: string },
  receipt?: { phase: string; document: string } & Awaited<
    ReturnType<typeof predictDocumentScope>
  >["reading"],
  scopeAssertion = "socket authentication"
): Promise<PageScope> {
  const { scope, inputs } = prediction;
  const admission = await pollReading(observe, expectTimeout);
  note("observed socket authentication", JSON.stringify(admission ?? null));
  if (receipt !== undefined) {
    note("socket-schema", JSON.stringify({ ...receipt, expected: scope, observed: admission }));
  }
  expect(admission, `${scopeAssertion} for ${inputs}`).toEqual({
    kind: "authenticated",
    scope,
  });
  await expect(documentEditor(page)).toHaveAttribute(
    "contenteditable",
    String(scope === "read-write")
  );
  if (scope === "readonly")
    await expect(page.getByText("Reload to edit.", { exact: true })).toBeVisible();
  return scope;
}

export async function pollReading<T>(
  read: () => T | undefined | Promise<T | undefined>,
  timeout: number
): Promise<T | undefined> {
  const deadline = performance.now() + timeout;
  do {
    const left = Math.max(0, deadline - performance.now());
    const reading = await settlesWithin(Promise.resolve().then(read), left);
    if (reading.state === "timed-out") return undefined;
    if (reading.state === "failed") throw reading.error;
    if (reading.value !== undefined) return reading.value;
    await sleep(Math.min(100, Math.max(0, deadline - performance.now())));
  } while (performance.now() < deadline);
  return undefined;
}

export async function sampleUntil<T>(
  until: number,
  take: () => Promise<T>,
  done: (sample: T) => boolean = () => false,
  everyMs = 150
): Promise<T[]> {
  const samples: T[] = [];
  while (Date.now() < until) {
    const sample = await take();
    samples.push(sample);
    if (done(sample)) break;
    await sleep(everyMs);
  }
  return samples;
}

/** What a sample after a read-only socket's refused update shows: whether doc_updates holds the
 *  update, which sockets hold it, and the answers the sender got. */
export interface RefusalSample {
  readonly stored: boolean;
  readonly holds: Readonly<Record<string, boolean>>;
  readonly receipts: Readonly<Record<string, readonly boolean[]>>;
}

/** The samples in which the refused update reached doc_updates or a socket, or the sender's
 *  answers are other than the refusal (0) and then the empty SyncStep2's receipt (1). */
export function refusalLeaks<T extends RefusalSample>(samples: readonly T[]): T[] {
  return samples.filter(
    ({ stored, holds, receipts }) =>
      stored ||
      Object.values(holds).some(Boolean) ||
      receipts.sender?.length !== 2 ||
      receipts.sender[0] !== false ||
      receipts.sender[1] !== true
  );
}

/** A read-only socket's update, sent while the document's lock is held, and the means to watch
 *  it: the sender's answers, the lock's release, the empty SyncStep2 and a sample of every socket.
 */
export interface ReadOnlyRefusal<T extends RefusalSample> {
  readonly process: DispatchProcess;
  readonly observeMs: number;
  readonly sockets: Readonly<
    Record<string, { readonly closes: readonly unknown[]; failure(): string | undefined }>
  >;
  receipts(): readonly boolean[];
  release(): Promise<void>;
  sendEmptyStep2(): Promise<void>;
  sample(): Promise<T>;
}

/** The socket is refused its update while the lock is held (answer 0), the empty SyncStep2 after
 *  the release is answered 1, and for `observeMs` after it neither doc_updates nor any socket
 *  holds the update and no socket closes or fails. */
export async function expectReadOnlyUpdateRefused<T extends RefusalSample>(
  run: ReadOnlyRefusal<T>
): Promise<void> {
  await expect
    .poll(() => run.receipts(), {
      message: "the read-only socket refuses the update while the document lock is held",
    })
    .toEqual([false]);
  await run.release();
  await run.sendEmptyStep2();
  await expect
    .poll(() => run.receipts(), {
      message: "the negative update receipt is followed by the empty SyncStep2 receipt",
    })
    .toEqual([false, true]);
  const samples = await sampleUntil(Date.now() + run.observeMs, () => run.sample());
  expect(samples.length, "samples after the refusal and the empty SyncStep2").toBeGreaterThan(5);
  expect(
    refusalLeaks(samples),
    "the rejected update stays out of the store and every socket after the lock is released"
  ).toEqual([]);
  for (const [name, socket] of Object.entries(run.sockets)) {
    expect(socket.closes, `${name} stays connected during the observation`).toEqual([]);
    expect(socket.failure(), `${name} has no socket error during the observation`).toBeUndefined();
  }
  console.log(
    `safe delete: read-only update: ${JSON.stringify({
      process: run.process,
      receipts: run.receipts(),
      samples: samples.length,
    })}`
  );
}

export async function letBuildAServeAlone(): Promise<void> {
  // Dispatch A's own registry row, named from its log before the stop, so that a build B which
  // shares A's commit, or an A that died in its place, cannot read as "A serves alone".
  const instanceA = registeredInstance("a");
  await stopProcess("b");
  const serving = { commit: await readProcessCommit("a"), instance: instanceA };
  await expect
    .poll(
      async () => (await readLiveFleet(sql)).map(({ commit, instance }) => ({ commit, instance })),
      {
        message: `only build A's own instance ${instanceA} remains in the live registry`,
        timeout: 16_000,
      }
    )
    .toEqual([serving]);
}

export async function resetCrossBuild(): Promise<void> {
  if (process.env.DISPATCH_E2E_PREVIOUS_PG_TEMPLATE) {
    console.error(`startup phase ${Date.now() / 1000} browser row entered`);
  }
  expect((await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" })).status).toBe(204);
}
