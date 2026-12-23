import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamImagePiece,
} from "@legion/contracts";
import { expect, type Locator, type Page } from "@playwright/test";
import { MIN_PANE_WIDTH } from "../web/src/features/agent-view/workspace-width";
import {
  BESIDE_SESSION_ID,
  CHILD_ROWS,
  CHILD_TRANSCRIPT,
  PARTS_IMAGE,
  PARTS_PICTURE,
  PARTS_SESSION_ID,
  type PartsConversation,
  partsConversation,
  SHELL_LINE,
  SHELL_REPORT,
} from "./agent-view-parts.frames";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  baseUrl,
  createAgentMessage,
  publishAgentStreamFrame,
  publishAgentStreamHistory,
  replyToMessageDelivery,
  userHeaders,
} from "./api";
import { settledValue } from "./settled";

/** Under Chromium's capture limit. */
const TALLEST_VIEWPORT = 16_000;

/** No `last_seen`: the fake Envoy stamps each read with its own time, so neither ages while a row
 *  runs. */
export const PARTS_SESSIONS: readonly FakeSession[] = [
  {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/parts",
    machine_id: "parts-host",
    roles: [],
    session_id: PARTS_SESSION_ID,
    title: "Parts",
  },
  {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/beside",
    machine_id: "parts-host",
    roles: [],
    session_id: BESIDE_SESSION_ID,
    title: "Beside",
  },
];

export function replayOf(sessionId: string, frames: readonly AgentStreamFrame[]) {
  return { frames, session_id: sessionId, v: AGENT_STREAM_PROTOCOL };
}

