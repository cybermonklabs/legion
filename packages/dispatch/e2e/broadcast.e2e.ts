/** @stack real broadcast sends, server-side exclusion, retry and idempotency */
import { NO_LIVE_SESSION, shortSessionId } from "@legion/contracts";

import { AGENT_REGISTRY_POLL_MS } from "../web/src/features/refs/agent-registry";
import {
  agentGroupToggle,
  BROADCAST_REFUSED,
  broadcastSends,
  type FakeSession,
  getSentMessages,
  refuseBroadcasts,
  setLiveSessions,
  setSessionLive,
  setSessionRecord,
  setSessionSendStatus,
} from "./agents";
import {
  createAgentMessage,
  createBroadcast,
  getBroadcast,
  listBroadcasts,
  replyToMessageDelivery,
} from "./api";
import { listTrigger, pickFromList } from "./filters";
import { distinctKeys } from "./keyed-writes";
import { expectNoUnnamedScrollStop, expectRunsPast, walkTabStops } from "./scroll-box-stops";
import { holdPosts, navigateInApp } from "./sends";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

const EXCLUDED_AS_NOT_LIVE = new RegExp(
  `Excluded: .*\\(${NO_LIVE_SESSION}\\)\\. Nothing was sent to them\\.`
);

const planner: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/planner",
  machine_id: "build-host",
  roles: ["planner"],
  session_id: sessionIds.planner,
  title: "Planner",
};
const tester: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/tester",
  machine_id: "build-host",
  roles: ["tester"],
  session_id: sessionIds.tester,
  title: "Tester",
};
const reviewer: FakeSession = {
  capabilities: ["aside"],
  dir: "/workspaces/reviewer",
  machine_id: "review-host",
  roles: ["reviewer"],
  session_id: sessionIds.reviewer,
  title: "Reviewer",
};

const observer: FakeSession = {
  capabilities: ["btw", "steer"],
  dir: "/workspaces/observer",
  machine_id: "build-host",
  roles: [],
  session_id: sessionIds.observer,
  title: "Observer",
};

test("Agents Send explains a refusal, then closes when the queue accepts the broadcast", async ({
  browser,
}) => {
  await setLiveSessions([planner, tester]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    await page.getByRole("checkbox", { name: "Select Planner for broadcast" }).check();
    const composer = page.getByRole("region", { name: "Broadcast" });
    const send = composer.getByRole("button", { name: "Send to 1" });
    await send.hover();
    await expect(send, "the hover refusal is missing").toHaveAttribute("title", "Type a message first.");
    await expect(send).toHaveAccessibleDescription("Type a message first.");
    await expect(send).toHaveAttribute("aria-disabled", "true");
    const body = "Compare the current project and send the changed files.";
    await composer.getByRole("textbox", { name: "Broadcast message" }).fill(body);
    await send.click();
    await expect(composer.getByRole("textbox", { name: "Broadcast message" })).toHaveCount(0);
    await expect.poll(async () => (await listBroadcasts()).map((sent) => sent.body)).toEqual([body]);
  } finally {
    await alice.close();
  }
});

test("Inbox Send keeps focus and its busy label and delivers one broadcast", async ({ browser }) => {
  await setLiveSessions([planner, tester]);
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const posts = await holdPosts(page, "**/api/v1/broadcasts");
  try {
    await page.goto("/");
    await page.getByRole("button", { name: "New message", exact: true }).click();
    const dialog = page.getByRole("dialog", { name: "New message" });
    await dialog.getByRole("button", { name: /^Recipients/ }).click();
    const recipients = page.getByRole("listbox", { name: "Recipients options" });
    for (const name of ["Planner", "Tester"]) {
      await recipients.getByRole("option", { name, exact: true }).click();
    }
    await page.keyboard.press("Escape");
    const body = "Read the latest review and reply separately.";
    await dialog.getByRole("textbox", { name: "Broadcast message" }).fill(body);
    await dialog.getByRole("button", { name: "Send to 2" }).click();
    await expect.poll(posts.posts).toBe(1);
    const held = dialog.getByRole("button", { name: "Sending…" });
    await expect(held, "the busy label is missing").toBeFocused();
    await expect(held).toHaveAttribute("aria-disabled", "true");
    await page.keyboard.press("Enter");
    posts.release();
    await posts.settled();
    await expect(dialog.getByRole("region", { name: "Where your message went" })).toBeVisible();
    expect(posts.posts()).toBe(1);
    const [broadcast] = await listBroadcasts();
    if (!broadcast) throw new Error("Dispatch did not store the broadcast");
    const stored = await getBroadcast(broadcast.id);
    expect(stored.body).toBe(body);
    expect(stored.recipients?.map((copy) => copy.session_id)).toEqual([
      sessionIds.planner,
      sessionIds.tester,
    ]);
  } finally {
    posts.release();
    await alice.close();
  }
});

