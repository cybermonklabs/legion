import { expect, type Locator, type Page } from "@playwright/test";
import {
  agentLink,
  expectPane,
  liveAddress,
  openAtSide,
  openColumn,
  openRow,
  openRows,
  pane,
  seedWorkspaceAgents,
} from "./agent-workspace";
import {
  agentRow,
  type FakeSession,
  listedSession,
  openAgents,
  seedUnreadReply,
  setLiveSessions,
} from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  publishAgentStreamFrame,
  putAgentState,
} from "./api";
import { controlRow } from "./filters";
import {
  type TooltipCaseContributor,
  type TooltipCaseSeed,
  type TooltipCaseSurface,
  tabTo,
} from "./foundation-tooltip-driver";
import { drawer } from "./inbox-drawer";
import { holdReadMarks } from "./inbox-threads";
import { gotoIssue } from "./issue-page";
import { expectOpeningLanded } from "./issue-page-g";
import { frontLiveView } from "./live-views";
import { railAgentRow } from "./rail";
import { refPicker } from "./ref-picker";

type Frame = Record<string, unknown>;

const LIVE_ID = "01a0e837-0000-7000-8000-000000000001";
const LIVE_TITLE = "Tooltip live";
const LIVE_HOST = "tooltip-live-host";
const LIVE_DIR = "/workspaces/tooltip-live";
const LEAD_ID = "01a0e837-0000-7000-8000-000000000002";
const LEAD_TITLE = "Tooltip lead";
const LEAD_HOST = "tooltip-box";
const LEAD_DIR = "/srv/tooltip-lead";
const PEER_ID = "01a0e837-0000-7000-8000-000000000003";
const PEER_TITLE = "Tooltip peer";
const UNTITLED_ID = "01a0e837-0000-7000-8000-000000000004";
const MODEL = "anthropic/model-a";
const TURN_TEXT = "The mirror holds every ledger entry.";
const leadAuthor = { actor: { id: LEAD_ID, kind: "session" as const }, as: "agent" as const };

const refCaller = {
  row: "features/agent-view/ReferenceTriggers.tsx::RefRow",
  state: "features/refs/SessionName.tsx::AgentStateMark",
  detail: "features/refs/RefPickerList.tsx::RefRowDetail",
  time: "features/refs/Timestamp.tsx::Timestamp",
} as const;

function liveSession(lastSeen = Date.now() - 5_000): FakeSession {
  return {
    capabilities: ["aside", "btw"],
    dir: LIVE_DIR,
    host: LIVE_HOST,
    last_seen: lastSeen,
    machine_id: LIVE_HOST,
    roles: [],
    session_id: LIVE_ID,
    title: LIVE_TITLE,
  };
}

function rowSession(sessionId: string, title: string): FakeSession {
  return {
    ...listedSession(sessionId, title),
    dir: LEAD_DIR,
    host: LEAD_HOST,
    machine_id: LEAD_HOST,
    roles: [],
  };
}

