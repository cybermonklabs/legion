/** @stack real
 * Every row here reads what Dispatch's outbox published on each session's agent subject, which
 * the fake Envoy listener reads off its stack's own JetStream server (`GET /__fixture/bus-frames`),
 * and the outbox runs only for a server that has that bus; so these rows run in `chromium-bus`
 * alone, whose stack starts one (e2e/harness-bus.ts), and a recording of the API could hold
 * none of what they read.
 *
 * What they hold: a person's answer to an ask goes to each agent its text names, as well as to
 * whoever asked (the answer route records the parties on `ask.answered` as `named_targets`, the
 * same write records each named session as a recipient, and the outbox sends the event on that
 * session's own subject); an agent the answer named that replies in the ask's thread follows the
 * ask from then on, and gets the next reply there (the reply's write records the ask's followers
 * as recipients); and the ask card's box of the writing
 * list, whose answer is held to the copy its party gets on the bus, run with the driver
 * `e2e/writing-surfaces.e2e.ts` runs every other box with (`BUS_BOXES`, e2e/writing-boxes.ts).
 *
 * A stack with no bus answers the read of the frames 409, and `getBusFrames` throws on it, so a
 * row here on such a stack fails, at its first line, and never passes by reading no frame.
 */
import { type FakeSession, getBusEvents, getBusFrames, setLiveSessions } from "./agents";
import { createAsk, createComment, createIssue, createProject, listSessionAnswers } from "./api";
import { askCard } from "./inbox-pane";
import { watchWrites } from "./keyed-writes";
import { expectNoneOf } from "./none-of";
import { pickReference } from "./ref-picker";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";
import { BUS_BOXES } from "./writing-boxes";
import { driveWritingBox } from "./writing-drivers";

const PICKED = {
  capabilities: ["steer"],
  dir: "/workspaces/planner",
  machine_id: "e2e",
  roles: [],
  session_id: sessionIds.planner,
  title: "Planner",
} satisfies FakeSession;

const ASKER = {
  ...PICKED,
  dir: "/workspaces/reviewer",
  session_id: sessionIds.reviewer,
  title: "Reviewer",
} satisfies FakeSession;

const BYSTANDER = {
  ...PICKED,
  dir: "/workspaces/observer",
  session_id: sessionIds.observer,
  title: "Observer",
} satisfies FakeSession;

const PICKED_MENTION = `[@${PICKED.title}](dispatch://agent/${PICKED.session_id})`;

const ANSWER = `Over to ${PICKED_MENTION} for the rollout.`;

