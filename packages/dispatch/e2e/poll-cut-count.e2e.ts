/** @stack real the count reads answer the server's own rule over the seeded asks, the credential
 *  request is the fake broker's pending one, the unread thread is the server's, and a new ask
 *  reaches the open page as the live socket's event */
import { writer } from "./agent-name";
import { createAsk, createComment, createIssue, createIssueArtifact, createProject } from "./api";
import { needsYouCards } from "./editor";
import { setPendingCredentialRequests } from "./fake-broker-helpers";
import { seedCommentThread, sidebarInbox } from "./inbox-threads";
import { watchFrameTexts } from "./live-socket-watch";
import { expect, test } from "./test";
import { asUser } from "./users";
import { describeReads, INBOX, INBOX_COUNT, recordWireReads } from "./wire-reads";

// The findings on the Inbox read and on the count read's answer are soft, so a failing run still
// reads every number this row states.

const asker = writer("poll-cut-count-asker", "Asker");

async function seedCounts() {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "SIDE", name: "Side" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The counted passage.",
    title: "Counted asks",
  });
  const notes = await createIssueArtifact(issue.key, {
    content: "A noted passage that the margin names.\n",
    name: "notes.md",
  });
  const unanchored = await createAsk(issue.key, { question: "Which way do we ship?" }, asker);
  const anchored = await createAsk(
    issue.key,
    {
      anchor: { artifact: notes.artifact.slug, quote: "noted passage" },
      question: "Is this note still true?",
    },
    asker
  );
  await createComment(issue.key, { ask_id: anchored.id, body: "Checking with the owner." });
  const bobs = await createIssue({ project: "CORE", title: "Bob's release" }, { login: "bob" });
  await createAsk(bobs.key, { question: "Does Bob sign off?" }, asker);
  const side = await createIssue({ project: "SIDE", title: "Side work" });
  await createAsk(side.key, { question: "Which day suits?" }, asker);
  await seedCommentThread(side.key, "Is the side work done?", "Done, and tested.");
  await setPendingCredentialRequests([
    {
      approve_url: "https://secrets.internal.example/approve/record-count",
      approver: "alice",
      dispatch_scopes: null,
      identifiers: ["COUNT_API_KEY"],
      kind: "agent_secret",
      reason: "",
      record_id: "record-count",
      requested_at: new Date().toISOString(),
      session: { enrollment: null, request: null },
    },
  ]);
  return { anchored: anchored.id, issue: issue.key, unanchored: unanchored.id };
}

// SLOW(>=2s): two projects' asks, a document, a thread and a credential request seeded, the issue
// page and the project page loaded, and an ask written and its event awaited.
test("the sidebar's number, the margin's open asks and the project's pill read no Inbox, and the number rises on an ask's event", async ({
  browser,
}) => {
  const seed = await seedCounts();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 800, width: 1280 });
    const frames = watchFrameTexts(page);
    const reads = await recordWireReads(page);
    await page.goto(`/issues/${seed.issue}/spec`);

    await expect(sidebarInbox(page), "step 2: the sidebar's number").toHaveText(/^Inbox\s*4$/);
    await expect
      .poll(
        () =>
          needsYouCards(page).evaluateAll((cards) =>
            cards.map((card) => card.getAttribute("data-margin-item"))
          ),
        { message: "step 2: the margin's open asks, in order" }
      )
      .toEqual([seed.unanchored, seed.anchored]);
    await reads.settle([INBOX, INBOX_COUNT]);
    expect
      .soft(describeReads(reads.sent(INBOX)), `step 2: requests to ${INBOX} on the issue page`)
      .toBe("none");
    const [counted] = reads.answers(INBOX_COUNT).filter((read) => read.status === 200);
    expect
      .soft(
        counted,
        `UNKNOWN: step 2: no 200 answer on ${INBOX_COUNT} was recorded; sent:\n${describeReads(reads.sent(INBOX_COUNT))}`
      )
      .toBeDefined();
    if (counted !== undefined) {
      console.log(`c-count step 2: the count read\n${describeReads([counted])}`);
      // The two open questions waiting on alice (the anchored one waits on its agent, since she
      // replied last), and the side thread's unread reply; the credential request is the shell's.
      expect.soft(await reads.body(counted), "step 2: the count read's body").toMatchObject({
        counts: { asks_waiting: 2, needs_you: 3, threads_unread: 1 },
        items: [],
      });
      expect.soft(counted.bytes, "step 2: the count read's wire bytes").toBeLessThan(1024);
    }

    // Count reads do not poll, so only the event can move the number.
    await page.evaluate(() => Reflect.set(window, "__pollCutCountLoad", true));
    const ask = await createAsk(seed.issue, { question: "Who takes the follow-up?" }, asker);
    await expect
      .poll(() => frames.some((frame) => frame.includes(ask.id)), {
        message: "step 3: the ask's event never reached the page",
      })
      .toBe(true);
    await expect(
      sidebarInbox(page),
      "step 3: the sidebar's number after the ask's event"
    ).toHaveText(/^Inbox\s*5$/);
    expect(
      await page.evaluate(() => Reflect.get(window, "__pollCutCountLoad")),
      "step 3: the page was loaded again"
    ).toBe(true);

    const opened = reads.mark();
    await page.goto("/projects/CORE");
    await expect(
      page.getByRole("link", { exact: true, name: "Blocked on you · 2" }),
      "step 4: the project page's Blocked on you pill"
    ).toBeVisible();
    await reads.settle([INBOX]);
    expect
      .soft(
        describeReads(reads.sent(INBOX, opened)),
        `step 4: requests to ${INBOX} on the project page`
      )
      .toBe("none");
  } finally {
    await alice.close();
  }
});
