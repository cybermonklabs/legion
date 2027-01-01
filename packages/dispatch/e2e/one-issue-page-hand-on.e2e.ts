/** @stack real the asks, their hand-ons, replies and answer are written through the API and the
 *  real `dispatch` command, and every page signs in for real, each issue page the joined page */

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
} from "./api";
import { pressMenuItem } from "./ask-card";
import { runDispatch } from "./dispatch-cli";
import { documentEditor, indexedBlockAsk, needsYouCards } from "./editor";
import { handTo as handCardTo, handOnPerson } from "./hand-on";
import { backToList, inboxList, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import { COMPACT_VIEWPORT_WIDTH, replyRowId } from "./inbox-threads";
import { viewportAt } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { PHONE_LAYOUT_WIDTH } from "./reading-pane";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const DESKTOP = viewportAt(1440);

const asker = {
  actor: {
    id: "e2e-asked-of-asker",
    kind: "session" as const,
    origin: { session_title: "Planner" },
  },
  as: "agent" as const,
};

async function reader(browser: Browser, login: string): Promise<BrowserContext> {
  const context = await asUser(browser, login);
  await withIssuePage(context, login);
  return context;
}

async function askAt(page: Page, key: string, askId: string): Promise<Locator> {
  await page.goto(`/issues/${key}/asks/${askId}`);
  const card = page
    .locator("#issue-threads-panel [data-testid='inbox-pane']")
    .getByTestId(`ask-${askId}`);
  await expect(
    card,
    `/issues/${key}/asks/${askId} drew no card of the ask in Threads`
  ).toBeVisible();
  return card;
}

function cardHandOn(card: Locator): Locator {
  return card.locator("[data-ask-menu-button]");
}

function turnLine(card: Locator, askId: string): Locator {
  return card.getByTestId(`turn-${askId}`);
}

function handedOnLine(card: Locator): Locator {
  return card.locator("[data-ask-handed-on]");
}

async function handOnTo(card: Locator, login: string): Promise<void> {
  await pressMenuItem(card, "hand-on");
  const person = handOnPerson(
    card.page().getByRole("dialog", { name: "Hand this question to" }),
    login
  );
  await expect(person).toHaveCount(1);
  await expect(person).toHaveAttribute("aria-selected", "false");
  await person.click();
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

// SLOW(>=2s): one hand-on read on nine surfaces at once - two Inboxes, two Agents pages, two issue pages, the replies, a document's margin and a decision block.
test("a person hands an ask to another person from its card at the ask's address, and it moves between the two Inboxes", async ({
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

  let alice: BrowserContext | undefined;
  let bob: BrowserContext | undefined;
  let aliceNew: BrowserContext | undefined;
  let bobNew: BrowserContext | undefined;
  try {
    alice = await asUser(browser, "alice");
    bob = await asUser(browser, "bob");
    aliceNew = await reader(browser, "alice");
    bobNew = await reader(browser, "bob");
    const alicePage = await alice.newPage();
    await alicePage.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });
    const bobPage = await bob.newPage();
    await bobPage.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });
    const aliceIssue = await aliceNew.newPage();
    await aliceIssue.setViewportSize(DESKTOP);
    const aliceAgents = await alice.newPage();
    const bobAgents = await bob.newPage();

    await alicePage.goto("/?group=waiting-on");
    await bobPage.goto("/?group=waiting-on");
    const aliceCard = await askAt(aliceIssue, hers.key, moved.id);
    await expect(
      turnLine(aliceCard, moved.id),
      "the card names another person before any hand-on"
    ).toHaveCount(0);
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
    await expect(cardHandOn(rowCard)).toHaveCount(1);
    await expect(rowCard.getByTestId(`turn-${moved.id}`)).toHaveCount(0);
    await handCardTo(rowCard, "bob");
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
    await expect(turnLine(aliceCard, moved.id)).toContainText("Waiting on bob");
    await expect(handedOnLine(aliceCard)).toContainText("handed on by alice");
    await expect(
      handedOnLine(aliceCard).locator(`time[datetime="${handedOn.asked_of_at}"]`)
    ).toHaveCount(1);

    const bobIssue = await bobNew.newPage();
    await bobIssue.setViewportSize(DESKTOP);
    const bobIssueCard = await askAt(bobIssue, hers.key, moved.id);
    await expect(handedOnLine(bobIssueCard)).toContainText("handed on by alice");
    await expect(
      turnLine(bobIssueCard, moved.id),
      "bob's card names another person the ask waits on"
    ).toHaveCount(0);
    await expect(cardHandOn(bobIssueCard)).toHaveCount(1);
    await bobIssue.close();

    await selectRow(bobPage, moved.id);
    const paneCard = inboxPane(bobPage).getByTestId(`ask-${moved.id}`);
    await expect(cardHandOn(paneCard)).toHaveCount(1);
    await expect(paneCard.getByTestId(`turn-${moved.id}`)).toHaveCount(0);
    await expect(cardHandOn(aliceCard)).toHaveCount(1);

    const docPage = await alice.newPage();
    await docPage.goto(`/projects/CORE/documents/${runbook.artifact.slug}`);
    const marginCard = needsYouCards(docPage).getByTestId(`ask-${docAsk.id}`);
    await expect(marginCard).toBeVisible();
    await expect(cardHandOn(marginCard)).toHaveCount(1);
    await docPage.goto(`/issues/${blocked.key}`);
    const block = documentEditor(docPage).locator('[data-dispatch-ask-block="rollout-decision"]');
    const blockCard = block.locator(`article[data-testid="ask-${blockAsk.id}"]`);
    await expect(blockCard).toBeVisible();
    await expect(cardHandOn(blockCard)).toHaveCount(1);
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

    await handCardTo(paneCard, "alice");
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

    await handOnTo(aliceCard, "bob");
    await expect(inboxRow(bobPage, moved.id)).toBeVisible();
    await expect(inboxRow(alicePage, moved.id)).toHaveCount(0);
    await handOnTo(aliceCard, "alice");
    await expect
      .poll(async () => (await getAsk(moved.id, { login: "alice" })).ask.asked_of ?? null)
      .toBeNull();
    await expect(inboxRow(alicePage, moved.id)).toBeVisible();
    await expect(inboxRow(bobPage, moved.id)).toHaveCount(0);

    await handOnTo(aliceCard, "bob");
    await expect(inboxRow(bobPage, moved.id)).toBeVisible();
    await selectRow(bobPage, moved.id);
    const bobCard = inboxPane(bobPage).getByTestId(`ask-${moved.id}`);
    await bobCard.getByLabel("Your answer").fill("Read DISPATCH_ROLLOUT_FLAG.");
    await bobCard.getByRole("button", { name: "Answer", exact: true }).click();
    await handsOff(bobPage);
    await expect
      .poll(async () => (await getAsk(moved.id, { login: "bob" })).ask.state)
      .toBe("answered");
    await expect(aliceCard, "the ask's card never drew its answer").toContainText(
      "Read DISPATCH_ROLLOUT_FLAG."
    );
    await expect(aliceCard.locator(`[data-ask-answer-result="${moved.id}"]`)).toContainText("bob");
    await expect(
      cardHandOn(aliceCard),
      "the hand-on menu stayed on an answered question"
    ).toHaveCount(0);
    await expect(inboxRow(bobPage, moved.id)).toHaveCount(0);
    await expect(inboxRow(alicePage, moved.id)).toHaveCount(0);
  } finally {
    await alice?.close();
    await bob?.close();
    await aliceNew?.close();
    await bobNew?.close();
  }
});

