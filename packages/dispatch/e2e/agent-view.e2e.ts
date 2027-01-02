/** @stack real every row replays or streams session frames over the live relay */
import { AGENT_STREAM_LIMITS, capAgentStreamText } from "@legion/contracts";
import { DELIVERY_ACCEPT_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";

import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { AGENT_REGISTRY_POLL_MS } from "../web/src/features/refs/agent-registry";
import {
  agentRow,
  type FakeSession,
  getSentMessages,
  openAgents,
  pollAgentListEvery,
  setListsState,
  setLiveSessions,
  setSessionLastSeen,
  setSessionState,
  setSessionStopped,
  spendPageTime,
  spendPageTimeUntil,
} from "./agents";
import {
  acceptAgentDelivery,
  createAgentMessage,
  createComment,
  createIssue,
  createMessage,
  createProject,
  disconnectLiveSockets,
  getAgentStates,
  getMessage,
  listAgentMessages,
  publishAgentStreamFrame,
  rebuildThroughResubscribe,
  replyToMessageDelivery,
  reportHeldMessages,
  setAgentStreamResponder,
} from "./api";
import { pickFromList } from "./filters";
import { nextFrames } from "./frames";
import { inboxPane, selectRow } from "./inbox-pane";
import { agentRowId, asSession, newestDeliveryOf, seedAgentThread } from "./inbox-threads";
import { expectConsecutiveLinksClear, expectUncovered } from "./layout";
import { connect, isLiveSocketUrl, watchLiveSockets } from "./live-socket-watch";
import { FRONT_LIVE_VIEW, frontLiveView } from "./live-views";
import { selectMention } from "./mention";
import { keyboardFollowsFocus, PHONE_KEYBOARD } from "./phone-keyboard";
import { conversationTurn } from "./reference-surfaces";
import {
  expectBoxIsNamedStop,
  expectNoUnnamedScrollStop,
  expectRunsPast,
  walkTabStops,
} from "./scroll-box-stops";
import {
  dropPicture,
  holdPosts,
  MESSAGE_REFUSED,
  navigateInApp,
  pastePicture,
  refusePosts,
} from "./sends";
import { expect, type Locator, type Page, type TestInfo, test } from "./test";
import { asUser } from "./users";

const planner: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/planner",
  last_seen: Date.now() - 5_000,
  machine_id: "planner-host",
  roles: [],
  session_id: "01a0e090-4848-7473-acc5-fc96e6a646d3",
  title: "Planner",
};

const TOOL_CALL_ID = "call-1";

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
    {
      kind: "message",
      message: {
        at: 2_000,
        id: "a2000",
        parts: [
          { text: "Checking the notes.", type: "text" },
          {
            argsText: '{\n  "path": "CHANGELOG.md"\n}',
            toolCallId: TOOL_CALL_ID,
            toolName: "read",
            type: "tool-call",
          },
        ],
        role: "assistant",
        streaming: false,
      },
      seq: 2,
      v: 1,
    },
    {
      kind: "tool-result",
      result: {
        at: 2_500,
        isError: false,
        output: "## Unreleased\n- the relay",
        toolCallId: TOOL_CALL_ID,
        toolName: "read",
      },
      seq: 3,
      v: 1,
    },
  ],
  session_id: planner.session_id,
  v: 1,
};

function assistantFrame(
  seq: number,
  text: string,
  streaming: boolean,
  model?: string
): Record<string, unknown> {
  return {
    kind: "message",
    message: {
      at: 3_000,
      id: "a3000",
      parts: [{ text, type: "text" }],
      role: "assistant",
      streaming,
      ...(model === undefined ? {} : { model }),
    },
    seq,
    v: 1,
  };
}

function liveTurn(
  index: number,
  seq: number,
  text: string,
  streaming: boolean
): Record<string, unknown> {
  return {
    kind: "message",
    message: {
      at: 100_000 + index,
      id: `n${index}`,
      parts: [{ text, type: "text" }],
      role: "assistant",
      streaming,
    },
    seq,
    v: 1,
  };
}

function longReplay(sessionID: string): Record<string, unknown> {
  const frames = Array.from({ length: 40 }, (_, index) => ({
    kind: "message",
    message: {
      at: 1_000 + index * 1_000,
      id: `m${index}`,
      parts: [
        {
          text: `Turn ${index}: ${"the relay carries this turn to the viewer. ".repeat(4)}`,
          type: "text",
        },
      ],
      role: index % 2 === 0 ? "user" : "assistant",
      streaming: false,
    },
    seq: index + 1,
    v: 1,
  }));
  return { frames, session_id: sessionID, v: 1 };
}

const FOLD_FRAMES = replay.frames.map((frame, index) =>
  "message" in frame ? { ...frame, message: { ...frame.message, at: 20_400 + index * 100 } } : frame
);

function rebuiltReplay(
  sessionID: string,
  from: number,
  extra: readonly Record<string, unknown>[] = []
): Record<string, unknown> {
  const { frames } = longReplay(sessionID) as { frames: Record<string, unknown>[] };
  return { frames: [...frames.slice(from), ...extra], session_id: sessionID, v: 1 };
}

interface LiveViewLayout {
  documentHeight: number;
  viewportHeight: number;
  visualTop: number;
  visualBottom: number;
  headerTop: number;
  headerBottom: number;
  composerTop: number;
  composerBottom: number;
  footerTop: number;
  footerBottom: number;
  newestTop: number;
  newestBottom: number;
  threadTop: number;
  threadScrollTop: number;
  mainBottom: number;
  mainPaddingBottom: number;
  threadScrollHeight: number;
  threadClientHeight: number;
  viewTop: number;
  viewBottom: number;
}

function liveViewLayout(page: Page): Promise<LiveViewLayout> {
  return page.evaluate((front) => {
    const view = document.querySelector<HTMLElement>(front);
    if (view === null) throw new Error("no live view in front");
    const byTestId = (testId: string, root: ParentNode = view) => {
      const element = root.querySelector<HTMLElement>(`[data-testid="${testId}"]`);
      if (element === null) throw new Error(`no ${testId}`);
      return element;
    };
    const main = byTestId("main-content", document);
    const thread = byTestId("agent-thread");
    const conversation = byTestId("agent-conversation").getBoundingClientRect();
    const composer = byTestId("agent-composer").getBoundingClientRect();
    const footer = byTestId("agent-composer-footer").getBoundingClientRect();
    const header = byTestId("agent-view-header").getBoundingClientRect();
    const turns = thread.querySelectorAll('[data-testid^="agent-message-"]');
    const newest = turns[turns.length - 1]?.getBoundingClientRect();
    if (newest === undefined) throw new Error("no turns");
    const viewport = window.visualViewport;
    if (viewport === null) throw new Error("no visualViewport");
    return {
      composerBottom: composer.bottom,
      composerTop: composer.top,
      documentHeight: document.documentElement.scrollHeight,
      footerBottom: footer.bottom,
      footerTop: footer.top,
      headerBottom: header.bottom,
      headerTop: header.top,
      mainBottom: main.getBoundingClientRect().bottom,
      mainPaddingBottom: Number.parseFloat(getComputedStyle(main).paddingBottom),
      newestBottom: newest.bottom,
      newestTop: newest.top,
      threadClientHeight: thread.clientHeight,
      threadScrollHeight: thread.scrollHeight,
      threadScrollTop: thread.scrollTop,
      threadTop: thread.getBoundingClientRect().top,
      viewBottom: conversation.bottom,
      viewTop: conversation.top,
      viewportHeight: window.innerHeight,
      visualBottom: viewport.offsetTop + viewport.height,
      visualTop: viewport.offsetTop,
    };
  }, FRONT_LIVE_VIEW);
}

async function expectViewportBound(page: Page): Promise<void> {
  await page.evaluate(() => window.scrollTo(0, 100_000));
  const layout = await liveViewLayout(page);
  expect(layout.documentHeight).toBeLessThanOrEqual(layout.viewportHeight + 1);
  expect(await page.evaluate(() => window.scrollY)).toBe(0);
  expect(layout.viewBottom).toBe(layout.visualBottom - layout.mainPaddingBottom);
  expect(layout.composerBottom).toBeLessThanOrEqual(layout.footerTop);
  await expect(page.getByRole("link", { name: "← Agents" })).toBeInViewport({ ratio: 1 });
  await expect(frontLiveView(page).getByTestId("agent-composer")).toBeInViewport({ ratio: 1 });
  await expect(frontLiveView(page).getByTestId("agent-composer-footer")).toBeInViewport({
    ratio: 1,
  });
  expect(layout.threadScrollHeight).toBeGreaterThan(layout.threadClientHeight);
  await frontLiveView(page)
    .getByTestId("agent-thread")
    .evaluate((thread) => thread.scrollTo(0, 0));
  await expect(page.getByText("Turn 0:")).toBeInViewport();
  expect((await liveViewLayout(page)).composerBottom).toBe(layout.composerBottom);
}

async function scrollThreadTo(page: Page, top: number | "bottom"): Promise<void> {
  await frontLiveView(page)
    .getByTestId("agent-thread")
    .evaluate(
      (thread, target) =>
        new Promise<void>((resolve) => {
          const to = target === "bottom" ? thread.scrollHeight - thread.clientHeight : target;
          if (Math.abs(thread.scrollTop - to) < 1) {
            resolve();
            return;
          }
          thread.addEventListener("scroll", () => resolve(), { once: true });
          thread.scrollTo(0, to);
        }),
      top
    );
}

function mainCap(page: Page): Promise<{ capped: boolean; fitsOwnHeight: boolean }> {
  return page.getByTestId("main-content").evaluate((main) => {
    const cap = Number.parseFloat(getComputedStyle(main).maxHeight);
    const capped = !Number.isNaN(cap);
    return {
      capped,
      fitsOwnHeight: capped && Math.abs(cap - main.getBoundingClientRect().height) < 0.5,
    };
  });
}

function topmostTurn(page: Page): Promise<{ id: string; top: number }> {
  return page.evaluate((front) => {
    const thread = document.querySelector<HTMLElement>(`${front} [data-testid="agent-thread"]`);
    if (thread === null) throw new Error("no agent-thread");
    const edge = thread.getBoundingClientRect().top;
    for (const turn of thread.querySelectorAll<HTMLElement>("[data-message-id]")) {
      const box = turn.getBoundingClientRect();
      if (box.bottom > edge && box.top < edge + thread.clientHeight) {
        return { id: turn.getAttribute("data-message-id") ?? "", top: box.top - edge };
      }
    }
    throw new Error("no turn in view");
  }, FRONT_LIVE_VIEW);
}

async function expectNewestTurnAboveComposer(page: Page): Promise<void> {
  await expect
    .poll(async () => {
      const layout = await liveViewLayout(page);
      return layout.newestBottom <= layout.composerTop && layout.newestBottom > layout.threadTop;
    })
    .toBe(true);
}

const KEYBOARD_LEAVES = 664 - PHONE_KEYBOARD;

async function raiseKeyboard(page: Page, height: number, offsetTop = 0): Promise<void> {
  await keyboardFollowsFocus(page, height, offsetTop);
  const sameTask = await frontLiveView(page)
    .getByTestId("agent-composer")
    .locator("textarea")
    .evaluate((box, front) => {
      const main = document.querySelector<HTMLElement>('[data-testid="main-content"]');
      const view = document.querySelector<HTMLElement>(
        `${front} [data-testid="agent-conversation"]`
      );
      if (main === null || view === null) throw new Error("no main or live view");
      box.focus();
      const viewport = window.visualViewport;
      if (viewport === null) throw new Error("no visualViewport");
      const drawn = view.getBoundingClientRect();
      return {
        expected: viewport.offsetTop + viewport.height - main.getBoundingClientRect().top,
        maxHeight: getComputedStyle(main).maxHeight,
        view: { bottom: drawn.bottom, top: drawn.top },
      };
    }, FRONT_LIVE_VIEW);
  expect(Number.parseFloat(sameTask.maxHeight)).toBeCloseTo(sameTask.expected, 1);
  expect(sameTask.view).toEqual({ bottom: offsetTop + height, top: offsetTop });
  const layout = await liveViewLayout(page);
  expect(layout.visualBottom).toBe(offsetTop + height);
  expect(layout.composerBottom).toBeLessThanOrEqual(layout.visualBottom);
}

async function lowerKeyboard(page: Page): Promise<void> {
  await frontLiveView(page).getByTestId("agent-composer").locator("textarea").blur();
  await expectKeyboardDown(page);
}

async function expectKeyboardDown(page: Page): Promise<void> {
  await expect
    .poll(async () => {
      const layout = await liveViewLayout(page);
      return layout.viewportHeight - layout.mainPaddingBottom - layout.viewBottom;
    })
    .toBe(0);
}

async function expectNewestTurnWholeOnScreen(page: Page): Promise<void> {
  await expect(async () => {
    const layout = await liveViewLayout(page);
    expect(
      layout.headerTop,
      "the header's top edge, against the screen's top"
    ).toBeGreaterThanOrEqual(layout.visualTop);
    expect(
      layout.composerBottom,
      "the composer's bottom edge, against the keyboard's top"
    ).toBeLessThanOrEqual(layout.visualBottom);
    expect(
      layout.newestTop,
      "the newest turn's top edge, against the top of the thread on screen"
    ).toBeGreaterThanOrEqual(Math.max(layout.threadTop, layout.visualTop));
    expect(
      layout.newestBottom,
      "the newest turn's bottom edge, against the composer's top"
    ).toBeLessThanOrEqual(layout.composerTop);
  }).toPass({ timeout: 5_000 });
}

async function attachScreen(page: Page, testInfo: TestInfo, name: string): Promise<void> {
  const layout = await liveViewLayout(page);
  const path = testInfo.outputPath(`${name}.png`);
  await page.screenshot({
    clip: {
      height: layout.visualBottom - layout.visualTop,
      width: page.viewportSize()?.width ?? 0,
      x: 0,
      y: layout.visualTop,
    },
    path,
  });
  await testInfo.attach(name, { contentType: "image/png", path });
  await testInfo.attach(`${name}.json`, {
    body: JSON.stringify(layout, null, 2),
    contentType: "application/json",
  });
}