const BESIDE_FRAMES: readonly AgentStreamFrame[] = [
  {
    kind: "message",
    message: {
      at: 1_000,
      id: "beside-u1",
      parts: [{ text: "Watch the deploy.", type: "text" }],
      role: "user",
      streaming: false,
    },
    seq: 1,
    v: AGENT_STREAM_PROTOCOL,
  },
  {
    kind: "message",
    message: {
      at: 2_000,
      id: "beside-a1",
      parts: [{ text: "The deploy is green.", type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq: 2,
    v: AGENT_STREAM_PROTOCOL,
  },
];

export async function seedParts(
  conversation: PartsConversation,
  subagents: "one" | "several",
  others: readonly FakeSession[] = []
): Promise<void> {
  await setLiveSessions([...others, ...PARTS_SESSIONS]);
  await publishAgentStreamFrame(
    PARTS_SESSION_ID,
    replayOf(PARTS_SESSION_ID, [
      ...conversation.running,
      conversation.turn,
      conversation.plan,
      subagents === "one" ? conversation.oneRunning : conversation.severalRunning,
    ]),
    "replay"
  );
  await publishAgentStreamFrame(
    BESIDE_SESSION_ID,
    replayOf(BESIDE_SESSION_ID, BESIDE_FRAMES),
    "replay"
  );
  await publishAgentStreamHistory(PARTS_SESSION_ID, CHILD_TRANSCRIPT, CHILD_ROWS);
  const piece: AgentStreamImagePiece = {
    frames: [],
    image: { data: PARTS_PICTURE },
    kind: "history",
    session_id: PARTS_SESSION_ID,
    v: AGENT_STREAM_PROTOCOL,
  };
  // `publishAgentStreamHistory` writes a page of turns alone, and the image's answer carries
  // `image`; the hook stores the bytes it is posted unread.
  const hook = new URL(`/api/v1/agents/${PARTS_SESSION_ID}/stream/_test/publish`, baseUrl);
  hook.search = new URLSearchParams({ as: "history", before: PARTS_IMAGE.cursor }).toString();
  const response = await fetch(hook, {
    body: JSON.stringify(piece),
    headers: { "Content-Type": "application/json", ...(await userHeaders()) },
    method: "POST",
  });
  if (!response.ok) {
    throw new Error(
      `the image's history hook answered ${response.status}: ${await response.text()}`
    );
  }
}

export function partsView(page: Page): Locator {
  return page.locator(`[data-testid="agent-live-view"][data-session-id="${PARTS_SESSION_ID}"]`);
}

export function callOf(page: Page, toolCallId: string): Locator {
  return partsView(page).getByTestId("agent-thread").locator(`[data-tool-call-id="${toolCallId}"]`);
}

export async function expectPartsDrawn(page: Page, conversation: PartsConversation): Promise<void> {
  const rows = partsView(page).getByTestId("agent-thread").locator("[data-message-id]");
  await expect
    .poll(
      () =>
        rows.evaluateAll((elements) => elements.map((row) => row.getAttribute("data-message-id"))),
      { message: "the parts session's thread draws a row of each message of its replay" }
    )
    .toEqual(expect.arrayContaining([...conversation.rowIds]));
  await expect
    .poll(
      () =>
        partsView(page).evaluate((view) =>
          [...view.querySelectorAll('[data-testid="agent-image"]')].every((picture) => {
            const image = picture.querySelector("img");
            return image?.complete === true && image.naturalWidth > 0;
          })
        ),
      { message: "each picture of the parts session's thread has drawn its bytes" }
    )
    .toBe(true);
}

export function viewWidth(page: Page): Promise<number> {
  return partsView(page).evaluate((view) => view.getBoundingClientRect().width);
}

/** At the projects' 1280 px the panes' area holds less than two panes, so the viewport widens
 *  first. */
export async function openPartsPane(page: Page): Promise<void> {
  const viewport = page.viewportSize();
  if (viewport === null) throw new Error("the page has no viewport to widen");
  await page.setViewportSize({ height: viewport.height, width: 1_600 });
  await page.goto(`/agents/${BESIDE_SESSION_ID}/live?beside=${PARTS_SESSION_ID}`);
  const divider = page.getByTestId("agent-pane-divider");
  await expect(divider).toBeVisible();
  const box = await divider.boundingBox();
  if (box === null) throw new Error("the line between the panes has no box");
  const y = box.y + box.height / 2;
  await page.mouse.move(box.x + box.width / 2, y);
  await page.mouse.down();
  await page.mouse.move(box.x + box.width / 2 + 2_000, y, { steps: 4 });
  await page.mouse.up();
  await expect
    .poll(async () => Math.round(await viewWidth(page)), {
      message: "the parts session's pane is as narrow as a pane goes",
    })
    .toBe(MIN_PANE_WIDTH);
}

/** The thread scrolls inside the viewport (`routeFillsViewport`), so a full-page picture would
 *  hold only what is in view. */
export async function fitWholeThread(page: Page): Promise<void> {
  const viewport = page.viewportSize();
  if (viewport === null) throw new Error("the page has no viewport to grow");
  const thread = partsView(page).getByTestId("agent-thread");
  let height = viewport.height;
  for (let read = 0; read < 5; read += 1) {
    const overflow = await settledValue("the parts thread's height past its box", () =>
      thread.evaluate((box) => box.scrollHeight - box.clientHeight)
    );
    if (overflow <= 0) return;
    height = Math.min(TALLEST_VIEWPORT, height + overflow);
    await page.setViewportSize({ height, width: viewport.width });
    if (height === TALLEST_VIEWPORT) break;
  }
  throw new Error(`the parts thread still scrolls in a viewport ${height} px tall`);
}

export async function seedWithShell(subagents: "one" | "several"): Promise<PartsConversation> {
  await setLiveSessions([...PARTS_SESSIONS]);
  const asked = await createAgentMessage(PARTS_SESSION_ID, { body: SHELL_LINE, delivery: "steer" });
  const conversation = partsConversation(Date.now(), asked.id);
  await seedParts(conversation, subagents);
  await replyToMessageDelivery(
    asked.id,
    { attempt: 1, body: SHELL_REPORT },
    { id: PARTS_SESSION_ID, kind: "session" }
  );
  return conversation;
}

export async function openParts(page: Page, conversation: PartsConversation): Promise<void> {
  await page.goto(`/agents/${PARTS_SESSION_ID}/live`);
  await expectPartsDrawn(page, conversation);
}

/** At the projects' 1280 px the navigation leaves the view under the pane's 768 px. */
export async function widen(page: Page, width = 1_600): Promise<void> {
  const viewport = page.viewportSize();
  if (viewport === null) throw new Error("the page has no viewport to widen");
  await page.setViewportSize({ height: viewport.height, width });
}

/** The fold of a call's header: the header's one control. */
export function toolFold(call: Locator): Locator {
  return call.getByTestId("agent-tool-header").getByRole("button");
}
