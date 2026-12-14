/** @stack real times the page against six hundred sessions of the fake registry and a limit-sized
 *  transcript the relay replays, both of which a recording would freeze */
import { judgeMedian, judgeSameLoad, sampleLine, takeEvery } from "./agent-workspace-timing-stats";
import { type FakeSession, setLiveSessions } from "./agents";
import { publishAgentStreamFrame, putAgentState } from "./api";
import {
  COST_RIG_IDS,
  expectConversationInFront,
  frontTurns,
  seedPinnedRigsAtLimit,
} from "./live-view-cost";
import { frontLiveView, type ViewRestore, watchViewRestore } from "./live-views";
import { openAgentFromRail } from "./rail";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * What the agent surfaces cost in time (INFRA-812). Every row here reads a wall clock - a
 * sleeping live view of an ordinary conversation comes back inside half a second, a sleeping
 * view at the stream's limit comes back inside 1.2 s, and the Agents page paints six hundred
 * sessions inside 100 ms while holding the main thread for less than 150 ms on the same load,
 * each at the median of five fresh readings, every one of them taken and printed as it is read
 * (`e2e/agent-workspace-timing-stats.ts`) - so the whole file runs in the
 * `chromium-alone` project, with the machine to itself (D14, `clockSpecNames` in
 * `e2e/configurations.ts` and `aloneProjects` in `e2e/playwright.config.ts`). That project is
 * out of the default selection, so a command names it: `bun run e2e -- --project=chromium-alone
 * e2e/agent-workspace-timing.e2e.ts --workers=1`, which names the one worker these readings rest
 * on. Four workers put four browsers, four Dispatch servers and four Postgres servers on one
 * machine, and a second of wall clock there holds what the other three workers took as surely as
 * the work the row measured. The untimed half of each of those checks runs in `chromium` and
 * `iphone` as any other row does: the live view's cost in `agent-view-cost.e2e.ts`, and the
 * windowed list's in `agents-window.e2e.ts`.
 */

declare global {
  interface Window {
    /** Every task the browser called long since the Agents-page row below cleared this, which
     *  is how that row reads what the page held the main thread for while it drew. */
    __agentsPaint?: { longTasks: { duration: number; end: number; start: number }[] };
  }
}

/** The six hundred sessions of R7's own measured case, all `Idle`: no pin, no open ask and no
 *  Dispatch activity, which is the page a person opens. */
function workers(): FakeSession[] {
  const seen = Date.now() - 5_000;
  return Array.from({ length: 600 }, (_, index) => ({
    capabilities: ["aside", "btw"],
    dir: `/workspaces/worker-${index}`,
    last_seen: seen,
    machine_id: "window-host",
    roles: [],
    session_id: `01a0e812-0c12-7000-8000-${String(index).padStart(12, "0")}`,
    title: `Worker ${String(index).padStart(3, "0")}`,
  }));
}

const planner: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/planner",
  machine_id: "planner-host",
  roles: [],
  session_id: "01a0e0c1-0812-7000-8000-00000000d14a",
  title: "Planner",
};

/** The session's replay: one turn, which is what a painted view shows. */
const replay = {
  frames: [
    {
      kind: "message",
      message: {
        at: 1_000,
        id: "u1000",
        parts: [{ text: "Read the release notes", type: "text" }],
        role: "user",
        streaming: false,
      },
      seq: 1,
      v: 1,
    },
  ],
  session_id: planner.session_id,
  v: 1,
};

/** The three agents R2's own case pins, by id. Each is a UUID: Dispatch's agent routes refuse
 *  anything else, so a session named otherwise would list and have no live view at all. */
const ORDINARY_IDS = [
  "01a0e812-0d17-7000-8000-000000000001",
  "01a0e812-0d17-7000-8000-000000000002",
  "01a0e812-0d17-7000-8000-000000000003",
];

/** How many turns each of those three answers a viewer's replay request with: a conversation a
 *  person has had, which is what R2 claims its half second for, and nowhere near the two
 *  hundred turns of the stream's limit. */
const ORDINARY_TURNS = 6;

/** One of R2's own case: a live session for the rail to pin. `last_seen` is taken when the row
 *  seeds, never at this module's scope, which a worker evaluates once and every later spec of
 *  that worker ages. */
