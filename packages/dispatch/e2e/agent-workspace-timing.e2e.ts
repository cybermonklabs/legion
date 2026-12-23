/** @stack real times the page against six hundred sessions of the fake registry and a limit-sized
 *  transcript the relay replays, both of which a recording would freeze */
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

declare global {
  interface Window {
    __agentsPaint?: { longTasks: { duration: number; end: number; start: number }[] };
  }
}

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

const ORDINARY_IDS = [
  "01a0e812-0d17-7000-8000-000000000001",
  "01a0e812-0d17-7000-8000-000000000002",
  "01a0e812-0d17-7000-8000-000000000003",
];

const ORDINARY_TURNS = 6;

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

async function expectOrdinaryConversationInFront(page: Page, sessionID: string): Promise<void> {
  await expect(frontLiveView(page)).toHaveAttribute("data-session-id", sessionID);
  await expect(frontTurns(page)).toHaveCount(ORDINARY_TURNS);
}

const ORDINARY_WAKE_MS = 500;
const ORDINARY_WAKES = 5;
const WAKE_MS = 1_200;
const WAKES = 8;
const PAINT_MS = 100;
const LONGEST_TASK_MS = 150;
const LOADS = 20;

interface Walk<Reading> {
  judged: Reading;
  judgedAt: number;
  readings: Reading[];
}

async function walkUntilInside<Reading>(walk: {
  cap: number;
  inside: (reading: Reading) => boolean;
  ms: (reading: Reading) => number;
  take: (reading: number) => Promise<Reading>;
}): Promise<Walk<Reading>> {
  const readings: Reading[] = [];
  for (let reading = 1; reading <= walk.cap; reading += 1) {
    const taken = await walk.take(reading);
    readings.push(taken);
    if (walk.inside(taken)) return { judged: taken, judgedAt: reading, readings };
  }
  let judgedAt = 0;
  readings.forEach((taken, index) => {
    if (walk.ms(taken) < walk.ms(readings[judgedAt])) judgedAt = index;
  });
  return { judged: readings[judgedAt], judgedAt: judgedAt + 1, readings };
}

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

