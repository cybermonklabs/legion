/** @stack real each row sends a comment and reads the stored record back - the party set the server
 *  reads out of the body, its delivery rows and the frames the fake Envoy listener took - and the
 *  refusals are the server's own */
import {
  type FakeSession,
  getSentMessages,
  plannerMention,
  plannerSession,
  setLiveSessions,
} from "./agents";
import { createComment, createIssue, createProject, listComments } from "./api";
import { commentField, pickReference } from "./ref-picker";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const role = (token: string) => `[${token}](dispatch://role/${token})`;

async function send(page: Page, issueKey: string) {
  const answer = page.waitForResponse(
    (candidate) =>
      candidate.request().method() === "POST" &&
      new URL(candidate.url()).pathname === `/api/v1/issues/${issueKey}/comments`
  );
  await page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("button", { exact: true, name: "Send" })
    .click();
  return await answer;
}

// SLOW(>=2s): the pick's own read of the registry, the send, and the delivery the fake listener
test("a picked party is the text's own reference: no mentions array, and the comment it stores names, delivers to and shows that party", async ({
  browser,
}) => {
  await setLiveSessions([plannerSession]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A mention is a reference" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const field = commentField(page);
    await pickReference(field, "@Planner", /^Planner\b/);
    await expect(field).toHaveValue(plannerMention);
    await field.press("End");
    await field.pressSequentially(" please look.");

    const answer = await send(page, issue.key);
    expect(answer.status()).toBe(201);
    expect(answer.request().postDataJSON()).toEqual({
      body: `${plannerMention} please look.`,
      delivery: "aside",
    });

    await expect
      .poll(() => listComments(issue.key))
      .toMatchObject([
        {
          body: `${plannerMention} please look.`,
          mentions: [{ target: `session:${plannerSession.session_id}` }],
        },
      ]);
    await expect
      .poll(() => getSentMessages())
      .toMatchObject([{ target_session: plannerSession.session_id }]);

    const turn = page
      .getByRole("list", { name: "Conversation turns" })
      .locator(":scope > li")
      .filter({ hasText: "please look." });
    const named = turn
      .locator("[data-markdown-preview], [data-markdown-body]")
      .getByRole("link", { exact: true, name: `@${plannerSession.title}` });
    await expect(named).toHaveAttribute("href", `/agents/${plannerSession.session_id}/live`);
    await expect(named).toHaveAttribute(
      "data-dispatch-ref",
      `dispatch://agent/${plannerSession.session_id}`
    );
  } finally {
    await alice.close();
  }
});

async function expandedComment(page: Page, id: string): Promise<Locator> {
  const card = page.locator(`[data-turn="comment:${id}"]`);
  await card.getByRole("button", { name: "Expand thread" }).click();
  await expect(card.getByRole("button", { exact: true, name: "Edit" })).toBeVisible();
  return card;
}

const steerPlanner: FakeSession = { ...plannerSession, capabilities: ["aside", "btw", "steer"] };

