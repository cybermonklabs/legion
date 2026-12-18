/** @stack real The server rewrites in the background through the stand-in and the page follows its quiet
 *  events over the live socket; the edit, its event, the read's rewrite and the refused answer
 *  are the server's. */

import { setLiveSessions, setSessionState } from "./agents";
import {
  editAsk,
  getArtifactText,
  getIssueEvents,
  replyToMessageDelivery,
  requestApproval,
} from "./api";
import {
  askNow,
  asTester,
  badgeOf,
  callsOf,
  editsOf,
  FIRST_LINE,
  fixtureQuestion,
  framesTo,
  type Hand,
  instructed,
  keptRewrite,
  MARKUP_OPTION_LINE,
  OPTIONS,
  openSurface,
  PICTURE_LINE,
  QUESTION,
  REF_LINE,
  REWRITE_PROMPT,
  REWRITTEN,
  RUN_LINK,
  rewriteEditOf,
  rewriteRule,
  rewriteText,
  type Seeded,
  SURFACES,
  type Surface,
  seedProject,
  seedSurface,
  TESTER,
  tester,
  withKept,
} from "./ask-card";
import type { FakeModelRule } from "./fake-model";
import { modelRequests, setModelRules } from "./fake-model-helpers";
import { drawer, peekTrigger } from "./inbox-drawer";
import { inboxPane, inboxRow } from "./inbox-pane";
import { isPhone } from "./reading-pane";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * Rewrite (check 372934ca): Rewrite on each of its six surfaces. The Rewrite route answers at
 * once and the card shows the
 * badge Rewriting… while the rewrite runs, then the new wording in place under the badge
 * Rewritten and no other text about the rewrite; the badge and `w` show the original wording in
 * place under the badge Original, and again the rewrite; a decision block shows the original
 * question and options in its card while the document keeps the rewrite; a rewrite that fails or
 * is not applied shows Rewrite failed with its reason as the badge's tooltip alone, and the badge
 * or `r` tries again; the stored ask.edited says who asked, why and whether the asking agent's
 * answer was read; the ask's read carries the rewrite's state, whose it is and the original in
 * each state; and an answer to the old wording is refused while the card says that the question
 * changed.
 *
 * The stand-in model (`e2e/fake-model.ts`) writes every rewrite, scripted per row. The tester's
 * session is in the fake Envoy only in the rows that read its side question or that list it
 * unresponsive: anywhere else the listener knows no such session, so a rewrite reads Dispatch's
 * record alone and waits for nobody.
 *
 * At the commit before the change this file fails: `r` does nothing and the card has no Rewrite.
 */

/** Words that would say something of the rewrite besides its badge: who asked, what it read,
 *  why. The card says none of them. */
const REWRITE_TALK = /rewrote|rewritten at|at your request|record alone|agent's answer|Escape/i;

/** The first option's description as the record holds it, and as the surface rows' rewrite
 *  words it: a rewrite may change an option's description, never its label. */
const ORIGINAL_DESCRIPTION = OPTIONS[0]?.description ?? "";
const REWRITTEN_DESCRIPTION = "Audit the ledger before it moves.";

/** The rewrite of the surface rows: the question rewritten, and the first option's
 *  description. */
function describedRewrite(askId: string): Promise<string> {
  return keptRewrite(
    askId,
    (question) => question.replace(QUESTION, REWRITTEN),
    (option) => (option.label === OPTIONS[0]?.label ? REWRITTEN_DESCRIPTION : undefined)
  );
}

/** Presses `r` on the card in hand and waits for the route's answer, which comes while the
 *  stand-in still holds the rewrite. */
