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
import { navigateInApp } from "./sends";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

// The broadcast page's line naming the sessions Dispatch left out because the listener holds no
// record of them: their exclusion reason is NO_LIVE_SESSION (resolveBroadcastTargets in
// broadcasts.go).
const EXCLUDED_AS_NOT_LIVE = new RegExp(
  `Excluded: .*\\(${NO_LIVE_SESSION}\\)\\. Nothing was sent to them\\.`
);

// No `last_seen`: the fixture answers every read of the session with the current time. A literal
// computed when this module is imported ages with the whole suite, and a session ten minutes
// "old" falls under `Quiet` rather than under the group this spec reads - which is how long a
// full run takes to reach here.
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

// A third session for the order proof and the race below: it advertises both modes, so the
// browser includes it in the first send and only the server can exclude it in the second.
const observer: FakeSession = {
  capabilities: ["btw", "steer"],
  dir: "/workspaces/observer",
  machine_id: "build-host",
  roles: [],
  session_id: sessionIds.observer,
  title: "Observer",
};

// SLOW(>=2s): the whole broadcast flow in a real browser - the fold, four ticks, the send, a live
// answer and the list that follows it.
test("a broadcast lists recipient cards in the non-alphabetical order the sender ticked them", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([planner, tester, reviewer, observer]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    // Sessions Dispatch has never heard from sit under `Idle`, which is open with every other
    // group when the page loads (INFRA-812, R7); broadcasting is mostly aimed at exactly those.
    await expect(agents.getByTestId("agents-group-toggle-idle")).toHaveAccessibleName("Idle (4)");

    for (const title of ["Tester", "Observer", "Planner", "Reviewer"]) {
      await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
    }
    const composer = page.getByRole("region", { name: "Broadcast" });
    await pickFromList(listTrigger(composer, "Delivery mode"), "Send");
    // The Reviewer advertises `aside` only. It stays visible and is left out; no other mode is
    // substituted for it.
    await expect(composer.getByText("Excluded: Reviewer (does not advertise Send)")).toBeVisible();
    await expect(
      composer.getByRole("heading", { name: "Broadcast to 3 of 4 selected" })
    ).toBeVisible();
    await composer
      .getByRole("textbox", { name: "Broadcast message" })
      .fill("Stand down and report status.");
    // Send stays refused until there is a body and at least one recipient that can take the
    // mode; waiting for it is also what makes the capture below show the composer as a human
    // sees it rather than mid-keystroke.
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

    // One message per recipient: the listener was asked to send once to every selected session.
    const sends = await getSentMessages();
    expect(sends.map((entry) => entry.target_session).sort()).toEqual(
      [observer.session_id, planner.session_id, tester.session_id].sort()
    );

    // The Planner answers its own delivery, and the open view picks the answer up from the
    // live event feed without a reload.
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

    // The send stays reachable after navigating away from it.
    await page.getByRole("link", { name: "← All broadcasts" }).click();
    const list = page.getByRole("region", { name: "Broadcasts" });
    await expect(list.getByText("Stand down and report status.")).toBeVisible();
    await expect(list.getByText("1 of 3 answered")).toBeVisible();
  } finally {
    await alice.close();
  }
});

