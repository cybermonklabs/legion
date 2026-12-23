/** @stack real the base web bundle must open every Inbox thread kind against the candidate server, including its live socket and authenticated reads. */
import { randomUUID } from "node:crypto";
import { readFile, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import type { DatadogRum } from "@datadog/browser-rum-slim";
import { type InboxDismissSeen, inboxThreadRow } from "@legion/contracts";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts/dispatch-api-constants";
import type {
  Browser,
  BrowserContext,
  Page,
  Request,
  Response,
  Route,
  TestInfo,
} from "@playwright/test";
import { DISPATCH_TURN_PREFIX } from "../web/src/lib/dispatch-turn-id";
import {
  aliasConversationDrawn,
  type CalibrationPair,
  type ConversationObservation,
  type ConversationStage,
  conversationFailureView,
  conversationNameSelector,
  conversationStageDifferences,
  failRow,
  frozenThreadBase,
  isThreadRegistryRead,
  type Json,
  type PairSeats,
  REPLY_PAIR_KINDS,
  REPLY_PAIR_UPDATES,
  type RelativeConversationUpdate,
  type ReversePinStage,
  type RowResult,
  relativeUpdateDeliveryDifferences,
  relativeUpdateDifferences,
  relativeUpdatePaintDifferences,
  replyPairDifferences,
  retentionRowFailures,
  reversePinDifferences,
  rowRecord,
  SELECTED_FAILURES,
  type SelectedConversationProof,
  type SelectedFailure,
  type Surface,
  seatDifferences,
  selectedProofPartDifferences,
  splitRowFailures,
  stageContentDifferences,
  summarizeCalibration,
  threadRegistryHasTitle,
  type WitnessDrawn,
} from "./acceptance/inbox-thread-parity-compare";
import { pollAgentListEvery, setLiveSessions } from "./agents";
import {
  baseUrl,
  dismissInbox,
  listMyReplies,
  replyToMessageDelivery,
  rotateLiveSockets,
} from "./api";
import {
  apiPinCookie,
  binaryB,
  entryChunkOf,
  pagePinCookie,
  processPinHeader,
  responseAttributionHeader,
  webDistOf,
} from "./harness-processes";
import { inboxPane, selectRow } from "./inbox-pane";
import {
  freshRegistryAnswer,
  observePairPage,
  readEventReceipt,
  readPairObservation,
  readQuietly,
  readRegistryReceipt,
  SETTLE_AFTER_RELEASE_MS,
  SETTLE_BOUND_MS,
  waitForSettledReads,
} from "./inbox-thread-pair-observations";
import { BASE_BASE, CANDIDATE_BASE, pairSeatsOf, seatOf } from "./inbox-thread-pair-seats";
import {
  agentRootWindow,
  evictAgentRoot,
  type ParitySeed,
  type ParityThread,
  SEED_KINDS,
  seedConversationControl,
  seedThreadParity,
} from "./inbox-thread-parity-seed";
import {
  attachJson,
  type ComputedConversationRead,
  type ControlledPaintPair,
  controlledPaintPair,
  conversationInteraction,
  conversationMembership,
  conversationObservation,
  conversationObservations,
  drawnConversationTitle,
  expandThread,
  frozenConversationWindow,
  frozenRegistryTitle,
  holdAgentReadMark,
  holdComputedConversationRead,
  holdConversationEvents,
  installElementTimingCensus,
  installRegistryHold,
  launchPaintBrowsers,
  measureNativePaint,
  normalizedJson,
  observeRoutes,
  openPairedParityThreads,
  openParityThread,
  PAINT_BROWSER_FLAGS,
  PAINT_FRAME_INTERVAL_MS,
  paintStages,
  preparePaintWitness,
  type ReadStart,
  readAuthoritativeConversation,
  recordConversationStage,
  recordReversePinStage,
  registryResponsePair,
  returnedConversation,
  showReplyBox,
  waitForRegistryTitle,
  watchConversation,
  watchConversationReads,
  whileObservingResponse,
  writeParity,
} from "./inbox-thread-parity-snapshot";
import { calibrateReplyPairs, recordReplyPairs } from "./inbox-thread-reply-pairs";
import { agentRowId, sessionActor, THREAD_SESSION } from "./inbox-threads";
import { sql } from "./psql";
import type { ProxiedRequest, ProxiedSocket } from "./round-robin-proxy";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { signIn } from "./users";

/** The pairing the selected-conversation row and the reply-pair rows run. */
const SEATS = pairSeatsOf(process.env);

test.setTimeout(180_000);
// The paint browsers draw a frame only when the harness commands one, so the picture Playwright
// takes of each open page when a context closes (the configuration's `screenshot`) waits for a
// frame that never comes, and every close times out.
test.use({ trace: "off", screenshot: "off" });
for (const kind of SEED_KINDS) {
  // SLOW(>=2s): the historical bundle loads in an isolated context, reads one real seeded thread and opens its live subscriptions against A, and a retired decision's open again against B.
  test(`the base client opens ${kind} against the candidate server`, async ({ browser }, info) => {
    test.skip(
      binaryB === undefined,
      "only the old-client command of e2e/acceptance/inbox-open-press.md runs this, with the frozen base build"
    );
    if (binaryB === undefined) return;
    const commit = (await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim();
    expect(
      commit.startsWith(frozenThreadBase()),
      "B must be the frozen parity base, not another historical client"
    ).toBe(true);
    const context = await browser.newContext();
    try {
      await context.addCookies([
        { name: pagePinCookie, url: baseUrl, value: "b" },
        { name: apiPinCookie, url: baseUrl, value: "a" },
      ]);
      await signIn(context, "alice");
      const seed = await seedThreadParity(context, baseUrl);
      const thread = seed.threads[kind];
      const opened = await openWithBaseClient(context, seed, thread, "a");
      // The base never completes a retired question's open (`PARITY_KINDS`), so the base bundle
      // is held to what it draws, and to the rooms it is refused, against its own server.
      const own =
        kind === "retired-decision" ? await openWithBaseClient(context, seed, thread, "b") : null;
      await writeParity(info, [
        {
          key: `old-client/${kind}`,
          ...(opened.surface === null ? {} : { surface: opened.surface }),
          evidence: normalizedJson(
            {
              base: commit,
              api: "a",
              page: "b",
              errors: opened.errors,
              failedReads: opened.failedReads,
              drawn: opened.drawn,
              rooms: opened.rooms,
              againstBase: own,
            },
            seed.aliases
          ) as { [key: string]: Json },
        },
      ]);
      expect(opened.errors).toEqual([]);
      if (own === null) {
        expect(opened.surface?.turns.length ?? 0).toBeGreaterThan(0);
        expect(opened.failedReads).toEqual([]);
      } else {
        expect(own.errors).toEqual([]);
        expect(opened.rooms).toEqual(own.rooms);
        expect(opened.drawn).toEqual(own.drawn);
        expect(opened.failedReads).toEqual(own.failedReads);
      }
    } finally {
      await context.close();
    }
  });
}

/** One open of `thread` by the base bundle, its pages served by B and its API by `api`: the
 *  completed surface, or, for a retired decision, whose open the base never completes, the pane's
 *  words once they hold still and the document rooms it asked for; with the page's errors and its
 *  refused API reads. Every page and asset must come from B and every API read from `api`. */
async function openWithBaseClient(
  context: BrowserContext,
  seed: ParitySeed,
  thread: ParityThread,
  api: "a" | "b"
): Promise<{
  surface: Surface | null;
  drawn: string | null;
  rooms: { path: string; held: boolean }[];
  errors: string[];
  failedReads: string[];
}> {
  await apiPin(context, api);
  const page = await context.newPage();
  try {
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(error.message));
    const failedReads: string[] = [];
    page.on("response", (response) => {
      if (new URL(response.url()).pathname.startsWith("/api/") && response.status() >= 400)
        failedReads.push(`${response.status()} ${new URL(response.url()).pathname}`);
    });
    await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
    await page.goto("/?assignee=everyone");
    let surface: Surface | null = null;
    let drawn: string | null = null;
    let rooms: { path: string; held: boolean }[] = [];
    if (thread.kind === "retired-decision") {
      await selectRow(page, thread.row);
      await expect
        .poll(async () => documentRooms(await proxiedSockets()).length, {
          timeout: 15_000,
          message: "the base bundle asks for the retired document's room",
        })
        .toBeGreaterThan(0);
      drawn = await stillPaneWords(page, seed.aliases);
      rooms = documentRooms(await proxiedSockets());
    } else {
      surface = await openParityThread(page, seed, thread);
      await expect(inboxPane(page)).not.toContainText(/Could not load|Something went wrong/);
    }
    await expect.poll(() => liveOn(api), { timeout: 15_000 }).toBe(true);
    const requests = await proxied();
    const pages = requests.filter(
      (request) => request.path.startsWith("/?") || request.path.startsWith("/assets/")
    );
    const reads = requests.filter(
      (request) => request.path.startsWith("/api/") || request.path.startsWith("/auth")
    );
    expect(pages.length).toBeGreaterThan(0);
    expect(pages.every((request) => request.upstream === "b")).toBe(true);
    expect(reads.length).toBeGreaterThan(0);
    expect(reads.every((request) => request.upstream === api)).toBe(true);
    return { surface, drawn, rooms, errors, failedReads };
  } finally {
    await page.close();
  }
}

async function proxiedSockets(): Promise<ProxiedSocket[]> {
  return (await fetch(new URL("/_proxy/sockets", baseUrl))).json();
}

/** The document rooms among `sockets`, by path, each with whether one of its sockets has stayed
 *  open for over a second, as an admitted room's does: a refused room's sockets close at once. */
function documentRooms(sockets: readonly ProxiedSocket[]): { path: string; held: boolean }[] {
  const now = Date.now();
  const rooms = new Map<string, boolean>();
  for (const socket of sockets) {
    const [path] = socket.path.split("?");
    if (!path.startsWith("/ws/doc/")) continue;
    rooms.set(path, (rooms.get(path) ?? false) || (socket.open && now - socket.openedAt > 1_000));
  }
  return [...rooms]
    .map(([path, held]) => ({ path, held }))
    .sort((left, right) => left.path.localeCompare(right.path));
}

/** The pane's words, times left out and ids named as the seed named them, once they have held
 *  still for a second. */
async function stillPaneWords(page: Page, aliases: Record<string, string>): Promise<string> {
  let previous: string | null = null;
  let words = "";
  await expect
    .poll(
      async () => {
        const text = await inboxPane(page).evaluate((pane) => {
          const copy = pane.cloneNode(true) as Element;
          for (const time of copy.querySelectorAll("time")) time.remove();
          return (copy.textContent ?? "").replace(/\s+/g, " ").trim();
        });
        words = String(normalizedJson(text, aliases));
        const still = words === previous;
        previous = words;
        return still;
      },
      { intervals: [1_000], timeout: 15_000, message: "the pane's words hold still" }
    )
    .toBe(true);
  return words;
}

async function apiPin(context: BrowserContext, upstream: "a" | "b"): Promise<void> {
  await context.addCookies([{ name: apiPinCookie, url: baseUrl, value: upstream }]);
}

async function proxied(): Promise<ProxiedRequest[]> {
  return (await fetch(new URL("/_proxy/requests", baseUrl))).json();
}

async function liveOn(upstream: "a" | "b"): Promise<boolean> {
  const sockets: ProxiedSocket[] = await (await fetch(new URL("/_proxy/sockets", baseUrl))).json();
  return sockets.some(
    (socket) => socket.open && socket.upstream === upstream && socket.path.startsWith("/ws/live")
  );
}

async function windowAnswer(
  response: Response,
  root: string
): Promise<NonNullable<ReversePinStage["answer"]>> {
  expect(response.status()).toBe(200);
  const rows: { message: { id: string } }[] = await response.json();
  expect(Array.isArray(rows)).toBe(true);
  const url = new URL(response.url());
  const path = `${url.pathname}${url.search}`;
  const forwarded = (await proxied()).filter(
    (request) => request.method === "GET" && request.path === path
  );
  expect(forwarded.at(-1)?.upstream).toBe("b");
  // More than one root proves this is the old window, not a server that supports `root`.
  expect(rows.length).toBeGreaterThan(1);
  return { path, upstream: "b", holdsRoot: rows.some((row) => row.message.id === root) };
}

async function watchCompletedOpens(page: Page): Promise<() => Promise<number>> {
  await page.addInitScript(() => {
    const state = { marks: 0 };
    Object.defineProperty(window, "__reversePinOpenMarks", {
      configurable: true,
      get: () => state.marks,
    });
    let api: DatadogRum | undefined;
    Object.defineProperty(window, "DD_RUM", {
      configurable: true,
      get: () => api,
      set: (value: DatadogRum) => {
        const addAction = value.addAction.bind(value);
        value.addAction = (name, context) => {
          if (
            name === "dispatch.inbox.open" &&
            context !== undefined &&
            "duration_ms" in context &&
            typeof context.duration_ms === "number"
          )
            state.marks += 1;
          addAction(name, context);
        };
        api = value;
      },
    });
  });
  return () =>
    page.evaluate(() => {
      if (!("__reversePinOpenMarks" in window)) return 0;
      const count = window.__reversePinOpenMarks;
      return typeof count === "number" ? count : 0;
    });
}

for (const change of ["withdrawal", "registry rename", "reply"] as const) {
  // SLOW(>=2s): a real root is marked read on A, the socket and API move to B, and the protected refresh is checked against B's window.
  test(`the candidate client handles the base server's window after ${change} of an evicted root`, async ({
    browser,
  }, info) => {
    test.skip(binaryB === undefined, "the frozen-base two-build command alone supplies B");
    if (binaryB === undefined) return;
    expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(
      frozenThreadBase()
    );
    expect(process.env.DISPATCH_E2E_RUM_FIXTURE, "the Job records completed-result marks").toBe(
      "1"
    );
    const context = await browser.newContext();
    const writer = await browser.newContext();
    const releaseRoot = Promise.withResolvers<void>();
    const releaseRegistry = Promise.withResolvers<void>();
    let upstream: "a" | "b" = "a";
    let failed = false;
    let failure: unknown;
    let cleanupErrors: string[] = [];
    const lifecycle: { event: string; at: number }[] = [];
    const disconnected = () => lifecycle.push({ event: "browser-disconnected", at: Date.now() });
    browser.on("disconnected", disconnected);
    context.on("close", () => lifecycle.push({ event: "reader-context-closed", at: Date.now() }));
    writer.on("close", () => lifecycle.push({ event: "writer-context-closed", at: Date.now() }));
    try {
      for (const client of [context, writer]) {
        await client.addCookies([
          { name: pagePinCookie, url: baseUrl, value: "a" },
          { name: apiPinCookie, url: baseUrl, value: "a" },
        ]);
        await signIn(client, "alice");
      }
      await pollAgentListEvery(context, 1_000);
      const seed = await seedThreadParity(context, baseUrl);
      const thread = seed.threads.agent;
      await evictAgentRoot();
      expect((await agentRootWindow(thread.id, "a")).position).toBeGreaterThanOrEqual(50);
      const page = await context.newPage();
      page.on("crash", () => lifecycle.push({ event: "reader-page-crashed", at: Date.now() }));
      const openMarks = await watchCompletedOpens(page);
      let heldRoot = false;
      let hold = true;
      const messagePath = `/api/v1/agents/${THREAD_SESSION.session_id}/messages`;
      const isRootRead = (url: URL) =>
        url.pathname === messagePath && url.searchParams.get("root") === thread.id;
      // The first read by root is held until the API pin changes, as a request that reaches the
      // load balancer after a process change does. Its answer is still B's real answer.
      await page.route(isRootRead, async (route) => {
        if (hold) {
          hold = false;
          heldRoot = true;
          await releaseRoot.promise;
          await route.continue({
            headers: { ...route.request().headers(), [processPinHeader]: upstream },
          });
        } else await route.continue();
      });
      const marks: Json[] = [];
      const errors: string[] = [];
      page.on("pageerror", (error) => errors.push(error.message));
      // Which process answered each states read, and under which pin: the rename row asserts
      // B's refusal, and a failure must show whether the read reached B at all.
      const registryReads: Json[] = [];
      page.on("response", (response) => {
        const url = new URL(response.url());
        if (url.pathname !== "/api/v1/agents/states") return;
        registryReads.push({
          path: `${url.pathname}${url.search}`,
          status: response.status(),
          attribution: response.headers()[responseAttributionHeader.toLowerCase()] ?? null,
          apiPin: upstream,
          at: Date.now(),
        });
      });
      page.on("request", (request) => {
        if (
          upstream === "b" &&
          request.method() === "PUT" &&
          new URL(request.url()).pathname === `/api/v1/me/agents/${THREAD_SESSION.session_id}/state`
        )
          marks.push(normalizedJson(request.postDataJSON(), seed.aliases));
      });
      await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
      const mark = await whileObservingResponse(
        page,
        (response) =>
          response.request().method() === "PUT" &&
          new URL(response.url()).pathname ===
            `/api/v1/me/agents/${THREAD_SESSION.session_id}/state`,
        async () => {
          await page.goto("/?assignee=everyone");
          await openParityThread(page, seed, thread);
          await expect.poll(openMarks).toBeGreaterThan(0);
          await expect(inboxPane(page).locator("[data-inbox-agent-composer]")).toBeVisible();
          await inboxPane(page).locator("[data-inbox-thread-turn]").last().scrollIntoViewIfNeeded();
        }
      );
      expect(mark.ok()).toBe(true);
      expect([...mark.request().postDataJSON().read_replies].sort()).toEqual(
        thread.members.slice(6).sort()
      );
      await expect.poll(async () => (await agentRootWindow(thread.id, "a")).position).toBe(-1);
      // A read mark refreshes the Inbox rows, not the cached session window. An unrelated new
      // conversation makes that window read again without bringing this root back into it.
      const unrelated = await writer.request.post(
        `/api/v1/agents/${THREAD_SESSION.session_id}/messages`,
        {
          headers: { Origin: new URL(baseUrl).origin, "Idempotency-Key": randomUUID() },
          data: {
            body: "A newer unrelated conversation refreshes the session window.",
            delivery: "aside",
          },
        }
      );
      expect(unrelated.status()).toBe(201);
      await expect
        .poll(() => heldRoot, {
          timeout: 15_000,
          message:
            "the unrelated conversation refreshes the session window and starts the root read",
        })
        .toBe(true);
      const beforeMarks = await openMarks();
      const firstOld = await whileObservingResponse(
        page,
        (response) => isRootRead(new URL(response.url())),
        async () => {
          upstream = "b";
          await apiPin(context, "b");
          releaseRoot.resolve();
        }
      );
      const firstAnswer = await windowAnswer(firstOld, thread.id);
      expect(firstAnswer.holdsRoot).toBe(false);
      await rotateLiveSockets({ process: "a" });
      await expect.poll(() => liveOn("b"), { timeout: 15_000 }).toBe(true);
      const entries: ReversePinStage[] = [];
      const agreements: [string, boolean][] = [];
      const record = async (key: string, target: "a" | "b", answer: ReversePinStage["answer"]) => {
        const result = await recordReversePinStage(
          key,
          page,
          context,
          thread,
          seed.aliases,
          target,
          answer,
          frozenThreadBase()
        );
        entries.push(result.entry);
        agreements.push([key, result.agreed]);
        return result.entry;
      };
      await record("base-pinned", "b", firstAnswer);
      const protectedReads: Json[] = [];
      const renamed = "Release bot during a two-build release";
      let answer: NonNullable<ReversePinStage["answer"]>;
      if (change === "withdrawal") {
        const refreshed = await whileObservingResponse(
          page,
          (response) =>
            response.request().method() === "GET" && isRootRead(new URL(response.url())),
          () => interruptThreads(writer, [thread.id], "reverse-pin/withdrawal", info, seed.aliases)
        );
        answer = await windowAnswer(refreshed, thread.id);
        expect(answer.holdsRoot).toBe(false);
        protectedReads.push({ kind: "withdrawal", path: answer.path, upstream: answer.upstream });
      } else if (change === "registry rename") {
        let heldRegistry: Request | undefined;
        await page.route(
          (url) =>
            url.pathname === "/api/v1/agents/states" &&
            isThreadRegistryRead(url, THREAD_SESSION.session_id),
          async (route) => {
            if (heldRegistry !== undefined) return route.continue();
            heldRegistry = route.request();
            await releaseRegistry.promise;
            await route.continue({
              headers: { ...route.request().headers(), [processPinHeader]: "b" },
            });
          }
        );
        const refreshed = await whileObservingResponse(
          page,
          (response) => response.request() === heldRegistry,
          async () => {
            await setLiveSessions([{ ...THREAD_SESSION, title: renamed }]);
            await expect
              .poll(() => heldRegistry !== undefined, {
                timeout: 15_000,
                message: "the candidate's scoped registry read must reach the hold",
              })
              .toBe(true);
            releaseRegistry.resolve();
          }
        );
        await attachJson(info, "registry-routing", {
          held: {
            status: refreshed.status(),
            attribution: refreshed.headers()[responseAttributionHeader.toLowerCase()] ?? null,
            pinHeader:
              (await refreshed.request().allHeaders())[processPinHeader.toLowerCase()] ?? null,
          },
          pinCookies: (await context.cookies(baseUrl))
            .filter((cookie) => cookie.name === pagePinCookie || cookie.name === apiPinCookie)
            .map(({ name, value, domain, path }) => ({ name, value, domain, path })),
          proxied: (await proxied()).filter((request) =>
            request.path.startsWith("/api/v1/agents/states")
          ),
          reads: registryReads,
        });
        // The frozen base serves the scoped states read, so B answers the held read itself.
        expect(refreshed.status()).toBe(200);
        expect(
          threadRegistryHasTitle(await refreshed.json(), THREAD_SESSION.session_id, renamed)
        ).toBe(true);
        const registryUrl = new URL(refreshed.url());
        const registryPath = `${registryUrl.pathname}${registryUrl.search}`;
        expect(
          (await proxied())
            .filter((request) => request.method === "GET" && request.path === registryPath)
            .at(-1)?.upstream
        ).toBe("b");
        protectedReads.push({
          kind: "registry",
          path: registryPath,
          upstream: "b",
          status: refreshed.status(),
        });
        await expect(
          inboxPane(page).getByRole("status").filter({ hasText: NO_ROUTE_ROLLING_RELEASE_MESSAGE })
        ).toBeVisible();
        // B's states answer says nothing of the conversation: its actual root answer must still
        // show whether this selected root is outside the old window.
        const probe = await whileObservingResponse(
          page,
          (response) => isRootRead(new URL(response.url())),
          () =>
            page.evaluate(async (path) => {
              const response = await fetch(path, { headers: { "Dispatch-Trees": "1" } });
              await response.arrayBuffer();
            }, `${messagePath}?root=${thread.id}`)
        );
        answer = await windowAnswer(probe, thread.id);
        expect(answer.holdsRoot).toBe(false);
      } else {
        const body = "A new reply during a two-build release.";
        const refreshed = await whileObservingResponse(
          page,
          async (response) =>
            response.request().method() === "GET" &&
            new URL(response.url()).pathname === messagePath &&
            JSON.stringify(await response.json()).includes(body),
          async () => {
            const replied = await writer.request.post(
              `/api/v1/agents/${THREAD_SESSION.session_id}/messages`,
              {
                headers: { Origin: new URL(baseUrl).origin, "Idempotency-Key": randomUUID() },
                data: { body, delivery: "aside", in_reply_to: thread.id },
              }
            );
            expect(replied.status()).toBe(201);
            const reply: { id: string } = await replied.json();
            seed.aliases[reply.id] = "reverse-pin/reply";
          }
        );
        answer = await windowAnswer(refreshed, thread.id);
        expect(answer.holdsRoot).toBe(true);
        protectedReads.push({ kind: "reply", path: answer.path, upstream: answer.upstream });
      }
      const checked = await record(change, "b", answer);
      await expect(inboxPane(page).getByTestId("agent-session-ended")).toHaveCount(0);
      expect(await openMarks()).toBe(beforeMarks);
      expect(marks).toEqual([]);
      const control = structuredClone(checked);
      control.release = false;
      control.stage.drawn.turns = [];
      const emptyWindowControl = reversePinDifferences(
        control,
        seed.aliases[thread.id] ?? thread.id
      );
      expect(emptyWindowControl.length).toBeGreaterThan(0);
      const returnedRegistry =
        change === "registry rename"
          ? waitForRegistryTitle(page, THREAD_SESSION.session_id, renamed)
          : undefined;
      upstream = "a";
      await apiPin(context, "a");
      await rotateLiveSockets({ process: "a" });
      await expect.poll(() => liveOn("a"), { timeout: 15_000 }).toBe(true);
      await selectRow(page, seed.threads["issue-comment"].row);
      await openParityThread(page, seed, thread);
      if (returnedRegistry !== undefined) {
        await returnedRegistry;
        await expect(inboxPane(page).getByText(renamed, { exact: true }).first()).toBeVisible();
      }
      await record("candidate-return", "a", null);
      const pages = (await proxied()).filter(
        (request) => request.path.startsWith("/?") || request.path.startsWith("/assets/")
      );
      expect(pages.length).toBeGreaterThan(0);
      expect(pages.every((request) => request.upstream === "a")).toBe(true);
      await writeParity(info, [
        {
          key: `new-client-old-server/${change}`,
          evidence: {
            base: frozenThreadBase(),
            page: "a",
            protectedReads: normalizedJson(protectedReads, seed.aliases),
            stages: normalizedJson(entries, seed.aliases),
            marks,
            completedBefore: beforeMarks,
            emptyWindowControl,
          },
        },
      ]);
      expect(agreements.filter(([, agreed]) => !agreed).map(([key]) => key)).toEqual([]);
      expect(errors).toEqual([]);
    } catch (error) {
      failed = true;
      failure = error;
      lifecycle.push({ event: "primary-failure", at: Date.now() });
      await info.attach("reverse-pin-primary-failure", {
        body: String(error),
        contentType: "text/plain",
      });
    } finally {
      releaseRoot.resolve();
      releaseRegistry.resolve();
      const closed = await Promise.allSettled([context.close(), writer.close()]);
      browser.off("disconnected", disconnected);
      cleanupErrors = closed.flatMap((result) =>
        result.status === "rejected" ? [String(result.reason)] : []
      );
      await info.attach("reverse-pin-lifecycle", {
        body: JSON.stringify({ lifecycle, cleanupErrors }),
        contentType: "application/json",
      });
    }
    if (failed) throw failure;
    if (cleanupErrors.length > 0) throw new Error(cleanupErrors.join("\n"));
  });
}

async function interruptThreads(
  writer: BrowserContext,
  ids: string[],
  turn: string,
  info: TestInfo,
  aliases: Record<string, string>
): Promise<void> {
  const headers = {
    Origin: new URL(baseUrl).origin,
    "Idempotency-Key": randomUUID(),
    [processPinHeader]: "a",
  };
  const configured = await writer.request.post(
    `/api/v1/agents/${THREAD_SESSION.session_id}/stream/_test/publish?as=interrupt`,
    { headers, data: { v: 1, outcome: "stopped", withdrawn: ids } }
  );
  const configuration = await configured.text();
  await info.attach(`interrupt-configuration-${turn.replaceAll("/", "-")}`, {
    body: JSON.stringify({ status: configured.status(), body: configuration }),
    contentType: "application/json",
  });
  expect(configured.ok(), configuration).toBe(true);
  const stopped = await writer.request.post(
    `/api/v2/agents/${THREAD_SESSION.session_id}/interrupts`,
    {
      headers: { ...headers, "Idempotency-Key": randomUUID() },
      data: { turn_id: turn },
    }
  );
  const answer: unknown = await stopped.json();
  await info.attach(`interrupt-answer-${turn.replaceAll("/", "-")}`, {
    body: JSON.stringify(normalizedJson({ status: stopped.status(), body: answer }, aliases)),
    contentType: "application/json",
  });
  expect(stopped.status(), JSON.stringify(answer)).toBe(200);
  expect(answer).toMatchObject({ outcome: "stopped", withdrawn: ids });
}

interface SelectedFixture {
  seats: PairSeats;
  context: BrowserContext;
  writer: BrowserContext;
  page: Page;
  thread: ParityThread;
  seed: ParitySeed;
  newer: string[];
  control: { context: BrowserContext; page: Page; thread: ParityThread } | null;
  paint: ControlledPaintPair | null;
  contexts: BrowserContext[];
  /** Set by a row once its record is final: a failed cleanup goes here before the row fails, so
   *  the row's record can carry it. */
  onCleanupFailure?: (errors: string[]) => Promise<void>;
}

/** Seeds the evicted agent root and runs `run` on a candidate page, or, with a `pair`, on a page
 *  of `pair.selected`'s build beside a control page of `pair.control`'s build on a cloned
 *  conversation in B's window, each page in its seat's paint browser, or in `browser` where
 *  `nativePaint` is false. */
async function withSelectedFixture(
  browser: Browser,
  info: TestInfo,
  pair: PairSeats | null,
  run: (fixture: SelectedFixture) => Promise<void>,
  nativePaint = true
): Promise<void> {
  if (binaryB === undefined) throw new Error("the selected proof requires the frozen B build");
  expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(
    frozenThreadBase()
  );
  const withControl = pair !== null;
  const seats = pair ?? CANDIDATE_BASE;
  const contexts: BrowserContext[] = [];
  let failure: unknown;
  let failed = false;
  const cleanupErrors: string[] = [];
  let paintBrowsers: readonly [Browser, Browser] | null = null;
  let paint: ControlledPaintPair | null = null;
  let fixture: SelectedFixture | null = null;
  const nativeStages =
    withControl && nativePaint ? paintStages(info, "native-paint-stages", 120_000) : null;
  const step = <T>(
    name: string,
    operation: () => Promise<T>,
    milliseconds = 15_000,
    cleanup = false
  ): Promise<T> =>
    nativeStages === null ? operation() : nativeStages.run(name, operation, milliseconds, cleanup);
  try {
    if (withControl && nativeStages !== null)
      paintBrowsers = await launchPaintBrowsers(nativeStages);
    const makeContext = async (seat: 0 | 1, pageBuild: "a" | "b", apiBuild: "a" | "b") => {
      const owner = paintBrowsers === null ? browser : paintBrowsers[seat];
      const context = await step(`fixture/context-${pageBuild}-${apiBuild}`, () =>
        owner.newContext({ baseURL: baseUrl })
      );
      contexts.push(context);
      if (nativeStages !== null) {
        context.setDefaultTimeout(10_000);
        context.setDefaultNavigationTimeout(15_000);
      }
      await step(`fixture/cookies-${pageBuild}-${apiBuild}`, () =>
        context.addCookies([
          { name: pagePinCookie, url: baseUrl, value: pageBuild },
          { name: apiPinCookie, url: baseUrl, value: apiBuild },
        ])
      );
      await step(`fixture/sign-in-${pageBuild}-${apiBuild}`, () => signIn(context, "alice"));
      await step(`fixture/poll-cadence-${pageBuild}-${apiBuild}`, () =>
        pollAgentListEvery(context, 1_000)
      );
      return context;
    };
    const context = await makeContext(seatOf(seats, 0), seats.selected, seats.selected);
    const writer = await makeContext(0, "a", "a");
    // The seed writes with its context's cookies, which on a base page pin the writes to B.
    const seeder = seats.selected === "a" ? context : writer;
    const seed = await step("fixture/seed", () => seedThreadParity(seeder, baseUrl), 30_000);
    const thread = seed.threads.agent;
    const newer = await step("fixture/evict-root", () => evictAgentRoot(), 30_000);
    const controlContext = withControl
      ? await makeContext(seatOf(seats, 1), seats.control, seats.control)
      : null;
    const controlThread = withControl
      ? await step(
          "fixture/control-thread",
          () => seedConversationControl(thread, seed.aliases),
          30_000
        )
      : null;
    if (controlContext !== null && nativeStages !== null)
      paint = await controlledPaintPair([context, controlContext], nativeStages, seats.first);
    const page = paint?.pages[0] ?? (await context.newPage());
    const control =
      controlContext === null || controlThread === null
        ? null
        : {
            context: controlContext,
            page: paint?.pages[1] ?? (await controlContext.newPage()),
            thread: controlThread,
          };
    const exercised = {
      seats,
      context,
      writer,
      page,
      thread,
      seed,
      newer,
      control,
      contexts,
      paint,
    };
    fixture = exercised;
    await step("retention/exercise", () => run(exercised), 120_000);
  } catch (error) {
    failure = error;
    failed = true;
  } finally {
    if (paint !== null) {
      const stopping = paint;
      try {
        await step("cleanup/paint-stop", () => stopping.stop(), 45_000, true);
      } catch (error) {
        cleanupErrors.push(String(error));
      }
    }
    const closed = await Promise.allSettled(
      contexts.map((context, side) =>
        step(`cleanup/context-${side}`, () => context.close(), 5_000, true)
      )
    );
    cleanupErrors.push(
      ...closed.flatMap((result) => (result.status === "rejected" ? [String(result.reason)] : []))
    );
    if (paintBrowsers !== null)
      for (const [side, closing] of paintBrowsers.entries()) {
        try {
          await step(`cleanup/browser-${side}-close`, () => closing.close(), 5_000, true);
        } catch (error) {
          cleanupErrors.push(String(error));
        }
      }
    if (nativeStages !== null) await nativeStages.save();
    if (cleanupErrors.length > 0) {
      await info.attach("selected-proof-cleanup-errors", {
        body: JSON.stringify(cleanupErrors),
        contentType: "application/json",
      });
      await fixture?.onCleanupFailure?.(cleanupErrors).catch((error: unknown) => {
        cleanupErrors.push(`recording the cleanup failure: ${String(error)}`);
      });
    }
  }
  if (failed) throw failure;
  if (cleanupErrors.length > 0) throw new Error(cleanupErrors.join("\n"));
}

async function openSelected(fixture: SelectedFixture): Promise<void> {
  await fixture.page.goto("/?assignee=everyone");
  await watchConversation(fixture.page, fixture.thread, fixture.seed.aliases);
  await openParityThread(fixture.page, fixture.seed, fixture.thread);
  await expandThread(fixture.page, fixture.thread);
  await inboxPane(fixture.page).locator("[data-inbox-thread-turn]").last().scrollIntoViewIfNeeded();
}

async function currentStage(key: string, fixture: SelectedFixture): Promise<ConversationStage> {
  const { stage, agreed } = await recordConversationStage(
    key,
    fixture.page,
    fixture.context,
    "alice",
    fixture.thread,
    fixture.seed.aliases,
    frozenThreadBase()
  );
  expect(agreed, `${key}: selected content must match the frozen same-reader oracle`).toBe(true);
  return stage;
}

async function applyWithoutInteraction(
  info: TestInfo,
  key: string,
  page: Page,
  thread: ParityThread,
  aliases: Record<string, string>,
  expected: ConversationStage["authoritative"],
  since: number
): Promise<ConversationObservation & { contentAt: number }> {
  let applied: ConversationObservation | undefined;
  let observed: ConversationObservation[] = [];
  let failures: string[] = [];
  const matches = (observation: ConversationObservation) =>
    observation.at >= since &&
    conversationStageDifferences(
      { key, authoritative: expected, drawn: observation.drawn },
      "alice",
      aliases[thread.id] ?? thread.id
    ).length === 0;
  try {
    await expect
      .poll(
        async () => {
          observed = await conversationObservations(page);
          applied = observed.find(
            (observation) => observation.frame === true && matches(observation)
          );
          if (applied !== undefined) return [];
          const last = observed.at(-1);
          failures =
            last === undefined
              ? ["No conversation observation was recorded."]
              : conversationStageDifferences(
                  { key, authoritative: expected, drawn: last.drawn },
                  "alice",
                  aliases[thread.id] ?? thread.id
                );
          if (last !== undefined) {
            if (last.at < since) failures.push(`${key}: no observation after ${since}`);
            if (last.frame !== true) failures.push(`${key}: the last observation is not a frame`);
          }
          return failures;
        },
        { message: `${key}: waiting for the frozen same-reader result without interaction` }
      )
      .toEqual([]);
  } catch (error) {
    const name = `selected-update-${key.replaceAll("/", "-")}`;
    const path = info.outputPath(`${name}.json`);
    await writeFile(
      path,
      JSON.stringify(
        normalizedJson(
          {
            key,
            since,
            expected,
            lastObserved: observed.at(-1),
            observations: observed,
            failures,
          },
          aliases
        ),
        null,
        2
      )
    );
    await info.attach(name, { path, contentType: "application/json" });
    throw error;
  }
  const content = observed.find(matches);
  if (applied === undefined || content === undefined)
    throw new Error("the selected update has no observed application");
  return { ...applied, contentAt: content.at };
}

async function writeUnrelated(writer: BrowserContext, body: string): Promise<string> {
  const response = await writer.request.post(
    `/api/v1/agents/${THREAD_SESSION.session_id}/messages`,
    {
      headers: {
        Origin: new URL(baseUrl).origin,
        "Idempotency-Key": randomUUID(),
        [processPinHeader]: "a",
      },
      data: { body, delivery: "aside" },
    }
  );
  expect(response.status()).toBe(201);
  const message: { id: string } = await response.json();
  return message.id;
}

/** The message of `root`'s conversation, at any depth, whose words are `body`. */
async function conversationReply(root: string, body: string): Promise<string> {
  const id = (
    await sql(`with recursive conversation as (
      select id from messages where id = ${sqlLiteral(root)}::uuid
      union all
      select child.id from messages child join conversation parent on child.in_reply_to = parent.id
    ) select messages.id from messages join conversation using (id)
      where messages.body = ${sqlLiteral(body)} limit 1`)
  ).trim();
  if (id === "") throw new Error(`no message of ${root}'s conversation holds ${body}`);
  return id;
}

async function keepDraft(page: Page, draft: string): Promise<void> {
  const input = await showReplyBox(page);
  await input.fill(draft);
  await input.focus();
  await input.evaluate((node) => {
    if (node instanceof HTMLTextAreaElement || node instanceof HTMLInputElement)
      node.setSelectionRange(2, 5);
    else {
      const text = document.createTreeWalker(node, NodeFilter.SHOW_TEXT).nextNode();
      if (text === null) throw new Error("the draft has no text selection");
      getSelection()?.setBaseAndExtent(text, 2, text, 5);
    }
  });
}

async function sendKeptDraft(
  fixture: SelectedFixture,
  draft: string,
  before: ConversationStage["authoritative"]
): Promise<{ expectedParent: string; actualParent: string; members: string[] }> {
  const response = await whileObservingResponse(
    fixture.page,
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/agents/${THREAD_SESSION.session_id}/messages`,
    () => inboxPane(fixture.page).getByRole("button", { name: "Send", exact: true }).click()
  );
  expect(response.status()).toBe(201);
  const stored = await fixture.context.request.get(`/api/v1/messages/${fixture.thread.id}`, {
    headers: { [processPinHeader]: "b", "Dispatch-Trees": "1" },
  });
  expect(stored.status()).toBe(200);
  const value: {
    replies?: {
      id: string;
      body: string;
      in_reply_to: string | null;
      target: string | null;
      deliveries?: { delivery: string }[];
    }[];
  } = await stored.json();
  const sent = value.replies?.find((reply) => reply.body === draft);
  if (sent === undefined) throw new Error("the kept draft was not stored in its selected thread");
  expect(sent.target).toBe(`session:${THREAD_SESSION.session_id}`);
  expect(sent.deliveries?.at(-1)?.delivery).toBe("aside");
  const expectedParent = before.turns.at(-1)?.id;
  if (expectedParent === undefined) throw new Error("the sent reply has no expected parent");
  const actualParent = fixture.seed.aliases[sent.in_reply_to ?? ""] ?? sent.in_reply_to ?? "";
  expect(actualParent).toBe(expectedParent);
  return {
    expectedParent,
    actualParent,
    members: [...before.turns.map((turn) => turn.id), sent.id],
  };
}

/** Every read mark of the session `page` sends from now on: the replies it names, and when its
 *  answer reached the page, since a held mark lands on the state of its release. */
function watchReadMarks(page: Page): { at: number; ids: string[] }[] {
  const marks: { at: number; ids: string[] }[] = [];
  page.on("response", (response) => {
    const request = response.request();
    if (
      request.method() !== "PUT" ||
      new URL(response.url()).pathname !== `/api/v1/me/agents/${THREAD_SESSION.session_id}/state`
    )
      return;
    const ids: unknown = request.postDataJSON()?.read_replies;
    if (Array.isArray(ids)) marks.push({ at: Date.now(), ids: ids.map(String) });
  });
  return marks;
}

/** Where a read mark names a reply that the frozen oracle's last read of the selected
 *  conversation before the mark landed did not hold unread. */
function readMarkFailures(
  marks: readonly { at: number; ids: string[] }[],
  reads: readonly { at: number; read: ConversationStage["authoritative"] }[],
  aliases: Record<string, string>
): string[] {
  return marks.flatMap((mark, index) => {
    const before = reads.filter((entry) => entry.at <= mark.at).at(-1);
    if (before === undefined)
      return [`row: read mark ${index} landed before any frozen read of the conversation`];
    const unread = new Set(before.read.turns.filter((turn) => turn.unread).map((turn) => turn.id));
    const outside = mark.ids.map((id) => aliases[id] ?? id).filter((id) => !unread.has(id));
    return outside.length === 0
      ? []
      : [
          `row: read mark ${index} names replies the frozen read before it held read: ${outside.join(", ")}`,
        ];
  });
}

/** The reader's agent Inbox rows, each root with its unread replies, and the session's window,
 *  each root with its unread mark, as the frozen base answers them, labelled `at`. */
interface FrozenInbox {
  at: string;
  members: Record<string, string[]>;
  window: Record<string, boolean>;
}

async function frozenInbox(
  context: BrowserContext,
  aliases: Record<string, string>,
  at: string
): Promise<FrozenInbox> {
  const read = async (path: string): Promise<unknown> => {
    const response = await context.request.get(path, { headers: { [processPinHeader]: "b" } });
    expect(response.status()).toBe(200);
    expect(
      JSON.parse(response.headers()[responseAttributionHeader.toLowerCase()] ?? "null")?.process,
      "the Inbox is read from the frozen base"
    ).toBe("b");
    return response.json();
  };
  const listed = (await read("/api/v1/me/replies?kind=agent&state=inbox")) as {
    rows?: { thread_id: string; unread_reply_ids?: string[] | null }[];
  };
  const window = (await read(`/api/v1/agents/${THREAD_SESSION.session_id}/messages`)) as {
    message: { id: string };
    unread?: boolean;
  }[];
  const alias = (id: string) => aliases[id] ?? id;
  return {
    at,
    members: Object.fromEntries(
      (listed.rows ?? []).map((row) => [
        alias(row.thread_id),
        (row.unread_reply_ids ?? []).map(alias).sort(),
      ])
    ),
    window: Object.fromEntries(window.map((row) => [alias(row.message.id), row.unread === true])),
  };
}

/** What alice's Inbox drew in the Agent row of each of `roots`, as a dismissal naming those rows
 *  carries it (`seen_replies`): the row's newest session reply and the replies it drew as unread,
 *  as the list route answers them. */
async function seenAgentRows(roots: readonly string[]): Promise<Record<string, InboxDismissSeen>> {
  const { rows } = await listMyReplies({ kind: ["agent"], state: "inbox" });
  const listed = (rows ?? []).map(inboxThreadRow);
  return Object.fromEntries(
    roots.map((root) => {
      const row = listed.find((entry) => entry.kind === "agent" && entry.thread_id === root);
      if (row?.kind !== "agent") throw new Error(`alice's Inbox lists no Agent row for ${root}`);
      return [
        agentRowId(root),
        { newest_reply: row.reply.id, unread_replies: row.unread_reply_ids },
      ];
    })
  );
}