// SLOW(>=2s): the whole broadcast flow in a real browser - the fold, four ticks, the send, a live
test("a broadcast lists recipient cards in the non-alphabetical order the sender ticked them", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([planner, tester, reviewer, observer]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    await expect(agents.getByTestId("agents-group-toggle-idle")).toHaveAccessibleName("Idle (4)");

    for (const title of ["Tester", "Observer", "Planner", "Reviewer"]) {
      await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
    }
    const composer = page.getByRole("region", { name: "Broadcast" });
    await pickFromList(listTrigger(composer, "Delivery mode"), "Send");
    await expect(composer.getByText("Excluded: Reviewer (does not advertise Send)")).toBeVisible();
    await expect(
      composer.getByRole("heading", { name: "Broadcast to 3 of 4 selected" })
    ).toBeVisible();
    await composer
      .getByRole("textbox", { name: "Broadcast message" })
      .fill("Stand down and report status.");
    const send = composer.getByRole("button", { name: "Send to 3" });
    await expect(send).toBeEnabled();
    await page.screenshot({ path: testInfo.outputPath("broadcast-composer.png"), fullPage: true });

    await send.click();
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);
    const view = page.getByRole("region", { name: "Broadcast" });
    await expect(view.getByRole("heading", { name: "Broadcast to 3 agents" })).toBeVisible();
    await expect(view.getByRole("article")).toHaveText([/Tester/, /Observer/, /Planner/]);
    for (const title of ["Tester", "Observer", "Planner"]) {
      await expect(
        view.getByRole("article", { name: title }).getByText(`Sent to ${title} (Send)`)
      ).toBeVisible();
    }
    await expect(view.getByRole("article", { name: "Reviewer" })).toHaveCount(0);
    await expect(view.getByText("0 of 3 answered")).toBeVisible();

    const sends = await getSentMessages();
    expect(sends.map((entry) => entry.target_session).sort()).toEqual(
      [observer.session_id, planner.session_id, tester.session_id].sort()
    );

    const [summary] = await listBroadcasts();
    if (summary === undefined) throw new Error("the broadcast was not recorded");
    const stored = await getBroadcast(summary.id);
    const plannerMessage = (stored.recipients ?? []).find(
      (recipient) => recipient.session_id === planner.session_id
    );
    if (plannerMessage === undefined) throw new Error("the planner received no message");
    await replyToMessageDelivery(
      plannerMessage.message.id,
      { attempt: 1, body: "Standing down; build is green." },
      { id: planner.session_id, kind: "session" }
    );
    await expect(view.getByText("Standing down; build is green.")).toBeVisible();
    await expect(
      view.getByRole("article", { name: "Planner" }).getByText("Answered by Planner")
    ).toBeVisible();
    await expect(view.getByText("1 of 3 answered")).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath("broadcast-view.png"), fullPage: true });

    await page.getByRole("link", { name: "← All broadcasts" }).click();
    const list = page.getByRole("region", { name: "Broadcasts" });
    await expect(list.getByText("Stand down and report status.")).toBeVisible();
    await expect(list.getByText("1 of 3 answered")).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("the broadcast box writes a line on Enter and sends on Ctrl/Cmd+Enter", async ({
  browser,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "one browser proves the broadcast flow");
  await setLiveSessions([planner, tester]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName("Idle (2)");
    await page.getByRole("checkbox", { name: "Select Planner for broadcast" }).check();
    const composer = page.getByRole("region", { name: "Broadcast" });
    const box = composer.getByRole("textbox", { name: "Broadcast message" });
    await box.fill("First line");

    await box.press("Enter");
    await box.pressSequentially("Second line");
    await expect(box).toHaveValue("First line\nSecond line");
    expect(await listBroadcasts()).toEqual([]);

    await box.press("ControlOrMeta+Enter");
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);
    const [summary] = await listBroadcasts();
    expect(summary?.body).toBe("First line\nSecond line");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one send to two recipients and three renders of the same body.
test("a broadcast written as a numbered list renders as a list on the broadcast page, the Agents page and the broadcasts list", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([planner, tester]);
  const intro =
    "Three things before the cut, in this order, and nothing else until all three are done and reported back on this broadcast, so that whoever reads it later can see who did what and when:";
  const body = `${intro}\n\n1. **Stop** the deploy\n2. Check \`dispatch-deploy.yml\`\n3. Report back here`;

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    for (const title of ["Planner", "Tester"]) {
      await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
    }
    const composer = page.getByRole("region", { name: "Broadcast" });
    await pickFromList(listTrigger(composer, "Delivery mode"), "Send");
    await composer.getByRole("textbox", { name: "Broadcast message" }).fill(body);
    const send = composer.getByRole("button", { name: "Send to 2" });
    await expect(send).toBeEnabled();
    await send.click();
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);

    const view = page.getByRole("region", { name: "Broadcast" });
    await expect(view.getByRole("heading", { name: "Broadcast to 2 agents" })).toBeVisible();
    const header = view.locator("header");
    await expect(header.locator("ol > li")).toHaveText([
      "Stop the deploy",
      "Check dispatch-deploy.yml",
      "Report back here",
    ]);
    await expect(header.locator("ol > li > strong")).toHaveText("Stop");
    await expect(header.locator("ol > li > code")).toHaveText("dispatch-deploy.yml");
    await expect(header).not.toContainText("**");
    await page.screenshot({
      path: testInfo.outputPath("broadcast-markdown-view.png"),
      fullPage: true,
    });

    await expect
      .poll(async () => (await getSentMessages()).map((entry) => entry.message))
      .toEqual([body, body]);

    await navigateInApp(page, "/agents");
    await expect(
      page.getByRole("region", { name: "Agents" }).getByTestId("agents-group-toggle-idle")
    ).toHaveAccessibleName("Idle (2)");
    const plannerRow = agentRow(page, "Planner");
    await plannerRow.getByRole("button", { exact: true, name: "Planner" }).click();
    const conversation = plannerRow.getByRole("list", { name: "Conversation with Planner" });
    await expect(conversation.locator("ol > li")).toHaveText([
      "Stop the deploy",
      "Check dispatch-deploy.yml",
      "Report back here",
    ]);
    await page.screenshot({
      path: testInfo.outputPath("broadcast-markdown-agents.png"),
      fullPage: true,
    });

    await navigateInApp(page, "/agents/broadcasts");
    const list = page.getByRole("region", { name: "Broadcasts" });
    const preview = list.locator("[data-markdown-preview]");
    await expect(preview).toContainText(`${intro} Stop the deploy`);
    await expect(preview.locator("strong")).toHaveText("Stop");
    await expect(preview).not.toContainText("**");
    await expect(preview.locator("ol")).toHaveCount(0);
    const box = await preview.evaluate((element) => ({
      lines: Math.round(
        element.getBoundingClientRect().height /
          Number.parseFloat(getComputedStyle(element).lineHeight)
      ),
      overflows: element.scrollHeight > element.clientHeight,
    }));
    expect(box).toEqual({ lines: 1, overflows: true });
    const row = list.getByRole("listitem");
    const rowLink = row.getByRole("link", { name: /answered/ });
    await expect(rowLink).toHaveAttribute("href", /^\/agents\/broadcasts\/[0-9a-f-]+$/);
    await expect(row.locator("a a")).toHaveCount(0);
    await expect(row.getByText("alice", { exact: true })).toBeVisible();
    await expect(rowLink.getByText("alice", { exact: true })).toHaveCount(0);
    await page.screenshot({
      path: testInfo.outputPath("broadcast-markdown-list.png"),
      fullPage: true,
    });
  } finally {
    await alice.close();
  }
});

