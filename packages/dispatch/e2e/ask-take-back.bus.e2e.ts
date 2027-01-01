/** @stack real
 * An answer taken back reaches the session that asked, on that session's agent subject, as
 * `ask.opened` with the answer taken back in `withdrawn_answer`; a live session that does not
 * follow the ask gets none. The outbox publishes only for a server that has a bus, so this row
 * runs in `chromium-bus` alone (e2e/harness-bus.ts), and on a stack with no bus `getBusFrames`
 * throws at the row's first line.
 */
import { type FakeSession, getBusEvents, getBusFrames, setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, getAsk } from "./api";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";
import { asUser } from "./users";

const ASKER = {
  capabilities: ["steer"],
  dir: "/workspaces/reviewer",
  machine_id: "e2e",
  roles: [],
  session_id: sessionIds.reviewer,
  title: "Reviewer",
} satisfies FakeSession;

const BYSTANDER = {
  ...ASKER,
  dir: "/workspaces/observer",
  session_id: sessionIds.observer,
  title: "Observer",
} satisfies FakeSession;

const WORDS = "Audit first; the mirror is stale.";

async function takeBacks(askId: string, session: string) {
  return (await getBusEvents(session))
    .filter((event) => event.type === "ask.opened" && event.payload?.id === askId)
    .flatMap((event) => {
      const withdrawn = event.payload?.withdrawn_answer as
        | { selected?: unknown; text?: unknown }
        | undefined;
      return withdrawn === undefined
        ? []
        : [{ selected: withdrawn.selected, text: withdrawn.text }];
    });
}

// SLOW(>=2s): it answers an ask in the Inbox and takes the answer back in the Conversation tab.
test("an answer taken back reaches the session that asked as the ask opened again with that answer, and no live session that does not follow the ask", async ({
  browser,
}) => {
  await getBusFrames();
  await setLiveSessions([ASKER, BYSTANDER]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Flip audit" });
  const ask = await createAsk(
    issue.key,
    {
      options: [
        { description: "Audit before the move.", label: "Run it first" },
        { description: "Audit after the move.", label: "Move first" },
      ],
      question: "Run the audit before the flip?",
    },
    { actor: { id: ASKER.session_id, kind: "session" }, as: "agent" }
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/?item=${ask.id}`);
    const card = page.locator(`[data-ask-card="${ask.id}"] >> visible=true`).first();
    await card.getByRole("radio", { name: /^Run it first/ }).check();
    await card.locator("[data-ask-answer]").fill(WORDS);
    await card.locator("[data-ask-action]").click();
    await expect.poll(async () => (await getAsk(ask.id)).ask.state).toBe("answered");

    await page.goto(`/issues/${issue.key}/conversation`);
    const takeBack = page
      .locator(`[data-ask-record="${ask.id}"] >> visible=true`)
      .first()
      .getByRole("button", { name: "Take back answer" });
    await expect(takeBack).toBeVisible();
    await takeBack.click();
    await expect.poll(async () => (await getAsk(ask.id)).ask.state).toBe("open");
  } finally {
    await alice.close();
  }
  await expect
    .poll(() => takeBacks(ask.id, ASKER.session_id), {
      message: `the take-backs the bus carried to ${ASKER.title}, who asked`,
    })
    .toEqual([{ selected: ["Run it first"], text: WORDS }]);
  expect(
    await takeBacks(ask.id, BYSTANDER.session_id),
    `the take-backs the bus carried to ${BYSTANDER.title}, who does not follow the ask`
  ).toEqual([]);
});
