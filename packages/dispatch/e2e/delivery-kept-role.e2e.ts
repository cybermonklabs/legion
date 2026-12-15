/** @stack real a message or a mention of a role no live session holds fails with the listener's
 *  no-holder answer whatever the fake Envoy's role read says of the role's project, and nothing is
 *  published or sent; the role read and the failure are the server's */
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

/**
 * A role no live session holds gets no delivery from Dispatch, whatever its role read says on its
 * 404: a role whose read says its project's daemon answers (`answering`) is not published for on
 * the role's topic, and neither is one whose read leaves that out. A person's message to it and a
 * mention of it keep the listener's own no-holder failure, with nothing published and nothing
 * sent, as the release before this one records them. That release cannot settle a delivery the
 * listener keeps for the role's first holder, so this one keeps none.
 */

/** The Legion project token every role token here is written under. */
const LEGION_PROJECT = "e2elegion";

/** A top-level Conversation turn containing `text` exactly. */
function turn(page: Page, text: string): Locator {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li")
    .filter({ has: page.getByText(text, { exact: true }) });
}

/** An issue of its own and its planner role's token, which no live session holds. The role
 *  read's 404 says the project answers when `answering` is set, and leaves `answering` out
 *  otherwise. */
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

for (const answering of [true, false]) {
  const project = answering ? "a project that answers" : "a project that does not answer";

  test(`a message to a role of ${project} with no live holder fails with no holder`, async ({
    browser,
  }) => {
    const [issue, token] = await plannerRoleOf(`Message to an unheld role of ${project}`, {
      answering,
    });
    const body = "Is anyone planning this?";
    await createMessage(issue, { body, delivery: "steer", target: `role:${token}` });

    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.goto(`/issues/${issue}/conversation`);
      await expect(turn(page, body)).toContainText(`Failed: no holder for role ${token}`);
      await expect(turn(page, body)).not.toContainText("Kept for");
      expect(await getPublishedMessages()).toEqual([]);
      expect(await getSentMessages()).toEqual([]);
    } finally {
      await alice.close();
    }
  });
}

test("a mention of a role of a project that answers with no live holder fails with no holder", async ({
  browser,
}) => {
  const [issue, token] = await plannerRoleOf("Mention of an unheld role", { answering: true });
  await createComment(issue, {
    body: "Can the planner explain this when it starts?",
    delivery: "btw",
    mentions: [{ target: `role:${token}` }],
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue}/conversation`);
    const deliveries = page.getByRole("list", { name: "Mention deliveries" });
    await expect(deliveries).toContainText(`no holder for role ${token}`);
    await expect(deliveries).not.toContainText("Kept for");
    expect(await getPublishedMessages()).toEqual([]);
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});
