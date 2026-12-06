/** @stack real a deferred attempt is what Dispatch stores from the fake Envoy's answer to its
 *  publish on the topic of a role no live session holds, read back on a message and a mention;
 *  the registry read that decides it is the server's */
import { roleToken } from "@legion/contracts";

import {
  getPublishedMessages,
  getSentMessages,
  legionAgentEntry,
  setLegionAgents,
  setLegionAnswering,
  setLiveSessions,
} from "./agents";
import { createComment, createIssue, createMessage, createProject } from "./api";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * A role the Legion agent registry holds no entry for, while the role read says its project
 * answers, has a first holder coming: no session of the role has run yet. Dispatch queues a
 * person's message to it for that holder: Dispatch publishes it on the role's topic through the
 * listener's publish route, naming the comment or message it delivers (`dispatch_post`), and the
 * listener defers it on the role's lane for an hour and reports the role's wake; Dispatch records
 * the attempt queued. The card says so, and offers no Retry. The listener defers a publish that
 * names no session only for the post it names, so one naming none is the listener's no-holder
 * 404. Dispatch queues a mention of a role of a project that does not answer for the role too,
 * whether or not the registry holds an entry for it: no daemon answers for that entry, and the
 * listener's report wakes the role.
 *
 * The sentence is spelt out here rather than imported from the SPA, so a change to the SPA's
 * wording fails a row here rather than passing with it.
 */
const DEFERRED = (role: string) =>
  `Queued for ${role}. No live session is its holder. The listener defers the message for its next holder, for one hour.`;

/** The Legion project token every registry entry here is written under. */
const LEGION_PROJECT = "e2elegion";

/** A top-level Conversation turn containing `text` exactly. */
function turn(page: Page, text: string): Locator {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li")
    .filter({ has: page.getByText(text, { exact: true }) });
}

/** An issue of its own and its planner role's token, which no live session holds. The registry
 *  holds an entry for the planner when `entry` is set, a stopped session, and none otherwise, and
 *  the role read says the project answers when `answering` is set. */
async function plannerRoleOf(
  title: string,
  { answering, entry }: { answering: boolean; entry: boolean }
): Promise<[string, string]> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = (await createIssue({ project: "CORE", title })).key;
  await setLiveSessions([]);
  await setLegionAnswering(answering);
  await setLegionAgents(
    entry
      ? [
          legionAgentEntry({
            issue,
            legionProject: LEGION_PROJECT,
            role: "planner",
            sessionId: "e2e-stopped-planner",
            startedAt: "2026-11-16T00:00:00Z",
          }),
        ]
      : []
  );
  return [issue, roleToken(LEGION_PROJECT, issue, "planner")];
}

test("a person's message to a role with no entry, of a project that answers, is queued for the role's next holder", async ({
  browser,
}) => {
  const [issue, token] = await plannerRoleOf("Message to a role with no entry", {
    answering: true,
    entry: false,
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
    // The listener stored the message for the role, so the publish is real and Retry is not
    // offered: a second copy is exactly what the deferred message makes unnecessary.
    await expect(turn(page, body).getByRole("button", { name: "Retry" })).toHaveCount(0);
    const published = await getPublishedMessages();
    expect(published).toHaveLength(1);
    expect(published[0]).toMatchObject({
      dispatch_post: { id: message.id, kind: "message" },
      keep: true,
      message: body,
      source: "dispatch",
      topic: `notifications.role.${token}`,
    });
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});

test("a mention of a role with no entry, of a project that answers, is queued for the role's next holder", async ({
  browser,
}) => {
  const [issue, token] = await plannerRoleOf("Mention of a role with no entry", {
    answering: true,
    entry: false,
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
      topic: `notifications.role.${token}`,
    });
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});

// The other half of the rule: a role of a project that does not answer has no daemon to answer
// for its stopped entry, so Dispatch queues a mention of it for the role too, and the listener
// defers it and reports the role's wake to Legion (`unheldRoleTarget` in the Go API): published
// on the role's topic, sent to no session, and never the listener's no-holder failure.
test("a mention of a role of a project that does not answer is queued for the role", async ({
  browser,
}) => {
  const [issue, token] = await plannerRoleOf("Mention of a role whose project does not answer", {
    answering: false,
    entry: true,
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
      topic: `notifications.role.${token}`,
    });
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});
