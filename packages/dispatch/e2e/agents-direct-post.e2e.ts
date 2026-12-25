/**
 * A person's Send from the Agents page is a direct post to the session they chose (c-direct-post's
 * browser step). The shard rows run on a stack whose sessions are the fake Envoy's: Send stores one
 * comment whose `direct_session_id` is the chosen session, the session's conversation shows it at
 * once and after a reload, and a reply written under that session's credential shows beneath it.
 *
 * The stack row runs only as the child of packages/envoy-client's release-one-stack/browser.live.test.ts,
 * which sets DISPATCH_E2E_RELEASE_ONE_STACK=1, points the run at its own Dispatch with a real
 * listener and real sessions, and names in DISPATCH_E2E_RELEASE_ONE_SESSION the Oh My Pi session
 * the Send goes to. Its database holds the live stack's sessions, tokens and events, so the row
 * resets nothing; the session answers for itself, so the row writes no reply, and shows the
 * session's own answer beneath the post. The live test reads the run's report for exactly this
 * row, by this title, passed.
 *
 * @stack real the server stores the Send as a post of the chosen session's direct conversation and
 * threads the session's reply beneath it, and the page reads both back after a reload
 */
import { randomUUID } from "node:crypto";
import { sessionLabel } from "@legion/contracts";
import { agentRow, listedSession, openAgents, setLiveSessions } from "./agents";
import { listAgentComments, listAgents, replyToDirectPost } from "./api";
import { expect, type Locator, type Page, test } from "./test";

const STACK_ROW = "c-direct-post: a person's Send from the Agents page reaches the stack's session";

const stackRun = process.env.DISPATCH_E2E_RELEASE_ONE_STACK === "1";

/** The body the stack row sends, which the live test finds the stored post by. */
const STACK_BODY = "Which release branch ships tonight?";

/** Opens `session`'s row on the Agents page by the label its button carries (`title`, or the short
 *  session id the page shows for a session with no title), and answers the row and its comment box. */
async function openConversation(
  page: Page,
  session: string,
  title: string
): Promise<{ readonly card: Locator; readonly field: Locator }> {
  await test.step("the Agents page", () => openAgents(page));
  const card = agentRow(page, session);
  // Dispatch's copy of the listener's list is up to 5 s old.
  await test.step("the session's row", () => expect(card).toBeVisible({ timeout: 30_000 }));
  const field = card.getByRole("textbox", { name: "Comment" });
  await test.step("the session's comment box", async () => {
    await card.getByRole("button", { exact: true, name: sessionLabel(session, title) }).click();
    await expect(field).toBeVisible();
  });
  return { card, field };
}

/** Sends `body` from the open comment box with the keyboard, and answers the post Dispatch
 *  stored for it. */
async function send(
  page: Page,
  session: string,
  field: Locator,
  body: string
): Promise<{ readonly id: string; readonly direct_session_id: string | null }> {
  await field.fill(body);
  const stored = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/agents/${session}/comments` &&
      response.ok()
  );
  await field.press("Control+Enter");
  return (await stored).json();
}

/** The root posts of `session`'s conversations that hold `body`. */
async function rootsHolding(session: string, body: string) {
  return (await listAgentComments(session)).filter((post) => post.body === body);
}

// SLOW(>=2s): the Agents page is opened twice, around a reload, and the session's reply is waited for.
test("Send from the Agents page stores one direct post to the chosen session, shown at once, after a reload and with the session's reply", async ({
  page,
}) => {
  test.skip(stackRun, "the release-one stack runs its own row against a live session");
  const chosen = {
    ...listedSession(randomUUID(), "Kestrel"),
    capabilities: ["aside", "btw", "steer"],
  };
  const other = {
    ...listedSession(randomUUID(), "Osprey"),
    capabilities: ["aside", "btw", "steer"],
  };
  await setLiveSessions([chosen, other]);
  const body = "Is the staging deploy finished?";

  const { card, field } = await openConversation(page, chosen.session_id, chosen.title);
  const post = await send(page, chosen.session_id, field, body);

  expect(post.direct_session_id).toBe(chosen.session_id);
  const roots = await rootsHolding(chosen.session_id, body);
  expect(roots.map((root) => [root.id, root.direct_session_id, root.issue_key])).toEqual([
    [post.id, chosen.session_id, null],
  ]);
  expect(await rootsHolding(other.session_id, body)).toEqual([]);
  await expect(card.getByText(body, { exact: true })).toBeVisible();

  await page.reload();
  const reopened = await openConversation(page, chosen.session_id, chosen.title);
  await expect(reopened.card.getByText(body, { exact: true })).toBeVisible();

  const reply = "Finished at noon.";
  await replyToDirectPost(
    post.id,
    { attempt: 1, body: reply },
    { id: chosen.session_id, kind: "session" }
  );
  await expect(reopened.card.getByText(reply, { exact: true })).toBeVisible();
});

test.describe("on the release-one stack", () => {
  test.use({
    // Playwright refuses a first argument that is not a destructuring pattern.
    // biome-ignore lint/correctness/noEmptyPattern: the override takes no fixture.
    freshDatabase: async ({}, use) => {
      await use(undefined);
    },
  });

  // SLOW(>=2s): the post waits for a live session's take and its answer through a real model turn.
  test(STACK_ROW, async ({ page }) => {
    test.skip(
      !stackRun,
      "only release-one-stack/browser.live.test.ts runs this row, on its own stack"
    );
    // The live test's deadline ends this row before Playwright's global timeout ends the run, so
    // the report names the step the row was in and the page it showed.
    const deadline = Number(process.env.DISPATCH_E2E_RELEASE_ONE_DEADLINE_MS);
    test.setTimeout(Number.isFinite(deadline) ? Math.max(1_000, deadline - Date.now()) : 180_000);
    const session = process.env.DISPATCH_E2E_RELEASE_ONE_SESSION;
    if (session === undefined || session === "") {
      throw new Error(
        "the stack row needs DISPATCH_E2E_RELEASE_ONE_SESSION, the session it sends to"
      );
    }
    // Each step is named so the run's report gives its time: the live test logs them.
    const listed = await test.step("the session in the agents list", async () =>
      (await listAgents()).find((agent) => agent.session_id === session));
    if (listed === undefined) throw new Error(`the stack lists no live session ${session}`);

    const { card, field } = await test.step("the session's conversation opened", () =>
      openConversation(page, session, listed.title));
    const post = await test.step("the Send stored", () => send(page, session, field, STACK_BODY));

    expect(post.direct_session_id).toBe(session);
    expect((await rootsHolding(session, STACK_BODY)).map((root) => root.id)).toEqual([post.id]);
    await expect(card.getByText(STACK_BODY, { exact: true })).toBeVisible();

    const reopened = await test.step("the conversation after a reload", async () => {
      await page.reload();
      const again = await openConversation(page, session, listed.title);
      await expect(again.card.getByText(STACK_BODY, { exact: true })).toBeVisible();
      return again;
    });

    let answer: string | undefined;
    await test.step("the session's answer", async () => {
      await expect
        .poll(
          async () => {
            const [root] = (await listAgentComments(session)).filter((each) => each.id === post.id);
            answer = root?.replies?.find((reply) => reply.author.id === session)?.body;
            return answer;
          },
          { message: `the session's answer to ${post.id}`, timeout: 120_000 }
        )
        .toBeTruthy();
      await expect(reopened.card.getByText(answer ?? "", { exact: true })).toBeVisible();
    });
  });
});
