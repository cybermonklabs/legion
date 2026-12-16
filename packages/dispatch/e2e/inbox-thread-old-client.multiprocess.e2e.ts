/** @stack real the base web bundle must open every Inbox thread kind against the candidate server, including its live socket and authenticated reads. */
import { randomUUID } from "node:crypto";
import { readFile, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import type { DatadogRum } from "@datadog/browser-rum-slim";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts/dispatch-api-constants";
import type { Browser, BrowserContext, Page, Request, Response, TestInfo } from "@playwright/test";
import {
  aliasConversationDrawn,
  type CalibrationPair,
  type ConversationObservation,
  type ConversationStage,
  conversationNameSelector,
  conversationStageDifferences,
  FROZEN_THREAD_BASE,
  failRow,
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
  type SelectedConversationProof,
  seatDifferences,
  selectedProofPartDifferences,
  splitRowFailures,
  stageContentDifferences,
  summarizeCalibration,
  threadRegistryHasTitle,
  type WitnessDrawn,
} from "./acceptance/inbox-thread-parity-compare";
import { pollAgentListEvery, setLiveSessions } from "./agents";
import { baseUrl, replyToMessageDelivery, rotateLiveSockets } from "./api";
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
  PARITY_KINDS,
  type ParitySeed,
  type ParityThread,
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
import { sessionActor, THREAD_SESSION } from "./inbox-threads";
import { sql } from "./psql";
import type { ProxiedRequest, ProxiedSocket } from "./round-robin-proxy";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { signIn } from "./users";

const BASE = FROZEN_THREAD_BASE;
/** The pairing the selected-conversation row and the reply-pair rows run. */
const SEATS = pairSeatsOf(process.env);

test.setTimeout(180_000);
// The paint browsers draw a frame only when the harness commands one, so the picture Playwright
// takes of each open page when a context closes (the configuration's `screenshot`) waits for a
// frame that never comes, and every close times out.
test.use({ trace: "off", screenshot: "off" });
for (const kind of PARITY_KINDS) {
  // SLOW(>=2s): the historical bundle loads in an isolated context, reads one real seeded thread and opens its live subscriptions against A.
  test(`the base client opens ${kind} against the candidate server`, async ({ browser }, info) => {
    test.skip(
      binaryB === undefined,
      "only the old-client command of e2e/acceptance/inbox-open-press.md runs this, with the frozen base build"
    );
    if (binaryB === undefined) return;
    const commit = (await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim();
    expect(
      commit.startsWith(BASE),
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
      const page = await context.newPage();
      const errors: string[] = [];
      page.on("pageerror", (error) => errors.push(error.message));
      const failedReads: string[] = [];
      page.on("response", (response) => {
        if (new URL(response.url()).pathname.startsWith("/api/") && response.status() >= 400)
          failedReads.push(`${response.status()} ${new URL(response.url()).pathname}`);
      });
      await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
      await page.goto("/?assignee=everyone");
      const surface = await openParityThread(page, seed, seed.threads[kind]);
      expect(surface.turns.length).toBeGreaterThan(0);
      await expect(inboxPane(page)).not.toContainText(/Could not load|Something went wrong/);
      await expect
        .poll(async () => {
          const sockets = (await (
            await fetch(new URL("/_proxy/sockets", baseUrl))
          ).json()) as ProxiedSocket[];
          return sockets.some(
            (socket) => socket.upstream === "a" && socket.path.startsWith("/ws/live")
          );
        })
        .toBe(true);
      const requests = (await (
        await fetch(new URL("/_proxy/requests", baseUrl))
      ).json()) as ProxiedRequest[];
      const pages = requests.filter(
        (request) => request.path.startsWith("/?") || request.path.startsWith("/assets/")
      );
      const api = requests.filter(
        (request) => request.path.startsWith("/api/") || request.path.startsWith("/auth")
      );
      expect(pages.length).toBeGreaterThan(0);
      expect(pages.every((request) => request.upstream === "b")).toBe(true);
      expect(api.length).toBeGreaterThan(0);
      expect(api.every((request) => request.upstream === "a")).toBe(true);
      expect(errors).toEqual([]);
      expect(failedReads).toEqual([]);
      await writeParity(info, [
        {
          key: `old-client/${kind}`,
          surface,
          evidence: { base: commit, api: "a", page: "b", errors, failedReads },
        },
      ]);
    } finally {
      await context.close();
    }
  });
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
    expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(BASE);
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
          BASE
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
            base: BASE,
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
 *  conversation in B's window, each page in its seat's paint browser. */
async function withSelectedFixture(
  browser: Browser,
  info: TestInfo,
  pair: PairSeats | null,
  run: (fixture: SelectedFixture) => Promise<void>
): Promise<void> {
  if (binaryB === undefined) throw new Error("the selected proof requires the frozen B build");
  expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(BASE);
  const withControl = pair !== null;
  const seats = pair ?? CANDIDATE_BASE;
  const contexts: BrowserContext[] = [];
  let failure: unknown;
  let failed = false;
  const cleanupErrors: string[] = [];
  let paintBrowsers: readonly [Browser, Browser] | null = null;
  let paint: ControlledPaintPair | null = null;
  let fixture: SelectedFixture | null = null;
  const nativeStages = withControl ? paintStages(info, "native-paint-stages", 120_000) : null;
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
    BASE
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
      BASE
    );
    expect(controlPayload.read_replies.map((id) => seed.aliases[id] ?? id).sort()).toEqual(
      oldControl.turns
        .filter((turn) => turn.unread)
        .map((turn) => turn.id)
        .sort()
    );
    await Promise.all([selectedMark.release(), controlMark.release()]);
    await paint.stages.run("retention/read-mark-unroute", () =>
      Promise.all([selectedMark.stop(), controlMark.stop()])
    );
    stages.push(await currentStage("read", view));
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
        ...new Set(stages.flatMap((stage) => stage.authoritative.turns.map((turn) => turn.id))),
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
      for (const kind of ["refresh", "withdrawal", "registry-rename"] as const) {
        let selectedKeys: string[] = [];
        let controlKeys: string[] = [];
        const receiptIds: [string[], string[]] = [[], []];
        let mutatedAt: number;
        let rename: Awaited<ReturnType<typeof registryResponsePair>> | undefined;
        let title: string | undefined;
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
          let selectedMessage: string;
          let controlMessage: string;
          if (kind === "refresh") {
            const changed = [thread.members[6], control.thread.members[6]];
            await sql(`update messages set body = 'The corresponding reply refreshed.', edited_at = now()
            where id in (${changed.map(sqlLiteral).join(",")})`);
            const trigger = await writeUnrelated(
              writer,
              "An unrelated event refreshes both windows."
            );
            eventType = "message.created";
            selectedMessage = trigger;
            controlMessage = trigger;
          } else {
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
            selectedMessage = shown[0].id;
            controlMessage = shown[1].id;
          }
          await expect
            .poll(() =>
              selectedEvents
                .events()
                .some((event) => event.type === eventType && event.message === selectedMessage)
            )
            .toBe(true);
          await expect
            .poll(() =>
              controlEvents
                .events()
                .some((event) => event.type === eventType && event.message === controlMessage)
            )
            .toBe(true);
          selectedKeys = selectedEvents
            .events()
            .filter((event) => event.type === eventType && event.message === selectedMessage)
            .map((event) => `${event.type}:corresponding-message`);
          controlKeys = controlEvents
            .events()
            .filter((event) => event.type === eventType && event.message === controlMessage)
            .map((event) => `${event.type}:corresponding-message`);
          receiptIds[0] = selectedEvents
            .events()
            .filter((event) => event.type === eventType && event.message === selectedMessage)
            .map((event) => event.id);
          receiptIds[1] = controlEvents
            .events()
            .filter((event) => event.type === eventType && event.message === controlMessage)
            .map((event) => event.id);
          windows.push(await frozenConversationWindow(context, seed.aliases));
        }
        const expected = await readAuthoritativeConversation(
          context,
          "alice",
          shown[0],
          seed.aliases,
          BASE
        );
        const baseControl = await readAuthoritativeConversation(
          control.context,
          "alice",
          shown[1],
          seed.aliases,
          BASE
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
          title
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
                    : "refresh",
                view.page,
                view.context,
                "alice",
                view.thread,
                seed.aliases,
                BASE
              )
            ),
          quietBy
        );
        quiet.push(afterRead.quiet);
        const after = afterRead.value;
        stages.push(after.stage);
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
                BASE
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
      }
      const interaction = await conversationInteraction(page);
      if (JSON.stringify(interaction) !== JSON.stringify(before))
        row.content.push(
          `row: the selected page's draft, caret or fold changed: ${JSON.stringify(before)} -> ${JSON.stringify(interaction)}`
        );
      if (reloads !== 0) row.checks.push(`row: the pages reloaded ${reloads} times`);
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
        BASE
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
      await openSelected(fixture);
      await currentStage("selected", fixture);
      await marks.arrived;
      const firstMarkedAt = await marks.release();
      await currentStage("read", fixture);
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
        await writeUnrelated(writer, "Refresh the omitted root before computing its old answer.");
        computed = await held.arrived();
        old = await readAuthoritativeConversation(context, "alice", thread, seed.aliases, BASE);
        windows.push(await frozenConversationWindow(context, seed.aliases));
      } else {
        await whileObservingResponse(
          page,
          (response) => response.request().method() === "GET" && isWindow(new URL(response.url())),
          () => writeUnrelated(writer, "Prepare a cached window that omits the selected root.")
        );
        await currentStage("prepared", fixture);
        const nextMark = await holdAgentReadMark(page);
        events.hold();
        const body = "An unread reply before the computed old list.";
        await replyToMessageDelivery(thread.id, { attempt: 1, body }, sessionActor(), {
          followUp: true,
        });
        const unread = await readAuthoritativeConversation(
          context,
          "alice",
          thread,
          seed.aliases,
          BASE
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
        old = await readAuthoritativeConversation(context, "alice", thread, seed.aliases, BASE);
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
      const current = await readAuthoritativeConversation(
        context,
        "alice",
        thread,
        seed.aliases,
        BASE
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
        await writeUnrelated(
          writer,
          "Read the same bounded window after the root leaves it again."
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
      const after = await conversationInteraction(page);
      const finishedAt = Date.now();
      const observations = await conversationObservations(page);
      const sent = await sendKeptDraft(fixture, draft, current);
      const sentState = await readAuthoritativeConversation(
        context,
        "alice",
        thread,
        seed.aliases,
        BASE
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
      await writeParity(info, [{ key: `agent/selected-proof/${kind}`, selectedProof: proof }]);
      expect(selectedProofPartDifferences(proof)).toEqual([]);
    });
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
  title?: string
): Promise<RelativeConversationUpdate> {
  const censuses: (() => Promise<Json>)[] = [];
  for (const side of [0, 1] as const) {
    const turn = kind === "withdrawal" ? threads[side].members[7] : threads[side].members[6];
    const target =
      title === undefined
        ? inboxPane(paint.pages[side]).locator(`[data-inbox-thread-turn="${turn}"]`)
        : inboxPane(paint.pages[side])
            .locator(conversationNameSelector(THREAD_SESSION.session_id))
            .first();
    paint.stages.observe(`${key}/${side}/target`, {
      turn: aliases[turn] ?? turn,
      ...(await drawnThreadIds(paint.pages[side], aliases)),
    });
    await paint.stages.run(`${key}/${side}/focus-scroll`, () =>
      paint.whilePumping(() => target.scrollIntoViewIfNeeded())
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
  expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(BASE);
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
    base: BASE,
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
                      BASE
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
    expect(report.summary.comparativeProofAvailable, JSON.stringify(report, null, 2)).toBe(true);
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
    expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(BASE);
    const records = await recordReplyPairs(browser, info, kind, SEATS);
    expect(
      records.flatMap((record) =>
        record.replyPair === undefined
          ? [`${record.key}: missing reply pair`]
          : replyPairDifferences(record.replyPair, record.key, SEATS.selected === SEATS.control)
      )
    ).toEqual([]);
  });

  // SLOW(>=2s): the smallest candidate/base pair isolates a reply addition before the full sequence.
  test(`reply pairs: ${kind}: one-add candidate/base probe`, async ({ browser }, info) => {
    test.skip(
      process.env.DISPATCH_E2E_THREAD_PAINT_PROBE !== "1",
      "opt-in one-add candidate/base probe"
    );
    if (binaryB === undefined) throw new Error("reply pairs require the frozen base");
    expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(BASE);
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
    expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(BASE);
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
    expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(BASE);
    await calibrateReplyPairs(browser, info, kind, 1, ["add"]);
  });
}
