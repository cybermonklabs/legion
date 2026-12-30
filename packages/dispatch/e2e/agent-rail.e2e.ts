/** @stack real a pin is the viewer's per-agent state written to the server and read back - from the
 *  rail row, the Agents row and the live view header, in a second browser context that reloaded
 *  nothing, and out of this browser's own old list into what Dispatch stores */
import { agentRow, type FakeSession, setLiveSessions } from "./agents";
import { createAgentMessage, getAgentStates, putAgentState, replyToMessageDelivery } from "./api";
import {
  closeRail,
  expectRailAgents,
  openRail,
  RAIL_AGENTS_ID,
  railAgentIds,
  railAgentRow,
  railAgentRows,
  railAgents,
  railAgentsFold,
  railIsSheet,
} from "./rail";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const ALPHA = "01a0e200-4848-7473-acc5-00000000000a";
const BETA = "01a0e200-4848-7473-acc5-00000000000b";
const GAMMA = "01a0e200-4848-7473-acc5-00000000000c";

const NO_PINS_TEXT = "Pin an agent on the Agents page, or in its live view, to keep it here.";

function agent(sessionId: string, title: string): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: `/workspaces/${title.toLowerCase()}`,
    last_seen: Date.now() - 5_000,
    machine_id: "rail-host",
    roles: [],
    session_id: sessionId,
    title,
  };
}

function railSessions(): FakeSession[] {
  return [agent(ALPHA, "Alpha"), agent(BETA, "Beta"), agent(GAMMA, "Gamma")];
}

async function seedUnreadReplies(sessionId: string, count: number): Promise<void> {
  const asked = await createAgentMessage(sessionId, {
    body: "Where did the build go?",
    delivery: "aside",
  });
  for (let index = 0; index < count; index += 1) {
    await replyToMessageDelivery(
      asked.id,
      { attempt: 1, body: `Answer ${index}` },
      { id: sessionId, kind: "session" },
      { followUp: index > 0 }
    );
  }
}

function agentsPagePin(page: Page, sessionId: string, label: string) {
  return agentRow(page, sessionId).getByRole("button", { exact: true, name: label });
}

function liveViewPin(page: Page, label: string) {
  return page.getByTestId("agent-view-header").getByRole("button", { exact: true, name: label });
}

async function openLiveViewFromAgentsPage(page: Page, sessionId: string, title: string) {
  await agentRow(page, sessionId)
    .getByRole("link", { name: `Open live conversation with ${title}` })
    .click();
  await expect(page.getByTestId("agent-view-header")).toBeVisible();
}