async function expectReadableWithKeyboardUp(
  page: Page,
  testInfo: TestInfo,
  name: string
): Promise<void> {
  try {
    await expectNewestTurnWholeOnScreen(page);
  } finally {
    await attachScreen(page, testInfo, name);
  }
  const layout = await liveViewLayout(page);
  expect(layout.threadScrollHeight).toBeGreaterThan(layout.threadClientHeight);
  await scrollThreadTo(page, 0);
  const firstTop = await frontLiveView(page)
    .getByText("Turn 0:")
    .evaluate((turn) => turn.getBoundingClientRect().top);
  const scrolled = await liveViewLayout(page);
  expect(firstTop).toBeGreaterThanOrEqual(Math.max(scrolled.threadTop, scrolled.visualTop));
  expect(firstTop).toBeLessThan(scrolled.composerTop);
  await scrollThreadTo(page, "bottom");
  await expectNewestTurnWholeOnScreen(page);
}

test.beforeEach(async () => {
  await setLiveSessions([planner]);
});

test("the conversation view replays what the session held, streams its next turn, and sends as Send, the terminal's Enter, through the existing delivery", async ({
  browser,
}) => {
  await publishAgentStreamFrame(planner.session_id, replay, "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/agents");
    await agentRow(page, planner.session_id)
      .getByRole("link", { name: "Open live conversation with Planner" })
      .click();
    await expect(page).toHaveURL(new RegExp(`/agents/${planner.session_id}/live$`));

    await expect(page.getByTestId("agent-message-user")).toContainText("Read the release notes");
    await expect(page.getByTestId("agent-message-assistant")).toContainText("Checking the notes.");
    const tool = page.getByTestId("agent-tool-call");
    await expect(tool).toContainText("read");
    await expect(page.getByTestId("agent-tool-result")).toHaveCount(0);
    await tool.getByTestId("agent-tool-header").click();
    await expect(page.getByTestId("agent-tool-result")).toContainText("- the relay");

    await publishAgentStreamFrame(planner.session_id, assistantFrame(4, "Ther", true));
    await expect(page.getByTestId("agent-message-assistant").last()).toContainText("Ther");
    await publishAgentStreamFrame(planner.session_id, assistantFrame(5, "There are two.", false));
    await expect(page.getByTestId("agent-message-assistant").last()).toContainText(
      "There are two."
    );
    await publishAgentStreamFrame(planner.session_id, assistantFrame(6, "There are", true));
    await expect(page.getByTestId("agent-message-assistant")).toHaveCount(2);
    await expect(page.getByTestId("agent-message-assistant").last()).toContainText(
      "There are two."
    );

    await expect(page.getByRole("combobox", { name: "Delivery mode" })).toHaveText("Send");
    await page.getByTestId("agent-composer").locator("textarea").fill("try the other branch");
    await expect(page.getByRole("button", { name: "Send" })).toBeEnabled();
    await page.getByRole("button", { name: "Send" }).click();
    await expect
      .poll(async () =>
        (await getSentMessages()).map((sent) => ({
          message: sent.message,
          payload: JSON.parse(String(sent.payload)),
        }))
      )
      .toContainEqual({
        message: "try the other branch",
        payload: expect.objectContaining({ delivery: expect.objectContaining({ mode: "steer" }) }),
      });
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two signed-in contexts each open and replay the same live transcript
test("agent UTC timestamps in prose display in the reader's time zone", async ({ browser }) => {
  const opensAt = "2026-03-08T06:30:00Z";
  const closesAt = "2026-03-08T07:30:00Z";
  const writtenOpen = `${opensAt} (UTC)`;
  const writtenClose = "2026-03-08 07:30:00Z UTC";
  const humanWords = `Keep the schedule at ${opensAt}.`;
  const shortUtc = "07:33:00Z";
  const writtenSchedule = `The window opens at ${writtenOpen} and closes at ${writtenClose}, then checks until ${shortUtc}.`;
  const withoutZone = "The date is 2026-03-08, or 2026-03-08T06:30:00 without a time zone.";
  const url = `https://example.com/log/${opensAt}`;
  const body = [
    writtenSchedule,
    withoutZone,
    `Inline log: \`${opensAt}\`.`,
    `\`\`\`\n${closesAt}\n\`\`\``,
    `See [${opensAt}](${url}) and [Operator handoff](dispatch-time:${opensAt}).`,
  ].join("\n\n");
  const toolWords = `The log was written at ${closesAt}.`;
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The deployment window" });
  const stored = await createMessage(issue.key, { body: writtenSchedule }, asSession(planner));
  const under = `dispatch://${issue.key}`;
  const treeAgent = await createComment(
    issue.key,
    { body: writtenSchedule, under },
    asSession(planner)
  );
  const treeHuman = await createComment(issue.key, { body: humanWords, under });
  await publishAgentStreamFrame(
    planner.session_id,
    {
      ...replay,
      frames: [
        {
          kind: "message",
          message: {
            at: 1_000,
            id: "u1000",
            parts: [{ text: humanWords, type: "text" }],
            role: "user",
            streaming: false,
          },
          seq: 1,
          v: 1,
        },
        {
          kind: "message",
          message: {
            at: 2_000,
            id: "a2000",
            parts: [
              { text: body, type: "text" },
              {
                argsText: '{"path":"deploy.log"}',
                toolCallId: TOOL_CALL_ID,
                toolName: "read",
                type: "tool-call",
              },
            ],
            role: "assistant",
            streaming: false,
          },
          seq: 2,
          v: 1,
        },
        {
          kind: "tool-result",
          result: {
            at: 2_500,
            isError: false,
            output: toolWords,
            toolCallId: TOOL_CALL_ID,
            toolName: "read",
          },
          seq: 3,
          v: 1,
        },
      ],
    },
    "replay"
  );

  const readers = [
    {
      local: ["3/8/2026, 1:30:00 AM EST", "3/8/2026, 3:30:00 AM EDT"],
      legacyTitle: "3/8/2026, 1:30:00 AM",
      timezoneId: "America/New_York",
    },
    {
      local: ["3/7/2026, 10:30:00 PM PST", "3/7/2026, 11:30:00 PM PST"],
      legacyTitle: "3/7/2026, 10:30:00 PM",
      timezoneId: "America/Los_Angeles",
    },
  ] as const;
  for (const { legacyTitle, local, timezoneId } of readers) {
    const context = await asUser(browser, "alice", { locale: "en-US", timezoneId });
    try {
      await context.grantPermissions(["clipboard-read", "clipboard-write"]);
      const page = await context.newPage();
      await page.goto(`/agents/${planner.session_id}/live`);
      const human = page.getByTestId("agent-message-user").locator(".dispatch-markdown");
      const assistant = page.getByTestId("agent-message-assistant").locator(".dispatch-markdown");
      const prose = assistant.locator("p").filter({ hasText: "The window opens at" });
      await expect(prose).toBeVisible();
      await expect(human).toHaveText(humanWords);
      await expect(human.locator("time")).toHaveCount(0);
      await expect(assistant.getByText(withoutZone, { exact: true })).toBeVisible();
      await expect(assistant.locator("p code")).toHaveText(opensAt);
      await expect(assistant.locator("pre code")).toHaveText(closesAt);
      await expect(assistant.getByRole("link", { exact: true, name: opensAt })).toHaveAttribute(
        "href",
        url
      );
      const labelled = assistant.locator("time").filter({ hasText: /^Operator handoff$/u });
      await expect(labelled).toHaveAttribute("datetime", opensAt);
      await expect(labelled).toHaveAttribute("title", legacyTitle);
      await page.getByTestId("agent-tool-call").getByRole("button").click();
      const tool = page.getByTestId("agent-tool-result");
      await expect(tool).toContainText(toolWords);
      await expect(tool.locator("time")).toHaveCount(0);

      const instants = prose.locator("time");
      await expect(instants, `localized agent UTC timestamps in ${timezoneId}`).toHaveText([
        ...local,
      ]);
      await expect(instants.nth(0)).toHaveAttribute("datetime", opensAt);
      await expect(instants.nth(1)).toHaveAttribute("datetime", closesAt);
      await expect(assistant.locator("time")).toHaveCount(3);
      const localSchedule = `The window opens at ${local[0]} and closes at ${local[1]}, then checks until ${shortUtc}.`;
      await expect(prose).toHaveText(localSchedule, { useInnerText: true });

      const selected = await prose.evaluate((paragraph) => {
        const selection = document.getSelection();
        if (selection === null) throw new Error("The transcript has no selection.");
        const range = document.createRange();
        range.selectNodeContents(paragraph);
        selection.removeAllRanges();
        selection.addRange(range);
        return selection.toString();
      });
      expect(selected).toBe(localSchedule);
      await page.keyboard.press("ControlOrMeta+C");
      const copied = await page.evaluate(async () => {
        const [item] = await navigator.clipboard.read();
        if (item === undefined) throw new Error("The clipboard holds nothing.");
        const html = await (await item.getType("text/html")).text();
        const document = new DOMParser().parseFromString(html, "text/html");
        const instants = Array.from(document.querySelectorAll("time"), (time) => [
          time.dateTime,
          time.textContent,
        ]);
        return { instants, text: await (await item.getType("text/plain")).text() };
      });
      expect(copied).toEqual({
        instants: [
          [opensAt, writtenOpen],
          [closesAt, writtenClose],
        ],
        text: writtenSchedule,
      });

      await page.goto(`/issues/${issue.key}/conversation`);
      const saved = conversationTurn(page, "message", stored.id).locator(".dispatch-markdown");
      await expect(saved).toHaveText(localSchedule, { useInnerText: true });
      expect((await getMessage(issue.key, stored.id)).message.body).toBe(writtenSchedule);

      await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);
      const treePost = (id: string) =>
        page.locator(`[data-tree-row="comment/${id}"] [data-tree-words] .dispatch-markdown`);
      await expect(treePost(treeAgent.id)).toHaveText(localSchedule, { useInnerText: true });
      await expect(treePost(treeAgent.id).locator("time")).toHaveText([...local]);
      await expect(treePost(treeHuman.id)).toHaveText(humanWords);
      await expect(treePost(treeHuman.id).locator("time")).toHaveCount(0);
    } finally {
      await context.close();
    }
  }
});

test("a turn that only writes prose is marked while it streams, and the mark goes when it ends", async ({
  browser,
}) => {
  await publishAgentStreamFrame(planner.session_id, replay, "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${planner.session_id}/live`);
    const assistant = page.getByTestId("agent-message-assistant");
    await expect(assistant.first()).toContainText("Checking the notes.");
    await expect(page.getByTestId("agent-message-running")).toHaveCount(0);

    await publishAgentStreamFrame(planner.session_id, assistantFrame(4, "There are", true));
    await expect(assistant.last()).toContainText("There are");
    await expect(assistant.last().getByTestId("agent-message-running")).toHaveText("writing…");

    await publishAgentStreamFrame(planner.session_id, assistantFrame(5, "There are two.", false));
    await expect(assistant.last()).toContainText("There are two.");
    await expect(page.getByTestId("agent-message-running")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("a message that holds a part of a type the view does not know shows its words, replayed and live", async ({
  browser,
}) => {
  const withUnknownPart = (seq: number, at: number, text: string) => ({
    kind: "message",
    message: {
      at,
      id: `a${at}`,
      parts: [
        { type: "part-of-a-later-release", url: "https://example.com/map" },
        { text, type: "text" },
      ],
      role: "assistant",
      streaming: false,
    },
    seq,
    v: 1,
  });
  await publishAgentStreamFrame(
    planner.session_id,
    { ...replay, frames: [...replay.frames, withUnknownPart(4, 3_000, "The map is above.")] },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${planner.session_id}/live`);
    const assistant = page.getByTestId("agent-message-assistant");
    await expect(assistant.first()).toContainText("Checking the notes.");
    await expect(assistant).toHaveCount(2);
    await expect(assistant.last()).toContainText("The map is above.");

    await publishAgentStreamFrame(
      planner.session_id,
      withUnknownPart(5, 4_000, "A second map is above.")
    );
    await expect(assistant).toHaveCount(3);
    await expect(assistant.last()).toContainText("A second map is above.");
  } finally {
    await context.close();
  }
});

test("Send stays pressable while the session is mid-turn: a click sends as Send at once, and the turn streams on with no empty extra turn", async ({
  browser,
}) => {
  await publishAgentStreamFrame(planner.session_id, replay, "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${planner.session_id}/live`);
    const assistant = page.getByTestId("agent-message-assistant");
    await expect(assistant.first()).toContainText("Checking the notes.");
    await publishAgentStreamFrame(planner.session_id, assistantFrame(4, "Working", true));
    await expect(assistant.last()).toContainText("Working");

    await expect(page.getByRole("combobox", { name: "Delivery mode" })).toHaveText("Send");
    const composer = page.getByTestId("agent-composer");
    await composer.locator("textarea").fill("stop after this file");
    const send = composer.getByRole("button", { exact: true, name: "Send" });
    await expect(send).toBeEnabled();
    await send.click();
    await expect
      .poll(async () =>
        (await getSentMessages()).map((sent) => ({
          message: sent.message,
          payload: JSON.parse(String(sent.payload)),
        }))
      )
      .toContainEqual({
        message: "stop after this file",
        payload: expect.objectContaining({ delivery: expect.objectContaining({ mode: "steer" }) }),
      });
    await expect(
      page.getByTestId("agent-message-user").filter({ hasText: "stop after this file" })
    ).toBeVisible();

    await publishAgentStreamFrame(planner.session_id, assistantFrame(5, "Working on it", true));
    await expect(assistant.last()).toContainText("Working on it");
    await expect(assistant).toHaveCount(2);
    await publishAgentStreamFrame(
      planner.session_id,
      assistantFrame(6, "Working on it. Done.", false)
    );
    await expect(assistant.last()).toContainText("Working on it. Done.");
  } finally {
    await context.close();
  }
});

test("Enter sends mid-turn in the delivery mode the person picked", async ({ browser }) => {
  await publishAgentStreamFrame(planner.session_id, replay, "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${planner.session_id}/live`);
    const assistant = page.getByTestId("agent-message-assistant");
    await expect(assistant.first()).toContainText("Checking the notes.");
    await publishAgentStreamFrame(planner.session_id, assistantFrame(4, "Working", true));
    await expect(assistant.last()).toContainText("Working");

    await pickFromList(page.getByRole("combobox", { name: "Delivery mode" }), "Aside");
    const field = page.getByTestId("agent-composer").locator("textarea");
    await field.fill("note the flaky test for later");
    await field.press("Enter");
    await expect
      .poll(async () =>
        (await getSentMessages()).map((sent) => ({
          message: sent.message,
          payload: JSON.parse(String(sent.payload)),
        }))
      )
      .toContainEqual({
        message: "note the flaky test for later",
        payload: expect.objectContaining({ delivery: expect.objectContaining({ mode: "aside" }) }),
      });
  } finally {
    await context.close();
  }
});

function turnFrame(
  seq: number,
  id: string,
  at: number,
  role: "assistant" | "user",
  text: string,
  dispatchMessageId?: string
): Record<string, unknown> {
  return {
    kind: "message",
    message: {
      at,
      ...(dispatchMessageId === undefined ? {} : { dispatchMessageId }),
      id,
      parts: [{ text, type: "text" }],
      role,
      streaming: false,
    },
    seq,
    v: 1,
  };
}

async function orderOf(page: Page, turns: readonly string[]): Promise<readonly string[]> {
  const drawn = await frontLiveView(page)
    .getByTestId("agent-thread")
    .evaluate((thread) =>
      Array.from(
        thread.querySelectorAll<HTMLElement>("[data-message-id]"),
        (row) => row.dataset.dispatchTurn ?? row.dataset.messageId ?? ""
      )
    );
  return drawn.filter((turn) => turns.includes(turn));
}

// SLOW(>=2s): a live view whose page clock is spent past Dispatch's accept window, then reloaded
test("a Send no row carries stands below the session's later rows until Dispatch's accept window has passed by the page's clock, then at its stored place, and moves to the row that carries it, live and after a reload", async ({
  browser,
}) => {
  await publishAgentStreamFrame(planner.session_id, replay, "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const body = `Start an agent on the cache costs ${crypto.randomUUID()}`;
  try {
    await page.clock.install();
    await page.goto(`/agents/${planner.session_id}/live`);
    const view = frontLiveView(page);
    await expect(view.getByTestId("agent-message-assistant").first()).toContainText(
      "Checking the notes."
    );
    await view.getByTestId("agent-composer").locator("textarea").fill(body);
    await view.getByRole("button", { exact: true, name: "Send" }).click();
    const storedSend = async () =>
      (await listAgentMessages(planner.session_id))
        .map((read) => read.message)
        .find((message) => message.body === body);
    await expect.poll(async () => (await storedSend())?.id).toBeDefined();
    const stored = await storedSend();
    if (stored === undefined) throw new Error("Dispatch stored the Send");
    const send = `dispatch:${stored.id}`;
    await expect(view.locator(`[data-dispatch-turn="${send}"]`)).toBeVisible();

    const storedAt = Date.parse(stored.created_at);
    const later = turnFrame(
      4,
      "after-send",
      storedAt + 1_000,
      "assistant",
      "Written after the Send"
    );
    await publishAgentStreamFrame(planner.session_id, later);
    await expect(view.getByText("Written after the Send")).toBeVisible();
    const waiting = ["a2000", "after-send", send];
    await expect.poll(() => orderOf(page, waiting)).toEqual(waiting);
    await spendPageTime(page, 25_000);
    await spendPageTime(page, DELIVERY_ACCEPT_WINDOW_MS - 35_000);
    await expect.poll(() => orderOf(page, waiting)).toEqual(waiting);
    await spendPageTime(page, 15_000);
    await expect.poll(() => orderOf(page, waiting)).toEqual(["a2000", send, "after-send"]);

    const take = turnFrame(5, "take", storedAt + 2_000, "user", body, stored.id);
    const answer = turnFrame(6, "answer", storedAt + 3_000, "assistant", "The answer to the Send");
    await publishAgentStreamFrame(planner.session_id, take);
    await publishAgentStreamFrame(planner.session_id, answer);
    await expect(view.getByText("The answer to the Send")).toBeVisible();
    const taken = ["a2000", "after-send", send, "answer"];
    await expect.poll(() => orderOf(page, taken)).toEqual(taken);
    await expect(view.getByText(body)).toHaveCount(1);

    await publishAgentStreamFrame(
      planner.session_id,
      { ...replay, frames: [...replay.frames, later, take, answer] },
      "replay"
    );
    await page.reload();
    await expect(view.getByText("The answer to the Send")).toBeVisible();
    await expect.poll(() => orderOf(page, taken)).toEqual(taken);
    await expect(view.getByText(body)).toHaveCount(1);
  } finally {
    await context.close();
  }
});

const QUEUED_FOR_THIS_SESSION =
  "Queued: this session is stopped; it gets the message if it runs again within 72 hours";

const NOT_YET_ACCEPTED = "Sent to this session (Send), not yet accepted";

const ACCEPTED_BY_THIS_SESSION =
  "Accepted by this session (Send), not yet confirmed in its conversation";

const UNKNOWN_READ =
  "Dispatch does not know whether the agent read this message. Sending it again may run it twice.";

function sendRow(page: Page, body: string): Locator {
  return frontLiveView(page)
    .getByTestId("agent-thread")
    .locator("[data-message-id]")
    .filter({ hasText: body });
}

// SLOW(>=2s): a stopped session's queued attempt, read back in a freshly opened live view
test("the live view says a message that waits for a stopped session is queued", async ({
  browser,
}) => {
  await publishAgentStreamFrame(planner.session_id, replay, "replay");
  await setSessionStopped(planner.session_id, true);
  const body = `Report status when you are back ${crypto.randomUUID()}`;
  await createAgentMessage(planner.session_id, { body, delivery: "steer" }, { login: "alice" });
  await expect.poll(async () => (await attemptOf(planner.session_id, body))?.state).toBe("queued");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${planner.session_id}/live`);
    const row = sendRow(page, body);
    await expect(row).toContainText(QUEUED_FOR_THIS_SESSION);
    await expect(row).not.toContainText(ACCEPTED_BY_THIS_SESSION);
    await expect(row.getByRole("button", { name: "Send again" })).toHaveCount(0);
  } finally {
    await context.close();
  }
});

const UNREAD_SENDS = [
  { state: { name: "waiting" }, words: "The agent reads this at its next turn." },
  {
    state: { name: "dropped" },
    words: "A stop came before the agent read this. It goes in again with the agent's next turn.",
  },
  {
    state: { name: "refused", reason: "This agent has no plan mode." },
    words: "Not sent. This agent has no plan mode.",
  },
] as const;

for (const { state, words } of UNREAD_SENDS) {
  // SLOW(>=2s): a stored message, its row before and after the agent has it, in a fresh live view
  test(`the live view draws a message that is ${state.name} once, with "${words}", until its row says that it went in`, async ({
    browser,
  }) => {
    await publishAgentStreamFrame(planner.session_id, replay, "replay");
    const body = `Use the small model ${crypto.randomUUID()}`;
    const stored = await createAgentMessage(
      planner.session_id,
      { body, delivery: "steer" },
      { login: "alice" }
    );
    const at = Date.parse(stored.created_at) + 1_000;
    const unread = turnFrame(4, "unread", at, "user", body, stored.id);
    const context = await asUser(browser, "bob");
    const page = await context.newPage();
    try {
      await page.goto(`/agents/${planner.session_id}/live`);
      const row = sendRow(page, body);
      await expect(row).toHaveCount(1);
      await expect(row).not.toContainText(words);

      await publishAgentStreamFrame(planner.session_id, {
        ...unread,
        message: { ...(unread.message as object), state: { at, ...state } },
      });
      await expect(row).toContainText(words);
      await expect(row).toContainText("alice");
      await expect(row).toHaveCount(1);
      await expect(row.getByRole("button", { name: "Send again" })).toHaveCount(0);

      await publishAgentStreamFrame(
        planner.session_id,
        turnFrame(5, "read", at + 1_000, "user", body, stored.id)
      );
      await expect(row).not.toContainText(words);
      await expect(row).toHaveCount(1);
    } finally {
      await context.close();
    }
  });
}

test("the page that sent a Send says after 30 seconds that the live session has not accepted it, offers no second Send, and says accepted once it does", async ({
  browser,
}) => {
  await publishAgentStreamFrame(planner.session_id, replay, "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const body = `Start an agent on the cache costs ${crypto.randomUUID()}`;
  try {
    await page.clock.install();
    await page.goto(`/agents/${planner.session_id}/live`);
    const view = frontLiveView(page);
    await expect(view.getByTestId("agent-message-assistant").first()).toContainText(
      "Checking the notes."
    );
    await view.getByTestId("agent-composer").locator("textarea").fill(body);
    await view.getByRole("button", { exact: true, name: "Send" }).click();
    await expect.poll(async () => (await attemptOf(planner.session_id, body))?.state).toBe("sent");
    const stored = (await listAgentMessages(planner.session_id))
      .map((read) => read.message)
      .find((message) => message.body === body);
    if (stored === undefined) throw new Error("Dispatch stored the Send");
    const row = sendRow(page, body);
    await expect(row).toHaveAttribute("data-dispatch-turn", `dispatch:${stored.id}`);
    await expect(row).not.toContainText(NOT_YET_ACCEPTED);

    await page.clock.runFor(31_000);
    await expect(row).toContainText(NOT_YET_ACCEPTED);
    await expect(row.getByRole("button", { name: "Send again" })).toHaveCount(0);

    await acceptAgentDelivery(stored.id, 1, { id: planner.session_id, kind: "session" });
    await expect(row).toContainText(ACCEPTED_BY_THIS_SESSION);
    await expect(row).not.toContainText(NOT_YET_ACCEPTED);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a Send that waits in a running turn, at a desktop and a phone width
test("a Send that waits 10 seconds while the session's turn runs says the agent is busy, and after 30 seconds says it waits without the reason once the turn ended", async ({
  browser,
}) => {
  const busy = `${NOT_YET_ACCEPTED}. The agent is busy in a turn`;
  for (const viewport of [
    { height: 800, width: 1280 },
    { height: 844, width: 390 },
  ]) {
    await publishAgentStreamFrame(planner.session_id, replay, "replay");
    const context = await asUser(browser, "alice");
    const page = await context.newPage();
    const body = `Start an agent on the cache costs ${crypto.randomUUID()}`;
    try {
      await page.setViewportSize(viewport);
      await page.clock.install();
      await page.goto(`/agents/${planner.session_id}/live`);
      const view = frontLiveView(page);
      await expect(view.getByTestId("agent-message-assistant").first()).toContainText(
        "Checking the notes."
      );
      await publishAgentStreamFrame(planner.session_id, {
        kind: "turn",
        running: true,
        seq: 50,
        stoppable: true,
        turnId: "turn-busy",
        v: 1,
      });
      await expect(view.getByRole("button", { exact: true, name: "Stop" })).toBeVisible();
      await view.getByTestId("agent-composer").locator("textarea").fill(body);
      await view.getByRole("button", { exact: true, name: "Send" }).click();
      await expect
        .poll(async () => (await attemptOf(planner.session_id, body))?.state)
        .toBe("sent");
      const row = sendRow(page, body);
      await expect(row).not.toContainText(NOT_YET_ACCEPTED);

      await page.clock.runFor(10_000);
      await expect(row).toContainText(busy);
      await expect(row.getByRole("button", { name: "Send again" })).toHaveCount(0);

      await publishAgentStreamFrame(planner.session_id, {
        kind: "turn",
        running: false,
        seq: 51,
        stoppable: true,
        v: 1,
      });
      await expect(row).not.toContainText(NOT_YET_ACCEPTED);
      await page.clock.runFor(20_000);
      await expect(row).toContainText(NOT_YET_ACCEPTED);
      await expect(row).not.toContainText(busy);
    } finally {
      await context.close();
    }
  }
});

// SLOW(>=2s): a Send accepted by its session, then a registry poll and a row that carries it
test("the page that sent a Send says the session accepted it and that it is not yet confirmed, says Dispatch does not know whether the agent read it once the session leaves the live list, and drops the line when a row carries it", async ({
  browser,
}) => {
  await publishAgentStreamFrame(planner.session_id, replay, "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const body = `Start an agent on the cache costs ${crypto.randomUUID()}`;
  try {
    await page.clock.install();
    await page.goto(`/agents/${planner.session_id}/live`);
    const view = frontLiveView(page);
    await expect(view.getByTestId("agent-message-assistant").first()).toContainText(
      "Checking the notes."
    );
    await view.getByTestId("agent-composer").locator("textarea").fill(body);
    await view.getByRole("button", { exact: true, name: "Send" }).click();
    const storedSend = async () =>
      (await listAgentMessages(planner.session_id))
        .map((read) => read.message)
        .find((message) => message.body === body);
    await expect.poll(async () => (await storedSend())?.id).toBeDefined();
    const stored = await storedSend();
    if (stored === undefined) throw new Error("Dispatch stored the Send");
    const row = sendRow(page, body);
    await expect(row).toHaveAttribute("data-dispatch-turn", `dispatch:${stored.id}`);
    await expect(row).not.toContainText(ACCEPTED_BY_THIS_SESSION);

    await acceptAgentDelivery(stored.id, 1, { id: planner.session_id, kind: "session" });
    await expect(row).toContainText(ACCEPTED_BY_THIS_SESSION);
    await expect(row.getByRole("button", { name: "Send again" })).toHaveCount(0);

    await setLiveSessions([]);
    await nextRegistryPoll(page);
    await expect(row).toContainText(UNKNOWN_READ);
    await expect(row).not.toContainText(ACCEPTED_BY_THIS_SESSION);
    await expect(row.getByRole("button", { name: "Send again" })).toBeVisible();

    const storedAt = Date.parse(stored.created_at);
    await publishAgentStreamFrame(
      planner.session_id,
      turnFrame(4, "take", storedAt + 1_000, "user", body, stored.id)
    );
    await expect(row).not.toContainText(UNKNOWN_READ);
    await expect(row.getByRole("button", { name: "Send again" })).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("a page opened after the session accepted a Send says it is not yet confirmed, since its rows reach back past the Send", async ({
  browser,
}) => {
  await publishAgentStreamFrame(
    planner.session_id,
    {
      ...replay,
      conversation: { id: `session:${planner.session_id}`, kind: "conversation", seq: 0, v: 1 },
    },
    "replay"
  );
  const body = `Start an agent on the cache costs ${crypto.randomUUID()}`;
  const stored = await createAgentMessage(
    planner.session_id,
    { body, delivery: "steer" },
    { login: "alice" }
  );
  await acceptAgentDelivery(stored.id, 1, { id: planner.session_id, kind: "session" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${planner.session_id}/live`);
    const row = sendRow(page, body);
    await expect(row).toContainText(ACCEPTED_BY_THIS_SESSION);
    await expect(row.getByRole("button", { name: "Send again" })).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("mid-turn, an empty box refuses Send, says why on screen once it is pressed, and sends nothing", async ({
  browser,
}) => {
  await publishAgentStreamFrame(planner.session_id, replay, "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${planner.session_id}/live`);
    const assistant = page.getByTestId("agent-message-assistant");
    await expect(assistant.first()).toContainText("Checking the notes.");
    await publishAgentStreamFrame(planner.session_id, assistantFrame(4, "Working", true));
    await expect(assistant.last()).toContainText("Working");

    const composer = frontLiveView(page).getByTestId("agent-composer");
    const field = composer.locator("textarea");
    const send = composer.getByRole("button", { exact: true, name: "Send" });
    const hint = composer.getByTestId("agent-composer-hint");
    await expect(send).toBeDisabled();
    await expect(send).toHaveAccessibleDescription("Type a message first.");
    await expect(send).toHaveAttribute("title", "Type a message first.");
    await expect(hint).toHaveText("");

    const sent = (await getSentMessages()).length;
    await send.click({ force: true });
    await expect(hint).toHaveText("Type a message first.");
    expect((await hint.boundingBox())?.height ?? 0).toBeGreaterThan(8);
    await field.press("Enter");

    await field.fill("status?");
    await expect(send).toBeEnabled();
    await expect(send).not.toHaveAttribute("aria-describedby");
    await expect(hint).toHaveText("");

    await field.press("Enter");
    await expect
      .poll(async () => (await getSentMessages()).slice(sent).map(({ message }) => message))
      .toEqual(["status?"]);
  } finally {
    await context.close();
  }
});

async function expectRepliesRead(): Promise<void> {
  await expect
    .poll(async () => (await getAgentStates())[planner.session_id]?.unread_replies, {
      message: "the planner's replies that the server still counts as unread",
    })
    .toBe(0);
}

test("a session's replies to a direct message are unread until the live view shows them", async ({
  browser,
}) => {
  const asked = await createAgentMessage(planner.session_id, {
    body: "Where is the dashboard?",
    delivery: "aside",
  });
  const session = { id: planner.session_id, kind: "session" as const };
  await replyToMessageDelivery(asked.id, { attempt: 1, body: "Switching to it now." }, session);
  await replyToMessageDelivery(asked.id, { attempt: 1, body: "Done: it is at /dash." }, session, {
    followUp: true,
  });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/agents");
    await expect(page.getByText("New replies 2").filter({ visible: true }).first()).toBeVisible();

    await page.goto(`/agents/${planner.session_id}/live`);
    await expect(page.getByTestId("agent-thread")).toContainText("Where is the dashboard?");
    const replies = page.getByTestId("agent-dispatch-reply");
    await expect(replies).toHaveCount(2);
    await expect(replies.first()).toContainText("Switching to it now.");
    await expect(replies.last()).toContainText("Done: it is at /dash.");
    await expectRepliesRead();
    await page.reload();
    await expect(page.getByTestId("agent-dispatch-reply")).toHaveCount(2);
  } finally {
    await context.close();
  }
});

test("the live view shows an unread reply from outside the fifty most active conversations", async ({
  browser,
}) => {
  const session = { id: planner.session_id, kind: "session" as const };
  const asked = await createAgentMessage(planner.session_id, {
    body: "Did the migration land?",
    delivery: "aside",
  });
  await replyToMessageDelivery(
    asked.id,
    { attempt: 1, body: "No - it rolled back, here is why." },
    session
  );
  for (let batch = 0; batch < 50; batch += 10) {
    await Promise.all(
      Array.from({ length: 10 }, async (_, offset) => {
        const index = batch + offset;
        const busier = await createAgentMessage(planner.session_id, {
          body: `Busier question ${index}`,
          delivery: "aside",
        });
        await replyToMessageDelivery(
          busier.id,
          { attempt: 1, body: `Busier answer ${index}` },
          session
        );
      })
    );
  }
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/agents");
    await expect(page.getByText("New replies 51").filter({ visible: true }).first()).toBeVisible();

    await navigateInApp(page, `/agents/${planner.session_id}/live`);
    await expect(page.getByTestId("agent-thread")).toContainText("Did the migration land?");
    await expect(page.getByText("No - it rolled back, here is why.")).toBeVisible();
    await expectRepliesRead();
  } finally {
    await context.close();
  }
});

test("the composer completes the session's slash commands and sends a picked one as typed", async ({
  browser,
}) => {
  const commander: FakeSession = {
    ...planner,
    session_id: "01a0e0c1-0000-7000-8000-0000000c0de5",
    title: "Commander",
  };
  await setLiveSessions([planner, commander]);
  await publishAgentStreamFrame(
    commander.session_id,
    {
      frames: [
        {
          commands: [
            {
              description: "Start a new session",
              name: "new",
              source: "builtin",
              terminalOnly: true,
            },
            { description: "Compact the session's context", name: "compact", source: "builtin" },
            { name: "skill:dispatch", source: "skill" },
          ],
          kind: "commands",
          seq: 1,
          v: 1,
        },
      ],
      session_id: commander.session_id,
      v: 1,
    },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${commander.session_id}/live`);
    const input = page.getByTestId("agent-composer").locator("textarea");

    await input.fill("/");
    const list = page.getByRole("listbox", { name: "Slash commands" });
    await expect(list.getByRole("option")).toHaveText([
      /^Send\s*delivery mode/,
      /^Aside\s*delivery mode/,
      /^BTW\s*delivery mode/,
      /^\/compact/,
      /^\/skill:dispatch/,
      /^\/new\s*terminal only/,
    ]);
    await input.pressSequentially("comp");
    await expect(list.getByRole("option")).toHaveText([/^\/compact/]);
    await input.press("Enter");
    await expect(input).toHaveValue("/compact ");
    await expect(list).toHaveCount(0);

    await input.press("Enter");
    await expect
      .poll(async () =>
        (await getSentMessages()).map((sent) => ({
          message: sent.message,
          payload: JSON.parse(String(sent.payload)),
        }))
      )
      .toContainEqual({
        message: "/compact",
        payload: expect.objectContaining({ delivery: expect.objectContaining({ mode: "steer" }) }),
      });
  } finally {
    await context.close();
  }
});

test("the live view's slash list offers each delivery mode, and a pick sets Send as and writes no text", async ({
  browser,
}) => {
  const everyMode: FakeSession = {
    ...planner,
    session_id: "01a0e0c1-0000-7000-8000-00000000d111",
    title: "Every mode",
  };
  await setLiveSessions([planner, everyMode]);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${everyMode.session_id}/live`);
    const composer = page.getByTestId("agent-composer");
    const input = composer.locator("textarea");
    const mode = page.getByRole("combobox", { name: "Delivery mode" });
    await expect(mode).toHaveText("Send");

    await input.fill("/");
    const list = page.getByRole("listbox", { name: "Slash commands" });
    await expect(list.getByRole("option")).toHaveText([
      /^Send\s*delivery mode/,
      /^Aside\s*delivery mode/,
      /^BTW\s*delivery mode/,
    ]);

    await input.pressSequentially("bt");
    await expect(list.getByRole("option")).toHaveText([/^BTW\s*delivery mode/]);
    await input.press("Enter");
    await expect(input).toHaveValue("");
    await expect(list).toHaveCount(0);
    await expect(mode).toHaveText("BTW");
    await expect(input).toHaveAccessibleName(/^Delivered as BTW — Message Every mode/);

    expect(await getSentMessages()).toEqual([]);
    await input.fill("note the flaky test for later");
    await input.press("Enter");
    await expect
      .poll(async () => (await getSentMessages()).map((sent) => sent.message))
      .toEqual(["note the flaky test for later"]);
  } finally {
    await context.close();
  }
});

test("the live view's slash list offers only the modes a session that takes fewer advertises", async ({
  browser,
}) => {
  const asideOnly: FakeSession = {
    ...planner,
    capabilities: ["aside"],
    session_id: "01a0e0c1-0000-7000-8000-00000000d222",
    title: "Aside only",
  };
  await setLiveSessions([planner, asideOnly]);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${asideOnly.session_id}/live`);
    const input = page.getByTestId("agent-composer").locator("textarea");
    await input.fill("/");
    const list = page.getByRole("listbox", { name: "Slash commands" });
    await expect(list.getByRole("option")).toHaveText([/^Aside\s*delivery mode/]);
  } finally {
    await context.close();
  }
});

test("a picture pasted into the live view and one dropped on it upload to the session and join the draft", async ({
  browser,
}) => {
  const withFiles: FakeSession = {
    ...planner,
    session_id: "01a0e0c1-0000-7000-8000-00000000d333",
    title: "Files",
  };
  await setLiveSessions([planner, withFiles]);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${withFiles.session_id}/live`);
    const composer = page.getByTestId("agent-composer");
    const input = composer.locator("textarea");
    await input.fill("Look at this:");

    const pasted = `![shot.png](dispatch://agent/${withFiles.session_id}/artifact/shot-png@v1)`;
    await pastePicture(input, "shot.png");
    await expect(input).toHaveValue(`Look at this: ${pasted}`);

    const dropped = `![floor.png](dispatch://agent/${withFiles.session_id}/artifact/floor-png@v1)`;
    await dropPicture(composer, "floor.png");
    await expect(input).toHaveValue(`Look at this: ${pasted} ${dropped}`);
  } finally {
    await context.close();
  }
});

test("a session that has published nothing renders as empty, not as a conversation", async ({
  browser,
}) => {
  const sessionID = "01a0e0c1-0000-7000-8000-00000000beef";
  await publishAgentStreamFrame(
    sessionID,
    { earlier: null, frames: [], session_id: sessionID, v: 1 },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${sessionID}/live`);
    await expect(page.getByTestId("agent-conversation")).toBeVisible();
    await expect(page.getByTestId("agent-thread-empty")).toHaveText(
      "Nothing yet. This session's next turn appears here as it happens."
    );
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the relay re-asks for a replay only on the server's own watch tick
test("a session nobody answers for is told so, and recovers when a responder appears", async ({
  browser,
}) => {
  const sessionID = "01a0e0c1-0000-7000-8000-00000000cafe";
  await setAgentStreamResponder(sessionID, false);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${sessionID}/live`);
    const empty = page.getByTestId("agent-thread-empty");
    await expect(empty).toHaveText(/not answering the live view/);
    await expect(empty).toContainText("no longer running");
    await expect(page.getByTestId("agent-composer")).toBeVisible();

    await publishAgentStreamFrame(
      sessionID,
      {
        frames: [
          {
            kind: "message",
            message: {
              at: 5_000,
              id: "u5000",
              parts: [{ text: "Back on a newer plugin", type: "text" }],
              role: "user",
              streaming: false,
            },
            seq: 1,
            v: 1,
          },
        ],
        session_id: sessionID,
        v: 1,
      },
      "replay"
    );
    await expect(page.getByText("Back on a newer plugin")).toBeVisible({ timeout: 20_000 });
    await expect(empty).toHaveCount(0);
  } finally {
    await context.close();
  }
});

