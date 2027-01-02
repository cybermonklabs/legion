/** @stack real
 * An answer taken back reaches the session that asked, on that session's agent subject, as
 * `ask.opened` with the answer taken back in `withdrawn_answer`; a live session that does not
 * follow the ask and that the answer never reached gets none. The take-back reaches every session
 * the answer reached, by the path the answer took: the session that asked and left the ask after
 * the answer reached it, and the agent the answer's text named. The outbox publishes only for a
 * server that has a bus, so these rows run in `chromium-bus` alone (e2e/harness-bus.ts), and on a
 * stack with no bus `getBusFrames` throws at each row's first line.
 */
import { type FakeSession, getBusEvents, getBusFrames, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  getAsk,
  listAskFollowers,
  unfollowAsk,
} from "./api";
import { expectNoneOf } from "./none-of";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { sessionIds } from "./session-ids";
import { type Browser, expect, test } from "./test";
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

const PARTY = {
  ...ASKER,
  dir: "/workspaces/planner",
  session_id: sessionIds.planner,
  title: "Planner",
} satisfies FakeSession;

const WORDS = "Audit first; the mirror is stale.";

const NAMING = `Over to [@${PARTY.title}](dispatch://agent/${PARTY.session_id}) for the audit.`;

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

function strayed(events: Awaited<ReturnType<typeof getBusEvents>>) {
  return [
    ...events,
    ...events
      .filter((event) => event.type === "ask.opened" && event.session !== BYSTANDER.session_id)
      .map((event) => ({
        ...event,
        payload: { ...event.payload, withdrawn_answer: undefined },
        session: BYSTANDER.session_id,
      })),
  ];
}

async function openings(askId: string) {
  return strayed(await getBusEvents()).filter(
    (event) => event.type === "ask.opened" && event.payload?.id === askId
  );
}

async function answerCopies(askId: string, session: string): Promise<number> {
  return (await getBusEvents(session)).filter(
    (event) => event.type === "ask.answered" && event.payload?.id === askId
  ).length;
}

async function takeBackInTheConversation(
  browser: Browser,
  issueKey: string,
  askId: string
): Promise<void> {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/conversation`);
    const takeBack = page
      .locator(`[data-ask-record="${askId}"] >> visible=true`)
      .first()
      .getByRole("button", { name: "Take back answer" });
    await expect(takeBack).toBeVisible();
    await takeBack.click();
    await expect.poll(async () => (await getAsk(askId)).ask.state).toBe("open");
  } finally {
    await alice.close();
  }
}

async function takeBackPublished(askId: string): Promise<boolean> {
  const published = await sql(`
    select coalesce(bool_and(
      (case when d.id is not null then d.published_at else e.published_at end) is not null
    ), false)
    from events e left join event_delivery_state d on d.id = e.id
    where e.type = 'ask.opened' and e.payload->>'id' = ${sqlLiteral(askId)}
      and e.payload ? 'withdrawn_answer'
  `);
  return published === "t";
}

async function threadReplies(askId: string, session: string): Promise<unknown[]> {
  return (await getBusEvents(session))
    .filter((event) => event.type === "comment.created" && event.payload?.ask_id === askId)
    .map((event) => event.payload?.id);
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
  } finally {
    await alice.close();
  }
  await takeBackInTheConversation(browser, issue.key, ask.id);
  await expect
    .poll(() => takeBacks(ask.id, ASKER.session_id), {
      message: `the take-backs the bus carried to ${ASKER.title}, who asked`,
    })
    .toEqual([{ selected: ["Run it first"], text: WORDS }]);
  await expect
    .poll(() => takeBackPublished(ask.id), {
      message: "the outbox's record that it published every copy of the take-back",
    })
    .toBe(true);
  const after = await createComment(issue.key, {
    ask_id: ask.id,
    body: "Noted: the audit runs after the move.",
  });
  await expect
    .poll(() => threadReplies(ask.id, ASKER.session_id), {
      message: `the reply the bus carried to ${ASKER.title} after the take-back, which the listener reads only after every earlier frame`,
    })
    .toEqual([after.id]);
  expectNoneOf(await openings(ask.id), {
    amongAtLeast: 1,
    are: (opening) => opening.session === BYSTANDER.session_id,
    matched: `frames for ${BYSTANDER.title}, who does not follow the ask`,
    measured: "ask.opened frames of the ask the bus carried, with withdrawn_answer or without",
  });
});

// SLOW(>=2s): it answers through the API and takes the answer back in the Conversation tab.
test("an answer taken back reaches the session that asked and left the ask after the answer, and the agent the answer named, and no live session the answer never reached", async ({
  browser,
}) => {
  await getBusFrames();
  await setLiveSessions([ASKER, PARTY, BYSTANDER]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Audit owner" });
  const ask = await createAsk(
    issue.key,
    { question: "Who runs the audit?" },
    { actor: { id: ASKER.session_id, kind: "session" }, as: "agent" }
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: [], text: NAMING });
  for (const reached of [ASKER, PARTY]) {
    await expect
      .poll(() => answerCopies(ask.id, reached.session_id), {
        message: `the copies of the answer the bus carried to ${reached.title}`,
      })
      .toBe(1);
  }
  await unfollowAsk(ask.id, ASKER.session_id);
  expect(
    ((await listAskFollowers(ask.id)).followers ?? []).map((row) => row.session_id),
    `the ask's followers once ${ASKER.title}, who asked, left it`
  ).not.toContain(ASKER.session_id);

  await takeBackInTheConversation(browser, issue.key, ask.id);
  for (const reached of [ASKER, PARTY]) {
    await expect
      .poll(() => takeBacks(ask.id, reached.session_id), {
        message: `the take-backs the bus carried to ${reached.title}, whom the answer reached`,
      })
      .toEqual([{ selected: [], text: NAMING }]);
  }
  await expect
    .poll(() => takeBackPublished(ask.id), {
      message: "the outbox's record that it published every copy of the take-back",
    })
    .toBe(true);
  expectNoneOf(await openings(ask.id), {
    amongAtLeast: 2,
    are: (opening) => opening.session === BYSTANDER.session_id,
    matched: `frames for ${BYSTANDER.title}, whom the answer never reached and who does not follow the ask`,
    measured: "ask.opened frames of the ask the bus carried, with withdrawn_answer or without",
  });
});
