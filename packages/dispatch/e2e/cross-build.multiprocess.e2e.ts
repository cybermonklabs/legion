/** @stack real a page one build of Dispatch served talks to the other build's server, two processes
 *  behind the round-robin proxy. Each direction reads back its comment, answer and document edit;
 *  Delivery receives a snapshot or no live frames after the historical page's backend refusal. */
import { randomUUID } from "node:crypto";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";

import {
  DISPATCH_WEB_CAPABILITIES_HEADER,
  LIVE_SOCKET_WEB_BUILD_PARAM,
  NO_ROUTE_MESSAGE_PREFIX,
  NO_ROUTE_RETRY_DELAYS_MS,
  WEB_CAPABILITIES_PARAM,
  WEB_CAPABILITY_DOCUMENT_DELETE,
} from "@legion/contracts";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import { writeVarUint, writeVarUint8Array } from "lib0/encoding";

import type { BlockSchema, LiveClientFrame, LiveServerFrame } from "../web/src/api/types";
import { schemaCreatable } from "../web/src/features/doc/schema-creatable";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { plannerMention, plannerSession, reviewerSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  baseUrl,
  changeIssueStatus,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  e2eAgentToken,
  editComment,
  getArtifactText,
  getAsk,
  getComment,
  getCommentBlocks,
  getIssueArtifactText,
  getIssueEvents,
  getMyState,
  listComments,
  putIssueState,
  rotateLiveSockets,
  userHeaders,
} from "./api";
import { measureBrowserLoad } from "./browser-consumption";
import { expectBuildlessPageRefused } from "./cross-build-live";
import { seedDeliveryFixture } from "./delivery-seed";
import { connectedDot, documentEditor, documentTransport, typeAtEnd } from "./editor";
import { expectTimeout } from "./expect-timeout";
import { firstRolloutCommit, firstRolloutRefusal, type LiveFleet } from "./first-rollout";
import {
  apiPinCookie,
  binaryB,
  type DispatchProcess,
  dispatchProcesses,
  entryChunkOf,
  pagePinCookie,
  pinnedTo,
  processPinCookie,
  webDistOf,
} from "./harness-processes";
import { withIssuePage } from "./issue-page-option";
import {
  admissionMeets,
  admissionMeetsRemoval,
  answerOf,
  keptEditEntry,
  keptEditsPanel,
  missingCount,
  missingRows,
  olderBuildCopies,
  openedOffline,
  openKeptEditsFromInbox,
  REMOVED_TEXT,
  removeDocumentRow,
  removedDocument,
  rowName,
  rowsStay,
  type SavedEditDocument,
  type StoredEditRow,
  seedRows,
  storedRows,
  typedOffline,
} from "./kept-edits";
import {
  answerTo,
  dropFirstAnswer,
  holdFirstRequest,
  type KeyedAnswer,
  keepTabEntriesAtLoad,
  keptEntry,
  keptWrites,
  outage,
  pendingWrites,
  tabEntries,
  tabEntriesAtLoad,
  watchAnswers,
  watchWrites,
  watchWritesUnder,
} from "./keyed-writes";
import { forgetKilledProcess, liveProcesses } from "./killed-process";
import {
  connect,
  isLiveSocketUrl,
  type LiveSocketHandshakes,
  watchLiveSocketHandshakes,
  watchLiveSockets,
} from "./live-socket-watch";
import { killProcess, restoreProcesses, startProcess, stopProcess } from "./process-control";
import { sql } from "./psql";
import { refuseLabelSave } from "./refused-label-write";
import type { ProxiedRequest, ProxiedSocket, RefusedUpgradeRecord } from "./round-robin-proxy";
import {
  appendIssueEvent,
  deleteDocument,
  documentText,
  newestVersionMarkdown,
  restoreDocument,
  servesSafeDelete,
  setSafeDeleteSwitches,
  storedHolds,
  storedText,
} from "./safe-delete";
import { liveWindowSeconds, restoreRetiredBuilds, retireTheStoppedBuild, sqlLiteral } from "./seed";
import { navigateInApp } from "./sends";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  test,
  type WebSocket,
} from "./test";
import { type Dist, pairVerdict, readDist } from "./two-builds-pair";
import { signIn } from "./users";
import { decodeFrame, frameBytes } from "./witness/doc-wire";
import { frameOf, openRoomProbe, type RoomProbe } from "./witness/room-probe";
import { readStored } from "./witness/shadow";
import { holdDocumentLock, type StoreGate } from "./witness/store-gate";

/**
 * A rolling release runs two builds of Dispatch at once behind one load balancer, so a page one
 * build served talks to the other build's server. Here a browser context's page requests (its
 * navigations, `index.html`, `/assets/*`) are pinned to one process and its API, event stream,
 * websockets and `/auth` to the other (the proxy's `dispatch-e2e-page` and `dispatch-e2e-api`
 * cookies, e2e/round-robin-proxy.ts). With `DISPATCH_E2E_BINARY_B` naming a previous release's
 * envoy-dispatch and `DISPATCH_E2E_WEB_DIST_B` its web dist, Dispatch B is that release, so each
 * direction runs one build's page against the other build's server; without it both processes run
 * this tree. In each direction the page signs in, opens a project's issue list and an issue, posts
 * a comment, answers an ask, opens the issue's document - where that server admits the page
 * writable it types and sees the edit saved and shown in a context of the other build's page, and
 * where it admits the page read-only the page says so and the stored document is untouched
 * (`pageWritable`) - and opens the Delivery page. A page that names its build on `/ws/live`
 * subscribes to the timeline and receives a snapshot. A historical page that names no build
 * receives no live frames from this tree's server. The proxy eagerly accepts browser upgrades;
 * a direct backend probe of the browser's URL proves HTTP 400 `WEB_BUILD_REQUIRED` before upgrade.
 * Every selector is one both builds' own browser suites use. Each tested context measures its first
 * served document and entry response bodies against that build's dist, with proxy attribution.
 * The later DOM assertion still holds the entry name to that build's own index (`entryChunkOf`).
 *
 * With `DISPATCH_E2E_FIRST_ROLLOUT_COMMIT` set (CI's second run of this spec;
 * e2e/first-rollout.ts), Dispatch B is the first-rollout build, the newest release before the
 * first that registers its schema numbers, and the variable holds the run to that build: B's
 * `COMMIT` file, beside `DISPATCH_E2E_BINARY_B`, must hold that commit, and the live registry must
 * read a lowest schema version of 0 while B is live. Each direction checks both before it reads
 * `pageWritable`, and fails with a sentence that names what it read. A run that sets the variable
 * but not `DISPATCH_E2E_BINARY_B` fails before any row starts, and so does a run that names a
 * `DISPATCH_E2E_WEB_DIST_B` other than this tree's dist without a B binary: this file reads a page
 * of B only from the build beside that binary.
 *
 * The kept-write rows hold a write a page of one build keeps in its tab while Dispatch is
 * unreachable to a page of the other build, which a reload in the same tab can bring, and which
 * must make the write once under its own key against the other build's server. The retired-tab
 * row stops every process of B under a tab of B's page that holds a write Dispatch refused and
 * three typed drafts, retires B as a deploy that ended an hour ago does, and holds the reload the
 * page then offers, into build A, to keep all four. It runs where B's dist differs from A's and
 * its page names its build on its live socket, which B's own bytes say.
 *
 * The comment edit rows hold a save of a comment edit through a roll and a rollback
 * (dispatch://INFRA-7699, R5 (2)), and run only where B is a build of its own. This tree's editor
 * reads a comment's body and saves it only through GET and PUT /api/v2/comments/{id}/body, held
 * to the body's ETag, and the previous build serves neither route: against its server the read is
 * refused no route, a Save press reads again rather than saving, and another session's body stays
 * stored. An edit the previous build's page kept in the tab, which it saves over PATCH
 * /api/v1/comments/{id}, this tree's page reloaded in the same tab never sends again, under its key
 * or any other: it reads the comment, ends the write as made where the comment holds the edit, and
 * otherwise shows the edit beside the body, the record standing byte for byte as the older page
 * wrote it, so that page finds it again once the tab is rolled back to it. A save this tree's
 * page kept, held to the ETag its editor read, the previous build's page reloaded in the same tab
 * lists in its Pending changes, whose Retry sends it with no If-Match and is refused 400, and
 * this tree's page reloaded after that sends it held to that ETag again. That row runs only where
 * the previous build's page keeps a kept request's headers.
 *
 * The mention row sends, from a page of A against B's server, a comment that names a live session
 * and a role its live holder holds. A page of A reads the parties' states before it sends
 * (`GET /api/v1/agents/states`); a B from before that route answers it no route on every attempt,
 * and the page then reads the same rows from the full list (`GET /api/v1/agents`), which every
 * build serves. B stores the comment with both mentions, each in the mode its party advertises.
 *
 * The safe delete rows ("safe delete: ") hold a page of an earlier build, which cannot see a
 * document's delete, to keeping its saved rows while this tree refuses its out-of-date writes, and
 * an edit to crossing processes only once Postgres stores it; the comments above them say how.
 *
 * Each seed call names the process it runs on (`process` in e2e/api.ts, which pins its sign-in
 * there too), so the build that wrote a row and the build that reads it back are both known.
 */

/** What a message calls each process's build. */
const builds: Record<DispatchProcess, string> = {
  a: "this tree's build (Dispatch A)",
  b:
    binaryB === undefined
      ? "this tree's build (Dispatch B)"
      : firstRolloutCommit === undefined
        ? "the previous build (Dispatch B)"
        : "the first-rollout build (Dispatch B)",
};

const seedAgent = { kind: "session", id: "e2e-cross-build" } as const;

/** packages/envoy, and the directory build-dispatch-build.sh wrote the previous build into: the
 *  binary's own, which also holds that build's `pmdoc/schema/blocks.json`. Its `web/` dist is
 *  `webDistOf`'s to name, which this spec and e2e/two-builds.multiprocess.e2e.ts share. */
const envoyDir = fileURLToPath(new URL("../../envoy", import.meta.url));
const buildB = binaryB === undefined ? undefined : dirname(binaryB);

if (firstRolloutCommit !== undefined && buildB === undefined) {
  throw new Error(
    `DISPATCH_E2E_FIRST_ROLLOUT_COMMIT holds Dispatch B to the first-rollout build, commit ` +
      `${firstRolloutCommit}. DISPATCH_E2E_BINARY_B is unset, so Dispatch B runs this tree. ` +
      "Set DISPATCH_E2E_BINARY_B to that build's envoy-dispatch, or unset " +
      "DISPATCH_E2E_FIRST_ROLLOUT_COMMIT."
  );
}

// Without a B binary Dispatch B runs this tree's server, so a page of another build served beside
// it is a page this file has no numbers for: `pageWritable` and `pageCarriesManifest` read B's
// page only from the build beside `DISPATCH_E2E_BINARY_B`, and would hold it to this tree's.
if (binaryB === undefined && webDistOf("b") !== webDistOf("a")) {
  throw new Error(
    `DISPATCH_E2E_WEB_DIST_B names ${webDistOf("b")}, a web dist other than this tree's ` +
      `${webDistOf("a")}, and DISPATCH_E2E_BINARY_B is unset, so Dispatch B would serve that ` +
      "page from this tree's server. This spec reads a page of B by the build beside " +
      "DISPATCH_E2E_BINARY_B (its schema manifest and its page's bytes), so it would hold that " +
      "page to numbers that are not its own. Set DISPATCH_E2E_BINARY_B to that build's " +
      "envoy-dispatch, whose web/ is the dist B then serves, or unset DISPATCH_E2E_WEB_DIST_B."
  );
}

/** The commit build-dispatch-build.sh wrote beside B's binary (`COMMIT`), read only in the
 *  first-rollout run, which holds it to `firstRolloutCommit`. Undefined when B has no such file. */
const commitFileB = buildB === undefined ? undefined : resolve(buildB, "COMMIT");
const commitB =
  firstRolloutCommit !== undefined && commitFileB !== undefined && existsSync(commitFileB)
    ? readFileSync(commitFileB, "utf8").trim()
    : undefined;

/** The schema manifest a build's server reads and admits a page by, and its page carries. A
 *  manifest before the typed blocks names no `types`, which reads here as none. */
function manifestOf(process: DispatchProcess): BlockSchema {
  const path =
    process === "b" && buildB !== undefined
      ? resolve(buildB, "pmdoc", "schema", "blocks.json")
      : resolve(envoyDir, "internal", "dispatch", "pmdoc", "schema", "blocks.json");
  const manifest: unknown = JSON.parse(readFileSync(path, "utf8"));
  if (
    manifest === null ||
    typeof manifest !== "object" ||
    !("version" in manifest) ||
    typeof manifest.version !== "number"
  ) {
    throw new Error(`${path} declares no schema version`);
  }
  const schema = manifest as BlockSchema;
  return { ...schema, types: schema.types ?? [] };
}

/** Whether a script of `dist`'s `assets/` holds `text`. */
function assetsContain(dist: string, text: string): boolean {
  const assets = join(dist, "assets");
  return readdirSync(assets).some(
    (file) => file.endsWith(".js") && readFileSync(join(assets, file), "utf8").includes(text)
  );
}

/** Whether a build's page carries the manifest it was built with, which it presents as
 *  `schema_version` and `schema_creatable` (web/src/features/doc/schema.ts). A page of a build
 *  before that reads the schema from the server it talks to and sends `schema_version` alone. */
function pageCarriesManifest(process: DispatchProcess): boolean {
  if (process !== "b" || buildB === undefined) {
    return true;
  }
  return assetsContain(resolve(buildB, "web"), "schema_creatable");
}

/** The two numbers a page presents on its document socket: V, the schema version it reads, and
 *  R, the highest `since` among what it may create (`schemaCreatable`). A page that carries no
 *  manifest of its own takes V from the schema route of the server it talks to and presents an R
 *  of 1, since every element before the manifest has `since` 1. */
function pageNumbers(
  pageProcess: DispatchProcess,
  server: DispatchProcess
): { version: number; creatable: number } {
  if (!pageCarriesManifest(pageProcess)) {
    return { creatable: 1, version: manifestOf(server).version };
  }
  const manifest = manifestOf(pageProcess);
  return { creatable: schemaCreatable(manifest), version: manifest.version };
}

/** The numbers the live server processes register (`docs.readSchemaFleet`): the lowest V and the
 *  highest R among the rows whose heartbeat is inside the registry's 15 s live window, a copy of
 *  `processes.LiveWindow` (`packages/envoy/internal/dispatch/processes/processes.go`), which the
 *  servers read. A row of a build before the fleet columns holds no numbers, and its zeros are
 *  what it counts as. */
async function liveFleet(): Promise<LiveFleet> {
  const read = await sql(
    `select count(*), coalesce(min(schema_version), 0), coalesce(max(schema_creatable), 0)
     from server_processes where heartbeat_at > now() - make_interval(secs => ${liveWindowSeconds})`
  );
  const [live, minVersion, maxCreatable] = read.split("|").map(Number);
  if (!(live > 0) || Number.isNaN(minVersion) || Number.isNaN(maxCreatable)) {
    throw new Error(`the registry's live rows read ${JSON.stringify(read)}, which names no fleet`);
  }
  return { maxCreatable, minVersion };
}

/**
 * Whether a page of `pageProcess` may write a document on the server of `server`, read from the
 * registry the two servers write, so the row holds for any previous build CI picks.
 *
 * A server of a build with the fleet columns admits a page by the whole fleet's numbers
 * (`packages/envoy/cmd/dispatch/README.md`, "Two builds at once"; `schemaFleet.admits`): the
 * page's R is at most every live process's V and at most the highest live R, and its V is at
 * least the highest live R (the document holds a heading and a paragraph, whose `since` is 1).
 * This tree's server is one, and it registers its own numbers, so a live row of V 0 is the
 * previous build's: a build before the fleet columns, which registers none. That V of 0 is under
 * every page's R, so every page of either build is read-only on this tree's server while that
 * build is live. A previous build that registers numbers equal to this tree's leaves every page of
 * either build writable on either server.
 *
 * A server of a build before the fleet columns knows no fleet: it compares the page's V with its
 * own manifest version exactly (`schemaReadOnly` in that build), so it admits a page of its own
 * version and holds a page of any other version read-only.
 *
 * With no previous build - both processes run this tree - the fleet is two processes of one
 * build, and a page of that build is writable on either.
 */
async function pageWritable(
  pageProcess: DispatchProcess,
  server: DispatchProcess
): Promise<boolean> {
  if (binaryB === undefined) {
    return true;
  }
  const page = pageNumbers(pageProcess, server);
  const fleet = await liveFleet();
  if (server === "b" && fleet.minVersion === 0) {
    return page.version === manifestOf("b").version;
  }
  return (
    page.creatable <= Math.min(fleet.minVersion, fleet.maxCreatable) &&
    page.version >= fleet.maxCreatable
  );
}

/** The day `seedDeliveryFixture` writes its timeline on. */
const deliveryWindow = "from=2024-06-01T00%3A00%3A00Z&to=2024-06-02T00%3A00%3A00Z";