const NOT_ANSWERING =
  "This session is not answering the live view: its plugin does not stream its conversation, or the session is no longer running. Nothing appears here until it answers.";

const NOT_ANSWERING_ABOVE_TURNS =
  "This session is not answering the live view: its plugin does not stream its conversation, or the session is no longer running. No new turns arrive until it answers.";

const MISSED_HEARTBEATS =
  "This session has missed its heartbeats, so the live session list marks it unresponsive. It has not ended.";

const LEFT_LIST = "The live session list no longer holds this session.";

const CLIENT_EXCUSES = [/Claude Code/i, /Envoy channel/i, /--channels/];

const CLAUDE_THINKING_HIDDEN_TEXT =
  "Claude Code hides what the model thought here: it sends the thinking text only when the terminal session turns on the showThinkingSummaries setting.";

test("the live view says how many messages the session reports as held and why, and drops the line once it holds none", async ({
  browser,
}) => {
  await publishAgentStreamFrame(planner.session_id, replay, "replay");
  const session = { id: planner.session_id, kind: "session" } as const;
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.clock.install();
    await page.goto(`/agents/${planner.session_id}/live`);
    const view = frontLiveView(page);
    await expect(view.getByTestId("agent-message-assistant").first()).toContainText(
      "Checking the notes."
    );
    const line = view.getByTestId("agent-holds-messages");
    await expect(line).toHaveCount(0);

    await reportHeldMessages(session, 2, "record_unsaved");
    await nextRegistryPoll(page);
    await expect(line).toHaveText("2 messages held: the session's record cannot be saved");

    await reportHeldMessages(session, 0);
    await nextRegistryPoll(page);
    await expect(line).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("a session that answers nothing is told what is true of the session, and the view names no client", async ({
  browser,
}) => {
  const silent: FakeSession = {
    ...planner,
    capabilities: [],
    session_id: "01a0e0c1-0000-7000-8000-000000001026",
    title: "Quiet",
  };
  await setLiveSessions([planner, silent]);
  await setAgentStreamResponder(silent.session_id, false);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${silent.session_id}/live`);
    await expect(page.getByTestId("agent-thread-empty")).toHaveText(NOT_ANSWERING);
    await expect(page.getByTestId("agent-takes-no-messages")).toBeVisible();

    const shown = await page.getByTestId("agent-conversation").innerText();
    expect(shown).toContain(NOT_ANSWERING);
    for (const excuse of CLIENT_EXCUSES) {
      expect(shown).not.toMatch(excuse);
    }
  } finally {
    await context.close();
  }
});

const CONNECTION_LIVE = "Connection to the session's conversation: Live";
const CONNECTION_NOT_ANSWERING = "Connection to the session's conversation: Not answering";
const CONNECTION_RECONNECTING = "Connection to the session's conversation: Reconnecting";
const NOT_LISTED = "The live session list no longer holds this session";

function connection(page: Page): Locator {
  return frontLiveView(page).getByTitle(
    /^(Connection to the session's conversation: |The live session list no longer holds this session$)/
  );
}

const ROW_POLL_MS = 1_000;

const ROW_REFILLING_RETRY_AFTER_SECONDS = 1;

function nextRegistryPoll(page: Page): Promise<void> {
  return spendPageTime(page, AGENT_REGISTRY_POLL_MS);
}

function listedSession(
  sessionID: string,
  title: string,
  capabilities = planner.capabilities
): FakeSession {
  return { ...planner, capabilities, last_seen: Date.now() - 5_000, session_id: sessionID, title };
}

// SLOW(>=2s): three live views, a reconnect, and eight changes of the registry, each read on the
test("a silent session says so in the header and in a line above its messages, in the relay's words or the registry's", async ({
  browser,
}) => {
  const stored = listedSession("01a0e0c1-0000-7000-8000-0000000043a1", "Stored");
  const empty = listedSession("01a0e0c1-0000-7000-8000-0000000043a2", "Empty");
  const answering = listedSession("01a0e0c1-0000-7000-8000-0000000043a3", "Answering");
  await setLiveSessions([planner, stored, empty, answering]);
  const asked = await createAgentMessage(stored.session_id, {
    body: "Did the backfill finish?",
    delivery: "aside",
  });
  await replyToMessageDelivery(
    asked.id,
    { attempt: 1, body: "Yes, at noon." },
    { id: stored.session_id, kind: "session" }
  );
  await setAgentStreamResponder(stored.session_id, false);
  await setAgentStreamResponder(empty.session_id, false);
  await publishAgentStreamFrame(
    answering.session_id,
    {
      frames: [assistantFrame(1, "Reading the backfill log.", false)],
      session_id: answering.session_id,
      v: 1,
    },
    "replay"
  );

  const context = await asUser(browser, "alice");
  await pollAgentListEvery(context, ROW_POLL_MS);
  const page = await context.newPage();
  const sockets = watchLiveSockets(page);
  const view = frontLiveView(page);
  let holdReconnect = false;
  let reconnectHeld = false;
  const reconnectReleased = Promise.withResolvers<void>();
  await page.routeWebSocket(isLiveSocketUrl, async (route) => {
    if (holdReconnect) {
      reconnectHeld = true;
      await reconnectReleased.promise;
    }
    connect(route);
  });
  try {
    await page.clock.install();
    await page.goto(`/agents/${stored.session_id}/live`);
    await expect(view.getByTestId("agent-dispatch-reply")).toContainText("Yes, at noon.");
    await expect(view.getByText(NOT_ANSWERING_ABOVE_TURNS)).toBeVisible();
    await expect(connection(page)).toHaveAttribute("title", CONNECTION_NOT_ANSWERING);

    holdReconnect = true;
    await disconnectLiveSockets();
    await expect
      .poll(
        async () => {
          await spendPageTime(page, RECONNECT_SPREAD_MS);
          return reconnectHeld;
        },
        { intervals: [50, 50, 100, 200, 500] }
      )
      .toBe(true);
    await expect(connection(page)).toHaveAttribute("title", CONNECTION_RECONNECTING);
    await expect(view.getByTestId("agent-silence-line")).toHaveText(NOT_ANSWERING_ABOVE_TURNS);
    await expect(view.getByTestId("agent-dispatch-reply")).toContainText("Yes, at noon.");
    holdReconnect = false;
    reconnectReleased.resolve();
    await expect(connection(page)).toHaveAttribute("title", CONNECTION_NOT_ANSWERING);
    await expect(view.getByTestId("agent-silence-line")).toHaveText(NOT_ANSWERING_ABOVE_TURNS);

    await setSessionState(stored.session_id, "unresponsive");
    await nextRegistryPoll(page);
    const unresponsive = view.getByTestId("agent-unresponsive");
    await expect(unresponsive).toHaveText(/^Unresponsive/);
    await expect(connection(page)).toHaveAttribute("title", CONNECTION_NOT_ANSWERING);
    await expect(view.getByTestId("agent-silence-line")).toHaveText(
      `${NOT_ANSWERING_ABOVE_TURNS} ${MISSED_HEARTBEATS}`
    );

    await setSessionStopped(stored.session_id, true);
    await nextRegistryPoll(page);
    await expect(unresponsive).toHaveCount(0);
    await expect(connection(page)).toHaveAttribute("title", CONNECTION_NOT_ANSWERING);
    await expect(view.getByTestId("agent-silence-line")).toHaveText(
      `${NOT_ANSWERING_ABOVE_TURNS} ${LEFT_LIST}`
    );

    await page.goto(`/agents/${empty.session_id}/live`);
    await expect(view.getByTestId("agent-thread-empty")).toHaveText(NOT_ANSWERING);
    await expect(connection(page)).toHaveAttribute("title", CONNECTION_NOT_ANSWERING);

    await page.goto(`/agents/${answering.session_id}/live`);
    await expect(view.getByTestId("agent-message-assistant")).toContainText(
      "Reading the backfill log."
    );
    await expect(connection(page)).toHaveAttribute("title", CONNECTION_LIVE);
    await expect(view.getByText(/not answering the live view/)).toHaveCount(0);
    const subscribed = () =>
      sockets.sent.filter(
        (frame) =>
          frame.type === "subscribe" &&
          frame.view.kind === "agent" &&
          frame.view.session_id === answering.session_id
      ).length;
    await expect.poll(subscribed).toBe(1);

    const lastSeen = Date.now() - 6 * 60_000;
    await setSessionLastSeen(answering.session_id, lastSeen);
    await setSessionState(answering.session_id, "unresponsive");
    await nextRegistryPoll(page);
    await expect(unresponsive).toHaveText(/^Unresponsive · seen \d+ minutes ago$/);
    await expect(unresponsive.locator("time")).toHaveAttribute(
      "datetime",
      new Date(lastSeen).toISOString()
    );
    await expect(connection(page)).toHaveCount(0);
    await expect(view.getByTestId("agent-silence-line")).toHaveText(MISSED_HEARTBEATS);
    expect(subscribed()).toBe(1);

    await publishAgentStreamFrame(
      answering.session_id,
      liveTurn(1, 2, "Still reading the backfill log.", false)
    );
    await expect(view.getByTestId("agent-message-assistant")).toHaveCount(2);
    await expect(view.getByTestId("agent-message-assistant").last()).toContainText(
      "Still reading the backfill log."
    );
    await expect(unresponsive).toHaveText(/^Unresponsive/);
    await expect(connection(page)).toHaveCount(0);
    await expect(view.getByTestId("agent-silence-line")).toHaveText(MISSED_HEARTBEATS);
    await expect(view.getByText(NOT_ANSWERING_ABOVE_TURNS)).toHaveCount(0);
    expect(subscribed()).toBe(1);

    await setListsState("refilling", { retryAfterSeconds: ROW_REFILLING_RETRY_AFTER_SECONDS });
    const refilling = view.getByTestId("agent-list-refilling");
    await spendPageTimeUntil(page, () => refilling.isVisible(), "the header says the list refills");
    await expect(refilling).toBeVisible();
    await expect(unresponsive).toHaveText(/^Unresponsive/);
    await expect(connection(page)).toHaveCount(0);
    await expect(view.getByTestId("agent-silence-line")).toHaveText(MISSED_HEARTBEATS);
    expect(subscribed()).toBe(1);
    await setListsState("ok");
    await nextRegistryPoll(page);
    await expect(view.getByTestId("agent-list-refilling")).toHaveCount(0);

    await setSessionLastSeen(answering.session_id, Date.now());
    await setSessionState(answering.session_id, "live");
    await nextRegistryPoll(page);
    await expect(connection(page)).toHaveAttribute("title", CONNECTION_LIVE);
    await expect(view.getByTestId("agent-silence-line")).toHaveCount(0);
    await expect(unresponsive).toHaveCount(0);
    expect(subscribed()).toBe(1);

    await setSessionStopped(answering.session_id, true);
    await nextRegistryPoll(page);
    await expect(connection(page)).toHaveAttribute("title", NOT_LISTED);
    await expect(view.getByTestId("agent-silence-line")).toHaveText(LEFT_LIST);
    expect(subscribed()).toBe(1);

    await setListsState("down");
    await nextRegistryPoll(page);
    await expect(view.getByTestId("agent-list-unreachable")).toBeVisible();
    await expect(connection(page)).toHaveAttribute("title", NOT_LISTED);
    await expect(view.getByTestId("agent-silence-line")).toHaveText(LEFT_LIST);
    expect(subscribed()).toBe(1);
    await setListsState("ok");
  } finally {
    await context.close();
  }
});

const NO_DELIVERY_MODE =
  "This session advertises no delivery mode, so a message sent here records a failed attempt.";

async function attemptOf(
  sessionID: string,
  body: string
): Promise<{ error: string | null; state: string } | undefined> {
  const sent = (await listAgentMessages(sessionID))
    .flatMap((read) => [read.message, ...(read.replies ?? [])])
    .find((message) => message.body === body);
  const attempt = newestDeliveryOf(sent === undefined ? [] : [sent]);
  return attempt === undefined ? undefined : { error: attempt.error, state: attempt.state };
}

// SLOW(>=2s): two sessions each read on four pages - the live view with a send, the Inbox, the
test("a session whose capabilities hold no delivery mode is warned of in its live view, the Inbox, the Agents page and a mention, and a send to it fails", async ({
  browser,
}) => {
  const unknown = listedSession("01a0e0c1-0000-7000-8000-0000000043b1", "Newer plugin", [
    "future-capability",
  ]);
  const none = listedSession("01a0e0c1-0000-7000-8000-0000000043b2", "Unreachable", []);
  const taking = listedSession("01a0e0c1-0000-7000-8000-0000000043b3", "Fluent");
  await setLiveSessions([planner, unknown, none, taking]);
  await createProject({ key: "CORE", name: "Core" });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const view = frontLiveView(page);
  try {
    for (const [session, reason] of [
      [unknown, "None of the capabilities it lists is a delivery mode this Dispatch knows."],
      [none, "A session advertises none while its plugin cannot reach its conversation."],
    ] as const) {
      const thread = await seedAgentThread({
        body: `What is the status, ${session.title}?`,
        delivery: "aside",
        replies: [`${session.title}: all green.`],
        session,
      });
      const issue = await createIssue({ project: "CORE", title: `Mentions of ${session.title}` });

      await page.goto(`/agents/${session.session_id}/live`);
      const warning = view.getByTestId("agent-takes-no-messages");
      await expect(warning).toHaveText(`${NO_DELIVERY_MODE} ${reason}`);
      const composer = view.getByTestId("agent-composer");
      const body = `Are you there, ${session.title}?`;
      await composer.locator("textarea").fill(body);
      await composer.getByRole("button", { exact: true, name: "Send" }).click();
      await expect
        .poll(() => attemptOf(session.session_id, body))
        .toEqual({ error: expect.stringContaining("does not advertise aside"), state: "failed" });
      await expect(warning).toHaveText(`${NO_DELIVERY_MODE} ${reason}`);

      await page.goto("/");
      await selectRow(page, agentRowId(thread));
      const pane = inboxPane(page);
      await expect(pane.getByText("Takes no messages", { exact: true })).toBeVisible();
      await expect(pane.getByTestId("agent-takes-no-messages")).toHaveText(
        `${NO_DELIVERY_MODE} ${reason}`
      );

      await openAgents(page);
      const card = agentRow(page, session.session_id);
      const toggle = card.locator("[data-agent-toggle]");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await toggle.click();
      await expect(card.getByText("Takes no messages", { exact: true })).toBeVisible();
      await expect(card).not.toContainText("future-capability");

      await page.goto(`/issues/${issue.key}/conversation`);
      await selectMention(page, "/aside @", session.title);
      await expect(
        page.getByText(
          `${session.title} advertises no delivery mode, so sending it records a failed attempt. ${reason}`,
          { exact: true }
        )
      ).toBeVisible();
    }

    await page.goto(`/agents/${taking.session_id}/live`);
    await expect(view.getByTestId("agent-footer-machine")).toBeVisible();
    await expect(view.getByText(/advertises no delivery mode/)).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("a turn whose thinking Claude Code hid reads as the turn's thinking, beside its answer", async ({
  browser,
}) => {
  const thinker: FakeSession = {
    ...planner,
    session_id: "01a0e0c1-0000-7000-8000-000000001027",
    title: "Thinker",
  };
  await setLiveSessions([planner, thinker]);
  await publishAgentStreamFrame(
    thinker.session_id,
    {
      frames: [
        {
          kind: "message",
          message: {
            at: 4_000,
            id: "a4000",
            parts: [
              { text: CLAUDE_THINKING_HIDDEN_TEXT, type: "reasoning" },
              { text: "The release notes name two changes.", type: "text" },
            ],
            role: "assistant",
            streaming: false,
          },
          seq: 1,
          v: 1,
        },
      ],
      session_id: thinker.session_id,
      v: 1,
    },
    "replay"
  );

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${thinker.session_id}/live`);
    const turn = page.getByTestId("agent-message-assistant");
    const reasoning = turn.getByTestId("agent-reasoning");
    await expect(reasoning.getByTestId("agent-reasoning-toggle")).toHaveAttribute(
      "aria-expanded",
      "true"
    );
    await expect(reasoning.locator(".dispatch-markdown")).toHaveText(CLAUDE_THINKING_HIDDEN_TEXT);
    await expect(turn).toContainText("The release notes name two changes.");
  } finally {
    await context.close();
  }
});

