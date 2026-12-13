/** @stack real a page one build of Dispatch served talks to the other build's server, two processes
 *  behind the round-robin proxy. Each direction reads back its comment, answer and document edit;
 *  Delivery receives a snapshot or no live frames after the historical page's backend refusal. */
import { execFileSync, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import {
  LIVE_SOCKET_WEB_BUILD_PARAM,
  NO_ROUTE_MESSAGE_PREFIX,
  NO_ROUTE_RETRY_DELAYS_MS,
} from "@legion/contracts";
import type { TestInfo } from "@playwright/test";

import type { BlockSchema, LiveClientFrame, LiveServerFrame } from "../web/src/api/types";
import { schemaCreatable } from "../web/src/features/doc/schema-creatable";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  e2eAgentToken,
  editComment,
  getAsk,
  getComment,
  getIssueArtifactText,
  getIssueEvents,
  listComments,
  rotateLiveSockets,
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
import {
  type BaselineControl,
  baselineControlScenario,
  buildHtmlFlowHost,
  type ControlObservation,
  controlledEmptyCompositionScenario,
  dependencyHistoryScenario,
  FlowEvidence,
  type FlowSnapshot,
  flowEditorSnapshot,
  flowFixtures,
  HTML_FLOW_MAIN,
  type HtmlFlowArtifactBinding,
  heldEditor,
  interactionScenario,
  mountHtmlFlowHost,
  type NativeCycleStates,
  type NativeDeleteToEmptyStates,
  nativeCycle,
  nativeCycles,
  nativeDeleteToEmptyScenario,
  nativePaste,
  observeEditor,
  occurrences,
  type PriorityObservation,
  permissionScenarios,
  preparePage,
  priorityScenario,
  produceNativeHistoryState,
  readHtmlFlowReleaseBinding,
  reopenDocumentScenario,
  saveScenarios,
  selectHTML,
  sinkFollowingItem,
  sources,
  storedDocument,
  withoutBlockIds,
} from "./html-flow-scenarios";
import {
  answerTo,
  dropFirstAnswer,
  holdFirstRequest,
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
import {
  connect,
  isLiveSocketUrl,
  type LiveSocketHandshakes,
  watchLiveSocketHandshakes,
  watchLiveSockets,
} from "./live-socket-watch";
import { pauseClock } from "./page-clock";
import { startProcess, stopProcess } from "./process-control";
import { sql } from "./psql";
import { refuseLabelSave } from "./refused-label-write";
import type { ProxiedRequest, ProxiedSocket } from "./round-robin-proxy";
import {
  liveWindowSeconds,
  resetDatabase,
  restoreRetiredBuilds,
  retireTheStoppedBuild,
} from "./seed";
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
import { type Dist, distCommit, pairVerdict, readDist } from "./two-builds-pair";
import { signIn } from "./users";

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
    if (new URL(socket.url()).pathname !== "/ws/live") return;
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

/** The page's live sockets as the round-robin proxy relayed them since the row began, in the order
 *  they opened, each with the process it opened on. */
async function liveSocketsProxied(): Promise<ProxiedSocket[]> {
  const sockets = (await (
    await fetch(new URL("/_proxy/sockets", baseUrl))
  ).json()) as ProxiedSocket[];
  return sockets.filter((socket) => new URL(socket.path, baseUrl).pathname === "/ws/live");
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

interface HtmlFlowRuntimeIdentity
  extends Pick<
    HtmlFlowArtifactBinding,
    "commit" | "binarySha256" | "indexSha256" | "assetsSha256"
  > {
  server: { commit: string };
  browserCommit?: string;
  entry: string;
  binary: string;
  files: Record<string, string>;
}

async function htmlFlowBuildIdentities(info: TestInfo) {
  const result: Partial<Record<DispatchProcess, HtmlFlowRuntimeIdentity>> = {};
  const frozenBinaryA = process.env.DISPATCH_E2E_SERVER_BIN;
  expect(
    frozenBinaryA,
    "the prepared run must name A's frozen binary so its digest is recorded"
  ).toBeTruthy();
  const sourceHead = execFileSync("git", ["rev-parse", "HEAD"], {
    cwd: envoyDir,
    encoding: "utf8",
  }).trim();
  for (const process of dispatchProcesses) {
    const dist = readDist(webDistOf(process));
    const response = await fetch(new URL("/healthz", baseUrl), { headers: pinnedTo(process) });
    expect(response.status).toBe(200);
    const health = (await response.json()) as { commit: string };
    if (process === "a")
      expect(health.commit, "A is the prepared build of this exact required source head").toBe(
        sourceHead
      );
    const binary = process === "b" ? binaryB : resolve(envoyDir, frozenBinaryA!);
    expect(binary).toBeDefined();
    expect(
      health.commit === null ? false : assetsContain(webDistOf(process), health.commit),
      "the browser assets must carry their server's recorded source commit"
    ).toBe(true);
    const assets = createHash("sha256");
    for (const [path, digest] of [...dist.files].sort(([left], [right]) =>
      left < right ? -1 : left > right ? 1 : 0
    ))
      assets.update(`${path}\0${digest}\0`);
    result[process] = {
      commit: health.commit,
      server: health,
      browserCommit: distCommit(webDistOf(process)),
      entry: dist.entry,
      indexSha256: dist.indexSha256,
      assetsSha256: assets.digest("hex"),
      files: Object.fromEntries(dist.files),
      binary: binary!,
      binarySha256: createHash("sha256").update(readFileSync(binary!)).digest("hex"),
    };
    expect(health.commit, "the frozen server binary must identify its actual commit").toMatch(
      /^[0-9a-f]{40}$/
    );
  }
  await info.attach("HTML flow build identities", {
    body: JSON.stringify(result, null, 2),
    contentType: "application/json",
  });
  return result as Record<DispatchProcess, HtmlFlowRuntimeIdentity>;
}

async function htmlFlowDocument(
  process: DispatchProcess,
  title: string,
  history: "local" | "shared"
) {
  if (history === "shared") {
    const made = await createProjectDocument("HM", { name: title }, { process });
    return {
      artifact: made.artifact.id,
      path: `/projects/HM/documents/${made.artifact.slug}`,
      history,
    };
  }
  const made = await createIssue({ project: "HM", title }, { process });
  return { artifact: made.primary_artifact_id, path: `/issues/${made.key}/spec`, history };
}

async function htmlFlowRouting(
  page: Page,
  pageProcess: DispatchProcess,
  server: DispatchProcess,
  evidence: FlowEvidence
): Promise<void> {
  expect(
    await page.locator('head > script[type="module"][src^="/assets/"]').getAttribute("src")
  ).toBe(entryChunkOf(webDistOf(pageProcess)));
  const requests = await proxiedRequests();
  const assets = requests.filter((request) => request.path.startsWith("/assets/"));
  expect(assets.length).toBeGreaterThan(0);
  expect(assets.filter((request) => request.upstream !== pageProcess)).toEqual([]);
  const api = requests.filter((request) => request.path.startsWith("/api/"));
  expect(api.length).toBeGreaterThan(0);
  expect(api.filter((request) => request.upstream !== server)).toEqual([]);
  const sockets = (await (
    await fetch(new URL("/_proxy/sockets", baseUrl))
  ).json()) as ProxiedSocket[];
  const documentSockets = sockets.filter((socket) => socket.path.startsWith("/ws/doc/"));
  expect(documentSockets.length).toBeGreaterThan(0);
  expect(documentSockets.filter((socket) => socket.upstream !== server)).toEqual([]);
  evidence.add("actual page API and room routing", { requests, sockets, pageProcess, server });
}

// SLOW(>=2s): all four actual released-browser/server pairings, a native older-tab edit kept open, real room saves, history and fresh navigation.
test("old and new builds keep ordinary flow paragraphs through a rolling save", async ({
  browser,
}, info) => {
  const binding = readHtmlFlowReleaseBinding();
  const unavailable =
    binaryB === undefined
      ? "No released predecessor: DISPATCH_E2E_BINARY_B is unset; same-source B is not predecessor proof."
      : firstRolloutCommit !== undefined
        ? "The ancient first-rollout exercise is selected; it is not this repair's released-predecessor proof."
        : process.env.DISPATCH_E2E_HTML_FLOW_MAIN_COMMIT
          ? "B is selected as the immutable-main control; that separate run is not released-predecessor proof."
          : binding === undefined
            ? "No pre-execution B_native binding was supplied: an actual released producer-compatible predecessor is not selected, so this row proves no pairing."
            : undefined;
  test.skip(unavailable !== undefined, unavailable);
  test.setTimeout(240_000);
  expect(
    process.env.DISPATCH_E2E_WEB_DIST_B,
    "a released run must supply its actual web artifacts"
  ).toBeTruthy();
  const identities = await htmlFlowBuildIdentities(info);
  const previous = distCommit(webDistOf("b"));
  expect(previous).toMatch(/^[0-9a-f]{40}$/);
  expect(identities.b.server.commit).toBe(previous);
  const releaseTags = execFileSync("git", ["tag", "--points-at", previous ?? ""], {
    encoding: "utf8",
    cwd: envoyDir,
  })
    .trim()
    .split("\n");
  expect(
    releaseTags.some((tag) => /^legion-envoy-v/.test(tag)),
    "B must be an actual released predecessor, not another build of main"
  ).toBe(true);
  const approved = binding!;
  for (const commit of [
    approved.nativePrerequisiteMerge,
    approved.uiRepairCommit,
    approved.repair.commit,
    approved.predecessor.commit,
  ])
    expect(commit).toMatch(/^[0-9a-f]{40}$/);
  expect(approved.predecessor.releaseTag).toMatch(/^legion-envoy-v/);
  expect(releaseTags).toContain(approved.predecessor.releaseTag);
  for (const [target, expected] of [
    ["a", approved.repair],
    ["b", approved.predecessor],
  ] as const) {
    const observed = identities[target];
    expect(Number.isInteger(expected.rendererVersion) && expected.rendererVersion > 0).toBe(true);
    expect(Number.isInteger(expected.displayTreeVersion) && expected.displayTreeVersion > 0).toBe(
      true
    );
    expect({
      commit: observed.commit,
      binarySha256: observed.binarySha256,
      indexSha256: observed.indexSha256,
      assetsSha256: observed.assetsSha256,
    }).toEqual({
      commit: expected.commit,
      binarySha256: expected.binarySha256,
      indexSha256: expected.indexSha256,
      assetsSha256: expected.assetsSha256,
    });
    expect(
      spawnSync(
        "git",
        ["merge-base", "--is-ancestor", approved.nativePrerequisiteMerge, observed.commit],
        { cwd: envoyDir }
      ).status,
      `${target} contains the approved native producer merge`
    ).toBe(0);
  }
  expect(
    spawnSync(
      "git",
      ["merge-base", "--is-ancestor", approved.uiRepairCommit, identities.a.commit],
      { cwd: envoyDir }
    ).status
  ).toBe(0);
  expect(
    spawnSync(
      "git",
      ["merge-base", "--is-ancestor", approved.uiRepairCommit, identities.b.commit],
      { cwd: envoyDir }
    ).status,
    "released B_native must not contain this UI repair"
  ).toBe(1);
  const selectedRelease = execFileSync(
    "bash",
    [join(envoyDir, "scripts/build-dispatch-build.sh"), "--previous-release", "--resolve"],
    { cwd: envoyDir, encoding: "utf8", timeout: 30_000 }
  ).trim();
  expect(
    previous,
    "B_native is the actual latest released predecessor at the tested repair head"
  ).toBe(selectedRelease);
  await info.attach("approved pre-execution B_native binding", {
    body: JSON.stringify(approved, null, 2),
    contentType: "application/json",
  });
  await createProject({ key: "HF", name: "HTML flow rolling save" }, { process: "b" });
  const issue = await createIssue(
    { project: "HF", title: "Ordinary released structure" },
    { process: "b" }
  );
  const path = `/issues/${issue.key}/spec`;
  const artifact = (await getIssueArtifactText(issue.key, "spec", { process: "b" })).markdown;
  expect(artifact).toBe("");
  const old = await splitContext(browser, "b", "b");
  const oldPage = await old.newPage();
  const oldEvidence = new FlowEvidence(oldPage, info, "released-old-open-tab");
  const oldTransport = await documentTransport(oldPage);
  try {
    await preparePage(oldPage);
    await oldPage.goto(path);
    const oldEditor = documentEditor(oldPage);
    await heldEditor(oldEditor);
    await observeEditor(oldEditor);
    await nativePaste(oldPage, oldEditor, sources.holders);
    await expect(oldEditor).toContainText("first ordered holder");
    await expect
      .poll(async () => (await getIssueArtifactText(issue.key, "spec", { process: "a" })).markdown)
      .toContain("first ordered holder");
    oldTransport.hold();
    await oldTransport.sever();
    const plain = oldEditor.locator("p").filter({ hasText: /^Between ordered lists\.$/ });
    await plain.click();
    await oldPage.keyboard.press("End");
    await oldPage.keyboard.type(" unkept");
    expect(
      (await getIssueArtifactText(issue.key, "spec", { process: "a" })).markdown
    ).not.toContain("unkept");
    await oldEvidence.capture(oldEditor, "older tab keeps unsent input during all pairings");
    for (const pageProcess of dispatchProcesses)
      for (const server of dispatchProcesses) {
        const context = await splitContext(browser, pageProcess, server);
        const page = await context.newPage();
        const evidence = new FlowEvidence(page, info, `released-${pageProcess}-${server}`);
        try {
          expect((await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" })).status).toBe(
            204
          );
          await preparePage(page);
          await page.goto(path);
          const editor = documentEditor(page);
          await heldEditor(editor);
          await expect(editor).toContainText("first ordered holder");
          await expect(editor).toHaveAttribute("contenteditable", "true");
          await expect(page.locator('.dispatch-doc[data-read-only="true"]')).toHaveCount(0);
          await htmlFlowRouting(page, pageProcess, server, evidence);
          const start = await evidence.capture(editor, "actual predecessor-produced structure");
          await selectHTML(editor, "<!--\nequal value\n-->");
          await page.keyboard.press("ArrowRight");
          await page.keyboard.press("ArrowLeft");
          expect((await flowEditorSnapshot(editor)).from).toBe(
            (await flowEditorSnapshot(editor)).to
          );
          await page.keyboard.press("ControlOrMeta+b");
          await page.keyboard.type("Zed");
          const typed = await evidence.capture(editor, "rolling marked edit");
          expect(JSON.stringify(typed.doc)).toContain("Zed");
          expect(JSON.stringify(typed.doc)).toContain('"type":"strong"');
          if (pageProcess === "a") expect(occurrences(typed.doc)[0]?.only).toBe(true);
          await page.keyboard.press("ControlOrMeta+z");
          expect(withoutBlockIds((await flowEditorSnapshot(editor)).doc)).toEqual(
            withoutBlockIds(start.doc)
          );
          await page.keyboard.press("ControlOrMeta+Shift+z");
          await expect
            .poll(
              async () =>
                (
                  await getIssueArtifactText(issue.key, "spec", {
                    process: server === "a" ? "b" : "a",
                  })
                ).markdown
            )
            .toContain("Zed");
          evidence.add("both servers' actual saved text", {
            a: await getIssueArtifactText(issue.key, "spec", { process: "a" }),
            b: await getIssueArtifactText(issue.key, "spec", { process: "b" }),
          });
          await page.keyboard.press("ControlOrMeta+z");
          await selectHTML(editor, "<!--\nequal value\n-->");
          const cdp = await page.context().newCDPSession(page);
          try {
            await cdp.send("Input.imeSetComposition", {
              text: "Native",
              selectionStart: 6,
              selectionEnd: 6,
            });
            evidence.add("rolling native composition", await flowEditorSnapshot(editor));
            await cdp.send("Input.insertText", { text: "Native" });
          } finally {
            await cdp.detach();
          }
          await page.keyboard.press("ControlOrMeta+z");
          await page.reload();
          await heldEditor(editor);
          await expect(editor).toContainText("first ordered holder");
          await expect(editor).not.toContainText("unkept");
          await expect(editor).toHaveAttribute("contenteditable", "true");
        } finally {
          await evidence.finish();
          await context.close();
        }
      }
    await selectHTML(oldEditor, "<!--\nequal value\n-->");
    await oldPage.keyboard.press("Backspace");
    const joined = await oldEvidence.capture(oldEditor, "older tab joins words and HTML");
    expect(occurrences(joined.doc)[0]?.only).toBe(false);
    await oldPage.keyboard.press("ControlOrMeta+z");
    await oldEvidence.capture(oldEditor, "older tab Undo join");
    await expect(oldEditor).toContainText("unkept");
    await oldTransport.release();
    await expect(connectedDot(oldPage)).toHaveText("connected");
    for (const process of dispatchProcesses) {
      await expect
        .poll(async () => (await getIssueArtifactText(issue.key, "spec", { process })).markdown)
        .toContain("unkept");
    }
    await oldEvidence.capture(oldEditor, "older tab pending input merged and saved after release");
  } finally {
    await oldEvidence.finish();
    await old.close();
  }
});

// SLOW(>=2s): an immutable-main artifact and the repair run identical native producers, all priority interleavings, and B's real durable state reopened through A.
test("immutable main and repair preserve flow-prefix interaction baselines", async ({
  browser,
}, info) => {
  const main = process.env.DISPATCH_E2E_HTML_FLOW_MAIN_COMMIT;
  const unavailable =
    main === undefined || main === ""
      ? "DISPATCH_E2E_HTML_FLOW_MAIN_COMMIT is absent; no immutable-main control is selected and this skip proves no baseline."
      : undefined;
  test.skip(unavailable !== undefined, unavailable);
  test.setTimeout(1_200_000);
  expect(main, "main control must be the full recorded immutable commit, not a moving branch").toBe(
    HTML_FLOW_MAIN
  );
  expect(
    firstRolloutCommit,
    "immutable main and first-rollout are different artifact inputs"
  ).toBeUndefined();
  expect(binaryB, "the main control needs its own actual server binary").toBeDefined();
  expect(
    process.env.DISPATCH_E2E_WEB_DIST_B,
    "the main control needs its own actual web dist"
  ).toBeTruthy();
  expect(readFileSync(resolve(dirname(binaryB!), "COMMIT"), "utf8").trim()).toBe(main);
  expect(distCommit(webDistOf("b"))).toBe(main);
  const identity = await htmlFlowBuildIdentities(info);
  expect(identity.b.server.commit).toBe(main);
  const interaction = new Map<DispatchProcess, FlowSnapshot[]>();
  const controls: Record<BaselineControl, Partial<Record<DispatchProcess, ControlObservation>>> = {
    single: {},
    inlineReaders: {},
    unknownHTML: {},
    whitespaceHTML: {},
  };
  const priorityControls = new Map<string, Partial<Record<DispatchProcess, PriorityObservation>>>();
  const nativeControls = new Map<string, NativeCycleStates>();
  const deletionControls = new Map<string, NativeDeleteToEmptyStates>();
  for (const process of ["b", "a"] as const) {
    const context = await splitContext(browser, process, process);
    try {
      await createProject({ key: "HM", name: "HTML immutable main" }, { process });
      const issue = await createIssue(
        { project: "HM", title: `Native baseline ${process}` },
        { process }
      );
      const page = await context.newPage();
      const evidence = new FlowEvidence(page, info, `immutable-native-${process}`);
      try {
        expect((await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" })).status).toBe(
          204
        );
        await preparePage(page);
        await page.clock.install();
        await page.goto(`/issues/${issue.key}/spec`);
        const editor = documentEditor(page);
        await heldEditor(editor);
        await pauseClock(page);
        await observeEditor(editor);
        interaction.set(
          process,
          await interactionScenario(page, editor, evidence, process === "a")
        );
        await htmlFlowRouting(page, process, process, evidence);
      } finally {
        await evidence.finish();
        await page.close();
        // A page's held clock is its context's; the next page must load with timers running.
        await context.clock.resume();
      }
      for (const source of ["single", "inlineReaders", "unknownHTML", "whitespaceHTML"] as const) {
        const issue = await createIssue(
          { project: "HM", title: `Baseline ${process} ${source}` },
          { process }
        );
        const page = await context.newPage();
        const evidence = new FlowEvidence(page, info, `immutable-control-${process}-${source}`);
        try {
          await preparePage(page);
          await page.clock.install();
          await page.goto(`/issues/${issue.key}/spec`);
          const editor = documentEditor(page);
          await heldEditor(editor);
          await pauseClock(page);
          controls[source][process] = await baselineControlScenario(page, editor, source, evidence);
        } finally {
          await evidence.finish();
          await page.close();
          // A page's held clock is its context's; the next page must load with timers running.
          await context.clock.resume();
        }
      }
      for (const history of ["local", "shared"] as const) {
        const document = await htmlFlowDocument(
          process,
          `History dependency ${process} ${history}`,
          history
        );
        const historyPage = await context.newPage();
        const peerPage = await context.newPage();
        const historyEvidence = new FlowEvidence(
          historyPage,
          info,
          `immutable-dependency-${process}-${history}`
        );
        try {
          historyEvidence.add("actual history surface", document);
          for (const page of [historyPage, peerPage]) await preparePage(page);
          await historyPage.clock.install();
          for (const page of [historyPage, peerPage]) await page.goto(document.path);
          await heldEditor(documentEditor(historyPage));
          await heldEditor(documentEditor(peerPage));
          await pauseClock(historyPage);
          await observeEditor(documentEditor(historyPage));
          await dependencyHistoryScenario(
            historyPage,
            documentEditor(historyPage),
            peerPage,
            documentEditor(peerPage),
            historyEvidence,
            process === "a"
          );
        } finally {
          await historyEvidence.finish();
          await peerPage.close();
          await historyPage.close();
          // Both pages are gone, so resuming cannot spend the next scenario's held timers.
          await context.clock.resume();
        }
      }
      for (const history of ["local", "shared"] as const)
        for (const fixture of flowFixtures) {
          for (const cycle of nativeCycles(fixture)) {
            const document = await htmlFlowDocument(
              process,
              `Composition ${process} ${history} ${fixture.key} ${cycle.ending} ${cycle.peerTiming}`,
              history
            );
            const page = await context.newPage();
            // The second client has a context of its own: a page's clock is its context's, and
            // one opened beside the paused composing page would stall after its first read.
            const peerContext = await splitContext(browser, process, process);
            const peerPage = await peerContext.newPage();
            const evidence = new FlowEvidence(
              page,
              info,
              `immutable-compose-${process}-${history}-${fixture.key}-${cycle.ending}-${cycle.peerTiming}`
            );
            try {
              await preparePage(page);
              await page.clock.install();
              await page.goto(document.path);
              const editor = documentEditor(page);
              await heldEditor(editor);
              await pauseClock(page);
              await produceNativeHistoryState(page, editor, fixture);
              await preparePage(peerPage);
              await peerPage.goto(document.path);
              await heldEditor(documentEditor(peerPage));
              await observeEditor(editor);
              const key = `${history}-${fixture.key}-${cycle.ending}-${cycle.peerTiming}`;
              const observed = await nativeCycle(
                page,
                editor,
                fixture,
                document.artifact,
                cycle,
                evidence,
                process === "a",
                { page: peerPage, editor: documentEditor(peerPage) },
                nativeControls.get(key)
              );
              if (process === "b") nativeControls.set(key, observed);
            } finally {
              await evidence.finish();
              await peerContext.close();
              await page.close();
              // A page's held clock is its context's; the next page must load with timers running.
              await context.clock.resume();
            }
          }
        }
      for (const history of ["local", "shared"] as const) {
        const fixture = flowFixtures[1];
        const document = await htmlFlowDocument(
          process,
          `Native keyboard deletion ${process} ${history}`,
          history
        );
        const page = await context.newPage();
        const peerContext = await splitContext(browser, process, process);
        const peerPage = await peerContext.newPage();
        const evidence = new FlowEvidence(page, info, `immutable-delete-${process}-${history}`);
        try {
          await preparePage(page);
          await page.clock.install();
          await page.goto(document.path);
          const editor = documentEditor(page);
          await heldEditor(editor);
          await pauseClock(page);
          await observeEditor(editor);
          await produceNativeHistoryState(page, editor, fixture);
          await preparePage(peerPage);
          await peerPage.goto(document.path);
          const peerEditor = documentEditor(peerPage);
          await heldEditor(peerEditor);
          await expect(peerEditor).toContainText(fixture.html.split("\n")[1] ?? "");
          const observed = await nativeDeleteToEmptyScenario(
            page,
            editor,
            fixture,
            document.artifact,
            evidence,
            process === "a",
            { page: peerPage, editor: peerEditor },
            deletionControls.get(history)
          );
          if (process === "b") deletionControls.set(history, observed);
        } finally {
          await evidence.finish();
          await peerContext.close();
          await page.close();
          // Resuming after both pages close cannot advance the next row's held timers.
          await context.clock.resume();
        }
      }
      for (const scenario of saveScenarios) {
        await resetDatabase();
        const page = await context.newPage();
        const evidence = new FlowEvidence(
          page,
          info,
          `immutable-priority-${process}-${scenario.name}`
        );
        try {
          const observed = await priorityScenario(
            page,
            scenario,
            evidence,
            process === "a",
            process
          );
          const pair = priorityControls.get(scenario.name) ?? {};
          pair[process] = observed;
          priorityControls.set(scenario.name, pair);
        } finally {
          await evidence.finish();
          await page.close();
          // A page's held clock is its context's; the next page must load with timers running.
          await context.clock.resume();
        }
      }
    } finally {
      await context.close();
    }
  }
  for (const scenario of saveScenarios) {
    const pair = priorityControls.get(scenario.name);
    expect(pair?.a, `repair ran ${scenario.name}`).toBeDefined();
    expect(pair?.b, `immutable main ran ${scenario.name}`).toBeDefined();
    expect(
      pair?.a?.beforeArrival,
      `${scenario.name}: pre-arrival write outcomes retain main's order`
    ).toEqual(pair?.b?.beforeArrival);
  }
  for (const source of ["single", "inlineReaders", "unknownHTML", "whitespaceHTML"] as const) {
    const old = controls[source].b;
    const current = controls[source].a;
    expect(old, `immutable main ran ${source}`).toBeDefined();
    expect(current, `repair ran ${source}`).toBeDefined();
    expect(current?.loaded.markdown, `${source} live writer bytes`).toBe(old?.loaded.markdown);
    expect(current?.writer, `${source} headless writer bytes`).toBe(old?.writer);
    expect(current?.strict, `${source} actual canonical reading or refusal`).toEqual(old?.strict);
    expect(
      current?.edited.map((state) => state.markdown),
      `${source} native edit bytes`
    ).toEqual(old?.edited.map((state) => state.markdown));
    expect(
      current?.edited.map((state) => withoutBlockIds(state.doc)),
      `${source} native edit structure`
    ).toEqual(old?.edited.map((state) => withoutBlockIds(state.doc)));
  }
  const oldStates = interaction.get("b");
  const newStates = interaction.get("a");
  expect(oldStates?.length).toBe(newStates?.length);
  for (let index = 0; index < (oldStates?.length ?? 0) - 1; index++) {
    expect(withoutBlockIds(newStates![index]!.doc), `main parity action ${index}`).toEqual(
      withoutBlockIds(oldStates![index]!.doc)
    );
    expect(newStates![index]!.from).toBe(oldStates![index]!.from);
    expect(newStates![index]!.to).toBe(oldStates![index]!.to);
    expect(newStates![index]!.marks).toEqual(oldStates![index]!.marks);
  }
  await createProject({ key: "HM", name: "HTML immutable main" }, { process: "b" });
  const persisted = await createIssue(
    { project: "HM", title: "Main persisted intact flow paragraph" },
    { process: "b" }
  );
  const producer = await splitContext(browser, "b", "b");
  const producerPage = await producer.newPage();
  const producerEvidence = new FlowEvidence(producerPage, info, "immutable-durable-producer");
  let id: string;
  let durable: Awaited<ReturnType<typeof storedDocument>> | undefined;
  try {
    await preparePage(producerPage);
    await producerPage.goto(`/issues/${persisted.key}/spec`);
    const editor = documentEditor(producerPage);
    await heldEditor(editor);
    await nativePaste(producerPage, editor, sources.minimal);
    const details = await producerPage.request.get(`/api/v1/issues/${persisted.key}`);
    id = ((await details.json()) as { primary_artifact_id: string }).primary_artifact_id;
    expect(id).toEqual(expect.any(String));
    durable = await storedDocument(
      producerPage,
      id,
      producerEvidence,
      "B genuine editor persisted intact HTML"
    );
    producerEvidence.add("actual source-state producer", {
      browser: "b",
      api: "b",
      commit: main,
      artifact: id,
      source: "html-flow-minimal-item.md",
      durable,
    });
  } finally {
    await producerEvidence.finish();
    await producer.close();
  }
  if (durable === undefined)
    throw new Error("the B source producer did not record its actual durable result");
  await stopProcess("b");
  const producerStoppedAt = Date.now();
  try {
    const repair = await splitContext(browser, "a", "a");
    const repairPage = await repair.newPage();
    const repairEvidence = new FlowEvidence(repairPage, info, "immutable-durable-repaired");
    repairEvidence.add("historical producer control, not B_native coexistence", {
      oldProducerCommit: main,
      producerStoppedAt,
      oldProcessDrainedAndExited: true,
      repairBrowserAndServer: "a",
      requirement: "no old resident room writer remains when the repair opens",
    });
    try {
      await reopenDocumentScenario(
        repairPage,
        id!,
        `/issues/${persisted.key}/spec`,
        flowFixtures[4],
        repairEvidence,
        durable
      );
    } finally {
      await repairEvidence.finish();
      await repair.close();
    }
  } finally {
    await startProcess("b");
  }
  for (const process of ["b", "a"] as const)
    for (const history of ["local", "shared"] as const) {
      const document = await htmlFlowDocument(
        process,
        `Supplementary controlled empty activity ${process} ${history}`,
        history
      );
      const context = await splitContext(browser, process, process);
      const page = await context.newPage();
      const evidence = new FlowEvidence(page, info, `controlled-empty-${process}-${history}`);
      try {
        await preparePage(page);
        await page.clock.install();
        await page.goto(document.path);
        const editor = documentEditor(page);
        await heldEditor(editor);
        await pauseClock(page);
        await observeEditor(editor);
        await controlledEmptyCompositionScenario(page, editor, document.artifact, evidence);
      } finally {
        await evidence.finish();
        await context.close();
      }
    }
});

// SLOW(>=2s): supplemental instrumented component source control comparing recorded-main and repair PriorityDescription public canWrite transitions, kept separate from untouched shipped artifacts.
test("instrumented component control compares main and repair public canWrite transitions", async ({
  browser,
}, info) => {
  const mainSource = process.env.DISPATCH_E2E_HTML_FLOW_MAIN_SOURCE;
  const unavailable =
    mainSource === undefined || mainSource === ""
      ? "DISPATCH_E2E_HTML_FLOW_MAIN_SOURCE is absent; no recorded-main component source checkout is supplied and this skip proves no component baseline."
      : undefined;
  test.skip(unavailable !== undefined, unavailable);
  test.setTimeout(600_000);
  const mainBundle = buildHtmlFlowHost(info, "instrumented-main-host", mainSource!, HTML_FLOW_MAIN);
  const repairBundle = buildHtmlFlowHost(info, "instrumented-repair-host");
  await info.attach("instrumented component control digests", {
    body: JSON.stringify(
      {
        kind: "INSTRUMENTED component source control (not untouched shipped main/released B)",
        main: {
          sourceCommit: mainBundle.sourceCommit,
          hostSha256: mainBundle.hostSha256,
          bundleSha256: mainBundle.bundleSha256,
        },
        repair: {
          sourceCommit: repairBundle.sourceCommit,
          hostSha256: repairBundle.hostSha256,
          bundleSha256: repairBundle.bundleSha256,
        },
      },
      null,
      2
    ),
    contentType: "application/json",
  });
  for (const [label, bundle, repaired] of [
    ["main", mainBundle, false],
    ["repair", repairBundle, true],
  ] as const) {
    const context = await splitContext(browser, "a", "a");
    try {
      for (const scenario of permissionScenarios) {
        await resetDatabase();
        const page = await context.newPage();
        const evidence = new FlowEvidence(page, info, `instrumented-${label}-${scenario.name}`);
        try {
          await priorityScenario(page, scenario, evidence, repaired, "a", {
            open: (target, id) => mountHtmlFlowHost(target, bundle, id, evidence),
          });
        } finally {
          await evidence.finish();
          await page.close();
          // A page's held clock is its context's; the next page must load with timers running.
          await context.clock.resume();
        }
      }
    } finally {
      await context.close();
    }
  }
});