/** Where a root the row did not write changed its Inbox admission or its unread replies, or, while
 *  it stayed in the window, its unread mark, from one frozen read of the Inbox to the next. */
function unrelatedRootFailures(
  states: readonly FrozenInbox[],
  written: ReadonlySet<string>
): string[] {
  return states.slice(1).flatMap((after, index) => {
    const before = states[index];
    const roots = new Set([...Object.keys(before.members), ...Object.keys(after.members)]);
    return [
      ...[...roots].flatMap((root) =>
        written.has(root) ||
        JSON.stringify(before.members[root] ?? null) === JSON.stringify(after.members[root] ?? null)
          ? []
          : [
              `row: unrelated root ${root}'s Inbox row went from ${JSON.stringify(before.members[root] ?? null)} to ${JSON.stringify(after.members[root] ?? null)} between ${before.at} and ${after.at}`,
            ]
      ),
      ...Object.entries(after.window).flatMap(([root, unread]) =>
        written.has(root) || !(root in before.window) || before.window[root] === unread
          ? []
          : [
              `row: unrelated root ${root}'s unread mark went from ${before.window[root]} to ${unread} between ${before.at} and ${after.at}`,
            ]
      ),
    ];
  });
}

/** Opens the session's live view from the selected conversation's name in the pane, in the app,
 *  with the session's window read held unanswered, so the view draws the app's own list of the
 *  session's conversations. Answers the roots of `known` it draws, once they are `expected` or the
 *  wait ends, and how many documents the page loaded on the way. Returns once each held read's
 *  answer has reached the page. */
