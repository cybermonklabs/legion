/** @stack real a view that sleeps and comes back is answered with the session's replay, which the
 *  live relay alone gives; a reply seeded through Dispatch after load changes the unread count the
 *  rail reads, and the view in front writes the read mark that clears it */
import { type FakeSession, setLiveSessions } from "./agents";
import {
  createAgentMessage,
  publishAgentStreamFrame,
  putAgentState,
  replyToMessageDelivery,
} from "./api";
import { FRONT_LIVE_VIEW, frontLiveView, readLiveViews } from "./live-views";
import {
  expectRailAgents,
  openAgentFromRail,
  openInboxFromRail,
  openRail,
  railAgentRow,
} from "./rail";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const RIG_IDS = [
  "01a0e300-4848-7473-acc5-000000000001",
  "01a0e300-4848-7473-acc5-000000000002",
  "01a0e300-4848-7473-acc5-000000000003",
  "01a0e300-4848-7473-acc5-000000000004",
  "01a0e300-4848-7473-acc5-000000000005",
  "01a0e300-4848-7473-acc5-000000000006",
  "01a0e300-4848-7473-acc5-000000000007",
  "01a0e300-4848-7473-acc5-000000000008",
];

const TURNS = 40;

function rig(index: number): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: `/workspaces/rig-${index + 1}`,
    last_seen: Date.now() - 5_000,
    machine_id: "view-host",
    roles: [],
    session_id: RIG_IDS[index],
    title: `Rig ${index + 1}`,
  };
}

function seedTranscript(index: number, context?: { contextWindow: number; tokens: number }) {
  const frames: object[] = Array.from({ length: TURNS }, (_, turn) => ({
    kind: "message",
    message: {
      at: 1_000 + turn * 1_000,
      id: `m${turn}`,
      parts: [
        {
          text: `Rig ${index + 1} turn ${turn}: ${"the relay carries this turn to the viewer. ".repeat(4)}`,
          type: "text",
        },
      ],
      role: turn % 2 === 0 ? "user" : "assistant",
      streaming: false,
    },
    seq: turn + 1,
    v: 1,
  }));
  if (context !== undefined) {
    frames.push({ ...context, kind: "context", seq: TURNS + 1, v: 1 });
  }
  return publishAgentStreamFrame(
    RIG_IDS[index],
    { frames, session_id: RIG_IDS[index], v: 1 },
    "replay"
  );
}

async function seedPinnedRigs(count: number): Promise<void> {
  await setLiveSessions(Array.from({ length: count }, (_, index) => rig(index)));
  for (let index = 0; index < count; index += 1) {
    await seedTranscript(index);
    await putAgentState(RIG_IDS[index], { pinned: true });
  }
}

async function seedUnreadReply(sessionId: string, body: string): Promise<void> {
  const asked = await createAgentMessage(sessionId, { body: "How far along?", delivery: "aside" });
  await replyToMessageDelivery(asked.id, { attempt: 1, body }, { id: sessionId, kind: "session" });
}

function frontThread(page: Page): Locator {
  return frontLiveView(page).getByTestId("agent-thread");
}

function frontComposer(page: Page): Locator {
  return frontLiveView(page).getByTestId("agent-composer").locator("textarea");
}

async function expectInFront(page: Page, index: number): Promise<void> {
  await expect(frontLiveView(page)).toHaveAttribute("data-session-id", RIG_IDS[index]);
  await expect(frontThread(page)).toContainText(`Rig ${index + 1} turn 0:`);
}

function topTurn(page: Page): Promise<{ id: string; top: number }> {
  return page.evaluate((front) => {
    const thread = document.querySelector<HTMLElement>(`${front} [data-testid="agent-thread"]`);
    if (thread === null) throw new Error("no thread in the view in front");
    const edge = thread.getBoundingClientRect().top;
    for (const turn of thread.querySelectorAll<HTMLElement>("[data-message-id]")) {
      const box = turn.getBoundingClientRect();
      if (box.bottom > edge && box.top < edge + thread.clientHeight) {
        return { id: turn.getAttribute("data-message-id") ?? "", top: Math.round(box.top - edge) };
      }
    }
    throw new Error("no turn in view");
  }, FRONT_LIVE_VIEW);
}