function ordinaryRig(index: number): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: `/workspaces/ordinary-${index + 1}`,
    last_seen: Date.now() - 5_000,
    machine_id: "ordinary-host",
    roles: [],
    session_id: ORDINARY_IDS[index],
    title: `Ordinary ${index + 1}`,
  };
}

/**
 * Three live sessions, each pinned and each answering the next viewer's replay request with a
 * six-turn conversation. The pins go one at a time, since the rail's order is the order they
 * were made in. Three is the fewest that lets a view sleep: opening a third view puts the
 * first to sleep at once (`features/agent-view/live-views.ts`), so the first of these is the
 * sleeping view the ordinary wake comes back to.
 */
async function seedPinnedOrdinaryRigs(): Promise<void> {
  await setLiveSessions(ORDINARY_IDS.map((_, index) => ordinaryRig(index)));
  for (const [index, sessionID] of ORDINARY_IDS.entries()) {
    const frames = Array.from({ length: ORDINARY_TURNS }, (_, turn) => ({
      kind: "message",
      message: {
        at: 1_000 + turn * 1_000,
        id: `m${turn}`,
        parts: [
          {
            text: `Ordinary ${index + 1} turn ${turn}: the relay carries this turn to the viewer.`,
            type: "text",
          },
        ],
        role: turn % 2 === 0 ? "user" : "assistant",
        streaming: false,
      },
      seq: turn + 1,
      v: 1,
    }));
    await publishAgentStreamFrame(sessionID, { frames, session_id: sessionID, v: 1 }, "replay");
    await putAgentState(sessionID, { pinned: true });
  }
}

/** Waits until `sessionID`'s view is the one in front with its six turns drawn, which is the
 *  ordinary conversation rebuilt from the session's replay. */
async function expectOrdinaryConversationInFront(page: Page, sessionID: string): Promise<void> {
  await expect(frontLiveView(page)).toHaveAttribute("data-session-id", sessionID);
  await expect(frontTurns(page)).toHaveCount(ORDINARY_TURNS);
}

/** What each timed row claims, and how many readings it takes. A row takes every one of its
 *  readings, each on a page of its own, prints each as it is taken, and holds the median of them
 *  to its bound (`agent-workspace-timing-stats.ts`). Five each, so the median is the third
 *  smallest: three slow readings fail a row even when the other two are fast, and one or two
 *  slow ones, a slice of the run the machine spent elsewhere, do not. The comment above each row
 *  says where its bound comes from. */
const ORDINARY_WAKE_MS = 500;
const ORDINARY_WAKES = 5;
const WAKE_MS = 1_200;
const WAKES = 5;
const PAINT_MS = 100;
const LONGEST_TASK_MS = 150;
const LOADS = 5;

/** Where one wake's wait went, for the annotation that reports it: the three parts the page's
 *  own socket stamped, and `not measured` for a stamp the page never reached. */
function whereTheWakeWent(restore: ViewRestore): string {
  const part = (ms: number | null) => (ms === null ? "not measured" : `${Math.round(ms)} ms`);
  return (
    `${part(restore.resubscribeMs)} to re-subscribe, ` +
    `${part(restore.replayMs)} to the session's replay, ` +
    `${part(restore.renderMs)} to draw it`
  );
}

test.beforeEach(async () => {
  await setLiveSessions([planner]);
});

// No clock is read here: this row is what the timed ones measure, so a project that cannot open
// a live view at all fails on this rather than on a number.
// SLOW(>=2s): a cold live view, opened on the session's replay and waited for whole.
test("the live view opens on the session's transcript", async ({ browser }) => {
  await publishAgentStreamFrame(planner.session_id, replay, "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${planner.session_id}/live`);
    await expect(page.getByTestId("agent-conversation")).toBeVisible();
    await expect(page.getByTestId("agent-message-user")).toContainText("Read the release notes");
  } finally {
    await context.close();
  }
});

