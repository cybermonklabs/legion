/** What the rows of the live view's parts page share (`e2e/agent-view-parts.e2e.ts`, and the parts
 *  rows of `e2e/visual.e2e.ts`): the sessions, the seed of their replays and of the image's bytes,
 *  the page's view of the parts session alone or in a 390 px pane of a split view, and the
 *  viewport that holds its whole thread for a picture.
 *
 *  Nothing here reaches `./psql`, which the visual layer's container does not hold: `./agents` and
 *  `./api` reach the fake Envoy and the server's test hooks over HTTP alone.
 *
 *  What the page draws is read through these hooks, which the view gives each part:
 *  - `[data-tool-call-id="<toolCallId>"]`: the element that draws one call, of any kind, and
 *    inside it the call's header, `[data-testid="agent-tool-header"]`, or its row: a to-do
 *    update's `[data-testid="agent-plan-row"]`, and each subagent's
 *    `[data-testid="agent-subagent-row"][data-subagent-id="<id>"]`;
 *  - `[data-testid="agent-tool-group-toggle"]`: the line a run of calls folds under;
 *  - `[data-testid="agent-activity-pane"]`, and the pills `[data-testid="agent-todo-pill"]` and
 *    `[data-testid="agent-subagents-pill"]`, whose list opens below 768 px as the sheet
 *    `[data-testid="agent-activity-sheet"]`, the package's Dialog in the page's body: where the
 *    view pins the to-do list and the subagents;
 *  - `[data-testid="agent-subagent-page"]` and `[data-testid="agent-subagent-read-only"]`: a
 *    subagent's own page and the bar in the message box's place while it is open. */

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
} from "./agent-view-parts.frames";
import { type FakeSession, setLiveSessions } from "./agents";
import { baseUrl, publishAgentStreamFrame, publishAgentStreamHistory, userHeaders } from "./api";
import { settledValue } from "./settled";

/** The tallest viewport a picture of the whole thread takes, under Chromium's capture limit. */
const TALLEST_VIEWPORT = 16_000;

/** The parts session, and the session the split view shows beside it. No `last_seen`: the fake
 *  Envoy stamps each read with its own time, so neither ages while a row runs. */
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

/** A replay as the session answers the relay's replay request. */
export function replayOf(sessionId: string, frames: readonly AgentStreamFrame[]) {
  return { frames, session_id: sessionId, v: AGENT_STREAM_PROTOCOL };
}

/** The session beside the parts session: one exchange, so its pane is no empty view. */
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

/**
 * Lists both sessions (beside `others`, which a caller keeps listed) and sets what each answers
 * its replay with: the parts session the first state of `conversation`, with its `turn`, `plan`
 * and `subagents` frames in the replay's tail, as a publisher keeps them; the image's one piece,
 * answered on a history request for its cursor; and ChronicPerch's own rows, on one for its
 * transcript's.
 */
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
  // The history hook stores the bytes it is posted unread, which `publishAgentStreamHistory`
  // cannot post: it writes a page of turns alone, and the image's answer carries `image`.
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

/** The parts session's live view, whichever pane holds it. */
export function partsView(page: Page): Locator {
  return page.locator(`[data-testid="agent-live-view"][data-session-id="${PARTS_SESSION_ID}"]`);
}

/** The element that draws the call `toolCallId` in the parts session's thread. */
export function callOf(page: Page, toolCallId: string): Locator {
  return partsView(page).getByTestId("agent-thread").locator(`[data-tool-call-id="${toolCallId}"]`);
}

/** Waits until the thread draws a row of each message the first state's replay holds, and every
 *  picture in it has drawn its bytes: the scope every row's reading of the parts stands on. A
 *  picture holds a loaded `img` only once its bytes are drawn, so one that drew its failed state
 *  fails the wait. */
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

/** The width the parts session's view is drawn at now. */
export function viewWidth(page: Page): Promise<number> {
  return partsView(page).evaluate((view) => view.getBoundingClientRect().width);
}

/**
 * Opens the split view with the parts session in the right pane and drags the line between the
 * panes as far right as it goes, which leaves the right pane at `MIN_PANE_WIDTH`
 * (`paneWidths` in `web/src/features/agent-view/workspace-width.ts`). The viewport is widened
 * first: at the projects' 1280 px the panes' area holds less than two panes.
 */
export async function openPartsPane(page: Page): Promise<void> {
  const viewport = page.viewportSize();
  if (viewport === null) throw new Error("the page has no viewport to widen");
  await page.setViewportSize({ height: viewport.height, width: 1_600 });
  await page.goto(`/agents/${BESIDE_SESSION_ID}/live?beside=${PARTS_SESSION_ID}`);
  const divider = page.getByTestId("agent-pane-divider");
  await expect(divider).toBeVisible();
  // The wait above drew the element, and a drawn element has a box, so the box is there.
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

/**
 * Grows the viewport, at its width, until the parts session's thread holds its whole height and
 * no longer scrolls, so one picture holds every part. The thread fills the viewport and scrolls
 * inside it (`routeFillsViewport`), so a full-page picture would hold only what is in view.
 */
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