test("a Broadcasts row keeps its sender above its link and fits the screen @phone @phone-only", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([planner]);
  await createBroadcast({
    body: "Three things before the cut, in this order, and nothing else until all three are done and reported back on this broadcast, so that whoever reads it later can see who did what and when.",
    delivery: "steer",
    session_ids: [planner.session_id],
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents/broadcasts");
    const row = page.getByRole("region", { name: "Broadcasts" }).getByRole("listitem");
    const rowLink = row.getByRole("link", { name: /answered/ });
    const sender = row.getByText("alice", { exact: true });
    await expect(sender).toBeVisible();
    await expect(rowLink).toBeVisible();
    const senderBox = await sender.boundingBox();
    const rowLinkBox = await rowLink.boundingBox();
    if (senderBox === null || rowLinkBox === null) throw new Error("the broadcast row is hidden");
    expect(senderBox.y + senderBox.height).toBeLessThanOrEqual(rowLinkBox.y + 0.5);
    await assertPageFits(page);
    await page.screenshot({
      path: testInfo.outputPath("broadcast-row.png"),
      fullPage: true,
    });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the Tester's listener refuses every send while the row reads its copy pending on
test("a session that goes away before the send is excluded by the server and named on the broadcast, and a copy the listener could not take lands when it can", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([planner, tester, observer]);
  await setSessionSendStatus(tester.session_id, 503);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    for (const title of ["Planner", "Tester", "Observer"]) {
      await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
    }
    const composer = page.getByRole("region", { name: "Broadcast" });
    await pickFromList(listTrigger(composer, "Delivery mode"), "BTW");
    await composer.getByRole("textbox", { name: "Broadcast message" }).fill("Report status.");
    const send = composer.getByRole("button", { name: "Send to 3" });
    await expect(send).toBeEnabled();
    await setSessionRecord(observer.session_id, "absent");
    await send.click();
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);
    const broadcastID = new URL(page.url()).pathname.split("/").at(-1) ?? "";

    await expect(page.getByText(EXCLUDED_AS_NOT_LIVE)).toBeVisible();
    await expect(page.getByRole("article", { name: "Observer" })).toHaveCount(0);

    const waiting = page.getByRole("article", { name: "Tester" });
    await expect(waiting.getByText("Sending to Tester (BTW)")).toBeVisible();
    await expect(waiting.getByText(/^Failed:/)).toHaveCount(0);
    await expect(waiting.getByRole("button", { name: "Retry" })).toHaveCount(0);
    await expect(
      page.getByRole("article", { name: "Planner" }).getByText("Asking Planner (BTW)")
    ).toBeVisible();

    await setSessionSendStatus(tester.session_id, 200);
    await expect
      .poll(
        async () =>
          ((await getBroadcast(broadcastID)).recipients ?? [])
            .filter((recipient) => recipient.session_id === tester.session_id)
            .flatMap((recipient) => recipient.message.deliveries ?? [])
            .map(({ attempt, duplicate, state }) => ({ attempt, duplicate, state })),
        {
          message: "the relay did not land the Tester's copy after the listener took sends again",
          timeout: 0,
        }
      )
      .toEqual([{ attempt: 1, duplicate: false, state: "sent" }]);
    await expect(waiting.getByText("Asking Tester (BTW)")).toBeVisible();
    await expect(waiting.getByRole("button", { name: "Retry" })).toHaveCount(0);
    await page.screenshot({ path: testInfo.outputPath("broadcast-waited.png"), fullPage: true });
  } finally {
    await alice.close();
  }
});

