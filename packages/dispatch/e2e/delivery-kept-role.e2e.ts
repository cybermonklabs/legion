/** @stack real a kept attempt is what Dispatch stores from the fake Envoy's answer to its publish
 *  on the topic of a role whose role read says its project answers, read back on a message and a
 *  mention; the role read that decides it and the no-holder failure of a role whose project does
 *  not answer are the server's */
import { roleToken } from "@legion/contracts";

import {
  getPublishedMessages,
  getSentMessages,
  listedSession,
  setLegionAnswering,
  setLiveSessions,
} from "./agents";
import { createComment, createIssue, createMessage, createProject } from "./api";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const KEPT = (role: string) =>
  `Kept for ${role}: the role's next session gets it if one takes the role within one hour`;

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

test("a person's message to a role with no entry, of a project that answers, is kept for the role's first session", async ({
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
    await expect(turn(page, body)).toContainText(KEPT(role));
    await expect(turn(page, body)).not.toContainText("no holder");
    await expect(turn(page, body)).not.toContainText("is stopped");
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

test("a mention of a role with no entry, of a project that answers, is kept for the role's first session", async ({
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
    await expect(deliveries).toContainText(KEPT(role));
    await expect(deliveries).not.toContainText("no holder");
    await expect(deliveries.getByRole("button", { name: "Retry" })).toHaveCount(0);
    const published = await getPublishedMessages();
    expect(published).toHaveLength(1);
    expect(published[0]).toMatchObject({
      dispatch_post: { id: comment.id, kind: "comment" },
      topic: `notifications.role.E2ELEGION.${token}`,
    });
    expect(await getSentMessages()).toEqual([]);

    const planner = listedSession("e2e-kept-planner", "Planner");
    await setLiveSessions([{ ...planner, roles: [token] }]);
    await createComment(
      issue,
      { body: "The schema comes first.", reply_to: comment.id },
      { actor: { id: planner.session_id, kind: "session" }, as: "agent" }
    );
    await page.reload();
    await expect(deliveries).toContainText(`${role} · sent`);
    await expect(deliveries).not.toContainText("Kept for");
  } finally {
    await alice.close();
  }
});

test("a message to a role of a project that does not answer fails with no holder", async ({
  browser,
}) => {
  const [issue, token] = await plannerRoleOf("Message to an unheld role", {
    answering: false,
  });
  const body = "Is anyone planning this?";
  await createMessage(issue, { body, delivery: "steer", target: `role:${token}` });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue}/conversation`);
    await expect(turn(page, body)).toContainText(`failed · no holder for role ${token}`);
    await expect(turn(page, body)).not.toContainText("Kept for");
    expect(await getPublishedMessages()).toEqual([]);
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});