// The database reset is the `test` this file imports (e2e/test.ts); the round-robin proxy's log
// is not in the database, so it is cleared here.
test.beforeEach(async () => {
  expect((await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" })).status).toBe(204);
});

/** A signed-in context whose page comes from `page` and whose every other request goes to `api`. */
async function splitContext(
  browser: Browser,
  page: DispatchProcess,
  api: DispatchProcess
): Promise<BrowserContext> {
  const context = await browser.newContext();
  await context.addCookies([
    { name: pagePinCookie, url: baseUrl, value: page },
    { name: apiPinCookie, url: baseUrl, value: api },
  ]);
  await signIn(context, "alice");
  return context;
}

const measuredDists: Partial<Record<DispatchProcess, Dist>> = {};

/** The first served document and entry for this tested tab/build side, including its API pin.
 *  Expectations come from the same pair inputs as the compatibility assertions below. */
async function measuredLoad<T>(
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

/** The frames the page's live socket sends and receives, from the moment it opens. Both builds
 *  run every live subscription of a page over one `/ws/live` socket, with the same frames
 *  (web/src/api/live-socket.ts). */
function watchLiveSocket(page: Page): { sent: LiveClientFrame[]; received: LiveServerFrame[] } {
  const frames = { received: [] as LiveServerFrame[], sent: [] as LiveClientFrame[] };
  page.on("websocket", (socket: WebSocket) => {
    if (!isLiveSocketUrl(new URL(socket.url()))) return;
    socket.on("framesent", ({ payload }) => {
      frames.sent.push(JSON.parse(String(payload)) as LiveClientFrame);
    });
    socket.on("framereceived", ({ payload }) => {
      frames.received.push(JSON.parse(String(payload)) as LiveServerFrame);
    });
  });
  return frames;
}

/** Refuses a first-rollout run (`DISPATCH_E2E_FIRST_ROLLOUT_COMMIT`) whose B is not that build:
 *  B's `COMMIT` must hold that commit, and the live registry must read a lowest schema version of
 *  0 while B is live. The harness starts both servers before any row, so both serve and both
 *  register when a row starts. Any other run passes. */
async function holdToTheFirstRollout(): Promise<void> {
  if (firstRolloutCommit === undefined) return;
  const refusal = firstRolloutRefusal(firstRolloutCommit, commitB, await liveFleet());
  if (refusal !== undefined) throw new Error(refusal);
}

/** Every request the round-robin proxy relayed since the row began, in order, each with the
 *  process that answered it. */
async function proxiedRequests(): Promise<ProxiedRequest[]> {
  return (await (await fetch(new URL("/_proxy/requests", baseUrl))).json()) as ProxiedRequest[];
}

/** Every websocket the round-robin proxy relayed since the row began, in the order they opened,
 *  each with the process it opened on. */
async function socketsProxied(): Promise<ProxiedSocket[]> {
  return (await (await fetch(new URL("/_proxy/sockets", baseUrl))).json()) as ProxiedSocket[];
}

/** The page's live sockets as the round-robin proxy relayed them since the row began, in the order
 *  they opened, each with the process it opened on. */
async function liveSocketsProxied(): Promise<ProxiedSocket[]> {
  return (await socketsProxied()).filter((socket) =>
    isLiveSocketUrl(new URL(socket.path, baseUrl))
  );
}

/** Holds `page`, which `what` names, to the page of `pageProcess`, by the entry chunk its document
 *  names (`entryChunkOf`), and its document sockets to the server of `server`: of the websockets
 *  the proxy relayed after the first `opened`, the `/ws/doc/` ones number one at least, and each
 *  opened there. */
async function expectServedBy(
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

/** Why no tab of B can be retired while A serves with the B this run was given, read from the two
 *  web dists' bytes, or undefined where one can: B's dist must differ from A's, and B's page must
 *  name its build on its live socket (`LIVE_SOCKET_WEB_BUILD_PARAM`), which Dispatch retires a page
 *  by and an older page, as the first-rollout build's is, never sends. */
function noRetiredTabOfB(): string | undefined {
  const distA = webDistOf("a");
  const dist = webDistOf("b");
  if (dist === distA || pairVerdict(readDist(distA), readDist(dist)).verdict === "one build") {
    return "one build: no tab of B is retired while A serves";
  }
  const assets = join(dist, "assets");
  const namesItsBuild = assetsContain(dist, LIVE_SOCKET_WEB_BUILD_PARAM);
  return namesItsBuild
    ? undefined
    : `B's page names no build on its live socket: no script of ${assets} holds the ` +
        `${LIVE_SOCKET_WEB_BUILD_PARAM} parameter, so its page never names its build on its live ` +
        "socket, and Dispatch retires no tab of it";
}

for (const pageProcess of dispatchProcesses) {
  const server: DispatchProcess = pageProcess === "a" ? "b" : "a";
  test(`a page of ${builds[pageProcess]} works against the server of ${builds[server]}`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    // The first-rollout run holds B to its commit and to a registry that reads version 0 while B
    // is live, and pageWritable below reads the same registry.
    await holdToTheFirstRollout();
    const on = { process: server };
    await createProject({ key: "XB", name: "Cross build" }, on);
    const issue = await createIssue(
      { project: "XB", spec: "# Cross build\n\nWritten before the edit.\n", title: "Two builds" },
      on
    );
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
      { ...on, actor: seedAgent, as: "agent" }
    );
    // The Delivery page's timeline, written in Postgres: the live socket answers its timeline
    // subscription with a snapshot only once delivery is configured.
    await seedDeliveryFixture();

    const context = await splitContext(browser, pageProcess, server);
    let handshakes: LiveSocketHandshakes | undefined;
    try {
      const page = await context.newPage();
      const live = watchLiveSocket(page);
      handshakes = await watchLiveSocketHandshakes(page);

      // The project's issue list, and the issue from it. Each build's list renders exactly one
      // link carrying `data-issue-link` per issue, and that is what this names: a list row of a
      // build before #2988 is itself that link, and the table of a build from #2988 on gives it
      // the title cell beside a second link holding the key alone, which a name read of the key
      // would match as well.
      await measuredLoad(page, pageProcess, server, () => page.goto("/projects/XB/issues"));
      await page.locator(`a[data-issue-link][href="/issues/${issue.key}"]`).click();
      await expect(documentEditor(page)).toContainText("Written before the edit.");

      // A comment, which the other build's server lists.
      await page.goto(`/issues/${issue.key}/conversation`);
      const comment = `A comment from ${builds[pageProcess]}'s page`;
      const message = page
        .getByRole("form", { name: "Comment composer" })
        .getByRole("textbox", { name: "Comment" });
      await message.fill(comment);
      await message.press("Control+Enter");
      await expect(
        page.getByRole("list", { name: "Conversation turns" }).getByText(comment)
      ).toBeVisible();
      await expect
        .poll(async () =>
          (await listComments(issue.key, undefined, { process: pageProcess })).map(
            (written) => written.body
          )
        )
        .toContain(comment);

      // The ask, answered in place, which the other build's server reads as answered.
      const card = page.getByRole("region", { name: "Conversation" }).getByTestId(`ask-${ask.id}`);
      await card.getByRole("radio", { name: "Ship" }).check();
      await card.getByRole("button", { exact: true, name: "Answer" }).click();
      await expect(
        card.getByRole("list", { name: "Options" }).locator('li[data-selected="true"]')
      ).toContainText("Ship");
      await expect
        .poll(async () => ((await getAsk(ask.id, { process: pageProcess })).answers ?? []).length)
        .toBe(1);

      // The issue's document. Where the other build's server admits this page writable
      // (pageWritable), an edit typed here is saved by that server, then read from the store by
      // this page's own server, and shown below in a context of the other build's page. Where it
      // admits the page read-only - a page whose version a server before the fleet admission does
      // not match, or any page at all on a server of this tree while a process of a build before
      // the fleet columns is live - the page says so, takes no edit, and the stored document is
      // untouched.
      await page.goto(`/issues/${issue.key}/spec`);
      await expect(documentEditor(page)).toContainText("Written before the edit.");
      await expect(connectedDot(page)).toHaveText("connected");
      const edit = `Typed on ${builds[pageProcess]}'s page.`;
      const writable = await pageWritable(pageProcess, server);
      if (writable) {
        await typeAtEnd(page, edit);
      } else {
        await expect(page.locator('.dispatch-doc[data-read-only="true"]')).toBeVisible();
      }
      for (const reader of [server, pageProcess]) {
        await expect
          .poll(
            async () =>
              (await getIssueArtifactText(issue.key, "spec", { process: reader })).markdown,
            { timeout: 30_000 }
          )
          .toContain(writable ? edit : "Written before the edit.");
        if (!writable) {
          const { markdown } = await getIssueArtifactText(issue.key, "spec", { process: reader });
          expect(markdown).not.toContain(edit);
        }
      }

      // A build-aware page receives a Delivery snapshot. A historical buildless page on Dispatch A
      // is refused before its live socket upgrades and receives no live frames
      // (`expectBuildlessPageRefused`).
      const namesItsBuild = assetsContain(webDistOf(pageProcess), LIVE_SOCKET_WEB_BUILD_PARAM);
      await page.goto(`/delivery?${deliveryWindow}`);
      await expect(page.getByRole("heading", { name: "Delivery timeline" })).toBeVisible();
      if (server === "a" && !namesItsBuild) {
        await expectBuildlessPageRefused(context, handshakes, live.received);
      } else {
        await expect
          .poll(() =>
            live.sent.flatMap((frame) => (frame.type === "subscribe" ? [frame.view.kind] : []))
          )
          .toContain("timeline");
        await expect
          .poll(() => {
            const timeline = live.sent.flatMap((frame) =>
              frame.type === "subscribe" && frame.view.kind === "timeline" ? [frame.sub] : []
            );
            return live.received.some(
              (frame) => frame.type === "snapshot" && timeline.includes(frame.sub)
            );
          })
          .toBe(true);
      }

      // The split held: every asset came from the page's process, and the document and live
      // socket attempts went to the other. Read before the other build's context opens its page.
      const assets = (await proxiedRequests()).filter((request) =>
        request.path.startsWith("/assets/")
      );
      expect(assets.length).toBeGreaterThan(0);
      expect(assets.filter((request) => request.upstream !== pageProcess)).toEqual([]);
      const sockets = (await (
        await fetch(new URL("/_proxy/sockets", baseUrl))
      ).json()) as ProxiedSocket[];
      for (const path of ["/ws/doc/", "/ws/live"]) {
        const attempted = sockets.filter((socket) => socket.path.startsWith(path));
        expect(attempted.length, `a ${path} socket was attempted`).toBeGreaterThan(0);
        expect(attempted.filter((socket) => socket.upstream !== server)).toEqual([]);
      }

      // The first load's served-body measurement already held this tab to its expected dist.
      // Keep the DOM entry assertion too: every navigation in this context must still name that
      // build. B's expectation is the `web/` beside its binary, not an arbitrary
      // DISPATCH_E2E_WEB_DIST_B, so serving B this tree's page with the previous binary fails.
      // Without a previous build, both sides are this tree's dist and claim no second build.
      const loaded = await page
        .locator('head > script[type="module"][src^="/assets/"]')
        .getAttribute("src");
      expect(loaded, `the page was served by ${builds[pageProcess]}`).toBe(
        entryChunkOf(webDistOf(pageProcess))
      );

      // The document, in a context of the other build's page against this page's own server: the
      // edit where this page could make one, and the text it opened with where it could not.
      const otherBuild = await splitContext(browser, server, pageProcess);
      try {
        const reading = await otherBuild.newPage();
        await measuredLoad(reading, server, pageProcess, () =>
          reading.goto(`/issues/${issue.key}/spec`)
        );
        await expect(documentEditor(reading)).toContainText(
          writable ? edit : "Written before the edit."
        );
      } finally {
        await otherBuild.close();
      }
    } finally {
      await handshakes?.stop();
      await context.close();
    }
  });
}

/** A saved row a tab of another browser client left in IndexedDB, in the form both builds' pages
 *  write (`packages/proof-editor/src/pending-edits.ts`): keyed by the document's id, sequence 0,
 *  holding one Yjs update made by client `clientId` on a document of its own, which holds no item
 *  of the live document: what `change` writes into the editor's tree (`prosemirror`). */
function savedRow(
  artifactId: string,
  clientId: number,
  change: (tree: Y.XmlFragment) => void
): StoredEditRow {
  const doc = new Y.Doc({ gc: false });
  doc.clientID = clientId;
  const tree = doc.getXmlFragment("prosemirror");
  doc.transact(() => change(tree));
  return { artifactId, at: Date.now(), clientId, seq: 0, update: [...Y.encodeStateAsUpdate(doc)] };
}

/** The client ids of every struct the stored updates of document `artifactId` hold. */
async function storedClients(artifactId: string): Promise<Set<number>> {
  const rows = await sql(
    `select encode(update, 'hex') from doc_updates where artifact_id = '${artifactId}' order by version`
  );
  const clients = new Set<number>();
  for (const line of rows.split("\n").filter((row) => row !== "")) {
    for (const struct of Y.decodeUpdate(Buffer.from(line, "hex")).structs) {
      clients.add(struct.id.client);
    }
  }
  return clients;
}

// A writer that holds the document's advisory lock - a settlement rendering the document, the
// transaction of a write - delays no tab's authentication: the server answers a document socket's
// token from the socket's admission alone, as the previous release answers it, and reads no row
// under that lock (docs.Service.authorizeSchemaVersion). Here this tree's server serves a page of
// Dispatch B, the previous release's real bundle where the run names one, while this test holds
// the lock the server's writers take (`pg_advisory_xact_lock(hashtext(<document id>))`,
// docs.lockDocumentRoom) for longer than five seconds. The tab must sync and show the document
// writable while the lock is held, on the one document socket it opened: a token answer that
// waited for the lock would leave the tab unsynced, then close the socket for the page to
// reconnect.
//
// The tab's browser holds two saved rows of other tabs (pending-edits.ts). One adds only hidden
// items, a paragraph inserted and deleted in one update: a read-only admission's pass over the
// rows drops it, since it changes nothing a reader sees (pending-sync.ts, `changesNothing`), and
// a writable admission applies it and sends it, so the store holds its client's items once the
// lock is given back. The control is a row that adds a visible paragraph, which a read-only pass
// keeps and a writable restore applies: the store holds its text after the lock either way. A row
// that changes nothing at all is not one of them: a writable restore drops it as well, on both
// builds (the accepted residual R-2 of the F0 compatibility spec), so it tells no answer apart.
//
// SLOW(>=2s): the lock is held for more than five seconds by design.
test(`a page of ${builds.b} syncs writable on the server of ${builds.a} while a writer holds the document's lock, and its saved rows are applied`, async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await holdToTheFirstRollout();
  // A page of B admitted read-only is answered read-only from its admission, so its token's
  // answer tells nothing of the lock. In the first-rollout run every page is: that build registers
  // no schema numbers, so it reads as version 0 in the live registry, which is under every page's
  // R, and this tree's server admits every page read-only while it is live. Beside any other build
  // a read-only admission is a fault of this tree, so the row fails on it.
  const firstRolloutReadOnly =
    firstRolloutCommit === undefined
      ? undefined
      : `the first-rollout build registers no schema numbers, so while it is live ${builds.a} ` +
        "admits every page read-only, and a read-only answer cannot tell an answer from the " +
        "admission from one that read the document under its lock";
  if (firstRolloutReadOnly !== undefined) console.log(firstRolloutReadOnly);
  test.skip(firstRolloutReadOnly !== undefined, firstRolloutReadOnly);
  const onA = { process: "a" } as const;
  await createProject({ key: "XBL", name: "Cross build lock" }, onA);
  const issue = await createIssue(
    { project: "XBL", spec: "# Locked\n\nWritten before the lock.\n", title: "A held lock" },
    onA
  );
  const artifactId = issue.primary_artifact_id;
  if (!(await pageWritable("b", "a"))) {
    throw new Error(
      `the server of ${builds.a} admits a page of ${builds.b} read-only, so its token's answer ` +
        "cannot tell an answer from the admission from one that read the document under its lock"
    );
  }

  // The room is resident before the lock is taken, through a page of this tree's own, so the tab's
  // admission loads nothing.
  const resident = await splitContext(browser, "a", "a");
  const tab = await splitContext(browser, "b", "a");
  let gate: StoreGate | undefined;
  try {
    const residentPage = await resident.newPage();
    await residentPage.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(residentPage)).toContainText("Written before the lock.");
    await expect(connectedDot(residentPage)).toHaveText("connected");

    const hidden = savedRow(artifactId, 0x5eed01, (tree) => {
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText("A hidden saved row.")]);
      tree.insert(0, [paragraph]);
      tree.delete(0, 1);
    });
    const visible = savedRow(artifactId, 0x5eed02, (tree) => {
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText("A visible saved row.")]);
      tree.insert(0, [paragraph]);
    });
    const page = await tab.newPage();
    await page.goto(`/projects/XBL/issues`);
    await seedRows(page, [hidden, visible]);
    const docSockets: { opened: number; closed?: number }[] = [];
    page.on("websocket", (socket) => {
      if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
      const record: { opened: number; closed?: number } = { opened: Date.now() };
      docSockets.push(record);
      socket.on("close", () => {
        record.closed = Date.now();
      });
    });

    const held = await holdDocumentLock(artifactId, Date.now() + 90_000);
    gate = held;
    try {
      await page.goto(`/issues/${issue.key}/spec`);
      // Soft, so a run that fails here still reports what the store holds once the lock is free.
      await expect
        .soft(
          documentEditor(page),
          "the tab's editor, drawn once its socket syncs, while the lock is held"
        )
        .toBeVisible({ timeout: 15_000 });
      await expect
        .soft(connectedDot(page), "the tab's document socket, connected while the lock is held")
        .toHaveText("connected", { timeout: 1_000 });
      expect
        .soft(
          await page.locator('.dispatch-doc[data-read-only="true"]').count(),
          "read-only editors"
        )
        .toBe(0);
      const opened = docSockets[0]?.opened ?? Date.now();
      // Past five seconds from the socket's opening, the lock still held: a token answer that waited for the lock closes the tab's one socket at five seconds, so six show it stayed open and opened no other.
      await page.waitForTimeout(Math.max(0, opened + 6_000 - Date.now()));
      // The lock's psql has neither ended nor failed since it acknowledged the lock, so its
      // transaction, and the lock, are still held.
      expect(held.events.at(-1)?.what, "the document's lock, held through the checks").toBe(
        "acquired"
      );
      expect
        .soft(
          docSockets.map((socket) => (socket.closed === undefined ? "open" : "closed")),
          "the tab's document sockets, past five seconds of the held lock"
        )
        .toEqual(["open"]);
    } finally {
      await held.commit();
    }

    // The lock is given back: what the tab applied reaches the store, the hidden row's items and
    // the visible row's text.
    await expect
      .poll(async () => (await storedClients(artifactId)).has(0x5eed01), {
        message: "the hidden saved row's items in the stored updates",
        timeout: 30_000,
      })
      .toBe(true);
    await expect
      .poll(async () => (await getIssueArtifactText(issue.key, "spec", onA)).markdown, {
        message: "the visible saved row's text in the stored document",
        timeout: 30_000,
      })
      .toContain("A visible saved row.");
  } finally {
    await gate?.close();
    await tab.close();
    await resident.close();
  }
});

// R1: a write a page of one build keeps in its tab while Dispatch is unreachable lands once from a
// page of the other build, which a reload in the same tab brings while a rolling release serves
// both. One context takes its page from X and its API from Y. The answer to an ask is pressed
// while every attempt of it fails at the connection, so it reaches Dispatch nowhere and the page
// keeps it in the tab (`dispatch.write:<key>`). The context then takes its page from Y and its API
// from X, and the reloaded page, of the other build, finds the kept write and makes it under its
// own key against the other build's server. The outage ends as the reload's own navigation request
// starts, once the old page is going, so no attempt of the old page lands after it.
for (const pageProcess of ["b", "a"] as const) {
  const other: DispatchProcess = pageProcess === "a" ? "b" : "a";
  // SLOW(>=2s): the kept write is only observable across a real reload, so the row pays two
  // Conversation page loads, the browser's own "leave this page?" prompt between them, and the
  // resumed write's round trip after it.
  test(`a kept write a page of ${pageProcess.toUpperCase()} kept while Dispatch was unreachable lands once from a page of ${other.toUpperCase()} after a reload in the same tab`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await holdToTheFirstRollout();
    const on = { process: other };
    await createProject({ key: "XB", name: "Cross build" }, on);
    const issue = await createIssue({ project: "XB", title: "A kept write" }, on);
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
      { ...on, actor: seedAgent, as: "agent" }
    );
    const path = `/api/v1/asks/${ask.id}/answer`;
    const issueApi = `/issues/${issue.key}`;

    const context = await splitContext(browser, pageProcess, other);
    try {
      const page = await context.newPage();
      const entry = page.locator('head > script[type="module"][src^="/assets/"]');
      const posts = watchWrites(page, "POST", path);
      const answers = watchAnswers(page, "POST", path);
      const prompts: string[] = [];
      page.on("dialog", (dialog) => {
        prompts.push(dialog.type());
        void dialog.accept();
      });
      // The outage: every attempt of the answer fails at the connection, as on a network that is
      // down, until the reload's own navigation request starts.
      let reloading = false;
      let down = true;
      let failed = 0;
      page.on("request", (request) => {
        if (reloading && request.isNavigationRequest() && request.frame() === page.mainFrame()) {
          down = false;
        }
      });
      await page.route(`**${path}`, (route) => {
        if (!down || route.request().method() !== "POST") return route.fallback();
        failed += 1;
        return route.abort("internetdisconnected");
      });

      // X's page, whose reads go to Y's server.
      await measuredLoad(page, pageProcess, other, () =>
        page.goto(`/issues/${issue.key}/conversation`)
      );
      const card = page.getByRole("region", { name: "Conversation" }).getByTestId(`ask-${ask.id}`);
      await expect(card.getByRole("radio", { name: "Ship" })).toBeVisible();
      await expect(entry, `the page is ${builds[pageProcess]}'s`).toHaveAttribute(
        "src",
        entryChunkOf(webDistOf(pageProcess))
      );
      const firstReads = (await proxiedRequests()).filter(
        (request) =>
          request.method === "GET" &&
          request.path.startsWith("/api/") &&
          request.path.includes(issueApi)
      );
      expect(firstReads.length, "the page read the issue").toBeGreaterThan(0);
      expect(
        firstReads.filter((request) => request.upstream !== other),
        `every read of the issue went to ${builds[other]}'s server`
      ).toEqual([]);

      // The press, while Dispatch is unreachable: the tab keeps the answer, and no attempt of it
      // reaches either server.
      await card.getByRole("radio", { name: "Ship" }).check();
      await card.getByRole("button", { exact: true, name: "Answer" }).click();
      await expect.poll(() => failed, "an attempt failed at the connection").toBeGreaterThan(0);
      const key = posts[0]?.key;
      expect(posts[0]).toEqual({
        input: expect.objectContaining({ selected: ["Ship"] }),
        key: expect.any(String),
      });
      const keptName = `dispatch.write:${key}`;
      await expect
        .poll(async () => Object.keys(await tabEntries(page, keptName)))
        .toEqual([keptName]);
      expect(await keptEntry(page, keptName)).toMatchObject({
        key,
        login: "alice",
        request: { body: expect.objectContaining({ selected: ["Ship"] }), method: "POST", path },
      });
      expect((await proxiedRequests()).filter((request) => request.path === path)).toEqual([]);
      for (const reader of dispatchProcesses) {
        expect(
          (await getAsk(ask.id, { process: reader })).answers ?? [],
          `${builds[reader]}'s server reads no answer`
        ).toEqual([]);
      }

      // The same tab, its page now from Y and its API from X, reloaded.
      await context.addCookies([
        { name: pagePinCookie, url: baseUrl, value: other },
        { name: apiPinCookie, url: baseUrl, value: pageProcess },
      ]);
      const mark = (await proxiedRequests()).length;
      reloading = true;
      await measuredLoad(page, other, pageProcess, () => page.reload());
      expect(prompts, "the page asked before the tab left it").toEqual(["beforeunload"]);

      // Y's page made the kept write under its key, with its body, against X's server, and that
      // attempt is the one Dispatch made the answer on: its answer is no replay of an earlier one.
      await expect.poll(() => answers.length, { timeout: 30_000 }).toBeGreaterThan(0);
      expect(answers).toEqual([expect.objectContaining({ key, status: 200 })]);
      expect(answers[0]?.replayed, "the answer Dispatch made, not a replay").toBeUndefined();
      expect(posts, "each failed attempt, then the reloaded page's").toHaveLength(failed + 1);
      for (const post of posts) expect(post).toEqual(posts[0]);
      await expect(entry, `the reloaded page is ${builds[other]}'s`).toHaveAttribute(
        "src",
        entryChunkOf(webDistOf(other))
      );
      const afterReload = (await proxiedRequests()).slice(mark);
      expect(
        afterReload
          .filter(
            (request) =>
              request.method === "GET" && request.path === `/issues/${issue.key}/conversation`
          )
          .map((request) => request.upstream),
        `the reloaded page came from ${builds[other]}`
      ).toEqual([other]);
      const reloadedReads = afterReload.filter(
        (request) =>
          request.method === "GET" &&
          request.path.startsWith("/api/") &&
          request.path.includes(issueApi)
      );
      expect(reloadedReads.length, "the reloaded page read the issue").toBeGreaterThan(0);
      expect(
        reloadedReads.filter((request) => request.upstream !== pageProcess),
        `every read of the issue went to ${builds[pageProcess]}'s server`
      ).toEqual([]);
      expect(
        afterReload.filter((request) => request.path === path).map((request) => request.upstream),
        `the one attempt that reached Dispatch went to ${builds[pageProcess]}'s server`
      ).toEqual([pageProcess]);

      // One answer, alice's, which both servers read; one event of it; and nothing left kept.
      for (const reader of dispatchProcesses) {
        expect(
          ((await getAsk(ask.id, { process: reader })).answers ?? []).map(({ selected, user }) => ({
            selected,
            user,
          })),
          `the answers ${builds[reader]}'s server reads`
        ).toEqual([{ selected: ["Ship"], user: "alice" }]);
      }
      expect(
        (await getIssueEvents(issue.key)).filter((event) => event.type === "ask.answered")
      ).toHaveLength(1);
      await expect(card).toContainText(/Answered by alice/);
      await expect.poll(() => keptWrites(page)).toBe(0);
    } finally {
      await context.close();
    }
  });
}