function rowFor(stdout: string, askId: string): string {
  const rows = stdout.split("\n").filter((line) => line.startsWith("- "));
  const row = rows.find((line) => (line.split(" · ").at(-1) ?? "").includes(askId));
  expect(row, `no open-asks row names ${askId}: ${rows.join(" | ")}`).toBeDefined();
  return row ?? "";
}

function printedCounts(stdout: string): { agent: number; human: number; total: number } {
  const number = (pattern: RegExp): number => {
    const found = pattern.exec(stdout);
    expect(found, `${pattern.source} is not in: ${stdout}`).not.toBeNull();
    return Number(found?.[1] ?? -1);
  };
  return {
    agent: number(/^Waiting on agent \((\d+)\):$/m),
    human: number(/^Waiting on human \((\d+)\):$/m),
    total: number(/^(\d+) unanswered asks? (?:you authored|on the [A-Z][A-Z0-9]* project's)/m),
  };
}

function askedId(stdout: string): string {
  const id = /^Asked ([0-9a-f-]{36}) on /m.exec(stdout)?.[1];
  expect(id, `dispatch ask printed no ask id: ${stdout}`).toBeDefined();
  return id ?? "";
}

// SLOW(>=2s): five cold `bun` starts of the real `dispatch` command, each its own process, and a hand-on from the ask's card between them.
test("open-asks names the person each ask waits on, before and after a hand-on from the ask's card", async ({
  browser,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "the command runs outside the browser");
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const issue = await createIssue(
    { project: "CORE", title: "Ship the rollout flag" },
    { login: "alice" }
  );
  expect(issue.assignee).toBe("alice");
  const runbook = await createProjectDocument("CORE", {
    content: "# Runbook\n\nRestart, reseed, reopen.\n",
    name: "Runbook",
  });

  const home = mkdtempSync(join(tmpdir(), "dispatch-asked-of-open-asks-"));
  const bob = await reader(browser, "bob");
  try {
    const opened = await runDispatch(
      [
        "ask",
        "--issue",
        issue.key,
        "--question",
        "The rollout reads one flag name and the runbook names another. Which one ships?",
      ],
      home
    );
    expect(opened.code, `${opened.stdout}${opened.stderr}`).toBe(0);
    const issueAsk = askedId(opened.stdout);

    const onDocument = await runDispatch(
      [
        "ask",
        "--project",
        "CORE",
        "--artifact",
        runbook.artifact.slug,
        "--question",
        "The runbook is the only copy of the restart steps. Keep it in the repository?",
      ],
      home
    );
    expect(onDocument.code, `${onDocument.stdout}${onDocument.stderr}`).toBe(0);
    const documentAsk = askedId(onDocument.stdout);

    const own = await runDispatch(["open-asks"], home);
    expect(own.code, `${own.stdout}${own.stderr}`).toBe(0);
    expect(rowFor(own.stdout, issueAsk)).toContain(" · asked of alice · ");
    expect(rowFor(own.stdout, documentAsk)).toContain(" · asked of carol · ");
    expect(printedCounts(own.stdout)).toEqual({ agent: 0, human: 2, total: 2 });

    const project = await runDispatch(["open-asks", "--project", "CORE"], home);
    expect(project.code, `${project.stdout}${project.stderr}`).toBe(0);
    expect(rowFor(project.stdout, issueAsk)).toContain(" · asked of alice · ");
    expect(rowFor(project.stdout, documentAsk)).toContain(" · asked of carol · ");
    expect(printedCounts(project.stdout)).toEqual({ agent: 0, human: 2, total: 2 });

    const page = await bob.newPage();
    await page.setViewportSize(DESKTOP);
    const card = await askAt(page, issue.key, issueAsk);
    await expect(
      turnLine(card, issueAsk),
      "the question's card names nobody it waits on"
    ).toContainText("Waiting on alice");
    await expect(handedOnLine(card), "the card names a hand-on before any").toHaveCount(0);
    await handOnTo(card, "bob");
    await expect(handedOnLine(card)).toContainText("handed on by bob");
    await expect(
      turnLine(card, issueAsk),
      "the card still names another person the ask waits on"
    ).toHaveCount(0);
    await expect
      .poll(async () => (await getAsk(issueAsk, { login: "bob" })).ask.asked_of)
      .toBe("bob");

    const after = await runDispatch(["open-asks"], home);
    expect(after.code, `${after.stdout}${after.stderr}`).toBe(0);
    expect(rowFor(after.stdout, issueAsk)).toContain(" · asked of bob · ");
    expect(rowFor(after.stdout, documentAsk)).toContain(" · asked of carol · ");
    expect(printedCounts(after.stdout)).toEqual({ agent: 0, human: 2, total: 2 });
  } finally {
    await bob.close();
    rmSync(home, { force: true, recursive: true });
  }
});
