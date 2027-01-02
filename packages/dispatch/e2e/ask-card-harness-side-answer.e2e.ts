/** @stack real The harness forks the writer, and Dispatch refines the visible Rewrite with that answer. */
import { getSentMessages, setLiveSessions } from "./agents";
import { createAsk, createIssue, getIssueEvents } from "./api";
import {
  OPTIONS, PROJECT, QUESTION, REWRITTEN, TESTER, askNow, editsOf, fixtureQuestion,
  keptRewrite, openSurface, rewriteCalls, rewriteRule, seedProject,
} from "./ask-card";
import { modelRequests, releaseModelCalls, setModelRules } from "./fake-model-helpers";
import { harnessWriter } from "./harness-writer";
import { expect, test } from "./test";
import { asUser } from "./users";

const sidePrompt = "A person asked Dispatch to write your";
const fact = "C11 writer's record: mirror verification runs nightly.";
const answer = "The audit checks the ledger's mirror every night.";
const refined = "Run the nightly mirror check before moving the ledger, or after?";

test("TestASideAnswerRefinesTheRewrite: a harness writer answers only through its fork", async ({ browser }) => {
  test.skip(process.env.DISPATCH_E2E_LEGION_HARNESS !== "1", "uses the local Legion harness");
  await setModelRules([{ contains: fact, reply: { text: fact } }]);
  const writer = await harnessWriter("alice", fact);
  const head = await writer.head();
  await setLiveSessions([{
    ...TESTER, session_id: writer.sessionId, client_instance_id: `agentsession:${writer.sessionId}`,
  }]);
  await seedProject();
  const issue = await createIssue({ project: PROJECT, title: "Harness writer refinement", assignee: "alice" });
  const ask = await createAsk(issue.key, {
    question: fixtureQuestion(), options: [...OPTIONS], urgency: "high",
  }, { as: "agent", actor: { kind: "session", id: writer.sessionId } });
  const seeded = { askId: ask.id, issueKey: issue.key, artifactId: issue.primary_artifact_id };
  const before = (await askNow(ask.id)).question;
  const envoySends = (await getSentMessages()).length;
  await setModelRules([
    rewriteRule(await keptRewrite(ask.id, (q) => q.replace(QUESTION, refined)), { contains: answer }),
    { contains: sidePrompt, reply: { held: true, text: answer } },
    rewriteRule(await keptRewrite(ask.id)),
  ]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    await hand.grab();
    const accepted = page.waitForResponse((r) => r.request().method() === "POST" &&
      new URL(r.url()).pathname === `/api/v1/asks/${ask.id}/rewrites`);
    await page.keyboard.press("r");
    expect((await accepted).status()).toBe(202);
    await expect(hand.question).toContainText(REWRITTEN, { timeout: 20_000 });
    await expect.poll(async () => (await modelRequests()).filter((r) => r.text.includes(sidePrompt)).map((r) => r.text))
      .toEqual([expect.stringContaining(fact)]);
    expect(await rewriteCalls()).toHaveLength(1);
    await releaseModelCalls();
    await expect(hand.question).toContainText(refined, { timeout: 20_000 });
    const calls = await rewriteCalls();
    expect(calls).toHaveLength(2);
    expect(calls[1]?.text).toContain(answer);
    expect(editsOf(await getIssueEvents(issue.key), ask.id).map((e) => e.payload.rewrite?.agent_answer)).toEqual([false, true]);
    expect((await askNow(ask.id)).rewrite?.original.body).toBe(before);
    expect(await writer.head()).toBe(head);
    expect(await getSentMessages()).toHaveLength(envoySends);
  } finally {
    await releaseModelCalls();
    await alice.close();
  }
});
