/** @stack real
 * Dispatch supplies the session roster and keeps sidebar pins across tabs.
 * The workspace checks change those pins and close sessions while the browser is open. */

import {
  agentLink,
  composer,
  dragPointer,
  expectOrder,
  expectPane,
  expectPaneWidths,
  liveAddress,
  navigation,
  openAtSide,
  openColumn,
  openFromAgents,
  openRow,
  openRows,
  pane,
  paneDivider,
  rowHandle,
  seedWorkspaceAgents,
  visitAgents,
} from "./agent-workspace";
import {
  agentRow,
  listedSession,
  pollAgentListEvery,
  seedUnreadReply,
  setLiveSessions,
  setSessionStopped,
} from "./agents";
import {
  createComment,
  createIssue,
  createProject,
  dashboardOrigin,
  publishAgentStreamFrame,
  putAgentState,
  putIssueState,
} from "./api";
import { clicksDelivered } from "./board-drag";
import { contrastOf } from "./contrast";
import { setDefaultFont } from "./default-font";
import { connectedDot, documentEditor } from "./editor";
import { openWithFloats, routeFloats, seedRefusedMove } from "./foot-floats";
import { expectStillOnBody, nextFrames, scrollOffsets, settledScrollTop } from "./frames";
import { captureControl } from "./held-press";
import { inboxPane } from "./inbox-pane";
import { focusRow, rowWords } from "./issue-page-g";
import { openView } from "./issue-views";
import { drawnLiveViews } from "./live-views";
import { expectClearPresses } from "./press-areas";
import { expectRailAgents, openAgentFromRail, railAgentRow } from "./rail";
import { expandedComment } from "./reference-surfaces";
import { settingsDrawn } from "./settings-drawn";
import { settledState, settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { centerOf, touchDrag } from "./touch";
import { withAlice } from "./users";

test.use({ viewport: { width: 1440, height: 900 } });

const EMPTY_GUIDANCE = "Open an agent from Agents or the sidebar.";

function expectWidth(locator: Locator, width: number) {
  return expect.poll(async () => (await locator.boundingBox())?.width).toBe(width);
}

function seedFocusTranscript(sessionId: string, turns: readonly string[]) {
  return publishAgentStreamFrame(
    sessionId,
    {
      frames: turns.map((text, index) => ({
        kind: "message",
        message: {
          at: 1_000 + index * 1_000,
          id: `focus-${index}`,
          parts: [{ text, type: "text" }],
          role: index % 2 === 0 ? "assistant" : "user",
          streaming: false,
        },
        seq: index + 1,
        v: 1,
      })),
      session_id: sessionId,
      v: 1,
    },
    "replay"
  );
}

function expectNoSidewaysScroll(page: Page) {
  return expect
    .poll(() => page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth))
    .toBe(0);
}

const ROW_HELP = [
  ["j", "Next open agent"],
  ["k", "Previous open agent"],
  ["o", "Open selected agent"],
  ["Enter", "Open selected agent"],
  ["Shift+J", "Move selected agent down"],
  ["Shift+K", "Move selected agent up"],
] as const;
const PANE_HELP = [
  ["s", "Open selected agent to the side"],
  ["w", "Close active pane"],
  ["h", "Focus left pane"],
  ["l", "Focus right pane"],
  ["Shift+H", "Move active agent to the left pane"],
  ["Shift+L", "Move active agent to the right pane"],
] as const;

async function workspaceHelp(page: Page): Promise<Locator> {
  await page.keyboard.press("?");
  const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  const scope = help.getByRole("region", { name: "Agent workspace" });
  await expect(scope, "Keyboard shortcuts must list the Agent workspace commands").toBeVisible();
  return scope;
}

// SLOW(>=2s): open eight sessions through the sidebar and Agents page, then drag the column twice.
test("c1 the open column is separate from pins, resizes, and collapses", async ({ page }) => {
  const agents = await seedWorkspaceAgents(9);
  const [first, , , , , , seventh, eighth, pinOnly] = agents;
  const column = openColumn(page);
  const left = pane(page, "left");

  await page.goto(liveAddress(first));
  await expect(column, "The agent live route must have an Open agents column").toBeVisible();
  await left.getByRole("button", { name: "Close left pane" }).click();
  const area = page.getByTestId("agent-pane-area");
  const guidance = column.getByText(EMPTY_GUIDANCE, { exact: true });
  await expect(guidance).toBeVisible();
  await expectOrder(column, []);

  await guidance.getByRole("link", { name: "Agents", exact: true }).click();
  for (const agent of [first, pinOnly]) {
    const row = agentRow(page, agent.id);
    await expect(row).toBeVisible();
    await row.getByRole("button", { name: `Pin ${agent.name}`, exact: true }).click();
  }
  await expectRailAgents(page, [first.id, pinOnly.id]);
  await page.goBack();
  await expectOrder(column, []);
  await expect(drawnLiveViews(page)).toHaveCount(0);
  await expectRailAgents(page, [first.id, pinOnly.id]);
  await expectWidth(column, 240);
  await expectWidth(area, 887);
  const [viewBox, columnBox] = await Promise.all([area.boundingBox(), column.boundingBox()]);
  if (viewBox === null || columnBox === null) {
    throw new Error("The workspace area and column must have boxes");
  }
  expect(viewBox.x + viewBox.width).toBeLessThanOrEqual(columnBox.x);

  await openAgentFromRail(page, first.id);
  for (const agent of agents.slice(1, 8)) {
    await visitAgents(page);
    await openFromAgents(page, agent);
    await expect(left).toHaveAttribute("data-session-id", agent.id);
  }
  await agentLink(openRow(column, seventh), seventh).click();
  await expectPane(left, seventh);
  await expectOrder(column, agents.slice(0, 8));
  await expect(openRow(column, pinOnly)).toHaveCount(0);
  await seedUnreadReply(first.id);
  for (const agent of agents.slice(0, 8)) {
    const row = openRow(column, agent);
    const state = agent === seventh ? "live" : agent === eighth ? "live 30s" : "asleep";
    await expect(row.getByText(state, { exact: true })).toBeVisible();
    await expect(row.getByText(/(?:Left|Right) pane$/)).toHaveCount(agent === seventh ? 1 : 0);
    await expect(agentLink(row, agent)).toBeVisible();
    await expect(row.getByRole("img", { name: "Running", exact: true })).toBeVisible();
    await expect(
      row.getByRole("button", { name: `Close ${agent.name}`, exact: true })
    ).toBeEnabled();
  }
  const replies = openRow(column, first).getByTitle("New reply 1");
  await expect(replies).toHaveText("1");
  const grip = rowHandle(column, first);
  await agentLink(openRow(column, first), first).focus();
  await page.keyboard.press("Tab");
  await expect(grip).toBeFocused();
  const ring = await grip.evaluate((node) => {
    const { outlineOffset, outlineStyle, outlineWidth } = getComputedStyle(node);
    const reach = Number.parseFloat(outlineOffset) + Number.parseFloat(outlineWidth);
    return { left: node.getBoundingClientRect().left - reach, outlineStyle };
  });
  expect(ring.outlineStyle).toBe("solid");
  expect(
    await replies.evaluate((node) => node.getBoundingClientRect().right),
    "the count of new replies ends before the focus ring of the grip"
  ).toBeLessThanOrEqual(ring.left);
  const pin = railAgentRow(page, first.id);
  await expect(pin.getByRole("link", { exact: true, name: `Running ${first.name}` })).toBeVisible();
  await expect(pin.getByRole("img", { name: "Running", exact: true })).toBeVisible();
  await expect(pin.getByTitle("New reply 1")).toHaveText("1");
  for (const word of ["live", "live 30s", "asleep"]) {
    await expect(pin.getByText(word, { exact: true })).toHaveCount(0);
  }

  const handle = column.getByRole("separator", { name: "Resize open agents" });
  const start = await centerOf(handle);
  await dragPointer(page, handle, { x: start.x + 100, y: start.y });
  await expectWidth(column, 200);
  await dragPointer(page, handle, { x: start.x - 300, y: start.y });
  await expectWidth(column, 480);
  await expect(handle).toBeFocused();
  await page.keyboard.press("ArrowRight");
  await expectWidth(column, 456);
  await handle.dblclick();
  await expectWidth(column, 240);
  await column.getByRole("button", { name: "Collapse open agents" }).click();
  await expect(column).toHaveCount(0);
  const rail = page.getByRole("complementary", { name: "Collapsed open agents" });
  await expect(rail.getByRole("button", { name: "Expand open agents" })).toBeVisible();
  await expect
    .poll(async () => {
      const box = await area.boundingBox();
      return box === null ? null : 1440 - box.x - box.width;
    })
    .toBe(80);
  await expect.poll(async () => (await area.boundingBox())?.width ?? 0).toBeGreaterThan(887);
  await rail.getByRole("button", { name: "Expand open agents" }).click();
  await expectWidth(column, 240);
});

// SLOW(>=2s): open two live conversations and read the lines of their headers at six widths.
test("the buttons of a pane stand on one line in two panes; over one conversation every button stands on the line of its name, which is 20 px and told whole on hover", async ({
  page,
}) => {
  const [first, second] = await seedWorkspaceAgents(2);
  await page.goto(liveAddress(first, second));
  await expectPane(pane(page, "right"), second);
  const middles = (side: "left" | "right") =>
    pane(page, side)
      .getByTestId("agent-view-header")
      .evaluate((header) => {
        const middle = (node: Element) => {
          const { bottom, top } = node.getBoundingClientRect();
          return Math.round((bottom + top) / 2);
        };
        const name = header.querySelector("h1");
        if (name === null) throw new Error("The header has no name");
        const buttons = [...header.querySelectorAll("button")].map((button) => ({
          at: middle(button),
          label: button.getAttribute("aria-label") ?? button.textContent,
        }));
        return { buttons, name: middle(name) };
      });
  const softly = expect.configure({ soft: true });
  for (const width of [1440, 1680]) {
    await page.setViewportSize({ height: 900, width });
    for (const side of ["left", "right"] as const) {
      const where = `the ${side} pane at ${width} px`;
      await expect(pane(page, side), where).toBeVisible();
      const { buttons } = await middles(side);
      const own = buttons.filter(({ label }) => / pane$/.test(label));
      expect(own, where).toHaveLength(2);
      softly(new Set(own.map(({ at }) => at)).size, `the lines of ${where}`).toBe(1);
    }
  }
  for (const width of [1024, 800]) {
    await page.setViewportSize({ height: 900, width });
    await expect(pane(page, "right")).toHaveCount(0);
    const offTheLine = async () => {
      const { buttons, name } = await middles("left");
      return buttons.filter(({ at }) => Math.abs(at - name) > 3).map(({ label }) => label);
    };
    await softly.poll(offTheLine, `one pane at ${width} px`).toEqual([]);
  }
  const name = pane(page, "left").getByRole("heading", { level: 1 });
  await softly(name).toHaveCSS("font-size", "20px");
  await softly(name).toHaveAttribute("title", first.name);
  for (const width of [390, 280]) {
    await page.setViewportSize({ height: 900, width });
    await softly(name).toBeInViewport({ ratio: 1 });
    const tooWide = () =>
      pane(page, "left")
        .getByTestId("agent-view-header")
        .evaluate((header) => header.scrollWidth - header.clientWidth);
    await softly.poll(tooWide, `what sticks out of the line at ${width} px`).toBe(0);
  }
});

