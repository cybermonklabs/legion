/** The built page's background budget, measured from the real Dispatch server's request lines.
 *  Real writes arrive over /ws/live, real reference queries wait for the browser's IndexedDB
 *  bucket, and PostgreSQL answers every read. A recording cannot measure these starts or debt.
 *  @stack real the Dispatch server's request lines time each background start, /ws/live delivers
 *  real writes and PostgreSQL answers every read */
import { setTimeout as delay } from "node:timers/promises";

import { CREDENTIAL_POLL_INTERVAL_MS } from "../web/src/features/credentials/pending";

import { createComment, createIssue, patchIssue } from "./api";
import {
  admissionClaims,
  type BrowserTraffic,
  bob,
  type ClientStart,
  holdAdmission,
  type LoadedBudgetPage,
  openBudgetPage,
  recordAdmissionRequests,
  recordBrowser,
  recoveryControl,
  type SustainedEvents,
  seedBudgetScene,
  setPageHidden,
  settledBrowser,
  settledTransit,
  sustainEvents,
  transitPhase,
  varyTransit,
} from "./background-read-fixture";
import { refuseASharedRun } from "./main-thread-hold";
import { commentField } from "./ref-picker";
import {
  backgroundBound,
  largestRollingMinute,
  requestLog,
  totalsByPurpose,
  validWebIdentifier,
} from "./server-request-log";
import { type Browser, type BrowserContext, expect, test } from "./test";
import { TIMED_POLL_COUNT, TIMED_POLL_HEADER, tagTimedPolls } from "./timed-polls";
import { asUser } from "./users";

test.setTimeout(180_000);
test.beforeEach(({ browserName }) => {
  test.skip(
    browserName !== "chromium",
    "the server-clock budget measurement is Chromium-alone only"
  );
  refuseASharedRun();
});

function report(row: string, numbers: Record<string, unknown>): void {
  console.log(`background-read-budget ${JSON.stringify({ row, ...numbers })}`);
}

function initialCounts(pages: readonly { traffic: BrowserTraffic }[]): number[] {
  return pages.map(
    ({ traffic }) =>
      traffic.starts.filter((start) => start.purpose === "initial" && start.method === "GET").length
  );
}

async function sawEvent(
  traffic: BrowserTraffic,
  after: number,
  key: string,
  title: string
): Promise<void> {
  await expect
    .poll(
      () =>
        traffic.events
          .slice(after)
          .some(
            (event) =>
              event.type === "issue.updated" && event.key === key && event.payload.title === title
          ),
      { message: `UNKNOWN: no real event delivered for ${key}: ${title}` }
    )
    .toBe(true);
}