test("a broadcast reaches sessions the listener's list has dropped while their records stand", async ({
  browser,
}) => {
  await setLiveSessions([planner, tester]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    for (const title of ["Planner", "Tester"]) {
      await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
    }
    const composer = page.getByRole("region", { name: "Broadcast" });
    await pickFromList(listTrigger(composer, "Delivery mode"), "BTW");
    await composer.getByRole("textbox", { name: "Broadcast message" }).fill("Report status.");
    const send = composer.getByRole("button", { name: "Send to 2" });
    await expect(send).toBeEnabled();
    for (const session of [planner, tester]) {
      await setSessionLive(session.session_id, false);
    }
    await send.click();
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);

    const view = page.getByRole("region", { name: "Broadcast" });
    await expect(view.getByRole("article", { name: "Planner" })).toContainText(
      "Asking Planner (BTW)"
    );
    await expect(view.getByRole("article", { name: "Tester" })).toContainText(
      "Asking Tester (BTW)"
    );
    await expect(page.getByText(/Excluded:/)).toHaveCount(0);
    await expect
      .poll(async () => (await getSentMessages()).map((entry) => entry.target_session).sort())
      .toEqual([planner.session_id, tester.session_id].sort());
  } finally {
    await alice.close();
  }
});

test("a second identical send of one composition is answered the original broadcast, so every agent hears it once", async ({
  browser,
}) => {
  await setLiveSessions([planner, tester]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posted = broadcastSends(page);
    await page.goto("/agents");
    for (const title of ["Planner", "Tester"]) {
      await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
    }
    const composer = page.getByRole("region", { name: "Broadcast" });
    await composer.getByRole("textbox", { name: "Broadcast message" }).fill("Stand down.");
    await composer.getByRole("button", { name: "Send to 2" }).click();
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);
    const first = page.url().split("/").at(-1);
    expect(distinctKeys(posted)).toEqual([expect.any(String)]);
    const [request] = posted;
    if (request === undefined) throw new Error("the press sent nothing");
    expect(request.key).toEqual(expect.any(String));
    expect(request.input).not.toHaveProperty("idempotency_key");

    const replay = await createBroadcast(request.input, { idempotencyKey: request.key });
    expect(replay.id).toBe(first);
    expect((await listBroadcasts()).map((summary) => summary.id)).toEqual([first]);
    await expect
      .poll(async () =>
        ((await getBroadcast(replay.id)).recipients ?? []).every((recipient) =>
          (recipient.message.deliveries ?? []).every((attempt) => attempt.state !== "pending")
        )
      )
      .toBe(true);
    const sends = await getSentMessages();
    expect(sends.map((entry) => entry.target_session).sort()).toEqual(
      [planner.session_id, tester.session_id].sort()
    );
  } finally {
    await alice.close();
  }
});