// SLOW(>=2s): a sign-in on a touch screen and a load of the live view.
test("by touch at 1280 px each button of a pane takes a whole 44 px press that lies over nothing", async ({
  browser,
}) => {
  const [first] = await seedWorkspaceAgents(2);
  await withAlice(
    browser,
    async (page) => {
      await page.goto(liveAddress(first));
      const header = pane(page, "left").getByTestId("agent-view-header");
      const buttons = header.getByRole("button", {
        name: /^(?:Close left pane|Open next agent to the side)$/,
      });
      await expect(buttons).toHaveCount(2);
      await expectClearPresses(buttons, "in the left pane");
    },
    { hasTouch: true, viewport: { height: 900, width: 1280 } }
  );
});

// SLOW(>=2s): a sign-in on a touch screen, two loads of the live view and its list at four widths.
test("by touch each button of the open agents is 28 px, 36 px on a phone, and takes a whole 44 px press that lies over nothing", async ({
  browser,
}) => {
  const [first, second] = await seedWorkspaceAgents(2);
  await withAlice(
    browser,
    async (page) => {
      const whole = async (buttons: Locator, count: number, face: number, where: string) => {
        await expect(buttons, where).toHaveCount(count);
        for (const read of await expectClearPresses(buttons, where)) {
          expect.soft(read.face, `${where}: ${read.name}`).toEqual({ height: face, width: face });
        }
      };
      for (const agent of [first, second]) {
        await page.goto(liveAddress(agent));
        await expectPane(pane(page, "left"), agent);
      }
      const column = openColumn(page);
      await expectOrder(column, [first, second]);
      for (const width of [1440, 1280]) {
        await page.setViewportSize({ height: 900, width });
        await whole(column.getByRole("button"), 7, 28, `the column at ${width} px`);
      }
      await column.getByRole("button", { name: "Collapse open agents" }).click();
      const expand = page.getByRole("button", { name: "Expand open agents" });
      await whole(expand, 1, 28, "the narrow rail");

      const sheet = page.getByRole("dialog", { name: "Open agents", exact: true });
      for (const [width, face] of [
        [820, 28],
        [390, 36],
      ] as const) {
        await page.setViewportSize({ height: 900, width });
        await page.getByRole("button", { name: "Open agents", exact: true }).tap();
        await expectOrder(sheet, [first, second]);
        await whole(sheet.getByRole("button"), 5, face, `the sheet at ${width} px`);
        await sheet.getByRole("button", { name: "Close open agents", exact: true }).tap();
        await expect(sheet).toHaveCount(0);
      }
    },
    { hasTouch: true, viewport: { height: 900, width: 1440 } }
  );
});

// SLOW(>=2s): two sign-ins and a list read at three widths in each, two of them with large letters.
test("a long name in the open agents has the room it had beside 32 px buttons, clear of every press by touch, and large letters push no button out of the list", async ({
  browser,
}) => {
  const id = "01a0e502-4848-7473-acc5-0000000000aa";
  const long = "An agent whose name is longer than the whole width of the open agents column";
  await setLiveSessions([listedSession(id, long)]);
  for (const hasTouch of [false, true]) {
    await withAlice(
      browser,
      async (page) => {
        const list = page.getByRole("list", { exact: true, name: "Open agents" });
        const row = list.getByTestId("open-agent-row");
        const roomKept = async (taken: number, where: string) => {
          const at = `${where}, ${hasTouch ? "by touch" : "with a mouse"}`;
          const name = await row.getByTitle(long, { exact: true }).boundingBox();
          const line = await row.locator("> div").first().boundingBox();
          if (name === null || line === null) throw new Error(`${at}: the row is not drawn`);
          expect.soft(name.width, at).toBeGreaterThanOrEqual(line.width - taken - 0.5);
          const sideways = await list.evaluate((node) => node.scrollWidth - node.clientWidth);
          expect.soft(sideways, `${at}: what the list scrolls sideways`).toBe(0);
          if (hasTouch) await expectClearPresses(row.getByRole("button"), at);
        };
        await page.goto(`/agents/${id}/live`);
        await expect(row).toBeVisible();
        await roomKept(3 * 32 + 4, "the column");

        await setDefaultFont(page, 32);
        await page.setViewportSize({ height: 900, width: 2600 });
        await expect(openColumn(page)).toBeVisible();
        await roomKept(0, "the column with large letters");

        await page.setViewportSize({ height: 900, width: 1280 });
        await page.getByRole("button", { name: "Open agents", exact: true }).click();
        await expect(row).toBeVisible();
        await roomKept(2 * (2 * 32 + 4), "the sheet with large letters");
      },
      { hasTouch, viewport: { height: 900, width: 1440 } }
    );
  }
});

// SLOW(>=2s): twenty agents are opened from a stored list beside one live conversation.
test("a long list of open agents scrolls in its own column and leaves the page as high as the window", async ({
  page,
}) => {
  const agents = await seedWorkspaceAgents(20);
  const [first] = agents;
  await page.addInitScript(
    (ids) => window.sessionStorage.setItem("dispatch.agents.open:alice", JSON.stringify(ids)),
    agents.map(({ id }) => id)
  );
  await page.setViewportSize({ height: 800, width: 1280 });
  await page.goto(liveAddress(first));
  const column = openColumn(page);
  await expect(openRows(column)).toHaveCount(agents.length);
  await expect(column.getByRole("button", { name: /to the side$/ }).last()).toBeDisabled();
  const past = (node: Element) => node.scrollHeight - node.clientHeight;
  const list = column.getByRole("list", { exact: true, name: "Open agents" });
  expect(await list.evaluate(past), "what the list scrolls").toBeGreaterThan(0);
  expect(await page.locator("html").evaluate(past), "what the page scrolls").toBe(0);
});

// SLOW(>=2s): navigate four agents, drag a row and the divider, then load a second page and reload the first.
test("c2 the open order and split survive reload, not a second page in the same context", async ({
  context,
  page,
}) => {
  const [first, second, third, fourth] = await seedWorkspaceAgents(4);
  await putAgentState(first.id, { pinned: true });
  await putAgentState(second.id, { pinned: true });
  await pollAgentListEvery(context, 500);
  await page.setViewportSize({ width: 2048, height: 900 });
  const column = openColumn(page);
  const workspaceLink = (tab: Page) =>
    navigation(tab).getByRole("link", { exact: true, name: "Agent workspace" });
  await page.goto("/");
  await expectRailAgents(page, [first.id, second.id]);
  await expect(workspaceLink(page)).toHaveCount(0);
  await openAgentFromRail(page, first.id);
  await expectOrder(column, [first]);
  await visitAgents(page);
  await openFromAgents(page, second);
  await expectOrder(column, [first, second]);
  await visitAgents(page);
  await openFromAgents(page, third);
  await expectOrder(column, [first, second, third]);
  await visitAgents(page);
  await workspaceLink(page).click();
  await agentLink(openRow(column, third), third).click();
  await expectPane(pane(page, "left"), third);
  await expectOrder(column, [first, second, third]);

  await page.goto(liveAddress(fourth));
  await expectPane(pane(page, "left"), fourth);
  await expect(pane(page, "left")).toHaveAttribute("data-active-pane", "true");
  await expectOrder(column, [first, second, third, fourth]);
  await openAtSide(column, first).click();
  await expect(pane(page, "right")).toHaveAttribute("data-active-pane", "true");
  await agentLink(openRow(column, first), first).press("Enter");
  await expect(pane(page, "right")).toBeFocused();
  await agentLink(openRow(column, fourth), fourth).click();
  await expect(pane(page, "left")).toHaveAttribute("data-active-pane", "true");
  await expect(pane(page, "left")).toBeFocused();
  await expect(page).toHaveURL(liveAddress(fourth, first));
  await expectOrder(column, [first, second, third, fourth]);

  await dragPointer(page, rowHandle(column, third), await centerOf(openRow(column, first)));
  await expectOrder(column, [third, first, second, fourth]);
  const divider = paneDivider(page);
  const start = await centerOf(divider);
  await dragPointer(page, divider, { x: start.x + 140, y: start.y });
  await expect(divider).toHaveAttribute("aria-valuetext", "60% left pane");
  await visitAgents(page);
  await page.reload();
  await workspaceLink(page).click();
  await expectPane(pane(page, "left"), fourth);
  await expectPane(pane(page, "right"), first);
  await expect(page).toHaveURL(liveAddress(fourth, first));
  const dividerX = (await centerOf(divider)).x;
  await page.reload();
  await expectPane(pane(page, "left"), fourth);
  await expectPane(pane(page, "right"), first);
  await expectOrder(column, [third, first, second, fourth]);
  await expect(page).toHaveURL(liveAddress(fourth, first));
  await expect(divider).toHaveAttribute("aria-valuetext", "60% left pane");
  expect((await centerOf(divider)).x).toBeCloseTo(dividerX, 1);

  const secondPage = await context.newPage();
  try {
    await secondPage.goto("/");
    await expectRailAgents(secondPage, [first.id, second.id]);
    await expect(workspaceLink(secondPage)).toHaveCount(0);
    await secondPage.goto("/agents/workspace");
    await expect(openColumn(secondPage)).toBeVisible();
    await expectOrder(openColumn(secondPage), []);
    await expect(drawnLiveViews(secondPage)).toHaveCount(0);
    await expectRailAgents(secondPage, [first.id, second.id]);
    await expect(secondPage.getByText(EMPTY_GUIDANCE, { exact: true })).toBeVisible();
    await secondPage.setViewportSize({ width: 2048, height: 900 });
    await secondPage.goto(liveAddress(fourth, first));
    await expectPane(pane(secondPage, "left"), fourth);
    await expectPane(pane(secondPage, "right"), first);
  } finally {
    await secondPage.close();
  }
  await expectOrder(column, [third, first, second, fourth]);

  await openRow(column, first)
    .getByRole("button", { name: `Close ${first.name}`, exact: true })
    .click();
  await expectOrder(column, [third, second, fourth]);
  await expect(
    drawnLiveViews(page).and(page.locator(`[data-session-id="${first.id}"]`))
  ).toHaveCount(0);
  await expectRailAgents(page, [first.id, second.id]);
  await visitAgents(page);
  await workspaceLink(page).click();
  await expectPane(pane(page, "left"), fourth);
  await expect(pane(page, "right")).toHaveCount(0);
  await expectOrder(column, [third, second, fourth]);
  await railAgentRow(page, second.id)
    .getByRole("button", { name: `Unpin ${second.name} from the sidebar`, exact: true })
    .click();
  await expectRailAgents(page, [first.id]);
  await expectOrder(column, [third, second, fourth]);

  await expect(
    openRow(column, fourth).getByRole("img", { name: "Running", exact: true })
  ).toBeVisible();
  await setSessionStopped(fourth.id, true);
  await expect(
    openRow(column, fourth).getByRole("img", { name: "Not running", exact: true })
  ).toBeVisible();
  await expectOrder(column, [third, second, fourth]);

  await openRow(column, fourth)
    .getByRole("button", { name: /^Close / })
    .click();
  await expectOrder(column, [third, second]);
});