async function seedAsk() {
  await setLiveSessions([PICKED, ASKER, BYSTANDER]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Rollout plan" });
  const ask = await createAsk(
    issue.key,
    { question: "Who takes the rollout?" },
    { actor: { id: ASKER.session_id, kind: "session" }, as: "agent" }
  );
  return { ask, issue };
}

async function answerCopies(askId: string, session?: string) {
  return (await getBusEvents(session))
    .filter((event) => event.type === "ask.answered" && event.payload?.id === askId)
    .map((event) => {
      const text = (event.payload?.answer as { text?: unknown } | null | undefined)?.text;
      return {
        holdsReference:
          typeof text === "string" && text.includes(`dispatch://agent/${PICKED.session_id}`),
        sameEvent: event.envelopeEventId === `dispatch-${String(event.id)}`,
        session: event.session,
        targets: event.payload?.named_targets ?? [],
      };
    });
}

async function threadReplies(askId: string, session: string): Promise<unknown[]> {
  return (await getBusEvents(session))
    .filter((event) => event.type === "comment.created" && event.payload?.ask_id === askId)
    .map((event) => event.payload?.id);
}

async function recordedFor(session: string, kind: "answer" | "comment", id: string) {
  return ((await listSessionAnswers(session)).items ?? []).some(
    (item) => item.kind === kind && item.id === id
  );
}

async function answerNamingThePickedAgent(page: Page, askId: string): Promise<void> {
  const answers = watchWrites(page, "POST", `/api/v1/asks/${askId}/answer`);
  await page.goto("/");
  const card = await askCard(page, askId);
  const field = card.getByLabel("Your answer");
  await pickReference(field, "Over to @", /^Planner\b/);
  await expect(field).toHaveValue(`Over to ${PICKED_MENTION}`);
  await field.press("End");
  await field.pressSequentially(" for the rollout.");
  await expect(field).toHaveValue(ANSWER);
  await card.getByRole("button", { exact: true, name: "Answer" }).click();
  await expect
    .poll(() => answers.map((write) => write.input))
    .toEqual([{ expected_edited_at: null, selected: [], text: ANSWER }]);

  const one = [
    {
      holdsReference: true,
      sameEvent: true,
      session: PICKED.session_id,
      targets: [`session:${PICKED.session_id}`],
    },
  ];
  const message = `the copies of the answer to ${askId} the bus carried to ${PICKED.title}`;
  await expect.poll(() => answerCopies(askId, PICKED.session_id), { message }).toEqual(one);
  await expect
    .poll(() => recordedFor(PICKED.session_id, "answer", askId), {
      message: `the outbox's record of the answer's copy for ${PICKED.title}`,
    })
    .toBe(true);
  expect(
    await answerCopies(askId, PICKED.session_id),
    `${message}, read again once the outbox recorded it`
  ).toEqual(one);
}

// SLOW(>=2s): it seeds an issue, three live sessions and an ask, answers in the Inbox through the
test("an Inbox answer that picks an agent in the answer box reaches that agent's session once, and no live session that it does not name and that does not follow the ask", async ({
  browser,
}) => {
  await getBusFrames();
  const { ask } = await seedAsk();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await answerNamingThePickedAgent(page, ask.id);
  } finally {
    await alice.close();
  }
  await expect
    .poll(async () => (await answerCopies(ask.id, ASKER.session_id)).length, {
      message: `the copies of the answer the bus carried to ${ASKER.title}, who asked`,
    })
    .toBe(1);
  expectNoneOf(await answerCopies(ask.id), {
    amongAtLeast: 2,
    are: (copy) => copy.session === BYSTANDER.session_id,
    matched: `copies for ${BYSTANDER.title}, whom the answer names nowhere and who does not follow the ask`,
    measured: "copies of the answer the bus carried",
  });
});

// SLOW(>=2s): it answers through the Inbox as the row above does, then writes two replies in the
test("an agent an answer named replies in the ask's thread and gets the next reply", async ({
  browser,
}) => {
  await getBusFrames();
  const { ask, issue } = await seedAsk();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await answerNamingThePickedAgent(page, ask.id);
  } finally {
    await alice.close();
  }
  await createComment(
    issue.key,
    { ask_id: ask.id, body: "I take the rollout from Monday." },
    { actor: { id: PICKED.session_id, kind: "session" }, as: "agent" }
  );
  const next = await createComment(issue.key, {
    ask_id: ask.id,
    body: "Thanks: start with the canary.",
  });
  const message = `the replies in the ask's thread the bus carried to ${PICKED.title}`;
  await expect.poll(() => threadReplies(ask.id, PICKED.session_id), { message }).toEqual([next.id]);
  await expect
    .poll(() => recordedFor(PICKED.session_id, "comment", next.id), {
      message: `the outbox's record of the reply's copy for ${PICKED.title}`,
    })
    .toBe(true);
  expect(
    await threadReplies(ask.id, PICKED.session_id),
    `${message}, read again once the outbox recorded it`
  ).toEqual([next.id]);
});

for (const box of BUS_BOXES) {
  // SLOW(>=2s): each row seeds the writing list's world, walks the box's three doors, sends its
  test(`${box}: three doors over the same rows, the same words and a pick at the caret`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await getBusFrames();
    await driveWritingBox(browser, box, { askedBy: ASKER.session_id });
  });
}
