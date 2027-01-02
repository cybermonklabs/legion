/** @stack real a deferred attempt is what Dispatch stores from the fake Envoy's answer to its
 *  publish on the topic of a role no live session holds, read back on a message and a mention;
 *  the role read and the checks of the role that decide it are the server's */
import { roleToken } from "@legion/contracts";

import {
  getPublishedMessages,
  getSentMessages,
  setLegionAnswering,
  setLiveSessions,
} from "./agents";
import { createComment, createIssue, createMessage, createProject } from "./api";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const DEFERRED = (role: string) =>
  `Queued for ${role}. No live session is its holder. The listener defers the message for its next holder, for one hour.`;

const LEGION_PROJECT = "e2elegion";

function turn(page: Page, text: string): Locator {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li")
    .filter({ has: page.getByText(text, { exact: true }) });
}

async function plannerRoleOf(
  title: string,
  { answering }: { answering: boolean }
): Promise<[string, string]> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = (await createIssue({ project: "CORE", title })).key;
  await setLiveSessions([]);
  await setLegionAnswering(answering);
  return [issue, roleToken(LEGION_PROJECT, issue, "planner")];
}

test("a person's message to a role no session has held, of a project that answers, is queued for the role's next holder", async ({
  browser,
}) => {
  const [issue, token] = await plannerRoleOf("Message to a role with no entry", {
    answering: true,
  });
  const role = `role:${token}`;
  const body = "Pick this up when you start.";
  const message = await createMessage(issue, { body, delivery: "steer", target: role });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue}/conversation`);
    await expect(turn(page, body)).toContainText(DEFERRED(role));
    await expect(turn(page, body)).not.toContainText("no holder");
    await expect(turn(page, body)).not.toContainText("agent is not running");
    await expect(turn(page, body).getByRole("button", { name: "Retry" })).toHaveCount(0);
    const published = await getPublishedMessages();
    expect(published).toHaveLength(1);
    expect(published[0]).toMatchObject({
      dispatch_post: { id: message.id, kind: "comment" },
      keep: true,
      message: body,
      source: "dispatch",
      topic: `notifications.role.E2ELEGION.${token}`,
    });
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});

test("a mention of a role no session has held, of a project that answers, is queued for the role's next holder", async ({
  browser,
}) => {
  const [issue, token] = await plannerRoleOf("Mention of a role with no entry", {
    answering: true,
  });
  const role = `role:${token}`;
  const comment = await createComment(issue, {
    body: "Can the planner explain this when it starts?",
    delivery: "btw",
    mentions: [{ target: role }],
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue}/conversation`);
    const deliveries = page.getByRole("list", { name: "Mention deliveries" });
    await expect(deliveries).toContainText(DEFERRED(role));
    await expect(deliveries).not.toContainText("no holder");
    await expect(deliveries.getByRole("button", { name: "Retry" })).toHaveCount(0);
    const published = await getPublishedMessages();
    expect(published).toHaveLength(1);
    expect(published[0]).toMatchObject({
      dispatch_post: { id: comment.id, kind: "comment" },
      topic: `notifications.role.E2ELEGION.${token}`,
    });
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});

test("a mention of a role of a project that does not answer is queued for the role", async ({
  browser,
}) => {
  const [issue, token] = await plannerRoleOf("Mention of a role whose project does not answer", {
    answering: false,
  });
  const role = `role:${token}`;
  const comment = await createComment(issue, {
    body: "Can the planner pick this up when it runs again?",
    delivery: "btw",
    mentions: [{ target: role }],
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue}/conversation`);
    const deliveries = page.getByRole("list", { name: "Mention deliveries" });
    await expect(deliveries).toContainText(DEFERRED(role));
    await expect(deliveries).not.toContainText("no holder");
    await expect(deliveries.getByRole("button", { name: "Retry" })).toHaveCount(0);
    const published = await getPublishedMessages();
    expect(published).toHaveLength(1);
    expect(published[0]).toMatchObject({
      dispatch_post: { id: comment.id, kind: "comment" },
      keep: true,
      source: "dispatch",
      topic: `notifications.role.E2ELEGION.${token}`,
    });
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});
