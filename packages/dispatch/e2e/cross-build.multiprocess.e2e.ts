/** @stack real a page one build of Dispatch served talks to the other build's server, two processes
 *  behind the round-robin proxy, and each direction's comment, answer, document edit and Delivery
 *  socket is read back from the other build */
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import {
  DISPATCH_AS_OF_HEADER,
  LIVE_SOCKET_WEB_BUILD_PARAM,
  NO_ROUTE_RETRY_DELAYS_MS,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
} from "@legion/contracts";
import type { BlockSchema, LiveClientFrame, LiveServerFrame } from "../web/src/api/types";
import { schemaCreatable } from "../web/src/features/doc/schema-creatable";
import { HISTORY_EXCLUDED_TYPES } from "../web/src/features/issue-page/history-excluded-types";
import { ANSWER_LINES, CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createProject,
  e2eAgentToken,
  fetchResponse,
  getAsk,
  getIssueArtifactText,
  getIssueEvents,
  listComments,
  refusalOf,
  rotateLiveSockets,
} from "./api";
import { seedDeliveryFixture } from "./delivery-seed";
import { connectedDot, documentEditor, typeAtEnd } from "./editor";
import { dispatchSignIn, fakeBrokerDecisions, seedDispatchSignIn } from "./fake-broker-helpers";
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
import { gotoIssue, openDetails } from "./issue-page";
import { historyEntries, historyPanel } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import {
  answerTo,
  keptEntry,
  keptWrites,
  keyedWrite,
  pendingWrites,
  tabEntries,
  watchAnswers,
  watchWrites,
} from "./keyed-writes";
import { connect, isLiveSocketUrl, watchLiveSockets } from "./live-socket-watch";
import { startProcess, stopProcess } from "./process-control";
import { sql } from "./psql";
import { refuseLabelSave } from "./refused-label-write";
import type { ProxiedRequest, ProxiedSocket } from "./round-robin-proxy";
import { liveWindowSeconds, restoreRetiredBuilds, retireTheStoppedBuild } from "./seed";
import { navigateInApp } from "./sends";
import { type Browser, type BrowserContext, expect, type Page, test, type WebSocket } from "./test";
import { pairVerdict, readDist } from "./two-builds-pair";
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
 * (`pageWritable`) - and opens the Delivery page, whose live socket subscribes to the timeline and
 * is answered a snapshot. Every selector is one both builds' own browser suites use. Each
 * direction then reads the entry chunk its page loaded and holds it to the one that build's own
 * `index.html` names (`entryChunkOf`), so a direction whose server is the previous release but
 * whose page this tree served is a failure here rather than a row that passes unnoticed.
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

/** Sends the API requests of `context` to `target` from now on, as a load balancer does once the
 *  build that refused a request is not the one that answers the next. Its page stays where it
 *  was served. */
async function pinApiTo(context: BrowserContext, target: DispatchProcess): Promise<void> {
  await context.addCookies([{ name: apiPinCookie, url: baseUrl, value: target }]);
}

/** What Dispatch B answers a read of alice's, status, code and, for a `400 QUERY_KEY_UNKNOWN`, the
 *  query key it refuses, before the page of the row asks: the row branches on it, so it keeps
 *  passing once B is a release that has what this change adds. A read written nothing. */
async function answerOfB(path: string) {
  const answer = await fetchResponse(path, "GET", undefined, { process: "b" });
  return refusalOf(answer.status, await answer.text());
}

/** What the seed of the first-rollout direction wrote, and what the page must leave as it is, read
 *  through A: the bodies of the issue's comments, the answers of its ask and its document's
 *  text. */
async function writtenThroughA(issueKey: string, askId: string) {
  const on = { process: "a" } as const;
  const [ask, comments, spec] = await Promise.all([
    getAsk(askId, on),
    listComments(issueKey, undefined, on),
    getIssueArtifactText(issueKey, "spec", on),
  ]);
  return {
    answers: (ask.thread.answers ?? []).length,
    comments: comments.map((comment) => comment.body),
    spec: spec.markdown,
  };
}

