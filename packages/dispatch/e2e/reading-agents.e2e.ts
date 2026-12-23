/**
 * The reading list's walk (`e2e/reading-rows.ts`) over the agents' world: the
 * two surfaces of the Agents page that show a stored message, the text and reasoning in a live
 * turn, the heading and body of a live event, the header's line quoting the session's answer to
 * a switch, and the viewer's own message the live view holds while Dispatch has not made it.
 * Each row puts `readingText` where its surface shows it and holds that surface to R6.
 *
 * The event heading and body show the characters as written and link nothing. The other hosts
 * allow links (`ReferenceHost` "record"): none sits inside a link or button. A live turn and
 * a message Dispatch has not made yet are not records of the reference graph. They cannot
 * resolve `#id`, but the other forms draw as they do in a stored body. The session's answer to
 * a switch is a message on no issue and belongs to no document, so its `#id` names nothing either.
 *
 * An Agents row shows a message sent to its session on an issue and one sent to it alone, on no
 * issue, which is each row's `direct-message` arm: such a message, and a reply to it, is a
 * record of no document, so its `#id` names nothing, and its driver holds the other five forms.
 *
 * The text names the session whose row and live view show it as its party, which is the one
 * session the reading world lists.
 *
 * @stack real the Agents rows write a message and a session's reply and read back what the server
 * stored and threaded, for a session the fake registry lists, and the live rows open on a view the
 * relay builds from the session's replay; every key and address reads the title the server holds
 * for its issue
 */
import type { Comment } from "../web/src/api/types";
import { agentRow, getSentMessages } from "./agents";
import {
  createDirectPost,
  createComment,
  listAgentComments,
  publishAgentStreamFrame,
  replyToCommentDelivery,
  replyToDirectPost,
} from "./api";
import { frontLiveView } from "./live-views";
import {
  expectReadsReferences,
  READING_SESSION_ID,
  readingText,
  seedReadingWorld,
} from "./reading-rows";
import { DIRECT_POST_REFUSED, refusePosts } from "./sends";
import { expect, type Locator, type Page, test } from "./test";

async function openReadingRow(page: Page): Promise<Locator> {
  await page.goto("/agents");
  const row = agentRow(page, READING_SESSION_ID);
  const toggle = row.locator("[data-agent-toggle]");
  await toggle.click();
  await expect(toggle).toHaveAttribute("aria-expanded", "true");
  return row;
}

function messageTheSession(issue: string, body: string) {
  return createComment(issue, {
    body,
    delivery: "aside",
    mentions: [{ target: `session:${READING_SESSION_ID}` }],
  });
}
async function replayTurn(
  parts: readonly { text: string; type: "reasoning" | "text" }[],
  eventId?: `e:${string}`
) {
  await publishAgentStreamFrame(
    READING_SESSION_ID,
    {
      frames: [
        {
          kind: "message",
          message: {
            at: 1_000,
            id: eventId ?? "a1000",
            parts,
            role: eventId === undefined ? "assistant" : "user",
            streaming: false,
          },
          seq: 1,
          v: 1,
        },
      ],
      session_id: READING_SESSION_ID,
      v: 1,
    },
    "replay"
  );
}

// SLOW(>=2s): the reading world's listener and API writes, a message and the session's reply to
test("agents-row-reply: a row's reply turn draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const asked = await messageTheSession(world.host.key, "What should I read next?");
  const reply = (await replyToCommentDelivery(
    asked.id,
    { attempt: 1, body: readingText(world) },
    { id: READING_SESSION_ID, kind: "session" }
  )) as Comment;
  const row = await openReadingRow(page);
  const body = row.locator(`li[data-reply][data-turn="comment:${reply.id}"] div.dispatch-markdown`);
  await expectReadsReferences(body, world, "link");
});

// SLOW(>=2s): the reading world's listener and API writes and a message, then the Agents page's
test("agents-row-message: a row's targeted message card draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const sent = await messageTheSession(world.host.key, readingText(world));
  const row = await openReadingRow(page);
  const body = row.locator(`li[data-turn="comment:${sent.id}"] div.dispatch-markdown`);
  await expectReadsReferences(body, world, "link");
});

function messageTheSessionAlone(body: string) {
  return createDirectPost(READING_SESSION_ID, { body, delivery: "aside" });
}

// SLOW(>=2s): the reading world's listener and API writes, a message to the session and its
test("agents-row-reply/direct-message: a row's reply to a message sent on no issue draws every form but a question id through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const asked = await messageTheSessionAlone("What should I read next?");
  const reply = (await replyToDirectPost(
    asked.id,
    { attempt: 1, body: readingText(world) },
    { id: READING_SESSION_ID, kind: "session" }
  )) as Comment;
  const row = await openReadingRow(page);
  const body = row.locator(`li[data-reply][data-turn="comment:${reply.id}"] div.dispatch-markdown`);
  await expectReadsReferences(body, world, "link");
});

// SLOW(>=2s): the reading world's listener and API writes and a message to the session, then
test("agents-row-message/direct-message: a row's message sent on no issue draws every form but a question id through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const sent = await messageTheSessionAlone(readingText(world));
  const row = await openReadingRow(page);
  const body = row.locator(`li[data-turn="comment:${sent.id}"] div.dispatch-markdown`);
  await expectReadsReferences(body, world, "link");
});

// SLOW(>=2s): the reading world's listener and API writes and the session's replay, then the
test("agent-turn-text: a live turn's text part draws every form but a question id through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await replayTurn([{ text: readingText(world), type: "text" }]);
  await page.goto(`/agents/${READING_SESSION_ID}/live`);
  const turn = frontLiveView(page).getByTestId("agent-message-assistant");
  await expectReadsReferences(turn.locator("div.dispatch-markdown"), world, "link");
});

