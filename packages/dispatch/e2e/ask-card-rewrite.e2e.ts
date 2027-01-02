/** @stack real The server rewrites in the background through the stand-in and the page follows its quiet
 *  events over the live socket; the edit, its event, the read's rewrite and the refused answer
 *  are the server's. */

import { setLiveSessions, setSessionState } from "./agents";
import { editAsk, getArtifactText, getIssueEvents, replyToMessageDelivery } from "./api";
import {
  askNow,
  asTester,
  BLOCK,
  badgeOf,
  badgeTipOf,
  callsOf,
  editsOf,
  FIRST_LINE,
  fixtureQuestion,
  framesTo,
  type Hand,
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
  rewriteCalls,
  rewriteEditOf,
  rewriteRule,
  rewriteText,
  SURFACES,
  type Surface,
  seedProject,
  seedSurface,
  TESTER,
  tester,
} from "./ask-card";
import type { FakeModelRule } from "./fake-model";
import { releaseModelCalls, resetFakeModel, setModelRules } from "./fake-model-helpers";
import { inboxPane, inboxRow } from "./inbox-pane";
import { settledValue } from "./settled";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const AFTER_A_NEW_VERSION_MS = 1_100;

const REWRITE_TALK = /rewrote|rewritten at|at your request|record alone|agent's answer|Escape/i;

const ORIGINAL_DESCRIPTION = OPTIONS[0]?.description ?? "";
const REWRITTEN_DESCRIPTION = "Audit the ledger before it moves.";

function describedRewrite(askId: string): Promise<string> {
  return keptRewrite(
    askId,
    (question) => question.replace(QUESTION, REWRITTEN),
    (option) => (option.label === OPTIONS[0]?.label ? REWRITTEN_DESCRIPTION : undefined)
  );
}

async function pressRewrite(page: Page, hand: Hand, askId: string): Promise<void> {
  await hand.grab();
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "PUT" &&
      new URL(response.url()).pathname === `/api/v2/asks/${askId}/rewrite`
  );
  await page.keyboard.press("r");
  const response = await answered;
  expect(response.status()).toBe(202);
  const answer: unknown = await response.json();
  expect(answer).toMatchObject({ rewrite: { state: "rewriting" } });
}