// SLOW(>=2s): a reset, two seeded replies and the shell's first load before the rail is read.
test("the Agents heading folds rows that are exactly the person's pinned agents @phone", async ({
  browser,
}) => {
  await setLiveSessions(railSessions());
  await seedUnreadReplies(ALPHA, 2);
  await putAgentState(ALPHA, { pinned: true });
  await putAgentState(BETA, { pinned: true });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    await openRail(page);

    await expectRailAgents(page, [ALPHA, BETA]);
    await expect(railAgentRow(page, GAMMA)).toHaveCount(0);

    const alphaRow = railAgentRow(page, ALPHA);
    await expect(alphaRow.locator("[data-agent-name]")).toHaveAttribute(
      "data-agent-state",
      "running"
    );
    await expect(alphaRow.getByRole("img", { exact: true, name: "Running" })).toBeVisible();
    await expect(alphaRow.getByRole("link", { exact: true, name: "Alpha" })).toBeVisible();
    await expect(alphaRow.getByTitle("New replies 2")).toHaveText("2");
    await expect(
      alphaRow.getByRole("button", { exact: true, name: "Unpin Alpha from the sidebar" })
    ).toBeVisible();
    await expect(railAgentRow(page, BETA).getByTitle(/^New repl/)).toHaveCount(0);

    if (await railIsSheet(page)) {
      await expect(
        page.getByRole("dialog", { name: "Navigation" }).locator(`#${RAIL_AGENTS_ID} > li`)
      ).toHaveCount(2);
    }

    const fold = railAgentsFold(page);
    await expect(fold).toHaveAttribute("aria-expanded", "true");
    await expect(fold).toHaveAttribute("aria-controls", RAIL_AGENTS_ID);
    await fold.click();
    await expect(railAgents(page)).toHaveCount(0);
    await expect(page.getByRole("link", { name: "Agents" })).toHaveAttribute("href", "/agents");

    await fold.click();
    await expect(fold).toHaveAttribute("aria-expanded", "true");
    await expectRailAgents(page, [ALPHA, BETA]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the Agents page, one live view and the rail, each read after a pin of its own.
test("a pin from the Agents page and a pin from a live view are both under the heading @phone", async ({
  browser,
}) => {
  await setLiveSessions(railSessions());
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/agents");
    await openRail(page);
    await expect(railAgents(page)).toHaveText(NO_PINS_TEXT);
    await closeRail(page);

    await agentsPagePin(page, ALPHA, "Pin Alpha").click();
    await expect(agentsPagePin(page, ALPHA, "Unpin Alpha")).toBeVisible();
    await openRail(page);
    await expectRailAgents(page, [ALPHA]);
    await closeRail(page);

    await openLiveViewFromAgentsPage(page, BETA, "Beta");
    await liveViewPin(page, "Pin Beta").click();
    await expect(liveViewPin(page, "Unpin Beta")).toBeVisible();

    await openRail(page);
    await expectRailAgents(page, [ALPHA, BETA]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three unpins, each from another surface, with a live view opened for the third.
test("the rail row, the Agents row and the live view each unpin @phone", async ({ browser }) => {
  await setLiveSessions(railSessions());
  await putAgentState(ALPHA, { pinned: true });
  await putAgentState(BETA, { pinned: true });
  await putAgentState(GAMMA, { pinned: true });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/agents");
    await openRail(page);
    await expectRailAgents(page, [ALPHA, BETA, GAMMA]);

    await railAgentRow(page, ALPHA)
      .getByRole("button", { exact: true, name: "Unpin Alpha from the sidebar" })
      .click();
    await expect(railAgentRow(page, ALPHA)).toHaveCount(0);
    await closeRail(page);
    await expect(agentsPagePin(page, ALPHA, "Pin Alpha")).toBeVisible();

    await agentsPagePin(page, BETA, "Unpin Beta").click();
    await expect(agentsPagePin(page, BETA, "Pin Beta")).toBeVisible();
    await openRail(page);
    await expectRailAgents(page, [GAMMA]);
    await closeRail(page);

    await openLiveViewFromAgentsPage(page, GAMMA, "Gamma");
    await liveViewPin(page, "Unpin Gamma").click();
    await expect(liveViewPin(page, "Pin Gamma")).toBeVisible();
    await openRail(page);
    await expect(railAgents(page)).toHaveText(NO_PINS_TEXT);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two browser contexts of one person, each signing in and loading the shell.
test("a second browser context of the same person shows the pin without a reload", async ({
  browser,
}) => {
  await setLiveSessions(railSessions());
  const first = await asUser(browser, "alice");
  const second = await asUser(browser, "alice");
  try {
    const pinning = await first.newPage();
    const watching = await second.newPage();
    await watching.goto("/");
    await expect(railAgents(watching)).toHaveText(NO_PINS_TEXT);

    await pinning.goto("/agents");
    await agentsPagePin(pinning, ALPHA, "Pin Alpha").click();
    await expect(agentsPagePin(pinning, ALPHA, "Unpin Alpha")).toBeVisible();

    await expect(railAgentRow(watching, ALPHA)).toBeVisible();
    await expectRailAgents(watching, [ALPHA]);

    await agentsPagePin(pinning, ALPHA, "Unpin Alpha").click();
    await expect(railAgents(watching)).toHaveText(NO_PINS_TEXT);
  } finally {
    await Promise.all([first.close(), second.close()]);
  }
});

test("pins kept in local storage are in the rail after the first load, and the key is gone", async ({
  browser,
}) => {
  await setLiveSessions(railSessions());
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.addInitScript(
      ({ ids, key }) => {
        window.localStorage.setItem(key, JSON.stringify(ids));
      },
      { ids: [ALPHA, BETA], key: "dispatch.agents.pinned:alice" }
    );
    await page.goto("/");

    await expect(railAgentRows(page)).toHaveCount(2);
    expect([...(await railAgentIds(page))].sort()).toEqual([ALPHA, BETA]);
    await expect
      .poll(() => page.evaluate(() => window.localStorage.getItem("dispatch.agents.pinned:alice")))
      .toBeNull();
    const states = await getAgentStates();
    expect(states[ALPHA]?.pinned_at).toBeDefined();
    expect(states[BETA]?.pinned_at).toBeDefined();
  } finally {
    await context.close();
  }
});

test("a person with no pins sees the Agents heading and one line saying where the pin is", async ({
  browser,
}) => {
  await setLiveSessions(railSessions());
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    await expect(railAgents(page)).toHaveText(NO_PINS_TEXT);
    await expect(page.locator(`#${RAIL_AGENTS_ID}`)).toHaveJSProperty("tagName", "P");

    await page.getByRole("link", { name: "Agents" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "Agents" })).toBeVisible();
    await expect(railAgents(page)).toHaveText(NO_PINS_TEXT);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): five pin writes, each a round trip of its own, read back through the rail.
test("the rail lists the pinned agents oldest pin first", async ({ browser }) => {
  await setLiveSessions(railSessions());
  await putAgentState(GAMMA, { pinned: true });
  await putAgentState(BETA, { pinned: true });
  await putAgentState(ALPHA, { pinned: true });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    await expectRailAgents(page, [GAMMA, BETA, ALPHA]);

    await putAgentState(GAMMA, { pinned: false });
    await expect(railAgentRow(page, GAMMA)).toHaveCount(0);
    await putAgentState(GAMMA, { pinned: true });
    await expect(railAgentRow(page, GAMMA)).toHaveCount(1);
    await expectRailAgents(page, [BETA, ALPHA, GAMMA]);
  } finally {
    await context.close();
  }
});

const OLD_PINS = "dispatch.agents.pinned:alice";
const UNROUTABLE = "not an agent id";

async function keepOldPins(page: Page, ids: readonly string[]): Promise<void> {
  await page.route("**/old-pins-seed", (route) =>
    route.fulfill({ body: "<p>seed</p>", contentType: "text/html" })
  );
  await page.goto("/old-pins-seed");
  await page.evaluate(([key, kept]) => window.localStorage.setItem(key, kept), [
    OLD_PINS,
    JSON.stringify(ids),
  ] as const);
}

async function holdPins(page: Page): Promise<{ release: () => void; sent: string[] }> {
  const sent: string[] = [];
  const held = Promise.withResolvers<void>();
  await page.route("**/me/agents/*/state", async (route) => {
    if (route.request().method() === "PUT") {
      sent.push(decodeURIComponent(new URL(route.request().url()).pathname.split("/").at(-2) ?? ""));
      await held.promise;
    }
    await route.continue().catch(() => undefined);
  });
  return { release: held.resolve, sent };
}

test("scratch: a slower tab sends no old pin that another tab moved", async ({ browser }) => {
  await setLiveSessions(railSessions());
  const context = await asUser(browser, "alice");
  try {
    const slow = await context.newPage();
    await keepOldPins(slow, [ALPHA, BETA, GAMMA]);
    const held = await holdPins(slow);
    await slow.goto("/");
    await expect.poll(() => held.sent).toEqual([ALPHA]);

    const fast = await context.newPage();
    await fast.goto("/");
    await expect
      .poll(() => fast.evaluate((key) => window.localStorage.getItem(key), OLD_PINS))
      .toBeNull();
    await openRail(fast);
    await expect(railAgentRows(fast)).toHaveCount(3);
    await fast.getByRole("button", { exact: true, name: "Unpin Beta from the sidebar" }).click();
    await expect.poll(async () => (await getAgentStates())[BETA]?.pinned_at).toBeUndefined();

    held.release();
    await slow.waitForTimeout(3_000);
    const states = await getAgentStates();
    console.log("scratch two tabs", JSON.stringify({ sent: held.sent, states }));
    expect.soft(held.sent).toEqual([ALPHA]);
    expect.soft(states[BETA]?.pinned_at).toBeUndefined();
    expect(states[ALPHA]?.pinned_at).toBeDefined();
    expect(states[GAMMA]?.pinned_at).toBeDefined();
    expect(await slow.evaluate((key) => window.localStorage.getItem(key), OLD_PINS)).toBeNull();
  } finally {
    await context.close();
  }
});

test("scratch: a reload in the middle of a pin that cannot be marked says nothing", async ({
  browser,
}) => {
  await setLiveSessions(railSessions());
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await keepOldPins(page, [UNROUTABLE, ALPHA]);
    const held = await holdPins(page);
    await page.goto("/");
    await expect.poll(() => held.sent).toEqual([UNROUTABLE]);
    await page.unroute("**/me/agents/*/state");
    const answers: string[] = [];
    page.on("response", (response) => {
      if (response.request().method() === "PUT" && response.url().includes("/me/agents/"))
        answers.push(`${response.status()} ${new URL(response.url()).pathname}`);
    });
    await page.reload();
    held.release();
    await expect
      .poll(() => page.evaluate((key) => window.localStorage.getItem(key), OLD_PINS))
      .toBeNull();
    await page.waitForTimeout(3_000);
    const text = await page.evaluate(() => document.body.innerText);
    console.log("scratch reload", JSON.stringify({ answers, notSaved: text.includes("Not saved") }));
    expect(answers.some((answer) => answer.startsWith("400 "))).toBe(true);
    expect((await getAgentStates())[ALPHA]?.pinned_at).toBeDefined();
    expect(text).not.toContain("Not saved");
  } finally {
    await context.close();
  }
});