async function sustained(browser: Browser, tabs: number): Promise<void> {
  const log = requestLog();
  const runFrom = log.read().length;
  const scene = await seedBudgetScene();
  const alice = await asUser(browser, "alice");
  let writer: SustainedEvents | undefined;
  try {
    const pages: LoadedBudgetPage[] = [];
    // Serial loads avoid a ten-renderer startup burst on the same two cores as the server. The
    // transit driver holds nothing until the measured window opens below.
    const transit = transitPhase();
    for (let n = 0; n < tabs; n += 1) {
      pages.push(await openBudgetPage(alice, scene, varyTransit(transit)));
    }
    await expect
      .poll(
        () =>
          log
            .read()
            .slice(runFrom)
            .some((line) => line.fields.path === `/api/v1/issues/${scene.source}`),
        { message: "UNKNOWN: the server log captured no known initial issue read" }
      )
      .toBe(true);
    const initialLoadReads = initialCounts(pages);
    const windowFrom = log.read().length;
    const clientFrom = pages.map(({ traffic }) => traffic.starts.length);
    const eventsFrom = pages.map(({ traffic }) => traffic.events.length);
    transit.measuring = true;
    const began = Date.now();
    writer = sustainEvents(scene);
    const claims: number[] = [];
    // A complete minute of real offered load, not a page-clock jump. Samples also prove the
    // head kept a pending claim throughout the window rather than becoming quiet halfway in.
    while (Date.now() - began < 61_200) {
      // One real second separates the load samples; no settlement is inferred from this wait.
      await delay(1_000);
      claims.push(await admissionClaims(pages[0].page));
    }
    await writer.stop();
    const offeredWrites = writer.writes.length;
    writer = undefined;
    // Close the population before reading the server log: hidden tabs take no new claims, the
    // driver holds nothing new, and every request already handed to transport keeps its real
    // response and log line.
    transit.measuring = false;
    await Promise.all(pages.map(({ page }) => setPageHidden(page, true)));
    await settledTransit(transit);
    await Promise.all(pages.map(({ traffic }) => settledBrowser(traffic)));
    const lines = log.read();
    const measured = lines.slice(windowFrom);
    const starts = pages.flatMap(({ traffic }, index) => traffic.starts.slice(clientFrom[index]));
    const browserIds = new Set(
      starts.map((start) => start.browser).filter((id) => id !== undefined)
    );
    const runLines = lines.slice(runFrom);
    const ownRun = runLines.filter((line) => browserIds.has(line.fields.web_browser));
    // Include background starts from the earlier-loaded tabs too. Their requests remain part
    // of this browser's rolling windows while the later tabs perform their exempt loads.
    const bound = backgroundBound(runLines);
    const serverStarts = measured.flatMap((line) =>
      line.fields.web_read === "background" && line.startedAt !== undefined ? [line.startedAt] : []
    );
    const serverSpanMs =
      serverStarts.length === 0 ? 0 : Math.max(...serverStarts) - Math.min(...serverStarts);
    const diagnosticLogTimeMaximum = largestRollingMinute(
      measured.flatMap((line) => (line.loggedAt === undefined ? [] : [line.loggedAt]))
    );
    report(`${tabs} tab${tabs === 1 ? "" : "s"}`, {
      ...bound,
      clientAdmissionCount: starts.filter((start) => start.purpose === "background").length,
      diagnosticLogTimeMaximum,
      elapsedMs: Date.now() - began,
      initialLoadReads,
      minimumAdmissionClaims: Math.min(...claims),
      offeredWrites,
      eventsReceivedPerTab: pages.map(
        ({ traffic }, index) => traffic.events.length - eventsFrom[index]
      ),
      purposeTotals: totalsByPurpose(ownRun),
      requestLines: measured.length,
      serverSpanMs,
      measurementServerStarts: serverStarts.length,
    });
    // Keep this first: a log whose lines write neither purpose nor started_at must fail UNKNOWN,
    // not accidentally pass by measuring no attributed starts or fail on a later identity check.
    expect(bound.verdict, `${bound.verdict}: ${JSON.stringify(bound)}`).toBe("PASS");
    expect(bound.maximum).toBeLessThanOrEqual(120);
    expect(
      serverStarts.length,
      "sustained admission should be near 110 starts, never a quiet sample"
    ).toBeGreaterThanOrEqual(95);
    expect(
      serverSpanMs,
      "the server observed background work across a complete real minute"
    ).toBeGreaterThanOrEqual(60_000);
    expect(Math.max(...claims), "each tab holds at most one cross-tab claim").toBeLessThanOrEqual(
      tabs
    );
    expect(browserIds.size).toBe(1);
    expect([...browserIds].every(validWebIdentifier)).toBe(true);
    expect(new Set(starts.map((start) => start.tab)).size).toBe(tabs);
    expect(initialLoadReads.every((count) => count > 4)).toBe(true);
    expect(
      claims.slice(4).every((count) => count > 0),
      "every sampled second after startup has background work waiting"
    ).toBe(true);
    for (const [index, { traffic }] of pages.entries()) {
      expect(
        traffic.events.length - eventsFrom[index],
        `tab ${index + 1} receives the sustained real writes`
      ).toBeGreaterThan(100);
      expect(
        starts.filter(
          (start) =>
            start.tab === traffic.starts.find((start) => start.tab)?.tab &&
            start.purpose === "background"
        ).length
      ).toBeGreaterThan(0);
    }
  } finally {
    await writer?.stop();
    await alice.close();
  }
}

// SLOW(>=2s): a real minute of events and server-observed starts, plus the page's initial load.
test("one tab sustains background reads for a minute within the budget", async ({ browser }) => {
  await sustained(browser, 1);
});

// SLOW(>=2s): ten real tabs share one budget during a complete minute of real event traffic.
test("ten tabs of one browser start at most 120 background reads in any rolling minute", async ({
  browser,
}) => {
  await sustained(browser, 10);
});