test("on a phone the live view never scrolls the page, keeps its header and composer on screen, and follows the keyboard @phone @phone-only", async ({
  browser,
}) => {
  const phone: FakeSession = { ...planner, session_id: "01a0e0c1-0000-7000-8000-0000000390a4" };
  await setLiveSessions([planner, phone]);
  await publishAgentStreamFrame(phone.session_id, longReplay(phone.session_id), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(`/agents/${phone.session_id}/live`);
    await expect(page.getByText("Turn 39:")).toBeVisible();
    await expectViewportBound(page);

    const composerInput = page.getByTestId("agent-composer").locator("textarea");
    await page.setViewportSize({ height: 500, width: 390 });
    expect(await mainCap(page)).toEqual({ capped: false, fitsOwnHeight: false });
    await expectViewportBound(page);
    await composerInput.focus();
    await expect.poll(() => mainCap(page)).toEqual({ capped: true, fitsOwnHeight: true });
    await expect
      .poll(async () => {
        const layout = await liveViewLayout(page);
        return { bottom: layout.viewBottom, top: layout.viewTop };
      })
      .toEqual({ bottom: 500, top: 0 });
    expect((await liveViewLayout(page)).composerBottom).toBeLessThanOrEqual(500);
    expect(await page.evaluate(() => window.scrollY)).toBe(0);
    await composerInput.blur();
    await page.setViewportSize({ height: 844, width: 390 });

    await scrollThreadTo(page, "bottom");
    await raiseKeyboard(page, 500);
    await expect(page.getByRole("link", { name: "← Agents" })).toBeInViewport({ ratio: 1 });
    await expectNewestTurnAboveComposer(page);

    await lowerKeyboard(page);
    await expectNewestTurnAboveComposer(page);

    await scrollThreadTo(page, 1_200);
    const reading = (await liveViewLayout(page)).threadScrollTop;
    expect(reading).toBe(1_200);
    await raiseKeyboard(page, 500);
    expect((await liveViewLayout(page)).threadScrollTop).toBe(reading);
    await lowerKeyboard(page);
    expect((await liveViewLayout(page)).threadScrollTop).toBe(reading);

    await raiseKeyboard(page, 500, 120);
    await lowerKeyboard(page);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): check four keyboard-up control states, grow and clear a draft, then check the 360px boundary.
test("on a phone the live view keeps the empty composer from scrolling and shows its delivery mode above the keyboard @phone @phone-only", async ({
  browser,
}) => {
  const phone: FakeSession = { ...planner, session_id: "01a0e0c1-0000-7000-8000-0000000b0a02" };
  await setLiveSessions([planner, phone]);
  await publishAgentStreamFrame(
    phone.session_id,
    { earlier: null, frames: [], session_id: phone.session_id, v: 1 },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(`/agents/${phone.session_id}/live`);
    await keyboardFollowsFocus(page, 844 - PHONE_KEYBOARD);
    const view = frontLiveView(page);
    const conversation = view.getByTestId("agent-conversation");
    const composer = view.getByTestId("agent-composer");
    const box = composer.locator("textarea");
    const footer = view.getByTestId("agent-composer-footer");
    const mode = view.getByRole("combobox", { includeHidden: true, name: "Delivery mode" });
    await expect(view.getByTestId("agent-thread-empty")).toBeVisible();
    await expect(box).toHaveValue("");
    await pickFromList(mode, "Aside");
    await expect(mode).toHaveText("Aside");
    await expect(footer).toBeVisible();

    const hint = box.locator("..").locator('span[aria-hidden="true"]');
    const expectEmptyHintWithKeyboardUp = async (turnControl?: Locator) => {
      await expect(conversation).toHaveAttribute("data-keyboard", "up");
      await expect(box).toHaveValue("");
      await expect(footer).toBeHidden();
      await expect(mode).toHaveCount(1);
      await expect(mode).toBeHidden();
      const controls = [
        composer.getByRole("button", { exact: true, name: "Attach file" }),
        composer.getByRole("button", { exact: true, name: "Hide keyboard" }),
        composer.getByRole("button", { exact: true, name: /^(Send|Uploading file…)$/ }),
        ...(turnControl === undefined ? [] : [turnControl]),
      ];
      await expect
        .poll(() => box.evaluate((input) => input.scrollHeight - input.clientHeight))
        .toBeLessThanOrEqual(0);
      await expect(hint).toBeVisible();
      await expect(hint).toHaveText(/^Delivered as Aside/);
      await expect
        .poll(() =>
          hint.evaluate((overlay, prefix) => {
            const text = overlay.firstChild;
            if (text === null) throw new Error("the visible composer hint has no text");
            const style = getComputedStyle(overlay);
            const naturalWidth = (value: string) => {
              const copy = document.createElement("span");
              copy.textContent = value;
              copy.style.cssText =
                "position: fixed; left: 0; top: 0; visibility: hidden; white-space: pre;";
              for (const property of [
                "font-family",
                "font-feature-settings",
                "font-kerning",
                "font-size",
                "font-stretch",
                "font-style",
                "font-variant",
                "font-variation-settings",
                "font-weight",
                "letter-spacing",
                "text-rendering",
                "text-transform",
                "word-spacing",
              ]) {
                copy.style.setProperty(property, style.getPropertyValue(property));
              }
              document.body.append(copy);
              const width = copy.getBoundingClientRect().width;
              copy.remove();
              return width;
            };
            const ellipsized = overlay.scrollWidth > overlay.clientWidth;
            const ellipsisWidth = ellipsized ? naturalWidth("…") : 0;
            const bounds = overlay.getBoundingClientRect();
            const left = bounds.left + Number.parseFloat(style.paddingLeft);
            const right = bounds.right - Number.parseFloat(style.paddingRight);
            const range = document.createRange();
            range.setStart(text, 0);
            range.setEnd(text, prefix.length);
            const shown = range.getBoundingClientRect();
            return {
              ellipsis: !ellipsized || style.textOverflow === "ellipsis",
              naturalPrefixFits: naturalWidth(prefix) + ellipsisWidth <= right - left,
              paintedPrefixInside:
                shown.width > 0 &&
                shown.left >= left &&
                shown.right <= right - ellipsisWidth &&
                shown.top >= bounds.top + Number.parseFloat(style.paddingTop) &&
                shown.bottom <= bounds.bottom - Number.parseFloat(style.paddingBottom),
            };
          }, "Delivered as Aside")
        )
        .toEqual({ ellipsis: true, naturalPrefixFits: true, paintedPrefixInside: true });
      for (const control of controls) await expect(control).toBeVisible();
      await expect
        .poll(() =>
          composer.evaluate((element) => ({
            composer: element.scrollWidth - element.clientWidth,
            page: document.documentElement.scrollWidth - document.documentElement.clientWidth,
          }))
        )
        .toEqual({ composer: 0, page: 0 });
      for (const [index, control] of controls.entries()) {
        await expectUncovered(control, box);
        for (const other of controls.slice(0, index)) await expectUncovered(control, other);
      }
      for (const control of [box, ...controls]) {
        await expect
          .poll(() =>
            control.evaluate((element) => {
              const viewport = window.visualViewport;
              if (viewport === null) throw new Error("no visualViewport");
              const bounds = element.getBoundingClientRect();
              const atCenter = document.elementFromPoint(
                bounds.left + bounds.width / 2,
                bounds.top + bounds.height / 2
              );
              return {
                inside:
                  bounds.left >= viewport.offsetLeft &&
                  bounds.right <= viewport.offsetLeft + viewport.width &&
                  bounds.top >= viewport.offsetTop &&
                  bounds.bottom <= viewport.offsetTop + viewport.height,
                reachable: element.contains(atCenter),
                viewportHeight: viewport.height,
              };
            })
          )
          .toEqual({ inside: true, reachable: true, viewportHeight: 844 - PHONE_KEYBOARD });
      }
    };

    await expect
      .poll(() => box.evaluate((input) => input.scrollHeight - input.clientHeight))
      .toBeLessThanOrEqual(0);
    await box.tap();
    await expect(box).toBeFocused();
    await expectEmptyHintWithKeyboardUp();

    const emptyGeometry = await box.evaluate((input) => {
      const { height, width } = input.getBoundingClientRect();
      return { height, width };
    });
    const multilineDraft =
      "First line\nSecond line\nThird line\nFourth line\nFifth line\nSixth line\nSeventh line\nEighth line";
    await box.fill(multilineDraft);
    await expect(box).toHaveValue(multilineDraft);
    await expect
      .poll(() =>
        box.evaluate((input, empty) => {
          const { height, width } = input.getBoundingClientRect();
          return { grew: height > empty.height, height, width };
        }, emptyGeometry)
      )
      .toEqual({ grew: true, height: 96, width: emptyGeometry.width });
    await expect
      .poll(() => box.evaluate((input) => input.scrollHeight - input.clientHeight))
      .toBeGreaterThan(0);
    await page.keyboard.type(".");
    await expect
      .poll(
        () =>
          box.evaluate((input) => {
            const viewport = window.visualViewport;
            if (viewport === null) throw new Error("no visualViewport");
            const style = getComputedStyle(input);
            const top = input.getBoundingClientRect().top + input.clientTop;
            const end =
              top + input.scrollHeight - input.scrollTop - Number.parseFloat(style.paddingBottom);
            const start = end - Number.parseFloat(style.lineHeight);
            const shown = Math.min(end, top + input.clientHeight) - Math.max(start, top);
            return {
              aboveTheKeyboard: end <= viewport.offsetTop + viewport.height,
              lettersInTheBox: shown >= Number.parseFloat(style.fontSize),
            };
          }),
        "the last line of a long draft is out of sight"
      )
      .toEqual({ aboveTheKeyboard: true, lettersInTheBox: true });
    await box.fill("");
    await expect
      .poll(() =>
        box.evaluate((input) => {
          const { height, width } = input.getBoundingClientRect();
          return { height, width };
        })
      )
      .toEqual(emptyGeometry);
    await expectEmptyHintWithKeyboardUp();

    await publishAgentStreamFrame(phone.session_id, {
      kind: "turn",
      running: true,
      seq: 1,
      stoppable: true,
      turnId: "turn-1",
      v: 1,
    });
    const stop = view.getByRole("button", { exact: true, name: "Stop" });
    await expect(stop).toBeVisible();
    await expectEmptyHintWithKeyboardUp(stop);

    const held = await holdPosts(page, `**/api/v2/agents/${phone.session_id}/interrupts`);
    try {
      await stop.tap();
      await expect.poll(held.posts).toBe(1);
      const stopping = view.getByRole("button", { exact: true, name: "Stopping…" });
      await expect(stopping).toBeVisible();
      await expect(stopping).toHaveAttribute("aria-disabled", "true");
      await expectEmptyHintWithKeyboardUp(stopping);

      const heldUpload = await holdPosts(page, `**/api/v1/agents/${phone.session_id}/artifacts`);
      try {
        await view
          .getByTestId("agent-composer")
          .locator('input[type="file"]')
          .setInputFiles({
            buffer: Buffer.from("Notes for the designer.\n"),
            mimeType: "text/plain",
            name: "keyboard-notes.txt",
          });
        await expect.poll(heldUpload.posts).toBe(1);
        const uploading = view.getByRole("button", { exact: true, name: "Uploading file…" });
        await expect(uploading).toBeVisible();
        await expect(uploading).toHaveAttribute("aria-disabled", "true");
        await expect(stopping).toBeVisible();
        await expect(stopping).toHaveAttribute("aria-disabled", "true");
        await box.focus();
        await expect(box).toBeFocused();
        await expectEmptyHintWithKeyboardUp(stopping);

        await page.setViewportSize({ height: 844, width: 360 });
        await expect(box).toBeFocused();
        await expect(uploading).toBeVisible();
        await expect(uploading).toHaveAttribute("aria-disabled", "true");
        await expect(stopping).toBeVisible();
        await expect(stopping).toHaveAttribute("aria-disabled", "true");
        await expectEmptyHintWithKeyboardUp(stopping);
      } finally {
        heldUpload.release();
      }
    } finally {
      held.release();
    }
  } finally {
    await context.close();
  }
});

test("on a phone the live view keeps the newest turn whole above the composer and the keyboard, and its thread scrolls while the keyboard is up @phone @phone-only", async ({
  browser,
}, testInfo) => {
  const phone: FakeSession = { ...planner, session_id: "01a0e0c1-0000-7000-8000-0000000b0a01" };
  await setLiveSessions([planner, phone]);
  await publishAgentStreamFrame(phone.session_id, longReplay(phone.session_id), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${phone.session_id}/live`);
    await expect(page.getByText("Turn 39:")).toBeVisible();
    const box = frontLiveView(page).getByTestId("agent-composer").locator("textarea");

    const screen = page.viewportSize();
    if (screen === null) throw new Error("the page has no viewport size");
    await scrollThreadTo(page, "bottom");
    await box.tap();
    await page.setViewportSize({ height: KEYBOARD_LEAVES, width: screen.width });
    await expectReadableWithKeyboardUp(page, testInfo, "android-keyboard");
    await page.evaluate(() => {
      const root = document.documentElement;
      root.dataset.resizedTo = "";
      window.addEventListener("resize", () => {
        root.dataset.resizedTo = `${root.dataset.resizedTo ?? ""} ${window.innerWidth}`;
      });
    });
    await page.setViewportSize({ height: 200, width: screen.height });
    await expect
      .poll(() =>
        page.evaluate(() => (document.documentElement.dataset.resizedTo ?? "").trim().split(" "))
      )
      .toContain(String(screen.height));
    await page.setViewportSize({ height: KEYBOARD_LEAVES, width: screen.width });
    await expect
      .poll(async () => {
        const layout = await liveViewLayout(page);
        return { bottom: layout.viewBottom, top: layout.viewTop };
      })
      .toEqual({ bottom: KEYBOARD_LEAVES, top: 0 });
    await box.blur();
    await page.setViewportSize(screen);
    await expectKeyboardDown(page);

    for (const { name, offsetTop } of [
      { name: "ios-keyboard", offsetTop: 0 },
      { name: "ios-keyboard-panned", offsetTop: screen.height - KEYBOARD_LEAVES },
    ]) {
      await keyboardFollowsFocus(page, KEYBOARD_LEAVES, offsetTop);
      await scrollThreadTo(page, "bottom");
      await box.tap();
      await expectReadableWithKeyboardUp(page, testInfo, name);
      await lowerKeyboard(page);
    }
  } finally {
    await context.close();
  }
});

const DRAFT = "Deploy once the tests pass";
const DRAFT_GONE_ON = "Deploy now once the tests pass";

test("on a phone the live view puts the keyboard away and brings it back with the draft and the caret, and one tap on Send sends @phone @phone-only", async ({
  browser,
}, testInfo) => {
  const phone: FakeSession = { ...planner, session_id: "01a0e0c1-0000-7000-8000-0000000b0a03" };
  await setLiveSessions([planner, phone]);
  await publishAgentStreamFrame(phone.session_id, longReplay(phone.session_id), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${phone.session_id}/live`);
    await expect(page.getByText("Turn 39:")).toBeVisible();
    await keyboardFollowsFocus(page, KEYBOARD_LEAVES);
    const box = frontLiveView(page).getByTestId("agent-composer").locator("textarea");
    await box.tap();
    await box.fill(DRAFT);
    const keyboardUp = await liveViewLayout(page);

    await box.evaluate((input: HTMLTextAreaElement) => input.setSelectionRange(6, 6));
    const hide = frontLiveView(page).getByRole("button", { name: "Hide keyboard" });
    await expect(hide).toBeVisible();
    await expect(hide.locator("svg")).toHaveAttribute("data-icon", "chevron-down");
    await hide.tap();
    await expect(box).not.toBeFocused();
    await expect(box).toHaveValue(DRAFT);
    await expectKeyboardDown(page);
    await expect(frontLiveView(page).getByTestId("agent-composer-footer")).toBeVisible();
    expect((await liveViewLayout(page)).threadClientHeight).toBeGreaterThan(
      keyboardUp.threadClientHeight
    );
    await attachScreen(page, testInfo, "keyboard-put-away");

    const show = frontLiveView(page).getByRole("button", { name: "Show keyboard" });
    await expect(show.locator("svg")).toHaveAttribute("data-icon", "chevron-up");
    await show.tap();
    await expect(box).toBeFocused();
    await expect(box).toHaveValue(DRAFT);
    expect(
      await box.evaluate((input: HTMLTextAreaElement) => [input.selectionStart, input.selectionEnd])
    ).toEqual([6, 6]);
    await page.keyboard.type(" now");
    await expect(box).toHaveValue(DRAFT_GONE_ON);
    try {
      await expectNewestTurnWholeOnScreen(page);
    } finally {
      await attachScreen(page, testInfo, "keyboard-back");
    }

    await frontLiveView(page).getByText("Turn 39:").tap();
    await expect(box).not.toBeFocused();
    await expect(box).toHaveValue(DRAFT_GONE_ON);
    await expectKeyboardDown(page);
    await box.tap();
    await expect(box).toBeFocused();
    await expect(box).toHaveValue(DRAFT_GONE_ON);
    await expectNewestTurnWholeOnScreen(page);

    await scrollThreadTo(page, 0);
    await frontLiveView(page).getByTestId("jump-to-latest").tap();
    await expect
      .poll(async () => {
        const layout = await liveViewLayout(page);
        return layout.threadScrollHeight - layout.threadScrollTop - layout.threadClientHeight;
      })
      .toBeLessThanOrEqual(1);

    await box.tap();
    await expect(box).toBeFocused();
    await frontLiveView(page).getByRole("button", { name: "Send" }).tap();
    await expect
      .poll(async () => (await getSentMessages()).map((sent) => sent.message))
      .toContain(DRAFT_GONE_ON);
    await expect(box).toHaveValue("");
  } finally {
    await context.close();
  }
});

test("a capped model name ends in an ellipsis on a phone, in the header and on the turn, and never forces the page to scroll sideways @phone @phone-only", async ({
  browser,
}) => {
  const longModel = capAgentStreamText(
    `anthropic/${"x".repeat(300)}`,
    AGENT_STREAM_LIMITS.modelChars
  );
  await publishAgentStreamFrame(
    planner.session_id,
    {
      frames: [assistantFrame(1, "Switching models.", false, longModel)],
      session_id: planner.session_id,
      v: 1,
    },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(`/agents/${planner.session_id}/live`);
    const pill = page.getByTestId("agent-session-model");
    const label = page.getByTestId("agent-message-model");
    await expect(pill).toBeVisible();
    await expect(label).toBeVisible();
    await expect(pill.locator("span")).toHaveAttribute("title", longModel);
    await expect(label).toHaveAttribute("title", longModel);
    const pillBox = await pill.boundingBox();
    const labelBox = await label.boundingBox();
    expect(pillBox?.width).toBeLessThanOrEqual(390);
    expect(labelBox?.width).toBeLessThanOrEqual(390);
    const widths = await page.evaluate(() => ({
      clientWidth: document.documentElement.clientWidth,
      scrollWidth: document.documentElement.scrollWidth,
    }));
    expect(widths.scrollWidth).toBe(widths.clientWidth);
  } finally {
    await context.close();
  }
});

test("on a phone the live view keeps a reasoning link's padded box off the line above @phone @phone-only", async ({
  browser,
}) => {
  const reasoning: FakeSession = {
    ...planner,
    session_id: "01a0e0c1-0000-7000-8000-0000000304a1",
  };
  await setLiveSessions([planner, reasoning]);
  await publishAgentStreamFrame(
    reasoning.session_id,
    {
      frames: [
        {
          kind: "message",
          message: {
            at: 1_000,
            id: "a1000",
            parts: [
              {
                text: "[Upper reasoning](https://example.invalid/upper)\n[Lower reasoning](https://example.invalid/lower)",
                type: "reasoning",
              },
              { text: "Both links are in the reasoning.", type: "text" },
            ],
            role: "assistant",
            streaming: false,
          },
          seq: 1,
          v: 1,
        },
      ],
      session_id: reasoning.session_id,
      v: 1,
    },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(`/agents/${reasoning.session_id}/live`);
    const body = page.getByTestId("agent-reasoning");
    await expect(body.getByRole("link", { name: "Lower reasoning" })).toBeVisible();
    await expectConsecutiveLinksClear(body, "Upper reasoning", "Lower reasoning", {
      fontSize: 12,
      lineHeight: 16,
    });
  } finally {
    await context.close();
  }
});

test("at desktop width the live view fills the main column beside the navigation and the thread is its scroller", async ({
  browser,
}) => {
  const desktop: FakeSession = { ...planner, session_id: "01a0e0c1-0000-7000-8000-000000001280" };
  await setLiveSessions([planner, desktop]);
  await publishAgentStreamFrame(desktop.session_id, longReplay(desktop.session_id), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 800, width: 1280 });
    await page.goto(`/agents/${desktop.session_id}/live`);
    await expect(page.getByText("Turn 39:")).toBeVisible();
    await expect(page.getByRole("complementary", { name: "Navigation" })).toBeVisible();
    await expectViewportBound(page);
    const layout = await liveViewLayout(page);
    expect(layout.viewBottom).toBe(layout.mainBottom - layout.mainPaddingBottom);
    expect(layout.composerBottom).toBeLessThanOrEqual(layout.footerTop);
    expect(layout.mainBottom).toBe(layout.viewportHeight);
  } finally {
    await context.close();
  }
});