async function scrollThreadTo(page: Page, top: number): Promise<void> {
  await frontThread(page).evaluate((thread, to) => {
    const scrolled = Promise.withResolvers<void>();
    if (Math.abs(thread.scrollTop - to) < 1) {
      scrolled.resolve();
      return scrolled.promise;
    }
    thread.addEventListener("scroll", () => scrolled.resolve(), { once: true });
    thread.scrollTo(0, to);
    return scrolled.promise;
  }, top);
}

// SLOW(>=2s): five page views of one row - three live views, the Inbox, and the first view
test("a pinned agent comes back with its draft, its place and its Jump to latest @phone", async ({
  browser,
}) => {
  await seedPinnedRigs(3);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    await openAgentFromRail(page, RIG_IDS[0]);
    await expectInFront(page, 0);

    await frontComposer(page).fill("the draft that outlives the view");
    await scrollThreadTo(page, 1_200);
    const place = await topTurn(page);
    await expect(frontLiveView(page).getByTestId("jump-to-latest")).toBeVisible();

    await openAgentFromRail(page, RIG_IDS[1]);
    await expectInFront(page, 1);
    await openAgentFromRail(page, RIG_IDS[2]);
    await expectInFront(page, 2);
    expect((await readLiveViews(page)).views[RIG_IDS[0]]?.state).toBe("asleep");
    await openInboxFromRail(page);

    await openAgentFromRail(page, RIG_IDS[0]);
    await expectInFront(page, 0);
    await expect(frontComposer(page)).toHaveValue("the draft that outlives the view");
    await expect.poll(() => topTurn(page)).toMatchObject({ id: place.id });
    expect(Math.abs((await topTurn(page)).top - place.top)).toBeLessThanOrEqual(2);
    await expect(frontLiveView(page).getByTestId("jump-to-latest")).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): eight live views opened in turn, each rebuilding a forty-turn transcript.
test("opening all eight pinned agents in turn closes none and refuses none", async ({
  browser,
}) => {
  await seedPinnedRigs(8);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    await expectRailAgents(page, RIG_IDS);

    for (let index = 0; index < RIG_IDS.length; index += 1) {
      await openAgentFromRail(page, RIG_IDS[index]);
      await expectInFront(page, index);
      await expect(page.getByTestId("agent-stream-unavailable")).toHaveCount(0);
    }

    await expectRailAgents(page, RIG_IDS);
    const views = (await readLiveViews(page)).views;
    expect(Object.keys(views).sort()).toEqual([...RIG_IDS].sort());
    expect(views[RIG_IDS[7]]?.state).toBe("live");
    expect(views[RIG_IDS[6]]?.state).toBe("live 30s");
    for (const asleep of RIG_IDS.slice(0, 6)) {
      expect(views[asleep]?.state).toBe("asleep");
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): four live views opened in turn, each rebuilding a forty-turn transcript.
test("a view that slept comes back with its conversation and says that it came back", async ({
  browser,
}) => {
  await seedPinnedRigs(3);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    await openAgentFromRail(page, RIG_IDS[0]);
    await expectInFront(page, 0);
    await openAgentFromRail(page, RIG_IDS[1]);
    await openAgentFromRail(page, RIG_IDS[2]);
    await expectInFront(page, 2);

    await expect(page.locator(`[data-session-id="${RIG_IDS[0]}"]`)).toHaveCount(0);
    expect((await readLiveViews(page)).views[RIG_IDS[0]]?.state).toBe("asleep");

    await openAgentFromRail(page, RIG_IDS[0]);
    await expectInFront(page, 0);
    await expect(frontThread(page)).toContainText(`Rig 1 turn ${TURNS - 1}:`);
    await expect(
      frontLiveView(page).getByTitle("Connection to the session's conversation: Live")
    ).toBeVisible();
    await expect
      .poll(async () => (await readLiveViews(page)).views[RIG_IDS[0]]?.state)
      .toBe("live");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seed a reply and open two conversations without reading the agent that replied.
test("a pin keeps its name, running mark and unread count while other views are open", async ({
  browser,
}) => {
  await seedPinnedRigs(3);
  await seedUnreadReply(RIG_IDS[0], "Still building.");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    await openAgentFromRail(page, RIG_IDS[1]);
    await expectInFront(page, 1);
    await openAgentFromRail(page, RIG_IDS[2]);
    await expectInFront(page, 2);

    await openRail(page);
    const row = railAgentRow(page, RIG_IDS[0]);
    await expect(row.getByRole("link", { exact: true, name: "Running Rig 1" })).toBeVisible();
    await expect(row.getByRole("img", { exact: true, name: "Running" })).toBeVisible();
    await expect(row.getByTitle("New reply 1")).toHaveText("1");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three live views opened, three replies seeded through Dispatch, and a fourth
test("a reply for a lingering or sleeping agent leaves its count standing until it is opened", async ({
  browser,
}) => {
  await seedPinnedRigs(3);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    await openAgentFromRail(page, RIG_IDS[0]);
    await expectInFront(page, 0);
    await openAgentFromRail(page, RIG_IDS[1]);
    await expectInFront(page, 1);
    await openAgentFromRail(page, RIG_IDS[2]);
    await expectInFront(page, 2);

    await seedUnreadReply(RIG_IDS[2], "Answering the one in front.");
    await seedUnreadReply(RIG_IDS[1], "Answering the one lingering.");
    await seedUnreadReply(RIG_IDS[0], "Answering the one asleep.");

    await openRail(page);
    await expect(railAgentRow(page, RIG_IDS[1]).getByTitle("New reply 1")).toHaveText("1");
    await expect(railAgentRow(page, RIG_IDS[0]).getByTitle("New reply 1")).toHaveText("1");
    await expect(railAgentRow(page, RIG_IDS[2]).getByTitle(/^New repl/)).toHaveCount(0);

    await openAgentFromRail(page, RIG_IDS[0]);
    await expectInFront(page, 0);
    await expect(frontThread(page)).toContainText("Answering the one asleep.");
    await openRail(page);
    await expect(railAgentRow(page, RIG_IDS[0]).getByTitle(/^New repl/)).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): four live views opened in turn, each rebuilding a forty-turn transcript.
test("an agent whose view slept after a context frame shows its ring again when it wakes", async ({
  browser,
}) => {
  await seedPinnedRigs(3);
  await seedTranscript(0, { contextWindow: 200_000, tokens: 68_000 });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    await openAgentFromRail(page, RIG_IDS[0]);
    await expectInFront(page, 0);
    await expect(frontLiveView(page).getByTestId("agent-context-share")).toContainText("34%");

    await openAgentFromRail(page, RIG_IDS[1]);
    await openAgentFromRail(page, RIG_IDS[2]);
    await expectInFront(page, 2);
    expect((await readLiveViews(page)).views[RIG_IDS[0]]?.state).toBe("asleep");

    await openAgentFromRail(page, RIG_IDS[0]);
    await expectInFront(page, 0);
    await expect(frontLiveView(page).getByTestId("agent-context-share")).toContainText("34%");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two live views opened from the rail before the one Back this row reads.
test("Back walks the pages the reader came from, not the agents they looked at", async ({
  browser,
}) => {
  await seedPinnedRigs(3);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();

    await openAgentFromRail(page, RIG_IDS[0]);
    await expectInFront(page, 0);
    await openAgentFromRail(page, RIG_IDS[1]);
    await expectInFront(page, 1);

    await page.goBack();
    await expect(page).toHaveURL(/\/$/);
    await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a hard-loaded live view, the Inbox, and that view again.
test("a hard load of an unpinned agent's live view draws it, and the Inbox and back keeps it", async ({
  browser,
}) => {
  await setLiveSessions([rig(0), rig(1)]);
  await seedTranscript(1);
  await putAgentState(RIG_IDS[0], { pinned: true });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/agents/${RIG_IDS[1]}/live`);
    await expectInFront(page, 1);
    const footer = frontLiveView(page).getByTestId("agent-composer-footer");
    await expect(footer.getByTestId("agent-footer-machine")).toHaveText("view-host");
    await expect(footer.getByTestId("agent-footer-dir")).toContainText("/workspaces/rig-2");
    await expectRailAgents(page, [RIG_IDS[0]]);

    await openInboxFromRail(page);
    await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
    await page.goBack();

    await expectInFront(page, 1);
    await expect(
      frontLiveView(page).getByTestId("agent-composer-footer").getByTestId("agent-footer-machine")
    ).toHaveText("view-host");
  } finally {
    await context.close();
  }
});