// R2's own number, with no qualifier on it: a sleeping view of an ordinary conversation comes
// back inside half a second, read as the median of five fresh wakes. The case is the
// ordinary one - three agents pinned, each with a six-turn conversation, which is what a
// person moving between their own agents has - and the stream's limit is the row below it,
// bounded apart at 1.2 s. Three pins are the fewest that put a view to sleep: opening a third
// view sleeps the first (`features/agent-view/live-views.ts`), so nothing of that view is on
// the page and coming back to it is the session's replay again, the same wake the row below
// takes with two hundred turns behind it rather than six.
//
// The bound was written after the readings rather than before them. Twelve wakes over two runs
// at this head on 2026-11-10 read 95, 96, 218, 88, 88 and 149 ms, then 79, 114, 77, 84, 95 and
// 91 ms: a floor of 77 ms and a worst of 218. Every part of the wait is small - 35 to 58 ms to
// re-subscribe, 15 to 71 ms to the session's replay, 27 to 38 ms to draw it - because the draw
// is six turns rather than the 0.25 to 0.36 s a limit-sized transcript costs. So 500 ms is
// R2's own figure and not a margin fitted to this machine: it is over twice the worst of those
// twelve and six times the floor.
//
// The row takes five wakes, every one of them, and holds their median - the third smallest -
// under 500 ms, so three slow wakes fail it even when the other two are fast: a view that
// comes back slowly on most wakes is slow for the person waking it, whatever one fast wake
// reads. One or two slow wakes, a slice of the run the machine spent elsewhere, leave the
// median where the page put it. Every wake of the twelve above is under the bound, and with
// 600 ms of spin added to the first render of every live view five wakes read 677, 689, 679,
// 678 and 682 ms, whose median of 679 ms fails it. Every wake is printed as it is taken
// (`TIMING ordinary-wake sample=...`) and kept on the result with the parts it divides into,
// and the line after the fifth names all five sorted and their median, whether or not the row
// passes. Each wake is a page of its own, closed once its reading is taken.
//
// The clock is the page's own (`watchViewRestore`, installed before the press), as it is for
// the row below: the first `pointerdown`, taken in the capture phase before any handler of the
// press runs, to the first mutation in which this session's view is in front with a turn drawn
// in it.
//
// This row asks for no timeout of its own. Six wakes and the seeding cost this node 18.5 and
// 20.3 s over those two runs, about 3 s a wake, so the five every run takes cost about 17 s,
// which the suite's 60 s budget (`playwright.config.ts`'s `testTimeout`) covers three times
// over.
// SLOW(>=2s): five fresh pages, each opening three live views in turn before the sleeping one
// is brought back; every one of the five wakes is taken.
test("a sleeping view of an ordinary conversation comes back inside half a second at the median of five fresh wakes", async ({
  browser,
}) => {
  await seedPinnedOrdinaryRigs();
  const context = await asUser(browser, "alice");
  try {
    // One wake: a page of its own, which opens the three pinned views in turn and then comes
    // back to the first. The page is closed when its reading is taken, so nothing this row
    // measures is a second wake on a page that has woken a view already.
    const wakeOnce = async (wake: number) => {
      const page = await context.newPage();
      try {
        await page.goto("/");
        for (const sessionID of ORDINARY_IDS) {
          await openAgentFromRail(page, sessionID);
          await expectOrdinaryConversationInFront(page, sessionID);
        }
        // The first of the three has been asleep since the third was opened: nothing of it is
        // mounted, it holds no subscription, and coming back to it is the session's replay
        // again.
        await expect(page.locator(`[data-session-id="${ORDINARY_IDS[0]}"]`)).toHaveCount(0);

        const restored = await watchViewRestore(page, ORDINARY_IDS[0]);
        await openAgentFromRail(page, ORDINARY_IDS[0]);
        await expectOrdinaryConversationInFront(page, ORDINARY_IDS[0]);
        const restore = await restored();
        // Printed as it is taken and kept on the result whether or not the row passes, as the
        // row below does: the three parts are what reading a slow wake starts from.
        console.log(
          sampleLine("ordinary-wake", wake, ORDINARY_WAKES, {
            totalMs: restore.totalMs,
            resubscribeMs: restore.resubscribeMs,
            replayMs: restore.replayMs,
            renderMs: restore.renderMs,
          })
        );
        test.info().annotations.push(
          {
            description: `${Math.round(restore.totalMs)} ms`,
            type: `an ordinary sleeping view came back, wake ${wake} of ${ORDINARY_WAKES}`,
          },
          {
            description: whereTheWakeWent(restore),
            type: `where that time went, wake ${wake} of ${ORDINARY_WAKES}`,
          }
        );
        return restore;
      } finally {
        await page.close();
      }
    };

    const wakes = await takeEvery(ORDINARY_WAKES, wakeOnce);
    const verdict = judgeMedian(
      "ordinary-wake",
      wakes.map((restore) => restore.totalMs),
      ORDINARY_WAKES,
      ORDINARY_WAKE_MS
    );
    console.log(verdict.summary);
    test.info().annotations.push({
      description: verdict.summary,
      type: `the median this row judged, of ${ORDINARY_WAKES} wakes`,
    });

    expect(
      verdict.inside,
      `the sleeping view of a ${ORDINARY_TURNS}-turn conversation came back at a median of ` +
        `${Math.round(verdict.median)} ms over ${ORDINARY_WAKES} fresh wakes, which must be ` +
        `under ${ORDINARY_WAKE_MS} ms: ${verdict.summary}`
    ).toBe(true);
  } finally {
    await context.close();
  }
});