async function liveViewRoots(
  page: Page,
  aliases: Record<string, string>,
  known: readonly string[],
  expected: readonly string[]
): Promise<{ roots: string[]; documents: number }> {
  const windowPath = `/api/v1/agents/${THREAD_SESSION.session_id}/messages`;
  const released = Promise.withResolvers<void>();
  const isWindow = (url: URL) => url.pathname === windowPath && url.search === "";
  const held: Request[] = [];
  const hold = async (route: Route) => {
    held.push(route.request());
    await released.promise;
    await route.fallback();
  };
  await page.route(isWindow, hold);
  let documents = 0;
  const loaded = () => {
    documents += 1;
  };
  page.on("domcontentloaded", loaded);
  let roots: string[] = [];
  try {
    await inboxPane(page)
      .locator(conversationNameSelector(THREAD_SESSION.session_id))
      .first()
      .click();
    await expect(page).toHaveURL(new RegExp(`/agents/${THREAD_SESSION.session_id}/live`));
    await expect
      .poll(async () => {
        const drawn = await page.evaluate(() =>
          [...document.querySelectorAll("[data-message-id], [data-dispatch-turn]")].flatMap(
            (node) =>
              [
                node.getAttribute("data-message-id"),
                node.getAttribute("data-dispatch-turn"),
              ].filter((id): id is string => id !== null)
          )
        );
        // A stored message's turn carries its id under the live view's key prefix.
        const ids = drawn.map((id) =>
          id.startsWith(DISPATCH_TURN_PREFIX) ? id.slice(DISPATCH_TURN_PREFIX.length) : id
        );
        roots = [...new Set(ids.map((id) => aliases[id] ?? id))]
          .filter((id) => known.includes(id))
          .sort();
        return roots;
      })
      .toEqual([...expected].sort())
      .catch(() => undefined);
  } finally {
    page.off("domcontentloaded", loaded);
    released.resolve();
    await page.unroute(isWindow, hold);
  }
  for (const request of held) await (await request.response())?.finished();
  return { roots, documents };
}