test("a document-scrolling route is never capped for the keyboard, at mount or after focus and resize @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Scrolls the document.",
    title: "Doc route",
  });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const mainKeyboardStyle = () =>
    page.getByTestId("main-content").evaluate((main) => ({
      computedMaxHeight: getComputedStyle(main).maxHeight,
      customProperties: Array.from(main.style).filter((name) => name.startsWith("--")),
      inlineMaxHeight: main.style.maxHeight,
    }));
  const uncapped = { computedMaxHeight: "none", customProperties: [], inlineMaxHeight: "" };
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.addInitScript(() => {
      const viewport = window.visualViewport;
      if (viewport !== null) {
        Object.defineProperty(viewport, "height", { configurable: true, get: () => 500 });
      }
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    const composer = page.getByTestId("main-content").locator("textarea").first();
    await expect(composer).toBeVisible();
    expect(await mainKeyboardStyle()).toEqual(uncapped);

    await composer.focus();
    await page.evaluate(() => window.visualViewport?.dispatchEvent(new Event("resize")));
    expect(await mainKeyboardStyle()).toEqual(uncapped);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a forty-turn replay rebuilt into the live view, then eight live frames and a
test("a reader scrolled back into a live session's transcript keeps their place, and Jump to latest carries what arrived @phone", async ({
  browser,
}) => {
  const reading: FakeSession = { ...planner, session_id: "01a0e0c1-0000-7000-8000-00000000a001" };
  await setLiveSessions([planner, reading]);
  await publishAgentStreamFrame(
    reading.session_id,
    rebuiltReplay(reading.session_id, 0, FOLD_FRAMES),
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const jump = page.getByTestId("jump-to-latest");
  try {
    await page.goto(`/agents/${reading.session_id}/live`);
    await expect(page.getByText("Turn 39:")).toBeVisible();

    await scrollThreadTo(page, 1_200);
    await expect(jump).toHaveText("Jump to latest");

    await publishAgentStreamFrame(reading.session_id, liveTurn(1, 100, "The first answer.", false));
    await expect(jump).toHaveText("Jump to latest · 1 new");
    expect((await liveViewLayout(page)).threadScrollTop).toBe(1_200);

    await publishAgentStreamFrame(reading.session_id, liveTurn(2, 101, "Look", true));
    await publishAgentStreamFrame(reading.session_id, liveTurn(2, 102, "Looking at the", true));
    await publishAgentStreamFrame(
      reading.session_id,
      liveTurn(2, 103, "Looking at the notes.", false)
    );
    await expect(jump).toHaveText("Jump to latest · 2 new");
    expect((await liveViewLayout(page)).threadScrollTop).toBe(1_200);

    await createAgentMessage(reading.session_id, {
      body: "Someone else asks about the notes",
      delivery: "aside",
    });
    await expect(jump).toHaveText("Jump to latest · 3 new");
    expect((await liveViewLayout(page)).threadScrollTop).toBe(1_200);

    await scrollThreadTo(page, "bottom");
    await expect(jump).toHaveCount(0);
    await publishAgentStreamFrame(reading.session_id, liveTurn(3, 104, "Starting a turn.", true));
    await expect(page.getByText("Starting a turn.")).toBeVisible();
    await scrollThreadTo(page, 900);
    await publishAgentStreamFrame(
      reading.session_id,
      liveTurn(3, 105, "Starting a turn that grows", true)
    );
    await publishAgentStreamFrame(
      reading.session_id,
      liveTurn(3, 106, "Starting a turn that grows on.", true)
    );
    await expect(page.getByText("Starting a turn that grows on.")).toBeVisible();
    expect((await liveViewLayout(page)).threadScrollTop).toBe(900);

    const tool = page.getByTestId("agent-tool-call");
    await tool.evaluate((element) => element.scrollIntoView({ block: "start" }));
    const before = await topmostTurn(page);
    await tool.getByTestId("agent-tool-header").click();
    await expect(page.getByTestId("agent-tool-result")).toContainText("- the relay");
    expect(await topmostTurn(page)).toEqual(before);

    await jump.click();
    await expectNewestTurnAboveComposer(page);
    await expect(jump).toHaveCount(0);
    await publishAgentStreamFrame(
      reading.session_id,
      liveTurn(4, 107, "And the one after.", false)
    );
    await expect(page.getByText("And the one after.")).toBeVisible();
    await expectNewestTurnAboveComposer(page);

    await scrollThreadTo(page, 1_200);
    await publishAgentStreamFrame(
      reading.session_id,
      liveTurn(5, 108, "While they read back.", false)
    );
    await expect(jump).toHaveText("Jump to latest · 1 new");
    await scrollThreadTo(page, "bottom");
    await expect(jump).toHaveCount(0);
    await publishAgentStreamFrame(
      reading.session_id,
      liveTurn(6, 109, "The turn after that.", false)
    );
    await expect(page.getByText("The turn after that.")).toBeVisible();
    await expectNewestTurnAboveComposer(page);
  } finally {
    await context.close();
  }
});

test("sending a message from the live view while scrolled back takes the reader to the live end, and a refused send leaves them where they are", async ({
  browser,
}) => {
  const sender: FakeSession = { ...planner, session_id: "01a0e0c1-0000-7000-8000-00000000a002" };
  await setLiveSessions([planner, sender]);
  await publishAgentStreamFrame(sender.session_id, longReplay(sender.session_id), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${sender.session_id}/live`);
    await expect(page.getByText("Turn 39:")).toBeVisible();
    await scrollThreadTo(page, 1_200);

    const input = page.getByTestId("agent-composer").locator("textarea");
    await input.fill("try the other branch");
    await page.getByRole("button", { name: "Send" }).click();
    await expect(
      page.getByTestId("agent-thread").getByText("try the other branch", { exact: true })
    ).toBeVisible();
    await expect(page.getByTestId("agent-send-held")).toHaveCount(0);
    await expectNewestTurnAboveComposer(page);
    await expect(page.getByTestId("jump-to-latest")).toHaveCount(0);

    await scrollThreadTo(page, 1_200);
    const refuse = await refusePosts(
      page,
      `**/api/v1/agents/${sender.session_id}/messages`,
      MESSAGE_REFUSED
    );
    await input.fill("and this one is refused");
    await page.getByRole("button", { name: "Send" }).click();
    refuse();
    await expect(page.getByTestId("agent-send-error")).toBeVisible();
    const held = page.getByTestId("agent-send-held");
    await expect(held).toContainText("Your message");
    await expect(held.locator(".dispatch-markdown")).toHaveText("and this one is refused");
    expect((await liveViewLayout(page)).threadScrollTop).toBe(1_200);
  } finally {
    await context.close();
  }
});

test("opening a session, switching to another, and reloading each land the reader at the newest text with no count", async ({
  browser,
}) => {
  const first: FakeSession = {
    ...planner,
    session_id: "01a0e0c1-0000-7000-8000-00000000a003",
    title: "First",
  };
  const second: FakeSession = {
    ...planner,
    session_id: "01a0e0c1-0000-7000-8000-00000000a004",
    title: "Second",
  };
  await setLiveSessions([planner, first, second]);
  await publishAgentStreamFrame(
    first.session_id,
    rebuiltReplay(first.session_id, 0, [liveTurn(1, 41, "The first session's last word.", false)]),
    "replay"
  );
  await publishAgentStreamFrame(
    second.session_id,
    rebuiltReplay(second.session_id, 0, [
      liveTurn(2, 41, "The second session's last word.", false),
    ]),
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const jump = frontLiveView(page).getByTestId("jump-to-latest");
  try {
    await page.goto(`/agents/${first.session_id}/live`);
    await expect(page.getByText("The first session's last word.")).toBeInViewport();
    await expectNewestTurnAboveComposer(page);
    await expect(jump).toHaveCount(0);

    await scrollThreadTo(page, 1_200);
    await navigateInApp(page, `/agents/${second.session_id}/live`);
    await expect(page.getByText("The second session's last word.")).toBeInViewport();
    await expectNewestTurnAboveComposer(page);
    await expect(jump).toHaveCount(0);

    await scrollThreadTo(page, 1_200);
    await page.reload();
    await expect(page.getByText("The second session's last word.")).toBeInViewport();
    await expectNewestTurnAboveComposer(page);
    await expect(jump).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("on a phone the live view's Jump to latest covers none of the composer and changes how far the transcript scrolls not at all", async ({
  browser,
}) => {
  const phone: FakeSession = { ...planner, session_id: "01a0e0c1-0000-7000-8000-00000000a005" };
  await setLiveSessions([planner, phone]);
  await publishAgentStreamFrame(phone.session_id, longReplay(phone.session_id), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const jump = page.getByTestId("jump-to-latest");
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(`/agents/${phone.session_id}/live`);
    await expect(page.getByText("Turn 39:")).toBeVisible();
    await expect(page.getByText("Turn 0:")).toHaveCount(1);
    for (const viewport of [
      { height: 844, width: 390 },
      { height: 800, width: 1280 },
    ]) {
      await page.setViewportSize(viewport);
      await scrollThreadTo(page, "bottom");
      await expect(jump).toHaveCount(0);
      const reach = (await liveViewLayout(page)).threadScrollHeight;

      await scrollThreadTo(page, 1_200);
      await expect(jump).toBeVisible();
      await expectUncovered(jump, page.getByTestId("agent-composer"));
      expect((await liveViewLayout(page)).threadScrollHeight).toBe(reach);
      await expectViewportBound(page);
    }
  } finally {
    await context.close();
  }
});

test("a transcript shorter than the viewport shows no Jump to latest, and the control never swallows the composer's slash commands", async ({
  browser,
}) => {
  const commander: FakeSession = {
    ...planner,
    session_id: "01a0e0c1-0000-7000-8000-00000000a006",
    title: "Commander",
  };
  await setLiveSessions([planner, commander]);
  await publishAgentStreamFrame(planner.session_id, replay, "replay");
  await publishAgentStreamFrame(
    commander.session_id,
    rebuiltReplay(commander.session_id, 0, [
      {
        commands: [
          { description: "Compact the session's context", name: "compact", source: "builtin" },
        ],
        kind: "commands",
        seq: 41,
        v: 1,
      },
    ]),
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const jump = page.getByTestId("jump-to-latest");
  try {
    await page.goto(`/agents/${planner.session_id}/live`);
    await expect(page.getByTestId("agent-message-assistant")).toContainText("Checking the notes.");
    await publishAgentStreamFrame(planner.session_id, assistantFrame(4, "There are two.", false));
    await expect(page.getByText("There are two.")).toBeVisible();
    await expect(jump).toHaveCount(0);

    await page.goto(`/agents/${commander.session_id}/live`);
    await expect(page.getByText("Turn 39:")).toBeVisible();
    await scrollThreadTo(page, 1_200);
    await expect(jump).toBeVisible();
    const input = page.getByTestId("agent-composer").locator("textarea");
    await input.fill("/");
    const list = page.getByRole("listbox", { name: "Slash commands" });
    await list.getByRole("option", { name: /^\/compact/ }).click();
    await expect(input).toHaveValue("/compact ");
  } finally {
    await context.close();
  }
});

test("a rebuilt transcript keeps a scrolled-back reader on the turn they were reading", async ({
  browser,
}) => {
  const kept: FakeSession = { ...planner, session_id: "01a0e0c1-0000-7000-8000-00000000a007" };
  await setLiveSessions([planner, kept]);
  await publishAgentStreamFrame(kept.session_id, longReplay(kept.session_id), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const jump = page.getByTestId("jump-to-latest");
  try {
    await page.goto(`/agents/${kept.session_id}/live`);
    await expect(page.getByText("Turn 39:")).toBeVisible();

    await page
      .getByText("Turn 12:")
      .evaluate((element) => element.scrollIntoView({ block: "start" }));
    await expect(jump).toHaveText("Jump to latest");
    const before = await topmostTurn(page);
    const reach = (await liveViewLayout(page)).threadScrollHeight;

    await rebuildThroughResubscribe(
      kept.session_id,
      rebuiltReplay(kept.session_id, 8, [
        liveTurn(1, 41, "Written while they were away.", false),
        liveTurn(2, 42, "And the one after it.", false),
      ])
    );
    await expect(page.getByText("Written while they were away.")).toBeVisible();

    await expect(page.getByText("Turn 7:")).toBeVisible();
    expect((await liveViewLayout(page)).threadScrollHeight).toBeGreaterThan(reach);

    const after = await topmostTurn(page);
    expect(after.id).toBe(before.id);
    expect(Math.abs(after.top - before.top)).toBeLessThanOrEqual(1);
    await expect(jump).toHaveText("Jump to latest · 2 new");
  } finally {
    await context.close();
  }
});

test("a smaller replay keeps the reader's turn when the session no longer replays it", async ({
  browser,
}) => {
  const dropped: FakeSession = { ...planner, session_id: "01a0e0c1-0000-7000-8000-00000000a008" };
  await setLiveSessions([planner, dropped]);
  await publishAgentStreamFrame(dropped.session_id, longReplay(dropped.session_id), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${dropped.session_id}/live`);
    await expect(page.getByText("Turn 39:")).toBeVisible();
    await page
      .getByText("Turn 12:")
      .evaluate((element) => element.scrollIntoView({ block: "start" }));
    await expect(page.getByTestId("jump-to-latest")).toHaveText("Jump to latest");
    const before = await topmostTurn(page);

    await rebuildThroughResubscribe(
      dropped.session_id,
      rebuiltReplay(dropped.session_id, 20, [liveTurn(1, 41, "New after the drop.", false)])
    );
    await expect(page.getByText("New after the drop.")).toBeVisible();
    await expect(page.getByText("Turn 12:")).toBeVisible();
    const after = await topmostTurn(page);
    expect(after.id).toBe(before.id);
    expect(Math.abs(after.top - before.top)).toBeLessThanOrEqual(1);
    await expect(page.getByTestId("jump-to-latest")).toHaveText("Jump to latest · 1 new");
  } finally {
    await context.close();
  }
});

test("a rebuilt transcript leaves a reader who was at the live end at the live end, and still sees their next scroll back", async ({
  browser,
}) => {
  const held: FakeSession = { ...planner, session_id: "01a0e0c1-0000-7000-8000-00000000a009" };
  await setLiveSessions([planner, held]);
  await publishAgentStreamFrame(held.session_id, longReplay(held.session_id), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const jump = page.getByTestId("jump-to-latest");
  try {
    await page.goto(`/agents/${held.session_id}/live`);
    await expect(page.getByText("Turn 39:")).toBeVisible();
    await expectNewestTurnAboveComposer(page);
    await expect(jump).toHaveCount(0);

    await rebuildThroughResubscribe(
      held.session_id,
      rebuiltReplay(held.session_id, 8, [
        liveTurn(1, 41, "Written while they were away.", false),
        liveTurn(2, 42, "And the one after it.", false),
      ])
    );
    await expect(page.getByText("And the one after it.")).toBeVisible();

    await expect(page.getByText("Turn 7:")).toBeVisible();
    await expectNewestTurnAboveComposer(page);
    await expect(jump).toHaveCount(0);

    await publishAgentStreamFrame(held.session_id, liveTurn(3, 43, "And then this one.", false));
    await expect(page.getByText("And then this one.")).toBeVisible();
    await expectNewestTurnAboveComposer(page);
    await expect(jump).toHaveCount(0);

    await scrollThreadTo(page, 1_000);
    await expect(jump).toHaveText("Jump to latest");
    expect((await liveViewLayout(page)).threadScrollTop).toBe(1_000);
  } finally {
    await context.close();
  }
});
// SLOW(>=2s): opening a live session with forty turns and walking every Tab stop on the page.
test("the agent thread viewport makes no unnamed Tab stop @firefox", async ({ browser }) => {
  const session: FakeSession = {
    ...planner,
    session_id: "01a0e0c1-0000-7000-8000-00000000a010",
  };
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    session.session_id,
    rebuiltReplay(session.session_id, 0, FOLD_FRAMES),
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 720, width: 1280 });
    await page.goto(`/agents/${session.session_id}/live`);
    await expect(page.getByText("Turn 39:")).toBeVisible();
    const thread = page.getByTestId("agent-thread");
    await expect(thread, "the agent thread viewport is not drawn").toBeVisible();
    await expect(
      thread.getByRole("button").first(),
      "the agent thread viewport holds no control"
    ).toBeVisible();
    await expectRunsPast(thread, "the agent thread viewport", { axis: "y" });

    const stops = await walkTabStops(page, { bound: 300 });
    expectNoUnnamedScrollStop({ "agent thread viewport at 1280": stops });
  } finally {
    await context.close();
  }
});
// SLOW(>=2s): opening a live session, streaming twenty lines into its open tool call arguments
test("a tool call's arguments that stream in past their box are a Tab stop with a name @firefox", async ({
  browser,
  browserName,
}) => {
  const session: FakeSession = {
    ...planner,
    session_id: "01a0e0c1-0000-7000-8000-00000000a011",
  };
  const toolFrame = (seq: number, argsText: string, streaming: boolean) => ({
    kind: "message",
    message: {
      at: 2_000,
      id: "a2000",
      parts: [
        {
          argsText,
          toolCallId: TOOL_CALL_ID,
          toolName: "read",
          type: "tool-call",
        },
      ],
      role: "assistant",
      streaming,
    },
    seq,
    v: 1,
  });
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    session.session_id,
    { frames: [toolFrame(1, "line 1", true)], session_id: session.session_id, v: 1 },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 720, width: 1280 });
    await page.goto(`/agents/${session.session_id}/live`);
    const tool = page.getByTestId("agent-tool-call");
    await expect(tool, "the live tool call is not drawn").toBeVisible();
    await tool.getByTestId("agent-tool-header").click();
    await tool.getByRole("button", { name: "raw" }).click();

    const args = tool.locator("pre");
    await expect(args, "the tool call arguments box is not drawn").toHaveCount(1);
    await expect(args, "the tool call arguments box is not drawn").toBeVisible();
    await expect(
      args.locator("a, button, input, select, textarea, [tabindex]"),
      "the tool call arguments box holds a control"
    ).toHaveCount(0);
    const expectFitsUnnamed = async (when: string): Promise<void> => {
      await expectRunsPast(args, `the tool call arguments box ${when}`, {
        axis: "either",
        runsPast: false,
      });
      await expect(args, `the tool call arguments box is named ${when}`).not.toHaveAttribute(
        "aria-label",
        /.+/
      );
      await expect(args, `the tool call arguments box takes a role ${when}`).not.toHaveAttribute(
        "role",
        /.+/
      );
    };
    await expectFitsUnnamed("with its first line");

    const FILLS = 15;
    const LINES = 20;
    let text = "line 1";
    const streamTo = async (last: number): Promise<void> => {
      for (let line = text.split("\n").length + 1; line <= last; line += 1) {
        text = `${text}\nline ${line}`;
        await publishAgentStreamFrame(session.session_id, toolFrame(line, text, line < LINES));
        await expect(args).toContainText(`line ${line}`);
      }
    };
    await streamTo(FILLS);
    await expectFitsUnnamed(`with ${FILLS} lines, filled to its brim`);
    await nextFrames(page);
    await streamTo(LINES);

    await expectRunsPast(args, "the tool call arguments box after streaming", { axis: "y" });
    await expect(
      args.locator("a, button, input, select, textarea, [tabindex]"),
      "the tool call arguments box holds a control after streaming"
    ).toHaveCount(0);

    const stops = await walkTabStops(page, { bound: 300 });
    if (browserName === "firefox") {
      await expectBoxIsNamedStop(stops, args, "the tool call arguments box");
    }
    expectNoUnnamedScrollStop({ "streaming tool call arguments at 1280": stops });
    await expect(args).toHaveRole("region");
    await expect(args).toHaveAccessibleName("Raw arguments");
  } finally {
    await context.close();
  }
});