// SLOW(>=2s): the reading world's listener and API writes and the session's replay, then the
test("agent-turn-reasoning: a live turn's reasoning draws every form but a question id through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await replayTurn([
    { text: readingText(world), type: "reasoning" },
    { text: "Reading both now.", type: "text" },
  ]);
  await page.goto(`/agents/${READING_SESSION_ID}/live`);
  const reasoning = frontLiveView(page).getByTestId("agent-reasoning");
  await reasoning.getByTestId("agent-reasoning-toggle").click();
  await expectReadsReferences(reasoning, world, "link");
});

// SLOW(>=2s): the reading world, a replayed event, and a reload to read the event again.
test("agent-event-words: the live event heading and body keep their literal characters after reload", async ({
  page,
}) => {
  const words = readingText(await seedReadingWorld());
  const source = `**Runtime source:** ${words}`;
  const preview = `${words}\nOne\nTwo\nThree\nFour\nFive`;
  const body = `${preview}\nFull event tail.`;
  await replayTurn(
    [
      { text: source, type: "text" },
      { text: body, type: "text" },
    ],
    "e:omp:reading"
  );
  await page.goto(`/agents/${READING_SESSION_ID}/live`);
  const event = frontLiveView(page).getByTestId("agent-message-event");
  const sender = event.getByTestId("agent-event-source");
  const shown = event.getByTestId("agent-event-body");
  const toggle = event.getByRole("button");
  await toggle.click();
  await expect(shown).toContainText("Full event tail.");

  await page.reload();
  await expect(toggle).toHaveAttribute("aria-expanded", "false");
  expect(await sender.textContent()).toBe(source);
  expect(await shown.textContent()).toBe(`${preview}…`);
  await toggle.click();
  await expect(toggle).toHaveAttribute("aria-expanded", "true");
  expect(await shown.textContent()).toBe(body);
  await expect(event.locator("a")).toHaveCount(0);
});

const MODEL = "anthropic/model-a";
const SWITCHED_MODEL = "anthropic/model-b";

async function replaySettings() {
  await publishAgentStreamFrame(
    READING_SESSION_ID,
    {
      frames: [
        {
          kind: "settings",
          model: MODEL,
          models: [MODEL, SWITCHED_MODEL],
          reported: true,
          seq: 1,
          thinking: { level: "auto", levels: ["auto", "high"] },
          v: 1,
        },
        {
          commands: [
            { description: "Switch the session's model", name: "model", source: "builtin" },
            { description: "Set the thinking level", name: "effort", source: "builtin" },
          ],
          kind: "commands",
          seq: 2,
          v: 1,
        },
      ],
      session_id: READING_SESSION_ID,
      v: 1,
    },
    "replay"
  );
}

async function sentDelivery(body: string): Promise<{ attempt: number; id: string }> {
  let found: { attempt: number; id: string } | undefined;
  await expect
    .poll(async () => {
      const frame = (await getSentMessages()).find((sent) => sent.message === body);
      const stored = (await listAgentComments(READING_SESSION_ID)).find(
        (row) => row.body === body
      );
      if (frame === undefined || stored === undefined) return false;
      const { delivery } = JSON.parse(String(frame.payload)) as { delivery: { attempt: number } };
      found = { attempt: delivery.attempt, id: stored.id };
      return true;
    })
    .toBe(true);
  if (found === undefined) throw new Error(`setup: the page sent the session no ${body}`);
  return found;
}

// SLOW(>=2s): the reading world's listener and API writes and the session's replay, then the
test("session-switch-answer: the header's line after a model switch draws every form but a question id of the session's answer through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await replaySettings();
  await page.goto(`/agents/${READING_SESSION_ID}/live`);
  const model = page.getByRole("combobox", { name: "Model" });
  await expect(model).toHaveValue(MODEL);

  await model.selectOption(SWITCHED_MODEL);
  const status = page.getByRole("status").and(page.getByTestId("agent-switch-status"));
  await expect(status).toHaveText(`Switching model to ${SWITCHED_MODEL}…`);
  const delivery = await sentDelivery(`/model ${SWITCHED_MODEL}`);
  await replyToDirectPost(
    delivery.id,
    { attempt: delivery.attempt, body: readingText(world) },
    { id: READING_SESSION_ID, kind: "session" }
  );
  await expect(status).toContainText("The session answered:");

  await expectReadsReferences(status.locator(".dispatch-markdown"), world, "link");
});

// SLOW(>=2s): the reading world's listener and API writes and the session's replay, then the
test("agent-held-send: the live view's held message draws every form but a question id of the viewer's draft through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await replayTurn([{ text: "Ready for the next step.", type: "text" }]);
  const refuse = await refusePosts(
    page,
    `**/api/v1/agents/${READING_SESSION_ID}/comments`,
    DIRECT_POST_REFUSED
  );
  await page.goto(`/agents/${READING_SESSION_ID}/live`);
  const view = frontLiveView(page);
  await expect(view.getByTestId("agent-message-assistant")).toContainText(
    "Ready for the next step."
  );

  await view.getByTestId("agent-composer").locator("textarea").fill(readingText(world));
  await view.getByRole("button", { name: "Send" }).click();
  const held = view.getByTestId("agent-send-held");
  await expect(held.getByRole("status")).toHaveText("Sending…");
  await expectReadsReferences(held.locator(".dispatch-markdown"), world, "link");

  refuse();
  await expect(held.getByTestId("agent-send-error")).toBeVisible();
  await expectReadsReferences(held.locator(".dispatch-markdown"), world, "link");
});