// SLOW(>=2s): drag a column handle at the split boundary and change the sidebar and viewport.
test("c4 the column stops at two readable panes and narrowing moves right-pane focus left", async ({
  page,
}) => {
  const [first, second] = await seedWorkspaceAgents(2);
  await putAgentState(second.id, { pinned: true });
  await page.setViewportSize({ width: 1360, height: 900 });
  await page.goto(liveAddress(first));
  await openAgentFromRail(page, second.id);
  const column = openColumn(page);
  const split = openAtSide(column, first);
  await expect(split, "Open agents rows must offer a second pane when there is room").toBeEnabled();
  await split.click();
  await expectPane(pane(page, "left"), second);
  await expectPane(pane(page, "right"), first);
  await expectPaneWidths(page, 391.5, 391.5);
  await expectNoSidewaysScroll(page);
  const handle = column.getByRole("separator", { name: "Resize open agents" });
  await expect(handle).toHaveAttribute("aria-valuemax", "243");
  const start = await centerOf(handle);
  await dragPointer(page, handle, { x: start.x - 100, y: start.y });
  await expectWidth(column, 243);
  await expectPaneWidths(page, 390, 390);
  await handle.press("ArrowLeft");
  await expectWidth(column, 243);
  await handle.press("ArrowRight");
  await expectWidth(column, 219);

  await page.setViewportSize({ width: 1344, height: 900 });
  await expect(handle).toHaveAttribute("aria-valuemax", "227");
  await handle.dblclick();
  await expectWidth(column, 227);
  await expectPaneWidths(page, 390, 390);
  await column.getByRole("button", { name: "Collapse open agents" }).click();
  await page.getByRole("button", { name: "Expand open agents" }).click();
  await expect(handle).toHaveAttribute("aria-valuemax", "227");
  await expectPaneWidths(page, 390, 390);
  await page.setViewportSize({ width: 1360, height: 900 });
  await handle.dblclick();
  await expectWidth(column, 240);

  await column.getByRole("button", { name: "Collapse open agents" }).click();
  const expand = page.getByRole("button", { name: "Expand open agents" });
  await page.setViewportSize({ width: 1316, height: 900 });
  await expect(expand).toBeDisabled();
  await expectPane(pane(page, "right"), first);
  await page.setViewportSize({ width: 1317, height: 900 });
  await expect(expand).toBeEnabled();
  await expand.click();
  await expect(handle).toHaveAttribute("aria-valuemax", "200");
  await expectWidth(column, 200);
  await handle.press("ArrowLeft");
  const minimumStart = await centerOf(handle);
  await dragPointer(page, handle, { x: minimumStart.x - 100, y: minimumStart.y });
  await expectWidth(column, 200);
  await expectPaneWidths(page, 390, 390);
  await page.setViewportSize({ width: 1360, height: 900 });
  await handle.dblclick();
  await expectWidth(column, 240);

  await composer(pane(page, "right")).focus();
  await expect(composer(pane(page, "right"))).toBeFocused();

  await page.setViewportSize({ width: 1280, height: 800 });
  await expect(split).toBeDisabled();
  await expect(split).toHaveAccessibleDescription("The window is too narrow for two views.");
  await expect(pane(page, "right")).toHaveCount(0);
  await expect(pane(page, "left")).toBeFocused();
  await expect(openRow(column, first).getByText("asleep", { exact: true })).toBeVisible();
  await expect(page).toHaveURL(liveAddress(second));
  await expectNoSidewaysScroll(page);

  await page.setViewportSize({ width: 1360, height: 900 });
  await expect(split).toBeEnabled();
  await expect(pane(page, "right")).toHaveCount(0);
  await expect(page).toHaveURL(liveAddress(second));
  await page.setViewportSize({ width: 1280, height: 800 });
  await expect(split).toBeDisabled();
  await page.getByRole("button", { name: "Hide sidebar" }).click();
  await expect(split).toBeEnabled();
  await split.click();
  await expectPane(pane(page, "right"), first);
  await expectPaneWidths(page, 444, 444);
  await expectNoSidewaysScroll(page);
});

// SLOW(>=2s): follow three link surfaces and open a fresh tab without changing the source.
test("ordinary agent links preserve the other pane and Back returns to the source page", async ({
  context,
  page,
}) => {
  const [first, second, third] = await seedWorkspaceAgents(3);
  await putAgentState(first.id, { pinned: true });
  await page.goto(liveAddress(first, second));
  const left = pane(page, "left");
  const right = pane(page, "right");
  await expectPane(right, second);
  await right.focus();
  await visitAgents(page);

  const standalone = agentRow(page, third.id).getByRole("link", {
    exact: true,
    name: `Open live conversation with ${third.name}`,
  });
  await expect(standalone).toHaveAttribute("href", liveAddress(third));
  const opened = context.waitForEvent("page");
  await standalone.click({ modifiers: ["ControlOrMeta"] });
  const separate = await opened;
  try {
    await expect(separate).toHaveURL(liveAddress(third));
    await expectPane(pane(separate, "left"), third);
    await expect(pane(separate, "right")).toHaveCount(0);
  } finally {
    await separate.close();
  }
  await expect(page).toHaveURL(/\/agents$/);

  await openFromAgents(page, third);
  await expectPane(left, first);
  await expectPane(right, third);
  await expect(page).toHaveURL(liveAddress(first, third));
  await page.goBack();
  await expect(page).toHaveURL(/\/agents$/);

  await openAgentFromRail(page, first.id);
  await expect(left).toBeFocused();
  await expectPane(right, third);
  await agentLink(openRow(openColumn(page), second), second).click();
  await expectPane(left, second);
  await expectPane(right, third);
  await expect(page).toHaveURL(liveAddress(second, third));
});

// SLOW(>=2s): open two live views, then a third agent from its thread in the Inbox.
test("an agent's name on its thread in the Inbox opens in the last focused pane and keeps the other", async ({
  page,
}) => {
  const [first, second, third] = await seedWorkspaceAgents(3);
  const words = "The split is ready.";
  await seedUnreadReply(third.id, words);
  await page.goto(liveAddress(first, second));
  const left = pane(page, "left");
  const right = pane(page, "right");
  await expectPane(right, second);
  await right.focus();
  await expect(right).toBeFocused();
  await navigation(page)
    .getByRole("link", { name: /^Inbox/ })
    .click();
  await page.locator("[data-inbox-row]").filter({ hasText: words }).click();
  const name = inboxPane(page)
    .locator("[data-ask-head-issue]")
    .getByRole("link", { exact: true, name: third.name });
  await expect(name).toHaveAttribute("href", liveAddress(third));
  await name.click();
  await expectPane(left, first);
  await expectPane(right, third);
  await expect(page).toHaveURL(liveAddress(first, third));
});

// SLOW(>=2s): open the saved split from a live document and again from the issue outline.
test("document and issue row agent links replace the last focused pane", async ({ page }) => {
  const [first, second, third, fourth] = await seedWorkspaceAgents(4);
  const reference = `dispatch://agent/${third.id}`;
  const pageHref = `${dashboardOrigin}${liveAddress(second)}`;
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `[Open by its page](${pageHref})\n\n[Open from the document](${reference})`,
    title: "Agent links in an issue",
  });
  const comment = await createComment(issue.key, {
    body: `[Open from the comment](${liveAddress(fourth)})`,
  });
  await putIssueState(issue.key, { pinned: true });

  await page.goto(liveAddress(first, second));
  const left = pane(page, "left");
  const right = pane(page, "right");
  await expectPane(right, second);
  await right.focus();
  await expect(right).toBeFocused();
  const issueLink = navigation(page).getByRole("link", { name: issue.key });
  await issueLink.click();
  const tabs = page.getByRole("tablist", { name: "Issue detail" });
  await tabs.getByRole("tab", { exact: true, name: "Conversation" }).click();
  const nativeLink = (await expandedComment(page, comment.id)).getByRole("link", {
    exact: true,
    name: "Open from the comment",
  });
  await expect(nativeLink).toHaveAttribute("href", liveAddress(fourth));
  expect(
    await nativeLink.evaluate((anchor) => {
      const selection = window.getSelection();
      if (selection === null) throw new Error("The page has no selection");
      selection.selectAllChildren(anchor);
      const selected = selection.toString();
      let intercepted: boolean | undefined;
      window.addEventListener(
        "click",
        (event) => {
          intercepted = event.defaultPrevented;
          event.preventDefault();
        },
        { once: true }
      );
      anchor.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      selection.removeAllRanges();
      return { intercepted, selected };
    })
  ).toEqual({ intercepted: true, selected: "Open from the comment" });
  await expect(page).toHaveURL(liveAddress(first, fourth));
  await expectPane(left, first);
  await expectPane(right, fourth);
  await expect(right).toBeFocused();

  await issueLink.click();
  await openView(page, "Spec");
  const editor = documentEditor(page);
  await expect(connectedDot(page)).toHaveText("connected");
  const pageLink = editor.getByRole("link", { exact: true, name: "Open by its page" });
  await expect(pageLink).toHaveAttribute("href", pageHref);
  await pageLink.click();
  await expect(page).toHaveURL(liveAddress(first, second));
  await expectPane(right, second);
  await expect(right).toBeFocused();

  await issueLink.click();
  await openView(page, "Spec");
  await expect(connectedDot(page)).toHaveText("connected");
  const documentLink = editor.getByRole("link", { exact: true, name: "Open from the document" });
  await expect(documentLink).toHaveAttribute("data-dispatch-href", reference);
  await documentLink.click();
  await expect(page).toHaveURL(liveAddress(first, third));
  await expectPane(left, first);
  await expectPane(right, third);
  await expect(right).toBeFocused();

  await navigation(page).getByRole("link", { exact: true, name: "Settings" }).click();
  await settingsDrawn(page);
  await page.getByRole("checkbox", { exact: true, name: "New issue page" }).check();
  await issueLink.click();
  await page
    .getByTestId("issue-presets")
    .getByRole("button", { exact: true, name: "Conversation" })
    .click();
  const rowLink = rowWords(await focusRow(page, comment.id)).getByRole("link", {
    exact: true,
    name: "Open from the comment",
  });
  await expect(rowLink).toHaveAttribute("href", liveAddress(fourth));
  await rowLink.click();
  await expect(page).toHaveURL(liveAddress(first, fourth));
  await expectPane(left, first);
  await expectPane(right, fourth);
  await expect(right).toBeFocused();
});

// SLOW(>=2s): load the explicit split, invalid live address, and invalid beside address.
test("invalid live addresses open no row and preserve the last valid workspace", async ({
  page,
}) => {
  const [first, second, third] = await seedWorkspaceAgents(3);
  const column = openColumn(page);
  await page.goto(liveAddress(first, second));
  await expectPane(pane(page, "right"), second);
  await expectOrder(column, [first, second]);

  const invalid = `/agents/not%20a%20session/live?beside=${third.id}`;
  await page.goto(invalid);
  await expect(page.getByTestId("agent-stream-unavailable")).toHaveText(
    "This Dispatch cannot reach the session's conversation."
  );
  await expect(page).toHaveURL(invalid);
  await expect(drawnLiveViews(page)).toHaveCount(1);
  await expectOrder(column, [first, second]);
  await visitAgents(page);
  await navigation(page).getByRole("link", { exact: true, name: "Agent workspace" }).click();
  await expectPane(pane(page, "left"), first);
  await expectPane(pane(page, "right"), second);

  await page.goto(`${liveAddress(first)}?beside=bad%2Fid`);
  await expect(page).toHaveURL(liveAddress(first));
  await expectPane(pane(page, "left"), first);
  await expect(pane(page, "right")).toHaveCount(0);
  await expectOrder(column, [first, second]);
  await page.reload();
  await expectOrder(column, [first, second]);
});

