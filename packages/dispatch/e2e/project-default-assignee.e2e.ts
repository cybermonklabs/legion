/** @stack real which person a question reaches is the server's own expression over three tables,
 *  and each of the two writes that move it must reach the open Inboxes, issue page and document
 *  page over the live socket with no reload */
import {
  createArtifactAsk,
  createAsk,
  createIssue,
  createProject,
  createProjectDocument,
  getAsk,
  patchIssue,
} from "./api";
import { needsYouCards } from "./editor";
import { listOf, listTrigger } from "./filters";
import { inboxRow } from "./inbox-pane";
import { expectInboxCount } from "./inbox-threads";
import { viewPanel } from "./issue-views";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const asker = {
  actor: { id: "e2e-default-assignee-asker", kind: "session" as const },
  as: "agent" as const,
};

async function nameDefaultFromSettings(settings: Page, from: string, login: string): Promise<void> {
  await settings.goto("/settings");
  const control = listTrigger(settings, "Default assignee of CORE");
  await expect(control).toBeEnabled();
  await expect(control).toHaveText(from);
  await control.focus();
  await control.click();
  const option = listOf(control).getByRole("option", { exact: true, name: login });
  await expect(option).toHaveCount(1);
  await option.click();
}

async function conversationCard(page: Page, issueKey: string, askId: string): Promise<Locator> {
  await page.goto(`/issues/${issueKey}`);
  await page.getByRole("tab", { name: "Conversation" }).click();
  return viewPanel(page, "Conversation").getByTestId(`ask-${askId}`);
}

// SLOW(>=2s): two browser contexts and three pages, then two live moves, each of which both open
test("a question without an explicit recipient on an unassigned issue follows its project's default assignee between two open Inboxes", async ({
  browser,
}, testInfo) => {
  const project = await createProject({ key: "CORE", name: "Core" });
  expect(project.default_assignee).toBe("alice");
  const created = await createIssue({ project: "CORE", title: "Nobody holds this" }, asker);
  const issue = await patchIssue(created.key, { assignee: null }, asker);
  expect(issue.assignee).toBeNull();
  const ask = await createAsk(issue.key, { question: "Which rollout flag?" }, asker);
  expect((await getAsk(ask.id)).ask.waiting_on_person).toBe("alice");

  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await alicePage.goto("/");
    await bobPage.goto("/");

    await expect(inboxRow(alicePage, ask.id)).toBeVisible();
    await expect(
      alicePage.getByRole("button", { name: /^Asks waiting on you: 1 item/ })
    ).toBeVisible();
    await expectInboxCount(alicePage, 1);
    await expect(inboxRow(bobPage, ask.id)).toHaveCount(0);
    await expect(bobPage.locator("[data-inbox-row]")).toHaveCount(0);
    await expectInboxCount(bobPage, 0);

    await nameDefaultFromSettings(await bob.newPage(), "alice", "bob");

    await expect(inboxRow(bobPage, ask.id)).toBeVisible();
    await expect(
      bobPage.getByRole("button", { name: /^Asks waiting on you: 1 item/ })
    ).toBeVisible();
    await expectInboxCount(bobPage, 1);
    await expect(inboxRow(alicePage, ask.id)).toHaveCount(0);
    await expect(alicePage.getByText("Nothing is waiting on you")).toBeVisible();
    await expectInboxCount(alicePage, 0);
    const shot = testInfo.outputPath(`project-default-assignee-moved-${testInfo.project.name}.png`);
    await bobPage.screenshot({ fullPage: true, path: shot });
    await testInfo.attach(`the question in the new default's Inbox (${testInfo.project.name})`, {
      contentType: "image/png",
      path: shot,
    });

    await patchIssue(issue.key, { assignee: "alice" }, asker);
    await expect(inboxRow(alicePage, ask.id)).toBeVisible();
    await expect(
      alicePage.getByRole("button", { name: /^Asks waiting on you: 1 item/ })
    ).toBeVisible();
    await expectInboxCount(alicePage, 1);
    await expect(inboxRow(bobPage, ask.id)).toHaveCount(0);
    await expect(bobPage.getByText("Nothing is waiting on you")).toBeVisible();
    await expectInboxCount(bobPage, 0);
    expect((await getAsk(ask.id)).ask.waiting_on_person).toBe("alice");
  } finally {
    await alice.close();
    await bob.close();
  }
});

// SLOW(>=2s): two browser contexts and three pages, one of them the live document, then one live
test("issue and document pages follow a default move: a question's card names the new default as the person it waits on, on the issue page and on the document page", async ({
  browser,
}, testInfo) => {
  const project = await createProject({ key: "CORE", name: "Core" });
  expect(project.default_assignee).toBe("alice");
  const created = await createIssue({ project: "CORE", title: "Nobody holds this" }, asker);
  const issue = await patchIssue(created.key, { assignee: null }, asker);
  expect(issue.assignee).toBeNull();
  const issueAsk = await createAsk(issue.key, { question: "Which rollout flag?" }, asker);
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
  expect((await getAsk(issueAsk.id)).ask.waiting_on_person).toBe("alice");
  expect((await getAsk(docAsk.id)).ask.waiting_on_person).toBe("alice");

  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const issuePage = await alice.newPage();
    const issueCard = await conversationCard(issuePage, issue.key, issueAsk.id);
    const docPage = await alice.newPage();
    await docPage.goto(`/projects/CORE/documents/${runbook.artifact.slug}`);
    const docCard = needsYouCards(docPage).getByTestId(`ask-${docAsk.id}`);
    await expect(issueCard).toBeVisible();
    await expect(docCard).toBeVisible();
    await expect(issueCard.getByTestId(`turn-${issueAsk.id}`)).toHaveCount(0);
    await expect(docCard.getByTestId(`turn-${docAsk.id}`)).toHaveCount(0);

    await nameDefaultFromSettings(await bob.newPage(), "alice", "bob");

    await expect(issueCard.getByTestId(`turn-${issueAsk.id}`)).toContainText("Waiting on bob");
    await expect(docCard.getByTestId(`turn-${docAsk.id}`)).toContainText("Waiting on bob");
    for (const [name, page] of [
      ["issue", issuePage],
      ["document", docPage],
    ] as const) {
      const shot = testInfo.outputPath(
        `project-default-assignee-${name}-page-${testInfo.project.name}.png`
      );
      await page.screenshot({ fullPage: true, path: shot });
      await testInfo.attach(`the ${name} page after the move (${testInfo.project.name})`, {
        contentType: "image/png",
        path: shot,
      });
    }
    expect((await getAsk(issueAsk.id)).ask.waiting_on_person).toBe("bob");
    expect((await getAsk(docAsk.id)).ask.waiting_on_person).toBe("bob");
  } finally {
    await alice.close();
    await bob.close();
  }
});