// R2, k11's one timed claim: a sleeping view at the stream's worst case comes back inside 1.2
// seconds, read as the median of five fresh wakes. It is the worst case on purpose -
// eight agents pinned, each seeded with a conversation at the stream's limit
// (`e2e/live-view-cost.ts`, the rig the untimed half of k11 reads in `chromium`) - so the view
// each wake brings back subscribes again, is answered with two hundred turns of the session's
// own replay, and draws them. The bound is the sum that wake pays: the re-subscribe at about
// 0.2 s, the replay read off the socket at 0.1 to 0.4 s and the render of a limit-sized
// transcript at 0.25 to 0.36 s, which is the largest part; measured 0.66 to 0.82 s on an idle
// `chromium-alone` machine, with 1.2 s the bound over that measured worst with margin for
// run-to-run variance. An ordinary conversation, far below the limit, comes back well under
// half a second, which is the row above and R2's own number.
//
// The row takes five wakes, every one of them, and holds their median - the third smallest -
// under 1.2 s, so three slow wakes fail it even when the other two are fast, and one or two
// slow ones, a slice of the run the machine spent elsewhere, do not. A median is the page's
// only where the machine is the run's alone, which is why the file runs in `chromium-alone`,
// one worker wide. In this pod, beside its other roles, it is not: three runs of eight wakes on
// 2026-11-10 read medians of 1379, 1127 and 1102 ms against minima of 861, 861 and 972 ms, and
// the unmodified copy of this file from that head's parent failed the same bound against that
// head's page (a wake of 1401 ms), so the slow readings were not that head's change to this
// file. Nothing in this pod can measure its load - `/proc/loadavg` reads 0.00 with both CPUs
// busy and `/proc/stat` reports 91% busy either way, both blind under gVisor (measured
// 2026-11-10) - so a host that is slow for as long as it runs and another of this pod's roles
// working beside this run are the same reading from in here.
//
// Each wake is a page of its own, fresh from its own load and closed once its reading is
// taken, so no wake is read on a page an earlier wake has already warmed. The rig is seeded
// once: the replay each session answers with is the same for every wake, and the rail's pins
// are the same eight in the same order.
//
// The clock is the page's own (`watchViewRestore`, installed before the press): the first
// `pointerdown`, taken in the capture phase before any handler of the press runs, to the first
// mutation in which that session's view is in front with a turn drawn in it. Nothing of the
// driver is in the window - a Playwright click's trace snapshots either side of itself are the
// harness's work, not the page's - and every wake is printed as it is taken
// (`TIMING worst-wake sample=...`) and kept on the result whether or not the row passes, with
// the three parts it divides into: the re-subscribe, the session's replay arriving, and the
// view drawing it. The line after the fifth names all five sorted and their median.
//
// The timeout below was budgeted on this node: eight wakes cost it 191 to 219 s, about 24 to
// 27 s a wake, so the five every run takes cost about 120 to 137 s there, which 240 s covers
// with a hundred seconds to spare.
// SLOW(>=2s): five fresh pages, each opening eight live views in turn, each rebuilding a
// two-hundred-turn transcript at the stream's limit, before the sleeping one is brought back;
// every one of the five wakes is taken.
test("a sleeping view at the stream's worst case comes back inside 1.2 seconds at the median of five fresh wakes", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await seedPinnedRigsAtLimit();
  const context = await asUser(browser, "alice");
  try {
    // One wake: a page of its own, which opens all eight pinned views in turn and then comes
    // back to the first. The page is closed when its reading is taken, so nothing this row
    // measures is a second wake on a page that has woken a view already.
    const wakeOnce = async (wake: number) => {
      const page = await context.newPage();
      try {
        await page.goto("/");
        for (const sessionID of COST_RIG_IDS) {
          await openAgentFromRail(page, sessionID);
          await expectConversationInFront(page, sessionID);
        }
        // The first of the eight has been asleep since the third was opened: nothing of it is
        // mounted, it holds no subscription, and coming back to it is the session's replay
        // again.
        await expect(page.locator(`[data-session-id="${COST_RIG_IDS[0]}"]`)).toHaveCount(0);

        const restored = await watchViewRestore(page, COST_RIG_IDS[0]);
        await openAgentFromRail(page, COST_RIG_IDS[0]);
        await expectConversationInFront(page, COST_RIG_IDS[0]);
        const restore = await restored();
        // Printed as it is taken and kept on the result whether or not the row passes: the
        // three parts are what calibrating this bound is argued from, and reading them after
        // the fact costs another five wakes of eight heavy views.
        console.log(
          sampleLine("worst-wake", wake, WAKES, {
            totalMs: restore.totalMs,
            resubscribeMs: restore.resubscribeMs,
            replayMs: restore.replayMs,
            renderMs: restore.renderMs,
          })
        );
        test.info().annotations.push(
          {
            description: `${Math.round(restore.totalMs)} ms`,
            type: `a sleeping view came back, wake ${wake} of ${WAKES}`,
          },
          {
            description: whereTheWakeWent(restore),
            type: `where that time went, wake ${wake} of ${WAKES}`,
          }
        );
        return restore;
      } finally {
        await page.close();
      }
    };

    const wakes = await takeEvery(WAKES, wakeOnce);
    const verdict = judgeMedian(
      "worst-wake",
      wakes.map((restore) => restore.totalMs),
      WAKES,
      WAKE_MS
    );
    console.log(verdict.summary);
    test.info().annotations.push({
      description: verdict.summary,
      type: `the median this row judged, of ${WAKES} wakes`,
    });

    expect(
      verdict.inside,
      `the sleeping view came back at a median of ${Math.round(verdict.median)} ms over ` +
        `${WAKES} fresh wakes, which must be under ${WAKE_MS} ms: ${verdict.summary}`
    ).toBe(true);
  } finally {
    await context.close();
  }
});