async function pressRewrite(page: Page, hand: Hand, askId: string): Promise<void> {
  await hand.grab();
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/asks/${askId}/rewrites`
  );
  await page.keyboard.press("r");
  const response = await answered;
  expect(response.status()).toBe(202);
  const answer: unknown = await response.json();
  expect(answer).toMatchObject({ rewrite: { state: "rewriting" } });
}

/** Rewrite on one surface: Rewrite offered with its key, `r` answered at
 *  once with the badge Rewriting…, the new wording in place under Rewritten, the original - its
 *  question and its options - one key and one press away, the read carrying the rewrite and its
 *  original in each state, and the quiet event holding who asked and why. */
async function rewriteOn(page: Page, surface: Surface): Promise<void> {
  await seedProject();
  const seeded = await seedSurface(surface);
  const before = await askNow(seeded.askId);
  const original = before.question;
  await setModelRules([rewriteRule(await describedRewrite(seeded.askId), { delayMs: 1_500 })]);
  const hand = await openSurface(page, surface, seeded);
  await expect(hand.question).toContainText(QUESTION);
  // The options as the surface draws them: the card's own, in a decision block too.
  const options = hand.card.locator("fieldset");
  await expect(options).toContainText(ORIGINAL_DESCRIPTION);

  // The menu offers Rewrite, under its key, and no badge stands before a rewrite.
  await hand.grab();
  await hand.card.locator("[data-ask-menu-button]").click();
  const item = page.locator('[data-ask-menu] [data-ask-menu-item="rewrite"]');
  await expect(item).toContainText("Rewrite");
  await expect(item.locator("kbd")).toHaveText("r");
  await page.keyboard.press("Escape");
  await expect(page.locator("[data-ask-menu]")).toHaveCount(0);
  await expect(badgeOf(hand.frame)).toHaveCount(0);
  expect(before.rewrite).toBeUndefined();

  await pressRewrite(page, hand, seeded.askId);
  const badge = badgeOf(hand.frame);
  await expect(badge).toHaveText("Rewriting…");
  // The read carries the run while it runs: the person's, with the wording it read.
  expect((await askNow(seeded.askId)).rewrite).toMatchObject({
    by: "person",
    original: { body: original },
    state: "rewriting",
  });
  await expect(badge).toHaveText("Rewritten", { timeout: 20_000 });
  await expect(hand.question).toContainText(REWRITTEN);
  await expect(hand.question).not.toContainText(QUESTION);
  await expect(options).toContainText(REWRITTEN_DESCRIPTION);
  await expect(hand.frame).not.toContainText(REWRITE_TALK);

  // `w` shows the original in place, under Original, and again the rewrite; so does the badge.
  await hand.grab();
  await page.keyboard.press("w");
  await expect(badge).toHaveText("Original");
  await expect(options).toContainText(ORIGINAL_DESCRIPTION);
  await expect(options).not.toContainText(REWRITTEN_DESCRIPTION);
  if (surface === "decision block") {
    // The block's card holds the agent's question and options; the document's own text stays
    // the rewrite.
    await expect(hand.frame).toHaveAttribute("data-ask-original", "");
    await expect(hand.card.locator("[data-ask-question]")).toContainText(QUESTION);
    await expect(hand.question).toBeHidden();
    const markdown = (await getArtifactText(seeded.artifactId)).markdown;
    expect(markdown).toContain(REWRITTEN);
    expect(markdown).toContain(`- ${OPTIONS[0]?.label}: ${REWRITTEN_DESCRIPTION}`);
    expect(markdown).not.toContain(QUESTION);
  } else {
    await expect(hand.question).toContainText(QUESTION);
  }
  await hand.grab();
  await page.keyboard.press("w");
  await expect(badge).toHaveText("Rewritten");
  await expect(hand.question).toContainText(REWRITTEN);
  await expect(options).toContainText(REWRITTEN_DESCRIPTION);
  await badge.click();
  await expect(badge).toHaveText("Original");
  await badge.click();
  await expect(badge).toHaveText("Rewritten");

  // The read carries the rewrite, the person's, with the wording it replaced.
  const rewrite = (await askNow(seeded.askId)).rewrite;
  expect(rewrite).toMatchObject({
    by: "person",
    original: { body: original },
    state: "rewritten",
  });
  expect(rewrite?.original.options?.map((option) => option.label)).toEqual(
    OPTIONS.map((option) => option.label)
  );
  // The stored ask.edited is Dispatch's own and quiet, names alice as who asked and her Rewrite
  // as why, which a person's Rewrite gives no words for, and says the asking agent's answer was
  // not read: no session took a side question.
  const edited = rewriteEditOf(await getIssueEvents(seeded.issueKey), seeded.askId);
  expect(edited?.actor.kind).toBe("system");
  expect(edited?.notify).toBe(false);
  expect(edited?.payload.quiet).toBe(true);
  expect(edited?.payload.previous?.question).toBe(original);
  expect(edited?.payload.rewrite).toEqual({
    agent_answer: false,
    asked_by: expect.objectContaining({ id: "alice", kind: "user" }),
    by: "person",
    reason: "",
  });
}

for (const surface of SURFACES) {
  // SLOW(>=2s): a seed, a page, and a rewrite the stand-in holds for 1.5 s so the badge and the
  // read can be read while it runs.
  test(`Rewrite on the ${surface} rewrites the question in place under its badge, the original a key away`, async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice");
    try {
      await rewriteOn(await alice.newPage(), surface);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): a decision block's rewrite writes a new version of its document through the room.
test("a decision block's rewrite is a new version that keeps its option line holding markup", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("decision block");
  const before = await getArtifactText(seeded.artifactId);
  expect(before.markdown).toContain(MARKUP_OPTION_LINE);
  const optionIds = ((await askNow(seeded.askId)).options ?? []).map((option) => option.id ?? "");
  await setModelRules([rewriteRule(await keptRewrite(seeded.askId))]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "decision block", seeded);
    await pressRewrite(page, hand, seeded.askId);
    await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });
    await expect
      .poll(async () => {
        const after = await getArtifactText(seeded.artifactId);
        return (after.version ?? 0) > (before.version ?? 0) && after.markdown.includes(REWRITTEN);
      })
      .toBe(true);
    const after = await getArtifactText(seeded.artifactId);
    expect(after.markdown).toContain(MARKUP_OPTION_LINE);
    for (const kept of [FIRST_LINE, REF_LINE, PICTURE_LINE, RUN_LINK]) {
      expect(after.markdown).toContain(kept);
    }
    // Each option keeps the id it had.
    expect(((await askNow(seeded.askId)).options ?? []).map((option) => option.id ?? "")).toEqual(
      optionIds
    );
  } finally {
    await alice.close();
  }
});

/** One break of what a rewrite keeps: how the stand-in breaks the question, and the reason the
 *  badge's tooltip then gives. */
interface Break {
  readonly name: string;
  readonly reason: string;
  readonly reply: (
    question: string,
    options: readonly { label: string; id?: string; description?: string }[]
  ) => string;
}

const BREAKS: readonly Break[] = [
  {
    name: "first line",
    reason: "the rewrite changes the first line",
    reply: (question, options) =>
      rewriteText(
        question.replace(FIRST_LINE, "A finding from the tester").replace(QUESTION, REWRITTEN),
        options
      ),
  },
  {
    name: "Ref line",
    reason: "the rewrite drops or changes the line",
    reply: (question, options) =>
      rewriteText(question.replace(`\n${REF_LINE}`, "").replace(QUESTION, REWRITTEN), options),
  },
  {
    name: "picture line",
    reason: "the rewrite drops or changes the picture line",
    reply: (question, options) =>
      rewriteText(
        question
          .replace(PICTURE_LINE, "The chart shows the flip rate.")
          .replace(QUESTION, REWRITTEN),
        options
      ),
  },
  {
    name: "link",
    reason: "the rewrite drops the link",
    reply: (question, options) =>
      rewriteText(
        question.replace(` ${RUN_LINK}`, " the run").replace(QUESTION, REWRITTEN),
        options
      ),
  },
  {
    name: "label",
    reason: "has the label",
    reply: (question, options) =>
      rewriteText(question.replace(QUESTION, REWRITTEN), [
        options[0],
        { ...options[1], label: "Move it first" },
      ]),
  },
  {
    name: "count",
    reason: "the rewrite has 1 option",
    reply: (question, options) => rewriteText(question.replace(QUESTION, REWRITTEN), [options[0]]),
  },
  {
    name: "order",
    reason: "the rewrite puts the options in the order",
    reply: (question, options) =>
      rewriteText(question.replace(QUESTION, REWRITTEN), [options[1], options[0]]),
  },
  {
    name: "choice",
    reason: "multiple-choice",
    reply: (question, options) => rewriteText(question.replace(QUESTION, REWRITTEN), options, true),
  },
];

// SLOW(>=2s): eight rewrites the stand-in breaks, each read back on its own card, then two tries
// again.
test("a rewrite that breaks what a rewrite keeps leaves the ask as it was and says why in its badge's tooltip alone", async ({
  browser,
}) => {
  await seedProject();
  const seeds = [];
  for (const broken of BREAKS) {
    // Each break on an issue of its own, its marker in the question, so the stand-in tells the
    // rewrites apart by the record each request reads.
    const question = `${QUESTION} (${broken.name} case)`;
    const seeded = await seedSurface("reading pane", {
      question,
      title: `Flip audit ${broken.name}`,
    });
    const ask = await askNow(seeded.askId);
    seeds.push({ ask, broken, question, seeded });
  }
  await setModelRules(
    seeds.map(({ ask, broken, question }) =>
      rewriteRule(broken.reply(ask.question, ask.options ?? []), { contains: question })
    )
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const { broken, question, seeded } of seeds) {
      const hand = await openSurface(page, "reading pane", seeded);
      await pressRewrite(page, hand, seeded.askId);
      const badge = badgeOf(hand.frame);
      await expect(badge, broken.name).toHaveText("Rewrite failed", { timeout: 20_000 });
      await expect(badge, broken.name).toHaveAttribute(
        "title",
        new RegExp(escapeRegExp(broken.reason))
      );
      await expect(hand.frame, broken.name).not.toContainText(broken.reason);
      await expect(hand.question, broken.name).toContainText(question);
      const now = await askNow(seeded.askId);
      expect(now.question, broken.name).toBe(fixtureQuestion(question));
      // The read carries the failed run, the person's, with the wording it read and its reason.
      expect(now.rewrite, broken.name).toMatchObject({
        by: "person",
        original: { body: fixtureQuestion(question) },
        state: "failed",
      });
      expect(now.rewrite?.reason, broken.name).toContain(broken.reason);
    }

    // The badge tries again, and so does `r`; a rewrite that is applied keeps each option's id.
    const [first, second] = seeds;
    const ids = (first.ask.options ?? []).map((option) => option.id ?? "");
    await setModelRules([
      rewriteRule(await keptRewrite(first.seeded.askId), { contains: first.question }),
      rewriteRule(await keptRewrite(second.seeded.askId), { contains: second.question }),
    ]);
    let hand = await openSurface(page, "reading pane", first.seeded);
    await badgeOf(hand.frame).click();
    await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });
    expect(
      ((await askNow(first.seeded.askId)).options ?? []).map((option) => option.id ?? "")
    ).toEqual(ids);
    hand = await openSurface(page, "reading pane", second.seeded);
    await pressRewrite(page, hand, second.seeded.askId);
    await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });
  } finally {
    await alice.close();
  }
});

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

// SLOW(>=2s): the stand-in holds the rewrite for 2.5 s, through which the second press is made.
test("a second r while a rewrite runs makes no second model call and shows the same result", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  await setModelRules([rewriteRule(await keptRewrite(seeded.askId), { delayMs: 2_500 })]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    await pressRewrite(page, hand, seeded.askId);
    await expect(badgeOf(hand.frame)).toHaveText("Rewriting…");
    await hand.grab();
    await page.keyboard.press("r");
    await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });
    await expect(hand.question).toContainText(REWRITTEN);
    expect(await callsOf(REWRITE_PROMPT)).toBe(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the stand-in holds the rewrite for 3 s, inside which the agent edits its question.
test("an agent's edit while the rewrite runs keeps the agent's wording, and the badge says the rewrite was not applied", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  await setModelRules([rewriteRule(await keptRewrite(seeded.askId), { delayMs: 3_000 })]);
  const agentsWording = fixtureQuestion("Should the flip audit run before the main ledger moves?");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    await pressRewrite(page, hand, seeded.askId);
    await expect.poll(() => callsOf(REWRITE_PROMPT)).toBe(1);
    await editAsk(seeded.askId, { question: agentsWording }, asTester);
    const badge = badgeOf(hand.frame);
    await expect(badge).toHaveText("Rewrite failed", { timeout: 20_000 });
    await expect(badge).toHaveAttribute(
      "title",
      /the asking agent changed the question while it was rewritten/
    );
    await expect(hand.question).toContainText("before the main ledger moves");
    expect((await askNow(seeded.askId)).question).toBe(agentsWording);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the answer is held in the network until the rewrite it was not sent against lands.
test("an answer sent against the old wording is refused, and the card says that the question changed", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  await setModelRules([rewriteRule(await keptRewrite(seeded.askId), { delayMs: 1_500 })]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    // The answer leaves while the card still shows the old wording, and reaches Dispatch only
    // once the rewrite is in place: a slow network, which is how an answer meets a rewrite.
    await page.route(`**/api/v1/asks/${seeded.askId}/answer`, async (route) => {
      await expect
        .poll(async () => (await askNow(seeded.askId)).rewrite?.state, { timeout: 20_000 })
        .toBe("rewritten");
      await route.continue();
    });
    await pressRewrite(page, hand, seeded.askId);
    const refused = page.waitForResponse(
      (response) => new URL(response.url()).pathname === `/api/v1/asks/${seeded.askId}/answer`
    );
    await hand.card.locator("[data-ask-option]").first().check();
    await hand.card.locator("[data-ask-action]").click();
    expect((await refused).status()).toBe(409);
    await expect(hand.card).toContainText("This question changed while you were answering");
    expect((await askNow(seeded.askId)).state).toBe("open");
  } finally {
    await alice.close();
  }
});

/** The tester's answer to its side question, and the question the stand-in writes from it. */
const SIDE_ANSWER = "The flip audit is the nightly check of the ledger's mirror.";
const REFINED = "Run the nightly mirror check first, or move the ledger first and check after?";

/** The stand-in's two rewrites of the ask `askId`: the refined question for a call that reads the
 *  tester's answer, and the record's own rewrite for any other. */
async function refiningRules(askId: string): Promise<FakeModelRule[]> {
  return [
    rewriteRule(await keptRewrite(askId, (question) => question.replace(QUESTION, REFINED)), {
      contains: SIDE_ANSWER,
    }),
    rewriteRule(await keptRewrite(askId)),
  ];
}

/** The stand-in's Rewrite calls since the row began, oldest first. */
async function rewriteCalls() {
  return (await modelRequests()).filter((request) => request.text.includes(REWRITE_PROMPT));
}

/** The side questions Dispatch sent the tester, by their message ids. */
async function sideQuestions(): Promise<string[]> {
  return (await framesTo(TESTER.session_id))
    .filter((frame) => frame.actor.kind === "system")
    .map((frame) => frame.id);
}

/** `w` shows the agent's own wording in place under Original, and `w` again the rewrite. */
async function originalIsAKeyAway(page: Page, hand: Hand, rewritten: string): Promise<void> {
  const badge = badgeOf(hand.frame);
  await hand.grab();
  await page.keyboard.press("w");
  await expect(badge).toHaveText("Original");
  await expect(hand.question).toContainText(QUESTION);
  await expect(hand.question).not.toContainText(rewritten);
  await hand.grab();
  await page.keyboard.press("w");
  await expect(badge).toHaveText("Rewritten");
  await expect(hand.question).toContainText(rewritten);
}

// SLOW(>=2s): the side question goes through the fake Envoy, and the tester answers it only once
// the card shows the first rewrite.
test("rewrite shows the record's rewrite before the agent answers, then the refined one", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const agentsWording = (await askNow(seeded.askId)).question;
  await setLiveSessions([TESTER]);
  await setModelRules(await refiningRules(seeded.askId));
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    await pressRewrite(page, hand, seeded.askId);
    const badge = badgeOf(hand.frame);
    await expect(badge).toHaveText("Rewritten", { timeout: 20_000 });
    await expect(hand.question).toContainText(REWRITTEN);
    // The first rewrite read the record alone: the tester was asked, has not answered, and the one
    // call so far carries no answer.
    await expect.poll(sideQuestions).toHaveLength(1);
    const [question] = await sideQuestions();
    const [first] = await rewriteCalls();
    expect(await rewriteCalls()).toHaveLength(1);
    expect(first?.text).not.toContain(SIDE_ANSWER);
    await originalIsAKeyAway(page, hand, REWRITTEN);

    await replyToMessageDelivery(question ?? "", { attempt: 1, body: SIDE_ANSWER }, tester);
    await expect(hand.question).toContainText(REFINED, { timeout: 20_000 });
    await expect(badge).toHaveText("Rewritten");
    await expect(hand.frame).not.toContainText(REWRITE_TALK);
    // Original is still the agent's own wording, not the first rewrite.
    await originalIsAKeyAway(page, hand, REFINED);
    const calls = await rewriteCalls();
    expect(calls).toHaveLength(2);
    expect(calls[1]?.text).toContain(SIDE_ANSWER);
    const edits = editsOf(await getIssueEvents(seeded.issueKey), seeded.askId);
    expect(edits.map((edit) => edit.payload.rewrite?.agent_answer)).toEqual([false, true]);
    expect(edits[0]?.payload.rewrite?.original).toBeUndefined();
    expect(edits[1]?.payload.rewrite?.original?.body).toBe(agentsWording);
    expect(edits[1]?.notify).toBe(false);
    expect((await askNow(seeded.askId)).rewrite).toMatchObject({
      original: { body: agentsWording },
      state: "rewritten",
    });
    // The side question names no issue: the Inbox lists no row of its own for it.
    await expect(inboxPane(page)).toBeVisible();
    await expect(inboxRow(page, question ?? "")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the first answer is held in the network until the refine the tester's answer brings
// lands.
test("an answer typed to the first rewrite is refused once the refine lands, and the person answers the refined wording", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  await setLiveSessions([TESTER]);
  await setModelRules(await refiningRules(seeded.askId));
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // The first answer leaves while the card shows the first rewrite, and reaches Dispatch only
    // once the refine has replaced that wording: a slow network meeting a late agent.
    const sent: unknown[] = [];
    const firstSent = Promise.withResolvers<void>();
    await page.route(`**/api/v1/asks/${seeded.askId}/answer`, async (route) => {
      sent.push(route.request().postDataJSON());
      if (sent.length === 1) {
        firstSent.resolve();
        await expect
          .poll(async () => (await askNow(seeded.askId)).question, { timeout: 20_000 })
          .toContain(REFINED);
      }
      await route.continue();
    });
    const answerResponse = () =>
      page.waitForResponse(
        (response) => new URL(response.url()).pathname === `/api/v1/asks/${seeded.askId}/answer`
      );
    const hand = await openSurface(page, "reading pane", seeded);
    await pressRewrite(page, hand, seeded.askId);
    await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });
    await expect(hand.question).toContainText(REWRITTEN);
    const firstRewrite = await askNow(seeded.askId);
    await expect.poll(sideQuestions).toHaveLength(1);
    const [question] = await sideQuestions();
    const refused = answerResponse();
    await hand.card.locator("[data-ask-option]").first().check();
    await hand.card.locator("[data-ask-action]").click();
    await firstSent.promise;
    expect(sent[0]).toMatchObject({ expected_edited_at: firstRewrite.edited_at });
    await replyToMessageDelivery(question ?? "", { attempt: 1, body: SIDE_ANSWER }, tester);
    const first = await refused;
    const refusal = await first.text();
    expect(first.status(), refusal).toBe(409);
    expect(refusal).toContain("ASK_EDITED");
    // Nothing was stored: the person never read the refined wording.
    const refined = await askNow(seeded.askId);
    expect(refined.state).toBe("open");
    expect(refined.answer ?? null).toBeNull();
    expect(refined.question).toContain(REFINED);
    // The card reads the ask again, says the question changed, and shows the refined wording.
    await expect(hand.card).toContainText("This question changed while you were answering");
    await expect(hand.question).toContainText(REFINED);

    const taken = answerResponse();
    await hand.card.locator("[data-ask-option]").first().check();
    await hand.card.locator("[data-ask-action]").click();
    const second = await taken;
    expect(second.status(), await second.text()).toBe(200);
    expect(sent[1]).toMatchObject({ expected_edited_at: refined.edited_at });
    const after = await askNow(seeded.askId);
    expect(after.state).toBe("answered");
    expect(after.edited_at).toBe(refined.edited_at);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the stand-in holds the rewrite for 1.5 s.
test("rewrite asks no unresponsive session and finishes at the model's speed", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  await setLiveSessions([TESTER]);
  await setSessionState(TESTER.session_id, "unresponsive");
  await setModelRules([rewriteRule(await keptRewrite(seeded.askId), { delayMs: 1_500 })]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    await pressRewrite(page, hand, seeded.askId);
    await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });
    const shownAt = Date.now();
    await expect(hand.question).toContainText(REWRITTEN);
    const calls = await rewriteCalls();
    expect(calls).toHaveLength(1);
    // The card shows the rewrite within moments of the model's answer: no wait for an answer
    // from a session that is not there.
    expect(shownAt - (calls[0]?.answeredAt ?? 0)).toBeLessThan(5_000);
    expect(await sideQuestions()).toEqual([]);
    expect(
      rewriteEditOf(await getIssueEvents(seeded.issueKey), seeded.askId)?.payload.rewrite
    ).toMatchObject({ agent_answer: false });
  } finally {
    await alice.close();
  }
});

/** How long each piece of a streamed rewrite waits behind the one before: slow enough that the
 *  card's draft stands for several reads between the rewrite's first words and its last. */
const PIECE_MS = 400;
/** The question's first line, which the model writes first: a draft caught early holds part of
 *  it, and one caught later the whole of it. */
function drawnFirstLine(drawn: string): string {
  return drawn.split("\n")[0] ?? "";
}
function questionText(hand: Hand): Promise<string> {
  return settledValue("the card's question", () => hand.question.innerText());
}

/** Waits until the card draws words that differ from `before`, what it drew as the press was
 *  made, and answers them with the ask as Dispatch held it at that moment: a page that draws the
 *  model's words while the run writes them is read with the run still rewriting, and one that
 *  waits for the ask's own read with the run already over. */
async function firstDraft(
  hand: Hand,
  askId: string,
  before: string
): Promise<{ drawn: string; question: string; state: string }> {
  let seen = { drawn: before, question: "", state: "" };
  await expect
    .poll(
      async () => {
        const drawn = await hand.question.innerText();
        if (drawn === "" || drawn === before) return false;
        const ask = await askNow(askId);
        seen = { drawn, question: ask.question, state: ask.rewrite?.state ?? "none" };
        return true;
      },
      { timeout: 20_000 }
    )
    .toBe(true);
  return seen;
}

// SLOW(>=2s): the stand-in writes the rewrite in pieces 400 ms apart, which the card draws as
// they arrive.
test("rewrite shows the model's words as it writes them, and the record keeps the agent's until it applies", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const original = (await askNow(seeded.askId)).question;
  await setModelRules([rewriteRule(await keptRewrite(seeded.askId), { chunkMs: PIECE_MS })]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    const before = await questionText(hand);
    await pressRewrite(page, hand, seeded.askId);
    const first = await firstDraft(hand, seeded.askId, before);
    // The words the model has written so far stand in place of the question while the run still
    // runs, and the ask still reads as the agent wrote it.
    expect(first.state, `the card drew ${JSON.stringify(first.drawn)}`).toBe("rewriting");
    expect(first.question).toBe(original);
    // The draft is the rewrite as far as the model has written it: it begins at the question's
    // first line, whole or in part.
    expect(FIRST_LINE).toContain(drawnFirstLine(first.drawn));
    expect(drawnFirstLine(first.drawn)).not.toBe("");
    await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });
    await expect(hand.question).toContainText(REWRITTEN);
    expect((await askNow(seeded.askId)).question).toContain(REWRITTEN);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the stand-in writes a rewrite in pieces, which Dispatch then refuses for the line
// it dropped.
test("streamed rewrite that is refused goes back to the agent's wording", async ({ browser }) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const ask = await askNow(seeded.askId);
  const original = ask.question;
  // A rewrite that drops the Ref line: the model writes it, and Dispatch applies none of it.
  await setModelRules([
    rewriteRule(
      rewriteText(
        original.replace(`\n${REF_LINE}`, "").replace(QUESTION, REWRITTEN),
        ask.options ?? []
      ),
      { chunkMs: PIECE_MS }
    ),
  ]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    const before = await questionText(hand);
    await pressRewrite(page, hand, seeded.askId);
    const first = await firstDraft(hand, seeded.askId, before);
    expect(first.state, `the card drew ${JSON.stringify(first.drawn)}`).toBe("rewriting");
    expect(FIRST_LINE).toContain(drawnFirstLine(first.drawn));
    expect(drawnFirstLine(first.drawn)).not.toBe("");
    await expect(badgeOf(hand.frame)).toHaveText("Rewrite failed", { timeout: 20_000 });
    // None of the model's words stands: the card is back on the agent's wording, and so is the
    // ask.
    expect(await questionText(hand)).toBe(before);
    expect((await askNow(seeded.askId)).question).toBe(original);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the stand-in writes the rewrite in pieces while the page's stream is answered 404.
test("rewrite draft that loses its stream shows the final rewrite from the ask's read", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  await setModelRules([rewriteRule(await keptRewrite(seeded.askId), { chunkMs: PIECE_MS })]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // The build the page loaded from serves no such route: the read is refused before the page
    // opens the surface, as a route must be added (`docs/testing/a-dispatch-browser-row.md`).
    let refused = 0;
    await page.route(`**/api/v1/asks/*/rewrites/stream`, (route) => {
      refused += 1;
      return route.fulfill({
        body: JSON.stringify({ code: "NOT_FOUND", error: "no route" }),
        contentType: "application/json",
        status: 404,
      });
    });
    const hand = await openSurface(page, "reading pane", seeded);
    const before = await questionText(hand);
    await pressRewrite(page, hand, seeded.askId);
    await expect(badgeOf(hand.frame)).toHaveText("Rewriting…");
    // With no stream the card shows the agent's wording until its own read carries the rewrite.
    expect(await questionText(hand)).toBe(before);
    await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });
    await expect(hand.question).toContainText(REWRITTEN);
    // The page did read the stream, and the refusal is what left it with no draft.
    expect(refused).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a decision block's rewrite, written in pieces, with the document read beside it.
test("a decision block shows the draft in its card and keeps the document's text", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("decision block");
  const before = await getArtifactText(seeded.artifactId);
  await setModelRules([rewriteRule(await keptRewrite(seeded.askId), { chunkMs: PIECE_MS })]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "decision block", seeded);
    const inCard = hand.card.locator("[data-ask-question]");
    await pressRewrite(page, hand, seeded.askId);
    await expect(inCard).toContainText(FIRST_LINE, { timeout: 20_000 });
    // The draft stands in the block's card, as the agent's wording does, and the block's own
    // text hides behind it; the document still holds the question the agent wrote.
    await expect(hand.frame).toHaveAttribute("data-ask-original", "");
    await expect(hand.question).toBeHidden();
    expect((await getArtifactText(seeded.artifactId)).markdown).toContain(QUESTION);

    await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });
    await expect(hand.frame).not.toHaveAttribute("data-ask-original", "");
    await expect(hand.question).toContainText(REWRITTEN);
    await expect
      .poll(async () => (await getArtifactText(seeded.artifactId)).version ?? 0)
      .toBeGreaterThan(before.version ?? 0);
    expect((await getArtifactText(seeded.artifactId)).markdown).toContain(REWRITTEN);
  } finally {
    await alice.close();
  }
});

/**
 * Rewrite with instructions (check c-card of dispatch://INFRA-8756), in the Inbox's reading
 * column and drawer, an issue's Conversation tab and a document's decision block, each at 1280 px
 * here and at 390 px in `iphone` (`@phone`): Shift+R, and the chevron's Rewrite with
 * instructions…, open a box above the question with the focus in its field; Escape closes it and
 * sends nothing; Enter and the ready choice Shorter each send the instructions as the request's
 * body, close the box, and the badge reads Rewriting… and then Rewritten; the box refuses 2,001
 * characters; a run whose stand-in reply changes an option's label reads Rewrite failed with the
 * rule's sentence in its tooltip, and a press on that badge opens the box with the instructions
 * selected. `r` sends a Rewrite with no body, and an approval request's menu has no such item. A
 * run whose reply kept a label its instructions asked to change reads Rewritten, its tooltip
 * naming the rule first.
 *
 * At the commit before the change (S2a, e6d4034e) every row of this part fails but the `r` rows
 * and the approval rows: its menu has no Rewrite with instructions…, and Shift+R opens nothing.
 */

const INSTRUCTION_SURFACES: readonly Surface[] = [
  "reading pane",
  "inbox row",
  "conversation",
  "decision block",
];

/** The width of the desktop half of each row; `iphone`'s own screen is the phone's half. */
const DESKTOP_WIDTH = 1280;

/** What the person types, the instructions the ready choice Shorter sends (the box's words,
 *  `REWRITE_INSTRUCTIONS_WORDS`), and an instruction that asks a rewrite to change an option's
 *  label, which no rewrite does. */
const TYPED = "shorter, keep the term lease mirror";
const SHORTER = "Make it shorter.";
const RELABEL = "Rename the option Run it first to Go first.";
/** The sentence of the rule of what a rewrite keeps that a changed label breaks
 *  (`reviewer.KeepOptionLabels.Sentence()`). */
const LABEL_RULE = "A rewrite keeps each option's label.";
/** The question's own line after each run of a row: Enter's, Shorter's, and the run whose reply
 *  changes a label, which is not applied. */
const BY_TYPED = "Audit the flip first, or move the ledger first and audit after?";
const BY_SHORTER = "Audit first, or move first?";
const BY_RELABEL = "Audit the ledger first?";

/** The stand-in's rewrite of the ask `askId` whose question's line `from` reads `to`, for the run
 *  of `instructions`. */
async function instructedRule(
  askId: string,
  instructions: string,
  from: string,
  to: string
): Promise<FakeModelRule> {
  return rewriteRule(withKept(await keptRewrite(askId, (question) => question.replace(from, to))), {
    contains: instructed(instructions),
    delayMs: 1_000,
  });
}

/** Opens `surface` on `seeded` at the row's width: 1280 px, or the phone's own screen. */
function openAtWidth(page: Page, surface: Surface, seeded: Seeded): Promise<Hand> {
  return openSurface(page, surface, seeded, isPhone(page) ? "phone" : "desktop", {
    width: DESKTOP_WIDTH,
  });
}

/** Every POST of the ask's Rewrite route the page sends from now on, by its body: the JSON it
 *  carries, or null where it carries none. */
function rewritesSent(page: Page, askId: string): (string | null)[] {
  const sent: (string | null)[] = [];
  page.on("request", (request) => {
    if (
      request.method() === "POST" &&
      new URL(request.url()).pathname === `/api/v1/asks/${askId}/rewrites`
    ) {
      sent.push(request.postData());
    }
  });
  return sent;
}

/** The box a Rewrite's instructions are typed in, on what draws the card in hand (`Hand.frame`):
 *  the card itself, or a decision block's frame, whose header holds the box above the document's
 *  question; and its field. */
function instructionsBox(hand: Hand): { box: Locator; field: Locator } {
  const box = hand.frame.locator("[data-rewrite-instructions]");
  return { box, field: box.locator("[data-rewrite-instructions-field]") };
}

/** The box stands between the card's header and the question, above the question, with the focus
 *  in its field. */
async function expectOpenAboveQuestion(hand: Hand): Promise<void> {
  const { box, field } = instructionsBox(hand);
  await expect(field).toBeFocused();
  await expect
    .poll(
      async () => {
        const drawn = await box.boundingBox();
        const question = await hand.question.boundingBox();
        return drawn !== null && question !== null && drawn.y + drawn.height <= question.y + 1;
      },
      { message: "the box stands above the question" }
    )
    .toBe(true);
}

/** Makes `press`, which sends a Rewrite of the ask, and checks the request's body - the JSON
 *  `body`, or none where it is null - its `202`, the box closed, and the badge reading Rewriting…
 *  and then Rewritten over the question's new line `line`. */
async function sendsRewrite(
  page: Page,
  hand: Hand,
  askId: string,
  press: () => Promise<void>,
  body: unknown,
  line: string
): Promise<void> {
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/asks/${askId}/rewrites`
  );
  await press();
  const response = await answered;
  expect(response.status()).toBe(202);
  const sent = response.request().postData();
  expect(sent === null ? null : JSON.parse(sent)).toEqual(body);
  await expect(instructionsBox(hand).box).toHaveCount(0);
  const badge = badgeOf(hand.frame);
  await expect(badge).toHaveText("Rewriting…");
  await expect(badge).toHaveText("Rewritten", { timeout: 20_000 });
  await expect(hand.question).toContainText(line);
}

/** The stand-in's reply to the run of `RELABEL`: the question's line `from` rewritten, and the
 *  first option's label changed, which no rewrite may do. */
async function relabelRule(askId: string, from: string): Promise<FakeModelRule> {
  const reply = JSON.parse(
    await keptRewrite(askId, (question) => question.replace(from, BY_RELABEL))
  ) as { options: { label: string }[] };
  const [first, ...rest] = reply.options;
  return rewriteRule(
    withKept(JSON.stringify({ ...reply, options: [{ ...first, label: "Go first" }, ...rest] })),
    { contains: instructed(RELABEL), delayMs: 500 }
  );
}

/** Rewrite with instructions on one surface: Shift+R and Escape, the chevron's item, Enter,
 *  Shorter, 2,001 characters refused, and a run the rules stop, offered back from its badge. */
async function instructionsOn(page: Page, surface: Surface): Promise<void> {
  await seedProject();
  const seeded = await seedSurface(surface);
  const hand = await openAtWidth(page, surface, seeded);
  const sent = rewritesSent(page, seeded.askId);
  const { box, field } = instructionsBox(hand);
  await expect(box).toHaveCount(0);

  // Shift+R opens the box above the question with the focus in its field; Escape closes it, keeps
  // what it holds, and sends nothing.
  await hand.grab();
  await page.keyboard.press("Shift+R");
  await expectOpenAboveQuestion(hand);
  await field.fill("draft");
  await page.keyboard.press("Escape");
  await expect(box).toHaveCount(0);

  // The chevron's Rewrite with instructions…, right after Rewrite under its key, does the same.
  await hand.card.locator("[data-ask-menu-button]").click();
  const items = page.locator("[data-ask-menu] [data-ask-menu-item]");
  await expect(items.nth(0)).toHaveAttribute("data-ask-menu-item", "rewrite");
  const item = items.nth(1);
  await expect(item).toHaveAttribute("data-ask-menu-item", "rewrite-with-instructions");
  await expect(item).toContainText("Rewrite with instructions…");
  await expect(item.locator("kbd")).toHaveText("⇧R");
  await item.click();
  await expectOpenAboveQuestion(hand);
  await expect(field).toHaveValue("draft");
  // The barrier: a write let through by either opening had left before this read is answered.
  await page.evaluate(() => fetch("/auth/whoami").then(({ status }) => status));
  expect(sent).toEqual([]);

  // Enter sends what the box holds.
  await setModelRules([await instructedRule(seeded.askId, TYPED, QUESTION, BY_TYPED)]);
  await field.fill(TYPED);
  await sendsRewrite(
    page,
    hand,
    seeded.askId,
    () => page.keyboard.press("Enter"),
    { instructions: TYPED },
    BY_TYPED
  );

  // A ready choice sends its own instructions at once.
  await setModelRules([await instructedRule(seeded.askId, SHORTER, BY_TYPED, BY_SHORTER)]);
  await hand.grab();
  await page.keyboard.press("Shift+R");
  await expectOpenAboveQuestion(hand);
  await expect(field).toHaveValue("");
  await sendsRewrite(
    page,
    hand,
    seeded.askId,
    () => box.locator('[data-rewrite-instructions-choice="shorter"]').click(),
    { instructions: SHORTER },
    BY_SHORTER
  );

  // The box refuses more than 2,000 characters, and sends nothing.
  await hand.grab();
  await page.keyboard.press("Shift+R");
  await expectOpenAboveQuestion(hand);
  await field.fill("a".repeat(2_001));
  await expect(box.locator("[data-rewrite-instructions-count]")).toHaveText("2,001 / 2,000");
  await page.keyboard.press("Enter");
  await expect(box.locator("[data-rewrite-instructions-refusal]")).toHaveText(
    "Instructions hold at most 2,000 characters"
  );
  await page.evaluate(() => fetch("/auth/whoami").then(({ status }) => status));
  expect(sent).toHaveLength(2);

  // A reply that changes an option's label is not applied: the badge names the rule, and a press
  // on it opens the box with the instructions selected.
  await setModelRules([await relabelRule(seeded.askId, BY_SHORTER)]);
  await field.fill(RELABEL);
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/asks/${seeded.askId}/rewrites`
  );
  await page.keyboard.press("Enter");
  expect(JSON.parse((await answered).request().postData() ?? "null")).toEqual({
    instructions: RELABEL,
  });
  const badge = badgeOf(hand.frame);
  await expect(badge).toHaveText("Rewrite failed", { timeout: 20_000 });
  await expect(badge).toHaveAttribute(
    "title",
    new RegExp(`^${escapeRegExp(LABEL_RULE)} .* Change the instructions \\(Shift\\+R\\)$`)
  );
  await expect(hand.question).toContainText(BY_SHORTER);
  await badge.click();
  await expectOpenAboveQuestion(hand);
  await expect(field).toHaveValue(RELABEL);
  expect(
    await field.evaluate((node: HTMLTextAreaElement) => [node.selectionStart, node.selectionEnd])
  ).toEqual([0, RELABEL.length]);
  expect((await askNow(seeded.askId)).question).toContain(BY_SHORTER);
}