// SLOW(>=2s): the candidate retains an evicted root while a frozen base page supplies a nonempty, same-reader live-update control, or two pages of one build take the same updates.
test("selected conversation: frozen oracle, scoped reads and equal-delivery updates", async ({
  browser,
}, info) => {
  test.skip(binaryB === undefined, "the selected proof runs with the frozen B server and page");
  // A candidate page shows the evicted root and a base page the cloned control in B's window, so
  // a pair of one build shows one conversation on both pages. Only a candidate page reads the
  // evicted root, so the retention proof's own checks run where the selected page is the
  // candidate's; every pairing's updates are checked as pairs.
  await withSelectedFixture(browser, info, SEATS, async (fixture) => {
    const { seats, page, context, thread, seed, writer, control, paint } = fixture;
    if (control === null || paint === null)
      throw new Error("the relative update proof needs its native-paint base control");
    const shown = [
      seats.selected === "a" ? thread : control.thread,
      seats.control === "a" ? thread : control.thread,
    ] as const;
    const view = { ...fixture, thread: shown[0] };
    const capture = watchConversationReads(page, shown[0], seed.aliases);
    const controlCapture = watchConversationReads(control.page, shown[1], seed.aliases);
    const windows = [await frozenConversationWindow(context, seed.aliases)];
    const sentMarks = watchReadMarks(page);
    const oracleReads: { at: number; read: ConversationStage["authoritative"] }[] = [];
    const noteRead = (read: ConversationStage["authoritative"]) => {
      oracleReads.push({ at: Date.now(), read });
      return read;
    };
    const written = new Set([
      seed.aliases[thread.id] ?? thread.id,
      seed.aliases[control.thread.id] ?? control.thread.id,
    ]);
    let sentMembers: string[] = [];
    const initial = await agentRootWindow(thread.id, "b");
    expect(initial.position).toBeGreaterThanOrEqual(50);
    expect(initial.unread).toBe(true);
    const selectedEvents = await paint.stages.run("retention/selected-event-hook", () =>
      holdConversationEvents(page)
    );
    const controlEvents = await paint.stages.run("retention/control-event-hook", () =>
      holdConversationEvents(control.page)
    );
    await Promise.all(
      [page, control.page].map((tab) => installRegistryHold(tab, THREAD_SESSION.session_id))
    );
    // The seeded positive control's build reads the pair's launch index from the page.
    const pairIndex = Number(process.env.DISPATCH_E2E_PAIR_OFFSET ?? 0) + info.repeatEachIndex;
    await Promise.all(
      [page, control.page].map((tab) =>
        tab.addInitScript(
          (index) => Reflect.set(window, "__dispatchE2EPairIndex", index),
          pairIndex
        )
      )
    );
    await Promise.all([page, control.page].map((tab) => observePairPage(tab)));
    const selectedMark = await paint.stages.run("retention/selected-read-mark-hook", () =>
      holdAgentReadMark(page)
    );
    const controlMark = await paint.stages.run("retention/control-read-mark-hook", () =>
      holdAgentReadMark(control.page)
    );
    await Promise.all(
      [page, control.page].map((tab, side) =>
        paint.stages.run(`retention/${side}/navigation`, () => tab.goto("/?assignee=everyone"))
      )
    );
    await Promise.all([
      watchConversation(page, shown[0], seed.aliases),
      watchConversation(control.page, shown[1], seed.aliases),
    ]);
    await paint.stages.run(
      "retention/paired-open",
      () => openPairedParityThreads(paint, seed, shown),
      30_000
    );
    await Promise.all(
      [page, control.page].map((tab, side) =>
        paint.stages.run(`retention/${side}/expand`, () =>
          paint.whilePumping(async () => {
            const own = shown[side];
            paint.stages.observe(`retention/${side}/fold`, await expandThread(tab, own));
            paint.stages.observe(
              `retention/${side}/drawn`,
              await drawnThreadIds(tab, seed.aliases)
            );
            await inboxPane(tab)
              .locator("[data-inbox-thread-turn]")
              .last()
              .scrollIntoViewIfNeeded();
          })
        )
      )
    );
    const stages: ConversationStage[] = [await currentStage("selected", view)];
    noteRead(stages[0].authoritative);
    const selectedPayload = (await paint.stages.run("retention/selected-read-mark-arrival", () =>
      paint.whilePumping(() => selectedMark.arrived)
    )) as { read_replies: string[] };
    const controlPayload = (await paint.stages.run("retention/control-read-mark-arrival", () =>
      paint.whilePumping(() => controlMark.arrived)
    )) as { read_replies: string[] };
    expect(selectedPayload.read_replies.map((id) => seed.aliases[id] ?? id).sort()).toEqual(
      stages[0].authoritative.turns
        .filter((turn) => turn.unread)
        .map((turn) => turn.id)
        .sort()
    );
    const oldControl = await readAuthoritativeConversation(
      control.context,
      "alice",
      shown[1],
      seed.aliases,
      frozenThreadBase()
    );
    expect(controlPayload.read_replies.map((id) => seed.aliases[id] ?? id).sort()).toEqual(
      oldControl.turns
        .filter((turn) => turn.unread)
        .map((turn) => turn.id)
        .sort()
    );
    const inboxes = [await frozenInbox(context, seed.aliases, "before the first read mark")];
    await Promise.all([selectedMark.release(), controlMark.release()]);
    await paint.stages.run("retention/read-mark-unroute", () =>
      Promise.all([selectedMark.stop(), controlMark.stop()])
    );
    stages.push(await currentStage("read", view));
    noteRead(stages[stages.length - 1].authoritative);
    if (seats.selected === "a") expect((await agentRootWindow(thread.id, "b")).position).toBe(-1);
    windows.push(await frozenConversationWindow(context, seed.aliases));
    // The edit attempt goes to the selected seat's server on the conversation the selected page
    // shows, so each pairing judges its own builds' refusal.
    const refused = await context.request.patch(`/api/v1/messages/${view.thread.id}`, {
      headers: {
        Origin: new URL(baseUrl).origin,
        "Idempotency-Key": randomUUID(),
        [processPinHeader]: seats.selected,
      },
      data: { body: "An attempted edit of the selected old conversation." },
    });
    const answeredBy = (
      JSON.parse(refused.headers()[responseAttributionHeader.toLowerCase()] ?? "null") as {
        process?: string;
      } | null
    )?.process;
    const editSeat = seatDifferences(
      "the edit attempt was answered by",
      seats.selected,
      `process ${seats.selected}`,
      answeredBy === undefined ? null : `process ${answeredBy}`
    );
    expect(refused.status()).toBe(409);
    expect(await refused.json()).toMatchObject({ code: "NOT_AN_ISSUE_MESSAGE" });
    stages.push(await currentStage("edit-refused", view));
    noteRead(stages[stages.length - 1].authoritative);
    const draft = "Draft kept through selected conversation updates.";
    if (process.env.DISPATCH_E2E_THREAD_PAINT_TRACE === "1")
      await paint.stages.run("retention/trace-start", () =>
        paint.startTrace(info, "retention-trace")
      );
    for (const [role, tab] of paint.seated([
      ["selected", page],
      ["control", control.page],
    ] as const))
      await paint.stages.run(`retention/${role}-draft`, () =>
        paint.whilePumping(() => keepDraft(tab, draft))
      );
    const before = await paint.stages.run("retention/initial-interaction", () =>
      paint.whilePumping(() => conversationInteraction(page))
    );
    let reloads = 0;
    for (const tab of [page, control.page])
      tab.on("framenavigated", (frame) => {
        if (frame === tab.mainFrame()) reloads += 1;
      });
    const updates: RelativeConversationUpdate[] = [];
    const paintRuntime = {
      version: paint.version,
      browserVersion: paint.browserVersion,
      flags: [...PAINT_BROWSER_FLAGS],
      frameIntervalMs: PAINT_FRAME_INTERVAL_MS,
    };
    // The row's record from the stages and updates so far. An update that cannot be measured
    // ends the row, but must not take the earlier pairs' records, and their content results,
    // with it. `row` holds the row's own failures, which the judge reads on each pair; every
    // record written before the row finished says so on each pair, so a row cut off after its
    // pairs leaves none of them measured.
    const row: RowResult = { content: [], oracle: [], checks: [...editSeat] };
    const writeRetention = async (finished: boolean): Promise<SelectedConversationProof> => {
      const members = [
        ...new Set([
          ...stages.flatMap((stage) => stage.authoritative.turns.map((turn) => turn.id)),
          ...sentMembers,
        ]),
      ];
      const proof: SelectedConversationProof = {
        kind: "retention",
        reader: "alice",
        root: seed.aliases[shown[0].id],
        stages,
        scope: await capture.finish(members, windows),
        updates,
      };
      const controlScope = await controlCapture.finish(
        [
          ...new Set(
            updates.flatMap((update) => update.controlContent.turns.map((turn) => turn.id))
          ),
        ],
        windows
      );
      await writeParity(info, [
        {
          key: "agent/selected-proof/retention",
          selectedProof: proof,
          row: rowRecord(row, finished),
          evidence: {
            initial,
            marks: normalizedJson(selectedPayload, seed.aliases),
            controlReads: normalizedJson(controlScope, seed.aliases),
            reloads,
            paintRuntime: normalizedJson(paintRuntime, seed.aliases),
          },
        },
      ]);
      return proof;
    };
    try {
      for (const kind of ["refresh", "withdrawal", "registry-rename", "reply"] as const) {
        let selectedKeys: string[] = [];
        let controlKeys: string[] = [];
        const receiptIds: [string[], string[]] = [[], []];
        let mutatedAt: number;
        let rename: Awaited<ReturnType<typeof registryResponsePair>> | undefined;
        let title: string | undefined;
        let replies: readonly [string, string] | undefined;
        expect(await page.evaluate(() => document.visibilityState)).toBe("visible");
        expect(await control.page.evaluate(() => document.visibilityState)).toBe("visible");
        await Promise.all(
          [page, control.page].map((tab) =>
            tab.evaluate(() => Reflect.set(window, "__dispatchE2EDelays", 0))
          )
        );
        if (kind === "registry-rename") {
          const renamedTitle = "Release bot after independent registry update";
          title = renamedTitle;
          rename = await paint.stages.run("retention/registry-hold-arm", () =>
            registryResponsePair(paint, renamedTitle)
          );
          mutatedAt = Date.now();
          await setLiveSessions([{ ...THREAD_SESSION, title }]);
          await expect
            .poll(() => frozenRegistryTitle(context, THREAD_SESSION.session_id))
            .toBe(title);
          await expect.poll(() => rename?.ready()).toBe(true);
        } else {
          selectedEvents.hold();
          controlEvents.hold();
          mutatedAt = Date.now();
          let eventType: string;
          let selectedMessages: string[];
          let controlMessages: string[];
          if (kind === "refresh") {
            const changed = [thread.members[6], control.thread.members[6]];
            await sql(`update messages set body = 'The corresponding reply refreshed.', edited_at = now()
            where id in (${changed.map(sqlLiteral).join(",")})`);
            const trigger = await writeUnrelated(
              writer,
              "An unrelated event refreshes both windows."
            );
            written.add(trigger);
            eventType = "message.created";
            selectedMessages = [trigger];
            controlMessages = [trigger];
          } else if (kind === "withdrawal") {
            await sql(`update messages set body = '', deleted_at = now(), deleted_by = author
            where id in (${[thread.members[7], control.thread.members[7]].map(sqlLiteral).join(",")})`);
            await interruptThreads(
              writer,
              [thread.id, control.thread.id],
              "selected-proof/withdrawal",
              info,
              seed.aliases
            );
            eventType = "message.withdrawn";
            selectedMessages = [shown[0].id];
            controlMessages = [shown[1].id];
          } else {
            // The session answers each conversation's delivery, as its own callback does; a pair
            // of one build shows one conversation on both pages, which takes one reply.
            const body = "A reply to the selected conversation under equal delivery.";
            for (const root of new Set(shown.map((entry) => entry.id)))
              await replyToMessageDelivery(root, { attempt: 1, body }, sessionActor(), {
                followUp: true,
              });
            const answers = [
              await conversationReply(shown[0].id, body),
              await conversationReply(shown[1].id, body),
            ] as const;
            replies = answers;
            for (const [side, id] of answers.entries())
              seed.aliases[id] =
                shown[side].id === thread.id ? "agent/selected-reply" : "control/selected-reply";
            eventType = "message.answered";
            selectedMessages = [shown[0].id, answers[0]];
            controlMessages = [shown[1].id, answers[1]];
          }
          const ofUpdate =
            (messages: string[]) => (event: { type: string; message: string | null }) =>
              event.type === eventType && messages.includes(event.message ?? "");
          await expect
            .poll(() => selectedEvents.events().some(ofUpdate(selectedMessages)))
            .toBe(true);
          await expect
            .poll(() => controlEvents.events().some(ofUpdate(controlMessages)))
            .toBe(true);
          selectedKeys = selectedEvents
            .events()
            .filter(ofUpdate(selectedMessages))
            .map((event) => `${event.type}:corresponding-message`);
          controlKeys = controlEvents
            .events()
            .filter(ofUpdate(controlMessages))
            .map((event) => `${event.type}:corresponding-message`);
          receiptIds[0] = selectedEvents
            .events()
            .filter(ofUpdate(selectedMessages))
            .map((event) => event.id);
          receiptIds[1] = controlEvents
            .events()
            .filter(ofUpdate(controlMessages))
            .map((event) => event.id);
          windows.push(await frozenConversationWindow(context, seed.aliases));
        }
        const expected = noteRead(
          await readAuthoritativeConversation(
            context,
            "alice",
            shown[0],
            seed.aliases,
            frozenThreadBase()
          )
        );
        const baseControl = await readAuthoritativeConversation(
          control.context,
          "alice",
          shown[1],
          seed.aliases,
          frozenThreadBase()
        );
        const update = await measureConversationUpdate(
          info,
          `retention-${kind}`,
          paint,
          "scheduled",
          kind,
          shown,
          seed.aliases,
          [expected, baseControl],
          mutatedAt,
          (releasedAt) => {
            if (rename !== undefined) return rename.release(releasedAt);
            for (const hold of paint.seated([selectedEvents, controlEvents])) hold.release();
          },
          selectedKeys,
          controlKeys,
          receiptIds,
          seats,
          title,
          replies
        );
        if (rename !== undefined) {
          const held = rename;
          await paint.stages.run("retention/registry-hold-stop", () => held.stop());
          update.registryDelivery = rename.sides();
        }
        update.pairIndex = pairIndex;
        update.hookDelays = (await Promise.all(
          [page, control.page].map((tab) =>
            tab.evaluate(() => Number(Reflect.get(window, "__dispatchE2EDelays") ?? 0))
          )
        )) as [number, number];
        if (kind === "refresh")
          await paint.stages.run("retention/trace-stop", () => paint.stopTrace(), 45_000, true);
        const settledAt = await paint.stages.run(
          `retention/${kind}-settle`,
          () =>
            waitForSettledReads(
              paint.pages,
              update.releasedAt + SETTLE_AFTER_RELEASE_MS,
              update.releasedAt + SETTLE_BOUND_MS
            ),
          SETTLE_BOUND_MS + 5_000
        );
        update.settledMs = settledAt === null ? null : settledAt - update.releasedAt;
        const observed = await paint.stages.run(`retention/${kind}-registry-answers`, () =>
          Promise.all(paint.pages.map((tab) => readPairObservation(tab)))
        );
        const readAt = settledAt ?? Date.now();
        update.registryAnswers = {
          selected: freshRegistryAnswer(observed[0].fetches, update.releasedAt, readAt),
          control: freshRegistryAnswer(observed[1].fetches, update.releasedAt, readAt),
        };
        const quietBy = update.releasedAt + SETTLE_BOUND_MS;
        const quiet: boolean[] = [];
        if (title !== undefined) {
          const names = await paint.stages.run(
            `retention/${kind}-names`,
            () =>
              Promise.all(
                paint.pages.map((tab) => readQuietly(() => drawnConversationTitle(tab), quietBy))
              ),
            50_000
          );
          quiet.push(...names.map((name) => name.quiet));
          update.titles = { expected: title, selected: names[0].value, control: names[1].value };
        }
        const afterRead = await readQuietly(
          async () =>
            countedStage(
              await recordConversationStage(
                kind === "withdrawal"
                  ? "withdrawn"
                  : kind === "registry-rename"
                    ? "registry-updated"
                    : kind === "reply"
                      ? "replied"
                      : "refresh",
                view.page,
                view.context,
                "alice",
                view.thread,
                seed.aliases,
                frozenThreadBase()
              )
            ),
          quietBy
        );
        quiet.push(afterRead.quiet);
        const after = afterRead.value;
        stages.push(after.stage);
        noteRead(after.stage.authoritative);
        // A control read that fails after the selected page's stage was read keeps that stage's
        // content result: the pair enters the record with the failure, and the row ends.
        let controlFailure: unknown;
        const controlRead = await readQuietly(
          async () =>
            countedStage(
              await recordConversationStage(
                after.stage.key,
                control.page,
                control.context,
                "alice",
                shown[1],
                seed.aliases,
                frozenThreadBase()
              )
            ),
          quietBy
        ).catch((error: unknown) => {
          controlFailure = error;
          return null;
        });
        const controlAfter = controlRead?.value ?? null;
        if (controlRead !== null) quiet.push(controlRead.quiet);
        if (quiet.includes(false)) update.settledMs = null;
        // What each page drew after the update, where it is not the frozen oracle's, is the
        // pair's content result: the row records it and goes on, so the judge reads it apart
        // from a crash. A disagreement with no drawn difference is the oracle's read holding
        // nothing to compare, which the pair records as its oracle failure, and the row goes on.
        // The pair enters the record only once its selected stage was read: a crash before then
        // leaves it out.
        for (const [side, read, shownThread] of [
          ["selected", after, view.thread],
          ["control", controlAfter, shown[1]],
        ] as const) {
          if (read === null || read.agreed) continue;
          const root = seed.aliases[shownThread.id] ?? shownThread.id;
          const prefix = side === "selected" ? "" : "control: ";
          const drawn = stageContentDifferences(read.stage, "alice", root).map(
            (failure) => prefix + failure
          );
          if (drawn.length === 0)
            update.oracleFailure = [
              ...(update.oracleFailure ?? []),
              ...conversationStageDifferences(read.stage, "alice", root).map(
                (failure) => prefix + failure
              ),
            ];
          else if (side === "selected") update.mismatch = drawn;
          else update.controlMismatch = drawn;
        }
        if (controlAfter === null) {
          update.crashedAfterRead = String(controlFailure);
          updates.push(update);
          throw controlFailure;
        }
        updates.push(update);
        windows.push(await frozenConversationWindow(context, seed.aliases));
        inboxes.push(await frozenInbox(context, seed.aliases, `after the ${kind}`));
      }
      const interaction = await conversationInteraction(page);
      if (JSON.stringify(interaction) !== JSON.stringify(before))
        row.content.push(
          `row: the selected page's draft, caret or fold changed: ${JSON.stringify(before)} -> ${JSON.stringify(interaction)}`
        );
      if (reloads !== 0) row.checks.push(`row: the pages reloaded ${reloads} times`);
      // After the rename and the reply, the kept draft still goes to the selected conversation,
      // under its newest message.
      const lastRead = noteRead(
        await readAuthoritativeConversation(
          context,
          "alice",
          shown[0],
          seed.aliases,
          frozenThreadBase()
        )
      );
      const sent = await paint.stages.run(
        "retention/send-kept-draft",
        () => paint.whilePumping(() => sendKeptDraft(view, draft, lastRead)),
        30_000
      );
      sentMembers = sent.members;
      inboxes.push(await frozenInbox(context, seed.aliases, "after the kept draft was sent"));
      row.content.push(
        ...readMarkFailures(sentMarks, oracleReads, seed.aliases),
        ...unrelatedRootFailures(inboxes, written)
      );
      windows.push(await frozenConversationWindow(context, seed.aliases));
      const lastWindow = windows[windows.length - 1];
      const live = await paint.stages.run(
        "retention/live-view",
        () =>
          paint.whilePumping(() =>
            liveViewRoots(
              page,
              seed.aliases,
              [...new Set([...windows.flat(), seed.aliases[shown[0].id] ?? shown[0].id])],
              lastWindow
            )
          ),
        30_000
      );
      if (JSON.stringify(live.roots) !== JSON.stringify([...lastWindow].sort()))
        row.content.push(
          `row: the live view drew the roots ${JSON.stringify(live.roots)} from the app's own list, not the frozen window's ${JSON.stringify([...lastWindow].sort())}`
        );
      if (live.documents !== 0)
        row.checks.push(
          `row: the page loaded ${live.documents} documents on its way to the live view`
        );
      // The live view marks the session's replies read, which takes an unread root past the
      // newest 50 out of the window its own read is answered with.
      windows.push(await frozenConversationWindow(context, seed.aliases));
      // The other reader opens the conversation the selected page shows, on the selected page's
      // build, so each pairing's other-reader stage is read on its own builds.
      const bob = await browser.newContext();
      fixture.contexts.push(bob);
      await bob.addCookies([
        { name: pagePinCookie, url: baseUrl, value: seats.selected },
        { name: apiPinCookie, url: baseUrl, value: seats.selected },
      ]);
      await signIn(bob, "bob");
      const other = await bob.newPage();
      await other.goto(`/?assignee=everyone&item=${encodeURIComponent(view.thread.row)}`);
      await watchConversation(other, view.thread, seed.aliases);
      // The served markup names its entry chunk before any app code runs, so one read settles it.
      const loaded = await other
        .locator('head > script[type="module"][src^="/assets/"]')
        .getAttribute("src");
      row.checks.push(
        ...seatDifferences(
          "the other reader's page loaded",
          seats.selected,
          entryChunkOf(webDistOf(seats.selected)),
          loaded
        )
      );
      const otherStage = await recordConversationStage(
        "other-reader",
        other,
        bob,
        "bob",
        view.thread,
        seed.aliases,
        frozenThreadBase()
      );
      stages.push(otherStage.stage);
      // Where the selected page is the candidate's, the proof's own stages and scoped reads are
      // the row's failures; elsewhere only the other reader's stage is read against the oracle.
      const root = seed.aliases[view.thread.id] ?? view.thread.id;
      const split =
        seats.selected === "a"
          ? splitRowFailures(
              retentionRowFailures(await writeRetention(false)),
              stages,
              "alice",
              root
            )
          : splitRowFailures(
              conversationStageDifferences(otherStage.stage, "alice", root),
              [otherStage.stage],
              "alice",
              root
            );
      row.content.push(...split.content);
      row.oracle.push(...split.oracle);
      row.checks.push(...split.checks);
    } catch (error) {
      // The row fails with its own error, which each of its recorded pairs carries; a failure to
      // write the partial record must not hide it.
      failRow(row, error);
      await writeRetention(false).catch(() => undefined);
      throw error;
    }
    fixture.onCleanupFailure = async (errors) => {
      for (const error of errors) failRow(row, error);
      await writeRetention(true);
    };
    const proof = await writeRetention(true);
    expect(row).toEqual({ content: [], oracle: [], checks: [] });
    expect(
      seats.selected === "a"
        ? selectedProofPartDifferences(proof)
        : updates.flatMap((update) =>
            relativeUpdateDifferences(update, "alice", `selected-proof:retention.${update.kind}`)
          )
    ).toEqual([]);
  });
});