test("a session that leaves between a refused send and its restore is still in the restored request, and the server names it excluded", async ({
  browser,
}) => {
  await setLiveSessions([planner, observer]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const posted = broadcastSends(page);
    const refusal = await refuseBroadcasts(page);
    await page.goto("/agents");
    for (const title of ["Planner", "Observer"]) {
      await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
    }
    const composer = page.getByRole("region", { name: "Broadcast" });
    await composer.getByRole("textbox", { name: "Broadcast message" }).fill("Still here?");
    await composer.getByRole("button", { name: "Send to 2" }).click();
    const sends = page.getByRole("region", { name: "Sends" });
    await expect(sends.getByRole("status")).toHaveText(
      `Could not send to 2 agents: ${BROADCAST_REFUSED}`
    );
    expect(posted[0]?.input.session_ids).toEqual([planner.session_id, observer.session_id]);

    await setSessionRecord(observer.session_id, "absent");
    await page.clock.fastForward(AGENT_REGISTRY_POLL_MS);
    await expect(page.getByRole("checkbox", { name: "Select Observer for broadcast" })).toHaveCount(
      0
    );
    refusal.allow();
    await sends.getByRole("button", { name: "Restore draft" }).click();
    await expect(
      composer.getByRole("heading", { name: "Broadcast to 2 of 2 selected" })
    ).toBeVisible();
    await expect(
      composer.getByRole("button", {
        name: `${shortSessionId(observer.session_id)} ✕`,
        exact: true,
      })
    ).toBeVisible();
    await composer.getByRole("button", { name: "Send to 2" }).click();
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);
    const keys = distinctKeys(posted);
    expect(keys).toHaveLength(2);
    expect(posted.find((write) => write.key === keys[1])).toEqual({
      input: posted[0]?.input,
      key: expect.any(String),
    });

    const view = page.getByRole("region", { name: "Broadcast" });
    await expect(view.getByText(EXCLUDED_AS_NOT_LIVE)).toBeVisible();
    await expect(view.getByRole("article")).toHaveText([/Planner/]);
    await expect
      .poll(async () => (await getSentMessages()).map((entry) => entry.target_session))
      .toEqual([planner.session_id]);
  } finally {
    await alice.close();
  }
});

async function answeredBroadcast(sessions: readonly string[]): Promise<string> {
  const sent = await createBroadcast({
    body: "Report status.",
    delivery: "steer",
    session_ids: [...sessions],
  });
  expect(sent.excluded).toEqual([]);
  for (const recipient of sent.recipients ?? []) {
    await replyToMessageDelivery(
      recipient.message.id,
      { attempt: 1, body: `${recipient.session_id} reporting.` },
      { id: recipient.session_id, kind: "session" }
    );
  }
  return sent.id;
}

function agentRow(page: Page, title: string): Locator {
  return page
    .getByRole("region", { name: "Agents" })
    .locator("article")
    .filter({ has: page.getByRole("heading", { level: 2, name: title }) });
}