// R2: a tab of a build Dispatch has retired keeps what the person did in it through the reload
// Dispatch asks for. A tab of B's page holds a write Dispatch refused and a draft in each of three
// boxes. Every process of B then stops, as a deploy that replaces it does: B's drain closes the
// tab's live socket with 1012, and the tab opens its next one on A. The fleet is read as having
// served A alone for two hours (`retireTheStoppedBuild`), and the tab's next live socket, which a
// rotation opens, is closed with 4002: Dispatch decides as a socket opens whether the page's build
// is retired (`retiredBuild` in `api/dashboard_builds.go`), and a page told so
// stops its live socket and, visible, offers Reload. Before the reload the tab's storage holds the
// refused write and the two ask drafts byte for byte, and the composer still holds its own; the
// page A then serves shows the refused write under its key with Retry and Discard, sends nothing
// under that key, and puts each draft back in its box.
//
// The answer box and the reply box keep their drafts in the tab as they are typed (`answer` and
// `reply`, `draft-store.ts`). The Conversation's docked composer is neither a standing box nor an
// inline reply (`ConversationTab.tsx`), so it keeps its draft for the address it was written at,
// in `away`, and writes `dispatch.draft:away:*` only as it leaves the page: as it unmounts, or at
// the `pagehide` a reload fires, since a reload ends the page with no unmount (`keptNames` and the
// `pagehide` listener in `useKeptDrafts.ts`). So its draft reaches the tab with the reload, and
// before it the composer's field holds it.
// SLOW(>=2s): a real stop and start of Dispatch B, two Conversation page loads, the reconnect's
// spread after the stop, and three seconds of real time after the notice, which outlast the first
// reconnect's spread (`RECONNECT_SPREAD_MS`, 2 s), in which a page that missed the close code would
// open another live socket.
test("a tab of a retired build keeps its refused write and its drafts through the reload Dispatch asks for, into build A", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  const skipped = noRetiredTabOfB();
  if (skipped !== undefined) console.log(skipped);
  test.skip(skipped !== undefined, skipped);

  const onA = { process: "a" } as const;
  await createProject({ key: "XB", name: "Cross build" }, onA);
  const issue = await createIssue({ project: "XB", title: "A retired tab" }, onA);
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { ...onA, actor: seedAgent, as: "agent" }
  );
  // An answered ask, under which the Conversation draws a reply box.
  const decided = await createAsk(
    issue.key,
    { question: "Which mirror?" },
    { ...onA, actor: seedAgent, as: "agent" }
  );
  await answerAsk(
    decided.id,
    { expected_edited_at: null, selected: [], text: "The left one." },
    { ...onA, login: "bob" }
  );
  const closing = await createIssue({ project: "XB", title: "Closed under a save" }, onA);
  const comment = "A comment the retired tab kept";
  const askDrafts = {
    answer: "An answer the retired tab kept",
    reply: "A reply the retired tab kept",
  };

  const context = await browser.newContext();
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: "b" }]);
  await signIn(context, "alice");
  let stopped = false;
  let retired = false;
  try {
    const page = await context.newPage();
    page.on("dialog", (dialog) => void dialog.accept());
    const entry = page.locator('head > script[type="module"][src^="/assets/"]');
    const sockets = watchLiveSockets(page);
    /** The code Dispatch closed each of the page's live sockets with, in the order the page
     *  opened them; undefined while one is open. */
    const closes: (number | undefined)[] = [];
    await page.routeWebSocket(isLiveSocketUrl, (route) => {
      const opened = closes.push(undefined) - 1;
      connect(route, (code) => {
        closes[opened] = code;
      });
    });
    const conversation = page.getByRole("region", { name: "Conversation" });
    // The box by its own mark: build B names it for the answer and this build for the question
    // back it holds while no option is picked, and the row reads it on both.
    const answerBox = conversation.getByTestId(`ask-${ask.id}`).locator("[data-ask-answer]");
    const composer = page
      .getByRole("form", { name: "Comment composer" })
      .getByRole("textbox", { name: "Comment" });
    const replyTurn = page.locator(`[data-turn="ask:${decided.id}"]`);
    const indicator = pendingWrites(page);

    // B's page, its live feed started on B.
    await measuredLoad(page, "b", "b", () => page.goto(`/issues/${issue.key}/conversation`));
    await expect(answerBox).toBeVisible();
    await expect(entry, "the tab runs B's page").toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("b"))
    );
    await expect.poll(() => sockets.received.includes("events_start")).toBe(true);
    expect((await liveSocketsProxied()).map((socket) => socket.upstream)).toEqual(["b"]);

    const { refusedKey, refusedName, saves } = await refuseLabelSave(page, closing, onA);
    const refusedEntry = (await tabEntries(page, refusedName))[refusedName];

    // A draft in each of three boxes: the two ask boxes keep theirs in the tab as it is typed.
    await navigateInApp(page, `/issues/${issue.key}/conversation`);
    await composer.fill(comment);
    await answerBox.fill(askDrafts.answer);
    await replyTurn.getByRole("button", { name: "Write a reply" }).click();
    await replyTurn.getByLabel("Reply").fill(askDrafts.reply);
    for (const [store, text] of Object.entries(askDrafts)) {
      await expect
        .poll(
          async () =>
            Object.values(await tabEntries(page, `dispatch.draft:${store}:`)).filter((kept) =>
              kept.includes(text)
            ).length,
          `the ${store} store keeps its box's draft`
        )
        .toBe(1);
    }
    const kept = {
      ...Object.fromEntries(
        Object.entries(await tabEntries(page, "dispatch.draft:")).filter(([, value]) =>
          Object.values(askDrafts).some((text) => value.includes(text))
        )
      ),
      [refusedName]: refusedEntry,
    };
    expect(Object.keys(kept), "one entry for each ask draft, and the refused write").toHaveLength(
      3
    );
    expect((await tabEntries(page, refusedName))[refusedName], "the refused write as kept").toBe(
      refusedEntry
    );
    await expect(composer).toHaveValue(comment);

    // Every process of B stops: B's drain closes the tab's live socket with 1012, and the tab's
    // next one opens on A, which serves it.
    stopped = true;
    await stopProcess("b");
    await expect.poll(() => closes[0], "B closed the tab's live socket as it stopped").toBe(1012);
    await expect
      .poll(async () => (await liveSocketsProxied()).map((socket) => socket.upstream), {
        timeout: 15_000,
      })
      .toEqual(["b", "a"]);
    await expect
      .poll(() => sockets.received.filter((type) => type === "events_start").length, {
        timeout: 15_000,
      })
      .toBe(2);

    // A has served alone for two hours, and the tab's next live socket is closed as retired.
    retired = true;
    expect(await retireTheStoppedBuild(), "the one build the live registry names").toBe(
      entryChunkOf(webDistOf("a"))
    );
    await rotateLiveSockets();
    const notice = page.getByRole("status", { name: "A new version is available" });
    await expect(notice).toBeVisible();
    await expect
      .poll(() => closes, "the rotation's close, then the close of a retired build's page")
      .toEqual([1012, 4001, 4002]);
    expect((await liveSocketsProxied()).map((socket) => socket.upstream)).toEqual(["b", "a", "a"]);
    // Longer than the first reconnect's 2 s spread, in which a page that missed the code reopens.
    await page.waitForTimeout(3_000);
    expect(closes, "the page opened no live socket after the retired build's close").toHaveLength(
      3
    );
    expect(sockets.open.size).toBe(0);

    // The tab still holds the refused write and the two ask drafts as it kept them, and the
    // composer its own.
    const atTheNotice = {
      ...(await tabEntries(page, "dispatch.write:")),
      ...(await tabEntries(page, "dispatch.draft:")),
    };
    expect(Object.fromEntries(Object.keys(kept).map((name) => [name, atTheNotice[name]]))).toEqual(
      kept
    );
    await expect(composer).toHaveValue(comment);

    // The reload the notice offers brings A's page, from A, which shows the refused write under
    // its key, sends nothing under it, and puts each draft back in its box.
    const mark = (await proxiedRequests()).length;
    await measuredLoad(page, "a", "a", () =>
      notice.getByRole("button", { exact: true, name: "Reload" }).click()
    );
    await expect(entry, "the reloaded page is A's").toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("a"))
    );
    expect(
      (await proxiedRequests())
        .slice(mark)
        .filter(
          (request) =>
            request.method === "GET" && request.path === `/issues/${issue.key}/conversation`
        )
        .map((request) => request.upstream),
      "A served the reloaded page"
    ).toEqual(["a"]);
    await expect(indicator).toContainText(`Not saved: Labels of ${closing.key}`);
    await expect(indicator.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
    await expect(indicator.getByRole("button", { exact: true, name: "Discard" })).toBeVisible();
    expect(await keptEntry(page, refusedName)).toMatchObject({
      key: refusedKey,
      state: { refusal: { code: "ISSUE_CLOSED", kind: "api", status: 409 }, status: "refused" },
    });
    await expect(composer).toHaveValue(comment);
    await expect(answerBox).toHaveValue(askDrafts.answer);
    await replyTurn.getByRole("button", { name: "Write a reply" }).click();
    await expect(replyTurn.getByLabel("Reply")).toHaveValue(askDrafts.reply);
    expect(
      saves.map((write) => write.key),
      "nothing went out under the refused write's key"
    ).toEqual([refusedKey]);
  } finally {
    await context.close();
    if (retired) await restoreRetiredBuilds();
    if (stopped) await startProcess("b");
  }
});

// A newer build writes an element this one does not know into a document both serve. Each page
// opening it says so, and offers no upload to replace it: a replacement deletes that element.
test("a document holding newer content shows that state and no replace drop zone", async ({
  browser,
}) => {
  test.skip(
    binaryB !== undefined,
    "the newer-content hook is this tree's; Dispatch B runs the previous build (DISPATCH_E2E_BINARY_B)"
  );
  await createProject({ key: "NEW", name: "Newer content" }, { process: "a" });
  const issue = await createIssue(
    { project: "NEW", spec: "Written before the newer element.\n", title: "Newer content" },
    { process: "a" }
  );
  // A /_test/ route goes to both processes (e2e/round-robin-proxy.ts).
  const injected = await fetch(
    new URL(`/api/v1/artifacts/${issue.primary_artifact_id}/_test/newer-content`, baseUrl),
    { headers: { Authorization: `Bearer ${e2eAgentToken}` }, method: "POST" }
  );
  expect(injected.status, await injected.text()).toBe(204);
  for (const target of dispatchProcesses) {
    const text = await fetch(
      new URL(`/api/v1/artifacts/${issue.primary_artifact_id}/text`, baseUrl),
      { headers: { Authorization: `Bearer ${e2eAgentToken}`, ...pinnedTo(target) } }
    );
    expect(text.status).toBe(409);
    expect(await text.text()).toContain('"code":"DOC_NEWER_CONTENT"');
  }

  for (const target of dispatchProcesses) {
    const context = await splitContext(browser, target, target);
    try {
      const page = await context.newPage();
      await measuredLoad(page, target, target, () => page.goto(`/issues/${issue.key}/spec`));
      const editor = page.getByRole("region", { name: "Document editor" });
      await expect(
        editor.getByRole("status").filter({
          hasText: "This document holds content this version of Dispatch cannot show yet.",
        })
      ).toBeVisible();
      await expect(
        editor.getByText("Upload markdown to replace and repair this document.")
      ).toHaveCount(0);
      await expect(editor.getByLabel("Upload artifact")).toHaveCount(0);
      await expect(documentEditor(page)).toBeHidden();
    } finally {
      await context.close();
    }
  }
});

// The comment edit rows (dispatch://INFRA-7699, R5 (2)): a save of a comment edit holds through a
// roll and a rollback. This tree's editor reads the comment's body and saves it only through GET
// and PUT /api/v2/comments/{id}/body, the save held in If-Match to the ETag of the body it read.
// The previous build serves neither route; its editor saves with PATCH /api/v1/comments/{id}, under
// a key, and keeps the edit in the tab (`dispatch.write:<key>`) until Dispatch answers it.

/** What the comment of the comment edit rows reads as: as alice first wrote it, as she changed it
 *  from another session, and as the open editor would have it. */
const commentBodies = {
  edit: "The plan as the open editor would have it.",
  first: "The plan as alice first wrote it.",
  other: "The plan as alice changed it from another session.",
} as const;

const bodyReadMs =
  NO_ROUTE_RETRY_DELAYS_MS.reduce((total, wait) => total + wait, 0) * 1.25 + expectTimeout;

/** Why the comment edit rows cannot run with the B this run was given, or undefined where they
 *  can. Each needs a build before the comment body routes, whose editor saves with PATCH
 *  /api/v1/comments/{id}. Without DISPATCH_E2E_BINARY_B, B runs this tree. A page of B that holds
 *  "comment-body-save" already carries the body routes and takes the save back to its editor. */
const noPreviousBuild =
  binaryB === undefined
    ? "one build: Dispatch B runs this tree (DISPATCH_E2E_BINARY_B is unset), so no page or " +
      "server of a build before the comment body routes takes part in the comment edit rows"
    : assetsContain(webDistOf("b"), "comment-body-save")
      ? "Dispatch B already carries the comment body routes and takes a kept body save back to its " +
        "editor. The comment edit rows need a build before those routes."
      : undefined;

/** Why row (d) cannot run with the B this run was given beside `noPreviousBuild`, or undefined
 *  where it can. B's page reads a kept write back from the tab whole and writes its record back
 *  through its own `keptRequest` (web/src/features/writes/write-storage.ts). A page that keeps
 *  only a kept request's body, method and path there drops the If-Match this tree's page kept with
 *  a save; a page that keeps every field beside the body keeps it. The build that made a page send
 *  a write's message source as the header "Dispatch-Message-Source" made it keep every field, so a
 *  page of B before the comment body routes holds that header's name exactly when it keeps the
 *  If-Match. */
const dropsKeptHeaders =
  noPreviousBuild === undefined && !assetsContain(webDistOf("b"), "Dispatch-Message-Source")
    ? "Dispatch B's page keeps only a kept request's body, method and path when it rewrites the " +
      "record, so it drops the If-Match this tree's page kept with the save, and this tree's " +
      "page then never sends the save. Row (d) needs a previous build whose page keeps a kept " +
      "request's headers."
    : undefined;

/** Project XB, an issue in it called `title`, and alice's comment on the issue as she first wrote
 *  it, each written through the server of `process`. */
async function seedCommentEdit(process: DispatchProcess, title: string) {
  const on = { process };
  await createProject({ key: "XB", name: "Cross build" }, on);
  const issue = await createIssue({ project: "XB", title }, on);
  const comment = await createComment(issue.key, { body: commentBodies.first }, on);
  return { comment, issue };
}

/** Comment `id`'s card on its issue's Conversation, as both builds' own suites name it. */
function commentCard(page: Page, id: string): Locator {
  return page.locator(`[data-turn="comment:${id}"]`);
}

/** The routes of comment `id` in both versions of the API, under which every route of it lies,
 *  its body's among them. */
function commentRoutes(id: string): string[] {
  return [`/api/v1/comments/${id}`, `/api/v2/comments/${id}`];
}

/** Comment `id`'s body as each build's server reads it. */
async function storedBodies(id: string) {
  const [a, b] = await Promise.all(
    dispatchProcesses.map(async (process) => (await getComment(id, { process })).comment.body)
  );
  return { a, b };
}

/** One answer the page got to a read: its status, and the words of a refusal. */
interface ReadAnswer {
  readonly error: string | undefined;
  readonly status: number;
}

/** The reads the page makes from here on of `path`: each attempt counted as it goes out
 *  (`sent`), and the answer to each, in order (`answers`). An answer is listed once its body has
 *  been read, after the response event, so a row polls `answers` up to `sent`. */
function watchReads(page: Page, path: string): { answers: ReadAnswer[]; sent: string[] } {
  const reads = { answers: [] as ReadAnswer[], sent: [] as string[] };
  page.on("request", (request) => {
    if (request.method() === "GET" && new URL(request.url()).pathname === path) {
      reads.sent.push(request.url());
    }
  });
  page.on("response", async (response) => {
    const request = response.request();
    if (request.method() !== "GET" || new URL(request.url()).pathname !== path) return;
    const body: unknown = await response.json().catch(() => null);
    reads.answers.push({
      error:
        body !== null && typeof body === "object" && "error" in body
          ? String(body.error)
          : undefined,
      status: response.status(),
    });
  });
  return reads;
}

// (a) This tree's page against the previous build's server. The editor's read of the body as it
// opens is refused no route, and so is the read a Save press makes in its place: no save goes out
// over a body the editor did not read. Another session changes the body meanwhile, and both
// servers still hold that body after the press, with the edit in the editor.
// SLOW(>=2s): a Conversation page load and two reads of the body, each sent again after each of
// the rolling-release waits (1, 2 and 4 s, jittered) where B answers no route as `NOT_FOUND`, as
// the first-rollout build does.
test(`a comment edit (a): a page of ${builds.a} against the server of ${builds.b} is answered no route for the comment's body, saves nothing over another session's body, and keeps the edit in the editor`, async ({
  browser,
}) => {
  test.setTimeout(120_000);
  if (noPreviousBuild !== undefined) console.log(noPreviousBuild);
  test.skip(noPreviousBuild !== undefined, noPreviousBuild);
  await holdToTheFirstRollout();
  const { comment, issue } = await seedCommentEdit("b", "A comment edit with no body route");
  const bodyPath = `/api/v2/comments/${comment.id}/body`;

  const context = await splitContext(browser, "a", "b");
  try {
    const page = await context.newPage();
    const entry = page.locator('head > script[type="module"][src^="/assets/"]');
    const writes = watchWritesUnder(page, commentRoutes(comment.id));
    const reads = watchReads(page, bodyPath);
    // Without its live socket the page does not learn of the other session's save, so its editor
    // reads the body only as it opens and as Save is pressed: every read counted below is one of
    // those. The route counts each socket it closed, so a matcher that missed it fails here.
    let intercepted = 0;
    await page.routeWebSocket(isLiveSocketUrl, (route) => {
      intercepted += 1;
      return route.close({ code: 1011, reason: "test network drop" });
    });
    await measuredLoad(page, "a", "b", () => page.goto(`/issues/${issue.key}/conversation`));
    await expect
      .poll(() => intercepted, { message: "the live socket the route closed" })
      .toBeGreaterThan(0);
    await expect(entry, `the page is ${builds.a}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("a"))
    );
    const card = commentCard(page, comment.id);
    await card.getByRole("button", { name: "Expand thread" }).click();
    await card.getByRole("button", { exact: true, name: "Edit" }).click();
    const field = card.getByLabel("Edit comment");
    await expect(field).toHaveValue(commentBodies.first);
    // Save waits while the editor's read as it opens is out, and says so in its label meanwhile:
    // a Save named Save is that read ended, after every attempt the page makes of it.
    const save = card.getByRole("button", { exact: true, name: "Save" });
    await expect(save).toBeVisible({ timeout: bodyReadMs });
    const perRead = reads.sent.length;

    // Alice changes the body through the API, outside the page.
    await editComment(comment.id, { body: commentBodies.other }, { process: "b" });

    await field.fill(commentBodies.edit);
    await save.click();
    // The press reads the body again, in as many attempts as the read as the editor opened made,
    // where a page that saves sends a write of the comment instead.
    await expect
      .poll(() => writes.length > 0 || (perRead > 0 && reads.sent.length >= 2 * perRead), {
        timeout: bodyReadMs,
      })
      .toBe(true);
    expect(writes, "no PATCH and no PUT of the comment left the page").toEqual([]);
    await expect.poll(() => reads.answers.length, { timeout: bodyReadMs }).toBe(reads.sent.length);
    expect(await storedBodies(comment.id), "the body each server holds").toEqual({
      a: commentBodies.other,
      b: commentBodies.other,
    });
    expect(perRead, "the attempts of the read as the editor opened").toBeGreaterThan(0);
    expect(reads.sent.length, "the press read the body again").toBeGreaterThan(perRead);
    expect(
      reads.answers.map(({ error, status }) => ({
        noRoute: error?.startsWith(`${NO_ROUTE_MESSAGE_PREFIX}GET ${bodyPath}`) === true,
        status,
      })),
      "every read of the body was answered 404 no route"
    ).toEqual(reads.answers.map(() => ({ noRoute: true, status: 404 })));
    expect(
      (await proxiedRequests())
        .filter((request) => request.path === bodyPath)
        .map((request) => request.upstream),
      `every read of the body went to ${builds.b}'s server`
    ).toEqual(reads.sent.map(() => "b"));
    // The editor says the read failed, with a Retry that reads again, and keeps the edit in the
    // field as the reader typed it.
    const readFailed = card
      .getByRole("alert")
      .filter({ hasText: "Couldn't read this comment, so Save waits until it can." });
    await expect(readFailed.getByRole("button", { name: "Retry" })).toBeVisible();
    await expect(save).toBeVisible();
    await expect(field).toHaveValue(commentBodies.edit);
    await expect(field).toBeEditable();
  } finally {
    await context.close();
  }
});

// (b) An edit the previous build's page kept in the tab, its request never having reached
// Dispatch. The tab's page then comes from this tree, reloaded: it reads the comment, finds that
// it does not hold the edit, sends nothing under the edit's key or of the comment at all, and shows
// the edit beside the body. The tab's page then comes from the previous build again, reloaded: it
// finds the kept write as its own, its record byte for byte as it wrote it, and makes it.
// SLOW(>=2s): three page loads in one tab - the previous build's page, this tree's and the
// previous build's again - with the browser's own "leave this page?" prompt before the first
// reload, and the kept save's round trip after the last.
test(`a comment edit (b): an edit a page of ${builds.b} kept unsent is never sent by a page of ${builds.a} reloaded in the same tab, which shows it beside the body, and a page of ${builds.b} reloaded after it finds the record as it wrote it and makes the edit`, async ({
  browser,
}) => {
  test.setTimeout(120_000);
  if (noPreviousBuild !== undefined) console.log(noPreviousBuild);
  test.skip(noPreviousBuild !== undefined, noPreviousBuild);
  await holdToTheFirstRollout();
  const { comment, issue } = await seedCommentEdit("b", "A comment edit kept unsent");
  const editPath = `/api/v1/comments/${comment.id}`;
  const bodyPath = `/api/v2/comments/${comment.id}/body`;

  // The previous release, before the roll: the tab's page and its API are both B's.
  const context = await splitContext(browser, "b", "b");
  try {
    const page = await context.newPage();
    page.on("dialog", (dialog) => void dialog.accept());
    const entry = page.locator('head > script[type="module"][src^="/assets/"]');
    const patches = watchWrites(page, "PATCH", editPath);
    const apiWrites = watchWritesUnder(page, ["/api"]);
    const commentWrites = watchWritesUnder(page, commentRoutes(comment.id));
    await keepTabEntriesAtLoad(page, "dispatch.write:");
    // The outage: the save's request is held away from Dispatch, unanswered, until the page that
    // made it is gone, so it never reaches Dispatch and that page makes no other attempt of it.
    const reloaded = Promise.withResolvers<void>();
    const held = holdFirstRequest(page, `**${editPath}`, "PATCH", reloaded.promise);

    await measuredLoad(page, "b", "b", () => page.goto(`/issues/${issue.key}/conversation`));
    await expect(entry, `the page is ${builds.b}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("b"))
    );
    const card = commentCard(page, comment.id);
    await card.getByRole("button", { name: "Expand thread" }).click();
    await card.getByRole("button", { exact: true, name: "Edit" }).click();
    const field = card.getByLabel("Edit comment");
    await expect(field).toHaveValue(commentBodies.first);
    await field.fill(commentBodies.edit);
    await card.getByRole("button", { exact: true, name: "Save" }).click();
    await held;
    await expect.poll(() => patches.length).toBe(1);
    const key = patches[0]?.key;
    expect(patches[0], `${builds.b}'s page saves the edit with PATCH, under a key`).toEqual({
      input: expect.objectContaining({ body: commentBodies.edit }),
      key: expect.any(String),
    });
    const keptName = `dispatch.write:${key}`;
    await expect
      .poll(async () => Object.keys(await tabEntries(page, keptName)))
      .toEqual([keptName]);
    expect(await keptEntry(page, keptName)).toMatchObject({
      detail: { mutationKey: ["comment-edit", comment.id], request: { edit: { id: comment.id } } },
      key,
      kind: "composer",
      login: "alice",
    });
    expect(await storedBodies(comment.id), "no server holds the edit").toEqual({
      a: commentBodies.first,
      b: commentBodies.first,
    });
    expect(
      (await proxiedRequests()).filter(
        (request) => request.method === "PATCH" && request.path === editPath
      ),
      "the save reached neither server"
    ).toEqual([]);

    // The roll: the same tab, its page and its API now this tree's, reloaded.
    await context.addCookies([
      { name: pagePinCookie, url: baseUrl, value: "a" },
      { name: apiPinCookie, url: baseUrl, value: "a" },
    ]);
    const checked = answerTo(page, "GET", bodyPath);
    const rolled = {
      api: apiWrites.length,
      comment: commentWrites.length,
      proxied: (await proxiedRequests()).length,
    };
    await measuredLoad(page, "a", "a", () => page.reload());
    reloaded.resolve();
    await expect(entry, `the reloaded page is ${builds.a}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("a"))
    );
    const kept = (await tabEntriesAtLoad(page))[keptName];
    expect(kept, `the record ${builds.b}'s page left in the tab`).toEqual(expect.any(String));
    // This tree's page reads the comment for the kept edit, from its own server, finds that it
    // does not hold the edit, and offers the edit beside the body as it reads now.
    expect((await checked).status()).toBe(200);
    await card.getByRole("button", { name: "Expand thread" }).click();
    await expect(
      card.getByRole("status").filter({
        hasText:
          "An earlier version of this page kept your edit, and this comment does not hold it",
      })
    ).toContainText(commentBodies.edit);
    await expect(field).toHaveValue(commentBodies.first);
    await expect(field).not.toBeEditable();
    await expect(card.getByRole("button", { name: "Use my edit" })).toBeVisible();
    await expect(card.getByRole("button", { name: "Discard my edit" })).toBeVisible();
    expect(
      apiWrites.slice(rolled.api).filter((write) => write.key === key),
      `${builds.a}'s page sent nothing under the kept edit's key`
    ).toEqual([]);
    expect(
      commentWrites.slice(rolled.comment),
      `${builds.a}'s page sent no write of the comment`
    ).toEqual([]);
    const checks = (await proxiedRequests())
      .slice(rolled.proxied)
      .filter((request) => request.path === bodyPath);
    expect(checks.length, `${builds.a}'s page read the comment's body`).toBeGreaterThan(0);
    expect(
      checks.filter((request) => request.upstream !== "a"),
      `every read of the body went to ${builds.a}'s server`
    ).toEqual([]);

    // The rollback: the same tab, its page and its API the previous build's again, reloaded.
    await context.addCookies([
      { name: pagePinCookie, url: baseUrl, value: "b" },
      { name: apiPinCookie, url: baseUrl, value: "b" },
    ]);
    const made = answerTo(page, "PATCH", editPath);
    const rolledBack = commentWrites.length;
    await page.reload();
    await expect(entry, `the page rolled back to is ${builds.b}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("b"))
    );
    expect(
      (await tabEntriesAtLoad(page))[keptName],
      `the record as ${builds.b}'s page wrote it, under its own name`
    ).toBe(kept);
    // B's page finds the kept write as its own and makes it, under its key, with the body it sent
    // first, and Dispatch makes it on that attempt: its answer is no replay.
    const landed = await made;
    expect({
      key: landed.request().headers()["idempotency-key"],
      replayed: landed.headers()["idempotency-replayed"] ?? null,
      status: landed.status(),
    }).toEqual({ key, replayed: null, status: 200 });
    expect(
      commentWrites.slice(rolledBack),
      `${builds.b}'s page made the kept write, under its key`
    ).toEqual([{ key, method: "PATCH", path: editPath }]);
    expect(patches.at(-1), "with the body it sent first").toEqual(patches[0]);
    expect(await storedBodies(comment.id), "the body each server holds").toEqual({
      a: commentBodies.edit,
      b: commentBodies.edit,
    });
    await expect.poll(() => tabEntries(page, keptName), "the made write left the tab").toEqual({});
  } finally {
    await context.close();
  }
});