// R7, k12's one timed claim: the Agents page of six hundred sessions paints inside 100
// milliseconds and holds the main thread for less than 150 while it does, both read off one
// load, at the median of five fresh loads. The spec measured that on its prototype - drawing
// every row cost 177 to 374 ms with a longest task of up to 290, and the windowed list 23 to
// 40 ms with no long task - so what is timed here is the same thing: the page's own work
// drawing its list of six hundred, with the whole list folded away and then drawn again. The
// app's cold boot is no part of it, since no requirement here changed what a cold boot costs:
// this pod takes about 140 ms to start the page whether it lists ten sessions or six hundred.
//
// The row takes five loads, every one of them, and holds their median, so three slow loads
// fail it even when the other two are fast, and one or two slow ones, a slice of the run the
// machine spent elsewhere, do not. A median is the page's only where the machine is the run's
// alone, which is why the file runs in `chromium-alone`, one worker wide. In this pod, beside
// its other roles, it is not: three runs of twenty loads on 2026-11-10 read medians of 111, 109
// and 101 ms against minima of 90, 57 and 59 ms, and the unmodified copy of this file from that
// head's parent failed the same bound against that head's page (a paint of 128 ms), so the slow
// readings were not that head's change to this file. Why the machine is slow is not something
// a reading here can say: nothing in this pod can measure its load - `/proc/loadavg` reads 0.00
// with both CPUs busy and `/proc/stat` reports 91% busy either way, both blind under gVisor
// (measured 2026-11-10) - so a host that is slow for as long as it runs and another of this
// pod's six roles working beside this run read the same from in here.
//
// What the median catches. On 1ffc8dec, the base of the change that windowed this list, where
// the page draws all six hundred rows, twenty loads on this same node read 256, 575, 270, 488,
// 341, 557, 476, 496, 768, 306, 440, 584, 290, 577, 333, 532, 632, 571, 499 and 438 ms - a
// median of 492 and a floor of 256. No load of the twenty comes under 100 ms, so any five of
// them fail the row.
//
// Both claims are one load's. Each load is scored by the larger of its paint over 100 ms and
// its longest task over 150 ms, so a load inside both bounds scores under 1 and a load over
// either scores 1 or more, and the row holds the median score under 1: three of the five loads
// inside both bounds, each pair taken in one slice. A median of each bound on its own would
// pass two loads that paint slowly and two others that hold the thread, with one clean load
// among the five; the score fails that. Each load is a page of its own, fresh from its own
// load, with one timed redraw and then closed - never a second timed draw on a page that has
// already been timed - so a page warmed by an earlier timing cannot reach a reading a fresh one
// misses.
//
// The 150 ms is this pod's own gap between a windowed draw and an un-windowed one, measured on
// 2026-11-09 with the machine idle. Windowed, three runs of three loads: the median longest
// task read 0, 57 and 60 ms, and the worst single load 113. Un-windowed - the same measurement
// on 1ffc8dec - it read 305, 202 and 257 ms, and the lowest single load 190. So 150 sits in
// the gap: two and a half times the worst windowed median, and a quarter under the lowest
// un-windowed reading, which fails it, as that page fails the paint too. The 50 ms that makes
// a task long to the browser is not the bound, because this two-CPU pod is about twice as slow
// as the prototype the spec measured: a draw of 50 to 90 ms here is that same 23 to 40 ms
// render, not a regression.
//
// The timeout below was budgeted on this machine: twenty loads cost it 83 to 94 s, about 4 to
// 5 s a load, so the five every run takes cost about 21 to 24 s there, which 120 s covers five
// times over.
//
// The press is driven from inside the page, in one `evaluate`, and armed in a timer rather
// than pressed on the `evaluate`'s own line. A Playwright click takes a DOM snapshot for the
// trace either side of itself (`trace: "retain-on-failure"`), and that snapshotting is the
// harness's work, not the page's - with the press driven from the browser it added 25 ms to
// this window and a task of its own. The timer is what leaves a long task to read: React draws
// the rows in a microtask of the task that pressed the toggle, so a press from the `evaluate`
// puts the whole draw inside the driver's one task, which is no task of the page's and is
// never reported as a long one. Every load's figures are printed as it is taken
// (`TIMING agents-600 sample=...`) and kept on the result, and the line after the fifth names
// every load sorted by its score and the median, whether or not the row passes.
// SLOW(>=2s): six hundred sessions seeded, then five fresh pages that each list them all
// before the one draw each of them is timed for.
test("the Agents page paints six hundred sessions inside 100 ms with its longest task under 150 on the same load, at the median of five fresh loads", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await setLiveSessions(workers());
  const context = await asUser(browser, "alice");
  try {
    // One load: a page of its own, which lists all six hundred, folds them away and then draws
    // them once. The page is closed when its reading is taken, so nothing this row measures is
    // a second draw on a page that has drawn the list already.
    const paintOnce = async (load: number) => {
      const page = await context.newPage();
      try {
        // Before the page's own scripts, so every long task of the page is on the record.
        await page.addInitScript(() => {
          const paint: NonNullable<Window["__agentsPaint"]> = { longTasks: [] };
          window.__agentsPaint = paint;
          new PerformanceObserver((list) => {
            for (const entry of list.getEntries()) {
              paint.longTasks.push({
                duration: entry.duration,
                end: entry.startTime + entry.duration,
                start: entry.startTime,
              });
            }
          }).observe({ entryTypes: ["longtask"] });
        });

        await page.goto("/agents");
        // All six hundred are listed, and the window has drawn the part of them the screen holds.
        await expect(page.getByTestId("agents-group-count-idle")).toHaveText("(600)");
        await expect(page.locator("[data-agent-row]").first()).toBeVisible();
        await page.getByTestId("agents-group-toggle-idle").click();
        await expect(page.locator("[data-agent-row]")).toHaveCount(0);

        const measured = await page.evaluate(async () => {
          const paint = window.__agentsPaint;
          const toggle = document.querySelector<HTMLElement>(
            '[data-testid="agents-group-toggle-idle"]'
          );
          if (paint === undefined || toggle === null) throw new Error("the page is not ready");
          const rows = Promise.withResolvers<number>();
          const watch = new MutationObserver(() => {
            if (document.querySelector("[data-agent-row]") === null) return;
            watch.disconnect();
            rows.resolve(performance.now());
          });
          watch.observe(document.body, { childList: true, subtree: true });
          paint.longTasks = [];
          // The press is armed in a timer rather than pressed here: this `evaluate` is the
          // driver's own task, and React draws the rows in a microtask of whatever task pressed
          // the toggle, so a press on this line puts the whole draw inside the driver's task,
          // which the browser never counts as a task of the page's. From the timer the press,
          // the draw and the mutation that ends the window are one task of the page's own.
          let startedAt = 0;
          setTimeout(() => {
            startedAt = performance.now();
            toggle.click();
          });
          const rowsAt = await rows.promise;
          // The browser hands a long task to the observer in a task of its own, once the task
          // that ran it has ended, so a read taken inside the draw's own task finds nothing
          // however long the page held the thread: that is what made this reading inert. Two
          // turns of the event loop have carried every entry read here, and the wait is ten of
          // them rather than a deadline in milliseconds: a page that is still drawing lets no
          // timer run, so a deadline would be spent by the very draw this reads - at the
          // un-windowed base a quarter of a second ran out before the entry arrived and the
          // row read 0 for a task of 221 ms.
          let held: { duration: number; end: number; start: number }[] = [];
          for (let turn = 0; turn < 10 && held.length === 0; turn += 1) {
            await new Promise((resolve) => setTimeout(resolve, 0));
            held = paint.longTasks.filter((task) => task.end > startedAt && task.start < rowsAt);
          }
          return {
            drawn: document.querySelectorAll("[data-agent-row]").length,
            held,
            paintMs: rowsAt - startedAt,
          };
        });
        const longest = Math.max(0, ...measured.held.map((task) => task.duration));
        // Printed as it is taken and kept on the result whether or not the row passes.
        console.log(
          sampleLine("agents-600", load, LOADS, {
            paintMs: measured.paintMs,
            longestTaskMs: longest,
            drawn: measured.drawn,
          })
        );
        test.info().annotations.push(
          {
            description: `${Math.round(measured.paintMs)} ms, ${measured.drawn} rows drawn of 600`,
            type: `600 sessions painted, load ${load} of ${LOADS}`,
          },
          {
            description: `${Math.round(longest)} ms`,
            type: `longest task while they painted, load ${load} of ${LOADS}`,
          }
        );
        // The draw was of the whole list: every session is still counted, and the window drew
        // the rows the screen holds rather than a handful left over from the fold.
        await expect(page.getByTestId("agents-group-count-idle")).toHaveText("(600)");
        expect(
          measured.drawn,
          `load ${load} of ${LOADS} drew ${measured.drawn} rows`
        ).toBeGreaterThan(5);
        return { longestTaskMs: longest, paintMs: measured.paintMs };
      } finally {
        await page.close();
      }
    };

    // Each load's paint and longest task are judged together, as the one load's they are.
    const loads = await takeEvery(LOADS, paintOnce);
    const verdict = judgeSameLoad("agents-600", loads, LOADS, {
      longestTaskMs: LONGEST_TASK_MS,
      paintMs: PAINT_MS,
    });
    console.log(verdict.summary);
    test.info().annotations.push({
      description: verdict.summary,
      type: `the median load this row judged, of ${LOADS}`,
    });

    expect(
      verdict.inside,
      `six hundred sessions painted over ${LOADS} fresh loads at a median score of ` +
        `${verdict.median.toFixed(2)}, each load scored by the larger of its paint over ` +
        `${PAINT_MS} ms and its longest task over ${LONGEST_TASK_MS} ms, which must be under 1: ` +
        `${verdict.summary}`
    ).toBe(true);
  } finally {
    await context.close();
  }
});