for (const kind of ["stale-selected", "stale-list"] as const) {
  // SLOW(>=2s): real marks evict an unread root, then a precomputed response is delivered after newer selected content without reselecting.
  test(`selected conversation: computed ${kind} response is delivered last`, async ({
    browser,
  }, info) => {
    test.skip(binaryB === undefined, "the selected proof requires the frozen B content oracle");
    await withSelectedFixture(browser, info, null, async (fixture) => {
      const { page, context, writer, seed, thread } = fixture;
      const capture = watchConversationReads(page, thread, seed.aliases);
      const windows = [await frozenConversationWindow(context, seed.aliases)];
      const events = await holdConversationEvents(page);
      const marks = await holdAgentReadMark(page);
      const sentMarks = watchReadMarks(page);
      const oracleReads: { at: number; read: ConversationStage["authoritative"] }[] = [];
      const noteRead = (read: ConversationStage["authoritative"]) => {
        oracleReads.push({ at: Date.now(), read });
        return read;
      };
      const written = new Set([
        seed.aliases[thread.id] ?? thread.id,
        ...(kind === "stale-selected" ? fixture.newer : []),
      ]);
      await openSelected(fixture);
      noteRead((await currentStage("selected", fixture)).authoritative);
      await marks.arrived;
      const inboxes = [await frozenInbox(context, seed.aliases, "before the first read mark")];
      const firstMarkedAt = await marks.release();
      noteRead((await currentStage("read", fixture)).authoritative);
      expect((await agentRootWindow(thread.id, "b")).position).toBe(-1);
      windows.push(await frozenConversationWindow(context, seed.aliases));
      const messagePath = `/api/v1/agents/${THREAD_SESSION.session_id}/messages`;
      const isWindow = (url: URL) => url.pathname === messagePath && url.search === "";
      const isSelected = (url: URL) =>
        url.pathname === messagePath && url.searchParams.get("root") === thread.id;
      let markedAt = firstMarkedAt;
      let held: ComputedConversationRead;
      let old: ConversationStage["authoritative"];
      let computed: { value: unknown; computedAt: number };
      if (kind === "stale-selected") {
        held = await holdComputedConversationRead(page, isSelected);
        written.add(
          await writeUnrelated(writer, "Refresh the omitted root before computing its old answer.")
        );
        computed = await held.arrived();
        old = noteRead(
          await readAuthoritativeConversation(
            context,
            "alice",
            thread,
            seed.aliases,
            frozenThreadBase()
          )
        );
        windows.push(await frozenConversationWindow(context, seed.aliases));
      } else {
        await whileObservingResponse(
          page,
          (response) => response.request().method() === "GET" && isWindow(new URL(response.url())),
          async () => {
            written.add(
              await writeUnrelated(writer, "Prepare a cached window that omits the selected root.")
            );
          }
        );
        noteRead((await currentStage("prepared", fixture)).authoritative);
        const nextMark = await holdAgentReadMark(page);
        events.hold();
        const body = "An unread reply before the computed old list.";
        await replyToMessageDelivery(thread.id, { attempt: 1, body }, sessionActor(), {
          followUp: true,
        });
        const unread = noteRead(
          await readAuthoritativeConversation(
            context,
            "alice",
            thread,
            seed.aliases,
            frozenThreadBase()
          )
        );
        const reply = unread.turns.find((turn) => turn.body === body);
        if (reply === undefined) throw new Error("the frozen oracle has no new unread reply");
        await sql(`update messages set created_at = '2026-01-01T00:11:00Z'
          where id = ${sqlLiteral(reply.id)}::uuid`);
        expect((await agentRootWindow(thread.id, "b")).position).toBeGreaterThanOrEqual(50);
        held = await holdComputedConversationRead(page, isWindow);
        await expect
          .poll(() =>
            events
              .events()
              .some(
                (event) =>
                  event.type === "message.answered" &&
                  (event.message === thread.id || event.message === reply.id)
              )
          )
          .toBe(true);
        windows.push(await frozenConversationWindow(context, seed.aliases));
        events.release();
        computed = await held.arrived();
        old = noteRead(
          await readAuthoritativeConversation(
            context,
            "alice",
            thread,
            seed.aliases,
            frozenThreadBase()
          )
        );
        const nextPayload = (await nextMark.arrived) as { read_replies: string[] };
        expect(nextPayload.read_replies.map((id) => seed.aliases[id] ?? id).sort()).toEqual(
          old.turns
            .filter((turn) => turn.unread)
            .map((turn) => turn.id)
            .sort()
        );
        markedAt = await nextMark.release();
        expect((await agentRootWindow(thread.id, "b")).position).toBe(-1);
        windows.push(await frozenConversationWindow(context, seed.aliases));
      }
      const oldRows = Array.isArray(computed.value) ? computed.value : [computed.value];
      const oldRow = oldRows.find(
        (row: { message?: { id?: string } }) => row.message?.id === thread.id
      ) as { unread?: boolean } | undefined;
      const membership = conversationMembership(computed.value);
      const returned = returnedConversation(computed.value, thread.id, old, seed.aliases);
      const changedAt = Date.now();
      await sql(`update messages set body = '', deleted_at = now(), deleted_by = author
        where id = ${sqlLiteral(thread.members[7])}::uuid`);
      await interruptThreads(writer, [thread.id], `selected-proof/${kind}`, info, seed.aliases);
      if (kind === "stale-selected") {
        const response = await writer.request.post(messagePath, {
          headers: {
            Origin: new URL(baseUrl).origin,
            "Idempotency-Key": randomUUID(),
            [processPinHeader]: "a",
          },
          data: {
            body: "The newer selected result arrives before the old answer.",
            delivery: "aside",
            in_reply_to: thread.id,
          },
        });
        expect(response.status()).toBe(201);
      }
      const current = noteRead(
        await readAuthoritativeConversation(
          context,
          "alice",
          thread,
          seed.aliases,
          frozenThreadBase()
        )
      );
      windows.push(await frozenConversationWindow(context, seed.aliases));
      const applied = await applyWithoutInteraction(
        info,
        `${kind}/newer-before-release`,
        page,
        thread,
        seed.aliases,
        current,
        changedAt
      );
      const draft = "Draft kept through the late computed response.";
      await keepDraft(page, draft);
      const before = await conversationInteraction(page);
      const releasedAt = Date.now();
      const deliveredAt = await held.release();
      if (kind === "stale-selected") {
        events.hold();
        await sql(`update messages set created_at = now() + interval '1 minute'
          where id in (${fixture.newer.map(sqlLiteral).join(",")})`);
        windows.push(await frozenConversationWindow(context, seed.aliases));
        written.add(
          await writeUnrelated(
            writer,
            "Read the same bounded window after the root leaves it again."
          )
        );
        await expect
          .poll(() => events.events().some((event) => event.type === "message.created"))
          .toBe(true);
        events.release();
        await expect.poll(async () => (await agentRootWindow(thread.id, "b")).position).toBe(-1);
      }
      await applyWithoutInteraction(
        info,
        `${kind}/after-late-response`,
        page,
        thread,
        seed.aliases,
        current,
        deliveredAt
      );
      inboxes.push(await frozenInbox(context, seed.aliases, "after the late delivery"));
      const after = await conversationInteraction(page);
      const finishedAt = Date.now();
      const observations = await conversationObservations(page);
      const sent = await sendKeptDraft(fixture, draft, current);
      const sentState = noteRead(
        await readAuthoritativeConversation(
          context,
          "alice",
          thread,
          seed.aliases,
          frozenThreadBase()
        )
      );
      await applyWithoutInteraction(
        info,
        `${kind}/own-send`,
        page,
        thread,
        seed.aliases,
        sentState,
        finishedAt
      );
      windows.push(await frozenConversationWindow(context, seed.aliases));
      inboxes.push(await frozenInbox(context, seed.aliases, "after the kept draft was sent"));
      const failures = [
        ...readMarkFailures(sentMarks, oracleReads, seed.aliases),
        ...unrelatedRootFailures(inboxes, written),
      ];
      const final = {
        key: kind,
        authoritative: current,
        drawn: (await conversationObservation(page)).drawn,
      };
      final.drawn = observations.at(-1)?.drawn ?? final.drawn;
      const proof: SelectedConversationProof = {
        kind,
        reader: "alice",
        root: seed.aliases[thread.id],
        stages: [final],
        scope: await capture.finish(
          [...new Set([...old.turns.map((turn) => turn.id), ...sent.members])],
          windows
        ),
        stale: {
          old,
          current,
          returned,
          listRoots: membership.roots.map((id) => seed.aliases[id] ?? id),
          oldUnread: oldRow?.unread === true,
          computedAt: computed.computedAt,
          markedAt,
          changedAt,
          appliedAt: applied.at,
          releasedAt,
          deliveredAt,
          finishedAt,
          before,
          after,
          expectedParent: sent.expectedParent,
          actualParent: sent.actualParent,
          observations,
        },
      };
      const lastWindow = windows[windows.length - 1];
      const live = await liveViewRoots(
        page,
        seed.aliases,
        [...new Set([...windows.flat(), seed.aliases[thread.id] ?? thread.id])],
        lastWindow
      );
      if (JSON.stringify(live.roots) !== JSON.stringify([...lastWindow].sort()))
        failures.push(
          `row: the live view drew the roots ${JSON.stringify(live.roots)} from the app's own list, not the frozen window's ${JSON.stringify([...lastWindow].sort())}`
        );
      if (live.documents !== 0)
        failures.push(
          `row: the page loaded ${live.documents} documents on its way to the live view`
        );
      await writeParity(info, [
        {
          key: `agent/selected-proof/${kind}`,
          selectedProof: proof,
          evidence: normalizedJson({ marks: sentMarks, inboxes, live, failures }, seed.aliases) as {
            [key: string]: Json;
          },
        },
      ]);
      expect(selectedProofPartDifferences(proof)).toEqual([]);
      expect(failures).toEqual([]);
    });
  });
}