async function rewriteOn(page: Page, surface: Surface): Promise<void> {
  await seedProject();
  const seeded = await seedSurface(surface);
  const before = await askNow(seeded.askId);
  const original = before.question;
  await setModelRules([rewriteRule(await describedRewrite(seeded.askId), { delayMs: 1_500 })]);
  const hand = await openSurface(page, surface, seeded);
  await expect(hand.question).toContainText(QUESTION);
  const options = hand.card.locator("fieldset");
  await expect(options).toContainText(ORIGINAL_DESCRIPTION);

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

  await hand.grab();
  await page.keyboard.press("w");
  await expect(badge).toHaveText("Original");
  await expect(options).toContainText(ORIGINAL_DESCRIPTION);
  await expect(options).not.toContainText(REWRITTEN_DESCRIPTION);
  if (surface === "decision block") {
    await expect(hand.frame).toHaveAttribute("data-ask-original", "");
    await expect(hand.frame.locator("[data-dispatch-ask-question]")).toContainText(QUESTION);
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

  const savedOriginal =
    surface === "decision block" ? fixtureQuestion().replaceAll("\n", " ") : original;
  const rewrite = (await askNow(seeded.askId)).rewrite;
  expect(rewrite).toMatchObject({
    by: "person",
    original: { body: savedOriginal },
    state: "rewritten",
  });
  expect(rewrite?.original.options?.map((option) => option.label)).toEqual(
    OPTIONS.map((option) => option.label)
  );
  const edited = rewriteEditOf(await getIssueEvents(seeded.issueKey), seeded.askId);
  expect(edited?.actor.kind).toBe("system");
  expect(edited?.notify).toBe(false);
  expect(edited?.payload.quiet).toBe(true);
  expect(edited?.payload.previous?.question).toBe(original);
  expect(edited?.payload.rewrite).toEqual({
    agent_answer: false,
    ...(surface === "decision block"
      ? {
          block_receipt: expect.objectContaining({ block_id: BLOCK }),
          original: expect.objectContaining({ body: savedOriginal }),
        }
      : {}),
    asked_by: expect.objectContaining({ id: "alice", kind: "user" }),
    by: "person",
    reason: "",
  });
}

for (const surface of SURFACES) {
  // SLOW(>=2s): a seed, a page, and a rewrite the stand-in holds for 1.5 s so the badge and the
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
    expect(((await askNow(seeded.askId)).options ?? []).map((option) => option.id ?? "")).toEqual(
      optionIds
    );
  } finally {
    await alice.close();
  }
});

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
test("a rewrite that breaks what a rewrite keeps leaves the ask as it was and says why in its badge's tooltip alone", async ({
  browser,
}) => {
  await seedProject();
  const seeds = [];
  for (const broken of BREAKS) {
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
      await expect(badgeTipOf(hand.frame), broken.name).toHaveAttribute(
        "title",
        new RegExp(escapeRegExp(broken.reason))
      );
      await expect(hand.frame, broken.name).not.toContainText(broken.reason);
      await expect(hand.question, broken.name).toContainText(question);
      const now = await askNow(seeded.askId);
      expect(now.question, broken.name).toBe(fixtureQuestion(question));
      expect(now.rewrite, broken.name).toMatchObject({
        by: "person",
        original: { body: fixtureQuestion(question) },
        state: "failed",
      });
      expect(now.rewrite?.reason, broken.name).toContain(broken.reason);
    }

    const [first, second] = seeds;
    const ids = (first.ask.options ?? []).map((option) => option.id ?? "");
    await setModelRules([
      rewriteRule(await keptRewrite(first.seeded.askId), { contains: first.question }),
      rewriteRule(await keptRewrite(second.seeded.askId), { contains: second.question }),
    ]);
    let hand = await openSurface(page, "reading pane", first.seeded);
    await badgeOf(hand.frame).click();
    await page.locator("[data-ask-rewrite-act]").click();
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
    await expect(badgeTipOf(hand.frame)).toHaveAttribute(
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

const SIDE_ANSWER = "The flip audit is the nightly check of the ledger's mirror.";
const REFINED = "Run the nightly mirror check first, or move the ledger first and check after?";

async function refiningRules(askId: string): Promise<FakeModelRule[]> {
  return [
    rewriteRule(await keptRewrite(askId, (question) => question.replace(QUESTION, REFINED)), {
      contains: SIDE_ANSWER,
    }),
    rewriteRule(await keptRewrite(askId)),
  ];
}

async function sideQuestions(): Promise<string[]> {
  return (await framesTo(TESTER.session_id))
    .filter((frame) => frame.actor.kind === "system")
    .map((frame) => frame.id);
}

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
    await expect(inboxPane(page)).toBeVisible();
    await expect(inboxRow(page, question ?? "")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the first answer is held in the network until the refine the tester's answer brings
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
    await page.waitForTimeout(AFTER_A_NEW_VERSION_MS);
    await hand.card.locator("[data-ask-action]").click();
    await firstSent.promise;
    expect(sent[0]).toMatchObject({ expected_edited_at: firstRewrite.edited_at });
    await replyToMessageDelivery(question ?? "", { attempt: 1, body: SIDE_ANSWER }, tester);
    const first = await refused;
    const refusal = await first.text();
    expect(first.status(), refusal).toBe(409);
    expect(refusal).toContain("ASK_EDITED");
    const refined = await askNow(seeded.askId);
    expect(refined.state).toBe("open");
    expect(refined.answer ?? null).toBeNull();
    expect(refined.question).toContain(REFINED);
    await expect(hand.card).toContainText("This question changed while you were answering");
    await expect(hand.question).toContainText(REFINED);

    const taken = answerResponse();
    await hand.card.locator("[data-ask-option]").first().check();
    await page.waitForTimeout(AFTER_A_NEW_VERSION_MS);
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
    expect(shownAt - (calls[0]?.answeredAt ?? 0)).toBeLessThan(5_000);
    expect(await sideQuestions()).toEqual([]);
    expect(
      rewriteEditOf(await getIssueEvents(seeded.issueKey), seeded.askId)?.payload.rewrite
    ).toMatchObject({ agent_answer: false });
  } finally {
    await alice.close();
  }
});

const PIECE_MS = 400;
function drawnFirstLine(drawn: string): string {
  return drawn.split("\n")[0] ?? "";
}
async function questionText(hand: Hand): Promise<string> {
  await expect(hand.question).toContainText(QUESTION);
  await expect(hand.question, "the question's link shows its label").not.toContainText(
    "dispatch://"
  );
  return settledValue("the card's question", () => hand.question.innerText());
}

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

function pausedRewrite(text: string): FakeModelRule {
  const rule = rewriteRule(text);
  const firstLineAt = text.indexOf(FIRST_LINE);
  if (firstLineAt < 0) throw new Error("the streamed rewrite has no first line");
  return {
    ...rule,
    reply: { ...rule.reply, pauseAfter: firstLineAt + FIRST_LINE.length },
  };
}

async function observePartialRewrite(page: Page, hand: Hand, askId: string, before: string) {
  try {
    await pressRewrite(page, hand, askId);
    const first = await firstDraft(hand, askId, before);
    expect(await releaseModelCalls()).toBe(1);
    return first;
  } catch (error) {
    await resetFakeModel();
    throw error;
  }
}

// The stand-in sends the heading and holds the body until the card has drawn the preview.
test("rewrite shows the model's words as it writes them, and the record keeps the agent's until it applies", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const original = (await askNow(seeded.askId)).question;
  await setModelRules([pausedRewrite(await keptRewrite(seeded.askId))]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    const before = await questionText(hand);
    const first = await observePartialRewrite(page, hand, seeded.askId, before);
    expect(first.state, `the card drew ${JSON.stringify(first.drawn)}`).toBe("rewriting");
    expect(first.question).toBe(original);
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
test("streamed rewrite that is refused goes back to the agent's wording", async ({ browser }) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const ask = await askNow(seeded.askId);
  const original = ask.question;
  await setModelRules([
    pausedRewrite(
      rewriteText(
        original.replace(`\n${REF_LINE}`, "").replace(QUESTION, REWRITTEN),
        ask.options ?? []
      )
    ),
  ]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    const before = await questionText(hand);
    const first = await observePartialRewrite(page, hand, seeded.askId, before);
    expect(first.state, `the card drew ${JSON.stringify(first.drawn)}`).toBe("rewriting");
    expect(FIRST_LINE).toContain(drawnFirstLine(first.drawn));
    expect(drawnFirstLine(first.drawn)).not.toBe("");
    await expect(badgeOf(hand.frame)).toHaveText("Rewrite failed", { timeout: 20_000 });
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
    let refused = 0;
    await page.route(/\/api\/v2\/asks\/[^/]+\/rewrite(?:\?|$)/u, (route) => {
      if (route.request().method() !== "GET") return route.fallback();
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
    expect(await questionText(hand)).toBe(before);
    await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });
    await expect(hand.question).toContainText(REWRITTEN);
    expect(refused).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a decision block's rewrite, which the stand-in holds after its code.
test("code in the draft of a decision block's rewrite is 12 px on lines of 20 px", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("decision block");
  const rest = "The rest of the draft.";
  const text = await keptRewrite(seeded.askId, (question) =>
    question.replace(
      QUESTION,
      `${REWRITTEN}\n\n\`\`\`sh\nlegion status CORE\nlegion run CORE\n\`\`\`\n\n${rest}`
    )
  );
  const rule = rewriteRule(text);
  await setModelRules([{ ...rule, reply: { ...rule.reply, pauseAfter: text.indexOf(rest) } }]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "decision block", seeded);
    await pressRewrite(page, hand, seeded.askId);
    const code = hand.frame.locator("[data-dispatch-ask-question] pre");
    await expect(code.locator("code")).toContainText("legion run CORE", { timeout: 20_000 });
    await expect(code.locator("code")).toHaveCSS("font-size", "12px");
    await expect(code).toHaveCSS("line-height", "20px");
  } finally {
    await resetFakeModel();
    await alice.close();
  }
});

// SLOW(>=2s): a decision block's rewrite, written in pieces, with the document read beside it.
test("a decision block shows the draft where its text stands and keeps the document's text", async ({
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
    const inPlace = hand.frame.locator("[data-dispatch-ask-question]");
    await pressRewrite(page, hand, seeded.askId);
    await expect(inPlace).toContainText(FIRST_LINE, { timeout: 20_000 });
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