// SLOW(>=2s): four row or pane moves and real divider drags at two window widths.
test("c6 pointer controls open, swap, drop, close, and resize panes", async ({ page }) => {
  const [first, second, third] = await seedWorkspaceAgents(3);
  for (const agent of [second, third]) await putAgentState(agent.id, { pinned: true });
  await page.goto(liveAddress(first));
  await openAgentFromRail(page, second.id);
  await openAgentFromRail(page, third.id);
  const left = pane(page, "left");
  const right = pane(page, "right");
  const column = openColumn(page);
  const divider = paneDivider(page);

  await expectOrder(column, [first, second, third]);
  await expect(openAtSide(column, third)).toBeDisabled();
  await expect(openAtSide(column, first)).toBeEnabled();
  await left.getByRole("button", { name: "Open next agent to the side" }).click();
  await expectPane(left, third);
  await expectPane(right, first);
  await expect(openRow(column, first).getByText(/Right pane$/)).toBeVisible();
  await openAtSide(column, first).click();
  await expectPane(left, first);
  await expectPane(right, third);
  await openAtSide(column, first).click();
  await expectPane(left, third);
  await expectPane(right, first);
  await openAtSide(column, second).click();
  await expectPane(left, second);
  await expectPane(right, first);
  await left.getByRole("button", { name: "Move to right pane" }).click();
  await expectPane(left, first);
  await expectPane(right, second);
  const dropPoint = await centerOf(right.getByTestId("agent-view-header"));
  await dragPointer(page, rowHandle(column, third), dropPoint);
  await expectPane(left, first);
  await expectPane(right, third);

  const middle = await centerOf(divider);
  await dragPointer(page, divider, { x: middle.x + 300, y: middle.y });
  await expectPaneWidths(page, 473, 390);
  await dragPointer(page, divider, { x: middle.x - 300, y: middle.y });
  await expectPaneWidths(page, 390, 473);

  await page.setViewportSize({ width: 2048, height: 900 });
  await expect(divider).toHaveAttribute("aria-valuemax", "1081");
  const [leftBox, rightBox] = await Promise.all([left.boundingBox(), right.boundingBox()]);
  if (leftBox === null || rightBox === null) throw new Error("Cannot resize without both panes");
  const total = leftBox.width + rightBox.width;
  const largeMiddle = await centerOf(divider);
  await dragPointer(page, divider, {
    x: largeMiddle.x + total * 0.7 - leftBox.width,
    y: largeMiddle.y,
  });
  await expect(divider).toHaveAttribute("aria-valuetext", "70% left pane");
  const before = await settledValue(
    "left pane width after the divider drag",
    async () => (await left.boundingBox())?.width
  );
  if (before === undefined) throw new Error("The left pane has no width");
  await expect(divider).toBeFocused();
  await page.keyboard.press("ArrowLeft");
  await expectWidth(left, before - 24);
  await divider.dblclick();
  await expect(divider).toHaveAttribute("aria-valuetext", "50% left pane");
  await expectPaneWidths(page, 735.5, 735.5);
  await expectNoSidewaysScroll(page);

  await left.getByRole("button", { name: "Close left pane" }).click();
  await expectPane(left, third);
  await expect(right).toHaveCount(0);
  await expectOrder(column, [second, third]);
  await openAtSide(column, second).click();
  await right.getByRole("button", { name: "Close right pane" }).click();
  await expectPane(left, third);
  await expect(right).toHaveCount(0);
  await expectOrder(column, [third]);
});

// SLOW(>=2s): open three live views and close their panes in order with the keyboard.
test("closing the only pane focuses the first remaining agent, then the empty workspace", async ({
  page,
}) => {
  const [first, second, third] = await seedWorkspaceAgents(3);
  for (const agent of [second, third]) await putAgentState(agent.id, { pinned: true });
  await page.goto(liveAddress(first));
  const left = pane(page, "left");
  await expectPane(left, first);
  await openAgentFromRail(page, second.id);
  await expectPane(left, second);
  await openAgentFromRail(page, third.id);
  await expectPane(left, third);
  const right = pane(page, "right");
  const column = openColumn(page);
  await expect(right).toHaveCount(0);
  await expectOrder(column, [first, second, third]);
  await expect(openRow(column, first).getByText("asleep", { exact: true })).toBeVisible();

  const closeLeft = left.getByRole("button", { name: "Close left pane" });
  await closeLeft.press("Enter");
  await expectPane(left, first);
  await expect(left).toBeFocused();
  await expectOrder(column, [first, second]);
  await closeLeft.press("Enter");
  await expectPane(left, second);
  await expect(left).toBeFocused();
  await closeLeft.press("Enter");
  await expect(page).toHaveURL("/agents/workspace");
  await expect(left).toHaveCount(0);
  await expectOrder(column, []);
  await expect(page.getByTestId("agent-pane-area")).toBeFocused();
});

// SLOW(>=2s): open three conversations through the live route and sidebar, then close all three.
test("closing an open agent row by keyboard moves focus within the list @phone", async ({
  page,
}, testInfo) => {
  const phone = testInfo.project.name === "iphone";
  if (phone) await page.setViewportSize({ width: 390, height: 844 });
  const [first, second, third] = await seedWorkspaceAgents(3);
  for (const agent of [second, third]) await putAgentState(agent.id, { pinned: true });
  await page.goto(liveAddress(first));
  await openAgentFromRail(page, second.id);
  await openAgentFromRail(page, third.id);

  const trigger = page.getByRole("button", { name: "Open agents", exact: true });
  const sheet = page.getByRole("dialog", { name: "Open agents", exact: true });
  if (phone) await trigger.press("Enter");
  const list = phone ? sheet : openColumn(page);
  await expectOrder(list, [first, second, third]);
  const closeRow = (agent: typeof first) =>
    openRow(list, agent)
      .getByRole("button", { name: `Close ${agent.name}`, exact: true })
      .press("Enter");

  await closeRow(second);
  await expectOrder(list, [first, third]);
  await expect(openRow(list, third), "Close must prefer the next row").toBeFocused();
  await closeRow(third);
  await expectOrder(list, [first]);
  await expect(openRow(list, first), "Close at the end must focus the previous row").toBeFocused();
  await closeRow(first);
  await expectOrder(list, []);
  const guidance = page.getByText(EMPTY_GUIDANCE, { exact: true });
  const listGuidance = list.getByText(EMPTY_GUIDANCE, { exact: true });
  await expect(guidance).toHaveCount(1);
  await expect(listGuidance).toBeVisible();
  await expect(listGuidance, "Close on the last row must focus the empty guidance").toBeFocused();

  if (phone) {
    const agents = listGuidance.getByRole("link", { name: "Agents", exact: true });
    const closeSheet = sheet.getByRole("button", { name: "Close open agents", exact: true });
    await page.keyboard.press("Tab");
    await expect(agents).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(closeSheet).toBeFocused();
    await page.keyboard.press("Shift+Tab");
    await expect(agents).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(sheet).toHaveCount(0);
    await expect(trigger).toBeFocused();
  } else {
    await list.getByRole("button", { name: "Collapse open agents" }).click();
    await expect(list).toHaveCount(0);
  }
  await expect(guidance).toHaveCount(1);
  await expect(
    page.getByTestId("agent-pane-area").getByText(EMPTY_GUIDANCE, { exact: true })
  ).toBeVisible();
});