// (c) As (b), but the save's request reached Dispatch, which stored the edit, and only its answer
// was lost. The tab's page then comes from this tree, reloaded: it reads the comment, finds that
// it holds the edit, and ends the write as made, sending nothing, and the record leaves the tab.
// SLOW(>=2s): two page loads in one tab, the previous build's page and this tree's, with the
// browser's own "leave this page?" prompt between them.
test(`a comment edit (c): an edit a page of ${builds.b} kept after Dispatch stored it, its answer lost, is ended as made by a page of ${builds.a} reloaded in the same tab, which sends nothing`, async ({
  browser,
}) => {
  test.setTimeout(120_000);
  if (noPreviousBuild !== undefined) console.log(noPreviousBuild);
  test.skip(noPreviousBuild !== undefined, noPreviousBuild);
  await holdToTheFirstRollout();
  const { comment, issue } = await seedCommentEdit("b", "A comment edit stored, its answer lost");
  const editPath = `/api/v1/comments/${comment.id}`;
  const bodyPath = `/api/v2/comments/${comment.id}/body`;

  // The previous release, before the roll: the tab's page and its API are both B's.
  const context = await splitContext(browser, "b", "b");
  try {
    const page = await context.newPage();
    page.on("dialog", (dialog) => void dialog.accept());
    const entry = page.locator('head > script[type="module"][src^="/assets/"]');
    const patches = watchWrites(page, "PATCH", editPath);
    const apiWrites = watchWritesUnder(page, ["/api"]);
    const commentWrites = watchWritesUnder(page, commentRoutes(comment.id));
    // The save reaches Dispatch, which stores the edit; its answer is held until the page that
    // asked is gone, as a connection lost on the way back loses it.
    const reloaded = Promise.withResolvers<void>();
    const reached = dropFirstAnswer(page, `**${editPath}`, "PATCH", reloaded.promise);

    await measuredLoad(page, "b", "b", () => page.goto(`/issues/${issue.key}/conversation`));
    await expect(entry, `the page is ${builds.b}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("b"))
    );
    const card = commentCard(page, comment.id);
    await card.getByRole("button", { name: "Expand thread" }).click();
    await card.getByRole("button", { exact: true, name: "Edit" }).click();
    const field = card.getByLabel("Edit comment");
    await expect(field).toHaveValue(commentBodies.first);
    await field.fill(commentBodies.edit);
    await card.getByRole("button", { exact: true, name: "Save" }).click();
    expect(await reached, "Dispatch made the save").toBe(200);
    await expect.poll(() => patches.length).toBe(1);
    const key = patches[0]?.key;
    expect(patches[0], `${builds.b}'s page saves the edit with PATCH, under a key`).toEqual({
      input: expect.objectContaining({ body: commentBodies.edit }),
      key: expect.any(String),
    });
    const keptName = `dispatch.write:${key}`;
    await expect
      .poll(async () => Object.keys(await tabEntries(page, keptName)))
      .toEqual([keptName]);
    expect(await storedBodies(comment.id), "both servers hold the edit").toEqual({
      a: commentBodies.edit,
      b: commentBodies.edit,
    });

    // The roll: the same tab, its page and its API now this tree's, reloaded.
    await context.addCookies([
      { name: pagePinCookie, url: baseUrl, value: "a" },
      { name: apiPinCookie, url: baseUrl, value: "a" },
    ]);
    const checked = answerTo(page, "GET", bodyPath);
    const rolled = {
      api: apiWrites.length,
      comment: commentWrites.length,
      proxied: (await proxiedRequests()).length,
    };
    await measuredLoad(page, "a", "a", () => page.reload());
    reloaded.resolve();
    await expect(entry, `the reloaded page is ${builds.a}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("a"))
    );
    // This tree's page reads the comment for the kept edit, from its own server, finds the edit
    // there, and ends the write as made: its record leaves the tab.
    const read = await checked;
    expect({ body: (await read.json()).body, status: read.status() }).toEqual({
      body: commentBodies.edit,
      status: 200,
    });
    await expect
      .poll(() => tabEntries(page, keptName), "the write ended as made, its record gone")
      .toEqual({});
    expect(
      apiWrites.slice(rolled.api).filter((write) => write.key === key),
      `${builds.a}'s page sent nothing under the kept edit's key`
    ).toEqual([]);
    expect(
      commentWrites.slice(rolled.comment),
      `${builds.a}'s page sent no write of the comment`
    ).toEqual([]);
    const checks = (await proxiedRequests())
      .slice(rolled.proxied)
      .filter((request) => request.path === bodyPath);
    expect(checks.length, `${builds.a}'s page read the comment's body`).toBeGreaterThan(0);
    expect(
      checks.filter((request) => request.upstream !== "a"),
      `every read of the body went to ${builds.a}'s server`
    ).toEqual([]);
    expect(
      (await proxiedRequests()).filter(
        (request) => request.method === "PATCH" && request.path === editPath
      ),
      "the one save that reached Dispatch, before the roll"
    ).toHaveLength(1);
    await card.getByRole("button", { name: "Expand thread" }).click();
    await expect(card).toContainText(commentBodies.edit);
    await expect(field).toHaveCount(0);
    await expect(card.getByRole("button", { name: "Use my edit" })).toHaveCount(0);
    expect(await storedBodies(comment.id), "the body each server holds").toEqual({
      a: commentBodies.edit,
      b: commentBodies.edit,
    });
  } finally {
    await context.close();
  }
});

/** One save of a comment's body the page sent: the If-Match it carried, `undefined` where it
 *  carried none, and its body. */
interface BodySave {
  readonly body: unknown;
  readonly ifMatch: string | undefined;
}

/** Every save of the body at `path` the page sends from here on, in order - one a route fails at
 *  the connection included, since the request event fires before any route answers. */
function watchBodySaves(page: Page, path: string): BodySave[] {
  const saves: BodySave[] = [];
  page.on("request", (request) => {
    if (request.method() === "PUT" && new URL(request.url()).pathname === path) {
      saves.push({ body: request.postDataJSON(), ifMatch: request.headers()["if-match"] });
    }
  });
  return saves;
}

/** The writes the tab keeps (`dispatch.write:<key>`) whose request saves the body at `path`, as
 *  the page wrote them. A PUT sends no key, so a row finds its save by its request. */
async function keptBodySaves(page: Page, path: string): Promise<unknown[]> {
  return Object.values(await tabEntries(page, "dispatch.write:"))
    .map((json): unknown => JSON.parse(json))
    .filter(
      (kept) =>
        typeof kept === "object" &&
        kept !== null &&
        "request" in kept &&
        typeof kept.request === "object" &&
        kept.request !== null &&
        "path" in kept.request &&
        kept.request.path === path
    );
}

// (d) A save of a comment edit this tree's page keeps, held to the ETag its editor read, through a
// rollback and a roll back to this tree. Every attempt of the save fails at the connection, so it
// reaches Dispatch nowhere, until the reader stops it once it is late. The tab's page then comes
// from the previous build, its API from this tree's server, reloaded: its Pending changes lists
// the save with Retry and Discard, and sends nothing of it. That build's client knows no If-Match,
// so its Retry sends the kept PUT without one, which this tree's server refuses 400
// PRECONDITION_REQUIRED: the body stays, and the save stays listed with Discard. The save keeps
// its ETag through that build's rewrite of its record only where that build's page keeps a kept
// request's headers: it reads the request back whole and writes back every field beside its body.
// A build that keeps only the body, method and path drops the ETag, and the row skips there
// (`dropsKeptHeaders`). Another session then changes the body, and the tab's page comes from this
// tree again, reloaded: it takes the save up and sends it held to the ETag the edit was made
// against. Dispatch refuses it 409 PRECONDITION_FAILED, the other session's body stays, and the
// editor shows the edit beside it.
// SLOW(>=2s): three page loads in one tab, and the save's deadline (`SEND_DEADLINE_MS`, 30 s) of
// real time, tried again and again, before the reader's Stop trying.
test(`a comment edit (d): a save a page of ${builds.a} kept unsent is listed in the Pending changes of a page of ${builds.b} reloaded in the same tab, whose Retry is refused for want of If-Match, and a page of ${builds.a} reloaded after it sends the save held to the ETag the edit was made against`, async ({
  browser,
}) => {
  test.setTimeout(180_000);
  if (noPreviousBuild !== undefined) console.log(noPreviousBuild);
  test.skip(noPreviousBuild !== undefined, noPreviousBuild);
  const firstRolloutReason =
    "The first-rollout build's page drops kept composer writes whose drafts have no mentions array. " +
    "Builds since then omit that array, so its Pending changes lists none of their composer writes. " +
    "Row (d) checks the previous release.";
  if (firstRolloutCommit !== undefined) console.log(firstRolloutReason);
  test.skip(firstRolloutCommit !== undefined, firstRolloutReason);
  if (dropsKeptHeaders !== undefined) console.log(dropsKeptHeaders);
  test.skip(dropsKeptHeaders !== undefined, dropsKeptHeaders);
  const { comment, issue } = await seedCommentEdit("a", "A comment edit kept through a rollback");
  const bodyPath = `/api/v2/comments/${comment.id}/body`;
  const proxiedSaves = async () =>
    (await proxiedRequests()).filter(
      (request) => request.method === "PUT" && request.path === bodyPath
    );

  // This tree's release: the tab's page and its API are both A's.
  const context = await splitContext(browser, "a", "a");
  try {
    const page = await context.newPage();
    page.on("dialog", (dialog) => void dialog.accept());
    const entry = page.locator('head > script[type="module"][src^="/assets/"]');
    const saves = watchBodySaves(page, bodyPath);
    // The outage: every attempt of the save fails at the connection, as on a network that is
    // down, so none of them reaches Dispatch.
    const down = await outage(page, `**${bodyPath}`, "PUT");

    await measuredLoad(page, "a", "a", () => page.goto(`/issues/${issue.key}/conversation`));
    await expect(entry, `the page is ${builds.a}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("a"))
    );
    const card = commentCard(page, comment.id);
    await card.getByRole("button", { name: "Expand thread" }).click();
    // The editor's read as it opens, whose ETag the save is held to.
    const opening = answerTo(page, "GET", bodyPath);
    await card.getByRole("button", { exact: true, name: "Edit" }).click();
    const field = card.getByLabel("Edit comment");
    await expect(field).toHaveValue(commentBodies.first);
    const read = await opening;
    const etag = read.headers().etag;
    expect({ etag, status: read.status() }, "the editor read the body and its ETag").toEqual({
      etag: expect.any(String),
      status: 200,
    });
    const save = card.getByRole("button", { exact: true, name: "Save" });
    await expect(save).toBeVisible();
    await field.fill(commentBodies.edit);
    await save.click();
    // Past its deadline the save is late, and the reader stops trying it.
    const stop = card.getByRole("button", { name: "Stop trying" });
    await expect(stop).toBeVisible({ timeout: SEND_DEADLINE_MS + expectTimeout });
    await stop.click();
    await expect
      .poll(() => keptBodySaves(page, bodyPath), { message: "the save the tab keeps, stopped" })
      .toEqual([
        expect.objectContaining({ state: { refusal: { kind: "stopped" }, status: "refused" } }),
      ]);
    expect(
      (await keptBodySaves(page, bodyPath))[0],
      `the save ${builds.a}'s page keeps, as a write the previous build's Pending changes lists`
    ).toMatchObject({
      detail: {
        mutationKey: ["comment-body-save", "comment-edit", comment.id],
        request: {
          edit: { base: commentBodies.first, id: comment.id },
          editSave: { ifMatch: etag },
        },
      },
      kind: "composer",
      login: "alice",
      presentation: "indicator",
      request: { ifMatch: etag, method: "PUT", path: bodyPath },
    });
    expect(saves.length, "the save was tried").toBeGreaterThan(0);
    expect(
      saves.map(({ ifMatch }) => ifMatch),
      "every attempt was held to the ETag the editor read"
    ).toEqual(saves.map(() => etag));
    expect(await proxiedSaves(), "no attempt of the save reached either server").toEqual([]);
    expect(await storedBodies(comment.id), "no server holds the edit").toEqual({
      a: commentBodies.first,
      b: commentBodies.first,
    });

    // The rollback: the same tab, its page now the previous build's and its API this tree's
    // server, reloaded, the network back.
    down.end();
    await context.addCookies([
      { name: pagePinCookie, url: baseUrl, value: "b" },
      { name: apiPinCookie, url: baseUrl, value: "a" },
    ]);
    const rolledBack = saves.length;
    await measuredLoad(page, "b", "a", () => page.reload());
    await expect(entry, `the page rolled back to is ${builds.b}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("b"))
    );
    // Its Pending changes lists the save as not saved, with Retry and Discard.
    const listed = pendingWrites(page).locator("li").filter({ hasText: "Not saved: Comment" });
    const retry = listed.getByRole("button", { exact: true, name: "Retry" });
    const discard = listed.getByRole("button", { exact: true, name: "Discard" });
    await expect(retry).toBeVisible();
    await expect(discard).toBeVisible();
    expect(
      saves.slice(rolledBack),
      `${builds.b}'s page sent nothing of the save before its Retry`
    ).toEqual([]);

    // That build's client knows no If-Match, so its Retry sends the kept PUT without one, and
    // this tree's server refuses it.
    const retried = answerTo(page, "PUT", bodyPath);
    await retry.click();
    const refusal = await retried;
    expect(
      {
        code: (await refusal.json()).code,
        ifMatch: refusal.request().headers()["if-match"],
        status: refusal.status(),
      },
      `${builds.b}'s Retry, refused by ${builds.a}'s server`
    ).toEqual({ code: "PRECONDITION_REQUIRED", ifMatch: undefined, status: 400 });
    expect(
      saves.slice(rolledBack),
      "the Retry's one attempt, the kept PUT with no If-Match"
    ).toEqual([
      { body: expect.objectContaining({ body: commentBodies.edit }), ifMatch: undefined },
    ]);
    expect(
      (await proxiedSaves()).map((request) => request.upstream),
      `the Retry went to ${builds.a}'s server`
    ).toEqual(["a"]);
    expect(await storedBodies(comment.id), "the body stays as it was stored").toEqual({
      a: commentBodies.first,
      b: commentBodies.first,
    });
    // The save stays listed, with Discard.
    await expect(listed).toContainText("Not saved: Comment");
    await expect(discard).toBeVisible();

    // Alice changes the body from another session, through the API.
    await editComment(comment.id, { body: commentBodies.other }, { process: "a" });

    // The roll: the same tab, its page and its API this tree's again, reloaded. It takes the save
    // up and sends it held to the ETag the edit was made against, which Dispatch refuses.
    await context.addCookies([
      { name: pagePinCookie, url: baseUrl, value: "a" },
      { name: apiPinCookie, url: baseUrl, value: "a" },
    ]);
    const rolled = saves.length;
    const takenUp = answerTo(page, "PUT", bodyPath);
    await page.reload();
    await expect(entry, `the reloaded page is ${builds.a}'s`).toHaveAttribute(
      "src",
      entryChunkOf(webDistOf("a"))
    );
    const made = await takenUp;
    expect(
      {
        code: (await made.json()).code,
        ifMatch: made.request().headers()["if-match"],
        status: made.status(),
      },
      `${builds.a}'s page sent the save held to the ETag its edit was made against`
    ).toEqual({ code: "PRECONDITION_FAILED", ifMatch: etag, status: 409 });
    expect(saves.slice(rolled), "the one save it sent, with the edit").toEqual([
      { body: expect.objectContaining({ body: commentBodies.edit }), ifMatch: etag },
    ]);
    expect(await storedBodies(comment.id), "the other session's body stays").toEqual({
      a: commentBodies.other,
      b: commentBodies.other,
    });
    // The editor shows the newer body read only, with the edit beside it.
    await card.getByRole("button", { name: "Expand thread" }).click();
    const changedNote = "This comment changed since you wrote your edit.";
    const beside = card.getByRole("status").filter({ hasText: changedNote });
    await expect(beside).toContainText(commentBodies.edit);
    await expect(field).toHaveValue(commentBodies.other);
    await expect(field).not.toBeEditable();
    await expect(card.getByRole("button", { name: "Use my edit" })).toBeVisible();
    await expect(card.getByRole("button", { name: "Discard my edit" })).toBeVisible();
  } finally {
    await context.close();
  }
});

/** Why row (e) cannot run with the B this run was given, or undefined where it can. The row needs
 *  a previous build whose page takes a save this tree's page kept back to its editor, and makes it
 *  again from the record over the comment body route: a page that holds "comment-body-save". A
 *  build before that saves over PATCH /api/v1/comments/{id}, and row (d) reads what it does. */
const noBodySaveTakeUp =
  binaryB === undefined
    ? "one build: Dispatch B runs this tree (DISPATCH_E2E_BINARY_B is unset), so no page of a " +
      "previous build takes up the save in row (e)"
    : assetsContain(webDistOf("b"), "comment-body-save")
      ? undefined
      : "Dispatch B is a build before the comment body routes, which never makes this tree's " +
        "kept save again; row (d) reads what its page does with it.";

/** The comment of row (e) as alice first wrote it: three blocks of three characters each. Dispatch
 *  gives a carried id to the block its start falls in, each block running to the next one's start
 *  (`itemblocks.Carry`), so a start moved by the eight characters typed before the first block
 *  falls in a later block, or past the end of the text. */
const SHORT_BLOCKS = "One\n\nTwo\n\nSix";