for (const surface of INSTRUCTION_SURFACES) {
  // SLOW(>=2s): a seed, a page, three rewrites the stand-in holds for a moment each, and a refused
  // one.
  test(`Rewrite with instructions on the ${surface} opens its box above the question, sends what it holds, and offers back what the rules stopped @phone`, async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice");
    try {
      await instructionsOn(await alice.newPage(), surface);
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): a seed, a page and a rewrite the stand-in holds for a moment.
  test(`r on the ${surface} sends a Rewrite with no instructions @phone`, async ({ browser }) => {
    await seedProject();
    const seeded = await seedSurface(surface);
    await setModelRules([rewriteRule(await keptRewrite(seeded.askId), { delayMs: 1_000 })]);
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const hand = await openAtWidth(page, surface, seeded);
      await sendsRewrite(
        page,
        hand,
        seeded.askId,
        async () => {
          await hand.grab();
          await page.keyboard.press("r");
        },
        null,
        REWRITTEN
      );
      const calls = await rewriteCalls();
      expect(calls).toHaveLength(1);
      expect(calls[0]?.text).not.toContain("<reader_instructions>");
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): a seed, an approval request, and the drawer.
test("an approval request's menu holds no Rewrite with instructions…, and Shift+R opens nothing @phone", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("conversation");
  const approval = await requestApproval(
    seeded.artifactId,
    { summary: "The flip audit plan." },
    asTester
  );
  const id = approval.ask?.id ?? "";
  expect(id).not.toBe("");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    if (!isPhone(page)) await page.setViewportSize({ height: 900, width: DESKTOP_WIDTH });
    const sent = rewritesSent(page, id);
    // The drawer draws every row as its own card, an approval request's too.
    await page.goto("/agents");
    await peekTrigger(page).click();
    const card = drawer(page).locator(`[data-inbox-row="${id}"] [data-ask-card="${id}"]`);
    await expect(card).toBeVisible();
    await card.locator("[data-ask-menu-button]").click();
    const items = page.locator("[data-ask-menu] [data-ask-menu-item]");
    // The menu is drawn, with its items, before its absence of one is read.
    await expect(items.first()).toBeVisible();
    expect(
      await items.evaluateAll((all) => all.map((one) => one.getAttribute("data-ask-menu-item")))
    ).toEqual(["hand-on", "define"]);
    await page.keyboard.press("Escape");
    const option = card.locator("[data-ask-option]").first();
    await option.focus();
    await expect(option).toBeFocused();
    await page.keyboard.press("Shift+R");
    await page.evaluate(() => fetch("/auth/whoami").then(({ status }) => status));
    await expect(card.locator("[data-rewrite-instructions]")).toHaveCount(0);
    expect(sent).toEqual([]);
  } finally {
    await alice.close();
  }
});

/** Instructions that ask for a change a rewrite does not make, and the stand-in's reply to them,
 *  which keeps the labels and names the rule that kept them (`kept`). */
const KEEP_LABELS = "Rename the option Ship it to Ship now.";

// SLOW(>=2s): a seed, a page and a rewrite the stand-in holds for a moment.
test("a run whose reply kept a label its instructions asked to change reads Rewritten, its tooltip naming the rule @phone", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  await setModelRules([
    rewriteRule(withKept(await keptRewrite(seeded.askId), ["option_labels"]), {
      contains: instructed(KEEP_LABELS),
      delayMs: 1_000,
    }),
  ]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openAtWidth(page, "reading pane", seeded);
    await hand.grab();
    await page.keyboard.press("Shift+R");
    await expectOpenAboveQuestion(hand);
    await instructionsBox(hand).field.fill(KEEP_LABELS);
    await sendsRewrite(
      page,
      hand,
      seeded.askId,
      () => page.keyboard.press("Enter"),
      { instructions: KEEP_LABELS },
      REWRITTEN
    );
    const badge = badgeOf(hand.frame);
    await expect(badge).toHaveAttribute("title", `${LABEL_RULE} Show the original wording (w)`);
    expect((await askNow(seeded.askId)).rewrite).toMatchObject({
      reason: LABEL_RULE,
      state: "rewritten",
    });
    await expect(hand.card.locator("fieldset")).toContainText(OPTIONS[0]?.label ?? "");
  } finally {
    await alice.close();
  }
});