/** The methods a request writes with: every request a page sends is one of these or a read. */
const writeMethods = ["POST", "PUT", "PATCH", "DELETE"];

/**
 * The first-rollout run's direction in which this build's page uses B's server. B is
 * `legion-envoy-v30.20.2`, which serves no `/api/v2`, so a page that calls `/api/v2` alone cannot
 * render on it, and the owner chose that this direction asserts what matters there instead
 * (dispatch://INFRA-2946/ask/062b1c76-a86a-4ca3-b791-d1d5b2c308fe): the page shows its
 * not-offered state and writes nothing through that server. The seed goes through A, since B
 * answers no `/api/v2` call of the driver, and both processes share the database.
 */
async function showsNotOfferedOnTheFirstRolloutServer(browser: Browser): Promise<void> {
  const on = { process: "a" } as const;
  await createProject({ key: "XB", name: "Cross build" }, on);
  const issue = await createIssue(
    {
      project: "XB",
      spec: "# Cross build\n\nWritten before the page opens.\n",
      title: "Two builds",
    },
    on
  );
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { ...on, actor: seedAgent, as: "agent" }
  );
  await createComment(issue.key, { body: "A comment written with the seed." }, on);
  const seeded = await writtenThroughA(issue.key, ask.id);
  expect(seeded.comments, "the seed's comment").toEqual(["A comment written with the seed."]);

  const context = await splitContext(browser, "a", "b");
  try {
    const page = await context.newPage();
    // What B answers each `/api/v2` call of the page: it serves none, so every answer is a 404.
    const answers: { path: string; status: number }[] = [];
    page.on("response", (answer) => {
      const { pathname } = new URL(answer.url());
      if (pathname.startsWith("/api/v2/"))
        answers.push({ path: pathname, status: answer.status() });
    });
    await page.goto(`/issues/${issue.key}`);

    // The client asks again after each wait of `NO_ROUTE_RETRY_DELAYS_MS` before it gives up,
    // and the page then says that a new release is in progress, not that the issue is missing.
    const notOffered = page
      .getByRole("alert")
      .filter({ hasText: NO_ROUTE_ROLLING_RELEASE_MESSAGE });
    await expect(notOffered).toBeVisible({ timeout: 60_000 });
    await expect(
      page.getByRole("heading", { level: 1, name: "Couldn't load this issue" })
    ).toBeVisible();
    await expect(page.getByRole("heading", { name: "Issue not found" })).toHaveCount(0);
    const loaded = await page
      .locator('head > script[type="module"][src^="/assets/"]')
      .getAttribute("src");
    expect(loaded, `the page was served by ${builds.a}`).toBe(entryChunkOf(webDistOf("a")));

    // No control of the page takes text or answers, comments, posts or uploads: the issue's
    // composer, its ask's Answer and its document's editor are not drawn.
    await expect(page.getByRole("textbox")).toHaveCount(0);
    await expect(page.locator('[contenteditable="true"]')).toHaveCount(0);
    await expect(page.getByRole("form", { name: "Comment composer" })).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: /^(Answer|Comment|Post|Send|Upload)\b/ })
    ).toHaveCount(0);
    await expect(documentEditor(page)).toHaveCount(0);

    const issueReads = answers.filter((answer) => answer.path === `/api/v2/issues/${issue.key}`);
    expect(
      issueReads.length,
      "the page read the issue once and again after each wait before it gave up"
    ).toBeGreaterThanOrEqual(NO_ROUTE_RETRY_DELAYS_MS.length + 1);
    expect(answers.filter((answer) => answer.status !== 404)).toEqual([]);

    // No write of the page reached B. The proxy sends a `/_test/` call to both processes, so
    // those are the row's own, not the page's, and are left out.
    const requests = (await (
      await fetch(new URL("/_proxy/requests", baseUrl))
    ).json()) as ProxiedRequest[];
    const toB = requests.filter((request) => request.upstream === "b");
    expect(
      toB.filter((request) => request.path.startsWith(`/api/v2/issues/${issue.key}`)).length,
      "the page's reads reached B"
    ).toBeGreaterThan(0);
    expect(
      toB.filter(
        (request) => writeMethods.includes(request.method) && !request.path.includes("/_test/")
      )
    ).toEqual([]);
  } finally {
    await context.close();
  }

  // And through A, the database holds nothing the page wrote after the seed.
  expect(await writtenThroughA(issue.key, ask.id)).toEqual(seeded);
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
  // The first-rollout run's B serves no `/api/v2`: this direction has a body of its own.
  const notOffered = firstRolloutCommit !== undefined && pageProcess === "a";
  test(
    notOffered
      ? `a page of ${builds[pageProcess]} shows its not-offered state against the server of ${builds[server]} and writes nothing there`
      : `a page of ${builds[pageProcess]} works against the server of ${builds[server]}`,
    async ({ browser }) => {
      test.setTimeout(120_000);
      // The first-rollout run holds B to its commit and to a registry that reads version 0 while B
      // is live, and pageWritable below reads the same registry.
      await holdToTheFirstRollout();
      if (notOffered) {
        await showsNotOfferedOnTheFirstRolloutServer(browser);
        return;
      }
      const on = { process: server };
      // The driver reads each build through that build's own `/api/v2`. The first-rollout build
      // serves none, so where it is the page's own build the reads go through A, the server this
      // page wrote to, which shares B's database.
      const ownReader = firstRolloutCommit === undefined ? pageProcess : server;
      const readers = firstRolloutCommit === undefined ? [server, pageProcess] : [server];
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
      try {
        const page = await context.newPage();
        const live = watchLiveSocket(page);

        // The project's issue list, and the issue from it. Each build's list renders exactly one
        // link carrying `data-issue-link` per issue, and that is what this names: a list row of a
        // build before #2988 is itself that link, and the table of a build from #2988 on gives it
        // the title cell beside a second link holding the key alone, which a name read of the key
        // would match as well.
        await page.goto("/projects/XB/issues");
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
            (await listComments(issue.key, undefined, { process: ownReader })).map(
              (written) => written.body
            )
          )
          .toContain(comment);

        // The ask, answered in place, which the other build's server reads as answered.
        const card = page
          .getByRole("region", { name: "Conversation" })
          .getByTestId(`ask-${ask.id}`);
        await card.getByRole("radio", { name: "Ship" }).check();
        await card.getByRole("button", { exact: true, name: "Answer" }).click();
        await expect(
          card.getByRole("list", { name: "Options" }).locator('li[data-selected="true"]')
        ).toContainText("Ship");
        await expect
          .poll(
            async () => ((await getAsk(ask.id, { process: ownReader })).thread.answers ?? []).length
          )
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
        for (const reader of readers) {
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

        // The Delivery page on the fixture's day: the page's live socket subscribes to the timeline
        // view, and the other build's server answers that subscription with a snapshot.
        await page.goto(`/delivery?${deliveryWindow}`);
        await expect(page.getByRole("heading", { name: "Delivery timeline" })).toBeVisible();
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

        // The split held: every asset came from the page's process, and the document and live
        // sockets went to the other. Read before the other build's context opens a page of its own.
        const assets = (await proxiedRequests()).filter((request) =>
          request.path.startsWith("/assets/")
        );
        expect(assets.length).toBeGreaterThan(0);
        expect(assets.filter((request) => request.upstream !== pageProcess)).toEqual([]);
        const sockets = (await (
          await fetch(new URL("/_proxy/sockets", baseUrl))
        ).json()) as ProxiedSocket[];
        for (const path of ["/ws/doc/", "/ws/live"]) {
          const opened = sockets.filter((socket) => socket.path.startsWith(path));
          expect(opened.length, `a ${path} socket opened`).toBeGreaterThan(0);
          expect(opened.filter((socket) => socket.upstream !== server)).toEqual([]);
        }

        // And the page this whole row ran on is that process's own build's: the entry chunk the
        // document it loaded names is the one `index.html` of that build names. Nothing above can
        // tell one build's page from the other's - a page of this tree drives every row here
        // against the previous build's server just as B's own page does - so this is what holds
        // B's page to B's binary, which is read from the `web/` beside that binary and not from
        // the `DISPATCH_E2E_WEB_DIST_B` the harness was handed: a run that served B this tree's
        // page while running the previous release's server fails here, as a dropped default for
        // that variable in packages/dispatch/package.json made it do. Where there is no previous
        // build, B serves this tree's own dist, since a run that names B another dist without its
        // binary is refused before any row: the assertion then says the page came from the process
        // it was pinned to and nothing about a second build.
        const loaded = await page
          .locator('head > script[type="module"][src^="/assets/"]')
          .getAttribute("src");
        expect(loaded, `the page was served by ${builds[pageProcess]}`).toBe(
          entryChunkOf(webDistOf(pageProcess))
        );

        // The document, in a context of the other build's page against this page's own server: the
        // edit where this page could make one, and the text it opened with where it could not.
        // In the first-rollout run that is this build's page against B's server, which serves no
        // `/api/v2` and draws no document: the direction above that pairs them
        // (`showsNotOfferedOnTheFirstRolloutServer`) holds it.
        if (firstRolloutCommit === undefined) {
          const otherBuild = await splitContext(browser, server, pageProcess);
          try {
            const reading = await otherBuild.newPage();
            await reading.goto(`/issues/${issue.key}/spec`);
            await expect(documentEditor(reading)).toContainText(
              writable ? edit : "Written before the edit."
            );
          } finally {
            await otherBuild.close();
          }
        }
      } finally {
        await context.close();
      }
    }
  );
}