for (const [ends, typedBefore, typedAfter] of [
  ["with whitespace at its ends", "   \n   \n", "!  "],
  ["with no whitespace at its ends (the control)", "", "!"],
] as const) {
  // (e) A save of a comment edit this tree's page keeps, through a rollback. Every attempt of the
  // save fails at the connection, so it reaches Dispatch nowhere, and the tab reloads with its
  // page and its API the previous build's while the save is still out. That build makes the save
  // again from the tab's record: the edit's text trimmed, with the block ids the record keeps at
  // the starts it keeps. The comment then holds the text as typed less its ends, and each block
  // keeps its id. Ids measured in the text as typed would move into later blocks, or past the end
  // of the trimmed text, which Dispatch refuses 400 INVALID_COMMENT. The control types nothing at
  // the ends, so trimming changes nothing.
  // SLOW(>=2s): two page loads in one tab, an editor's read of the body, and the save made again
  // by the page reloaded.
  test(`a comment edit (e): a save of an edit ${ends} a page of ${builds.a} kept unsent is made by a page of ${builds.b} reloaded in the same tab, as typed less its ends, each block keeping its id`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    if (noBodySaveTakeUp !== undefined) console.log(noBodySaveTakeUp);
    test.skip(noBodySaveTakeUp !== undefined, noBodySaveTakeUp);
    const on = { process: "a" as const };
    await createProject({ key: "XB", name: "Cross build" }, on);
    const issue = await createIssue({ project: "XB", title: `A trimmed edit ${ends}` }, on);
    const comment = await createComment(issue.key, { body: SHORT_BLOCKS }, on);
    const bodyPath = `/api/v2/comments/${comment.id}/body`;
    const blocksOf = async () =>
      ((await getCommentBlocks(comment.id, on)).blocks ?? []).map(({ id, text }) => ({ id, text }));
    const before = await blocksOf();
    expect(before, "the comment's three blocks, each with an id").toEqual([
      { id: expect.any(String), text: "One" },
      { id: expect.any(String), text: "Two" },
      { id: expect.any(String), text: "Six" },
    ]);

    // This tree's release: the tab's page and its API are both A's.
    const context = await splitContext(browser, "a", "a");
    try {
      const page = await context.newPage();
      page.on("dialog", (dialog) => void dialog.accept());
      const entry = page.locator('head > script[type="module"][src^="/assets/"]');
      const saves = watchBodySaves(page, bodyPath);
      // The outage: every attempt of the save fails at the connection, as on a network that is
      // down, until the reloaded document commits, so no attempt of this page's reaches Dispatch
      // before the page of the previous build is the tab's.
      let reloading = false;
      let down = true;
      page.on("framenavigated", (frame) => {
        if (reloading && frame === page.mainFrame()) down = false;
      });
      await page.route(`**${bodyPath}`, (route) =>
        down && route.request().method() === "PUT"
          ? route.abort("internetdisconnected")
          : route.fallback()
      );
      await measuredLoad(page, "a", "a", () => page.goto(`/issues/${issue.key}/conversation`));
      await expect(entry, `the page is ${builds.a}'s`).toHaveAttribute(
        "src",
        entryChunkOf(webDistOf("a"))
      );
      const card = commentCard(page, comment.id);
      await card.getByRole("button", { name: "Expand thread" }).click();
      const opening = answerTo(page, "GET", bodyPath);
      await card.getByRole("button", { exact: true, name: "Edit" }).click();
      const field = card.getByLabel("Edit comment");
      await expect(field).toHaveValue(SHORT_BLOCKS);
      expect((await opening).status(), "the editor read the body and its blocks").toBe(200);
      const save = card.getByRole("button", { exact: true, name: "Save" });
      await expect(save).toBeVisible();
      // Typed key by key, so the field follows each block through the edit: the end first, then
      // the start.
      await field.press("Control+End");
      await field.pressSequentially(typedAfter);
      await field.press("Control+Home");
      for (const character of typedBefore) {
        if (character === "\n") await field.press("Enter");
        else await field.pressSequentially(character);
      }
      const typed = `${typedBefore}${SHORT_BLOCKS}${typedAfter}`;
      await expect(field).toHaveValue(typed);
      await save.click();
      await expect
        .poll(() => keptBodySaves(page, bodyPath), { message: "the save the tab keeps" })
        .toHaveLength(1);
      await expect.poll(() => saves.length, { message: "the save was tried" }).toBeGreaterThan(0);
      expect(
        (saves[0]?.body as { blocks?: { id: string }[] } | undefined)?.blocks?.map(({ id }) => id),
        "the save carries each block's id"
      ).toEqual(before.map(({ id }) => id));
      expect(
        (await proxiedRequests()).filter(
          (request) => request.method === "PUT" && request.path === bodyPath
        ),
        "no attempt of the save reached either server"
      ).toEqual([]);

      // The rollback: the same tab, its page and its API the previous build's, reloaded while
      // the save is out, the network back once that page is the tab's.
      await context.addCookies([
        { name: pagePinCookie, url: baseUrl, value: "b" },
        { name: apiPinCookie, url: baseUrl, value: "b" },
      ]);
      const madeAgain = answerTo(page, "PUT", bodyPath);
      reloading = true;
      await measuredLoad(page, "b", "b", () => page.reload());
      await expect(entry, `the page rolled back to is ${builds.b}'s`).toHaveAttribute(
        "src",
        entryChunkOf(webDistOf("b"))
      );
      const made = await madeAgain;
      const answer: unknown = await made.json().catch(() => null);
      expect(
        {
          code:
            answer !== null && typeof answer === "object" && "code" in answer
              ? answer.code
              : undefined,
          status: made.status(),
        },
        `${builds.b}'s page made the save again from the tab's record`
      ).toEqual({ code: undefined, status: 200 });
      const stored = typed.trim();
      expect(
        await storedBodies(comment.id),
        "the comment holds the edit as typed less its ends"
      ).toEqual({
        a: stored,
        b: stored,
      });
      expect(await blocksOf(), "each block keeps its id, the reworded one included").toEqual([
        { id: before[0]?.id, text: "One" },
        { id: before[1]?.id, text: "Two" },
        { id: before[2]?.id, text: "Six!" },
      ]);
    } finally {
      await context.close();
    }
  });
}

/** Why the mention row cannot run with the B this run was given, or undefined where it can. The
 *  row reads B's stored mentions of the comment a page of A sends, so it needs a server of B that
 *  resolves a role mention: a build from before `dispatch://role/` resolves none, and its server
 *  stores the session's mention alone whatever the page read. Its binary holds no such string,
 *  which every build that resolves one holds. A B that runs this tree (no `binaryB`) resolves it. */
function noRoleMentions(): string | undefined {
  if (binaryB === undefined || readFileSync(binaryB).includes("dispatch://role/")) {
    return undefined;
  }
  return (
    `the server of ${builds.b} holds no dispatch://role/ in its binary, so its build resolves no ` +
    "role mention and stores a comment's session mention alone, whatever the page read"
  );
}