/** What each failure row does to the selected conversation's read, as its title says it. */
const FAILURE_STEP: Record<SelectedFailure, string> = {
  unavailable: "an unavailable read",
  deleted: "a deleted root",
  "admission-removed": "the reader's Inbox admission removed",
  "access-lost": "a read refused for lost access",
};

/** Each live failure's answer to a page's reads of its conversation. `access-lost` is the
 *  refusal both builds' `listAgentMessages` writes, by root and for the window alike, for a
 *  reader it no longer knows (`actingPerson`, `writeAuthenticationError`): `NO_IDENTITY` at 401,
 *  encoded as `WriteJSON` encodes it. */
const LIVE_REFUSALS: Partial<Record<SelectedFailure, { status: number; body: string }>> = {
  unavailable: {
    status: 503,
    body: JSON.stringify({ code: "ENVOY_UNAVAILABLE", error: "Envoy is unavailable" }),
  },
  "access-lost": {
    status: 401,
    body: `${JSON.stringify({ code: "NO_IDENTITY", error: "unauthorized" })}\n`,
  },
};

for (const form of SELECTED_FAILURES) {
  // SLOW(>=2s): real marks evict an unread root beside a base page's control, both pages' refresh is held and sampled, the read then fails on both, the older answer is delivered and the follow-up read the refetch hold queued draws the failure.
  test(`selected conversation: a held refresh draws as the base control does, then ${FAILURE_STEP[form]}: the older answer is delivered last, before the follow-up read the refetch hold queues, and every view and draft after draws as the base control does`, async ({
    browser,
  }, info) => {
    test.skip(binaryB === undefined, "the selected proof requires the frozen B content oracle");
    await withSelectedFixture(
      browser,
      info,
      CANDIDATE_BASE,
      async (fixture) => {
        const { page, context, writer, seed, thread, control } = fixture;
        if (control === null) throw new Error("the failure proof needs its base control");
        const sides = [
          { page, context, thread },
          { page: control.page, context: control.context, thread: control.thread },
        ] as const;
        const messagePath = `/api/v1/agents/${THREAD_SESSION.session_id}/messages`;
        // The candidate draws the evicted root from its read by root, the base its control from
        // the window.
        const reads = [
          (url: URL) => url.pathname === messagePath && url.searchParams.get("root") === thread.id,
          (url: URL) => url.pathname === messagePath && url.search === "",
        ] as const;
        const live = LIVE_REFUSALS[form];
        let refusing = false;
        for (const [side, entry] of sides.entries())
          await entry.page.route(reads[side], (route) =>
            refusing && live !== undefined && route.request().method() === "GET"
              ? route.fulfill({
                  status: live.status,
                  contentType: "application/json",
                  body: live.body,
                })
              : route.fallback()
          );
        // Each page's reads of its conversation, each with when it was sent, when its answer
        // finished and the status it was answered with, in the order the page sent them.
        const sent: { request: Request; at: number; finishedAt?: number; status?: number }[][] = [
          [],
          [],
        ];
        for (const [side, entry] of sides.entries()) {
          const of = (request: Request) => sent[side].find((read) => read.request === request);
          entry.page.on("request", (request) => {
            if (request.method() === "GET" && reads[side](new URL(request.url())))
              sent[side].push({ request, at: Date.now() });
          });
          entry.page.on("response", (response) => {
            const read = of(response.request());
            if (read !== undefined) read.status = response.status();
          });
          entry.page.on("requestfinished", (request) => {
            const read = of(request);
            if (read !== undefined) read.finishedAt = Date.now();
          });
        }
        // The selected page's answers of the session's list, each with the roots it holds.
        const listed: { at: number; roots: string[] }[] = [];
        page.on("response", async (response) => {
          if (response.request().method() !== "GET" || !reads[1](new URL(response.url()))) return;
          const value: unknown = await response.json().catch(() => null);
          if (Array.isArray(value))
            listed.push({
              at: Date.now(),
              roots: conversationMembership(value).roots.map((id) => seed.aliases[id] ?? id),
            });
        });
        const events = await Promise.all(sides.map((entry) => holdConversationEvents(entry.page)));
        const capture = watchConversationReads(page, thread, seed.aliases);
        const windows = [await frozenConversationWindow(context, seed.aliases)];
        const marks = await Promise.all(sides.map((entry) => holdAgentReadMark(entry.page)));
        await openSelected(fixture);
        await control.page.goto("/?assignee=everyone");
        await watchConversation(control.page, control.thread, seed.aliases);
        await openParityThread(control.page, seed, control.thread);
        await expandThread(control.page, control.thread);
        await inboxPane(control.page)
          .locator("[data-inbox-thread-turn]")
          .last()
          .scrollIntoViewIfNeeded();
        const stagesOf = (key: string) =>
          Promise.all(
            sides.map((entry) =>
              recordConversationStage(
                key,
                entry.page,
                entry.context,
                "alice",
                entry.thread,
                seed.aliases,
                frozenThreadBase()
              )
            )
          );
        const agreements: [string, boolean][] = [];
        const note = (key: string, read: Awaited<ReturnType<typeof stagesOf>>) => {
          for (const [side, entry] of read.entries())
            agreements.push([`${key}/${side === 0 ? "candidate" : "control"}`, entry.agreed]);
          return read;
        };
        note("selected", await stagesOf("selected"));
        await Promise.all(marks.map((mark) => mark.arrived));
        await Promise.all(marks.map((mark) => mark.release()));
        await Promise.all(marks.map((mark) => mark.stop()));
        const read = note("read", await stagesOf("read"));
        expect((await agentRootWindow(thread.id, "b")).position).toBe(-1);
        expect((await agentRootWindow(control.thread.id, "b")).position).toBeGreaterThanOrEqual(0);
        windows.push(await frozenConversationWindow(context, seed.aliases));
        const draft = "Draft kept through the failed read.";
        for (const entry of sides) await keepDraft(entry.page, draft);
        // Each page's refresh is held unanswered, and the older answer it computes kept: the next
        // read each page sends once its hold is in place is the held one.
        const held = await Promise.all(
          sides.map((entry, side) => holdComputedConversationRead(entry.page, reads[side]))
        );
        const heldAt = sent.map((list) => list.length);
        await writeUnrelated(writer, "A newer unrelated conversation refreshes both pages.");
        const computed = await Promise.all(held.map((hold) => hold.arrived()));
        const heldRequests = sent.map((list, side) => {
          const request = list[heldAt[side]]?.request;
          if (request === undefined) throw new Error("a page's held read was not seen sent");
          return request;
        });
        windows.push(await frozenConversationWindow(context, seed.aliases));
        const heldView = (observation: ConversationObservation) =>
          JSON.stringify({
            pending: observation.drawn.pending,
            unavailable: observation.drawn.unavailable,
            turns: observation.drawn.turns.map(({ id: _id, ...turn }) => turn),
            interaction: observation.interaction ?? null,
          });
        let heldSamples: ConversationObservation[] = [];
        await expect
          .poll(async () => {
            heldSamples = await Promise.all(
              sides.map((entry) => conversationObservation(entry.page))
            );
            return heldView(heldSamples[0]) === heldView(heldSamples[1]);
          })
          .toBe(true)
          .catch(() => undefined);
        // The current read fails in the form under test.
        const roots = [thread.id, control.thread.id];
        const bodies = await Promise.all(
          roots.map((root) => sql(`select body from messages where id = ${sqlLiteral(root)}::uuid`))
        );
        const oracleBefore = await readAuthoritativeConversation(
          context,
          "alice",
          thread,
          seed.aliases,
          frozenThreadBase()
        );
        const lastListed = listed.at(-1) ?? { at: Number.NaN, roots: [] };
        const changedAt = Date.now();
        if (live !== undefined) refusing = true;
        else if (form === "deleted")
          await sql(`update messages set body = '', deleted_at = now(), deleted_by = author
            where id in (${roots.map(sqlLiteral).join(",")})`);
        else
          expect(
            (
              await dismissInbox({
                seen_replies: await seenAgentRows(roots),
                threads: roots.map(agentRowId),
              })
            ).dismissed
          ).toBe(2);
        const oracle = await Promise.all(
          sides.map((entry) =>
            readAuthoritativeConversation(
              entry.context,
              "alice",
              entry.thread,
              seed.aliases,
              frozenThreadBase()
            )
          )
        );
        // The selected page reads the window on every change below, so each state it can be
        // answered in is frozen too.
        windows.push(await frozenConversationWindow(context, seed.aliases));
        const rootRead = await context.request.get(`${messagePath}?root=${thread.id}`, {
          headers: { [processPinHeader]: "b", "Dispatch-Trees": "1" },
        });
        const rootAnswer = {
          status: rootRead.status(),
          roots: conversationMembership(
            rootRead.status() === 200 ? await rootRead.json() : []
          ).roots.map((id) => seed.aliases[id] ?? id),
        };
        // Removing the reader's Inbox admission leaves the read itself as it was (ruling Q6):
        // the row records the frozen base's read before and after it, and what each page drew.
        if (form === "admission-removed")
          await attachJson(
            info,
            "admission-removed-read",
            normalizedJson(
              {
                before: oracleBefore,
                after: oracle[0],
                rootAnswer,
                drawn: await Promise.all(
                  sides.map(async (entry) => (await conversationObservation(entry.page)).drawn)
                ),
              },
              seed.aliases
            )
          );
        // Neither build sends a read of a query while one of it is out (`DispatchQueryClient`'s
        // refetch, `web/src/api/query-client.ts`, held to it by `query-client.test.ts`), so no page
        // can draw the failure before its held read is let go: the refresh queued now waits behind
        // that read, the older answer is delivered last, and the follow-up read it lets go reads
        // the failure.
        for (const entry of events) entry.hold();
        const queued = await writeUnrelated(writer, "Read the conversation again once it fails.");
        await expect
          .poll(() =>
            events.every((entry) =>
              entry
                .events()
                .some((event) => event.type === "message.created" && event.message === queued)
            )
          )
          .toBe(true);
        for (const entry of events) entry.release();
        const queuedAt = Date.now();
        windows.push(await frozenConversationWindow(context, seed.aliases));
        const releasedAt = Date.now();
        await Promise.all(held.map((hold) => hold.release()));
        // An unavailable read is asked twice more before the page shows an error (`queryRetry`).
        const followUps = (side: number) =>
          sent[side].filter((entry, index) => index > heldAt[side] && entry.status !== undefined);
        for (const side of [0, 1] as const) {
          const followed = expect
            .poll(() => followUps(side).length, { timeout: 15_000 })
            .toBeGreaterThanOrEqual(form === "unavailable" ? 3 : 1);
          // A dismissal leaves the read as it was, so a page may read nothing after its held
          // answer: the row records what each build sent rather than requiring a read.
          if (form === "admission-removed") await followed.catch(() => undefined);
          else await followed;
        }
        let failedViews = [
          conversationFailureView(heldSamples[0].drawn),
          conversationFailureView(heldSamples[1].drawn),
        ];
        await expect
          .poll(async () => {
            const observed = await Promise.all(
              sides.map((entry) => conversationObservations(entry.page))
            );
            failedViews = observed.map((list, side) =>
              conversationFailureView((list.at(-1) ?? heldSamples[side]).drawn)
            );
            return JSON.stringify(failedViews[0]) === JSON.stringify(failedViews[1]);
          })
          .toBe(true)
          .catch(() => undefined);
        const failedInteraction = await Promise.all(
          sides.map((entry) => conversationInteraction(entry.page))
        );
        const finishedAt = Date.now();
        const observations = await Promise.all(
          sides.map((entry) => conversationObservations(entry.page))
        );
        const heldReads = await Promise.all(
          heldRequests.map(async (request, side) => {
            const response = await request.response();
            const attribution = JSON.parse(
              response?.headers()[responseAttributionHeader.toLowerCase()] ?? "null"
            ) as { id?: string; process?: string } | null;
            const url = new URL(request.url());
            return {
              id: attribution?.id ?? "",
              process: attribution?.process ?? null,
              path: `${url.pathname}${url.search}`.replaceAll(
                thread.id,
                seed.aliases[thread.id] ?? thread.id
              ),
              status: response?.status() ?? 0,
              computedAt: computed[side].computedAt,
              deliveredAt: sent[side][heldAt[side]].finishedAt ?? Number.NaN,
              reads: sent[side]
                .filter((entry, index) => index > heldAt[side] && entry.at <= finishedAt)
                .map((entry) => ({ sentAt: entry.at, status: entry.status ?? null })),
            };
          })
        );
        // What the Job's log joins each held read's server line by: the route's line names no
        // query and no process, so it is found by its time between these two, and by its size.
        const heldLog = await Promise.all(
          heldRequests.map(async (request, side) => ({
            side: side === 0 ? "selected" : "control",
            id: heldReads[side].id,
            process: heldReads[side].process,
            sentAt: sent[side][heldAt[side]].at,
            computedAt: computed[side].computedAt,
            bytes: (await (await request.response())?.body())?.length ?? null,
          }))
        );
        // The failure ends, a member is edited, and each page draws the frozen oracle's read again.
        if (live !== undefined) refusing = false;
        else if (form === "deleted")
          for (const [index, root] of roots.entries())
            await sql(`update messages set body = ${sqlLiteral(bodies[index])}, deleted_at = null,
              deleted_by = null where id = ${sqlLiteral(root)}::uuid`);
        else {
          await dismissInbox({ restore: true, threads: roots.map(agentRowId) });
          // A reader whose admission comes back opens the thread again as the row first did.
          for (const entry of sides) {
            await openParityThread(entry.page, seed, entry.thread);
            await expandThread(entry.page, entry.thread);
          }
        }
        windows.push(await frozenConversationWindow(context, seed.aliases));
        await sql(`update messages set body = 'A member edited after the failure.', edited_at = now()
          where id in (${sides.map((entry) => sqlLiteral(entry.thread.members[6])).join(",")})`);
        await writeUnrelated(writer, "Read the conversation once its failure ends.");
        const recovered = note("recovered", await stagesOf("recovered"));
        let recoveredInteraction = failedInteraction;
        await expect
          .poll(async () => {
            recoveredInteraction = await Promise.all(
              sides.map((entry) => conversationInteraction(entry.page))
            );
            return (
              JSON.stringify(recoveredInteraction[0]) === JSON.stringify(recoveredInteraction[1])
            );
          })
          .toBe(true)
          .catch(() => undefined);
        windows.push(await frozenConversationWindow(context, seed.aliases));
        const old = sides.map((entry, side) =>
          returnedConversation(
            computed[side].value,
            entry.thread.id,
            read[side].stage.authoritative,
            seed.aliases
          )
        );
        const proof: SelectedConversationProof = {
          kind: form,
          reader: "alice",
          root: seed.aliases[thread.id],
          stages: [recovered[0].stage],
          scope: await capture.finish(
            [
              ...new Set(
                [read[0], recovered[0]].flatMap((entry) =>
                  entry.stage.authoritative.turns.map((turn) => turn.id)
                )
              ),
            ],
            windows
          ),
          failure: {
            held: { selected: heldSamples[0], control: heldSamples[1] },
            heldReads: { selected: heldReads[0], control: heldReads[1] },
            listed: lastListed,
            old: { selected: old[0], control: old[1] },
            oracle: { selected: oracle[0], control: oracle[1] },
            rootAnswer,
            answered: { selected: failedViews[0], control: failedViews[1] },
            changedAt,
            queuedAt,
            releasedAt,
            finishedAt,
            interaction: {
              failed: { selected: failedInteraction[0], control: failedInteraction[1] },
              recovered: { selected: recoveredInteraction[0], control: recoveredInteraction[1] },
            },
            observations: { selected: observations[0], control: observations[1] },
          },
        };
        if (form === "admission-removed") {
          const drawnSince = await Promise.all(
            sides.map((entry) => conversationObservations(entry.page))
          );
          await attachJson(
            info,
            "admission-removed-after-release",
            normalizedJson(
              {
                // The compare lets this form's sequences drop a bracketed pending view of at
                // most 34 ms, which run oc-accept2 drew on the control and oc-accept3 on the
                // candidate.
                pendingRule:
                  "a pending view of at most 34 ms between two views both pages draw in that order is not compared: run oc-accept2 drew one on the control, oc-accept3 on the candidate",
                pages: sides.map((_, side) => ({
                  side: side === 0 ? "selected" : "control",
                  reads: sent[side].slice(heldAt[side]).map((entry, index) => {
                    const url = new URL(entry.request.url());
                    return {
                      held: index === 0,
                      path: `${url.pathname}${url.search}`,
                      sentAt: entry.at,
                      finishedAt: entry.finishedAt ?? null,
                      status: entry.status ?? null,
                    };
                  }),
                  drawn: drawnSince[side]
                    .filter((observation) => observation.at >= releasedAt)
                    .map((observation) => ({
                      at: observation.at,
                      root: observation.drawn.root,
                      selected: observation.drawn.selected,
                      ...conversationFailureView(observation.drawn),
                      interaction: observation.interaction ?? null,
                    })),
                })),
              },
              seed.aliases
            )
          );
        }
        await writeParity(info, [
          {
            key: `agent/selected-proof/${form}`,
            selectedProof: proof,
            evidence: normalizedJson({ agreements, heldLog }, seed.aliases) as {
              [key: string]: Json;
            },
          },
        ]);
        expect(agreements.filter(([, agreed]) => !agreed).map(([key]) => key)).toEqual([]);
        expect(selectedProofPartDifferences(proof)).toEqual([]);
      },
      false
    );
  });
}