// SLOW(>=2s): drive workspace closes, layout changes and transcript links with the keyboard.
test("closing an agent keeps focus in the open agents list or panes", async ({ page }) => {
  const agents = await seedWorkspaceAgents(3);
  const [first, second, third] = agents;
  await seedFocusTranscript(first.id, [
    `Continue reading: [Open the second conversation](dispatch://agent/${second.id}).`,
  ]);
  for (const agent of agents) await putAgentState(agent.id, { pinned: true });
  const column = openColumn(page);
  const left = pane(page, "left");
  const right = pane(page, "right");
  const area = page.getByTestId("agent-pane-area");
  const guidance = column.getByText(EMPTY_GUIDANCE, { exact: true });
  const row = (agent: typeof first) => openRow(column, agent);
  const closeRow = (agent: typeof first) =>
    row(agent).getByRole("button", { name: `Close ${agent.name}`, exact: true });
  const closeLeft = left.getByRole("button", { name: "Close left pane", exact: true });
  const press = (key: string) => page.keyboard.press(key);
  const preventMouseFocus = (control: Locator) =>
    control.evaluate((node) => {
      node.addEventListener("mousedown", (event) => event.preventDefault(), { once: true });
    });
  const blurCurrent = () =>
    page.evaluate(() => {
      if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
      return document.activeElement === document.body;
    });
  const openFromRail = async (sessions: typeof agents) => {
    for (const agent of sessions) {
      await openAgentFromRail(page, agent.id);
      await expectPane(left, agent);
    }
    await expectOrder(column, agents);
  };

  await page.goto(liveAddress(first));
  await expectPane(left, first);
  await openFromRail([second, third]);

  const collapse = column.getByRole("button", { name: "Collapse open agents", exact: true });
  const expand = page.getByRole("button", { name: "Expand open agents", exact: true });
  await collapse.focus();
  await press("Enter");
  await expect(expand, "Collapse must focus Expand").toBeFocused();
  await press("Enter");
  await expect(collapse, "Expand must focus Collapse").toBeFocused();

  await press("j");
  await expect(row(first)).toBeFocused();
  await press("o");
  await expectPane(left, first);
  await expect(row(first)).toBeFocused();
  await press("w");
  await expectOrder(column, [second, third]);
  await expect(row(second), "w from the first row must focus the next row").toBeFocused();
  await expectPane(left, second);

  await press("j");
  await expect(row(third)).toBeFocused();
  await press("o");
  await expectPane(left, third);
  await expect(row(third)).toBeFocused();
  await press("w");
  await expectOrder(column, [second]);
  await expect(row(second), "w from the last row must focus the previous row").toBeFocused();
  await expectPane(left, second);
  await press("w");
  await expectOrder(column, []);
  await expect(guidance, "w from the only row must focus the column guidance").toBeFocused();

  await openFromRail(agents);
  await press("j");
  await expect(row(first)).toBeFocused();
  await press("w");
  await expectOrder(column, [first, second]);
  await expect(row(first), "Closing another agent must not move focus from this row").toBeFocused();
  await expectPane(left, first);
  await openFromRail([third]);

  await closeRow(second).press("Enter");
  await expectOrder(column, [first, third]);
  await expect(row(third), "Keyboard Close must focus the next row").toBeFocused();

  const closeThird = closeRow(third);
  await preventMouseFocus(closeThird);
  await closeThird.click();
  await expectOrder(column, [first]);
  await expect(row(first), "Pointer Close must focus the previous row").toBeFocused();
  await closeRow(first).press("Enter");
  await expectOrder(column, []);
  await expect(guidance, "The last row's Close must focus the column guidance").toBeFocused();

  await openFromRail(agents);
  const split = openAtSide(column, first);
  await split.click();
  await expectPane(right, first);
  await press("l");
  await expect(right).toBeFocused();
  await page.setViewportSize({ width: 1280, height: 800 });
  await expect(right).toHaveCount(0);
  await expect(left, "Narrowing must move right-pane focus left").toBeFocused();
  await expectOrder(column, agents);

  await page.setViewportSize({ width: 1440, height: 900 });
  await split.click();
  await expectPane(right, first);
  const divider = paneDivider(page);
  await divider.focus();
  await expect(divider).toBeFocused();
  await page.setViewportSize({ width: 1280, height: 800 });
  await expect(divider).toHaveCount(0);
  await expect(left, "Narrowing must move divider focus left").toBeFocused();

  const trigger = page.getByRole("button", { name: "Open agents", exact: true });
  const sheet = page.getByRole("dialog", { name: "Open agents", exact: true });
  const widen = async () => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await settledState("the wide open agents layout", [["desktop column", column]]);
    await expect(trigger).toHaveCount(0);
    await expect(sheet).toHaveCount(0);
  };
  for (const [width, source] of [
    [900, row(third)],
    [390, closeRow(third)],
  ] as const) {
    await source.focus();
    await expect(source).toBeFocused();
    await page.setViewportSize({ width, height: 800 });
    await settledState(`the open agents layout at ${width}px`, [["compact header", trigger]]);
    expect(
      await trigger.evaluate((button) => button === document.activeElement),
      `The compact header must take focus from the row at ${width}px`
    ).toBe(true);
    if (width === 900) {
      await widen();
      expect(
        await row(first).evaluate((node) => node === document.activeElement),
        "Widening from the compact header must focus the first desktop row"
      ).toBe(true);
      await expect(left).toHaveAttribute("data-active-pane", "true");
    }
  }
  await press("Enter");
  const closeSheet = page.getByRole("button", { name: "Close open agents", exact: true });
  await expect(closeSheet).toBeFocused();
  await press("Escape");
  await expect(trigger, "The compact sheet must return focus to its trigger").toBeFocused();

  const dismissals = [
    ["Escape", () => press("Escape")],
    ["Close", () => closeSheet.click()],
    ["backdrop", () => page.mouse.click(8, 100)],
  ] as const;
  for (const priorFocus of ["body", "pane"] as const) {
    for (const [name, dismiss] of dismissals) {
      await test.step(`${name} restores focus after opening from ${priorFocus}`, async () => {
        if (priorFocus === "body") {
          expect(await blurCurrent(), "Nothing must hold focus before opening").toBe(true);
        } else {
          await left.focus();
          await expect(left).toBeFocused();
        }
        await preventMouseFocus(trigger);
        await trigger.click();
        await expect(closeSheet).toBeFocused();
        await dismiss();
        await expect(sheet).toHaveCount(0);
        await expect(trigger).toBeFocused();
      });
    }
  }

  const expectSheetRowOpened = async (agent: typeof first) => {
    await expect(sheet).toHaveCount(0);
    await expectPane(left, agent);
    await expect(left).toBeFocused();
  };
  await expect(
    drawnLiveViews(page).and(page.locator(`[data-session-id="${first.id}"]`))
  ).toHaveCount(0);
  const sheetOpeners = [
    ["Enter", () => trigger.press("Enter")],
    ["click", () => trigger.click()],
    [
      "click without focus",
      async () => {
        await preventMouseFocus(trigger);
        await trigger.click();
      },
    ],
  ] as const;
  for (const [input, open] of sheetOpeners) {
    for (const key of ["o", "Enter"] as const) {
      const agent = key === "o" ? first : second;
      await test.step(`${key} on a row after ${input} on the header focuses its pane`, async () => {
        await open();
        await expect(closeSheet).toBeFocused();
        await press("j");
        if (agent === second) await press("j");
        await expect(openRow(sheet, agent)).toBeFocused();
        await press(key);
        await expectSheetRowOpened(agent);
      });
    }
  }

  await test.step("Opening a sheet link in a separate tab leaves this tab's pane unchanged", async () => {
    await trigger.press("Enter");
    const context = page.context();
    const [separate] = await Promise.all([
      context.waitForEvent("page"),
      agentLink(openRow(sheet, third), third).click({ modifiers: ["ControlOrMeta"] }),
    ]);
    try {
      await expect(separate).toHaveURL(liveAddress(third));
      await expectPane(left, second);
      await expect(trigger).toBeFocused();
    } finally {
      await separate.close();
    }
  });

  await test.step("Clicking a sheet row link focuses the conversation it opens", async () => {
    await expect(
      drawnLiveViews(page).and(page.locator(`[data-session-id="${third.id}"]`))
    ).toHaveCount(0);
    await trigger.click();
    await expect(closeSheet).toBeFocused();
    await agentLink(openRow(sheet, third), third).click();
    await expectSheetRowOpened(third);
  });

  await test.step("widening closes the Open agents dialog without taking focus back", async () => {
    await trigger.press("Enter");
    const sheetRow = openRow(sheet, third);
    const focused = sheetRow.getByRole("button", { name: `Close ${third.name}`, exact: true });
    await expectOrder(sheet, agents);
    await focused.focus();
    await expect(focused).toBeFocused();
    await widen();
    await expect.poll(() => page.evaluate(() => document.body.style.overflow)).not.toBe("hidden");
    expect(
      await row(third).evaluate((node) => node === document.activeElement),
      "Widening from a sheet row's control must focus that agent's desktop row"
    ).toBe(true);
    await expect(left).toHaveAttribute("data-active-pane", "true");
  });
  await split.click();
  await expectPane(right, first);
  await press("l");
  await expect(right).toBeFocused();
  await press("w");
  await expectOrder(column, [second, third]);
  await expect(right).toHaveCount(0);
  await expectPane(left, third);
  await expect(left, "w from a pane must focus the remaining pane").toBeFocused();

  await closeLeft.click();
  await expectOrder(column, [second]);
  await expectPane(left, second);
  await expect(
    left,
    "Closing the only pane must open and focus the first remaining agent"
  ).toBeFocused();
  await closeLeft.press("Enter");
  await expectOrder(column, []);
  await expect(left).toHaveCount(0);
  await expect(area, "The last pane's Close must focus the pane area").toBeFocused();

  await page.setViewportSize({ width: 900, height: 800 });
  await settledState("the empty compact workspace", [["compact header", trigger]]);
  await trigger.focus();
  await expect(trigger).toBeFocused();
  await widen();
  expect(
    await area.evaluate((node) => node === document.activeElement),
    "Widening from the compact header with no rows must focus the pane area"
  ).toBe(true);

  await openAgentFromRail(page, first.id);
  await expectPane(left, first);
  const transcriptLink = left.getByRole("link", { name: "Open the second conversation" });
  await transcriptLink.focus();
  await expect(transcriptLink).toBeFocused();
  await press("Enter");
  await expectPane(left, second);
  await expect(left, "Enter on a live link must focus the conversation it opens").toBeFocused();

  await openAgentFromRail(page, first.id);
  await expectPane(left, first);
  await blurCurrent();
  await preventMouseFocus(transcriptLink);
  await transcriptLink.click();
  await expectPane(left, second);
  await expect(left, "A pointer-opened live link must focus its destination too").toBeFocused();

  await openAgentFromRail(page, first.id);
  await expectPane(left, first);
  await row(second).focus();
  await preventMouseFocus(transcriptLink);
  await transcriptLink.click();
  await expectPane(left, second);
  await expect(row(second), "A surviving control must keep its focus").toBeFocused();

  await openAgentFromRail(page, first.id);
  await expectPane(left, first);
  await openAtSide(column, second).click();
  await expectPane(right, second);
  const splitAddress = liveAddress(first, second);
  await expect(page).toHaveURL(splitAddress);
  for (const input of ["pointer", "keyboard"] as const) {
    const source = input === "pointer" ? closeLeft : transcriptLink;
    await source.focus();
    await expect(source).toBeFocused();
    await expect(left).toHaveAttribute("data-active-pane", "true");
    if (input === "pointer") {
      await preventMouseFocus(transcriptLink);
      await transcriptLink.click();
    } else {
      await press("Enter");
    }
    await expect(right, `${input}: the linked pane must be active`).toHaveAttribute(
      "data-active-pane",
      "true"
    );
    await expect(right, `${input}: the linked pane must hold focus`).toBeFocused();
    await expect(page).toHaveURL(splitAddress);
    await expectPane(left, first);
    await expectPane(right, second);
  }

  const invalid = "/agents/not%20a%20session/live";
  await page.goto(invalid);
  await expect(left.getByTestId("agent-stream-unavailable")).toBeVisible();
  await left.focus();
  await expect(left).toBeFocused();
  await press("w");
  await expect(page).toHaveURL(invalid);
  await expect(left, "An invalid address has no pane to close with w").toBeFocused();
});

test("a timed-out Stop hands focus to Delivery mode when the workspace turn ends", async ({
  page,
}) => {
  const [first] = await seedWorkspaceAgents(1);
  const turnId = "workspace-running-turn";
  await publishAgentStreamFrame(
    first.id,
    {
      frames: [{ kind: "turn", running: true, seq: 2, stoppable: true, turnId, v: 1 }],
      session_id: first.id,
      v: 1,
    },
    "replay"
  );
  const answer = Promise.withResolvers<void>();
  const interrupts: unknown[] = [];
  await page.route(`**/api/v2/agents/${first.id}/interrupts`, async (route) => {
    if (route.request().method() !== "POST") return route.continue();
    interrupts.push(route.request().postDataJSON());
    await answer.promise;
    await route.fulfill({
      body: JSON.stringify({
        cause: "timeout",
        code: "AGENT_NO_ANSWER",
        error: "no answer from session",
      }),
      contentType: "application/json",
      status: 409,
    });
  });
  try {
    await page.goto(liveAddress(first));
    const left = pane(page, "left");
    await expectPane(left, first);
    await expect(page.locator("main").getByTestId("agent-pane-area")).toHaveCount(1);
    const stop = left.getByRole("button", { exact: true, name: "Stop" });
    const mode = left.getByRole("combobox", { name: "Delivery mode" });
    const pressed = await captureControl(stop, "Stop");
    const survivingMode = await captureControl(mode, "Delivery mode");
    if (pressed === null || survivingMode === null) throw new Error("Missing workspace control");
    await stop.focus();
    await expect(stop).toBeFocused();
    await page.keyboard.press("Enter");
    await expect.poll(() => interrupts).toEqual([{ turn_id: turnId }]);
    const pending = left.getByRole("button", { name: "Stopping…" });
    await expect(pending).toHaveAttribute("aria-disabled", "true");
    expect(await pressed.evaluate((node) => document.activeElement === node)).toBe(true);
    await page.keyboard.press("Enter");
    expect(interrupts).toHaveLength(1);
    answer.resolve();
    await expect(left.getByTestId("agent-stop-outcome")).toHaveText(
      "The session did not answer. The turn may still stop."
    );
    expect(await pressed.evaluate((node) => document.activeElement === node)).toBe(true);
    await publishAgentStreamFrame(first.id, {
      kind: "turn",
      running: false,
      seq: 3,
      stoppable: true,
      v: 1,
    });
    await expect(left.getByRole("button", { name: /^(Stop|Stopping…)$/ })).toHaveCount(0);
    expect(await pressed.evaluate((node) => node.isConnected)).toBe(false);
    await expect(mode).toBeFocused();
    expect(
      await survivingMode.evaluate((node) => node.isConnected && document.activeElement === node)
    ).toBe(true);
    expect(interrupts).toHaveLength(1);
  } finally {
    answer.resolve();
  }
});

// SLOW(>=2s): open two live conversations, then focus each message box and read the outline drawn on its four sides.
test("the outline of a focused message box is whole on each side in both panes @webkit", async ({
  page,
}) => {
  const [first, second] = await seedWorkspaceAgents(2);
  await page.goto(liveAddress(first, second));
  await expectPane(pane(page, "left"), first);
  await expectPane(pane(page, "right"), second);
  const pixel = async (x: number, y: number) => {
    const clip = { height: 1, width: 1, x: Math.floor(x), y: Math.floor(y) };
    const png = await page.screenshot({ animations: "disabled", clip, scale: "css" });
    return png.toString("base64");
  };

  for (const side of ["left", "right"] as const) {
    const box = composer(pane(page, side));
    await box.focus();
    await expect(box).toBeFocused();
    const at = await box.boundingBox();
    if (at === null) throw new Error(`The ${side} message box must have a box`);
    const middle = { x: at.x + at.width / 2, y: at.y + at.height / 2 };
    const above = await pixel(middle.x, at.y - 3);
    expect(above, `${side} pane: the outline is drawn`).not.toBe(await pixel(middle.x, at.y - 7));
    expect(
      {
        below: (await pixel(middle.x, at.y + at.height + 3)) === above,
        left: (await pixel(at.x - 3, middle.y)) === above,
        right: (await pixel(at.x + at.width + 3, middle.y)) === above,
      },
      `${side} pane: the sides that have the outline`
    ).toEqual({ below: true, left: true, right: true });
  }
});

