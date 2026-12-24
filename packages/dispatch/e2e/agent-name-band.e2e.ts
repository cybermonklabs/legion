/** @stack real writes the session's two replies, one carrying a title and one carrying none, and
 *  then reads the name the server resolves from them (`delivery.ResolveSessionTitles`); the fake
 *  registry must drop the session before the page loads, or the roster names it and the read proves
 *  nothing */
import { expect, test } from "@playwright/test";

import { type FakeSession, setLiveSessions, setSessionLive } from "./agents";
import { createAgentMessage, replyToMessageDelivery } from "./api";
import { inboxRow } from "./inbox-pane";
import { agentRowId } from "./inbox-threads";
import { resetDatabase } from "./reset";
import { withAlice } from "./users";

const BAND_SESSION_ID = "e2e-agent-name-band-session-5f21c7";

const BAND_SESSION_TITLE = "Harbour pilot";

const BAND_SESSION: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  roles: [],
  session_id: BAND_SESSION_ID,
  title: BAND_SESSION_TITLE,
};

async function seedBandRow(): Promise<string> {
  await setLiveSessions([BAND_SESSION]);
  const message = await createAgentMessage(
    BAND_SESSION_ID,
    { body: "How far is the harbour rollout?", delivery: "aside" },
    { login: "alice" }
  );
  await replyToMessageDelivery(
    message.id,
    { attempt: 1, body: "Two berths left to cut over." },
    { id: BAND_SESSION_ID, kind: "session", origin: { session_title: BAND_SESSION_TITLE } }
  );
  await replyToMessageDelivery(
    message.id,
    { attempt: 1, body: "Both berths are in." },
    { id: BAND_SESSION_ID, kind: "session" },
    { followUp: true }
  );
  await setSessionLive(BAND_SESSION_ID, false);
  return message.id;
}

test.beforeEach(async () => {
  await resetDatabase();
});

test("the Inbox's agents band names a session by the title it stamped, not by its id", async ({
  browser,
}) => {
  const message = await seedBandRow();
  await withAlice(browser, async (page) => {
    await page.goto("/");
    const row = inboxRow(page, agentRowId(message));
    await expect(row).toBeVisible();

    await expect(row).toContainText(BAND_SESSION_TITLE);
    await expect(row).not.toContainText(BAND_SESSION_ID);
    await expect(row.getByText(BAND_SESSION_TITLE, { exact: true })).toBeVisible();
  });
});