// The mention row: a page of A against B's server sends a comment that names a session and a role,
// each party live and advertising Aside, and B stores it with both mentions in Aside. A B from
// before `GET /api/v1/agents/states` answers that read no route on every attempt, as it answers
// every path under /api/v1 it does not serve; the page then reads the same rows from the full
// list (`listAgentStates` in web/src/api/client.ts), which every build serves. Against a B that
// serves the route, the send reads it.
//
// The row reads what B stores, so it runs only where B's build resolves a role mention
// (`noRoleMentions`), which the build's own binary says. Beside any such B a role mention it does
// not store is a fault, so the row fails on it.
// SLOW(>=2s): a Conversation page load, and a send that waits for its parties' states, which a B
// without the states route answers only after the rolling-release waits (1, 2 and 4 s, jittered).
test(`a page of ${builds.a} sends a comment naming a session and a role against the server of ${builds.b}`, async ({
  browser,
}) => {
  const reason = noRoleMentions();
  if (reason !== undefined) console.log(reason);
  test.skip(reason !== undefined, reason);
  await setLiveSessions([plannerSession, reviewerSession]);
  const on = { process: "b" } as const;
  await createProject({ key: "XM", name: "Cross build mentions" }, on);
  const issue = await createIssue({ project: "XM", title: "Name a party" }, on);
  // The role the reviewer session holds (`reviewerSession` in e2e/agents.ts).
  const role = "reviewer";
  const body = `Over to ${plannerMention} and [@${role}](dispatch://role/${role}).`;
  const context = await splitContext(browser, "a", "b");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const composer = page.getByRole("form", { name: "Comment composer" });
    const field = composer.getByRole("textbox", { name: "Comment" });
    await field.fill(body);
    await field.press("Control+Enter");
    await expect
      .poll(
        async () => {
          const comments = await listComments(issue.key, undefined, on);
          const sent = comments.find((comment) => comment.body === body);
          const mentions = (sent?.mentions ?? []).map(
            ({ delivery, target }) => `${target} ${delivery}`
          );
          return mentions.sort();
        },
        { message: `${builds.b} stores the comment with both mentions`, timeout: bodyReadMs }
      )
      .toEqual([`role:${role} aside`, `session:${plannerSession.session_id} aside`]);
    await expect(composer.getByText("Couldn't send")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// The saved-edit rows: what a page of each build does with the edits it saved in the browser for a
// document that is then removed, while the other build's page or server is in play. A page of a
// build before the kept rows deletes every row of a document stored under that document's id when
// its admission's by-id text read answers 404 ARTIFACT_NOT_FOUND
// (`IDBKeyRange.bound([id], [id, []])`), and its writable admission restores and drops every row
// under that key. This tree's page keeps its own rows under another key, never deletes a row on a
// 404 or a 410, and lists the rows it cannot send; this tree's server answers the by-id text read
// of a removed document 404 ARTIFACT_TEXT_NOT_FOUND, a code the older page does not delete on, with
// a sentence that tells that page's reader where the rows are. Each row removes its document in
// the database (`removeDocumentRow`), so the document is gone the same way under every build, and
// meets the removal at a page's admission (`admissionMeetsRemoval`). Each control is a row written
// in the older build's own key, which the older page's step deletes in the same run, so a step
// that leaves the other rows stored is a step that could see a deletion.

/** Why the saved-edit rows cannot run with the B this run was given, or undefined where they can.
 *  Each needs B to be a build before the kept rows, whose page deletes a removed document's rows
 *  under its id: a page of B that holds the line "Unsent edits that could not be sent" keeps them.
 *  Each also types into a page admitted writable on A, which the first-rollout build forbids while
 *  it is live: it registers no schema numbers, and A admits every page read-only beside it
 *  (`pageWritable`). */
const noOlderSavedEdits =
  binaryB === undefined
    ? "one build: Dispatch B runs this tree (DISPATCH_E2E_BINARY_B is unset), so no page or " +
      "server of a build before the kept rows takes part in the saved-edit rows"
    : assetsContain(webDistOf("b"), "Unsent edits that could not be sent")
      ? "Dispatch B's page already keeps a removed document's saved edits and lists them. The " +
        "saved-edit rows need a build before the kept rows."
      : firstRolloutCommit !== undefined
        ? "the first-rollout build registers no schema numbers, so while it is live Dispatch A " +
          "admits every page read-only, and no page of A types the edits these rows keep"
        : undefined;

/** The text each saved-edit document holds before anything is typed into it. */
const savedEditText = "Written before the edits.";

/** An issue of project XB holding one document for each of `names`, written through Dispatch A,
 *  each holding `savedEditText`. */
async function savedEditDocuments(
  title: string,
  names: readonly string[]
): Promise<SavedEditDocument[]> {
  const onA = { process: "a" } as const;
  await createProject({ key: "XB", name: "Cross build" }, onA);
  const issue = await createIssue({ project: "XB", title }, onA);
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

/** Points `context`'s page requests at `page` and every other request at `api`. */
async function pinContext(
  context: BrowserContext,
  page: DispatchProcess,
  api: DispatchProcess
): Promise<void> {
  await context.addCookies([
    { name: pagePinCookie, url: baseUrl, value: page },
    { name: apiPinCookie, url: baseUrl, value: api },
  ]);
}

/** Meets the removal of `document` at the admission of a page loaded by `navigate` in `page`, and
 *  waits until that page has shown its admission's answer: the sentence the server answered the
 *  read with, which a page of either build shows once it has done what it does on that answer.
 *  Answers that answer's status and code, and its sentence. */
async function admissionAnswered(
  page: Page,
  document: { id: string },
  navigate: () => Promise<unknown>
): Promise<{ code: string; said: string }> {
  const answer = await admissionMeetsRemoval(page, document.id, navigate);
  const answered = await answerOf(answer);
  expect(answered.said, "the server's answer to the text read names a sentence").not.toBe("");
  await expect(page.getByText(answered.said, { exact: false }).first()).toBeVisible();
  return answered;
}

/** Client ids the rows of a control are written under: no Yjs client of a page draws one of these,
 *  whose ids are random 32-bit numbers, while the row runs. */
const controlClients = [4_000_000_001, 4_000_000_002] as const;

// SLOW(>=2s): two documents each typed into offline and removed under a page whose admission meets
// the removal, one page of B against its own server and one against A, four page loads in all.
test(`saved edits (c-text-404): a page of ${builds.b} keeps its saved edits of a document removed under the server of ${builds.a} and shows that server's sentence, where the same step under its own server deletes them`, async ({
  browser,
}) => {
  test.setTimeout(120_000);
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  const [control, removed] = await savedEditDocuments("Saved edits of a removed document", [
    "Removed under its own server",
    "Removed under the other server",
  ]);

  // The control: B's page under B's server deletes the rows it saved, which shows the step sees a
  // deletion where one happens.
  const own = await splitContext(browser, "b", "b");
  try {
    const { page, rows } = await typedOffline(own, control, "Typed under its own server");
    const answered = await admissionAnswered(page, control, () => page.reload());
    expect(answered.code, `${builds.b}'s answer to the removed document's text`).toBe(
      "404 ARTIFACT_NOT_FOUND"
    );
    await expect
      .poll(() => missingRows(page, control.id, rows), {
        message: `${builds.b}'s page under its own server deleted the rows it saved`,
      })
      .toHaveLength(rows.length);
  } finally {
    await own.close();
  }

  const other = await splitContext(browser, "b", "a");
  try {
    const { page, rows } = await typedOffline(other, removed, "Typed under the other server");
    const answered = await admissionAnswered(page, removed, () => page.reload());
    expect(
      await missingRows(page, removed.id, rows),
      `the rows ${builds.b}'s page saved, which it shows the answer of ${builds.a}'s server beside`
    ).toEqual([]);
    expect(answered, `${builds.a}'s answer to the removed document's text`).toEqual({
      code: "404 ARTIFACT_TEXT_NOT_FOUND",
      said: REMOVED_TEXT,
    });
  } finally {
    await other.close();
  }
});

/** Hides the project `key` from alice, the person every page of the saved-edit rows signs in as,
 *  in the database: a full member sees a private project only as its owner, on its access list, or
 *  in a group its list names (`internal/dispatch/access`, the rule), and the project is made
 *  private, bob its owner, its list naming nobody. */
async function hideFromAlice(key: string): Promise<void> {
  const left = await sql(`
    with unlisted as (delete from project_access where project_key = ${sqlLiteral(key)}),
         hidden as (update projects set owner = 'bob', visibility = 'private'
                    where key = ${sqlLiteral(key)} returning owner || ' ' || visibility as state)
    select state from hidden`);
  if (left !== "bob private") {
    throw new Error(`hiding project ${key} from alice left it ${JSON.stringify(left)}`);
  }
}

// This tree's server answers a request for a document of a project its caller does not read as it
// answers one for a document that does not exist (the document check's missing-document answer),
// so the by-id text read of such a document is answered what an id no document has is answered,
// byte for byte: 404 ARTIFACT_TEXT_NOT_FOUND with the words of a removed document. The older page
// deletes the rows it saved of a document on 404 ARTIFACT_NOT_FOUND alone, so it keeps them, and
// the answer tells its person nothing of the document that an id no document has does not.
// SLOW(>=2s): B's page loaded and measured, a document typed into offline on a page of B against
// A, and that page reloaded with its admission meeting the document's project hidden.
test(`saved edits (hidden project): a page of ${builds.b} keeps its saved edits of a document whose project the server of ${builds.a} hides from its person, which answers its text read as it answers an id no document has`, async ({
  browser,
}) => {
  test.setTimeout(120_000);
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  // savedEditDocuments writes its documents into project XB.
  const [document] = await savedEditDocuments("Saved edits of a hidden document", [
    "Hidden project notes",
  ]);
  if (document === undefined) throw new Error("one document");
  const against = `${builds.b}'s page against ${builds.a}'s server`;
  const context = await splitContext(browser, "b", "a");
  try {
    // This context's first load of B's page, whose served bytes are measured. The tab that types
    // loads B's entry from the context's cache, its assets being immutable.
    const first = await context.newPage();
    await measuredLoad(first, "b", "a", () => first.goto(document.path));
    await expect(documentEditor(first)).toContainText(document.shows);
    await first.close();
    const opened = (await socketsProxied()).length;
    const { page, rows } = await typedOffline(context, document, "Typed before it was hidden.");
    await expectServedBy(page, "b", "a", opened, against);
    expect(
      [...new Set(rows.map((row) => row.artifactId))],
      `the key ${against} saved its rows under, the one its delete on a 404 reaches`
    ).toEqual([document.id]);

    // The project is hidden from alice between the reloaded page's read of the document's address
    // and its read of the text.
    const mark = (await proxiedRequests()).length;
    const answer = await admissionMeets(
      page,
      document.id,
      () => page.reload(),
      () => hideFromAlice("XB")
    );
    await rowsStay(
      page,
      document.id,
      rows,
      `the rows ${against} saved, after the server answered its text read of the document hidden from its person`
    );
    // What the same browser is answered, by the same server, for an id no document has.
    const nowhere = `/api/v1/artifacts/${randomUUID()}/text`;
    const missing = await context.request.get(new URL(nowhere, baseUrl).toString());
    expect(await answerOf(missing), `${builds.a}'s answer to an id no document has`).toEqual({
      code: "404 ARTIFACT_TEXT_NOT_FOUND",
      said: REMOVED_TEXT,
    });
    expect(
      { body: await answer.text(), status: answer.status() },
      `${builds.a}'s answer to the text read of the document hidden from its person, beside its answer to an id no document has`
    ).toEqual({ body: await missing.text(), status: missing.status() });
    const answeredBy = new Map<string, Set<DispatchProcess>>();
    for (const request of (await proxiedRequests()).slice(mark)) {
      const path = new URL(request.path, baseUrl).pathname;
      answeredBy.set(path, (answeredBy.get(path) ?? new Set()).add(request.upstream));
    }
    expect(
      {
        hidden: [...(answeredBy.get(`/api/v1/artifacts/${document.id}/text`) ?? [])],
        missing: [...(answeredBy.get(nowhere) ?? [])],
      },
      "the servers that answered the two text reads"
    ).toEqual({ hidden: ["a"], missing: ["a"] });
    await expect(
      page.locator('head > script[type="module"][src^="/assets/"]'),
      `${against}, reloaded: the page is ${builds.b}'s`
    ).toHaveAttribute("src", entryChunkOf(webDistOf("b")));
    await expect(page.getByText(REMOVED_TEXT, { exact: false }).first()).toBeVisible();
    // The 404 is the project's hiding: the document stands, and its project's owner reads it.
    expect(
      (await getArtifactText(document.id, { login: "bob", process: "a" })).markdown,
      "the hidden document, read by its project's owner"
    ).toContain(savedEditText);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): another browser's edit that Dispatch A relays and loses when it is killed, a page of
// A that types on that edit and parks the row, a page of B that restores the document and one that
// is admitted read-only to it, and the Inbox and the kept edits of a page of A after a reload.
test(`saved edits (c-pages, the root's test): neither the restore nor the read-only prune of a page of ${builds.b} deletes an edit a page of ${builds.a} typed on another browser's edit that failed to store, and a page of ${builds.a} shows it after a reload`, async ({
  browser,
}) => {
  test.setTimeout(240_000);
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  const [document] = await savedEditDocuments("Saved edits through a rollout", ["Rollout notes"]);
  if (document === undefined) throw new Error("one document");
  const issue = document.path.split("/")[2] ?? "";
  const elsewhere = " Typed in another browser.";
  const typed = " Typed on it.";
  const stored = " Typed and stored.";
  const context = await splitContext(browser, "a", "a");
  try {
    // Another browser types an edit that A relays to this browser's tab and holds from its store;
    // the tab then goes offline and types on that edit, and A is killed with the edit unstored.
    // That edit never reaches the store, so the tab's row is typed on an edit the document lacks.
    // A is killed while the other browser is still in the room: a room whose last page leaves
    // closes, and its close writes what the hold kept back. The other browser's reconnects are
    // held, so it sends the edit to no process once A is gone, and it is closed before A runs
    // again.
    const other = await splitContext(browser, "a", "a");
    // The document's stored updates, and their count once nothing of A can store the document.
    const storedUpdates = () =>
      sql(`select count(*) from doc_updates where artifact_id = '${document.id}'`);
    let heldFrom = "";
    // The document's advisory lock (`witness/store-gate.ts`): every write of the document's
    // history takes it - each browser update's append and the settlement A runs once the
    // document has been still for its settle delay - while a room applies and relays an update
    // before its append. Holding it from before the other browser types until A is gone keeps
    // every write of the edit waiting, so none can land before the kill, whenever the kill comes.
    // A hold of A's appends alone left the settlement free to store the edit first.
    let gate = undefined as StoreGate | undefined;
    let rows: StoredEditRow[];
    try {
      const otherPage = await other.newPage();
      const otherTransport = await documentTransport(otherPage);
      await otherPage.goto(document.path);
      await expect(documentEditor(otherPage)).toHaveAttribute("contenteditable", "true");
      await expect(connectedDot(otherPage)).toHaveText("connected");
      const ours = await openedOffline(context, document, async (page) => {
        gate = await holdDocumentLock(document.id, Date.now() + 60_000);
        heldFrom = await storedUpdates();
        await typeAtEnd(otherPage, elsewhere);
        await expect(documentEditor(page)).toContainText(elsewhere.trim());
      });
      rows = await ours.type(typed);
      await ours.page.close();
      otherTransport.hold();
      const liveAtKill = await liveProcesses();
      await killProcess("a");
      await other.close();
      // A's writes of the document still wait on the lock in its database sessions, which outlive
      // the process until Postgres next writes to them. Each is ended before the lock goes, so no
      // statement A had already sent runs once it is granted. That one waited at all is how the
      // row knows the lock held a write of the edit, rather than A never trying to store it.
      const waiting = await sql(
        `select count(pg_terminate_backend(l.pid)) from pg_locks l
         cross join (select hashtext('${document.id}')::bigint as key) k
         where l.locktype = 'advisory' and not l.granted and l.objsubid = 1
           and l.classid::bigint = (k.key >> 32) & 4294967295
           and l.objid::bigint = k.key & 4294967295`
      );
      expect(
        Number(waiting),
        "A's sessions waiting on the document's lock at the kill"
      ).toBeGreaterThan(0);
      await gate?.close();
      await forgetKilledProcess(liveAtKill, await sql("select now()"));
    } finally {
      await gate?.close();
      await other.close();
    }
    expect(
      await storedUpdates(),
      "the document's stored updates, after A was killed holding the other browser's edit"
    ).toBe(heldFrom);

    // A page of A parks the rows typed on the lost edit: it keeps them, marked, and sends none of
    // them.
    const ours = await context.newPage();
    await ours.goto(document.path);
    await expect(documentEditor(ours)).toContainText(savedEditText);
    const names = new Set(rows.map(rowName));
    const parkedRows = async () =>
      (await storedRows(ours, document.id)).filter(
        (row) => names.has(rowName(row)) && row.parked === true
      );
    await expect
      .poll(async () => (await parkedRows()).length, {
        message: `the rows ${builds.a}'s page typed on the lost edit, kept and marked parked`,
      })
      .toBeGreaterThanOrEqual(typed.length);
    const parked = await parkedRows();
    await ours.close();

    // A tab's typing that a page of A then restores, which the document stores: the read-only
    // prune's control below.
    const storedTab = await typedOffline(context, document, stored);
    await storedTab.page.close();
    const restoring = await context.newPage();
    await restoring.goto(document.path);
    await expect(connectedDot(restoring)).toHaveText("connected");
    await expect
      .poll(async () => (await getArtifactText(document.id, { process: "a" })).markdown)
      .toContain(stored.trim());
    // The control of the count above: the restored rows the document now holds are stored
    // updates it counts.
    await expect
      .poll(async () => Number(await storedUpdates()), {
        message: "the document's stored updates, after a page of A restored the stored tab's rows",
      })
      .toBeGreaterThan(Number(heldFrom));
    expect(
      (await getArtifactText(document.id, { process: "a" })).markdown,
      "the document, after the pages of A parked the rows typed on the lost edit"
    ).not.toContain(typed.trim());

    // The older build's page over the document, first with this tree's server answering it, as
    // during the roll (spec c-pages: a browser against an F0 server, with that build's page), then
    // with its own, the rollback. Each time its writable restore and its read-only prune delete
    // none of the rows the pages of A parked.
    // The control of the restore: the parked rows in the older build's own key, which its page's
    // writable admission drops as rows that park. The control of the prune: the stored tab's rows
    // in that key, which the document now holds, so its page admitted read-only - the issue is
    // closed - deletes them, its socket granted read-write while the issue is open and read-only
    // once it is closed (`documentAdmissions`). Each pass holds the page to B's build and its
    // document sockets to that pass's server (`expectServedBy`).
    const restoredCopies = olderBuildCopies(document.id, parked, controlClients[0]);
    const prunedCopies = olderBuildCopies(document.id, storedTab.rows, controlClients[1]);
    let seeding = restoring;
    let older = restoring;
    for (const api of ["a", "b"] as const) {
      const against = `${builds.b}'s page against ${builds[api]}'s server`;
      // Open again for the writable admission, after the pass before closed it.
      if (api === "b") await changeIssueStatus(issue, { status: "backlog" }, { process: "a" });
      await seedRows(seeding, restoredCopies);
      await seeding.close();
      await pinContext(context, "b", api);
      older = await context.newPage();
      const admissions = documentAdmissions(older);
      let opened = (await socketsProxied()).length;
      // The first pass is this context's first load of B's page, whose served bytes are measured.
      // The second loads B's entry from the context's cache, its assets being immutable, so it has
      // no fresh response to measure: the entry its document names holds it to B's page.
      const navigate = () => older.goto(document.path);
      await (api === "a" ? measuredLoad(older, "b", "a", navigate) : navigate());
      await expectServedBy(older, "b", api, opened, against);
      await expect(documentEditor(older)).toContainText(stored.trim());
      // The older page says it dropped rows that could not be applied: the control's copies.
      await expect(connectedDot(older)).toContainText("connected");
      await expect
        .poll(() => missingRows(older, document.id, restoredCopies), {
          message: `${against} restored the document and dropped the parked rows in its key`,
        })
        .toHaveLength(restoredCopies.length);
      await rowsStay(
        older,
        document.id,
        parked,
        `the rows ${builds.a}'s page parked, after ${against} restored the document`
      );

      await expect
        .poll(() => [...new Set(admissions)], {
          message: `${against}, the issue open, admitted`,
        })
        .toEqual(["read-write"]);
      const admittedOpen = admissions.length;
      await changeIssueStatus(issue, { status: "done" }, { process: "a" });
      await seedRows(older, prunedCopies);
      opened = (await socketsProxied()).length;
      await older.reload();
      await expectServedBy(older, "b", api, opened, `${against}, reloaded`);
      await expect(documentEditor(older)).toContainText(stored.trim());
      await expect
        .poll(() => [...new Set(admissions.slice(admittedOpen))], {
          message: `${against}, the issue closed, admitted`,
        })
        .toEqual(["readonly"]);
      await expect
        .poll(() => missingRows(older, document.id, prunedCopies), {
          message: `${against}, admitted read-only, pruned the rows in its key that change nothing`,
        })
        .toHaveLength(prunedCopies.length);
      await rowsStay(
        older,
        document.id,
        parked,
        `the rows ${builds.a}'s page parked, after ${against} was admitted read-only`
      );
      seeding = older;
    }

    await pinContext(context, "a", "a");
    const panel = await openKeptEditsFromInbox(older, document.id);
    await expect(
      panel.getByRole("heading", { name: "Saved edits that no longer fit this document" })
    ).toBeVisible();
    await expect(keptEditEntry(panel, typed)).toBeVisible();
  } finally {
    await context.close();
  }
});

/** One residual of the spec, counted rather than asserted: a page of a build before the kept rows
 *  (B), its API this tree's server (A) as spec c-pages has it during the roll, over a document
 *  whose text a page of A has sent, with copies of that text's rows seeded in B's own key. The
 *  issue is `closed` or not, and the server grants B's document socket `scope`, read from its
 *  authenticated answer (`documentAdmissions`) - not from the editor, since B draws a closed
 *  issue's document uneditable whatever the admission. The page is B's, measured as served by B
 *  (`measuredLoad`), and its document sockets open on A (`expectServedBy`): a page of A in its
 *  place, which the same context loaded moments before, drops such rows too when admitted
 *  writable. The pass counts how many seeded rows B's page removed (`missingCount`), says so in
 *  the run, and fails on none of it: production's tabs are such pages until each is reloaded. A
 *  count of 0 means the pass read nothing of the residual, so it is no result rather than a pass. */
async function residualPass(
  browser: Browser,
  residual: "R-1" | "R-2",
  closed: boolean,
  scope: "readonly" | "read-write",
  removed: "pruned" | "dropped"
): Promise<void> {
  const [document] = await savedEditDocuments(`Residual ${residual}`, [`${residual} notes`]);
  if (document === undefined) throw new Error("one document");
  const issue = document.path.split("/")[2] ?? "";
  const stored = " Typed once and stored.";
  const context = await splitContext(browser, "a", "a");
  let counted = 0;
  let seeded = 0;
  try {
    // The text reaches the document: a tab types it offline, and a page of A restores and sends
    // it. Copies of its rows in the older build's key then hold text the document already holds.
    const tab = await typedOffline(context, document, stored);
    await tab.page.close();
    const sending = await context.newPage();
    await sending.goto(document.path);
    await expect(connectedDot(sending)).toHaveText("connected");
    await expect
      .poll(async () => (await getArtifactText(document.id, { process: "a" })).markdown)
      .toContain(stored.trim());
    const copies = olderBuildCopies(document.id, tab.rows, controlClients[0]);
    seeded = copies.length;
    await seedRows(sending, copies);
    await sending.close();

    // A page of the older build against this tree's server, admitted as the residual asks.
    if (closed) await changeIssueStatus(issue, { status: "done" }, { process: "a" });
    await pinContext(context, "b", "a");
    const older = await context.newPage();
    const admissions = documentAdmissions(older);
    const opened = (await socketsProxied()).length;
    await measuredLoad(older, "b", "a", () => older.goto(document.path));
    await expectServedBy(
      older,
      "b",
      "a",
      opened,
      `${builds.b}'s page against ${builds.a}'s server`
    );
    await expect(documentEditor(older)).toContainText(stored.trim());
    await expect
      .poll(() => [...new Set(admissions)], {
        message: `${builds.b}'s page against ${builds.a}'s server, admitted ${scope}`,
      })
      .toEqual([scope]);
    // A removed row has nothing on the page to say it has gone: the count waits, bounded, for all
    // of them, and reports how many went.
    counted = await missingCount(older, document.id, copies);
  } finally {
    await context.close();
  }
  const words = `${removed} ${counted} of ${seeded} rows, ${builds.b}'s page admitted ${scope}`;
  reportResidual(residual, words, counted === 0);
  test.skip(counted === 0, `no row was ${removed}: this pass read nothing of ${residual}`);
}

/** Reports `words`, what the pass of one residual of the spec counted, in the run: as an
 *  annotation of the row and as the log line `residual <residual>: <words>`, which `NORESULT, `
 *  opens where `noResult`, a pass that read nothing of the residual. */
function reportResidual(residual: "R-1" | "R-2" | "R-4", words: string, noResult: boolean): void {
  test.info().annotations.push({ description: words, type: `residual ${residual}` });
  console.log(`residual ${residual}: ${noResult ? "NORESULT, " : ""}${words}`);
}

// R-1 of the spec's residuals: a page of the older build admitted read-only - the issue is closed -
// deletes a saved row of its own key whose updates change nothing in the document.
// SLOW(>=2s): a document typed into offline, restored and sent, and a page of B admitted
// read-only over it.
test(`residual R-1: a page of ${builds.b} admitted read-only by the server of ${builds.a} prunes the rows of its own key that change nothing`, async ({
  browser,
}) => {
  test.setTimeout(180_000);
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  await residualPass(browser, "R-1", true, "readonly", "pruned");
});

/** The scopes the server grants a page's document sockets from here on, in order (`readonly` or
 *  `read-write`), as Hocuspocus's authenticated answer names them (`decodeFrame`); a refusal
 *  reads `denied: <reason>`. */
function documentAdmissions(page: Page): string[] {
  const scopes: string[] = [];
  page.on("websocket", (socket) => {
    if (!/\/ws\/doc\//u.test(new URL(socket.url()).pathname)) return;
    socket.on("framereceived", ({ payload }) => {
      const frame = decodeFrame(typeof payload === "string" ? payload : frameBytes(payload));
      if (frame.kind !== "auth" || frame.subtype === "token") return;
      scopes.push(frame.subtype === "authenticated" ? frame.text : `denied: ${frame.text}`);
    });
  });
  return scopes;
}

// R-2 of the spec's residuals in the older build's tabs: a page of the older build admitted
// writable - the issue is open - restores the saved rows of its own key and drops each whose text
// the document already holds.
// SLOW(>=2s): a document typed into offline, restored and sent, and a page of B admitted
// writable over it.
test(`residual R-2: a page of ${builds.b} admitted writable by the server of ${builds.a} drops the rows of its own key whose text the document already holds`, async ({
  browser,
}) => {
  test.setTimeout(180_000);
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  await residualPass(browser, "R-2", false, "read-write", "dropped");
});

// SLOW(>=2s): a document typed into offline on a page of A that B serves, and that page reloaded
// with its admission meeting the document's removal.
test(`saved edits (c-pages): a page of ${builds.a} answered 404 ARTIFACT_NOT_FOUND by the server of ${builds.b} keeps its saved edits and shows them in the removed-document view`, async ({
  browser,
}) => {
  test.setTimeout(120_000);
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  const [document] = await savedEditDocuments("Saved edits under the older server", [
    "Older server notes",
  ]);
  const typed = "Typed against the older server.";
  const context = await splitContext(browser, "a", "b");
  try {
    const { page, rows } = await typedOffline(context, document, typed);
    const answer = await admissionMeetsRemoval(page, document.id, () => page.reload());
    expect(
      (await answerOf(answer)).code,
      `${builds.b}'s answer to the removed document's text`
    ).toBe("404 ARTIFACT_NOT_FOUND");
    await rowsStay(
      page,
      document.id,
      rows,
      `the rows ${builds.a}'s page saved, after ${builds.b}'s server answered it 404`
    );
    const view = removedDocument(page);
    await expect(view).toBeVisible();
    await expect(documentEditor(page)).toHaveCount(0);
    await expect(keptEditEntry(keptEditsPanel(view), typed)).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a document typed into offline on a page of A, Dispatch A stopped, a page of B whose
// admission meets the document's removal, and A started again for a page of A that lists the rows.
test(`saved edits (rollback): with ${builds.b} serving alone, its page's 404 deletes the rows saved in its own key and none a page of ${builds.a} saved, which a page of ${builds.a} lists once A serves again`, async ({
  browser,
}) => {
  test.setTimeout(150_000);
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  const [document] = await savedEditDocuments("Saved edits through a rollback", ["Rollback notes"]);
  const typed = "Typed before the rollback.";
  const context = await splitContext(browser, "a", "a");
  try {
    const ours = await typedOffline(context, document, typed);
    const copies = olderBuildCopies(document.id, ours.rows, controlClients[0]);
    await seedRows(ours.page, copies);
    await ours.page.close();

    await stopProcess("a");
    const older = await context.newPage();
    try {
      await pinContext(context, "b", "b");
      const answered = await admissionAnswered(older, document, () => older.goto(document.path));
      expect(answered.code, `${builds.b}'s answer to the removed document's text`).toBe(
        "404 ARTIFACT_NOT_FOUND"
      );
      // R-4 of the spec's residuals, reported as residualPass reports R-1 and R-2: how many rows
      // of its own key B's page deleted on the 404. None fails the row, and the poll below
      // requires every one of them gone.
      const deleted = await missingCount(older, document.id, copies);
      reportResidual(
        "R-4",
        `deleted ${deleted} of ${copies.length} rows, ${builds.b}'s page answered ` +
          `${answered.code} with ${builds.a} stopped`,
        false
      );
      expect(
        deleted,
        `${builds.b}'s page deleted none of the rows saved in its own key on the 404`
      ).toBeGreaterThan(0);
      await expect
        .poll(() => missingRows(older, document.id, copies), {
          message: `${builds.b}'s page deleted the rows saved in its own key on the 404`,
        })
        .toHaveLength(copies.length);
      expect(
        await missingRows(older, document.id, ours.rows),
        `the rows ${builds.a}'s page saved, after ${builds.b}'s page met the 404 with A stopped`
      ).toEqual([]);
    } finally {
      await restoreProcesses();
    }

    await pinContext(context, "a", "a");
    const panel = await openKeptEditsFromInbox(older, document.id);
    await expect(keptEditEntry(panel, typed)).toBeVisible();
  } finally {
    await context.close();
  }
});

/** Why the rollback render row cannot run with the B this run was given, or undefined where it
 *  can: it needs B to be a build of its own, which a rollback to the release before puts back in
 *  front of A's data. The first-rollout build is not the release a rollback of this tree reaches. */
const noRollbackBuild =
  binaryB === undefined
    ? "one build: Dispatch B runs this tree (DISPATCH_E2E_BINARY_B is unset), so no rollback " +
      "puts a page of another build in front of this tree's data"
    : firstRolloutCommit !== undefined
      ? "the first-rollout build is not the release a rollback of this tree reaches"
      : undefined;

/** What a page of either build draws in place of a region a render failed in
 *  (`features/shell/ErrorBoundary.tsx`), and what it says of a read that failed. */
function failedRegion(page: Page): Locator {
  return page.getByText(/Something went wrong in |Could not load /u);
}

// A page of this tree reads the records its references name in one request
// (`GET /api/v1/reference-reads`). A build before that route - `legion-envoy-v37.0.0`, the
// release production serves, which this release rolls out from - answers it no route on every
// attempt, and during the roll a page of this tree is answered by such a pod. The page then
// reads each record at its own route, which every build serves (`getReferenceReads` in
// web/src/api/client.ts), and the references read as their targets' names.
// SLOW(>=2s): a document page load whose references wait on the rolling-release waits (1, 2 and
// 4 s, jittered) before the page reads each record alone.
test(`a page of ${builds.a} against the server of ${builds.b} reads its references as their targets' names`, async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const on = { process: "b" } as const;
  await createProject({ key: "XF", name: "Cross build references" }, on);
  const named = await createIssue(
    { project: "XF", spec: "# Named\n\nThe target.\n", title: "The reference's target" },
    on
  );
  const host = await createIssue(
    {
      project: "XF",
      spec: `# Host\n\nIt names dispatch://${named.key} in its spec.\n`,
      title: "Names another issue",
    },
    on
  );
  const context = await splitContext(browser, "a", "b");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${host.key}/spec`);
    const editor = documentEditor(page);
    await expect(editor).toContainText("It names");
    // The reference reads as what it names - its target's key, status and title - which the page
    // knows only from the read of that record. Until that read answers it reads as the address
    // its writer typed, and against a server without the route the page reaches that answer only
    // after the rolling-release waits (1, 2 and 4 s, jittered) and a read of its own.
    await expect(
      editor.getByRole("link", { name: `${named.key}, Triage, ${named.title}` }),
      `the reference on ${builds.a}'s page against ${builds.b}`
    ).toBeVisible({ timeout: 60_000 });
    await expect(failedRegion(page), `${builds.a}'s page against ${builds.b}`).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): an issue written through A with a document removed, restores tried and a check's
// state settled by A's check states settler, A stopped, and three pages of B, each waiting on its
// own content: the Activity tab, the margin's Pinned and the new issue page's History. The settle
// is what a rollback after a release that appends `check.state_changed` would meet: a B before the
// check states work, as `legion-envoy-v37.0.0`, knows no such type, and its Activity tab fails on
// one stored in the log.
test(`a rollback: with ${builds.b} serving alone, its page draws the Activity, the Pinned and the History of an issue whose documents ${builds.a} removed, whose restores it was asked for and whose check state it settled, with no failed region`, async ({
  browser,
}) => {
  test.setTimeout(150_000);
  if (noRollbackBuild !== undefined) console.log(noRollbackBuild);
  test.skip(noRollbackBuild !== undefined, noRollbackBuild);
  const stoppedB =
    `${builds.b} is stopped from before the issue exists until ${builds.a} has stopped and the ` +
    "issue's check.state_changed events are counted: a build that settles check states appends " +
    "that event in its own settler, and no column of a stored event names the process that " +
    "appended it (its actor is the one system actor both builds append as), so only a window in " +
    `which ${builds.a} alone ran counts the events it appended`;
  console.log(stoppedB);
  test.info().annotations.push({ description: stoppedB, type: "B stopped" });
  await stopProcess("b");
  try {
    const onA = { process: "a" } as const;
    await createProject({ key: "XB", name: "Cross build" }, onA);
    const issue = await createIssue(
      { project: "XB", spec: "# Rollback\n\nThe spec.\n", title: "Rolled back" },
      onA
    );
    const notes = await createIssueArtifact(
      issue.key,
      { content: "# Notes\n\nWritten before the rollback.\n", name: "Notes" },
      onA
    );
    const spare = await createIssueArtifact(issue.key, { content: "", name: "Spare" }, onA);
    const pinned = await createComment(
      issue.key,
      { body: "A comment pinned before the rollback." },
      onA
    );
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
      { ...onA, actor: seedAgent, as: "agent" }
    );
    const read = await getAsk(ask.id, onA);
    await answerAsk(
      ask.id,
      { expected_edited_at: read.ask.edited_at, selected: ["Ship"], text: "Ship." },
      onA
    );
    // A check state A settles: a `before_merge` check in the issue's Verification document, and
    // an open pull request head attributed to the issue, staged with psql as the acceptance runs
    // stage one (`e2e/acceptance/ci-check.sh`). The head's row marks the issue owed, and A's
    // settler, which runs in every process of this tree, computes k1's state there - no, for
    // no_result - and stores it.
    const head = "c0ffee5e2d9c1b8a7f6e5d4c3b2a1f0e9d8c7b6a";
    await createIssueArtifact(
      issue.key,
      {
        content:
          'How the rollback is proved.\n\n:::check{#k1 negative_control="Break the rollback and the row fails."}\nThe rollback draws every page.\n:::\n',
        name: "verification.md",
      },
      onA
    );
    await sql(`
      insert into pull_request_heads
        (repo, number, head_sha, state, issue_key, attribution_source, title, attribution_rule, checked_at)
      values ('acme/rollback', 70, ${sqlLiteral(head)}, 'open', ${sqlLiteral(issue.key)}, 'title_body',
              ${sqlLiteral(`${issue.key} the rollback`)}, 14, now())
    `);
    await expect
      .poll(
        () =>
          sql(`
            select coalesce((select state || '/' || reason from check_states
                             where issue_key = ${sqlLiteral(issue.key)} and head_sha = ${sqlLiteral(head)}
                               and check_block_id = 'k1'), 'none')
                   || ' ' || (select count(*) from check_states_owed
                              where issue_key = ${sqlLiteral(issue.key)} and due_at <= now())
          `),
        {
          message: `${builds.a}'s settler stored k1's state at the head and left no due mark of ${issue.key}`,
          timeout: 30_000,
        }
      )
      .toBe("no/no_result 0");
    // The way back a person has on A: a delete of the untouched document, and a restore of it and
    // of the written one through both routes. What A answers each is A's own rows' to hold; here
    // it is the data the rollback meets, so each answer is recorded and none is held.
    const asAlice = { ...(await userHeaders("alice", "a")), ...pinnedTo("a") };
    const answers: string[] = [];
    for (const [method, path] of [
      ["DELETE", `/api/v1/artifacts/${spare.artifact.id}`],
      ["POST", `/api/v1/artifacts/${spare.artifact.id}/restores`],
      ["POST", `/api/v2/artifacts/${spare.artifact.id}/restores`],
      ["POST", `/api/v1/artifacts/${notes.artifact.id}/restores`],
      ["DELETE", `/api/v1/artifacts/${spare.artifact.id}`],
    ] as const) {
      const answer = await fetch(new URL(path, baseUrl), {
        body: method === "POST" ? "{}" : undefined,
        headers: { ...asAlice, "Content-Type": "application/json" },
        method,
      });
      answers.push(`${method} ${path}: ${answer.status}`);
    }
    test.info().annotations.push({ description: answers.join("; "), type: "A's answers" });
    const events = await getIssueEvents(issue.key, {}, onA);
    const state = (await getMyState("alice"))[issue.key];
    await putIssueState(
      issue.key,
      {
        dismissed: [
          `pinned_items:comment:${pinned.id}`,
          ...events.map((event) => `pinned_items:event:${event.id}`),
        ],
        seq: (state?.seq ?? 0) + 1,
      },
      { login: "alice", process: "a" }
    );

    await stopProcess("a");
    // What the pages meet: no check.state_changed in the log, the settle's state stored without
    // one (`api/check_states.go`, publish).
    expect(
      await sql(
        `select count(*) from events where issue_key = ${sqlLiteral(issue.key)} and type = 'check.state_changed'`
      ),
      `the check.state_changed events of ${issue.key} that ${builds.a}'s settle appended`
    ).toBe("0");
    await startProcess("b");

    const tabs = await splitContext(browser, "b", "b");
    try {
      const page = await tabs.newPage();
      await page.goto(`/issues/${issue.key}/activity`);
      const activity = page.getByRole("list", { name: "Issue activity" });
      await expect(activity.or(failedRegion(page)).first()).toBeVisible();
      await expect(failedRegion(page), `${builds.b}'s Activity tab`).toHaveCount(0);
      await expect(activity).toContainText("Spare");

      await page.getByRole("tab", { exact: true, name: "Pinned" }).click();
      const pin = page.getByText("A comment pinned before the rollback.");
      await expect(pin.or(failedRegion(page)).first()).toBeVisible();
      await expect(failedRegion(page), `${builds.b}'s Pinned`).toHaveCount(0);
    } finally {
      await tabs.close();
    }

    const outline = await splitContext(browser, "b", "b");
    try {
      await withIssuePage(outline, "alice");
      const page = await outline.newPage();
      await page.goto(`/issues/${issue.key}/activity`);
      const history = page.getByText("Spare").first();
      await expect(history.or(failedRegion(page)).first()).toBeVisible();
      await expect(failedRegion(page), `${builds.b}'s History`).toHaveCount(0);
    } finally {
      await outline.close();
    }
  } finally {
    await restoreProcesses();
  }
});

// SLOW(>=2s): alice types into a document offline on a page of A and on a page of B, the document is
// removed, and the kept edits are read as bob and then as alice again.
test(`saved edits (login): bob is shown none of the edits alice saved on a page of ${builds.a}, which stay stored, and is shown the edit a page of ${builds.b} saved, which names no login`, async ({
  browser,
}) => {
  test.setTimeout(120_000);
  if (noOlderSavedEdits !== undefined) console.log(noOlderSavedEdits);
  test.skip(noOlderSavedEdits !== undefined, noOlderSavedEdits);
  const [document] = await savedEditDocuments("Saved edits of two people", ["Shared notes"]);
  const alices = "Typed by alice on this tree's page.";
  const olders = "Typed on the older page.";
  const context = await splitContext(browser, "a", "a");
  try {
    const ours = await typedOffline(context, document, alices);
    await ours.page.close();
    await pinContext(context, "b", "a");
    const older = await typedOffline(context, document, olders);
    await older.page.close();
    await removeDocumentRow(document.id);

    await pinContext(context, "a", "a");
    await signIn(context, "bob");
    const page = await context.newPage();
    const panel = await openKeptEditsFromInbox(page, document.id);
    await expect(keptEditEntry(panel, olders)).toBeVisible();
    await expect(keptEditEntry(panel, alices), "bob is shown alice's saved edits").toHaveCount(0);
    expect(
      await missingRows(page, document.id, ours.rows),
      "the rows alice saved, after bob read the kept edits"
    ).toEqual([]);

    await signIn(context, "alice");
    await page.reload();
    await expect(keptEditEntry(panel, alices)).toBeVisible();
    await expect(keptEditEntry(panel, olders)).toBeVisible();
  } finally {
    await context.close();
  }
});

// The safe delete's rows ("safe delete: "). An edit crosses processes only as a row Postgres has
// stored: the awareness relay carries no document update (docs/awareness_relay.go `Publish`), and
// Dispatch B applies A's rows through its catch-up as already stored (docs/room_catch_up.go,
// `remoteUpdateOrigin`). The store-across-processes rows prove it with raw document sockets
// (witness/room-probe.ts) while the store gate (witness/store-gate.ts) holds the document's lock,
// which every store of the document takes: a room's append and its settlement alike, so neither
// can store the edit while a row reads `doc_updates` without it.

/** How long a held row samples, from the send of its edit, while every store of the document
 *  waits. */
const crossProcessHeldMs = 8_000;

/** How long a row waits, once the store is let go, for the edit to reach every socket. */
const crossProcessReleasedMs = 30_000;

/** The socket parameters of a page that holds the document-delete capability, at count 0. */
const capableSocket = {
  [WEB_CAPABILITIES_PARAM]: WEB_CAPABILITY_DOCUMENT_DELETE,
  delete_count: "0",
} as const;

/** One sample: each socket's hold of the edit and each writer's SyncStatus answers, read first,
 *  then `doc_updates`. `doc_updates` only grows, so a socket that holds the edit, or a writer
 *  answered 1, in a sample whose stored read lacks the edit had it before Postgres did. */
interface CrossProcessSample {
  readonly at: number;
  readonly holds: Readonly<Record<string, boolean>>;
  /** Each writer's SyncStatus answers so far, in order: true for 1, false for 0. */
  readonly receipts: Readonly<Record<string, readonly boolean[]>>;
  readonly stored: boolean;
}

/** Skips the row where Dispatch B is a build before the hold: these rows need this tree's hold on
 *  both processes, which every build that serves the safe-delete switches has. */
async function skipWithoutTheHoldOnB(): Promise<void> {
  const reason = (await servesSafeDelete("b"))
    ? undefined
    : `${builds.b} serves no safe-delete switches, so it is a build before the hold; the ` +
      "store-across-processes rows run with both processes at this tree " +
      "(DISPATCH_E2E_BINARY_B unset, or this tree's own build)";
  if (reason !== undefined) console.log(reason);
  test.skip(reason !== undefined, reason);
}

async function crossProcessDocument(title: string): Promise<string> {
  const onA = { process: "a" } as const;
  await createProject({ key: "XP", name: "Cross process" }, onA);
  const issue = await createIssue({ project: "XP", title }, onA);
  const { artifact } = await createIssueArtifact(
    issue.key,
    { content: `# ${title}\n\nWritten before the edit.\n`, name: title },
    onA
  );
  return artifact.id;
}

/** A raw document socket on `target`, as alice, once it holds the room's state writable. */
async function syncedProbe(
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
      timeout: 30_000,
    })
    .toBe(true);
  expect(probe.failure(), name).toBeUndefined();
  expect(probe.closes, name).toEqual([]);
  expect(probe.scope(), name).toBe("read-write");
  return probe;
}

/** A Yjs update over `state` that appends a paragraph holding `text`. */
function paragraphEdit(state: Uint8Array, text: string): Uint8Array {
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

/** Sends `update` as a sync Update frame on `probe`'s socket, as a page sends an edit or a saved
 *  row it replays. */
async function sendUpdate(probe: RoomProbe, artifactId: string, update: Uint8Array): Promise<void> {
  const frame = frameOf(artifactId, MessageType.Sync, (encoder) => {
    writeVarUint(encoder, 2);
    writeVarUint8Array(encoder, update);
  });
  const [page] = probe.context.pages();
  if (page === undefined) throw new Error(`the raw socket on ${probe.process} has no page`);
  await page.evaluate((bytes) => {
    const socket: unknown = Reflect.get(window, "witnessRoomProbe");
    if (!(socket instanceof WebSocket)) throw new Error("the page holds no raw document socket");
    socket.send(new Uint8Array(bytes));
  }, frame);
}

function receiptsOf(probe: RoomProbe): boolean[] {
  return probe.frames.flatMap(({ frame }) => (frame.kind === "sync-status" ? [frame.applied] : []));
}

async function crossProcessSample(
  artifactId: string,
  update: Uint8Array,
  sockets: Readonly<Record<string, RoomProbe>>,
  writers: Readonly<Record<string, RoomProbe>>
): Promise<CrossProcessSample> {
  const at = Date.now();
  const holds = Object.fromEntries(
    Object.entries(sockets).map(([name, probe]) => [name, probe.holds(update)])
  );
  const receipts = Object.fromEntries(
    Object.entries(writers).map(([name, probe]) => [name, receiptsOf(probe)])
  );
  return { at, holds, receipts, stored: await storedHolds(artifactId, update) };
}

/** Samples every `everyMs` until `until` (epoch ms) or until `done` holds. */
async function sampleUntil(
  until: number,
  take: () => Promise<CrossProcessSample>,
  done: (sample: CrossProcessSample) => boolean = () => false,
  everyMs = 150
): Promise<CrossProcessSample[]> {
  const samples: CrossProcessSample[] = [];
  while (Date.now() < until) {
    const sample = await take();
    samples.push(sample);
    if (done(sample)) break;
    // Samples are taken everyMs apart: each one reads both processes and Postgres, and that pace
    // keeps the reads from crowding the stack while the edit crosses between the processes.
    await sleep(everyMs);
  }
  return samples;
}

/** When Chromium received the first frame on `probe`'s socket that left its document holding
 *  `update` (`RoomProbe.received`), or undefined where no frame did. */
function firstReceiptHolding(probe: RoomProbe, update: Uint8Array): number | undefined {
  const doc = new Y.Doc();
  try {
    for (const { at, bytes } of probe.received) {
      const frame = decodeFrame(bytes);
      if (frame.kind !== "sync" || frame.step === "step1") continue;
      Y.applyUpdate(doc, new Uint8Array(Buffer.from(frame.payload.base64, "base64")));
      if (!Y.snapshotContainsUpdate(Y.snapshot(doc), update)) continue;
      if (at === undefined) {
        throw new Error(
          `Chromium did not time the frame that brought E to the socket on ${probe.process}`
        );
      }
      return at;
    }
    return undefined;
  } finally {
    doc.destroy();
  }
}

/** The samples in which one of the sockets `names` held the edit while `doc_updates` lacked it. */
function heldBeforeStored(
  samples: readonly CrossProcessSample[],
  names: readonly string[]
): CrossProcessSample[] {
  return samples.filter((sample) => !sample.stored && names.some((name) => sample.holds[name]));
}

// SLOW(>=2s): four raw sockets, the document's lock held for crossProcessHeldMs, then the wait
// for A's append and B's catch-up.
test("safe delete: store across processes: held append: no socket on B receives E before doc_updates holds E", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await skipWithoutTheHoldOnB();
  const id = await crossProcessDocument("Held append");
  const writer = await syncedProbe(browser, "a", id, capableSocket);
  const capableOnB = await syncedProbe(browser, "b", id, capableSocket);
  const earlierOnB = await syncedProbe(browser, "b", id);
  const opened = [writer, capableOnB, earlierOnB];
  let gate: StoreGate | undefined;
  try {
    const edit = paragraphEdit(writer.state(), `Edit E ${randomUUID()}`);
    expect(await storedHolds(id, edit), "doc_updates before E is sent").toBe(false);
    gate = await holdDocumentLock(id, Date.now() + 60_000);
    const sentAt = Date.now();
    await sendUpdate(writer, id, edit);
    // A socket opened on B under the lock, after E was sent: its SyncStep2 is B's whole room.
    const freshOnB = await syncedProbe(browser, "b", id, capableSocket);
    opened.push(freshOnB);
    const roomOfBHeldE = freshOnB.holds(edit);
    const onB = { capableOnB, earlierOnB, freshOnB };
    const names = Object.keys(onB);
    const take = () => crossProcessSample(id, edit, onB, { writer });
    const held = await sampleUntil(sentAt + crossProcessHeldMs, take);
    // The lock goes no earlier than its psql reads the COMMIT this asks for, so a frame Chromium
    // took before `letGo` came while every store of the document waited. `commit` returns only
    // once that psql has exited, and before then A's append and B's catch-up can deliver E.
    const letGo = Date.now();
    await gate.commit();
    const releasedAt = Date.now();
    const released = await sampleUntil(
      releasedAt + crossProcessReleasedMs,
      take,
      (sample) => sample.stored && names.every((name) => sample.holds[name]),
      25
    );
    await expect
      .poll(
        () => Object.values(onB).every((probe) => probe.received.length >= probe.frames.length),
        {
          message: "Chromium's timed record of every frame each socket on B received",
        }
      )
      .toBe(true);
    const firstOnB = Object.fromEntries(
      Object.entries(onB).map(([name, probe]) => [name, firstReceiptHolding(probe, edit)])
    );
    console.log(
      `safe delete: held append: ${JSON.stringify({ firstOnB, held, letGo, released, releasedAt, roomOfBHeldE, sentAt, writer: receiptsOf(writer) })}`
    );
    expect(held.length, "samples while the store was held").toBeGreaterThan(5);
    expect(
      held.filter((sample) => sample.stored),
      "samples in which doc_updates held E while the store was held"
    ).toEqual([]);
    expect(
      heldBeforeStored([...held, ...released], names),
      "no socket on B receives E before doc_updates holds E"
    ).toEqual([]);
    expect(roomOfBHeldE, "B's room, read by a socket opened while E was not stored").toBe(false);
    expect(
      Object.entries(firstOnB).filter(([, at]) => at !== undefined && at < letGo),
      "sockets on B that got a frame holding E before the row let the store go"
    ).toEqual([]);
    expect(
      held.filter((sample) => (sample.receipts.writer ?? []).length > 0),
      "samples in which the writer on A had an answer while the store was held"
    ).toEqual([]);
    const last = released.at(-1);
    expect(last?.stored, "doc_updates holds E once the store is let go").toBe(true);
    for (const name of names) {
      expect(last?.holds[name], `the socket on B ${name} holds E once it is stored`).toBe(true);
    }
    expect(
      names.filter((name) => firstOnB[name] === undefined),
      "sockets on B whose frames, as Chromium timed them, never brought E"
    ).toEqual([]);
    await expect
      .poll(() => receiptsOf(writer), { message: "the writer on A's answer to E, once stored" })
      .toEqual([true]);
  } finally {
    await gate?.close();
    for (const probe of opened) await probe.close();
  }
});

// SLOW(>=2s): three raw sockets, the document's lock held for crossProcessHeldMs, then the wait for
// the store and the receipt; then a failed append and the sockets' close.
test("safe delete: store across processes: receipt on B: a socket on B gets no receipt for its edit before doc_updates holds it, and none of 1 when B's append fails", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await skipWithoutTheHoldOnB();
  const id = await crossProcessDocument("Receipt on B");
  const replayer = await syncedProbe(browser, "b", id, capableSocket);
  const capableOnB = await syncedProbe(browser, "b", id, capableSocket);
  const earlierOnB = await syncedProbe(browser, "b", id);
  const opened = [replayer, capableOnB, earlierOnB];
  const others = { capableOnB, earlierOnB };
  const names = Object.keys(others);
  let gate: StoreGate | undefined;
  try {
    const edit = paragraphEdit(replayer.state(), `Edit G ${randomUUID()}`);
    gate = await holdDocumentLock(id, Date.now() + 60_000);
    const sentAt = Date.now();
    await sendUpdate(replayer, id, edit);
    const take = () => crossProcessSample(id, edit, others, { replayer });
    const held = await sampleUntil(sentAt + crossProcessHeldMs, take);
    await gate.commit();
    const releasedAt = Date.now();
    const released = await sampleUntil(
      releasedAt + crossProcessReleasedMs,
      take,
      (sample) =>
        sample.stored &&
        (sample.receipts.replayer ?? []).length > 0 &&
        names.every((name) => sample.holds[name]),
      25
    );
    console.log(
      `safe delete: receipt on B: ${JSON.stringify({ held, released, releasedAt, sentAt })}`
    );
    expect(held.length, "samples while the store was held").toBeGreaterThan(5);
    expect(
      held.filter((sample) => sample.stored),
      "samples in which doc_updates held G while the store was held"
    ).toEqual([]);
    expect(
      [...held, ...released].filter(
        (sample) => !sample.stored && (sample.receipts.replayer ?? []).length > 0
      ),
      "no receipt before doc_updates holds the edit"
    ).toEqual([]);
    expect(
      heldBeforeStored([...held, ...released], names),
      "no other socket on B receives G before doc_updates holds G"
    ).toEqual([]);
    const last = released.at(-1);
    expect(last?.stored, "doc_updates holds G once the store is let go").toBe(true);
    expect(last?.receipts.replayer, "the socket's answer to G, once stored").toEqual([true]);

    // B's next append fails: every socket of B's room closes 4412, and the socket that sent the
    // edit is answered no 1 for it.
    await setSafeDeleteSwitches("b", { fail_next_append: id });
    const failed = paragraphEdit(replayer.state(), `Edit H ${randomUUID()}`);
    const answeredBefore = receiptsOf(replayer).length;
    await sendUpdate(replayer, id, failed);
    for (const [name, probe] of Object.entries({ replayer, ...others })) {
      await expect
        .poll(() => probe.closes.map(({ code }) => code), {
          message: `the socket on B ${name}'s close, once B's append of H failed`,
          timeout: 30_000,
        })
        .toEqual([4412]);
    }
    expect(
      receiptsOf(replayer)
        .slice(answeredBefore)
        .filter((applied) => applied),
      "the socket's answers of 1 after it sent H"
    ).toEqual([]);
    expect(await storedHolds(id, failed), "doc_updates holds H after the failed append").toBe(
      false
    );
  } finally {
    await setSafeDeleteSwitches("b", {});
    await gate?.close();
    for (const probe of opened) await probe.close();
  }
});

// The safe delete's rows of a page of an earlier build (legion-envoy-v36.7.0, legion-envoy-v37.0.0
// or F0's release), whose code cannot see a delete: this build keeps that page's saved rows and
// refuses its out-of-date writes, and nothing it draws is judged. This build serves no delete that
// marks a document, so each row deletes and restores through the delete-mark test hook
// (`deleteDocument`, `restoreDocument`, e2e/safe-delete.ts).
//
// The earlier-page precondition: such a row first confirms that the page loads build B's entry
// chunk and that nothing it sends names the document-delete capability. Where either fails, as in
// a run with DISPATCH_E2E_WEB_DIST_B unset, whose B serves this tree's page, the row is UNKNOWN:
// skipped, never a pass.

/** Why no row of an earlier page can run with the B this run was given, read before any starts. */
const noEarlierPageOfB =
  webDistOf("b") === webDistOf("a")
    ? "UNKNOWN: the earlier-page precondition does not hold: Dispatch B serves this tree's page " +
      "(DISPATCH_E2E_WEB_DIST_B unset), which names the document-delete capability"
    : firstRolloutCommit !== undefined
      ? "the first-rollout build registers no schema numbers, so this tree's server admits no " +
        "page writable beside it, and no earlier page of it types"
      : undefined;

/** Skips the row, as UNKNOWN where the precondition does not hold, with `reason` in its record. */
function skipFor(reason: string | undefined): void {
  if (reason !== undefined) {
    console.log(reason);
    test.info().annotations.push({ description: reason, type: "precondition" });
  }
  test.skip(reason !== undefined, reason);
}

/** What a context's pages sent that names the document-delete capability: each request that
 *  carries the header and each document socket that carries the parameter. An earlier page sends
 *  neither. */
function watchCapability(context: BrowserContext): string[] {
  const named: string[] = [];
  context.on("request", (request) => {
    if (request.headers()[DISPATCH_WEB_CAPABILITIES_HEADER.toLowerCase()] !== undefined) {
      named.push(`${request.method()} ${new URL(request.url()).pathname}`);
    }
  });
  context.on("page", (page) =>
    page.on("websocket", (socket) => {
      const url = new URL(socket.url());
      if (url.searchParams.has(WEB_CAPABILITIES_PARAM)) named.push(`socket ${url.pathname}`);
    })
  );
  return named;
}

/** The earlier-page precondition for `page` of build B, whose context `named` watches: the row is
 *  UNKNOWN unless the page runs build B's entry chunk and nothing it sent named the capability. */
async function expectEarlierPage(page: Page, named: readonly string[]): Promise<void> {
  const entry = entryChunkOf(webDistOf("b"));
  // The page has loaded by now (openWritable waited for its editor), so its entry script's src is
  // settled and one instant's read of it is the page's build.
  const loaded = await page
    .locator('head > script[type="module"][src^="/assets/"]')
    .getAttribute("src");
  skipFor(
    loaded !== entry
      ? `UNKNOWN: the earlier-page precondition does not hold: the page runs ${loaded}, not build B's entry chunk ${entry}`
      : named.length > 0
        ? `UNKNOWN: the earlier-page precondition does not hold: the page named the document-delete capability: ${named.join(", ")}`
        : undefined
  );
}

/** Opens `document` in a new tab of `context` and waits until it is connected and writable. */
async function openWritable(context: BrowserContext, document: SavedEditDocument): Promise<Page> {
  const page = await context.newPage();
  await page.goto(document.path);
  await expect(documentEditor(page)).toContainText(document.shows);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
  return page;
}

async function setHandshake(mode: "eager" | "passthrough"): Promise<void> {
  const answer = await fetch(new URL(`/_proxy/handshake/${mode}`, baseUrl), { method: "POST" });
  expect(answer.status, `the proxy's ${mode} handshake`).toBe(204);
}

async function refusedUpgrades(): Promise<RefusedUpgradeRecord[]> {
  return (await (
    await fetch(new URL("/_proxy/refused-upgrades", baseUrl))
  ).json()) as RefusedUpgradeRecord[];
}

/** The status and code of each upgrade of `id`'s document socket the upstream refused, as the
 *  passthrough proxy handed it to the page: `409 EARLIER_PAGE_REFUSED`, say. */
async function refusedDocumentUpgrades(id: string): Promise<string[]> {
  return (await refusedUpgrades())
    .filter((refused) => refused.path.startsWith(`/ws/doc/${id}?`))
    .map((refused) => `${refused.status} ${refused.body.split(":")[0]}`);
}

/** An edit batch (`POST /api/v1/artifacts/{id}/edits`) that adds `text` after the text every
 *  saved-edit document holds, made at the count of deletes `count`, or naming none, as a page of
 *  a build before the count writes it. */
function editBatch(text: string, count: number | undefined): Record<string, unknown> {
  return {
    ops: [{ find: savedEditText, op: "replace", with: `${savedEditText} ${text}` }],
    summary: "A queued edit",
    ...(count === undefined ? {} : { delete_count: count }),
  };
}

/** Puts one write in the write store of the tab `page` opens next, as the tab's store keeps one a
 *  reload interrupted: `POST path` with `body`, pressed now by alice and still out, so the store
 *  takes it up at the tab's load and makes it through the page's own client, under its key and
 *  with every header that page sends, trying again until Dispatch answers it. Every build from
 *  legion-envoy-v36.7.0 on keeps a write in this one format (version 1 of
 *  `web/src/features/writes/write-storage.ts`, of the plain kind `write`), and no page of any of
 *  them makes a document edit from a control, so the row seeds it. It is seeded once: from then on
 *  the tab's store owns the record. Answers the write's key. */
async function seedQueuedWrite(
  page: Page,
  path: string,
  body: Record<string, unknown>
): Promise<string> {
  const key = randomUUID();
  const entry = {
    carried: "POST",
    detail: null,
    issue: null,
    key,
    keyed: true,
    kind: "write",
    label: "A queued edit",
    login: "alice",
    made: "saved",
    presentation: "indicator",
    pressedAt: Date.now(),
    request: { body, method: "POST", path },
    sent: true,
    state: { status: "sending" },
    target: null,
    version: 1,
  };
  await page.addInitScript(
    ({ entry, key }) => {
      if (window !== window.top) return;
      const seeded = `dispatch-e2e-seeded:${key}`;
      if (window.sessionStorage.getItem(seeded) !== null) return;
      window.sessionStorage.setItem(seeded, "1");
      window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(entry));
    },
    { entry, key }
  );
  return key;
}

/** The write the tab's store keeps under `key`, as it kept it, or undefined where it keeps none. */
async function keptWriteOf(
  page: Page,
  key: string
): Promise<
  { readonly state: { readonly status: string; readonly refusal?: unknown } } | undefined
> {
  // Every caller reads the store only after the server's answer to the write it keeps, which the
  // row has already seen, so one instant's read is the settled entry.
  const kept = (await tabEntries(page, `dispatch.write:${key}`))[`dispatch.write:${key}`];
  return kept === undefined ? undefined : JSON.parse(kept);
}

/** Each answer `answers` lists, as `status code`. */
function answered(answers: readonly { status: number; code?: string }[]): string[] {
  return answers.map(({ code, status }) => `${status} ${code ?? "(no code)"}`);
}

// SLOW(>=2s): a page of B loads, types and queues an edit while offline, B stops, the document is
// deleted (and restored), and the page comes back once its text read is stale, 30 s after its load.
async function returningTab(browser: Browser, restored: boolean): Promise<void> {
  skipFor(noEarlierPageOfB);
  const [document] = await savedEditDocuments(
    restored ? "A tab that returns after a restore" : "A tab that returns to a deleted document",
    ["Returning notes"]
  );
  if (document === undefined) throw new Error("one document");
  const editsPath = `/api/v1/artifacts/${document.id}/edits`;
  const textPath = `/api/v1/artifacts/${document.id}/text`;
  const queued = { a: `Queued by A ${randomUUID()}`, b: `Queued by B ${randomUUID()}` };
  const typed = { a: "Typed on A offline.", b: "Typed on B offline." };
  const contexts: Record<"a" | "b", BrowserContext | undefined> = { a: undefined, b: undefined };
  try {
    // B's tab, against B's server: it types and queues an edit while Dispatch cannot hear it.
    contexts.b = await splitContext(browser, "b", "b");
    const named = watchCapability(contexts.b);
    const older = await contexts.b.newPage();
    const olderEdits = watchAnswers(older, "POST", editsPath);
    const olderReads = watchAnswers(older, "GET", textPath);
    const olderDown = await outage(older, `**${editsPath}`, "POST");
    await seedQueuedWrite(older, editsPath, editBatch(queued.b, undefined));
    const olderTransport = await documentTransport(older);
    await older.goto(document.path);
    await expect(documentEditor(older)).toContainText(document.shows);
    await expectEarlierPage(older, named);
    await expect(connectedDot(older)).toHaveText("connected");
    const loadedAt = Date.now();
    olderTransport.hold();
    await olderTransport.sever();
    const olderRows = await typedRows(older, document.id, typed.b);

    // A page of A, at count 0 too, the restore's other case: its queued edit names count 0.
    let newer: { page: Page; key: string; release: () => Promise<number> } | undefined;
    let newerRows: StoredEditRow[] = [];
    let newerDown: { end: () => void } | undefined;
    let newerEdits: KeyedAnswer[] = [];
    if (restored) {
      contexts.a = await splitContext(browser, "a", "a");
      const page = await contexts.a.newPage();
      newerEdits = watchAnswers(page, "POST", editsPath);
      newerDown = await outage(page, `**${editsPath}`, "POST");
      const key = await seedQueuedWrite(page, editsPath, editBatch(queued.a, 0));
      const transport = await documentTransport(page);
      await page.goto(document.path);
      await expect(documentEditor(page)).toContainText(document.shows);
      await expect(connectedDot(page)).toHaveText("connected");
      transport.hold();
      await transport.sever();
      newerRows = await typedRows(page, document.id, typed.a);
      newer = { key, page, release: transport.release };
    }
    expect(named, "what B's tab sent that named the capability").toEqual([]);

    await contexts.b.setOffline(true);
    await contexts.a?.setOffline(true);
    await stopProcess("b");
    await deleteDocument({ process: "a" }, document.id);
    if (restored) await restoreDocument({ process: "a" }, document.id);
    await setHandshake("passthrough");
    // The text read is fresh for 30 s (`staleTime`): only a read after that is the page's own
    // read on its return, which the deleted-document case judges.
    await older.waitForTimeout(Math.max(0, loadedAt + 31_000 - Date.now()));
    const returnedAt = Date.now();
    olderDown.end();
    await contexts.b.setOffline(false);
    const heldSockets = await olderTransport.release();
    await older.evaluate(() => {
      window.document.dispatchEvent(new Event("visibilitychange"));
      window.dispatchEvent(new Event("focus"));
    });

    if (restored) {
      // Playwright opened each held reconnect to the page before any server answered it, so its
      // refusal reached the page as an open socket that closed. Only a reconnect the page made
      // after the release meets the refusal as production's failed handshake. The deleted-document
      // case judges no socket: the check asks nothing of it there, and a page of these builds makes
      // no reconnect after its held one, so its one refusal would be the held socket's.
      await expect
        .poll(
          async () =>
            (await refusedDocumentUpgrades(document.id)).filter(
              (refused) => refused === "409 EARLIER_PAGE_REFUSED"
            ).length,
          {
            message: `${builds.b}'s socket upgrade, refused as a failed handshake`,
            timeout: 60_000,
          }
        )
        .toBeGreaterThan(heldSockets);
    }
    // The page's own read of the text once it came back online: its open editor reads it again on
    // the focus above. A page of these builds reads a document's text by its id only from an open
    // editor once its lists no longer name the document.
    await expect
      .poll(() => answered(olderReads).length, {
        message: `${builds.b}'s reads of the text after it came back online`,
        timeout: 30_000,
      })
      .toBeGreaterThan(1);
    await rowsStay(older, document.id, olderRows, "the saved rows stay");
    const editRefusal = restored ? "409 EARLIER_PAGE_REFUSED" : "410 ARTIFACT_DELETED";
    await expect
      .poll(() => answered(olderEdits), {
        message: `${builds.b}'s queued edit, once it came back`,
        timeout: 60_000,
      })
      .toContain(editRefusal);
    if (!restored) {
      expect(
        answered(olderReads).slice(1),
        `${builds.b}'s page on its return: its open editor's text read gets 410 ARTIFACT_DELETED`
      ).toContain("410 ARTIFACT_DELETED");
    }

    if (newer !== undefined && contexts.a !== undefined && newerDown !== undefined) {
      newerDown.end();
      await contexts.a.setOffline(false);
      await newer.release();
      await expect
        .poll(() => answered(newerEdits), {
          message: `${builds.a}'s queued edit made at count 0`,
          timeout: 60_000,
        })
        .toContain("409 DOCUMENT_DELETED_SINCE_READ");
      const kept = await keptWriteOf(newer.page, newer.key);
      expect(kept?.state, `${builds.a}'s write store keeps the refused edit`).toMatchObject({
        refusal: { code: "DOCUMENT_DELETED_SINCE_READ", kind: "api", status: 409 },
        status: "refused",
      });
      await rowsStay(newer.page, document.id, newerRows, `the rows ${builds.a}'s tab saved`);
    }

    const stored = await storedText(document.id);
    const version = await newestVersionMarkdown(document.id);
    for (const text of [typed.b, queued.b, typed.a, queued.a]) {
      expect(stored, `doc_updates after the tabs came back holds "${text}"`).not.toContain(text);
      expect(version, `the newest version holds "${text}"`).not.toContain(text);
    }
    console.log(
      `safe delete: returning tab (${restored ? "restored" : "deleted"}): ${JSON.stringify({
        newerEdits: answered(newerEdits),
        olderEdits: answered(olderEdits),
        olderReads: answered(olderReads),
        refused: await refusedDocumentUpgrades(document.id),
        returnedAt,
      })}`
    );
  } finally {
    await restoreProcesses();
    await contexts.a?.close();
    await contexts.b?.close();
  }
}

/** Types `text` into `page` once its document socket is cut, and answers the rows the browser's
 *  store saved of it, one for each character at least. */
async function typedRows(page: Page, id: string, text: string): Promise<StoredEditRow[]> {
  const before = new Set((await storedRows(page, id)).map(rowName));
  const typed = async () => (await storedRows(page, id)).filter((row) => !before.has(rowName(row)));
  await typeAtEnd(page, text);
  await expect
    .poll(async () => (await typed()).length, {
      message: "the store holds a row of the tab's for each character typed",
    })
    .toBeGreaterThanOrEqual(text.length);
  return typed();
}

test(`safe delete: flag and capability: returning tab: a page of ${builds.b} that comes back after a delete and a restore is refused its socket and its queued edit 409 EARLIER_PAGE_REFUSED and keeps its saved rows, and a page of ${builds.a} is refused its count-0 edit DOCUMENT_DELETED_SINCE_READ and keeps it`, async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await returningTab(browser, true);
});

test(`safe delete: flag and capability: deleted on return: a page of ${builds.b} that comes back to a deleted document reads 410 ARTIFACT_DELETED, is refused its queued edit and keeps its saved rows`, async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await returningTab(browser, false);
});

test(`safe delete: flag and capability: count 0: what a page of ${builds.b} types into a document never deleted is stored`, async ({
  browser,
}) => {
  test.setTimeout(120_000);
  skipFor(noEarlierPageOfB);
  skipFor(
    (await pageWritable("b", "a"))
      ? undefined
      : `UNKNOWN: ${builds.a}'s server admits ${builds.b}'s page read-only, so it writes nothing`
  );
  const [document] = await savedEditDocuments("A document never deleted", ["Count zero notes"]);
  if (document === undefined) throw new Error("one document");
  const context = await splitContext(browser, "b", "a");
  const named = watchCapability(context);
  try {
    const page = await openWritable(context, document);
    await expectEarlierPage(page, named);
    const typed = `Typed at count 0 ${randomUUID().slice(0, 8)}`;
    await typeAtEnd(page, typed);
    await expect
      .poll(() => storedText(document.id), {
        message: `doc_updates holds what ${builds.b}'s page typed`,
        timeout: 30_000,
      })
      .toContain(typed);
    await expectEarlierPage(page, named);
  } finally {
    await context.close();
  }
});

test(`safe delete: flag and capability: other callers: a page of ${builds.a} and a request with no page build store what they write to a restored document at count 1, and are refused DOCUMENT_DELETED_SINCE_READ at count 0`, async ({
  browser,
}) => {
  test.setTimeout(120_000);
  // Beside the first-rollout build this tree's server admits every page read-only, its own
  // included (pageWritable), so its page's edit at count 1 is not judged there and the row ends
  // UNKNOWN once it has judged the rest. The queued edit and the request are HTTP writes, which
  // the server judges without reading the fleet, so they are judged beside every build.
  const writable = await pageWritable("a", "a");
  const [document] = await savedEditDocuments("A restored document", ["Restored notes"]);
  if (document === undefined) throw new Error("one document");
  const editsPath = `/api/v1/artifacts/${document.id}/edits`;
  await deleteDocument({ process: "a" }, document.id);
  await restoreDocument({ process: "a" }, document.id);
  const written = {
    pageAt0: `Page at count 0 ${randomUUID()}`,
    pageAt1: `Page at count 1 ${randomUUID().slice(0, 8)}`,
    requestAt0: `Request at count 0 ${randomUUID()}`,
    requestAt1: `Request at count 1 ${randomUUID()}`,
  };
  const context = await splitContext(browser, "a", "a");
  try {
    const page = await context.newPage();
    const pageEdits = watchAnswers(page, "POST", editsPath);
    const held = await outage(page, `**${editsPath}`, "POST");
    const key = await seedQueuedWrite(page, editsPath, editBatch(written.pageAt0, 0));
    await page.goto(document.path);
    await expect(documentEditor(page)).toContainText(document.shows);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", String(writable));
    if (writable) {
      await typeAtEnd(page, written.pageAt1);
      await expect
        .poll(() => storedText(document.id), {
          message: `doc_updates holds what ${builds.a}'s page typed at count 1`,
          timeout: 30_000,
        })
        .toContain(written.pageAt1);
    }
    held.end();
    await expect
      .poll(() => answered(pageEdits), {
        message: `${builds.a}'s queued edit made at count 0`,
        timeout: 60_000,
      })
      .toContain("409 DOCUMENT_DELETED_SINCE_READ");
    expect((await keptWriteOf(page, key))?.state.status, "the page keeps its refused edit").toBe(
      "refused"
    );

    // A request that names no page build, as alice: the same edit batch at each count.
    const asAlice = {
      ...(await userHeaders("alice", "a")),
      ...pinnedTo("a"),
      "Content-Type": "application/json",
    };
    const requested: string[] = [];
    for (const [text, count] of [
      [written.requestAt1, 1],
      [written.requestAt0, 0],
    ] as const) {
      const answer = await fetch(new URL(editsPath, baseUrl), {
        body: JSON.stringify(editBatch(text, count)),
        headers: asAlice,
        method: "POST",
      });
      const body = (await answer.json().catch(() => ({}))) as { readonly code?: string };
      requested.push(answered([{ code: body.code, status: answer.status }])[0] ?? "");
    }
    expect(requested, "the request with no page build at count 1, then at count 0").toEqual([
      "200 (no code)",
      "409 DOCUMENT_DELETED_SINCE_READ",
    ]);
    const stored = await storedText(document.id);
    expect(stored, "doc_updates holds the request's edit at count 1").toContain(written.requestAt1);
    expect(stored, "doc_updates holds the page's edit at count 0").not.toContain(written.pageAt0);
    expect(stored, "doc_updates holds the request's edit at count 0").not.toContain(
      written.requestAt0
    );
    skipFor(
      writable
        ? undefined
        : `UNKNOWN: ${builds.a}'s server admits its own page read-only beside ${builds.b}, so the page's edit at count 1 is not judged`
    );
  } finally {
    await context.close();
  }
});

// This build's own page in front of an event a later build appended, as a revert puts it: an
// event of a type no build knows, appended by the events test hook and pinned. Each region that
// draws the issue's events draws a line that names the type, and nothing throws.
test("safe delete: unknown event type: a page of this tree's build draws an event of a type no build knows as a readable line naming the type in Pins, History and Activity, with no TypeError", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const onA = { process: "a" } as const;
  await createProject({ key: "XU", name: "Cross build events" }, onA);
  const issue = await createIssue(
    { project: "XU", spec: "# Events\n\nThe spec.\n", title: "An event of a type no build knows" },
    onA
  );
  const type = "safe_delete.unknown_type_probe";
  const eventId = await appendIssueEvent(issue.key, type, { note: "Appended by the test hook." });
  const state = (await getMyState("alice"))[issue.key];
  await putIssueState(
    issue.key,
    { dismissed: [`pinned_items:event:${eventId}`], seq: (state?.seq ?? 0) + 1 },
    { login: "alice", process: "a" }
  );
  const typeErrors: string[] = [];
  const watchErrors = (page: Page) => {
    page.on("pageerror", (error) => {
      if (/TypeError/u.test(`${error.name} ${error.message}`)) typeErrors.push(error.message);
    });
    page.on("console", (message) => {
      if (message.type() === "error" && /TypeError/u.test(message.text())) {
        typeErrors.push(message.text());
      }
    });
  };
  const named = (region: Locator) => region.getByText(type, { exact: false });

  const today = await splitContext(browser, "a", "a");
  try {
    const page = await today.newPage();
    watchErrors(page);
    await page.goto(`/issues/${issue.key}/activity`);
    const activity = page.getByRole("list", { name: "Issue activity" });
    await expect(activity.or(failedRegion(page)).first()).toBeVisible();
    await expect(named(activity), "a readable line that names the type, in Activity").toBeVisible();
    await page.getByRole("tab", { exact: true, name: "Pinned" }).click();
    const pin = page
      .locator("article")
      .filter({ has: page.getByRole("button", { name: "Unpin" }) })
      .filter({ hasText: type });
    await expect(pin, "a readable line that names the type, in the margin's Pinned").toBeVisible();
    await expect(failedRegion(page), "today's issue page").toHaveCount(0);
  } finally {
    await today.close();
  }

  const outline = await splitContext(browser, "a", "a");
  try {
    await withIssuePage(outline, "alice");
    const page = await outline.newPage();
    watchErrors(page);
    await page.goto(`/issues/${issue.key}/activity`);
    const history = page.getByRole("list", { name: "Issue activity" });
    await expect(history.or(failedRegion(page)).first()).toBeVisible();
    await expect(named(history), "a readable line that names the type, in History").toBeVisible();
    await expect(
      named(page.locator(`[data-pin="event:${eventId}"]`)),
      "a readable line that names the type, in the Pinned panel"
    ).toBeVisible();
    await expect(failedRegion(page), "the new issue page").toHaveCount(0);
  } finally {
    await outline.close();
  }
  expect(typeErrors, "TypeErrors the pages raised").toEqual([]);
});

/** What a typist typed: when each press started, the text of every press in order, and the
 *  longest run of that text the page's editor showed. */
interface Typed {
  readonly pressed: readonly number[];
  readonly text: string;
  readonly shown: number;
}

/** A typist on `page`: one character each `everyMs`, into a new paragraph at the document's end,
 *  with when each press started, and the longest run of what it typed the page's editor showed,
 *  read every 50 ms: the characters that reached the page's document. */
function typeSteadily(page: Page, everyMs: number): { stop(): Promise<Typed> } {
  const letters = "abcdefghijklmnopqrstuvwxyz";
  const pressed: number[] = [];
  let shown = 0;
  let typing = true;
  const typedText = () =>
    Array.from({ length: pressed.length }, (_, at) => letters[at % letters.length]).join("");
  const presses = (async () => {
    pressed.push(Date.now());
    await typeAtEnd(page, "a");
    while (typing) {
      // The typist's pace: one character each everyMs, so the delete and the restore each land
      // between two presses of a page that is typing.
      await sleep(everyMs);
      const at = Date.now();
      await page.keyboard.press(letters[pressed.length % letters.length] ?? "a");
      pressed.push(at);
    }
  })();
  const reads = (async () => {
    while (typing) {
      // One instant's text is what this read means: it raises the longest run the editor has
      // shown so far, and a later read can only raise it again.
      const last = await documentEditor(page)
        .locator("p")
        .last()
        .textContent({ timeout: 500 })
        .catch(() => null);
      if (last !== null && last.length > shown && typedText().startsWith(last)) shown = last.length;
      // The editor's text is read every 50 ms, often enough to see each run it shows between
      // two presses of the typist.
      await sleep(50);
    }
  })();
  return {
    async stop() {
      typing = false;
      await Promise.all([presses, reads]);
      return { pressed: [...pressed], shown, text: typedText() };
    },
  };
}

/** The longest line of `text` that `typed` starts with: how much of what was typed it holds. */
function typedRun(text: string, typed: string): number {
  return Math.max(
    0,
    ...text
      .split("\n")
      .filter((line) => typed.startsWith(line))
      .map((line) => line.length)
  );
}

/** What makes a page read its lists again: the browser goes offline and back online, and the tab
 *  is shown and focused again. */
async function onlineAndFocused(page: Page): Promise<void> {
  await page.context().setOffline(true);
  // The browser stays offline for half a second, long enough for the page to handle the offline
  // event before the online one that makes it read its lists again.
  await page.waitForTimeout(500);
  await page.context().setOffline(false);
  await page.evaluate(() => {
    document.dispatchEvent(new Event("visibilitychange"));
    window.dispatchEvent(new Event("focus"));
  });
}

// SLOW(>=2s): a page of B types for over a minute: each of the delete and the restore waits until
// the page's lists are stale (30 s), so the events that follow it make the page read them again.
test(`safe delete: earlier page keeps its rows: a page of ${builds.b} typing through a delete and a restore gets no 4409 or 4410, keeps each character its document took in a saved row or doc_updates, and doc_updates holds nothing it typed after the delete`, async ({
  browser,
}) => {
  test.setTimeout(300_000);
  skipFor(noEarlierPageOfB);
  skipFor(
    (await pageWritable("b", "a"))
      ? undefined
      : `UNKNOWN: ${builds.a}'s server admits ${builds.b}'s page read-only, so it types nothing`
  );
  const [document] = await savedEditDocuments("An earlier page typing through a delete", [
    "Typed notes",
  ]);
  if (document === undefined) throw new Error("one document");
  const issueKey = document.path.split("/")[2] ?? "";
  // The reads that give a page of these builds an issue's documents: the issue and its artifacts.
  const listRead = new RegExp(`^/api/v[12]/issues/${issueKey}(/artifacts)?(\\?|$)`, "u");
  const context = await splitContext(browser, "b", "a");
  const named = watchCapability(context);
  let typist: { stop(): Promise<Typed> } | undefined;
  try {
    const page = await openWritable(context, document);
    await expectEarlierPage(page, named);
    // When the page sent each read of its documents: a read is fresh for 30 s (`staleTime`), and
    // the events make the page read again only a list that is stale by then.
    const listReadsAt: number[] = [Date.now()];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() === "GET" && listRead.test(`${url.pathname}${url.search}`)) {
        listReadsAt.push(Date.now());
      }
    });
    const listsStale = async () => {
      for (let wait = 1; wait > 0; wait = (listReadsAt.at(-1) ?? 0) + 31_000 - Date.now()) {
        // Waits until the newest read of the page's lists is older than its 30 s staleTime, so
        // the events that follow make the page read them again.
        await page.waitForTimeout(Math.max(1, wait));
      }
    };
    // The close codes the server sent the page's document sockets, as the proxy relayed them.
    const documentCloses = async () =>
      (await socketsProxied())
        .filter((socket) => socket.path.startsWith(`/ws/doc/${document.id}?`))
        .flatMap((socket) => (socket.closed === undefined ? [] : [socket.closed.code]));
    typist = typeSteadily(page, 10);
    const readsAfter: string[][] = [];
    // Runs `change` once the page's lists are stale, then, once a read the change itself made the
    // page send is stale too, the events, and answers when `change` was answered. UNKNOWN where
    // the page read no document list after the events.
    const meet = async (change: () => Promise<void>, what: string): Promise<number> => {
      await listsStale();
      await change();
      const changedAt = Date.now();
      // What the change sends the page's sockets arrives within these 2 s on this stack, so a
      // 4409 or 4410 close it caused is seen by the check below.
      await page.waitForTimeout(2_000);
      expect(
        (await documentCloses()).filter((code) => code === 4409 || code === 4410),
        "no 4409 and no 4410 close"
      ).toEqual([]);
      await listsStale();
      const mark = (await proxiedRequests()).length;
      const eventsAt = Date.now();
      await onlineAndFocused(page);
      // Reads the page's own list reads every 250 ms for up to 45 s: a read is a request the page
      // sends on its own, which no web-first assertion on the page can see.
      for (const end = Date.now() + 45_000; Date.now() < end; await sleep(250)) {
        if ((listReadsAt.at(-1) ?? 0) >= eventsAt) break;
      }
      readsAfter.push(
        (await proxiedRequests())
          .slice(mark)
          .filter((read) => read.method === "GET")
          .map((read) => read.path)
      );
      skipFor(
        (listReadsAt.at(-1) ?? 0) >= eventsAt
          ? undefined
          : `UNKNOWN: ${builds.b}'s page read no document list after the events that followed the ${what}`
      );
      return changedAt;
    };
    const deletedAt = await meet(() => deleteDocument({ process: "a" }, document.id), "delete");
    await meet(() => restoreDocument({ process: "a" }, document.id), "restore");
    // The page types on for 3 s after the restore, so what it typed after the restore reaches a
    // saved row or doc_updates before the typist stops.
    await page.waitForTimeout(3_000);
    const typed = await typist.stop();
    typist = undefined;
    await expectEarlierPage(page, named);

    const closes = await documentCloses();
    const rows = await storedRows(page, document.id);
    const { doc: stored } = await readStored(document.id);
    const kept = new Y.Doc();
    let storedRun = 0;
    let keptRun = 0;
    try {
      storedRun = typedRun(documentText(stored), typed.text);
      Y.applyUpdate(kept, Y.encodeStateAsUpdate(stored));
      for (const row of rows) Y.applyUpdate(kept, new Uint8Array(row.update));
      keptRun = typedRun(documentText(kept), typed.text);
    } finally {
      stored.destroy();
      kept.destroy();
    }
    const beforeDelete = typed.pressed.filter((at) => at < deletedAt).length;
    const record = {
      beforeDelete,
      closes,
      keptRun,
      pressed: typed.pressed.length,
      readsAfter,
      rows: rows.length,
      shown: typed.shown,
      storedRun,
      typedAfterTheDeleteAndSaved: Math.max(0, keptRun - beforeDelete),
    };
    console.log(`safe delete: earlier page keeps its rows: ${JSON.stringify(record)}`);
    test.info().annotations.push({ description: JSON.stringify(record), type: "what it typed" });
    expect(
      closes.filter((code) => code === 4409 || code === 4410),
      "no 4409 and no 4410 close"
    ).toEqual([]);
    expect(
      keptRun,
      "each character that reached the page's document is in a saved row or in doc_updates"
    ).toBeGreaterThanOrEqual(typed.shown);
    skipFor(
      keptRun > beforeDelete
        ? undefined
        : `UNKNOWN: ${builds.b}'s page kept nothing it typed after the delete, so what doc_updates holds of it judges nothing`
    );
    expect(
      storedRun,
      "doc_updates holds nothing that the page typed after the delete"
    ).toBeLessThanOrEqual(beforeDelete);

    // The same tab reloaded into this tree's page lists the rows as kept work.
    await pinContext(context, "a", "a");
    await page.reload();
    const line = page.getByRole("link", { name: "Unsent edits that could not be sent" });
    await expect(line).toBeVisible({ timeout: 30_000 });
    await line.click();
    const panel = keptEditsPanel(page);
    await expect(
      panel.getByRole("heading", { name: "Saved before this document's last delete" })
    ).toBeVisible();
    await expect(panel.getByTestId("kept-edit").first()).toBeVisible();
  } finally {
    await typist?.stop().catch(() => undefined);
    await context.close();
  }
});