// SLOW(>=2s): up to five fresh pages, each opening three live views in turn before the
test("a sleeping view of an ordinary conversation comes back with its fastest wake inside half a second", async ({
  browser,
}) => {
  await seedPinnedOrdinaryRigs();
  const context = await asUser(browser, "alice");
  try {
    const wakeOnce = async (wake: number) => {
      const page = await context.newPage();
      try {
        await page.goto("/");
        for (const sessionID of ORDINARY_IDS) {
          await openAgentFromRail(page, sessionID);
          await expectOrdinaryConversationInFront(page, sessionID);
        }
        await expect(page.locator(`[data-session-id="${ORDINARY_IDS[0]}"]`)).toHaveCount(0);

        const restored = await watchViewRestore(page, ORDINARY_IDS[0]);
        await openAgentFromRail(page, ORDINARY_IDS[0]);
        await expectOrdinaryConversationInFront(page, ORDINARY_IDS[0]);
        const restore = await restored();
        test.info().annotations.push(
          {
            description: `${Math.round(restore.totalMs)} ms`,
            type: `an ordinary sleeping view came back, wake ${wake} of up to ${ORDINARY_WAKES}`,
          },
          {
            description: whereTheWakeWent(restore),
            type: `where that time went, wake ${wake} of up to ${ORDINARY_WAKES}`,
          }
        );
        return restore;
      } finally {
        await page.close();
      }
    };

    const walked = await walkUntilInside({
      cap: ORDINARY_WAKES,
      inside: (restore: ViewRestore) => restore.totalMs < ORDINARY_WAKE_MS,
      ms: (restore: ViewRestore) => restore.totalMs,
      take: wakeOnce,
    });
    const readings = walked.readings.map((taken) => `${Math.round(taken.totalMs)} ms`).join(", ");
    test.info().annotations.push({
      description:
        `wake ${walked.judgedAt}, ${Math.round(walked.judged.totalMs)} ms; ` +
        `every wake taken, in order: ${readings}`,
      type: `the wake this row judged, ${walked.readings.length} of up to ${ORDINARY_WAKES} taken`,
    });

    expect(
      walked.judged.totalMs,
      `the sleeping view of a ${ORDINARY_TURNS}-turn conversation came back in ${readings} ` +
        `over ${walked.readings.length} fresh wakes of up to ${ORDINARY_WAKES}, the fastest of ` +
        `them wake ${walked.judgedAt} at ${Math.round(walked.judged.totalMs)} ms`
    ).toBeLessThan(ORDINARY_WAKE_MS);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): up to eight fresh pages, each opening eight live views in turn, each rebuilding
test("a sleeping view at the stream's worst case comes back with its fastest wake inside 1.2 seconds", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await seedPinnedRigsAtLimit();
  const context = await asUser(browser, "alice");
  try {
    const wakeOnce = async (wake: number) => {
      const page = await context.newPage();
      try {
        await page.goto("/");
        for (const sessionID of COST_RIG_IDS) {
          await openAgentFromRail(page, sessionID);
          await expectConversationInFront(page, sessionID);
        }
        await expect(page.locator(`[data-session-id="${COST_RIG_IDS[0]}"]`)).toHaveCount(0);

        const restored = await watchViewRestore(page, COST_RIG_IDS[0]);
        await openAgentFromRail(page, COST_RIG_IDS[0]);
        await expectConversationInFront(page, COST_RIG_IDS[0]);
        const restore = await restored();
        test.info().annotations.push(
          {
            description: `${Math.round(restore.totalMs)} ms`,
            type: `a sleeping view came back, wake ${wake} of up to ${WAKES}`,
          },
          {
            description: whereTheWakeWent(restore),
            type: `where that time went, wake ${wake} of up to ${WAKES}`,
          }
        );
        return restore;
      } finally {
        await page.close();
      }
    };

    const walked = await walkUntilInside({
      cap: WAKES,
      inside: (restore: ViewRestore) => restore.totalMs < WAKE_MS,
      ms: (restore: ViewRestore) => restore.totalMs,
      take: wakeOnce,
    });
    const readings = walked.readings.map((taken) => `${Math.round(taken.totalMs)} ms`).join(", ");
    test.info().annotations.push({
      description:
        `wake ${walked.judgedAt}, ${Math.round(walked.judged.totalMs)} ms; ` +
        `every wake taken, in order: ${readings}`,
      type: `the wake this row judged, ${walked.readings.length} of up to ${WAKES} taken`,
    });

    expect(
      walked.judged.totalMs,
      `the sleeping view came back in ${readings} over ${walked.readings.length} fresh wakes ` +
        `of up to ${WAKES}, the fastest of them wake ${walked.judgedAt} at ` +
        `${Math.round(walked.judged.totalMs)} ms`
    ).toBeLessThan(WAKE_MS);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): six hundred sessions seeded, then up to twenty pages that each list them all
test("the Agents page paints six hundred sessions with a load inside 100 ms whose longest task is under 150, the first of up to twenty", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await setLiveSessions(workers());
  const context = await asUser(browser, "alice");
  try {
    const paintOnce = async (load: number) => {
      const page = await context.newPage();
      try {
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
          let startedAt = 0;
          setTimeout(() => {
            startedAt = performance.now();
            toggle.click();
          });
          const rowsAt = await rows.promise;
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
        test.info().annotations.push(
          {
            description: `${Math.round(measured.paintMs)} ms, ${measured.drawn} rows drawn of 600`,
            type: `600 sessions painted, load ${load} of up to ${LOADS}`,
          },
          {
            description: `${Math.round(longest)} ms`,
            type: `longest task while they painted, load ${load} of up to ${LOADS}`,
          }
        );
        await expect(page.getByTestId("agents-group-count-idle")).toHaveText("(600)");
        expect(
          measured.drawn,
          `load ${load} of up to ${LOADS} drew ${measured.drawn} rows`
        ).toBeGreaterThan(5);
        return { longest, paintMs: measured.paintMs };
      } finally {
        await page.close();
      }
    };

    const walked = await walkUntilInside({
      cap: LOADS,
      inside: (load: { longest: number; paintMs: number }) =>
        load.paintMs < PAINT_MS && load.longest < LONGEST_TASK_MS,
      ms: (load: { longest: number; paintMs: number }) => load.paintMs,
      take: paintOnce,
    });
    const readings = walked.readings.map((load) => `${Math.round(load.paintMs)} ms`).join(", ");
    const held = walked.readings.map((load) => `${Math.round(load.longest)} ms`).join(", ");
    test.info().annotations.push({
      description:
        `load ${walked.judgedAt}, ${Math.round(walked.judged.paintMs)} ms painting and ` +
        `${Math.round(walked.judged.longest)} ms holding the thread; every load taken, in ` +
        `order: ${readings}; the thread each of them held: ${held}`,
      type: `the load this row judged, ${walked.readings.length} of up to ${LOADS} taken`,
    });

    expect
      .soft(
        walked.judged.longest,
        `the longest task while they painted was ${held} over ${walked.readings.length} fresh ` +
          `loads of up to ${LOADS}, and load ${walked.judgedAt}, the one judged, held the ` +
          `thread ${Math.round(walked.judged.longest)} ms`
      )
      .toBeLessThan(LONGEST_TASK_MS);
    expect(
      walked.judged.paintMs,
      `six hundred sessions painted in ${readings} over ${walked.readings.length} fresh loads ` +
        `of up to ${LOADS}, and load ${walked.judgedAt}, the one judged, in ` +
        `${Math.round(walked.judged.paintMs)} ms`
    ).toBeLessThan(PAINT_MS);
  } finally {
    await context.close();
  }
});