// SLOW(>=2s): real events queue background queries while two initial loads and an own-write bypass them.
test("initial, interactive and write reads start without the budget", async ({ browser }) => {
  const scene = await seedBudgetScene();
  const alice = await asUser(browser, "alice");
  try {
    const first = await openBudgetPage(alice, scene);
    const release = await holdAdmission(first.page);
    const eventFrom = first.traffic.events.length;
    await patchIssue(scene.source, { title: "Held background title" }, bob);
    await sawEvent(first.traffic, eventFrom, scene.source, "Held background title");
    await expect.poll(() => admissionClaims(first.page)).toBeGreaterThan(1);
    const before = first.traffic.starts.length;
    const second = await openBudgetPage(alice, scene);
    const initialLoadReads = initialCounts([first, second]);
    expect(initialLoadReads.every((count) => count > 4)).toBe(true);
    expect(
      second.traffic.starts
        .filter((start) => start.purpose === "initial")
        .every((start) => start.method === "GET")
    ).toBe(true);
    expect(
      first.traffic.starts.slice(before).filter((start) => start.purpose === "background")
    ).toHaveLength(0);

    const field = commentField(first.page);
    await field.fill("My foreground comment bypasses the background backlog.");
    const sentFrom = first.traffic.starts.length;
    const sentAt = Date.now();
    await first.page.getByRole("button", { exact: true, name: "Send" }).last().click();
    await expect
      .poll(() =>
        first.traffic.starts
          .slice(sentFrom)
          .some((start) => start.method === "POST" && start.purpose === "write")
      )
      .toBe(true);
    await expect
      .poll(() =>
        first.traffic.starts
          .slice(sentFrom)
          .some((start) => start.purpose === "interactive" && start.method === "GET")
      )
      .toBe(true);
    await expect(
      first.page.getByText("My foreground comment bypasses the background backlog.", {
        exact: true,
      })
    ).toBeVisible();
    const own = first.traffic.starts.slice(sentFrom);
    expect(own.find((start) => start.purpose === "write")?.at ?? Infinity).toBeLessThan(
      sentAt + 1_000
    );
    expect(own.find((start) => start.purpose === "interactive")?.at ?? Infinity).toBeLessThan(
      sentAt + 1_000
    );
    await release();
    await settledBrowser(first.traffic);
    // A body mounted by a remote comment, after the load scope closed, is not another load.
    const late = await createIssue({ project: "CORE", title: "Late background reference" }, bob);
    const remote = await createComment(
      scene.source,
      { body: `A later reference names ${late.key}.` },
      bob
    );
    await expect
      .poll(() => first.traffic.events.some((event) => event.payload.id === remote.id))
      .toBe(true);
    await expect
      .poll(
        () =>
          first.traffic.starts.find((start) => start.path === `/api/v1/issues/${late.key}/summary`)
            ?.purpose,
        { message: "a remotely mounted read cannot use the initial-load exemption" }
      )
      .toBe("background");
    report("exemptions", {
      initialLoadReads,
      ownWriteLatencyMs: (own.find((start) => start.purpose === "write")?.at ?? Infinity) - sentAt,
      ownWriteReadLatencyMs:
        (own.find((start) => start.purpose === "interactive")?.at ?? Infinity) - sentAt,
    });
  } finally {
    await alice.close();
  }
});

async function loadedRecovery(alice: BrowserContext, count = 205) {
  const scene = await seedBudgetScene(count);
  let recover: (() => Promise<void>) | undefined;
  const loaded = await openBudgetPage(alice, scene, async (page) => {
    recover = await recoveryControl(page);
  });
  if (recover === undefined) throw new Error("recovery control was not installed");
  return { ...loaded, recover, scene };
}

