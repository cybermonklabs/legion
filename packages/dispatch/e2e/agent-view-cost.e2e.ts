/** @stack real every view opens on a transcript at the stream's limit the relay replays, and the
 *  gap row turns on the relay itself: a frame published while a viewer is subscribed reaches the
 *  page, and one published to a sleeping view reaches nobody and is kept nowhere */
import { publishAgentStreamFrame } from "./api";
import { chromiumLaunch } from "./chromium-network";
import {
  COST_RIG_IDS,
  COST_RIG_TURNS,
  expectConversationInFront,
  frontTurns,
  seedPinnedRigsAtLimit,
} from "./live-view-cost";
import {
  drawnLiveViews,
  heapBytes,
  keepEveryViewAwake,
  openAgentSubscriptions,
  readLiveViews,
} from "./live-views";
import { openAgentFromRail } from "./rail";
import { armTurnRenders, readTurnRenders, watchTurnRenders } from "./react-renders";
import { expect, test } from "./test";
import { asUser } from "./users";

test.use({ launchOptions: chromiumLaunch({ args: ["--enable-precise-memory-info"] }) });

function publishedTurn(sessionID: string, seq: number, text: string): Promise<{ ok: boolean }> {
  return publishAgentStreamFrame(sessionID, {
    kind: "message",
    message: {
      at: 1_000 + seq * 1_000,
      id: `published-${seq}`,
      parts: [{ text, type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq,
    v: 1,
  });
}

// SLOW(>=2s): eight live views opened in turn, each rebuilding a two-hundred-turn transcript at
test("eight agents opened in turn cost the page two live views, not eight", async ({ browser }) => {
  test.setTimeout(180_000);
  await seedPinnedRigsAtLimit();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    // The heap of the shell with its rail and no live view at all, which is what the eight
    // opens below are measured against: this instant's reading is the measurement itself, and
    // the branch on it asks only whether this browser reports a heap.
    const heapBefore = await heapBytes(page);

    const subscriptions: number[] = [];
    const drawn: number[] = [];
    for (const sessionID of COST_RIG_IDS) {
      await openAgentFromRail(page, sessionID);
      await expectConversationInFront(page, sessionID);
      subscriptions.push(await openAgentSubscriptions(page));
      drawn.push(await drawnLiveViews(page).count());
    }
    // The heap with the eight open, read once as the measurement, and branched on only for
    // whether this browser reports a heap at all.
    const heapAfter = await heapBytes(page);

    test.info().annotations.push(
      { description: subscriptions.join(", "), type: "agent subscriptions after each open" },
      { description: drawn.join(", "), type: "conversations drawn after each open" },
      {
        description:
          heapBefore === null || heapAfter === null
            ? "this browser does not report performance.memory"
            : `${(heapBefore / 1e6).toFixed(1)} MB before any view, ` +
              `${(heapAfter / 1e6).toFixed(1)} MB with eight agents open`,
        type: "heap",
      }
    );

    const heldSubscriptions = `the socket held ${subscriptions.join(", ")} agent subscriptions after the eight opens`;
    expect(Math.min(...subscriptions), heldSubscriptions).toBeGreaterThanOrEqual(1);
    expect(Math.max(...subscriptions), heldSubscriptions).toBeLessThanOrEqual(2);
    const hadDrawn = `the page had drawn ${drawn.join(", ")} conversations after the eight opens`;
    expect(Math.min(...drawn), hadDrawn).toBeGreaterThanOrEqual(1);
    expect(Math.max(...drawn), hadDrawn).toBeLessThanOrEqual(2);
    const views = (await readLiveViews(page)).views;
    expect(Object.keys(views).sort()).toEqual([...COST_RIG_IDS].sort());
    expect(Object.values(views).filter((view) => view.state !== "asleep")).toHaveLength(2);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): eight live views opened in turn and all eight kept, each holding a two-hundred-turn
test("with the sleep rule off, the same eight agents cost the page eight live views", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await seedPinnedRigsAtLimit();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await keepEveryViewAwake(page);
    await page.goto("/");
    for (const sessionID of COST_RIG_IDS) {
      await openAgentFromRail(page, sessionID);
      await expectConversationInFront(page, sessionID);
    }

    const subscriptions = await openAgentSubscriptions(page);
    await expect(drawnLiveViews(page)).toHaveCount(COST_RIG_IDS.length);
    const drawn = await drawnLiveViews(page).count();
    test
      .info()
      .annotations.push(
        { description: `${subscriptions}`, type: "agent subscriptions with the sleep rule off" },
        { description: `${drawn}`, type: "conversations drawn with the sleep rule off" }
      );
    expect(subscriptions).toBe(COST_RIG_IDS.length);
    expect(subscriptions, "a reading k11's first assertion refuses").toBeGreaterThan(2);
    expect(drawn, "a reading k11's second assertion refuses").toBeGreaterThan(2);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): four live views opened in turn, each rebuilding a two-hundred-turn transcript at
test("a sleeping view leaves no session publishing", async ({ browser }) => {
  test.setTimeout(180_000);
  await seedPinnedRigsAtLimit();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    await openAgentFromRail(page, COST_RIG_IDS[0]);
    await expectConversationInFront(page, COST_RIG_IDS[0]);

    await publishedTurn(COST_RIG_IDS[0], COST_RIG_TURNS + 1, "Published while a viewer watched.");
    await expect(frontTurns(page)).toHaveCount(COST_RIG_TURNS + 1);
    await expect(page.getByText("Published while a viewer watched.")).toBeVisible();

    await openAgentFromRail(page, COST_RIG_IDS[1]);
    await expectConversationInFront(page, COST_RIG_IDS[1]);
    await openAgentFromRail(page, COST_RIG_IDS[2]);
    await expectConversationInFront(page, COST_RIG_IDS[2]);
    const asleep = await readLiveViews(page);
    expect(asleep.views[COST_RIG_IDS[0]]?.state).toBe("asleep");
    expect(asleep.agentSubscriptions).toBe(2);
    await expect(page.locator(`[data-session-id="${COST_RIG_IDS[0]}"]`)).toHaveCount(0);

    await publishedTurn(COST_RIG_IDS[0], COST_RIG_TURNS + 2, "Published while nobody watched.");
    await openAgentFromRail(page, COST_RIG_IDS[0]);
    await expectConversationInFront(page, COST_RIG_IDS[0]);
    await expect(page.getByText("Published while nobody watched.")).toHaveCount(0);
    await expect(page.getByText("Published while a viewer watched.")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two live views, each a two-hundred-turn transcript at the stream's limit.
test("the view a press puts behind renders none of its turns again", async ({ browser }) => {
  test.setTimeout(120_000);
  await seedPinnedRigsAtLimit();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await watchTurnRenders(page);
    await page.goto("/");
    const [behind, front] = COST_RIG_IDS;
    await openAgentFromRail(page, behind);
    await expectConversationInFront(page, behind);
    expect(await armTurnRenders(page, behind)).toBe(COST_RIG_TURNS);

    await openAgentFromRail(page, front);
    await expectConversationInFront(page, front);
    const renders = await readTurnRenders(page);
    expect(renders.commits, "no commit of the press found the view behind").toBeGreaterThan(0);
    expect(renders, "turns of the view behind rendered or mounted again by the press").toEqual({
      commits: renders.commits,
      renders: 0,
      turnsArmed: COST_RIG_TURNS,
      turnsKept: COST_RIG_TURNS,
      turnsLast: COST_RIG_TURNS,
    });
  } finally {
    await context.close();
  }
});