// The rollout window. While the release that ships this
// change rolls out, a page of this build can reach a server of the release before it, which
// serves no member, query key or route that R2 to R5 add, names no instant on a list answer (R6)
// and refuses `as_of` and `after` (R7). The first run's B is that release, and the four rows
// below show this build's page on its server: Details' history, a Dispatch sign-in's approval,
// Threads, and a list of more than one page. Each branches on B's first answer, so it keeps
// passing once the release before this one carries this change: where B serves the key, the
// member, the route or the instant, the row holds the plain path, and the page works on B's server
// with no error. The first-rollout run's B serves no `/api/v2` at all, which that run's own row
// above holds.
const rolloutRowsSkip =
  "the first-rollout run's B serves no /api/v2: its own row holds this build's page there";

// B answers the history's read, which sends `exclude_types`, `400 QUERY_KEY_UNKNOWN`, and the page
// says so with its read error and Retry, the state `issue-page-m.e2e.ts`'s row "the history says
// when the runs fail to read, with a Retry" draws for another read. Pinned to A, Retry reads the
// history.
test("the issue history of this build's page on the server of the previous build shows its read error with Retry, and reads on this build's server", async ({
  browser,
}) => {
  test.skip(firstRolloutCommit !== undefined, rolloutRowsSkip);
  test.setTimeout(120_000);
  const on = { process: "b" } as const;
  await createProject({ key: "XB", name: "Cross build" }, on);
  const issue = await createIssue(
    { project: "XB", spec: "# Cross build\n\nWritten before the read.\n", title: "History on B" },
    on
  );
  const read = await answerOfB(
    `/api/v2/issues/${issue.key}/events?${new URLSearchParams({ exclude_types: HISTORY_EXCLUDED_TYPES, limit: "1" })}`
  );
  const refuses = read.status === 400;
  if (refuses) {
    expect(read, "B's answer to the history's read").toEqual({
      code: "QUERY_KEY_UNKNOWN",
      key: "exclude_types",
      status: 400,
    });
  } else {
    expect(read.status, "B's answer to the history's read").toBe(200);
  }

  const context = await splitContext(browser, "a", "b");
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${issue.key}`);
    await openDetails(page);
    const history = historyPanel(page);
    const failed = history.getByRole("alert").filter({ hasText: ANSWER_LINES.history_unreadable });
    const retry = history.getByRole("button", { exact: true, name: CONTROL_LABELS.retry });
    if (refuses) {
      await expect(failed).toBeVisible();
      await expect(retry).toBeVisible();
      await pinApiTo(context, "a");
      await retry.click();
    }
    await expect(historyEntries(page).filter({ hasText: "created the issue" })).toHaveCount(1);
    await expect(failed).toHaveCount(0);
    await expect(retry).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// A pending Dispatch sign-in in the fake broker, approved from this build's page with the scopes
// the person ticked. Where B drops `scopes` (R2), the broker answers `400 SCOPES_REQUIRED`, the
// page shows the refusal, and Approve stays enabled; a second press, pinned to A, goes under a
// key of its own and the broker records the scopes. Where B serves the member, the first press
// approves it and the broker holds the scopes.
test("approving a Dispatch sign-in from this build's page on the server of the previous build ends in the broker's refusal, and a second press on this build's server approves it with its scopes", async ({
  browser,
}) => {
  test.skip(firstRolloutCommit !== undefined, rolloutRowsSkip);
  test.setTimeout(120_000);
  const asked = ["person", "p0"];
  const decided = (scopes?: readonly string[]) => ({
    approver: "alice",
    code: dispatchSignIn.code,
    ...(scopes === undefined ? {} : { scopes }),
  });
  await seedDispatchSignIn(asked);

  const context = await splitContext(browser, "a", "b");
  try {
    const page = await context.newPage();
    await page.goto("/credentials/machine");
    await page.getByLabel("Code shown on the machine").fill(dispatchSignIn.code);
    await page.getByRole("button", { name: "Look up" }).click();
    await page.getByRole("checkbox", { name: "Set P0" }).check();
    const approve = page.getByRole("button", { exact: true, name: "Approve" });
    const approved = page.getByText("is signed in to Dispatch with Act as you, Set P0.", {
      exact: false,
    });
    const press = async () => {
      const [response] = await Promise.all([
        answerTo(page, "PUT", `/api/v2/credential-requests/${dispatchSignIn.recordId}/state`),
        approve.click(),
      ]);
      const { input, key } = keyedWrite(response.request());
      return { key, sent: input, status: response.status() };
    };

    const first = await press();
    expect(first.sent, "the page's first approval").toEqual({
      code: dispatchSignIn.code,
      scopes: asked,
      state: "approved",
    });
    expect(first.key, "the first press's Idempotency-Key").toBeTruthy();
    if (first.status === 200) {
      await expect(approved).toBeVisible();
      expect(await fakeBrokerDecisions()).toEqual([
        {
          body: decided(asked),
          decision: "approve",
          record_id: dispatchSignIn.recordId,
          status: 200,
        },
      ]);
      return;
    }
    expect(first.status, "B's answer to the first approval").toBe(400);
    await expect(page.getByText("a Dispatch sign-in approval requires scopes")).toBeVisible();
    await expect(approve).toBeEnabled();
    await expect(approved).toHaveCount(0);

    await pinApiTo(context, "a");
    const second = await press();
    expect(second.status, "A's answer to the second approval").toBe(200);
    expect(second.sent, "the page's second approval").toEqual(first.sent);
    expect(second.key, "the second press's Idempotency-Key").toBeTruthy();
    expect(second.key, "the second press's Idempotency-Key").not.toBe(first.key);
    await expect(approved).toBeVisible();
    expect(await fakeBrokerDecisions()).toEqual([
      { body: decided(), decision: "approve", record_id: dispatchSignIn.recordId, status: 400 },
      {
        body: decided(asked),
        decision: "approve",
        record_id: dispatchSignIn.recordId,
        status: 200,
      },
    ]);
  } finally {
    await context.close();
  }
});

// B answers the thread routes `404 NO_ROUTE`, the client asks again as often as it does, and the
// list shows its not-offered state, with no row. Pinned to A, Threads loads the thread.
test("the threads of this build's page on the server of the previous build show the not-offered state, and load on this build's server", async ({
  browser,
}) => {
  test.skip(firstRolloutCommit !== undefined, rolloutRowsSkip);
  test.setTimeout(120_000);
  const on = { process: "b" } as const;
  await createProject({ key: "XB", name: "Cross build" }, on);
  const issue = await createIssue(
    { project: "XB", spec: "# Cross build\n\nWritten before the read.\n", title: "Threads on B" },
    on
  );
  const comment = "A thread written before Threads opens.";
  await createComment(issue.key, { body: comment }, on);
  const route = `/api/v2/issues/${issue.key}/comment-threads`;
  const read = await answerOfB(route);
  const refuses = read.status === 404;
  if (refuses) {
    expect(read, "B's answer to the thread route").toEqual({ code: "NO_ROUTE", status: 404 });
  } else {
    expect(read.status, "B's answer to the thread route").toBe(200);
  }

  const context = await splitContext(browser, "a", "b");
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    const rows = page.locator("[data-thread-list] [data-thread-row]");
    const notOffered = page
      .getByRole("status")
      .filter({ hasText: ANSWER_LINES.threads_older_build });
    await gotoIssue(page, `/issues/${issue.key}/threads`);
    if (refuses) {
      await expect(notOffered).toBeVisible({ timeout: 30_000 });
      await expect(rows).toHaveCount(0);
      const asked = (
        (await (await fetch(new URL("/_proxy/requests", baseUrl))).json()) as ProxiedRequest[]
      ).filter(
        (request) =>
          request.upstream === "b" &&
          request.path.split("?")[0] === route &&
          request.method === "GET"
      );
      expect(asked.length, "the page asked B for the thread route again").toBeGreaterThan(1);
      await pinApiTo(context, "a");
      await gotoIssue(page, `/issues/${issue.key}/threads`);
    }
    await expect(rows).toHaveCount(1);
    await expect(rows.first()).toContainText(comment);
    await expect(notOffered).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// A list of more than one page, read whole by this build's page while a load balancer alternates
// the two builds' servers: the first page of the issue's comments goes to A, which names the
// instant of its read, and each later page to B, the release before this change, which declares
// no `as_of`. B answers a later page at that instant `400 QUERY_KEY_UNKNOWN` naming `as_of`, and
// the page's read takes the whole list again at the present, where B answers a later page by
// offset. The row branches on B's own answer, so it keeps passing once the release before this
// change serves the instant: B then answers the later page at it, and the read goes on at it.
// Either way the page holds each comment once, and as many as the issue has.
test("this build's page reads a list of more than one page across the servers of both builds and holds each row once", async ({
  browser,
}) => {
  test.skip(firstRolloutCommit !== undefined, rolloutRowsSkip);
  test.setTimeout(240_000);
  const on = { process: "a" } as const;
  await createProject({ key: "XB", name: "Cross build" }, on);
  const issue = await createIssue(
    { project: "XB", spec: "# Cross build\n\nWritten before the read.\n", title: "Pages on B" },
    on
  );
  // More comments than one page of the route holds, which the first answer below says.
  const bodies = Array.from(
    { length: 55 },
    (_, n) => `Comment ${String(n + 1).padStart(3, "0")} of a conversation of two pages.`
  );
  for (const body of bodies) {
    await createComment(issue.key, { body }, on);
  }

  // The first page as A answers it: the instant it names, which the page's later pages send to B.
  const route = `/api/v2/issues/${issue.key}/comments`;
  const firstPage = await fetchResponse(route, "GET", undefined, { process: "a" });
  const instant = firstPage.headers.get(DISPATCH_AS_OF_HEADER);
  expect(instant, "the instant A names for the first page").not.toBeNull();
  const { limit, total } = (await firstPage.json()) as { limit: number; total: number };
  expect(total, "the comments the issue holds").toBe(bodies.length);
  expect(total, "a list of more than one page").toBeGreaterThan(limit);

  const later = await answerOfB(
    `${route}?${new URLSearchParams({ as_of: instant ?? "", offset: String(limit) })}`
  );
  const refuses = later.status === 400;
  if (refuses) {
    expect(later, "B's answer to a later page at the instant").toEqual({
      code: "QUERY_KEY_UNKNOWN",
      key: "as_of",
      status: 400,
    });
  } else {
    expect(later.status, "B's answer to a later page at the instant").toBe(200);
  }

  const context = await splitContext(browser, "a", "a");
  try {
    // A load balancer that sends the first page to A and each later page to B. The header wins
    // over the context's pin (e2e/round-robin-proxy.ts).
    await context.route(
      (url) => url.pathname === route,
      async (handled) => {
        const request = handled.request();
        const toB = request.method() === "GET" && new URL(request.url()).searchParams.has("offset");
        await handled.continue({ headers: { ...request.headers(), ...pinnedTo(toB ? "b" : "a") } });
      }
    );
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(turns.locator(":scope > li")).toHaveCount(total, { timeout: 60_000 });
    for (const body of bodies) {
      await expect(turns.getByText(body), `the comment ${body}`).toHaveCount(1);
    }

    // The read crossed the builds: its first pages went to A and its later pages to B, and a later
    // page sent the instant to B, where B refused it or answered it.
    const sent = (
      (await (await fetch(new URL("/_proxy/requests", baseUrl))).json()) as ProxiedRequest[]
    )
      .filter(
        (request) => request.method === "GET" && new URL(request.path, baseUrl).pathname === route
      )
      .map((request) => ({
        params: new URL(request.path, baseUrl).searchParams,
        upstream: request.upstream,
      }));
    const laterPages = sent.filter(({ params }) => params.has("offset"));
    expect(laterPages.length, "the page asked for a later page").toBeGreaterThan(0);
    expect(laterPages.filter(({ upstream }) => upstream !== "b")).toEqual([]);
    expect(sent.filter(({ params }) => !params.has("offset") && params.has("as_of"))).toEqual([]);
    expect(
      laterPages.some(({ params }) => params.has("as_of")),
      "a later page sent the instant to B"
    ).toBe(true);
    if (refuses) {
      // B refused the instant, so the read began again at the present.
      expect(
        laterPages.some(({ params }) => !params.has("as_of")),
        "a later page read at the present"
      ).toBe(true);
    }
  } finally {
    await context.close();
  }
});

/** Whether a page's reads went to /api/v1: the page is of a release before /api/v2, as the
 *  previous release's page is while this tree's /api/v2 page is unreleased. */
function speaksV1(reads: readonly { readonly path: string }[]): boolean {
  return reads.some((request) => request.path.startsWith("/api/v1/"));
}

/** The write a page answers ask `askId` with: `PUT /api/v2/asks/{id}/state` on a page of this
 *  tree, `POST /api/v1/asks/{id}/answer` on a page of a release before /api/v2 (`speaksV1`). */
function answerWrite(askId: string, v1: boolean): { method: "POST" | "PUT"; path: string } {
  return v1
    ? { method: "POST", path: `/api/v1/asks/${askId}/answer` }
    : { method: "PUT", path: `/api/v2/asks/${askId}/state` };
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
    test.skip(firstRolloutCommit !== undefined, rolloutRowsSkip);
    const on = { process: other };
    await createProject({ key: "XB", name: "Cross build" }, on);
    const issue = await createIssue({ project: "XB", title: "A kept write" }, on);
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
      { ...on, actor: seedAgent, as: "agent" }
    );
    const issueApi = `/issues/${issue.key}`;

    const context = await splitContext(browser, pageProcess, other);
    try {
      const page = await context.newPage();
      const entry = page.locator('head > script[type="module"][src^="/assets/"]');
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

      // X's page, whose reads go to Y's server.
      await page.goto(`/issues/${issue.key}/conversation`);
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

      // The answer write of X's page, which the tab keeps and Y's page makes as kept: this tree's
      // page answers with `PUT /api/v2/asks/{id}/state`, and a page of a release before /api/v2 -
      // one whose reads go to /api/v1, as the previous release's do - with `POST
      // /api/v1/asks/{id}/answer`. Every attempt of it fails at the connection while down.
      const { method, path } = answerWrite(ask.id, speaksV1(firstReads));
      const posts = watchWrites(page, method, path);
      const answers = watchAnswers(page, method, path);
      await page.route(`**${path}`, (route) => {
        if (!down || route.request().method() !== method) return route.fallback();
        failed += 1;
        return route.abort("internetdisconnected");
      });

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
        request: { body: expect.objectContaining({ selected: ["Ship"] }), method, path },
      });
      expect((await proxiedRequests()).filter((request) => request.path === path)).toEqual([]);
      for (const reader of dispatchProcesses) {
        expect(
          (await getAsk(ask.id, { process: reader })).thread.answers ?? [],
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
      await page.reload();
      expect(prompts, "the page asked before the tab left it").toEqual(["beforeunload"]);

      // Y's page made the kept write with its body against X's server, and that attempt is the
      // one Dispatch made the answer on: its answer is no replay of an earlier one. It went under
      // the kept key where Y's build keys a write of that method: this tree's keys every write,
      // and a release before /api/v2 keys a POST and a PATCH and never a PUT (its client's
      // `goesUnderKey`), so its page makes a kept PUT with no key. That keyless PUT still lands
      // once: on /api/v2 a PUT whose body equals the ask's present state, from the caller who set
      // it, answers 200 and writes nothing (dispatch://INFRA-2946/spec#b-r11), which the one-event
      // assertion below holds.
      await expect.poll(() => answers.length, { timeout: 30_000 }).toBeGreaterThan(0);
      const afterReload = (await proxiedRequests()).slice(mark);
      const reloadedReads = afterReload.filter(
        (request) =>
          request.method === "GET" &&
          request.path.startsWith("/api/") &&
          request.path.includes(issueApi)
      );
      expect(reloadedReads.length, "the reloaded page read the issue").toBeGreaterThan(0);
      const resumedKey = !speaksV1(reloadedReads) || method !== "PUT" ? key : undefined;
      expect(answers).toEqual([expect.objectContaining({ key: resumedKey, status: 200 })]);
      expect(answers[0]?.replayed, "the answer Dispatch made, not a replay").toBeUndefined();
      expect(posts, "each failed attempt, then the reloaded page's").toHaveLength(failed + 1);
      for (const post of posts.slice(0, failed)) expect(post).toEqual(posts[0]);
      expect(posts[failed], "the reloaded page's attempt").toEqual({
        ...posts[0],
        key: resumedKey,
      });
      await expect(entry, `the reloaded page is ${builds[other]}'s`).toHaveAttribute(
        "src",
        entryChunkOf(webDistOf(other))
      );
      expect(
        afterReload
          .filter(
            (request) =>
              request.method === "GET" && request.path === `/issues/${issue.key}/conversation`
          )
          .map((request) => request.upstream),
        `the reloaded page came from ${builds[other]}`
      ).toEqual([other]);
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
          ((await getAsk(ask.id, { process: reader })).thread.answers ?? []).map(
            ({ selected, user }) => ({ selected, user })
          ),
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
    const answerBox = conversation.getByTestId(`ask-${ask.id}`).getByLabel("Your answer");
    const composer = page
      .getByRole("form", { name: "Comment composer" })
      .getByRole("textbox", { name: "Comment" });
    const replyTurn = page.locator(`[data-turn="ask:${decided.id}"]`);
    const indicator = pendingWrites(page);

    // B's page, its live feed started on B.
    await page.goto(`/issues/${issue.key}/conversation`);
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
    await notice.getByRole("button", { exact: true, name: "Reload" }).click();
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
    new URL(`/api/v2/_test/artifacts/${issue.primary_artifact_id}/newer-content`, baseUrl),
    { headers: { Authorization: `Bearer ${e2eAgentToken}` }, method: "POST" }
  );
  expect(injected.status, await injected.text()).toBe(204);
  for (const target of dispatchProcesses) {
    const text = await fetch(
      new URL(`/api/v2/artifacts/${issue.primary_artifact_id}?include=text`, baseUrl),
      { headers: { Authorization: `Bearer ${e2eAgentToken}`, ...pinnedTo(target) } }
    );
    expect(text.status).toBe(409);
    expect(await text.text()).toContain('"code":"DOC_NEWER_CONTENT"');
  }

  for (const target of dispatchProcesses) {
    const context = await splitContext(browser, target, target);
    try {
      const page = await context.newPage();
      await page.goto(`/issues/${issue.key}/spec`);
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