// SLOW(>=2s): 205 real cached reference reads are recovered while two actual gestures bypass admission.
test("a search and a hover start within a second while admission is saturated", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const { page, traffic, scene, recover } = await loadedRecovery(alice);
    const hoverLink = page
      .getByRole("list", { name: "Conversation turns" })
      .getByRole("link", { name: scene.hoverName, exact: true });
    await expect(hoverLink).toBeVisible();
    // Put the reader beside the reference before the measured gesture. Scrolling a long
    // fixture is setup, not the hover's time to start its interactive read.
    await hoverLink.scrollIntoViewIfNeeded();
    await recover();
    await expect
      .poll(() => traffic.feedStarts.includes(false), {
        message: "UNKNOWN: server did not report an incomplete replay",
      })
      .toBe(true);
    await expect.poll(() => admissionClaims(page)).toBeGreaterThan(0);
    const hoverFrom = traffic.starts.length;
    const hoverAt = Date.now();
    await hoverLink.hover();
    await expect
      .poll(() =>
        traffic.starts
          .slice(hoverFrom)
          .some((start) => start.path === `/api/v1/issues/${scene.hover}`)
      )
      .toBe(true);
    const hover = traffic.starts
      .slice(hoverFrom)
      .find((start) => start.path === `/api/v1/issues/${scene.hover}`);
    expect(hover?.purpose).toBe("interactive");
    const hoverLatencyMs = (hover?.at ?? Infinity) - hoverAt;
    await page.keyboard.press("Escape");
    await page.keyboard.press("Control+k");
    const search = page.getByRole("combobox", { name: "Search", exact: true });
    await expect(search).toBeVisible();
    const searchFrom = traffic.starts.length;
    const searchAt = Date.now();
    await search.fill("Budget source");
    const matchingSearch = (start: ClientStart) =>
      start.path.includes("/search") &&
      new URL(start.path, "http://example.test").searchParams.get("q") === "Budget source";
    await expect.poll(() => traffic.starts.slice(searchFrom).some(matchingSearch)).toBe(true);
    const sent = traffic.starts.slice(searchFrom).find(matchingSearch);
    expect(sent?.purpose).toBe("interactive");
    const searchLatencyMs = (sent?.at ?? Infinity) - searchAt;
    const remainingClaims = await admissionClaims(page);
    report("saturated interactions", {
      hoverLatencyMs,
      searchLatencyMs,
      remainingClaims,
      initialLoadReads: initialCounts([{ traffic }]),
    });
    expect(hoverLatencyMs).toBeLessThan(1_000);
    expect(searchLatencyMs).toBeLessThan(1_000);
    expect(remainingClaims, "recovery still waits after both gestures").toBeGreaterThan(0);
    await expect(
      page.getByRole("dialog", { name: "Search" }).getByRole("option").first()
    ).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): load 205 summaries, make a real incomplete replay, then measure another tab's correction.