/** The thread containers and turns `page`'s pane draws, by alias, in document order. */
function drawnThreadIds(
  page: Page,
  aliases: Record<string, string>
): Promise<{ threads: string[]; turns: string[] }> {
  return inboxPane(page).evaluate((pane, aliases) => {
    const ids = (attribute: string) =>
      [...pane.querySelectorAll(`[${attribute}]`)].map((element) => {
        const id = element.getAttribute(attribute) ?? "";
        return aliases[id] ?? id;
      });
    return { threads: ids("data-inbox-thread"), turns: ids("data-inbox-thread-turn") };
  }, aliases);
}

async function measureConversationUpdate(
  info: TestInfo,
  key: string,
  paint: ControlledPaintPair,
  readStart: ReadStart,
  kind: RelativeConversationUpdate["kind"],
  threads: readonly [ParityThread, ParityThread],
  aliases: Record<string, string>,
  expected: readonly [ConversationStage["authoritative"], ConversationStage["authoritative"]],
  mutatedAt: number,
  release: (releasedAt: number) => unknown,
  selectedEvents: string[],
  controlEvents: string[],
  receiptIds: readonly [string[], string[]],
  seats: PairSeats,
  title?: string,
  replies?: readonly [string, string]
): Promise<RelativeConversationUpdate> {
  const censuses: (() => Promise<Json>)[] = [];
  for (const side of [0, 1] as const) {
    const turn =
      kind === "withdrawal"
        ? threads[side].members[7]
        : kind === "reply" && replies !== undefined
          ? replies[side]
          : threads[side].members[6];
    const pane = inboxPane(paint.pages[side]);
    // A reply lands after the conversation's last turn, so that turn is brought to the top of the
    // pane, as a reply pair's addition's is, to give the reply room in view.
    const target =
      title !== undefined
        ? pane.locator(conversationNameSelector(THREAD_SESSION.session_id)).first()
        : kind === "reply"
          ? pane.locator("[data-inbox-thread-turn]").last()
          : pane.locator(`[data-inbox-thread-turn="${turn}"]`);
    paint.stages.observe(`${key}/${side}/target`, {
      turn: aliases[turn] ?? turn,
      ...(await drawnThreadIds(paint.pages[side], aliases)),
    });
    await paint.stages.run(`${key}/${side}/focus-scroll`, () =>
      paint.whilePumping(() =>
        kind === "reply"
          ? target.evaluate((node) => node.scrollIntoView({ block: "start", behavior: "instant" }))
          : target.scrollIntoViewIfNeeded()
      )
    );
    await paint.stages.run(`${key}/${side}/witness-install`, () =>
      paint.whilePumping(() =>
        preparePaintWitness(
          paint.pages[side],
          expected[side],
          aliases,
          { turn, title: title !== undefined },
          title
        )
      )
    );
    if (process.env.DISPATCH_E2E_THREAD_PAINT_CENSUS === "1")
      censuses.push(
        await paint.stages.run(`${key}/${side}/census-install`, () =>
          paint.whilePumping(() =>
            installElementTimingCensus(paint.pages[side], `[data-inbox-thread-turn="${turn}"]`)
          )
        )
      );
  }
  observeRoutes(paint.stages, `${key}/routes-at-release`, paint.pages);
  const measuring = paint.stages
    .run(
      `${key}/measure`,
      () =>
        measureNativePaint(paint, release, info, key, readStart, async (releasedAt) => {
          const receipts = await Promise.all(
            paint.pages.map((page, side) =>
              title === undefined
                ? readEventReceipt(page, receiptIds[side], releasedAt)
                : readRegistryReceipt(page, THREAD_SESSION.session_id, title, releasedAt)
            )
          );
          return [receipts[0], receipts[1]];
        }),
      30_000
    )
    .finally(() => observeRoutes(paint.stages, `${key}/routes-after-measure`, paint.pages));
  if (censuses.length > 0)
    await attachJson(info, `${key.replaceAll("/", "-")}-element-timing-census`, {
      releasedAt: await measuring.then(
        (result) => result.releasedAt,
        () => null
      ),
      sides: await Promise.all(
        censuses.map((read) => read().catch((error: unknown) => ({ error: String(error) })))
      ),
    });
  const measured = await measuring;
  return {
    kind,
    reader: "alice",
    mutatedAt,
    releasedAt: measured.releasedAt,
    seats,
    readSetup: measured.readSetup,
    observations: measured.observations,
    selected: measured.applications[0],
    control: measured.applications[1],
    selectedContent: expected[0],
    controlContent: expected[1],
    selectedEvents,
    controlEvents,
    selectedResponsePolicy: kind === "registry-rename" ? "held" : "unheld",
    controlResponsePolicy: kind === "registry-rename" ? "held" : "unheld",
    nativePaint: { selected: measured.evidence[0], control: measured.evidence[1] },
    ...(measured.applications.every((application) => application.paintedFrame !== null)
      ? {
          witness: {
            selected: witnessDrawn(measured.states[0].observation, aliases),
            control: witnessDrawn(measured.states[1].observation, aliases),
          },
        }
      : {}),
  };
}

/** A paired page's stage read as `readQuietly` takes it: the read, with its page's reads then in
 *  flight. */
function countedStage(read: Awaited<ReturnType<typeof recordConversationStage>>): {
  value: Awaited<ReturnType<typeof recordConversationStage>>;
  inFlight: number;
} {
  if (read.inFlight === null) throw new Error("the paired page observer is not installed");
  return { value: read, inFlight: read.inFlight };
}

function witnessDrawn(
  observation: ConversationObservation,
  aliases: Record<string, string>
): WitnessDrawn {
  return {
    drawn: aliasConversationDrawn(observation.drawn, aliases),
    title: observation.title ?? null,
  };
}