function turnFrame(seq: number, model?: string): Frame {
  return {
    kind: "message",
    message: {
      at: 2_000,
      id: "a2000",
      ...(model === undefined ? {} : { model }),
      parts: [{ text: TURN_TEXT, type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq,
    v: 1,
  };
}

/** A session that reports its model and thinking level, before the commands that follow it. */
const SETTINGS_FRAME: Frame = {
  kind: "settings",
  model: MODEL,
  models: [MODEL],
  reported: true,
  seq: 1,
  thinking: { level: "high", levels: ["high"] },
  v: 1,
};

/** The built-ins named here are the ones Dispatch may run, which is what offers each picker. */
function commandsFrame(names: readonly string[]): Frame {
  return {
    commands: names.map((name) => ({
      description: `The session's ${name} command`,
      name,
      source: "builtin",
    })),
    kind: "commands",
    seq: 2,
    v: 1,
  };
}

function tabSurface(
  page: Page,
  trigger: Locator,
  words: string,
  owner = trigger
): TooltipCaseSurface {
  return {
    trigger,
    focusTarget: owner,
    words,
    reachByKeyboard: () => tabTo(page, owner, `Tooltip ${words}`),
  };
}

/** The live view of the one live session, once its agent row and any replayed turn are drawn. */
async function openLive(page: Page, frames: readonly Frame[] = []): Promise<Locator> {
  await setLiveSessions([liveSession()]);
  if (frames.length > 0) {
    await publishAgentStreamFrame(LIVE_ID, { frames, session_id: LIVE_ID, v: 1 }, "replay");
  }
  await page.goto(`/agents/${LIVE_ID}/live`);
  const view = frontLiveView(page);
  await expect(view.getByTestId("agent-footer-machine")).toHaveText(LIVE_HOST);
  if (frames.some((frame) => frame.kind === "message")) {
    await expect(view.getByTestId("agent-thread")).toContainText(TURN_TEXT);
  }
  return view;
}

async function contextRing(page: Page): Promise<TooltipCaseSurface> {
  const view = await openLive(page, [
    turnFrame(1),
    { contextWindow: 200_000, kind: "context", seq: 2, tokens: 68_000, v: 1 },
  ]);
  const ring = view.getByTestId("agent-context-ring");
  await expect(ring).toContainText("34%");
  return tabSurface(page, ring, "68,000 of 200,000 tokens");
}

async function presence(page: Page): Promise<TooltipCaseSurface> {
  const view = await openLive(page, [turnFrame(1)]);
  const trigger = view.getByTestId("agent-view-presence");
  await expect(trigger).toContainText("Live");
  return tabSurface(page, trigger, "Connection to the session's conversation: Live");
}

async function footerMachine(page: Page): Promise<TooltipCaseSurface> {
  const view = await openLive(page);
  const trigger = view.getByTestId("agent-footer-machine");
  return tabSurface(page, trigger, `The machine this session runs on: ${LIVE_HOST}`);
}

async function assistantModel(page: Page): Promise<TooltipCaseSurface> {
  const view = await openLive(page, [turnFrame(1, MODEL)]);
  const trigger = view.getByTestId("agent-message-assistant").getByTestId("agent-message-model");
  await expect(trigger).toHaveText(MODEL);
  return tabSurface(page, trigger, MODEL);
}

async function composerHint(page: Page): Promise<TooltipCaseSurface> {
  const view = await openLive(page, [turnFrame(1)]);
  const field = view.locator("textarea[data-agent-message]");
  await expect(field).toHaveValue("");
  await expect(field).toHaveAttribute(
    "aria-label",
    /^Delivered as .+ — Message Tooltip live, \/ for (?:send modes|commands)…$/u
  );
  const words = await field.getAttribute("aria-label");
  if (words === null) throw new Error("The live message box has no hint");
  return tabSurface(page, field, words);
}

async function attachFile(page: Page): Promise<TooltipCaseSurface> {
  const view = await openLive(page);
  const trigger = view.getByRole("button", { exact: true, name: "Attach file" });
  return tabSurface(page, trigger, "Attach file");
}

async function phoneKeyboard(page: Page): Promise<TooltipCaseSurface> {
  await page.setViewportSize({ width: 390, height: 844 });
  const view = await openLive(page);
  const field = view.locator("textarea[data-agent-message]");
  await tabTo(page, field, "Phone message box");
  await page.keyboard.type("Status of the mirror?");
  await expect(view.getByRole("button", { exact: true, name: "Hide keyboard" })).toBeVisible();
  // Leaving the box with a draft in it keeps the control, now naming the keyboard's return.
  await page.keyboard.press("Tab");
  const attach = view.getByRole("button", { exact: true, name: "Attach file" });
  await expect(attach).toBeFocused();
  // Attach file's own tooltip opened on that focus; the pointer's reading starts with none open.
  await page.keyboard.press("Escape");
  await expect(page.getByRole("tooltip")).toHaveCount(0);
  const show = view.getByRole("button", { exact: true, name: "Show keyboard" });
  await expect(show).toBeVisible();
  return tabSurface(page, show, "Show keyboard");
}

async function messageBoxHelp(page: Page): Promise<TooltipCaseSurface> {
  const view = await openLive(page);
  return tabSurface(page, view.getByTestId("agent-help"), "What the message box does");
}

async function sessionPicker(page: Page, site: "model" | "thinking"): Promise<TooltipCaseSurface> {
  const view = await openLive(page, [SETTINGS_FRAME, commandsFrame(["model", "effort"])]);
  const trigger = view.getByTestId(
    site === "model" ? "agent-model-picker" : "agent-thinking-picker"
  );
  await expect(trigger).toBeVisible();
  return tabSurface(page, trigger, site === "model" ? MODEL : "high");
}

async function thinkingPill(page: Page): Promise<TooltipCaseSurface> {
  // No runnable `effort` built-in: the level is the pill the session switches only at its terminal.
  const view = await openLive(page, [SETTINGS_FRAME, commandsFrame(["model"])]);
  const trigger = view.locator('span[data-testid="agent-session-thinking"]');
  await expect(trigger).toHaveText("high");
  return tabSurface(page, trigger, "Thinking level");
}

/** Two opened sessions, the first in the one pane and the second asleep in the column, with the
 *  column's row order as the page drew it. */
async function openTwoAgents(page: Page) {
  const [first, second] = await seedWorkspaceAgents(2);
  const left = pane(page, "left");
  await page.goto(liveAddress(second));
  await expectPane(left, second);
  await page.goto(liveAddress(first));
  await expectPane(left, first);
  const rows = openRows(openColumn(page));
  await expect(rows).toHaveCount(2);
  const order = await rows.evaluateAll((nodes) =>
    nodes.map((node) => node.getAttribute("data-open-agent") ?? "")
  );
  return { first, second, order };
}

/** The column's own `j` from a focus outside it: the first press takes the first row, and each
 *  next one the row below. */
async function openRowByKeys(page: Page, order: readonly string[], sessionId: string) {
  const at = order.indexOf(sessionId);
  expect(at, `${sessionId} is an open row`).toBeGreaterThanOrEqual(0);
  for (let step = 0; step <= at; step++) await page.keyboard.press("j");
  await expect(openColumn(page).locator(`[data-open-agent="${sessionId}"]`)).toBeFocused();
}

async function paneOpenNextUnavailable(page: Page): Promise<TooltipCaseSurface> {
  // Below two panes' room with the sidebar shown, so the next opened agent has nowhere to go.
  await page.setViewportSize({ width: 1280, height: 800 });
  const { first, second } = await openTwoAgents(page);
  const left = pane(page, "left");
  const name = "Open next agent to the side";
  const wrapper = left.getByRole("group", { exact: true, name });
  const button = left.getByRole("button", { exact: true, name });
  const words = "The window is too narrow for two views.";
  await expect(button).toBeDisabled();
  await expect(button).toHaveAccessibleDescription(words);
  const unchanged = async (address: string) => {
    await expect(page).toHaveURL(address);
    await expect(pane(page, "right")).toHaveCount(0);
    await expect(button).toBeDisabled();
  };
  return {
    trigger: wrapper,
    focusTarget: wrapper,
    words,
    reachByKeyboard: async () => {
      await tabTo(page, wrapper, "Unavailable Open next agent to the side");
      // Neither key activates the disabled button, and `l` has no right pane to focus.
      for (const key of ["Enter", "Space", "l"]) {
        await page.keyboard.press(key);
        await expect(wrapper).toBeFocused();
        await unchanged(liveAddress(first));
      }
      await page.keyboard.press("h");
      await expect(left).toBeFocused();
      await unchanged(liveAddress(first));
      await tabTo(page, wrapper, "Unavailable Open next agent to the side, after h");
      await page.keyboard.press("w");
      await expectPane(left, second);
      await expect(left).toBeFocused();
      await unchanged(liveAddress(second));
      await tabTo(page, wrapper, "Unavailable Open next agent to the side, after w");
    },
  };
}

async function openRowName(page: Page): Promise<TooltipCaseSurface> {
  const [agent] = await seedWorkspaceAgents(1);
  await page.goto(liveAddress(agent));
  const row = openRow(openColumn(page), agent);
  const trigger = row.locator(`[data-agent-name="${agent.id}"]`).locator("..");
  const link = agentLink(row, agent);
  await expect(link).toBeVisible();
  return tabSurface(page, trigger, agent.name, link);
}

async function openRowUntitledName(page: Page): Promise<TooltipCaseSurface> {
  await setLiveSessions([
    {
      ...listedSession(UNTITLED_ID, ""),
      dir: "/workspaces/untitled",
      machine_id: "untitled-host",
      roles: [],
    },
  ]);
  await page.goto(`/agents/${UNTITLED_ID}/live`);
  const column = openColumn(page);
  const name = column.locator(
    `[data-open-agent="${UNTITLED_ID}"] [data-agent-name="${UNTITLED_ID}"]`
  );
  const trigger = name.locator("..");
  await expect(name).toHaveAttribute("data-agent-fallback", "");
  // At the column's default width the short name fills its span, so a pointer at the span's
  // centre would rest on the nested full-id trigger, which keeps the outer tooltip shut.
  const resizer = column.getByRole("separator", { exact: true, name: "Resize open agents" });
  await expect(resizer).toHaveAttribute("aria-valuenow", "240");
  await tabTo(page, resizer, "Open agents resizer");
  for (let width = 264; width <= 480; width += 24) {
    await page.keyboard.press("ArrowLeft");
    await expect(resizer).toHaveAttribute("aria-valuenow", String(width));
  }
  const [outer, inner] = await Promise.all([trigger.boundingBox(), name.boundingBox()]);
  if (outer === null || inner === null) {
    throw new Error("The untitled open row's name is not drawn");
  }
  expect(
    inner.x + inner.width,
    "the pointer's centre rests on the short name's own span, outside the full-id trigger"
  ).toBeLessThan(outer.x + outer.width / 2);
  return tabSurface(page, trigger, `session:${UNTITLED_ID.slice(0, 8)}…`);
}

async function openRowUnread(page: Page): Promise<TooltipCaseSurface> {
  const { second, order } = await openTwoAgents(page);
  // The second session is asleep, so no view in front reads the reply.
  await seedUnreadReply(second.id);
  const row = openRow(openColumn(page), second);
  const badge = row.getByRole("img", { exact: true, name: "New reply 1" });
  await expect(badge).toHaveText("1");
  return {
    trigger: badge,
    focusTarget: row,
    words: "New reply 1",
    reachByKeyboard: () => openRowByKeys(page, order, second.id),
  };
}

async function openRowSideUnavailable(page: Page): Promise<TooltipCaseSurface> {
  const { first, second, order } = await openTwoAgents(page);
  const column = openColumn(page);
  const left = pane(page, "left");
  const button = openAtSide(column, first);
  const wrapper = openRow(column, first).getByRole("group", {
    exact: true,
    name: `Open ${first.name} to the side`,
  });
  const words = "Open a second pane first.";
  await expect(button).toBeDisabled();
  await expect(button).toHaveAccessibleDescription(words);
  // An enabled Open to the side takes no stop of the wrapper's.
  await expect(openAtSide(column, second)).toBeEnabled();
  await expect(openRow(column, second).getByRole("group")).toHaveCount(0);
  const rowAt = (index: number) =>
    column.locator(
      `[data-open-agent="${order[Math.max(0, Math.min(order.length - 1, index))] ?? ""}"]`
    );
  const unchanged = async () => {
    await expect(page).toHaveURL(liveAddress(first));
    await expect(pane(page, "right")).toHaveCount(0);
    await expect(button).toBeDisabled();
  };
  const toWrapper = async () => {
    await openRowByKeys(page, order, first.id);
    await tabTo(page, wrapper, `Unavailable Open ${first.name} to the side`);
  };
  return {
    trigger: wrapper,
    focusTarget: wrapper,
    words,
    reachByKeyboard: async () => {
      await toWrapper();
      // Space activates nothing, and `s` keeps its own rule: no side for this row.
      for (const key of ["Space", "s"]) {
        await page.keyboard.press(key);
        await expect(wrapper).toBeFocused();
        await unchanged();
      }
      // The row's own open, from a focus on no control of the row: its pane takes the focus.
      for (const key of ["Enter", "o"]) {
        await page.keyboard.press(key);
        await expect(left).toBeFocused();
        await unchanged();
        await toWrapper();
      }
      const at = order.indexOf(first.id);
      await page.keyboard.press("k");
      await expect(rowAt(at - 1)).toBeFocused();
      await page.keyboard.press("j");
      await expect(rowAt(Math.max(0, at - 1) + 1)).toBeFocused();
      await page.keyboard.press("h");
      await expect(left).toBeFocused();
      await toWrapper();
    },
  };
}

async function liveReferenceSessionId(page: Page): Promise<TooltipCaseSurface> {
  const now = Date.now();
  const lastSeen = now - 5_000;
  const seen = new Date(lastSeen).toISOString();
  await page.clock.setFixedTime(now);
  await setLiveSessions([liveSession(lastSeen)]);
  await page.goto(`/agents/${LIVE_ID}/live`);
  const field = frontLiveView(page).locator("textarea[data-agent-message]");
  await expect(field).toBeVisible();
  const unchangedFocusDescription = await field.getAttribute("aria-describedby");
  await tabTo(page, field, "Live reference field");
  const text = `@${LIVE_TITLE}`;
  await page.keyboard.type(text);
  const list = refPicker(page);
  const option = list.getByRole("option", { selected: true });
  await expect(option).toHaveCount(1);
  await expect(option).toHaveAttribute("data-ref-kind", "agent");
  const activeId = await option.getAttribute("id");
  if (activeId === null) throw new Error("Current live reference option has no id");
  await expect(field).toHaveAttribute("aria-activedescendant", activeId);
  const detail = option.locator(":scope > span.flex > span").nth(1);
  const marker = option
    .locator(`[data-agent-name="${LIVE_ID}"]`)
    .locator(':scope > span[role="img"]');
  const time = detail.locator("time[datetime]");
  await expect(time).toHaveAttribute("datetime", seen);
  const instant = await page.evaluate((at) => new Date(at).toLocaleString(), seen);
  const contributors: TooltipCaseContributor[] = [
    { id: refCaller.row, trigger: option, words: LIVE_ID },
    { id: refCaller.state, trigger: marker, words: "Running · seen just now" },
    { id: refCaller.detail, trigger: detail, words: `${LIVE_DIR} · just now` },
    { id: refCaller.time, trigger: time, words: instant },
  ];
  const reopen = async () => {
    await page.keyboard.press("ControlOrMeta+A");
    await page.keyboard.press("Backspace");
    await page.keyboard.type(text);
    await expect(option).toHaveAttribute("id", activeId);
    await expect(field).toHaveAttribute("aria-activedescendant", activeId);
  };
  return {
    trigger: option,
    focusTarget: field,
    descriptionOwner: option,
    unchangedFocusDescription,
    words: LIVE_ID,
    keyboardContributors: contributors,
    leaveHover: async () => {
      await page.keyboard.press("Escape");
      await expect(list).toHaveCount(0);
      await expect(field).toBeFocused();
      await expect
        .poll(() => field.getAttribute("aria-describedby"))
        .toBe(unchangedFocusDescription);
    },
    reachByKeyboard: async () => {
      await expect(field).toBeFocused();
      await reopen();
      await page.keyboard.press("ArrowDown");
      await expect(field).toBeFocused();
      await expect(field).toHaveAttribute("aria-activedescendant", activeId);
      await page.keyboard.press("ArrowUp");
      await expect(field).toHaveAttribute("aria-activedescendant", activeId);
      await page.keyboard.press("Escape");
      await expect(list).toHaveCount(0);
      await expect(field).toBeFocused();
      for (const pick of ["Enter", "Tab"]) {
        await reopen();
        await page.keyboard.press(pick);
        await expect(list).toHaveCount(0);
        await expect(field).toBeFocused();
        await expect(field).toHaveValue(new RegExp(`dispatch://agent/${LIVE_ID}`, "u"));
      }
      await reopen();
      await expect
        .poll(() => field.getAttribute("aria-describedby"))
        .toBe(unchangedFocusDescription);
    },
  };
}

/** The Agents page's own route into its one row: `j` from the page takes the row, and Tab walks
 *  the row's controls to `target`. */
async function agentsRowKeys(page: Page, target: Locator, label: string): Promise<void> {
  await page.keyboard.press("j");
  await expect(agentRow(page, LEAD_ID)).toBeFocused();
  await tabTo(page, target, label);
}

async function agentRowCase(
  page: Page,
  site: "name" | "machine" | "unread"
): Promise<TooltipCaseSurface> {
  await setLiveSessions([rowSession(LEAD_ID, LEAD_TITLE)]);
  if (site === "unread") await seedUnreadReply(LEAD_ID);
  await openAgents(page);
  const row = agentRow(page, LEAD_ID);
  await expect(row).toBeVisible();
  let trigger: Locator;
  let owner: Locator;
  let words: string;
  if (site === "name") {
    trigger = row.locator("[data-agent-toggle]");
    owner = trigger;
    words = LEAD_TITLE;
  } else if (site === "machine") {
    trigger = row.locator("[data-agent-dir]");
    owner = row.locator(`[data-agent-machine="${LEAD_HOST}"]`);
    words = `${LEAD_HOST} · ${LEAD_DIR}`;
  } else {
    trigger = row.getByRole("button", { exact: true, name: `New reply 1 from ${LEAD_TITLE}` });
    owner = trigger;
    words = `Replies from ${LEAD_TITLE} you have not read`;
  }
  return {
    trigger,
    focusTarget: owner,
    words,
    reachByKeyboard: () => agentsRowKeys(page, owner, `Agents row ${site}`),
  };
}

async function tooltipIssue() {
  await createProject({ key: "TAGT", name: "Tooltip agents" });
  return createIssue({
    force: true,
    project: "TAGT",
    title: "The ledger the agents keep",
    spec: ":::requirement{#tooltip-anchor}\nKeep every agent's tooltip facts reachable.\n:::\n",
  });
}

async function askCount(page: Page, site: "needs-you" | "waiting"): Promise<TooltipCaseSurface> {
  await setLiveSessions([rowSession(LEAD_ID, LEAD_TITLE)]);
  const issue = await tooltipIssue();
  await createAsk(issue.key, { question: "Which mirror holds the ledger?" }, leadAuthor);
  // The reader has answered the second question, so its next move is the session's.
  const answered = await createAsk(
    issue.key,
    { question: "Which ledger comes first?" },
    leadAuthor
  );
  await createComment(issue.key, { ask_id: answered.id, body: "The first ledger." });
  await openAgents(page);
  const link = agentRow(page, LEAD_ID).getByRole("link", {
    exact: true,
    name: site === "needs-you" ? "Needs you 1" : "Waiting on agent 1",
  });
  await expect(link).toBeVisible();
  const words =
    site === "needs-you"
      ? `Open asks from ${LEAD_TITLE} waiting on your answer`
      : `Open asks from ${LEAD_TITLE} whose next move is ${LEAD_TITLE}'s`;
  return {
    trigger: link,
    focusTarget: link,
    words,
    reachByKeyboard: () => agentsRowKeys(page, link, `Agents ${site} count`),
  };
}

async function agentsBroadcast(page: Page): Promise<TooltipCaseSurface> {
  await setLiveSessions([rowSession(LEAD_ID, LEAD_TITLE)]);
  await openAgents(page);
  const row = agentRow(page, LEAD_ID);
  await expect(row).toBeVisible();
  await page.keyboard.press("j");
  await expect(row).toBeFocused();
  await page.keyboard.press("x");
  const heading = page
    .getByRole("region", { exact: true, name: "Broadcast" })
    .getByRole("heading", { level: 2 });
  const words = "Broadcast to 1 of 1 selected";
  await expect(heading).toHaveText(words);
  await expect(row).toBeFocused();
  return tabSurface(page, heading, words);
}

async function composeBroadcast(page: Page, host: "inbox" | "issue"): Promise<TooltipCaseSurface> {
  await setLiveSessions([rowSession(LEAD_ID, LEAD_TITLE), rowSession(PEER_ID, PEER_TITLE)]);
  if (host === "inbox") {
    await page.goto("/");
    await controlRow(page).getByRole("button", { exact: true, name: "New message" }).click();
  } else {
    const issue = await tooltipIssue();
    await gotoIssue(page, `/issues/${issue.key}/conversation?issue_page=new`);
    await expectOpeningLanded(page);
    // The shell's drawer, over the outline page whose own content draws no tooltip.
    await page.keyboard.press("i");
    const inbox = drawer(page);
    await expect(inbox).toBeVisible();
    await controlRow(inbox).getByRole("button", { exact: true, name: "New message" }).click();
  }
  const dialog = page.getByRole("dialog", { name: "New message" });
  await expect(dialog).toBeVisible();
  await dialog.getByRole("button", { name: /^Recipients/u }).click();
  const recipients = page.getByRole("listbox", { name: "Recipients options" });
  for (const title of [LEAD_TITLE, PEER_TITLE]) {
    const option = recipients.getByRole("option", { exact: true, name: title });
    await expect(option).toBeVisible({ timeout: 30_000 });
    await option.click();
  }
  await page.keyboard.press("Escape");
  await expect(recipients).toHaveCount(0);
  await expect(dialog).toBeVisible();
  const heading = dialog
    .getByRole("region", { exact: true, name: "Broadcast" })
    .getByRole("heading", { level: 2 });
  const words = "Broadcast to 2 of 2 selected";
  await expect(heading).toHaveText(words);
  return tabSurface(page, heading, words);
}

async function pinnedUnread(page: Page, host: "inbox" | "issue"): Promise<TooltipCaseSurface> {
  await setLiveSessions([rowSession(LEAD_ID, LEAD_TITLE)]);
  await putAgentState(LEAD_ID, { pinned: true });
  await seedUnreadReply(LEAD_ID);
  await holdReadMarks(page);
  if (host === "inbox") {
    await page.goto("/");
  } else {
    const issue = await tooltipIssue();
    await gotoIssue(page, `/issues/${issue.key}/conversation?issue_page=new`);
    await expectOpeningLanded(page);
    // The rail precedes the outline; forward Tab cycles through the tree's document-entry binding.
    const opener = page
      .getByTestId("icon-rail")
      .getByRole("button", { exact: true, name: "Open navigation" });
    await tabTo(page, opener, "Outline navigation opener", "Shift+Tab");
    await page.keyboard.press("Enter");
    await expect(page.getByRole("dialog", { name: "Navigation" })).toBeVisible();
  }
  const badge = railAgentRow(page, LEAD_ID).locator(':scope > span[role="img"]');
  await expect(badge).toHaveAccessibleName("New reply 1");
  return tabSurface(page, badge, "New reply 1");
}

export const tooltipSeeds: Readonly<Record<string, TooltipCaseSeed>> = {
  "agent-live-context-ring": contextRing,
  "agent-live-presence": presence,
  "agent-live-footer-machine": footerMachine,
  "agent-live-assistant-model": assistantModel,
  "agent-live-composer-hint": composerHint,
  "agent-live-attach-file": attachFile,
  "agent-live-phone-keyboard": phoneKeyboard,
  "agent-live-message-box-help": messageBoxHelp,
  "agent-live-pane-open-next-unavailable": paneOpenNextUnavailable,
  "agent-live-open-row-name": openRowName,
  "agent-live-open-row-untitled-name": openRowUntitledName,
  "agent-live-open-row-unread": openRowUnread,
  "agent-live-open-row-side-unavailable": openRowSideUnavailable,
  "agent-live-picker-session-id": liveReferenceSessionId,
  "agent-live-model-picker": (page) => sessionPicker(page, "model"),
  "agent-live-thinking-picker": (page) => sessionPicker(page, "thinking"),
  "agent-live-thinking-pill": thinkingPill,
  "agents-needs-you-count": (page) => askCount(page, "needs-you"),
  "agents-waiting-on-agent-count": (page) => askCount(page, "waiting"),
  "agents-row-name": (page) => agentRowCase(page, "name"),
  "agents-row-machine": (page) => agentRowCase(page, "machine"),
  "agents-row-unread": (page) => agentRowCase(page, "unread"),
  "agents-broadcast-heading": agentsBroadcast,
  "inbox-compose-broadcast-heading": (page) => composeBroadcast(page, "inbox"),
  "issue-shell-compose-broadcast-heading": (page) => composeBroadcast(page, "issue"),
  "inbox-shell-pinned-unread": (page) => pinnedUnread(page, "inbox"),
  "issue-shell-pinned-unread": (page) => pinnedUnread(page, "issue"),
};
