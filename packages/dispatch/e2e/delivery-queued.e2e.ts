/** @stack real a queued attempt is what Dispatch stores from the fake Envoy's answer to a send for
 *  a stopped session, read back on a message, a mention and a broadcast; a message to a session no
 *  store holds is queued by the server's own publish */
import { NO_LIVE_SESSION, shortSessionId } from "@legion/contracts";

import { AGENT_REGISTRY_POLL_MS } from "../web/src/features/refs/agent-registry";
import {
  BROADCAST_REFUSED,
  type FakeSession,
  getSentMessages,
  QUEUED,
  refuseBroadcasts,
  setLiveSessions,
  setSessionRecord,
  setSessionSendState,
  setSessionStopped,
} from "./agents";
import { createIssue, createMessage, createProject, queuedEnvelopesOf } from "./api";
import { listTrigger, pickFromList } from "./filters";
import { recordEntry, threadsPath } from "./issue-page-threads";
import { openRefPicker } from "./ref-picker";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";
import { asUser } from "./users";

const planner: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/planner",
  machine_id: "queued-host",
  roles: [],
  session_id: sessionIds.planner,
  title: "Planner",
};

const observer: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/observer",
  machine_id: "queued-host",
  roles: [],
  session_id: sessionIds.observer,
  title: "Observer",
};

async function sentTo(): Promise<unknown[]> {
  return (await getSentMessages()).map((send) => send.target_session);
}

async function issueFor(title: string): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  return (await createIssue({ project: "CORE", title })).key;
}