// SLOW(>=2s): read back in a streamed transcript, then refuse a row action by resize and Shift+S.
test("Jump to latest returns focus to the pane and a refused row action keeps it @webkit", async ({
  page,
}) => {
  const [first, second] = await seedWorkspaceAgents(2);
  await putAgentState(second.id, { pinned: true });
  await seedFocusTranscript(
    first.id,
    Array.from({ length: 40 }, (_, index) => `Transcript turn ${index + 1}.`)
  );
  await page.goto(liveAddress(first));
  const left = pane(page, "left");
  const thread = left.getByTestId("agent-thread");
  await expect(thread.locator("[data-message-id]")).toHaveCount(40);
  await expect
    .poll(() =>
      thread.evaluate(
        (node) =>
          node.scrollHeight > node.clientHeight &&
          node.scrollHeight - node.scrollTop - node.clientHeight < 8
      )
    )
    .toBe(true);
  await thread.hover();
  await page.mouse.wheel(0, -1000);

  const jump = left.getByRole("button", { name: /^Jump to latest/ });
  await jump.focus();
  await expect(jump).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(jump).toHaveCount(0);
  await expect(left, "The pane must take focus when the jump control disappears").toBeFocused();

  await openAgentFromRail(page, second.id);
  await expectPane(left, second);
  await left.focus();
  const split = openAtSide(openColumn(page), first);
  await expect(split).toBeEnabled();
  await split.focus();
  await expect(split).toBeFocused();
  await page.setViewportSize({ width: 1280, height: 800 });
  await expect(split).toHaveAttribute("aria-disabled", "true");
  await expect(split).toHaveAccessibleDescription(/\S/);
  await expect(split).toBeVisible();
  await expect(split, "A row action refused by a resize keeps the focus").toBeFocused();
  await page.keyboard.press("Enter");
  await nextFrames(page);
  await expect(pane(page, "right"), "A refused row action opens nothing").toHaveCount(0);
  await expect(split).toBeFocused();

  await page.getByRole("button", { name: "Hide sidebar" }).click();
  await expect(split).toBeEnabled();
  await split.focus();
  await expect(split).toBeFocused();
  await page.keyboard.press("Shift+S");
  expect(await page.evaluate(() => window.innerWidth)).toBe(1280);
  await expect(page.getByRole("button", { name: "Hide sidebar" })).toBeVisible();
  await expect(split).toHaveAttribute("aria-disabled", "true");
  await expect(split).toBeVisible();
  await expect(split, "A row action refused by Shift+S keeps the focus").toBeFocused();
});

