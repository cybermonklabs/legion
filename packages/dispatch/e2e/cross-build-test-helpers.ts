import { readFileSync } from "node:fs";
import { dirname } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { WEB_CAPABILITIES_PARAM, WEB_CAPABILITY_DOCUMENT_DELETE } from "@legion/contracts";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { Y } from "@legion/proof-editor/sync-wire";
import type { BlockSchema } from "../web/src/api/types";
import { schemaCreatable } from "../web/src/features/doc/schema-creatable";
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
  entryChunkOf,
  harnessProcessCount,
  pagePinCookie,
  webDistOf,
} from "./harness-processes";
import { type SavedEditDocument } from "./kept-edits";
import { stopProcess } from "./process-control";
import { proxyRequests, proxySockets } from "./proxy-client";
import { sql } from "./psql";
import type { ProxiedRequest, ProxiedSocket } from "./round-robin-proxy";
import { withStoredDocument } from "./safe-delete";
import { admits, readLiveFleet } from "./schema-admission";
import { settlesWithin } from "./settled";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { type Dist, readDist } from "./two-builds-pair";
import { signIn } from "./users";
import { type AuthenticationOutcome } from "./witness/doc-wire";
import { manifestOf, openRoomProbe, type RoomProbe } from "./witness/room-probe";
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
      "page from this tree's server. This spec reads the schema of B's page from the manifest " +
      "beside DISPATCH_E2E_BINARY_B, so it would hold that page to numbers that are not its " +
      "own. Set DISPATCH_E2E_BINARY_B to that build's " +
      "envoy-dispatch, whose web/ is the dist B then serves, or unset DISPATCH_E2E_WEB_DIST_B."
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

export function proxiedRequests(): Promise<ProxiedRequest[]> {
  return proxyRequests(baseUrl);
}

export function socketsProxied(): Promise<ProxiedSocket[]> {
  return proxySockets(baseUrl);
}

export async function expectServedBy(
  page: Page,
  pageProcess: DispatchProcess,
  server: DispatchProcess,
  opened: number,
  what: string
): Promise<void> {
  await expect(
    page.locator('head > script[type="module"][src^="/assets/"]'),
    `${what}: the page is ${builds[pageProcess]}'s`
  ).toHaveAttribute("src", entryChunkOf(webDistOf(pageProcess)));
  await expect
    .poll(
      async () => [
        ...new Set(
          (await socketsProxied())
            .slice(opened)
            .filter((socket) => socket.path.startsWith("/ws/doc/"))
            .map((socket) => socket.upstream)
        ),
      ],
      { message: `${what}: the servers its document sockets opened on` }
    )
    .toEqual([server]);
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
  [WEB_CAPABILITIES_PARAM]: WEB_CAPABILITY_DOCUMENT_DELETE,
  delete_count: "0",
} as const;

export async function syncedProbe(
  browser: Browser,
  target: DispatchProcess,
  artifactId: string,
  query: Readonly<Record<string, string>> = {}
): Promise<RoomProbe> {
  const probe = await openRoomProbe(browser, target, artifactId, "alice", query);
  const name = `the raw socket on ${target}${query[WEB_CAPABILITIES_PARAM] === undefined ? "" : " with the capability"}`;
  await expect
    .poll(() => probe.synced() || probe.failure() !== undefined || probe.closes.length > 0, {
      message: `${name} authenticated and took the room's state`,
      timeout: expectTimeout,
    })
    .toBe(true);
  expect(probe.failure(), name).toBeUndefined();
  expect(probe.closes, name).toEqual([]);
  expect(probe.scope(), name).toBe("read-write");
  return probe;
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

export async function predictDocumentScope(
  pageBuild: DispatchProcess,
  server: DispatchProcess,
  document: SavedEditDocument,
  liveBuilds: readonly DispatchProcess[] = harnessProcessCount === 1 ? ["a"] : ["a", "b"]
) {
  if (!liveBuilds.includes(server)) unknown(`Dispatch ${server} is outside the serving fleet`);
  const processEnvTagCommit = process.env.RELEASE_SMOKE_TAG_COMMIT;
  const shippedManifest = (process: DispatchProcess): BlockSchema => {
    if (process !== "a" || processEnvTagCommit === undefined) return manifestOf(process);
    const path = schemaBuilds.tagManifestPath;
    if (path === undefined) unknown("the smoke tag's block schema manifest is missing");
    return JSON.parse(readFileSync(path, "utf8")) as BlockSchema;
  };
  const numbers = (manifest: BlockSchema) => ({
    version: manifest.version,
    creatable: schemaCreatable(manifest),
  });
  const page = numbers(shippedManifest(pageBuild));
  const [fleet, ...installed] = await Promise.all([
    readLiveFleet(sql),
    ...liveBuilds.map(async (process) => ({
      process,
      commit: await readProcessCommit(process),
      pair: numbers(await installedSchema(process)),
    })),
  ]);
  const registry = fleet.map(({ commit, schema_version, schema_creatable }) =>
    JSON.stringify([commit, schema_version, schema_creatable])
  );
  expect(registry.sort(), "live schema registry agrees with the installed manifests").toEqual(
    installed
      .map(({ commit, pair }) => JSON.stringify([commit, pair.version, pair.creatable]))
      .sort()
  );
  for (const { process, commit, pair } of installed) {
    const shipped = numbers(shippedManifest(process));
    if (shipped.version !== pair.version || shipped.creatable !== pair.creatable) {
      unknown(
        `Dispatch ${process.toUpperCase()} (${commit}) ships schema ${shipped.version}/${shipped.creatable} and serves ${pair.version}/${pair.creatable}`
      );
    }
  }
  const manifest = shippedManifest(server);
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
  const writable = admits(page, fleet, documentSince);
  const scope: PageScope = writable ? "read-write" : "readonly";
  const servingCommit = installed.find(({ process }) => process === server)?.commit;
  const servingRows = fleet.filter(({ commit }) => commit === servingCommit);
  const servingInstance = servingRows.length === 1 ? servingRows[0]?.instance : undefined;
  const reading = {
    pageBuild,
    server,
    servingCommit,
    servingInstance,
    page,
    installed,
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

export async function letBuildAServeAlone(): Promise<void> {
  await stopProcess("b");
  const servingCommit = await readProcessCommit("a");
  await expect
    .poll(async () => (await readLiveFleet(sql)).map(({ commit }) => commit), {
      message: "only build A remains in the live registry",
      timeout: 16_000,
    })
    .toEqual([servingCommit]);
}

export async function resetCrossBuild(): Promise<void> {
  if (process.env.DISPATCH_E2E_PREVIOUS_PG_TEMPLATE) {
    console.error(`startup phase ${Date.now() / 1000} browser row entered`);
  }
  expect((await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" })).status).toBe(204);
}
