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

/**
 * The check that a mention is a reference in the text, and nothing
 * beside it.
 *
 * What a pick writes is the link that names the party (R4), so the write carries no mentions
 * array at all; the server reads the party out of the body, stores it, delivers to it, and
 * every reader sees the party named. The refusals a mentions array earned are the ones a body
 * earns now, keyed on the same party set (`validateCommentMentions`): one party named twice is
 * one delivery, more delivering parties than the cap is `MENTION_INPUT`, and a body whose only
 * party is a person - whom nothing is delivered to - is written rather than refused, with the
 * mode the writer typed.
 */

/** A role nobody holds, written as a link; the server reads `role:<token>` out of it whether or
 *  not a session holds that role, which is what the cap counts. */
const role = (token: string) => `[${token}](dispatch://role/${token})`;

/** Sends the draft and answers the comment route's own answer. */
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
// takes before the stored comment can be read back.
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
    // The whole write: the body, and the mode the composer's rule gives for this session. No
    // mentions array goes with it - the party is in the text.
    expect(answer.status()).toBe(201);
    expect(answer.request().postDataJSON()).toEqual({
      body: `${plannerMention} please look.`,
      delivery: "aside",
    });

    // The server read the party out of the body, stored it, and delivered to it once.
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

    // And every reader sees the party named in the text itself, as `@` and its current name, a
    // link into its own live conversation. Taken from the turn's body: the card also lists the
    // delivery the mention made, whose own link names the same session.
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

/** A comment's Conversation card, expanded: Edit lives inside the thread, so a collapsed card
 *  offers none - every editing row of `e2e/conversation.e2e.ts` expands the card first. */
async function expandedComment(page: Page, id: string): Promise<Locator> {
  const card = page.locator(`[data-turn="comment:${id}"]`);
  await card.getByRole("button", { name: "Expand thread" }).click();
  await expect(card.getByRole("button", { exact: true, name: "Edit" })).toBeVisible();
  return card;
}

/** The Planner, advertising steer as a live session does. The mention an edit adds is a steer
 *  mention (`mentionForTarget(target, "steer")`, `api/comment_actions.go:342`), and a session
 *  that does not advertise the mode is no target for it (`resolveDeliveryTarget`,
 *  `api/envoy_resolve.go:156-159`, over `advertisesDelivery`, `:172-177`); the shared fixture
 *  advertises only the two modes the rows that share it need. */
const steerPlanner: FakeSession = { ...plannerSession, capabilities: ["aside", "btw", "steer"] };

// SLOW(>=2s): two saves of one comment, each of which the page reads back, with the listener
// watched across both and the relay's send of the mention the first edit added waited for.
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

    // An edit that adds the party: the party is in the stored text from then on, every reader of
    // the record sees it named, and the party is delivered to. The edit writes the added
    // mention's ledger row and its attempt 1, in the steer mode a create with no delivery member
    // gets, and commits that mention's delivery intent in the same transaction
    // (`api/comment_actions.go:337-342`, `:374-398` and `:430-451`); the outbox's relay sends the
    // intent, so the party gets one attempt and one frame
    // (`comment_body_mentions_test.go`'s
    // TestCommentEditChangesWhoItNamesAndCommitsTheAddedMentionsIntent holds that rule on the api).
    await edit(`${plannerMention} is named now.`);
    await expect
      .poll(() => listComments(issue.key))
      .toMatchObject([
        {
          body: `${plannerMention} is named now.`,
          deliveries: [
            {
              attempt: 1,
              delivery: "steer",
              state: "sent",
              target: `session:${plannerSession.session_id}`,
            },
          ],
          mentions: [{ delivery: "steer", target: `session:${plannerSession.session_id}` }],
        },
      ]);
    await expect(named).toHaveAttribute("href", `/agents/${plannerSession.session_id}/live`);
    expect(await getSentMessages()).toMatchObject([{ target_session: plannerSession.session_id }]);

    // And an edit that takes it out again: the text names nobody, so no reader sees the party
    // named in it, while the ledger of what was delivered stands as the edit that added the party
    // left it. An edit writes a mention row and an intent only for a target its new body adds
    // (`api/comment_actions.go:337-343`, which skips every target the comment already holds and
    // removes none), so nothing more is sent
    // (`post_corrections_party_references_test.go`'s
    // TestACommentEditThatRemovesAPartyReferenceNamesNobodyAndDropsTheRecordEdge).
    await edit("Nobody is named here, after all.");
    await expect
      .poll(() => listComments(issue.key))
      .toMatchObject([
        {
          body: "Nobody is named here, after all.",
          deliveries: [
            { attempt: 1, state: "sent", target: `session:${plannerSession.session_id}` },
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

    // Named twice is one party: the comment is taken and the session hears it once.
    await field.fill(`${plannerMention} and ${plannerMention} again.`);
    expect((await send(page, issue.key)).status()).toBe(201);
    await expect
      .poll(() => getSentMessages())
      .toMatchObject([{ target_session: plannerSession.session_id }]);

    // Eleven delivering parties is one over the cap, refused with the code and the reason the
    // mentions array has always been refused with.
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
    // The refusal hands the draft back and keeps it, with Retry beside it; the next send is
    // simply the next draft, as a reader writing on would make it.

    // A person is a party nothing is delivered to, so a body naming one and a mode typed in
    // front of it is written and reaches nobody - never refused for naming no recipient.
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

    // A fenced code block shows an address as characters: the draft quotes how a mention is
    // written rather than making one. Nobody was picked, the reader of the record is shown a
    // code block rather than a party, and so the comment names nobody, records no delivery and
    // sends no frame - `c-mention-is-a-reference`'s own negative control.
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

    // A code span is the fence's inline twin: the address is shown as characters inside one
    // sentence. The browser reads the draft as the server reads the body, so the box lists no
    // party before the send and the record holds none after it.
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

    // The third code context: four spaces after a blank line, which is a code block as much as
    // a fence is and is drawn as one. The four spaces an ordinary nested bullet carries are no
    // such block, which `packages/contracts`'s shared table holds both readers to.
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

    // The boundary the two rows above stand on: one draft naming the same party twice, once as
    // a mention and once as the characters of a fenced block. Code hides the party written in
    // it and nothing else, so the party is listed once, delivered to once, and sent one frame.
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
