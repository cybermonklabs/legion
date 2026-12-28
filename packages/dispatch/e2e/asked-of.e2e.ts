/** @stack real hands an ask on and re-reads the write on every surface that draws it; whose Inbox
 *  the row sits in is the server's own expression, and each move arrives over the live socket with
 *  no reload */
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { agentRow, setLiveSessions } from "./agents";
import {
  createArtifactAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  getAsk,
  getIssue,
  patchIssue,
} from "./api";
import { runDispatch } from "./dispatch-cli";
import { documentEditor, indexedBlockAsk, needsYouCards } from "./editor";
import { handTo } from "./hand-on";
import { backToList, inboxList, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import { COMPACT_VIEWPORT_WIDTH, replyRowId } from "./inbox-threads";
import { PHONE_LAYOUT_WIDTH } from "./reading-pane";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const asker = {
  actor: {
    id: "e2e-asked-of-asker",
    kind: "session" as const,
    origin: { session_title: "Planner" },
  },
  as: "agent" as const,
};

function handOnControl(card: Locator): Locator {
  return card.locator("[data-ask-menu-button]");
}

function bandHeadings(page: Page): Locator {
  return inboxList(page).locator("h2 button");
}

async function handsOff(page: Page): Promise<void> {
  await page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
  await page.mouse.move(2, 2);
}

async function conversationCard(page: Page, issueKey: string, askId: string): Promise<Locator> {
  await page.goto(`/issues/${issueKey}/conversation`);
  return page.locator("#issue-conversation-panel").getByTestId(`ask-${askId}`);
}

// SLOW(>=2s): one hand-on read on nine surfaces at once - two Inboxes, two Agents pages, two
test("a person hands an ask to another person and it moves between the two Inboxes", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  await setLiveSessions([{ session_id: asker.actor.id, title: "Planner" }]);
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });

  const hers = await createIssue({ project: "CORE", title: "Alice's rollout" }, { login: "alice" });
  expect(hers.assignee).toBe("alice");
  const moved = await createAsk(hers.key, { question: "Which rollout flag?" }, asker);
  const stays = await createAsk(hers.key, { question: "Which region goes first?" }, asker);
  const his = await createIssue({ project: "CORE", title: "Bob's migration" }, { login: "bob" });
  expect(his.assignee).toBe("bob");
  await createAsk(his.key, { question: "Drop the legacy column?" }, asker);

  const runbook = await createProjectDocument(
    "CORE",
    { content: "# Runbook\n\nRestart, reseed, reopen.\n", name: "Runbook" },
    asker
  );
  const docAsk = await createArtifactAsk(
    runbook.artifact.id,
    { question: "Keep the runbook in the repository?" },
    asker
  );
  const blocked = await createIssue(
    {
      project: "CORE",
      spec: ':::ask{#rollout-decision urgency="med" multiple="false"}\nShip on Friday?\n\n- Ship\n- Hold\n:::\n',
      title: "Blocked decision",
    },
    asker
  );
  expect(blocked.assignee).toBe("carol");
  const blockAsk = await indexedBlockAsk(blocked.key, "rollout-decision");

  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const alicePage = await alice.newPage();
    await alicePage.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });
    const bobPage = await bob.newPage();
    await bobPage.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });
    const aliceIssue = await alice.newPage();
    const aliceAgents = await alice.newPage();
    const bobAgents = await bob.newPage();

    await alicePage.goto("/?group=waiting-on");
    await bobPage.goto("/?group=waiting-on");
    const aliceCard = await conversationCard(aliceIssue, hers.key, moved.id);
    await aliceAgents.goto("/agents");
    await bobAgents.goto("/agents");

    await expect(inboxRow(alicePage, moved.id)).toBeVisible();
    await expect(alicePage.locator("[data-inbox-row]")).toHaveCount(2);
    await expect(bandHeadings(alicePage)).toHaveText(["Waiting on you (2)"]);
    await expect(alicePage.getByRole("button", { name: /^Blocked on you: 2 items/ })).toBeVisible();
    await expect(
      agentRow(aliceAgents, asker.actor.id).getByRole("link", { name: "Needs you 2" })
    ).toBeVisible();

    await expect(inboxRow(bobPage, moved.id)).toHaveCount(0);
    await expect(bobPage.locator("[data-inbox-row]")).toHaveCount(1);
    await expect(bandHeadings(bobPage)).toHaveText(["Waiting on you (1)"]);
    await expect(bobPage.getByRole("button", { name: /^Blocked on you: 1 item/ })).toBeVisible();
    await expect(
      agentRow(bobAgents, asker.actor.id).getByRole("link", { name: "Needs you 1" })
    ).toBeVisible();

    await alicePage.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
    await selectRow(alicePage, moved.id);
    const rowCard = inboxPane(alicePage).getByTestId(`ask-${moved.id}`);
    await expect(handOnControl(rowCard)).toHaveCount(1);
    await expect(rowCard.getByTestId(`turn-${moved.id}`)).toHaveCount(0);
    await handTo(rowCard, "bob");
    await expect(alicePage.locator(`[data-inbox-reading-row="${stays.id}"]`)).toBeVisible();
    await backToList(alicePage);
    await handsOff(alicePage);
    await alicePage.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });

    await expect(inboxRow(alicePage, moved.id)).toHaveCount(0);
    await expect(alicePage.locator("[data-inbox-row]")).toHaveCount(1);
    await expect(bandHeadings(alicePage)).toHaveText(["Waiting on you (1)"]);
    await expect(alicePage.getByRole("button", { name: /^Blocked on you: 1 item/ })).toBeVisible();
    await expect(
      agentRow(aliceAgents, asker.actor.id).getByRole("link", { name: "Needs you 1" })
    ).toBeVisible();

    await expect(inboxRow(bobPage, moved.id)).toBeVisible();
    await expect(bobPage.locator("[data-inbox-row]")).toHaveCount(2);
    await expect(bandHeadings(bobPage)).toHaveText(["Waiting on you (2)"]);
    await expect(bobPage.getByRole("button", { name: /^Blocked on you: 2 items/ })).toBeVisible();
    await expect(
      agentRow(bobAgents, asker.actor.id).getByRole("link", { name: "Needs you 2" })
    ).toBeVisible();

    for (const [who, page] of [
      ["alice", alicePage],
      ["bob", bobPage],
    ] as const) {
      const shot = testInfo.outputPath(`asked-of-inbox-${who}-${testInfo.project.name}.png`);
      await page.screenshot({ path: shot, fullPage: true });
      await testInfo.attach(`${who}'s Inbox after the hand-on (${testInfo.project.name})`, {
        contentType: "image/png",
        path: shot,
      });
    }

    const handedOn = (await getAsk(moved.id, { login: "alice" })).ask;
    expect(handedOn.asked_of).toBe("bob");
    expect(handedOn.asked_of_by).toBe("alice");
    expect(handedOn.waiting_on_person).toBe("bob");
    await expect(aliceCard).toBeVisible();
    await expect(aliceCard.getByTestId(`turn-${moved.id}`)).toContainText("Waiting on bob");
    await expect(aliceCard).toContainText("handed on by alice");
    await expect(aliceCard.locator(`time[datetime="${handedOn.asked_of_at}"]`)).toHaveCount(1);

    const bobIssue = await bob.newPage();
    const bobIssueCard = await conversationCard(bobIssue, hers.key, moved.id);
    await expect(bobIssueCard).toBeVisible();
    await expect(bobIssueCard.getByTestId(`turn-${moved.id}`)).toHaveCount(0);
    await expect(handOnControl(bobIssueCard)).toHaveCount(1);
    await bobIssue.close();

    await selectRow(bobPage, moved.id);
    const paneCard = inboxPane(bobPage).getByTestId(`ask-${moved.id}`);
    await expect(handOnControl(paneCard)).toHaveCount(1);
    await expect(paneCard.getByTestId(`turn-${moved.id}`)).toHaveCount(0);
    await expect(handOnControl(aliceCard)).toHaveCount(1);

    const docPage = await alice.newPage();
    await docPage.goto(`/projects/CORE/documents/${runbook.artifact.slug}`);
    const marginCard = needsYouCards(docPage).getByTestId(`ask-${docAsk.id}`);
    await expect(marginCard).toBeVisible();
    await expect(handOnControl(marginCard)).toHaveCount(1);
    await docPage.goto(`/issues/${blocked.key}`);
    const block = documentEditor(docPage).locator('[data-dispatch-ask-block="rollout-decision"]');
    const blockCard = block.locator(`article[data-testid="ask-${blockAsk.id}"]`);
    await expect(blockCard).toBeVisible();
    await expect(handOnControl(blockCard)).toHaveCount(1);
    await docPage.close();

    await createComment(hers.key, { ask_id: moved.id, body: "Which flag do you mean?" });
    await createComment(hers.key, { ask_id: moved.id, body: "The rollout one." }, asker);
    await createComment(
      hers.key,
      { ask_id: moved.id, body: "I will take this one." },
      { login: "bob" }
    );
    await createComment(hers.key, { ask_id: moved.id, body: "Over to you, then." }, asker);

    const aliceReplies = await alice.newPage();
    const bobReplies = await bob.newPage();
    await aliceReplies.goto("/?type=question");
    await bobReplies.goto("/?type=question");
    await expect(inboxRow(aliceReplies, replyRowId(moved.id))).toBeVisible();
    await expect(inboxRow(bobReplies, replyRowId(moved.id))).toHaveCount(0);

    await handTo(paneCard, "alice");
    await handsOff(bobPage);
    await expect
      .poll(async () => (await getAsk(moved.id, { login: "alice" })).ask.asked_of ?? null)
      .toBeNull();
    expect((await getAsk(moved.id, { login: "alice" })).ask.waiting_on_person).toBe("alice");
    await expect(inboxRow(bobPage, moved.id)).toHaveCount(0);
    await expect(inboxRow(alicePage, moved.id)).toBeVisible();
    await expect(inboxRow(bobReplies, replyRowId(moved.id))).toBeVisible();
    await expect(inboxRow(aliceReplies, replyRowId(moved.id))).toHaveCount(0);
    await aliceReplies.close();
    await bobReplies.close();

    await expect(aliceCard.locator("[data-ask-handed-on]")).toContainText("handed on by bob");
    const [handedBack] = await Promise.all([
      aliceIssue.waitForResponse(
        (response) =>
          response.request().method() === "PUT" &&
          new URL(response.url()).pathname === `/api/v1/asks/${moved.id}/asked-of`
      ),
      handTo(aliceCard, "bob"),
    ]);
    expect(handedBack.ok(), "Alice's Conversation card handed the ask to Bob").toBe(true);
    await expect(inboxRow(bobPage, moved.id)).toBeVisible();
    await expect(inboxRow(alicePage, moved.id)).toHaveCount(0);
    await handTo(aliceCard, "alice");
    await expect
      .poll(async () => (await getAsk(moved.id, { login: "alice" })).ask.asked_of ?? null)
      .toBeNull();
    await expect(inboxRow(alicePage, moved.id)).toBeVisible();
    await expect(inboxRow(bobPage, moved.id)).toHaveCount(0);

    await handTo(aliceCard, "bob");
    await expect(inboxRow(bobPage, moved.id)).toBeVisible();
    await selectRow(bobPage, moved.id);
    const bobCard = inboxPane(bobPage).getByTestId(`ask-${moved.id}`);
    await bobCard.getByLabel("Your answer").fill("Read DISPATCH_ROLLOUT_FLAG.");
    await bobCard.getByRole("button", { name: "Answer", exact: true }).click();
    await handsOff(bobPage);
    await expect
      .poll(async () => (await getAsk(moved.id, { login: "bob" })).ask.state)
      .toBe("answered");
    await expect(aliceCard).toContainText("Answered by bob");
    await expect(handOnControl(aliceCard)).toHaveCount(0);
    await expect(inboxRow(bobPage, moved.id)).toHaveCount(0);
    await expect(inboxRow(alicePage, moved.id)).toHaveCount(0);
  } finally {
    await alice.close();
    await bob.close();
  }
});