// SLOW(>=2s): seed two agents and a transcript, load the live view, then publish a live frame.
test("a live frame that takes the focused transcript link away leaves the focus on the body and scrolls nothing", async ({
  page,
}) => {
  const [first, second] = await seedWorkspaceAgents(2);
  await seedFocusTranscript(first.id, [
    `Continue reading: [Open the second conversation](dispatch://agent/${second.id}).`,
  ]);
  await page.goto(liveAddress(first));
  const left = pane(page, "left");
  await expectPane(left, first);
  const link = left.getByRole("link", { name: "Open the second conversation" });
  await link.focus();
  await expect(link).toBeFocused();
  const offsets = await scrollOffsets(page);
  const before = await offsets();

  const rewritten = "Continue reading in the second conversation.";
  await publishAgentStreamFrame(first.id, {
    kind: "message",
    message: {
      at: 1_000,
      id: "focus-0",
      parts: [{ text: rewritten, type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq: 2,
    v: 1,
  });
  await expect(left.getByText(rewritten, { exact: true })).toBeVisible();
  await expect(link).toHaveCount(0);
  await expectStillOnBody(page, offsets, before, "a live frame took the focused link away");
});

// SLOW(>=2s): resize a clamped split, stream away its focused link, then change another tab's sidebar.
test("a resize absorbed by the open column does not excuse a later streamed focus loss", async ({
  context,
  page,
}) => {
  const [first, second] = await seedWorkspaceAgents(2);
  await seedFocusTranscript(first.id, [
    `Continue reading: [Open the second conversation](dispatch://agent/${second.id}).`,
  ]);
  const other = await context.newPage();
  try {
    await other.goto("/agents");
    await expect(other.getByRole("button", { name: "Hide sidebar" })).toBeVisible();
    await page.setViewportSize({ width: 1360, height: 900 });
    await page.goto(liveAddress(first, second));
    const left = pane(page, "left");
    await expectPane(left, first);
    await expectPane(pane(page, "right"), second);
    const column = openColumn(page);
    const handle = column.getByRole("separator", { name: "Resize open agents" });
    const start = await centerOf(handle);
    await dragPointer(page, handle, { x: start.x - 100, y: start.y });
    await expectWidth(column, 243);
    await expectPaneWidths(page, 390, 390);
    const area = page.getByTestId("agent-pane-area");
    await expectWidth(area, 804);

    const link = left.getByRole("link", { name: "Open the second conversation" });
    await link.focus();
    await expect(link).toBeFocused();
    await page.setViewportSize({ width: 1344, height: 900 });
    await expectWidth(column, 227);
    await expectWidth(area, 804);
    await expectPaneWidths(page, 390, 390);
    await nextFrames(page);
    await expect(link).toBeFocused();
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    const rewritten = "Continue reading in the second conversation.";
    await publishAgentStreamFrame(first.id, {
      kind: "message",
      message: {
        at: 1_000,
        id: "focus-0",
        parts: [{ text: rewritten, type: "text" }],
        role: "assistant",
        streaming: false,
      },
      seq: 2,
      v: 1,
    });
    await expect(left.getByText(rewritten, { exact: true })).toBeVisible();
    await expect(link).toHaveCount(0);
    await expectStillOnBody(page, offsets, before, "a later live frame took the link away");

    await other.getByRole("button", { name: "Hide sidebar" }).click();
    await expect(page.getByRole("button", { name: "Show sidebar" })).toBeVisible();
    await expect.poll(async () => (await area.boundingBox())?.width).toBeGreaterThan(804);
    await expectStillOnBody(
      page,
      offsets,
      before,
      "another tab changed the sidebar after the loss"
    );
  } finally {
    await other.close();
  }
});

// SLOW(>=2s): seed two agents, hide the sidebar, load a split, then show the sidebar in another tab.
test("a sidebar shown in another tab that takes away the focused right conversation leaves the focus on the body and scrolls nothing", async ({
  context,
  page,
}) => {
  const [first, second] = await seedWorkspaceAgents(2);
  const other = await context.newPage();
  try {
    await other.goto("/agents");
    await other.getByRole("button", { name: "Hide sidebar" }).click();
    const showInOther = other.getByRole("button", { name: "Show sidebar" });
    await expect(showInOther).toBeVisible();
    await page.setViewportSize({ width: 1300, height: 900 });
    await page.goto(liveAddress(first, second));
    await expect(page.getByRole("button", { name: "Show sidebar" })).toBeVisible();
    const left = pane(page, "left");
    const right = pane(page, "right");
    await expectPane(left, first);
    await expectPane(right, second);
    const area = page.getByTestId("agent-pane-area");
    await expect.poll(async () => (await area.boundingBox())?.width).toBeGreaterThanOrEqual(804);

    const box = composer(right);
    await box.focus();
    await expect(box).toBeFocused();
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await showInOther.click();
    await expect(page.getByRole("button", { name: "Hide sidebar" })).toBeVisible();
    await expect.poll(async () => (await area.boundingBox())?.width).toBeLessThan(804);
    await expect(right).toHaveCount(0);
    await expectPane(left, first);
    await expectStillOnBody(
      page,
      offsets,
      before,
      "another tab showed the sidebar and took the right pane away"
    );
  } finally {
    await other.close();
  }
});

// SLOW(>=2s): seed two isolated streams, wrap a draft in a populated split, then show another tab's sidebar.
test("a wrapping draft keeps a populated transcript still when another tab removes the focused right pane @webkit", async ({
  context,
  page,
}) => {
  const [first, second] = ["Workspace 1", "Workspace 2"].map((name) => ({
    id: crypto.randomUUID(),
    name,
  }));
  await setLiveSessions([first, second].map(({ id, name }) => listedSession(id, name)));
  await putAgentState(first.id, { pinned: true });
  await seedFocusTranscript(
    first.id,
    Array.from({ length: 40 }, (_, index) => `Transcript turn ${index + 1}.`)
  );
  await seedFocusTranscript(second.id, []);
  const other = await context.newPage();
  try {
    await other.goto("/agents");
    await page.goto(liveAddress(second));
    const left = pane(page, "left");
    const right = pane(page, "right");
    const column = openColumn(page);
    await expectPane(left, second);
    await openAgentFromRail(page, first.id);
    await expectPane(left, first);
    await expectOrder(column, [second, first]);
    await other.getByRole("button", { name: "Hide sidebar" }).click();
    const showInOther = other.getByRole("button", { name: "Show sidebar" });
    await expect(showInOther).toBeVisible();
    await page.setViewportSize({ width: 1300, height: 900 });
    await expect(page.getByRole("button", { name: "Show sidebar" })).toBeVisible();
    await expect(right).toHaveCount(0);
    const thread = left.getByTestId("agent-thread");
    const turns = thread.locator("[data-message-id]");
    await expect(turns).toHaveCount(40);
    await expect(turns.last()).toContainText("Transcript turn 40.");
    const input = composer(left);
    await expect(input).toHaveValue("");
    const draft = "Please keep this draft here while I finish reviewing the current changes.";
    const draftFits = () =>
      input.evaluate((node: HTMLTextAreaElement, text) => {
        const style = getComputedStyle(node);
        const measure = document.createElement("canvas").getContext("2d");
        if (measure === null) throw new Error("no 2d canvas to measure the composer draft with");
        measure.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
        const room =
          node.clientWidth -
          Number.parseFloat(style.paddingLeft) -
          Number.parseFloat(style.paddingRight);
        return measure.measureText(text).width <= room;
      }, draft);
    const retained = await thread.evaluateHandle((node) => node);
    expect(await retained.evaluate((node) => node.isConnected)).toBe(true);

    const offsets = await scrollOffsets(page);
    await openAtSide(column, second).click();
    await expectPane(left, first);
    await expectPane(right, second);
    await expect(right.getByTestId("agent-thread").locator("[data-message-id]")).toHaveCount(0);
    await expect(right.getByTestId("agent-thread-empty")).toBeVisible();
    const area = page.getByTestId("agent-pane-area");
    await expect.poll(async () => (await area.boundingBox())?.width).toBeGreaterThanOrEqual(804);
    const widthBefore = await left.evaluate((node) => node.clientWidth);
    const emptyHeight = await settledValue("the empty split composer's height", () =>
      input.evaluate((node) => node.getBoundingClientRect().height)
    );
    await input.fill(draft);
    await expect(input).toHaveValue(draft);
    await expect.poll(draftFits, { message: "the draft must wrap in the split pane" }).toBe(false);
    await expect
      .poll(() => input.evaluate((node) => node.getBoundingClientRect().height))
      .toBeGreaterThan(emptyHeight);
    const box = composer(right);
    await expect(box).toHaveValue("");
    await box.focus();
    await expect(box).toBeFocused();
    await nextFrames(page);
    await expect
      .poll(() =>
        thread.evaluate(
          (node) =>
            node.scrollHeight > node.clientHeight &&
            node.scrollHeight - node.scrollTop - node.clientHeight < 8
        )
      )
      .toBe(true);
    expect(await settledScrollTop(thread)).toBeGreaterThan(0);
    expect(
      await thread.evaluate((node, previous) => previous.isConnected && node === previous, retained)
    ).toBe(true);
    const before = await settledValue("the wrapping draft's retained scroll offsets", offsets);

    await showInOther.click();
    await expect(page.getByRole("button", { name: "Hide sidebar" })).toBeVisible();
    expect(await page.evaluate(() => window.innerWidth)).toBe(1300);
    await expect.poll(async () => (await area.boundingBox())?.width).toBeLessThan(804);
    await expect(right).toHaveCount(0);
    await expectPane(left, first);
    await expect.poll(() => left.evaluate((node) => node.clientWidth)).toBeGreaterThan(widthBefore);
    await expect(input).toHaveValue(draft);
    await expect
      .poll(draftFits, { message: "the draft must fit on one line in the widened pane" })
      .toBe(true);
    expect(
      await thread.evaluate((node, previous) => previous.isConnected && node === previous, retained)
    ).toBe(true);
    await expect(turns).toHaveCount(40);
    await expectStillOnBody(
      page,
      offsets,
      before,
      "another tab removed the focused right pane beside the populated transcript and wrapping draft"
    );

    await input.fill("Short draft.");
    await expect
      .poll(() => input.evaluate((node) => node.getBoundingClientRect().height))
      .toBe(emptyHeight);
    await input.fill("First line.\nSecond line.\nThird line.\nFourth line.");
    await expect
      .poll(() => input.evaluate((node) => node.getBoundingClientRect().height))
      .toBeGreaterThan(emptyHeight);
    await input.fill("");
    await expect
      .poll(() => input.evaluate((node) => node.getBoundingClientRect().height))
      .toBe(emptyHeight);
  } finally {
    await other.close();
  }
});

// SLOW(>=2s): seed a populated follower, remove the other pane through a sidebar preference, then resize a multiline draft.
test("an empty composer keeps a populated transcript still when another tab removes the focused pane @webkit", async ({
  context,
  page,
}) => {
  const [first, second] = ["Workspace 1 release notes", "Workspace 2"].map((name) => ({
    id: crypto.randomUUID(),
    name,
  }));
  await setLiveSessions([first, second].map(({ id, name }) => listedSession(id, name)));
  await seedFocusTranscript(
    first.id,
    Array.from({ length: 40 }, (_, index) => `Transcript turn ${index + 1}.`)
  );
  await seedFocusTranscript(second.id, []);
  const other = await context.newPage();
  try {
    await other.goto("/agents");
    await other.getByRole("button", { name: "Hide sidebar" }).click();
    const showInOther = other.getByRole("button", { name: "Show sidebar" });
    await expect(showInOther).toBeVisible();
    await page.setViewportSize({ width: 1300, height: 900 });
    await page.goto(liveAddress(first, second));
    await expect(page.getByRole("button", { name: "Show sidebar" })).toBeVisible();
    const left = pane(page, "left");
    const right = pane(page, "right");
    await expectPane(left, first);
    await expectPane(right, second);
    const originalWidth = await left.evaluate((node) => node.clientWidth);
    await paneDivider(page).press("ArrowLeft");
    await expect.poll(() => left.evaluate((node) => node.clientWidth)).toBeLessThan(originalWidth);
    const thread = left.getByTestId("agent-thread");
    await expect(thread.locator("[data-message-id]")).toHaveCount(40);
    await expect(right.locator("[data-message-id]")).toHaveCount(0);
    await expect
      .poll(() =>
        thread.evaluate(
          (node) =>
            node.scrollHeight > node.clientHeight &&
            node.scrollHeight - node.scrollTop - node.clientHeight < 8
        )
      )
      .toBe(true);
    expect(await settledScrollTop(thread)).toBeGreaterThan(0);
    const retained = await thread.evaluateHandle((node) => node);
    const widthBefore = await left.evaluate((node) => node.clientWidth);
    const input = composer(left);
    await expect(input).toHaveValue("");
    const hint = await input.evaluate(
      (node: HTMLTextAreaElement) => node.getAttribute("aria-label") ?? node.placeholder
    );
    if (hint === "") throw new Error("the empty composer has no hint whose wrapping the row reads");
    const inputHeight = () => input.evaluate((node) => node.getBoundingClientRect().height);
    const hintFits = () =>
      input.evaluate((node: HTMLTextAreaElement, text) => {
        const style = getComputedStyle(node);
        const measure = document.createElement("canvas").getContext("2d");
        if (measure === null) throw new Error("no 2d canvas to measure the composer hint with");
        measure.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
        const room =
          node.clientWidth -
          Number.parseFloat(style.paddingLeft) -
          Number.parseFloat(style.paddingRight);
        return measure.measureText(text).width <= room;
      }, hint);
    const emptyHeight = await settledValue("the empty composer's height", inputHeight);
    expect(await hintFits(), "the whole hint must not fit in the split pane").toBe(false);
    await expect
      .poll(() => input.evaluate((node) => node.scrollHeight - node.clientHeight))
      .toBeLessThanOrEqual(0);
    const area = page.getByTestId("agent-pane-area");
    await expect.poll(async () => (await area.boundingBox())?.width).toBeGreaterThanOrEqual(804);

    await composer(right).focus();
    await expect(composer(right)).toBeFocused();
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    const header = left.getByTestId("agent-view-header");
    const headerBefore = await header.evaluate((node: HTMLElement) => node.offsetHeight);

    await showInOther.click();
    await expect(page.getByRole("button", { name: "Hide sidebar" })).toBeVisible();
    await expect.poll(async () => (await area.boundingBox())?.width).toBeLessThan(804);
    await expect(right).toHaveCount(0);
    await expectPane(left, first);
    await expect.poll(() => left.evaluate((node) => node.clientWidth)).toBeGreaterThan(widthBefore);
    await expect
      .poll(hintFits, { message: "the whole hint must fit in the widened pane" })
      .toBe(true);
    expect(await thread.evaluate((node, previous) => node === previous, retained)).toBe(true);
    await expectStillOnBody(
      page,
      offsets,
      before,
      `another tab removed the other pane beside the populated transcript (header ${headerBefore} → ${await header.evaluate((node: HTMLElement) => node.offsetHeight)} px)`
    );
    await expect.poll(inputHeight).toBe(emptyHeight);
    await expect
      .poll(() => input.evaluate((node) => node.scrollHeight - node.clientHeight))
      .toBeLessThanOrEqual(0);
    await expect(input).toHaveAttribute("title", hint);
    await expect(input).toHaveAccessibleName(hint);

    await input.fill("First line.\nSecond line.\nThird line.\nFourth line.");
    await expect.poll(inputHeight).toBeGreaterThan(emptyHeight);
    await input.fill("");
    await expect.poll(inputHeight).toBe(emptyHeight);
    await expect(input).toHaveAttribute("title", hint);
  } finally {
    await other.close();
  }
});

// SLOW(>=2s): exercise each workspace shortcut and check actual text entry in the composer.
test("c6 workspace keys act outside the composer and shortcut help lists them", async ({
  page,
}) => {
  const [first, second, third] = await seedWorkspaceAgents(3);
  for (const agent of [second, third]) await putAgentState(agent.id, { pinned: true });
  await page.goto(liveAddress(first));
  await openAgentFromRail(page, second.id);
  await openAgentFromRail(page, third.id);
  const left = pane(page, "left");
  const right = pane(page, "right");
  const column = openColumn(page);
  const press = (key: string) => page.keyboard.press(key);
  const selected = (agent: typeof first) => expect(openRow(column, agent)).toBeFocused();

  await expectOrder(column, [first, second, third]);
  await press("j");
  await selected(first);
  await press("j");
  await selected(second);
  await press("k");
  await selected(first);
  await press("o");
  await expectPane(left, first);
  await press("j");
  await selected(second);
  await press("Enter");
  await expectPane(left, second);
  const singlePaneHelp = await workspaceHelp(page);
  await expect(
    singlePaneHelp.getByRole("listitem").filter({ hasText: "Open selected agent to the side" })
  ).toHaveAttribute("data-enabled", "false");
  await press("Escape");
  await expect(singlePaneHelp).toHaveCount(0);
  await press("j");
  await selected(third);
  await press("s");
  await expectPane(right, third);
  await openRow(column, third).focus();
  await press("Enter");
  await expect(right).toBeFocused();
  await expect(page).toHaveURL(liveAddress(second, third));
  await press("h");
  await expect(left).toBeFocused();
  await press("l");
  await expect(right).toBeFocused();
  await press("Shift+H");
  await expectPane(left, third);
  await expectPane(right, second);
  await press("Shift+L");
  await expectPane(left, second);
  await expectPane(right, third);
  await openRow(column, third).focus();
  await press("k");
  await selected(second);
  await press("o");
  await expect(left).toBeFocused();
  await expect(page).toHaveURL(liveAddress(second, third));
  await openRow(column, second).focus();
  await press("s");
  await expectPane(left, third);
  await expectPane(right, second);
  await press("s");
  await expectPane(left, second);
  await expectPane(right, third);
  await press("Shift+J");
  await expectOrder(column, [first, third, second]);
  await press("Shift+K");
  await expectOrder(column, [first, second, third]);

  await expect(openRow(column, second)).toBeFocused();
  await right.focus();
  for (const key of ["Enter", "o", "s", "Shift+J", "Shift+K"]) {
    await press(key);
    await expectPane(left, second);
    await expectPane(right, third);
    await expect(right, `${key} must leave focus on the transcript`).toBeFocused();
    await expectOrder(column, [first, second, third]);
  }

  const text = composer(right);
  await text.click();
  const letters = ["j", "k", "o", "s", "w", "h", "l", "Shift+H", "Shift+L", "Shift+J", "Shift+K"];
  for (const letter of letters) await press(letter);
  await expect(text).toHaveValue("jkoswhlHLJK");
  await expect(right).toHaveAttribute("data-active-pane", "true");
  await expect(text).toBeFocused();
  await expectOrder(column, [first, second, third]);
  await expect(page).toHaveURL(liveAddress(second, third));

  await right.focus();
  const help = await workspaceHelp(page);
  for (const [key, label] of [...ROW_HELP, ...PANE_HELP]) {
    const command = help.getByRole("listitem").filter({
      has: page.getByText(label, { exact: true }),
    });
    await expect(command.locator("kbd").and(page.getByText(key, { exact: true }))).toHaveCount(1);
  }
  await press("Escape");
  await expect(help).toHaveCount(0);
  await press("w");
  await expectPane(left, second);
  await expect(right).toHaveCount(0);
  await expectOrder(column, [first, second]);
});

// SLOW(>=2s): switch agents on the compact sheet and wait for the sole visible pane.
test("c1 c4 the phone shows an open-agents sheet and no second-pane control @phone @phone-only", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const [first, second] = await seedWorkspaceAgents(2);
  await putAgentState(second.id, { pinned: true });
  await page.goto(liveAddress(first));
  const trigger = page.getByRole("button", { name: "Open agents", exact: true });
  await expect(trigger, "The compact header must open the Open agents sheet").toBeVisible();
  await openAgentFromRail(page, second.id);
  const left = pane(page, "left");
  await expectPane(left, second);
  await expect(page.getByTestId("open-agents-column")).toHaveCount(0);
  await trigger.tap();
  const sheet = page.getByRole("dialog", { name: "Open agents", exact: true });
  await expectOrder(sheet, [first, second]);
  await expect(openAtSide(sheet, first)).toHaveCount(0);
  await expect(openAtSide(sheet, second)).toHaveCount(0);
  await agentLink(openRow(sheet, first), first).tap();
  await expect(sheet).toHaveCount(0);
  await expectPane(left, first);
  await expect(pane(page, "right")).toHaveCount(0);
  await expect(left.getByRole("button", { name: "Open next agent to the side" })).toHaveCount(0);
  await expect(paneDivider(page)).toHaveCount(0);
  await expectNoSidewaysScroll(page);
});

// SLOW(>=2s): open three phone sessions, lift a row by touch, and open shortcut help.
test("c6 the phone sheet reorders by touch and omits pane commands @phone @phone-only", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const [first, second, third] = await seedWorkspaceAgents(3);
  for (const agent of [second, third]) await putAgentState(agent.id, { pinned: true });
  await page.goto(liveAddress(first));
  const trigger = page.getByRole("button", { name: "Open agents", exact: true });
  await expect(trigger, "The compact header must open the Open agents sheet").toBeVisible();
  await openAgentFromRail(page, second.id);
  await openAgentFromRail(page, third.id);
  await trigger.tap();
  const sheet = page.getByRole("dialog", { name: "Open agents", exact: true });
  await expectOrder(sheet, [first, second, third]);
  const from = await centerOf(rowHandle(sheet, third));
  const to = await centerOf(openRow(sheet, first));
  await touchDrag(page, from, to, 200);
  await clicksDelivered(page);
  await expectOrder(sheet, [third, first, second]);
  await expect(sheet.getByRole("button", { name: /to the side/ })).toHaveCount(0);
  await sheet.getByRole("button", { name: "Close open agents", exact: true }).tap();
  await expect(sheet).toHaveCount(0);
  await expect(trigger).toHaveAttribute("aria-expanded", "false");
  const left = pane(page, "left");
  await expectPane(left, third);
  await expect(left.getByRole("button", { name: /pane|to the side/ })).toHaveCount(0);
  await expect(paneDivider(page)).toHaveCount(0);
  const help = await workspaceHelp(page);
  await expect(help.getByText("Next open agent", { exact: true })).toBeVisible();
  for (const [, label] of PANE_HELP) {
    await expect(
      help.getByText(label, { exact: true }),
      `Phone help must omit ${label}`
    ).toHaveCount(0);
  }
});

test("after a press on its title the keys still work in the Open agents sheet, below xl", async ({
  page,
}) => {
  const [first] = await seedWorkspaceAgents(1);
  await page.setViewportSize({ width: 1024, height: 768 });
  await page.goto(liveAddress(first));
  await page.getByRole("button", { name: "Open agents", exact: true }).click();
  const sheet = page.getByRole("dialog", { name: "Open agents", exact: true });
  const close = (name: string) => sheet.getByRole("button", { exact: true, name: `Close ${name}` });
  await expect(close("open agents")).toBeFocused();
  for (const [key, control] of [
    ["Tab", close("open agents")],
    ["Shift+Tab", close(first.name)],
    ["j", openRow(sheet, first)],
  ] as const) {
    await sheet.getByRole("heading", { name: "Open agents", exact: true }).click();
    await page.keyboard.press(key);
    await expect.soft(control, `${key} after a press on the sheet's title`).toBeFocused();
  }
});

test("the names of the open agents are readable in the column and in the sheet, in both themes, also under the pointer", async ({
  page,
}) => {
  const [first] = await seedWorkspaceAgents(1);
  await page.goto(liveAddress(first));
  await page.addStyleTag({ content: "* { transition: none !important; }" });
  const expectReadable = async (list: Locator, place: string) => {
    const name = agentLink(list, first);
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      for (const [at, pointed] of [
        ["at rest", list.getByRole("heading", { name: "Open agents" })],
        ["under the pointer", name],
      ] as const) {
        await pointed.hover();
        expect
          .soft(await contrastOf(name), `${place}, ${colorScheme}, ${at}`)
          .toBeGreaterThanOrEqual(4.5);
      }
    }
  };
  await expectReadable(openColumn(page), "the column");
  await page.setViewportSize({ width: 1024, height: 768 });
  await page.getByRole("button", { name: "Open agents", exact: true }).click();
  await expectReadable(page.getByRole("dialog", { name: "Open agents", exact: true }), "the sheet");
});