async function runNativeCalibration(
  browser: Browser,
  info: TestInfo,
  fixtureCount: number,
  kinds: readonly RelativeConversationUpdate["kind"][]
): Promise<void> {
  const diagnostic = paintStages(
    info,
    "native-paint-stages",
    fixtureCount === 1 ? 75_000 : 450_000
  );
  if (binaryB === undefined) throw new Error("calibration requires the frozen B build");
  expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(
    frozenThreadBase()
  );
  const native = await launchPaintBrowsers(diagnostic);
  const writer = await diagnostic.run("calibration/writer-context", () =>
    browser.newContext({ baseURL: baseUrl })
  );
  const pairs: CalibrationPair[] = [];
  const runtimes: unknown[] = [];
  const path = info.outputPath("paint-calibration.json");
  const currentReport = () => ({
    mode:
      fixtureCount === 1 ? "one-pair-instrument-probe" : "identical-build-instrument-diagnostic",
    base: frozenThreadBase(),
    declaredFixtures: fixtureCount,
    declaredPairKinds: fixtureCount * kinds.length,
    flags: [...PAINT_BROWSER_FLAGS],
    frameIntervalMs: PAINT_FRAME_INTERVAL_MS,
    runtimes,
    pairs,
    summary: summarizeCalibration(pairs),
  });
  const saveReport = () => writeFile(path, JSON.stringify(currentReport(), null, 2));
  await saveReport();
  try {
    await diagnostic.run("calibration/writer-cookies", () =>
      writer.addCookies([
        { name: pagePinCookie, url: baseUrl, value: "a" },
        { name: apiPinCookie, url: baseUrl, value: "a" },
      ])
    );
    await diagnostic.run("calibration/sign-in-writer", () => signIn(writer, "alice"));
    const seed = await diagnostic.run(
      "calibration/seed",
      () => seedThreadParity(writer, baseUrl),
      30_000
    );
    for (let fixture = 1; fixture <= fixtureCount; fixture += 1) {
      const contexts: BrowserContext[] = [];
      let paint: ControlledPaintPair | null = null;
      try {
        const aliases = { ...seed.aliases };
        const threads = await diagnostic.run(
          `calibration/${fixture}/clone-conversations`,
          async () =>
            [
              await seedConversationControl(seed.threads.agent, aliases),
              await seedConversationControl(seed.threads.agent, aliases),
            ] as const,
          20_000
        );
        for (const side of [0, 1] as const) {
          for (const id of threads[side].members)
            aliases[id] = `calibration/${fixture}/${side}/${aliases[id] ?? id}`;
          await diagnostic.run(`calibration/${fixture}/${side}/read-marks`, () =>
            sql(`insert into user_agent_reply_read (login, session_id, reply_id)
            select 'alice', ${sqlLiteral(THREAD_SESSION.session_id)}::uuid, id from messages
            where id in (${threads[side].members.map(sqlLiteral).join(",")}) on conflict do nothing`)
          );
          const context = await diagnostic.run(`calibration/${fixture}/${side}/context`, () =>
            native[side].newContext({ baseURL: baseUrl })
          );
          context.setDefaultTimeout(10_000);
          context.setDefaultNavigationTimeout(15_000);
          contexts.push(context);
          await diagnostic.run(`calibration/${fixture}/${side}/cookies`, () =>
            context.addCookies([
              { name: pagePinCookie, url: baseUrl, value: "b" },
              { name: apiPinCookie, url: baseUrl, value: "b" },
            ])
          );
          await diagnostic.run(`calibration/${fixture}/${side}/sign-in`, () =>
            signIn(context, "alice")
          );
          await diagnostic.run(`calibration/${fixture}/${side}/poll-cadence`, () =>
            pollAgentListEvery(context, 1_000)
          );
        }
        paint = await controlledPaintPair([contexts[0], contexts[1]], diagnostic, BASE_BASE.first);
        const measuring = paint;
        runtimes.push({ fixture, version: paint.version, browserVersion: paint.browserVersion });
        const pages = paint.pages;
        const holds = await diagnostic.run(`calibration/${fixture}/event-hooks`, () =>
          Promise.all(pages.map((page) => holdConversationEvents(page)))
        );
        await Promise.all(
          pages.map((page) => installRegistryHold(page, THREAD_SESSION.session_id))
        );
        await Promise.all(pages.map((page) => observePairPage(page)));
        await Promise.all(
          pages.map((page, side) =>
            diagnostic.run(`calibration/${fixture}/${side}/navigation`, () =>
              page.goto("/?assignee=everyone")
            )
          )
        );
        await Promise.all(
          pages.map((page, side) =>
            diagnostic.run(`calibration/${fixture}/${side}/observer`, () =>
              watchConversation(page, threads[side], aliases)
            )
          )
        );
        await diagnostic.run(
          `calibration/${fixture}/paired-open`,
          () => openPairedParityThreads(measuring, seed, [threads[0], threads[1]]),
          30_000
        );
        await Promise.all(
          pages.map((page, side) =>
            diagnostic.run(`calibration/${fixture}/${side}/expand`, () =>
              expandThread(page, threads[side])
            )
          )
        );
        for (const kind of kinds) {
          let rename: Awaited<ReturnType<typeof registryResponsePair>> | undefined;
          let update: RelativeConversationUpdate | null = null;
          const captures = paint.pages.map((page, side) =>
            watchConversationReads(page, threads[side], aliases)
          );
          try {
            await diagnostic.run(
              `calibration/${fixture}/${kind}/exercise`,
              async () => {
                const roots = threads.map((thread) => aliases[thread.id]);
                const window = await frozenConversationWindow(contexts[0], aliases);
                const bothRootsInWindow = roots.every((root) => window.includes(root));
                const keys: [string[], string[]] = [[], []];
                const receiptIds: [string[], string[]] = [[], []];
                let title: string | undefined;
                let mutatedAt: number;
                if (kind === "registry-rename") {
                  title = `Calibration release bot ${fixture}`;
                  rename = await registryResponsePair(measuring, title);
                  mutatedAt = Date.now();
                  await setLiveSessions([{ ...THREAD_SESSION, title }]);
                  await expect.poll(() => rename?.ready()).toBe(true);
                } else {
                  for (const hold of holds) hold.hold();
                  mutatedAt = Date.now();
                  let eventType: string;
                  let messages: readonly string[];
                  if (kind === "refresh") {
                    await sql(`update messages set body = 'The corresponding reply refreshed.', edited_at = now()
                  where id in (${threads.map((thread) => sqlLiteral(thread.members[6])).join(",")})`);
                    const trigger = await writeUnrelated(writer, `Calibration event ${fixture}`);
                    eventType = "message.created";
                    messages = [trigger, trigger];
                  } else {
                    await sql(`update messages set body = '', deleted_at = now(), deleted_by = author
                  where id in (${threads.map((thread) => sqlLiteral(thread.members[7])).join(",")})`);
                    await interruptThreads(
                      writer,
                      threads.map((thread) => thread.id),
                      `paint-calibration-${fixture}`,
                      info,
                      aliases
                    );
                    eventType = "message.withdrawn";
                    messages = threads.map((thread) => thread.id);
                  }
                  for (const side of [0, 1] as const) {
                    await expect
                      .poll(() =>
                        holds[side]
                          .events()
                          .some(
                            (event) => event.type === eventType && event.message === messages[side]
                          )
                      )
                      .toBe(true);
                    keys[side] = holds[side]
                      .events()
                      .filter(
                        (event) => event.type === eventType && event.message === messages[side]
                      )
                      .map((event) => `${event.type}:corresponding-message`);
                    receiptIds[side] = holds[side]
                      .events()
                      .filter(
                        (event) => event.type === eventType && event.message === messages[side]
                      )
                      .map((event) => event.id);
                  }
                }
                const expected = await Promise.all(
                  ([0, 1] as const).map((side) =>
                    readAuthoritativeConversation(
                      contexts[side],
                      "alice",
                      threads[side],
                      aliases,
                      frozenThreadBase()
                    )
                  )
                );
                update = await measureConversationUpdate(
                  info,
                  `calibration-${fixture}-${kind}`,
                  measuring,
                  "quiescent",
                  kind,
                  threads,
                  aliases,
                  [expected[0], expected[1]],
                  mutatedAt,
                  (releasedAt) => {
                    if (rename !== undefined) return rename.release(releasedAt);
                    for (const hold of holds) hold.release();
                  },
                  keys[0],
                  keys[1],
                  receiptIds,
                  BASE_BASE,
                  title
                );
                if (rename !== undefined) {
                  await rename.stop();
                  update.registryDelivery = rename.sides();
                  rename = undefined;
                }
                const afterWindow = await frozenConversationWindow(contexts[0], aliases);
                pairs.push({
                  fixture,
                  kind,
                  update,
                  complete:
                    update.selected.paintedFrame !== null && update.control.paintedFrame !== null,
                  bothRootsInWindow:
                    bothRootsInWindow && roots.every((root) => afterWindow.includes(root)),
                  instrumentFailures: relativeUpdateDeliveryDifferences(update, kind).concat(
                    relativeUpdatePaintDifferences(update, kind)
                  ),
                  error: null,
                });
              },
              60_000
            );
          } catch (error) {
            pairs.push({
              fixture,
              kind,
              update,
              complete: false,
              bothRootsInWindow: false,
              instrumentFailures: [],
              error: String(error),
            });
          } finally {
            if (rename !== undefined) {
              const held = rename;
              await diagnostic
                .run(
                  `calibration/${fixture}/${kind}/release-on-error`,
                  () => held.release(),
                  5_000,
                  true
                )
                .catch(() => undefined);
              await diagnostic
                .run(
                  `calibration/${fixture}/${kind}/registry-hold-stop-on-error`,
                  () => held.stop(),
                  5_000,
                  true
                )
                .catch(() => undefined);
            }
            const record = pairs.find((pair) => pair.fixture === fixture && pair.kind === kind);
            if (record !== undefined) {
              try {
                record.reads = await diagnostic.run(
                  `calibration/${fixture}/${kind}/request-evidence`,
                  () =>
                    Promise.all(
                      captures.map((capture, side) =>
                        capture.finish(
                          threads[side].members.map((id) => aliases[id] ?? id),
                          []
                        )
                      )
                    ),
                  5_000,
                  true
                );
              } catch (error) {
                record.complete = false;
                record.instrumentFailures.push(String(error));
              }
            }
            await saveReport();
          }
        }
      } catch (error) {
        for (const kind of kinds)
          if (!pairs.some((pair) => pair.fixture === fixture && pair.kind === kind))
            pairs.push({
              fixture,
              kind,
              update: null,
              complete: false,
              bothRootsInWindow: false,
              instrumentFailures: [],
              error: String(error),
            });
      } finally {
        if (paint !== null) {
          const stopping = paint;
          await diagnostic
            .run(`calibration/${fixture}/stop`, () => stopping.stop(), 12_000, true)
            .catch(() => undefined);
        }
        await Promise.allSettled(
          contexts.map((context, side) =>
            diagnostic.run(
              `calibration/${fixture}/${side}/close`,
              () => context.close(),
              5_000,
              true
            )
          )
        );
        await saveReport();
      }
    }
  } finally {
    await diagnostic
      .run("calibration/writer-close", () => writer.close(), 5_000, true)
      .catch(() => undefined);
    await diagnostic
      .run(
        "calibration/browser-close",
        () => Promise.all(native.map((browser) => browser.close())),
        5_000,
        true
      )
      .catch(() => undefined);
    await diagnostic.save();
  }
  const report = currentReport();
  await saveReport();
  await info.attach("paint-calibration", { path, contentType: "application/json" });
  expect(pairs).toHaveLength(fixtureCount * kinds.length);
  if (fixtureCount === 1) {
    expect(pairs, JSON.stringify(report, null, 2)).toEqual([
      expect.objectContaining({ complete: true, error: null, instrumentFailures: [] }),
    ]);
    const byKind = Object.values(report.summary.byKind);
    // One pair of identical builds can paint a frame apart: the new content lands just after a
    // commanded frame on either side alike. The delta is recorded, not judged.
    info.annotations.push({
      type: "paint-calibration",
      description: JSON.stringify({
        comparativeProofAvailable: report.summary.comparativeProofAvailable,
        deltasFrames: byKind.flatMap((kind) => kind.deltasFrames),
      }),
    });
    expect(
      byKind.map((kind) => kind.incomplete),
      JSON.stringify(report, null, 2)
    ).toEqual([0]);
  }
}

// SLOW(>=2s): this diagnostic isolates one real frozen-build refresh before the fifteen-pair calibration.
test("selected conversation: one-pair native-paint refresh probe", async ({ browser }, info) => {
  test.skip(
    process.env.DISPATCH_E2E_THREAD_PAINT_PROBE !== "1",
    "opt-in one-pair instrument probe"
  );
  test.setTimeout(120_000);
  await runNativeCalibration(browser, info, 1, ["refresh"]);
});

// SLOW(>=2s): five independent pairs exercise the same native-paint instrument on frozen B/B.
test("selected conversation: identical-build native-paint calibration", async ({
  browser,
}, info) => {
  test.skip(
    process.env.DISPATCH_E2E_THREAD_PAINT_CALIBRATION !== "1",
    "opt-in instrument diagnostic"
  );
  test.setTimeout(600_000);
  await runNativeCalibration(browser, info, 5, ["refresh", "withdrawal", "registry-rename"]);
});

for (const kind of REPLY_PAIR_KINDS) {
  // SLOW(>=2s): both pages open the same stored thread and another client changes its reply while each live event is held, then released together for native paint.
  test(`reply pairs: ${kind}: equal-delivery ${REPLY_PAIR_UPDATES[kind].join(", ")}`, async ({
    browser,
  }, info) => {
    test.skip(binaryB === undefined, "reply pairs require the frozen base server and page");
    if (binaryB === undefined) return;
    expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(
      frozenThreadBase()
    );
    const records = await recordReplyPairs(browser, info, kind, SEATS);
    expect(
      records.flatMap((record) => [
        ...(record.replyPair === undefined
          ? [`${record.key}: missing reply pair`]
          : replyPairDifferences(record.replyPair, record.key, SEATS.selected === SEATS.control)),
        ...(record.row?.content ?? []),
      ])
    ).toEqual([]);
  });

  // SLOW(>=2s): the smallest candidate/base pair isolates a reply addition before the full sequence.
  test(`reply pairs: ${kind}: one-add candidate/base probe`, async ({ browser }, info) => {
    test.skip(
      process.env.DISPATCH_E2E_THREAD_PAINT_PROBE !== "1",
      "opt-in one-add candidate/base probe"
    );
    if (binaryB === undefined) throw new Error("reply pairs require the frozen base");
    expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(
      frozenThreadBase()
    );
    const records = await recordReplyPairs(browser, info, kind, CANDIDATE_BASE, ["add"]);
    expect(
      records.flatMap((record) =>
        record.replyPair === undefined
          ? [`${record.key}: missing reply pair`]
          : replyPairDifferences(record.replyPair, record.key)
      )
    ).toEqual([]);
  });

  // SLOW(>=2s): five independent fixtures measure every reply change on identical frozen pages under the same native-paint protocol.
  test(`reply pairs: ${kind}: identical-build native-paint calibration`, async ({
    browser,
  }, info) => {
    test.skip(
      process.env.DISPATCH_E2E_THREAD_PAINT_CALIBRATION !== "1",
      "opt-in instrument diagnostic"
    );
    test.setTimeout(600_000);
    if (binaryB === undefined) throw new Error("reply calibration requires the frozen base");
    expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(
      frozenThreadBase()
    );
    await calibrateReplyPairs(browser, info, kind, 5);
  });

  // SLOW(>=2s): one fixture isolates this kind's addition on the frozen base before the five-fixture diagnostic.
  test(`reply pairs: ${kind}: one-add identical-build probe`, async ({ browser }, info) => {
    test.skip(
      process.env.DISPATCH_E2E_THREAD_PAINT_PROBE !== "1",
      "opt-in one-fixture instrument probe"
    );
    test.setTimeout(180_000);
    if (binaryB === undefined) throw new Error("reply calibration requires the frozen base");
    expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(
      frozenThreadBase()
    );
    await calibrateReplyPairs(browser, info, kind, 1, ["add"]);
  });
}