// SLOW(>=2s): four `bun` starts of the real `dispatch` command, each its own process,
test("an agent sets and clears the issue assignee from the command", async ({
  browser,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "the command runs outside the browser");
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const issue = await createIssue({ project: "CORE", title: "Rotate the agent token" }, asker);
  expect(issue.assignee).toBe("carol");
  const ask = await createAsk(issue.key, { question: "Rotate before the deploy?" }, asker);
  const closed = await createIssue({ project: "CORE", title: "Already finished" }, asker);
  await patchIssue(closed.key, { status: "done" }, asker);

  const home = mkdtempSync(join(tmpdir(), "dispatch-asked-of-cli-"));
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    const assignee = page.getByLabel(`Assignee of ${issue.key}`);
    await expect(assignee).toHaveAccessibleName(`Assignee of ${issue.key} carol`);

    const bobPage = await bob.newPage();
    await bobPage.goto("/?group=waiting-on");
    await expect(bobPage.getByText("Nothing needs you")).toBeVisible();

    const assigned = await runDispatch(
      ["issue-update", "--issue", issue.key, "--assignee", "bob"],
      home
    );
    expect(assigned.code, `${assigned.stdout}${assigned.stderr}`).toBe(0);
    await expect(assignee).toHaveAccessibleName(`Assignee of ${issue.key} bob`);
    await expect(inboxRow(bobPage, ask.id)).toBeVisible();
    await expect(bobPage.locator("[data-inbox-row]")).toHaveCount(1);

    const cleared = await runDispatch(
      ["issue-update", "--issue", issue.key, "--clear-assignee"],
      home
    );
    expect(cleared.code, `${cleared.stdout}${cleared.stderr}`).toBe(0);
    await expect(assignee).toHaveAccessibleName(`Assignee of ${issue.key} Unassigned`);
    await expect(
      page.getByTestId("issue-header").getByText("Unassigned", { exact: true })
    ).toBeVisible();
    await expect(inboxRow(bobPage, ask.id)).toHaveCount(0);

    const stranger = await runDispatch(
      ["issue-update", "--issue", issue.key, "--assignee", "mallory@example.com"],
      home
    );
    expect(stranger.code).not.toBe(0);
    expect(`${stranger.stdout}${stranger.stderr}`).toContain("ASSIGNEE_NOT_ALLOWED");
    expect((await getIssue(issue.key)).assignee).toBeNull();
    await expect(assignee).toHaveAccessibleName(`Assignee of ${issue.key} Unassigned`);

    const onClosed = await runDispatch(
      ["issue-update", "--issue", closed.key, "--assignee", "bob"],
      home
    );
    expect(onClosed.code).not.toBe(0);
    expect(`${onClosed.stdout}${onClosed.stderr}`).toContain("ISSUE_CLOSED");
    expect((await getIssue(closed.key)).assignee).toBe("carol");
  } finally {
    await alice.close();
    await bob.close();
    rmSync(home, { force: true, recursive: true });
  }
});