// SLOW(>=2s): a change refused on the issues table, then the live view at two sizes.
test("the Open agents sheet and its backdrop lie over the status corner below xl", async ({
  page,
}) => {
  const refused = await seedRefusedMove();
  const [first] = await seedWorkspaceAgents(1);
  await page.setViewportSize({ width: 1024, height: 768 });
  await routeFloats(page, refused.key);
  await openWithFloats(page, refused.key, liveAddress(first));
  const trigger = page.getByRole("button", { name: "Open agents", exact: true });
  const sheet = page.getByRole("dialog", { name: "Open agents", exact: true });
  const problems: string[] = [];
  for (const size of [
    { width: 1024, height: 768 },
    { width: 390, height: 844 },
  ]) {
    await page.setViewportSize(size);
    await trigger.click();
    await expect(sheet).toBeVisible();
    const drawn = await settledValue(`what stands over Pending changes at ${size.width}px`, () =>
      page.evaluate(() => {
        const corner = document.querySelector('[data-testid="pending-writes"]');
        if (corner === null) return "no Pending changes drawn";
        const box = corner.getBoundingClientRect();
        const top = document.elementFromPoint(
          (box.left + box.right) / 2,
          (box.top + box.bottom) / 2
        );
        return top !== null && corner.contains(top)
          ? "Pending changes is drawn over the sheet"
          : null;
      })
    );
    if (drawn !== null) problems.push(`${size.width}x${size.height}: ${drawn}`);
    await page.keyboard.press("Escape");
    await expect(sheet).toHaveCount(0);
  }
  expect(problems).toEqual([]);
});

test("the list of slash commands an agent's box holds open lies under the Open agents sheet and its backdrop", async ({
  page,
}) => {
  const [first] = await seedWorkspaceAgents(1);
  await page.setViewportSize({ width: 1024, height: 768 });
  await page.goto(liveAddress(first));
  await expectPane(pane(page, "left"), first);
  const box = pane(page, "left").getByTestId("agent-composer").locator("textarea");
  await box.fill("/");
  const list = pane(page, "left").getByRole("listbox", { name: "Slash commands" });
  await expect(list.getByRole("option").first()).toBeVisible();
  await page.getByRole("button", { name: "Open agents", exact: true }).click();
  await expect(page.getByRole("dialog", { name: "Open agents", exact: true })).toBeVisible();
  const behind = page.getByRole("listbox", { includeHidden: true, name: "Slash commands" });
  await expect(behind).toBeVisible();
  const over = await settledValue("which slash commands stand over the sheet or its backdrop", () =>
    behind.evaluate((element) => {
      const options = [...element.querySelectorAll('[role="option"]')];
      const reached = options.filter((option) => {
        const { left, right, top, bottom } = option.getBoundingClientRect();
        return [left + 4, (left + right) / 2, right - 4].some((x) =>
          element.contains(document.elementFromPoint(x, (top + bottom) / 2))
        );
      });
      return { options: options.length, over: reached.map((option) => option.textContent) };
    })
  );
  expect(over.options).toBeGreaterThan(0);
  expect(over.over).toEqual([]);
  await expect(box).toHaveValue("/");
});

const isOnTop = (inHand: Locator) =>
  inHand.evaluate((element) => {
    if (!(element instanceof HTMLElement)) throw new Error("the row in hand is no element");
    const { bottom, left, right, top } = element.getBoundingClientRect();
    element.style.pointerEvents = "auto";
    const drawn = document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
    element.style.pointerEvents = "";
    return element.contains(drawn);
  });

test("Search, opened while a row of the Open agents column is in hand, stands over that row", async ({
  page,
}) => {
  const [first, second] = await seedWorkspaceAgents(2);
  await putAgentState(second.id, { pinned: true });
  await page.goto(liveAddress(first));
  await openAgentFromRail(page, second.id);
  await expectPane(pane(page, "left"), second);
  const column = openColumn(page);
  await expectOrder(column, [first, second]);
  const inHand = page.getByTestId("open-agent-drag-overlay");
  const start = await centerOf(rowHandle(column, second));
  await page.mouse.move(start.x, start.y);
  await page.mouse.down();
  try {
    await page.mouse.move(start.x, start.y - 40, { steps: 8 });
    await expect(inHand).toBeVisible();
    expect(await settledValue("the row in hand over the column", () => isOnTop(inHand))).toBe(true);
    await page.keyboard.press("Control+k");
    const search = page.getByRole("dialog", { name: "Search", exact: true });
    await expect(search).toBeVisible();
    const middle = await centerOf(search);
    await page.mouse.move(middle.x, middle.y, { steps: 8 });
    await expect(inHand).toBeVisible();
    expect(await settledValue("the row in hand over Search", () => isOnTop(inHand))).toBe(false);
  } finally {
    await page.mouse.up();
  }
});

// SLOW(>=2s): two agents opened through the live route and the rail, then two held drags.
test("the row in hand stands above the Open agents sheet it is dragged in, below xl", async ({
  page,
}) => {
  const [first, second] = await seedWorkspaceAgents(2);
  await putAgentState(second.id, { pinned: true });
  const trigger = page.getByRole("button", { name: "Open agents", exact: true });
  const sheet = page.getByRole("dialog", { name: "Open agents", exact: true });
  const inHand = page.getByTestId("open-agent-drag-overlay");
  const problems: string[] = [];
  for (const size of [
    { width: 1024, height: 768 },
    { width: 390, height: 844 },
  ]) {
    await page.setViewportSize(size);
    await page.goto(liveAddress(first));
    await openAgentFromRail(page, second.id);
    await expectPane(pane(page, "left"), second);
    await expect(page.getByRole("dialog", { name: "Navigation" })).toBeHidden();
    await trigger.click();
    await expect(sheet, `Open agents sheet at ${size.width}px`).toBeVisible();
    await expectOrder(sheet, [first, second]);
    const start = await centerOf(rowHandle(sheet, second));
    await page.mouse.move(start.x, start.y);
    await page.mouse.down();
    try {
      await page.mouse.move(start.x, start.y - 40, { steps: 8 });
      await expect(inHand).toBeVisible();
      const onTop = await settledValue(`what stands over the row in hand at ${size.width}px`, () =>
        isOnTop(inHand)
      );
      if (!onTop)
        problems.push(`${size.width}x${size.height}: the sheet is drawn over the row in hand`);
      await page.mouse.move(start.x, start.y, { steps: 8 });
    } finally {
      await page.mouse.up();
    }
    await expect(inHand).toHaveCount(0);
    await expectOrder(sheet, [first, second]);
    await page.keyboard.press("Escape");
    await expect(sheet).toHaveCount(0);
  }
  expect(problems).toEqual([]);
});