// The broadcast box is a multi-line input, so Enter writes a line in it and Ctrl/Cmd+Enter is
// what sends - the rule every Dispatch-owned multi-line input keeps. This composer is no form,
// so the key has nothing to submit and the box sends itself.
test("the broadcast box writes a line on Enter and sends on Ctrl/Cmd+Enter", async ({
  browser,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "one browser proves the broadcast flow");
  await setLiveSessions([planner, tester]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    // Both sessions are live with no Dispatch activity of their own, so each sits under `Idle`
    // (`web/src/features/agents/agent-groups.ts`), which the page draws open: there is no fold
    // to open before the row's checkbox is reachable, and the heading counts both.
    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName("Idle (2)");
    await page.getByRole("checkbox", { name: "Select Planner for broadcast" }).check();
    const composer = page.getByRole("region", { name: "Broadcast" });
    const box = composer.getByRole("textbox", { name: "Broadcast message" });
    await box.fill("First line");

    // Enter writes a line and sends nothing: the regression guard for the key that sends.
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

// LEGION-540. A broadcast's body is Markdown wherever it shows: the broadcast page's header, the
// recipient's copy on the Agents page, and the list's one-line preview. A numbered list is a
// list, not one run-on line; and the preview, which runs the list onto one line, shows exactly
// one line of it. The row's own narrow-screen claim is the row below this one.
// SLOW(>=2s): one send to two recipients and three renders of the same body.
test("a broadcast written as a numbered list renders as a list on the broadcast page, the Agents page and the broadcasts list", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([planner, tester]);
  // Longer than a Broadcasts row is wide on any project's viewport, so the list's preview has
  // something to cut: the row's own assertion below fails if it ever fits on one line unclamped.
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

    // The broadcast page: its header shows the body as the author wrote it, a numbered list of
    // three items with the bold and the code span, and nothing of the syntax.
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

    // Every recipient was sent the list as written: the wire carries the line breaks. The server
    // answers the send before it delivers, so the fake's record is waited for, not read once.
    await expect
      .poll(async () => (await getSentMessages()).map((entry) => entry.message))
      .toEqual([body, body]);

    // The recipient's copy on the Agents page renders the same way. A broadcast is the viewer's
    // own send, not a signal from the session, so both recipients are still Idle.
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

    // The list's one-line preview keeps the formatting and drops the syntax, and the browser
    // cuts it to its one line: the text overflows the box (so there is something to cut) and
    // the box is one line tall. A preview whose clamp a later rule overrides wraps instead.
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
    // The sender is drawn outside the row's link, never inside it (`AgentName` links a session
    // to its live conversation, and one link never holds another), and the row link keeps its
    // broadcast destination.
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

// The narrow-screen half of the row above. Below `xl` every link is an inline-flex box with
// centred items (styles.css's touch rule), so a Broadcasts row has to stack its sender above
// its link itself; and the row's one-line preview is the widest thing on the page, so a row
// that widens the page widens it here.
test("a Broadcasts row keeps its sender above its link and fits the screen @phone @phone-only", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([planner]);
  // Longer than the row is wide on any project's viewport, so the preview has something to cut.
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
    // The waits above drew the sender, and a drawn element has a box, so its box is there.
    const senderBox = await sender.boundingBox();
    // The row's link was waited for above too, so its box is there as the sender's is.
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
// the broadcast page it navigated to, and the row then waits out the relay's back-off for the
// try that lands it.
test("a session that goes away before the send is excluded by the server and named on the broadcast, and a copy the listener could not take lands when it can", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([planner, tester, observer]);
  // The Tester's listener answers every send 503. That is an outage status, which the relay
  // tries again on the outbox's back-off for 24 hours rather than settling the copy
  // (dispatch://INFRA-7343, R2: `intentShouldRetry`, `api/relay_intent.go:369-381`, over the
  // `envoy listener: ` prefix `retryableDeliveryFailure` reads, `api/envoy_resolve.go:271-283`),
  // so its copy waits while it stands. A 404 would not do: Dispatch queues a copy for a session
  // no store of the listener's holds, and a queued copy is no wait.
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
    // The Observer ends after the browser judged the selection and before the send lands: the
    // race the server re-checks for, and the only exclusion the browser cannot predict. It has
    // to be the ended session rather than one merely missing from the listener's list, because
    // the server now asks about each selected session by id and a session the list has dropped
    // while its record stands still answers - and is still sent to.
    await setSessionRecord(observer.session_id, "absent");
    await send.click();
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);
    const broadcastID = new URL(page.url()).pathname.split("/").at(-1) ?? "";

    await expect(page.getByText(EXCLUDED_AS_NOT_LIVE)).toBeVisible();
    await expect(page.getByRole("article", { name: "Observer" })).toHaveCount(0);

    const waiting = page.getByRole("article", { name: "Tester" });
    // Nothing has failed: the relay holds the Tester's copy for its next try, so the article
    // says it is still going out and offers no Retry of it.
    await expect(waiting.getByText("Sending to Tester (BTW)")).toBeVisible();
    await expect(waiting.getByText(/^Failed:/)).toHaveCount(0);
    await expect(waiting.getByRole("button", { name: "Retry" })).toHaveCount(0);
    await expect(
      page.getByRole("article", { name: "Planner" }).getByText("Asking Planner (BTW)")
    ).toBeVisible();

    // The listener takes the Tester's sends again: the relay's next try lands that copy, and
    // makes no second attempt for it.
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

// INFRA-249. The listener's live list is its in-memory cache, and a cache that is refilling -
// after the session bucket was recreated, or while another listener's registrations arrive -
// names none of the sessions working behind it. The server resolves each selected session by id
// against the store instead, so a broadcast the human already composed still reaches them.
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
    // Both sessions vanish from the listener's list between the page's read and the send, with
    // their records untouched: they are working, and the send must reach them.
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

// LEGION-446. The browser drops a same-tick double press itself, so the repeat here is the one a
// proxy or a flaky connection makes: the same request, the same key, the same human.
// @pr: An idempotent repeat: the same composition sent twice is answered the original broadcast, so every agent hears it once.
test("a second identical send of one composition is answered the original broadcast, so every agent hears it once @pr", async ({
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
    // One write for the press, counted by key: a request sent again under its key is that write.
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

// The security review's case: a selected session goes away between the refused send and its
// restore. Restore draft re-sends the refused request word for word, so the composer counts the
// departed session as the request does, and the server excludes it against its own registry.
test("a session that leaves between a refused send and its restore is still in the restored request, and the server names it excluded", async ({
  browser,
}) => {
  // The page learns of a departure on its 15 s agent poll, which the page's own clock spends.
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

    // Genuinely ended, not merely dropped from the listener's list: the server resolves each
    // selected session by id now, so only a session the store holds no record of is excluded.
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
    // The session left the registry, so its chip reads the short form of its id, not its title.
    await expect(
      composer.getByRole("button", {
        name: `${shortSessionId(observer.session_id)} ✕`,
        exact: true,
      })
    ).toBeVisible();
    await composer.getByRole("button", { name: "Send to 2" }).click();
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);
    // Two writes, counted by key: a request sent again under its key is the same write. The second
    // is word for word, under a key of its own: Dispatch would answer the refused key its refusal.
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

/** A broadcast from alice to `sessions`, each of which has answered its copy, as the
 *  `dispatch message` reply does. */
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

/** An Agents-page row by the session's title. */
function agentRow(page: Page, title: string): Locator {
  return page
    .getByRole("region", { name: "Agents" })
    .locator("article")
    .filter({ has: page.getByRole("heading", { level: 2, name: title }) });
}

// LEGION-485. The broadcast page shows every recipient's answer, so opening it reads them: the
// navigation badge and each agent's row drop them, here and on the viewer's other tabs, without
// the viewer opening every row in turn.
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

    // The other tab hears of each read through `user_agent_state.updated`, with no reload.
    await expect(agents.getByText(/^New repl/)).toHaveCount(0);
    for (const title of ["Tester", "Observer", "Planner"]) {
      await expect(agentRow(agents, title)).toBeVisible();
    }
    await agents.screenshot({ path: testInfo.outputPath("agents-after-read.png"), fullPage: true });
  } finally {
    await alice.close();
  }
});

// The constraint the read mark sets: it is per session and covers every older reply, so moving it
// through a broadcast answer would also read the session's older answer to another message, which
// the viewer never saw. Opening the broadcast reads its own answers alone; that older answer, and
// an answer newer than anything the page shows, both still count.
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

// @firefox: the engine makes a box that scrolls a Tab stop of its own,
// holding controls or not. On a short screen the composer's notice slot is one line high and
// scrolls a longer notice inside it (`composerLineLayout`); here the Excluded line, which names
// each excluded agent as a link.
// SLOW(>=2s): the Agents page loaded at 844 by 390, three agents ticked and Send picked, and every
// Tab stop of the page walked.
test("the Broadcast notice on a short screen makes no unnamed Tab stop @firefox", async ({
  browser,
}) => {
  // A second Aside-only session, so the Excluded line names two agents.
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