test("a person's message to a stopped but known session is queued for it, and the listener takes it", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  const issue = await issueFor("Message to a stopped session");
  await setSessionStopped(planner.session_id, true);
  const body = "Report status when you are back.";
  const message = await createMessage(issue, {
    body,
    delivery: "steer",
    target: `session:${planner.session_id}`,
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(threadsPath(issue, message.id));
    const entry = recordEntry(page, message.id);
    await expect(entry).toContainText(QUEUED(shortSessionId(planner.session_id)));
    await expect(entry).not.toContainText(NO_LIVE_SESSION);
    expect(await sentTo()).toEqual([planner.session_id]);
    await expect(entry.getByRole("button", { name: "Retry" })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a message whose registry read found the session live and whose send answered stopped is queued", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  const issue = await issueFor("Message to a session that crashed");
  await setSessionSendState(planner.session_id, "stopped");
  const body = "Did you survive the deploy?";
  const message = await createMessage(issue, {
    body,
    delivery: "steer",
    target: `session:${planner.session_id}`,
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(threadsPath(issue, message.id));
    await expect(recordEntry(page, message.id)).toContainText(QUEUED("Planner"));
    expect(await sentTo()).toEqual([planner.session_id]);
  } finally {
    await alice.close();
  }
});

test("a mention of a stopped but known session is queued for it, and the listener takes it", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  const issue = await issueFor("Mention of a stopped session");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(threadsPath(issue));
    await page.getByRole("button", { name: "New comment", exact: true }).click();
    const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
    const picker = await openRefPicker(field, "/btw @");
    await picker.getByRole("option", { name: /^Planner\b/ }).click({ position: { x: 8, y: 8 } });
    await expect(field).toHaveValue(`/btw [@Planner](dispatch://agent/${planner.session_id})`);
    await setSessionStopped(planner.session_id, true);
    const posted = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/issues/${issue}/comments`
    );
    await page
      .getByRole("form", { name: "Comment composer" })
      .getByRole("button", { name: "Send" })
      .click();
    const response = await posted;
    expect(response.status()).toBe(201);
    const { id } = (await response.json()) as { id: string };
    await page.goto(threadsPath(issue, id));
    const deliveries = page.getByRole("list", { name: "Mention deliveries" });
    await expect(deliveries).toContainText(QUEUED("Planner"));
    await expect(deliveries).not.toContainText(NO_LIVE_SESSION);
    await expect(deliveries.getByRole("button", { name: "Retry" })).toHaveCount(0);
    await expect.poll(sentTo).toEqual([planner.session_id]);
  } finally {
    await alice.close();
  }
});

test("a broadcast keeps a session that stopped after it was ticked, and queues for it", async ({
  browser,
}) => {
  test.skip(test.info().project.name !== "chromium", "one browser proves the broadcast flow");
  await setLiveSessions([planner, observer]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    await page.goto("/agents");
    for (const title of ["Planner", "Observer"]) {
      await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
    }
    const composer = page.getByRole("region", { name: "Broadcast" });
    await pickFromList(listTrigger(composer, "Delivery mode"), "Send");
    await composer.getByRole("textbox", { name: "Broadcast message" }).fill("Report status.");

    await setSessionStopped(observer.session_id, true);
    await page.clock.fastForward(AGENT_REGISTRY_POLL_MS);
    await expect(
      composer.getByRole("button", {
        exact: true,
        name: `${shortSessionId(observer.session_id)} ✕`,
      })
    ).toBeVisible();
    await expect(composer.getByText(/^Excluded:/)).toHaveCount(0);
    const send = composer.getByRole("button", { name: "Send to 2" });
    await expect(send).toBeEnabled();
    await send.click();

    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);
    const view = page.getByRole("region", { name: "Broadcast" });
    await expect(view.getByRole("article", { name: "Planner" })).toContainText(
      "Sent to Planner (Send)"
    );
    await expect(
      view.getByRole("article", { name: shortSessionId(observer.session_id) })
    ).toContainText(QUEUED(shortSessionId(observer.session_id)));
    await expect(view.getByText(/^Excluded:/)).toHaveCount(0);
    await expect
      .poll(async () => (await sentTo()).sort())
      .toEqual([observer.session_id, planner.session_id].sort());
  } finally {
    await alice.close();
  }
});

test("the broadcast strip counts a queued copy rather than calling the broadcast delivered", async ({
  browser,
}) => {
  test.skip(test.info().project.name !== "chromium", "one browser proves the strip");
  await setLiveSessions([planner, observer]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    await page.goto("/agents");
    const composer = page.getByRole("region", { name: "Broadcast" });
    const sends = page.getByRole("region", { name: "Sends" });
    const select = async () => {
      for (const title of ["Planner", "Observer"]) {
        await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
      }
      await pickFromList(listTrigger(composer, "Delivery mode"), "Send");
    };

    const refusal = await refuseBroadcasts(page);
    await select();
    await composer.getByRole("textbox", { name: "Broadcast message" }).fill("Refused.");
    await composer.getByRole("button", { name: "Send to 2" }).click();
    const refused = sends.getByRole("listitem").filter({ hasText: "Refused." });
    await expect(refused.getByRole("status")).toHaveText(
      `Could not send to 2 agents: ${BROADCAST_REFUSED}`
    );
    refusal.allow();

    await select();
    await composer.getByRole("textbox", { name: "Broadcast message" }).fill("Report status.");
    await setSessionStopped(observer.session_id, true);
    await page.clock.fastForward(AGENT_REGISTRY_POLL_MS);
    await expect(
      composer.getByRole("button", {
        exact: true,
        name: `${shortSessionId(observer.session_id)} ✕`,
      })
    ).toBeVisible();
    await composer.getByRole("button", { name: "Send to 2" }).click();

    const sent = sends.getByRole("listitem").filter({ hasText: "Report status." });
    await expect(sent.getByRole("status")).toHaveText(
      "Sent to 2 agents — queued for 1 agent not running",
      { timeout: 30_000 }
    );
    await expect(page).toHaveURL(/\/agents$/);
  } finally {
    await alice.close();
  }
});

test("a message to a session Envoy does not know is queued by Dispatch itself, with no send to the listener", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  const issue = await issueFor("Message to a session nobody knows");
  await setSessionRecord(planner.session_id, "absent");
  const body = "Are you there at all?";
  const message = await createMessage(issue, {
    body,
    delivery: "steer",
    target: `session:${planner.session_id}`,
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(threadsPath(issue, message.id));
    const entry = recordEntry(page, message.id);
    await expect(entry).toContainText(QUEUED(shortSessionId(planner.session_id)));
    await expect(entry).not.toContainText(NO_LIVE_SESSION);
    await expect(entry.getByRole("button", { name: "Retry" })).toHaveCount(0);
    expect(await sentTo()).toEqual([]);
    const queued = await queuedEnvelopesOf(message.id);
    expect(queued).toEqual([
      expect.objectContaining({
        dedupe_key: `agent.${planner.session_id}.${message.id}:steer`,
        source: "dispatch",
        subject: `notifications.agent.${planner.session_id}`,
      }),
    ]);
  } finally {
    await alice.close();
  }
});