test("opening a broadcast reads the answers it shows, on the badge, every agent's row and the viewer's other tabs", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([planner, tester, observer]);
  const id = await answeredBroadcast([tester.session_id, observer.session_id, planner.session_id]);

  const alice = await asUser(browser, "alice");
  try {
    const agents = await alice.newPage();
    await agents.goto("/agents");
    await expect(agents.getByText("New replies 3", { exact: true })).toBeVisible();
    for (const title of ["Tester", "Observer", "Planner"]) {
      await expect(agentRow(agents, title).getByText("New reply 1", { exact: true })).toBeVisible();
    }

    const page = await alice.newPage();
    await page.goto(`/agents/broadcasts/${id}`);
    const view = page.getByRole("region", { name: "Broadcast" });
    await expect(view.getByText("3 of 3 answered")).toBeVisible();
    for (const session of [tester.session_id, observer.session_id, planner.session_id]) {
      await expect(view.getByText(`${session} reporting.`)).toBeVisible();
    }
    await expect(page.getByText(/^New repl/)).toHaveCount(0);
    await page.screenshot({ path: testInfo.outputPath("broadcast-read.png"), fullPage: true });

    await expect(agents.getByText(/^New repl/)).toHaveCount(0);
    for (const title of ["Tester", "Observer", "Planner"]) {
      await expect(agentRow(agents, title)).toBeVisible();
    }
    await agents.screenshot({ path: testInfo.outputPath("agents-after-read.png"), fullPage: true });
  } finally {
    await alice.close();
  }
});

test("opening a broadcast leaves unread the answers it does not show, older and newer", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([planner, tester, observer]);
  const older = await createAgentMessage(planner.session_id, {
    body: "Where is the dashboard?",
    delivery: "aside",
  });
  await replyToMessageDelivery(
    older.id,
    { attempt: 1, body: "At /dash." },
    { id: planner.session_id, kind: "session" }
  );
  const id = await answeredBroadcast([tester.session_id, observer.session_id, planner.session_id]);
  const newer = await createAgentMessage(tester.session_id, {
    body: "Did the rerun pass?",
    delivery: "aside",
  });
  await replyToMessageDelivery(
    newer.id,
    { attempt: 1, body: "Two passed." },
    { id: tester.session_id, kind: "session" }
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    await expect(page.getByText("New replies 5", { exact: true })).toBeVisible();

    await page.goto(`/agents/broadcasts/${id}`);
    const view = page.getByRole("region", { name: "Broadcast" });
    await expect(view.getByText("3 of 3 answered")).toBeVisible();
    await expect(page.getByText("New replies 2", { exact: true })).toBeVisible();

    await page.goto("/agents");
    await expect(page.getByText("New replies 2", { exact: true })).toBeVisible();
    await expect(agentRow(page, "Planner").getByText("New reply 1", { exact: true })).toBeVisible();
    await expect(agentRow(page, "Tester").getByText("New reply 1", { exact: true })).toBeVisible();
    await expect(agentRow(page, "Observer")).toBeVisible();
    await expect(agentRow(page, "Observer").getByText(/^New repl/)).toHaveCount(0);
    await page.screenshot({ path: testInfo.outputPath("agents-unread-kept.png"), fullPage: true });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the Agents page loaded at 844 by 390, three agents ticked and Send picked, and every
test("the Broadcast notice on a short screen makes no unnamed Tab stop @firefox", async ({
  browser,
}) => {
  const archivist: FakeSession = {
    capabilities: ["aside"],
    dir: "/workspaces/archivist",
    machine_id: "review-host",
    roles: [],
    session_id: sessionIds.archivist,
    title: "Archivist",
  };
  await setLiveSessions([planner, reviewer, archivist]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 390, width: 844 });
    await page.goto("/agents");
    for (const title of ["Planner", "Reviewer", "Archivist"]) {
      await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
    }
    const composer = page.getByRole("region", { name: "Broadcast" });
    await pickFromList(listTrigger(composer, "Delivery mode"), "Send");
    const notice = composer.locator("p").filter({ hasText: /^Excluded: / });
    await expect(notice, "the composer draws no Excluded line").toBeVisible();
    await expect(
      notice.getByRole("link", { name: "Reviewer" }),
      "the Excluded line does not name the Reviewer as a link"
    ).toHaveCount(1);
    await expectRunsPast(notice, "the Excluded line's slot at 844 by 390", { axis: "y" });

    const stops = await walkTabStops(page, { bound: 300 });
    expectNoUnnamedScrollStop({ "Broadcast composer at 844 by 390": stops });
  } finally {
    await alice.close();
  }
});