test("a targeted correction starts within (waiting tabs + 1) x 570 ms behind a 200-read recovery backlog", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const backlog = await loadedRecovery(alice);
    // The backlog page's read mark is its own real write, and every tab of the browser refreshes
    // the user state it changes. Let it commit and settle before the correction tab takes its
    // event cursor, so the correction tab starts idle rather than owing that refresh.
    await expect
      .poll(
        () =>
          backlog.traffic.starts.some(
            (start) =>
              start.method === "PUT" &&
              start.path === `/api/v1/me/issues/${backlog.scene.source}/state`
          ),
        { message: "UNKNOWN: the backlog page wrote no read mark", timeout: 15_000 }
      )
      .toBe(true);
    await settledBrowser(backlog.traffic);
    const correction = await alice.newPage();
    const traffic = recordBrowser(correction);
    const admissionRequests = await recordAdmissionRequests(correction);
    await correction.goto(`/issues/${backlog.scene.targets[0]}/conversation`);
    await expect(
      correction.getByTestId("issue-header").getByRole("heading", { level: 1 })
    ).toHaveText("Budget target 0");
    await expect.poll(() => traffic.feedStarts.length).toBeGreaterThan(0);
    await settledBrowser(traffic);
    const recoveryFrom = backlog.traffic.starts.length;
    await backlog.recover();
    await expect.poll(() => backlog.traffic.feedStarts.includes(false)).toBe(true);
    await expect.poll(() => admissionClaims(backlog.page)).toBe(1);
    const recoverySent = backlog.traffic.starts
      .slice(recoveryFrom)
      .filter((start) => start.purpose === "background" && /\/summary$/.test(start.path)).length;
    const recoveryBacklog = backlog.scene.targets.length - recoverySent;
    expect(recoveryBacklog).toBeGreaterThanOrEqual(200);
    const waitingTabs = await admissionClaims(backlog.page);
    const from = traffic.starts.length;
    const eventFrom = traffic.events.length;
    const claimFrom = (await admissionRequests()).length;
    expect(claimFrom, "the correction tab has made no earlier admission claim").toBe(0);
    const writtenAt = Date.now();
    await patchIssue(backlog.scene.targets[0], { title: "The targeted correction" }, bob);
    await sawEvent(traffic, eventFrom, backlog.scene.targets[0], "The targeted correction");
    const event = traffic.events
      .slice(eventFrom)
      .find((entry) => entry.payload.title === "The targeted correction");
    await expect
      .poll(() =>
        traffic.starts
          .slice(from)
          .some((start) => start.path === `/api/v1/issues/${backlog.scene.targets[0]}`)
      )
      .toBe(true);
    const start = traffic.starts
      .slice(from)
      .find((entry) => entry.path === `/api/v1/issues/${backlog.scene.targets[0]}`);
    const askedAt = (await admissionRequests())[claimFrom];
    expect(askedAt, "UNKNOWN: the correction made no native admission claim").toBeDefined();
    const targetedCorrectionLatencyMs = (start?.at ?? Infinity) - (askedAt ?? -Infinity);
    const writeToStartMs = (start?.at ?? Infinity) - writtenAt;
    const afterEventMs = (start?.at ?? Infinity) - (event?.at ?? writtenAt);
    const limitMs = (waitingTabs + 1) * 570;
    report("targeted correction", {
      initialLoadReads: initialCounts([backlog, { traffic }]),
      afterEventMs,
      limitMs,
      recoveryBacklog,
      targetedCorrectionLatencyMs,
      waitingTabs,
      priorAdmissionRequests: claimFrom,
      clockSources: {
        queued: "browser Date.now at native navigator.locks.request",
        started: "driver Date.now at the Playwright request event",
        written: "driver Date.now before the real API write",
      },
      writeToStartMs,
    });
    expect(start?.purpose).toBe("background");
    expect(targetedCorrectionLatencyMs).toBeLessThanOrEqual(limitMs);
    await expect(
      correction.getByTestId("issue-header").getByRole("heading", { level: 1 })
    ).toHaveText("The targeted correction");
    expect(
      await admissionClaims(backlog.page),
      "the recovery backlog was not drained to buy the latency"
    ).toBeGreaterThan(0);
    // Closing a tab releases its waiting claim and drops its unsent recovery work.
    await backlog.page.close();
    await expect.poll(() => admissionClaims(correction)).toBe(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): hold admission, hide/show a waiting tab, and hold a real response across another event.
test("an event that arrives during a wait or a flight is still owed and read after it", async ({
  browser,
}) => {
  const scene = await seedBudgetScene(4);
  const alice = await asUser(browser, "alice");
  try {
    const { page, traffic } = await openBudgetPage(alice, scene);
    const release = await holdAdmission(page);
    const from = traffic.starts.length;
    const eventFrom = traffic.events.length;
    await patchIssue(scene.source, { title: "Waiting first" }, bob);
    await sawEvent(traffic, eventFrom, scene.source, "Waiting first");
    await expect.poll(() => admissionClaims(page)).toBeGreaterThan(1);
    await setPageHidden(page, true);
    await expect
      .poll(() => admissionClaims(page), { message: "a hidden tab cancels its cross-tab claim" })
      .toBe(1);
    await patchIssue(scene.source, { title: "Arrived during wait" }, bob);
    await sawEvent(traffic, eventFrom, scene.source, "Arrived during wait");
    expect(
      traffic.starts.slice(from).filter((start) => start.purpose === "background")
    ).toHaveLength(0);
    await setPageHidden(page, false);
    await expect.poll(() => admissionClaims(page)).toBeGreaterThan(1);

    const flight = Promise.withResolvers<void>();
    const answered = Promise.withResolvers<void>();
    let held = false;
    await page.route(`**/api/v1/issues/${scene.source}`, async (route) => {
      if (held || route.request().method() !== "GET") return route.continue();
      held = true;
      const response = await route.fetch();
      answered.resolve();
      await flight.promise;
      await route.fulfill({ response });
    });
    await release();
    await answered.promise;
    const sentBeforeFlightEvent = traffic.starts.filter(
      (start) => start.path === `/api/v1/issues/${scene.source}`
    ).length;
    await patchIssue(scene.source, { title: "Arrived during flight" }, bob);
    await sawEvent(traffic, eventFrom, scene.source, "Arrived during flight");
    flight.resolve();
    await expect
      .poll(
        () =>
          traffic.starts.filter((start) => start.path === `/api/v1/issues/${scene.source}`).length
      )
      .toBeGreaterThan(sentBeforeFlightEvent);
    await expect(page.getByTestId("issue-header").getByRole("heading", { level: 1 })).toHaveText(
      "Arrived during flight"
    );
    expect(
      traffic.starts
        .slice(from)
        .filter((start) => start.path === `/api/v1/issues/${scene.source}`)
        .every((start) => start.purpose === "background")
    ).toBe(true);
    report("refresh debt", {
      initialLoadReads: initialCounts([{ traffic }]),
      startsAfterWait: traffic.starts
        .slice(from)
        .filter((start) => start.path === `/api/v1/issues/${scene.source}`).length,
    });
  } finally {
    await alice.close();
  }
});

// `refetch-budget.e2e.ts` leaves a poll's own tick out of its windows by `tagTimedPolls`. A
// background read now waits for admission before its fetch, so the tick's read reaches transport
// after the interval callback has returned. This row holds the tag to the tick across that wait,
// and holds a read of the same path that a real incomplete replay causes to no tag at all.
// SLOW(>=2s): a page loads, its credential poll's tick waits behind the held admission lock, and
// a reconnect the server answers with an incomplete replay refreshes the same path.
test("a poll's own tick stays tagged through the admission wait, and a replay's read of the same path does not", async ({
  browser,
}) => {
  const scene = await seedBudgetScene(4);
  const alice = await asUser(browser, "alice");
  try {
    let recover: (() => Promise<void>) | undefined;
    const { page, traffic } = await openBudgetPage(alice, scene, async (opening) => {
      // The clock first, as the rows that count with the tag install it, so the tag wraps the
      // clock's own interval.
      await opening.clock.install();
      await tagTimedPolls(opening);
      recover = await recoveryControl(opening);
    });
    if (recover === undefined) throw new Error("recovery control was not installed");
    const polls: { at: number; purpose: string | undefined; tagged: boolean }[] = [];
    page.on("request", (request) => {
      if (new URL(request.url()).pathname !== "/api/v1/credential-requests") return;
      const headers = request.headers();
      polls.push({
        at: Date.now(),
        purpose: headers["dispatch-web-read"],
        tagged: headers[TIMED_POLL_HEADER] === "1",
      });
    });
    expect(
      await page.evaluate((count) => Reflect.get(window, count)?.started, TIMED_POLL_COUNT),
      "poll intervals the timed-poll tag wrapped"
    ).toBeGreaterThan(0);

    const release = await holdAdmission(page);
    const tickFrom = polls.length;
    await page.clock.runFor(CREDENTIAL_POLL_INTERVAL_MS);
    await expect
      .poll(() => admissionClaims(page), { message: "the tick's read waits for admission" })
      .toBeGreaterThan(1);
    expect(polls.slice(tickFrom), "the held tick sends nothing yet").toEqual([]);
    const releasedAt = Date.now();
    await release();
    await expect.poll(() => polls.length).toBeGreaterThan(tickFrom);
    const tick = polls[tickFrom];
    expect(tick.at, "the tick's read went out after its callback returned").toBeGreaterThanOrEqual(
      releasedAt
    );
    expect(tick).toMatchObject({ purpose: "background", tagged: true });

    const replayFrom = polls.length;
    const startsFrom = traffic.feedStarts.length;
    await recover();
    await expect
      .poll(() => traffic.feedStarts.slice(startsFrom).includes(false), {
        message: "UNKNOWN: the server did not answer with an incomplete replay",
      })
      .toBe(true);
    await expect.poll(() => polls.length).toBeGreaterThan(replayFrom);
    expect(polls[replayFrom]).toMatchObject({ purpose: "background", tagged: false });
    report("timed poll tag", {
      replayRead: polls[replayFrom],
      tickDelayAfterReleaseMs: tick.at - releasedAt,
      tickRead: tick,
    });
  } finally {
    await alice.close();
  }
});