// SLOW(>=2s): two saves of one comment, each of which the page reads back, with the listener
test("an edit that adds a party delivers to it once, and one that removes the party sends nothing more", async ({
  browser,
}) => {
  await setLiveSessions([steerPlanner]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Edited mentions" });
  const comment = await createComment(issue.key, { body: "Nobody is named here." });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const card = await expandedComment(page, comment.id);
    const named = card.getByRole("link", { exact: true, name: `@${plannerSession.title}` });

    const edit = async (body: string) => {
      await card.getByRole("button", { exact: true, name: "Edit" }).click();
      const field = card.getByRole("textbox", { name: "Edit comment" });
      await field.fill(body);
      await card.getByRole("button", { exact: true, name: "Save" }).click();
      await expect(field).toHaveCount(0);
    };

    await edit(`${plannerMention} is named now.`);
    await expect
      .poll(() => listComments(issue.key))
      .toMatchObject([
        {
          body: `${plannerMention} is named now.`,
          deliveries: [
            {
              attempts: [{ attempt: 1, delivery: "steer", state: "sent" }],
              target: `session:${plannerSession.session_id}`,
            },
          ],
          mentions: [{ delivery: "steer", target: `session:${plannerSession.session_id}` }],
        },
      ]);
    await expect(named).toHaveAttribute("href", `/agents/${plannerSession.session_id}/live`);
    expect(await getSentMessages()).toMatchObject([{ target_session: plannerSession.session_id }]);

    await edit("Nobody is named here, after all.");
    await expect
      .poll(() => listComments(issue.key))
      .toMatchObject([
        {
          body: "Nobody is named here, after all.",
          deliveries: [
            {
              attempts: [{ attempt: 1, state: "sent" }],
              target: `session:${plannerSession.session_id}`,
            },
          ],
          mentions: [{ target: `session:${plannerSession.session_id}` }],
        },
      ]);
    await expect(named).toHaveCount(0);
    expect(await getSentMessages()).toMatchObject([{ target_session: plannerSession.session_id }]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): three sends from one page, the first of which waits on a delivery.
test("one party named twice delivers once, eleven are refused, and a person alone is written and delivered to nobody", async ({
  browser,
}) => {
  await setLiveSessions([plannerSession]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "What a party set earns" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const field = commentField(page);

    await field.fill(`${plannerMention} and ${plannerMention} again.`);
    expect((await send(page, issue.key)).status()).toBe(201);
    await expect
      .poll(() => getSentMessages())
      .toMatchObject([{ target_session: plannerSession.session_id }]);

    await field.fill(
      Array.from({ length: 11 }, (_value, index) => role(`cap-role-${index + 1}`)).join(" ")
    );
    const refused = await send(page, issue.key);
    expect(refused.status()).toBe(400);
    expect(await refused.json()).toMatchObject({
      code: "MENTION_INPUT",
      error: "mentions allow at most 10 targets",
    });
    await expect(page.getByText("mentions allow at most 10 targets")).toBeVisible();

    await field.fill("/btw [Dana](dispatch://person/dana@example.test) take a look.");
    const person = await send(page, issue.key);
    expect(person.status()).toBe(201);
    expect(person.request().postDataJSON()).toEqual({
      body: "[Dana](dispatch://person/dana@example.test) take a look.",
      delivery: "btw",
    });
    expect(
      (await getSentMessages()).filter((sent) => sent.target_session !== plannerSession.session_id)
    ).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a send, the record read back, and the listener watched after it.
test("a party reference inside a fenced code block names nobody and sends nothing", async ({
  browser,
}) => {
  await setLiveSessions([plannerSession]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A fenced address names nobody" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);

    const fence = "```";
    await commentField(page).fill(
      `How a mention is written:\n\n${fence}\n${plannerMention}\n${fence}`
    );
    const answer = await send(page, issue.key);
    expect(answer.status()).toBe(201);
    expect(await answer.json()).toMatchObject({ mentions: [] });
    expect(await listComments(issue.key)).toMatchObject([{ deliveries: [], mentions: [] }]);
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a send, the record read back, and the listener watched after it.
test("a party reference inside a code span names nobody and sends nothing", async ({ browser }) => {
  await setLiveSessions([plannerSession]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A span address names nobody" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);

    await commentField(page).fill(`Write \`${plannerMention}\` to reach them.`);
    await expect(page.getByRole("list", { name: "Mention targets" })).toHaveCount(0);

    const answer = await send(page, issue.key);
    expect(answer.status()).toBe(201);
    expect(await answer.json()).toMatchObject({ mentions: [] });
    expect(await listComments(issue.key)).toMatchObject([{ deliveries: [], mentions: [] }]);
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a send, the record read back, and the listener watched after it.
test("a party reference inside an indented code block names nobody and sends nothing", async ({
  browser,
}) => {
  await setLiveSessions([plannerSession]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "An indented address names nobody" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);

    await commentField(page).fill(`How a mention is written:\n\n    ${plannerMention}\n`);
    await expect(page.getByRole("list", { name: "Mention targets" })).toHaveCount(0);

    const answer = await send(page, issue.key);
    expect(answer.status()).toBe(201);
    expect(await answer.json()).toMatchObject({ mentions: [] });
    expect(await listComments(issue.key)).toMatchObject([{ deliveries: [], mentions: [] }]);
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a send, the record read back, and the delivery the fake listener takes after it.
test("a party a draft names outside code is delivered to once, whatever the same draft writes in code", async ({
  browser,
}) => {
  await setLiveSessions([plannerSession]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Code beside a mention" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);

    const fence = "```";
    await commentField(page).fill(
      `${plannerMention} please look.\n\n${fence}\n${plannerMention}\n${fence}`
    );
    await expect(page.getByRole("list", { name: "Mention targets" })).toHaveText(
      `session:${plannerSession.session_id}`
    );

    const answer = await send(page, issue.key);
    expect(answer.status()).toBe(201);
    await expect
      .poll(() => listComments(issue.key))
      .toMatchObject([{ mentions: [{ target: `session:${plannerSession.session_id}` }] }]);
    await expect
      .poll(() => getSentMessages())
      .toMatchObject([{ target_session: plannerSession.session_id }]);
    expect(await getSentMessages()).toHaveLength(1);
  } finally {
    await alice.close();
  }
});
