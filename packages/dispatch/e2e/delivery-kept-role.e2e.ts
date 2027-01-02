/** @stack real a kept attempt is what Dispatch stores from the role service's answer that it stored a
 *  post for a role that nobody holds, read back on a message and a mention */
import { roleToken } from "@legion/contracts";

import { getRoleSends, getSentMessages, setLiveSessions } from "./agents";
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

async function plannerRoleOf(title: string): Promise<[string, string]> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = (await createIssue({ project: "CORE", title })).key;
  await setLiveSessions([]);
  return [issue, roleToken(LEGION_PROJECT, issue, "planner")];
}

test("a person's message to a role that nobody holds is kept for the role's first session", async ({
  browser,
}) => {
  const [issue, token] = await plannerRoleOf("Message to an unheld role");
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
    expect(await getRoleSends()).toMatchObject([
      {
        connected_only: false,
        message: body,
        role: token,
        source: "dispatch",
        source_event_id: `dispatch:comment:${message.id}`,
      },
    ]);
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});

test("a mention of a role that nobody holds is kept for the role's first session", async ({
  browser,
}) => {
  const [issue, token] = await plannerRoleOf("Mention of an unheld role");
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
    expect(await getRoleSends()).toMatchObject([
      { role: token, source_event_id: `dispatch:comment:${comment.id}` },
    ]);
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});
