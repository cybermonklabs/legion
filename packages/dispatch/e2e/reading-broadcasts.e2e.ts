/** @stack real each row writes a broadcast or a recipient's reply through the API and reads it back
 * on the broadcast's page, the Broadcasts list or the Agents page; the issue titles and the session
 * name those texts draw come from the server's summaries and the fake listener's registry, and the
 * send row reads the strip the page keeps after Dispatch refuses the send
 */
import { BROADCAST_REFUSED, refuseBroadcasts } from "./agents";
import { createBroadcast, replyToMessageDelivery } from "./api";
import {
  expectReadsReferences,
  READING_SESSION_ID,
  READING_SESSION_TITLE,
  readingText,
  seedReadingWorld,
} from "./reading-rows";
import { RENDERED_BODY } from "./reference-surfaces";
import { expect, test } from "./test";

async function broadcastToReadingSession(body: string) {
  const sent = await createBroadcast({
    body,
    delivery: "steer",
    session_ids: [READING_SESSION_ID],
  });
  expect(sent.excluded).toEqual([]);
  return sent;
}

// SLOW(>=2s): the reading world, a broadcast sent and answered, and the broadcast's page drawn
test("broadcast-recipient-reply: a recipient's reply on the broadcast's page draws every form but a question id through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const sent = await broadcastToReadingSession("Report status.");
  const [recipient] = sent.recipients ?? [];
  if (recipient === undefined) throw new Error("setup: the broadcast reached no recipient");
  await replyToMessageDelivery(
    recipient.message.id,
    { attempt: 1, body: `${readingText(world)}\n\nThe window opens at 2026-03-08T06:30:00Z.` },
    { id: READING_SESSION_ID, kind: "session" }
  );

  await page.goto(`/agents/broadcasts/${sent.id}`);
  const row = page
    .getByRole("region", { name: "Broadcast" })
    .getByRole("article", { name: READING_SESSION_TITLE });
  const body = row.locator(RENDERED_BODY);
  await expectReadsReferences(body, world, "link");
  await expect(body.locator('time[datetime="2026-03-08T06:30:00Z"]')).toBeVisible();
});

// SLOW(>=2s): the reading world, a broadcast sent, and the broadcast's page drawn with each
test("broadcast-sent-body: the broadcast's body under its page's heading draws every form but a question id through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const sent = await broadcastToReadingSession(
    `${readingText(world)}\n\nThe window opens at 2026-03-08T06:30:00Z.`
  );

  await page.goto(`/agents/broadcasts/${sent.id}`);
  const body = page
    .getByRole("region", { name: "Broadcast" })
    .locator("header")
    .locator(RENDERED_BODY);
  await expectReadsReferences(body, world, "link");
  await expect(body).toContainText("The window opens at 2026-03-08T06:30:00Z.");
  await expect(body.locator('time[datetime="2026-03-08T06:30:00Z"]')).toHaveCount(0);
});

// SLOW(>=2s): the reading world, the Agents page drawn, a recipient ticked, the text typed and
test("broadcast-send-row: a send's row on the Agents page draws every form but a question id through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await refuseBroadcasts(page);
  await page.goto("/agents");
  await page
    .getByRole("checkbox", { name: `Select ${READING_SESSION_TITLE} for broadcast` })
    .check();
  const composer = page.getByRole("region", { name: "Broadcast" });
  await composer.getByRole("textbox", { name: "Broadcast message" }).fill(readingText(world));
  await composer.getByRole("button", { name: "Send to 1" }).click();

  const row = page.getByRole("region", { name: "Sends" }).getByRole("listitem");
  await expect(row.getByRole("status")).toHaveText(
    `Could not send to 1 agent: ${BROADCAST_REFUSED}`
  );
  await expectReadsReferences(row.locator("[data-markdown-preview]"), world, "link");
});

test("broadcasts-list-body: a Broadcasts row's one-line body draws every form but a question id as a name inside the row's link", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const sent = await broadcastToReadingSession(
    `The window opens at 2026-03-08T06:30:00Z. ${readingText(world)}`
  );
  expect(sent.author.kind).toBe("user");
  const [recipient] = sent.recipients ?? [];
  if (recipient === undefined) throw new Error("setup: the broadcast reached no recipient");
  await replyToMessageDelivery(
    recipient.message.id,
    { attempt: 1, body: "I can join at 2026-03-08T06:30:00Z." },
    { id: READING_SESSION_ID, kind: "session" }
  );

  await page.goto("/agents/broadcasts");
  const row = page.getByRole("region", { name: "Broadcasts" }).getByRole("listitem");
  const preview = row.locator("[data-markdown-preview]");
  await expectReadsReferences(preview, world, "inert");
  await expect(preview).toContainText("2026-03-08T06:30:00Z");
  await expect(preview.locator('time[datetime="2026-03-08T06:30:00Z"]')).toHaveCount(0);

  await row.getByRole("link", { name: /answered/ }).click();
  const reply = page
    .getByRole("region", { name: "Broadcast" })
    .getByRole("article", { name: READING_SESSION_TITLE })
    .locator(RENDERED_BODY);
  await expect(reply.locator('time[datetime="2026-03-08T06:30:00Z"]')).toBeVisible();
});
