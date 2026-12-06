/** @stack real the count reads answer the server's own rule over the seeded asks, the credential
 *  request is the fake broker's pending one, the unread thread is the server's, and a new ask
 *  reaches the open page as the live socket's event */
import { writer } from "./agent-name";
import { createAsk, createComment, createIssue, createIssueArtifact, createProject } from "./api";
import { needsYouCards } from "./editor";
import { setPendingCredentialRequests } from "./fake-broker-helpers";
import { seedCommentThread, sidebarInbox } from "./inbox-threads";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";
import { describeReads, recordWireReads } from "./wire-reads";

// c-count (dispatch://INFRA-8052, the Verification document), steps 2 to 4: the sidebar draws its
// one number from the count read (`GET /api/v1/me/asks/waiting-count`, whose body is the number
// alone) plus the credential requests that wait on the reader and the unread threads; the margin
// draws its owner's open asks from the issue's own ask list; and the project page's Blocked on you
// pill reads the project's count read. No page of the three reads `GET /api/v1/inbox`.
//
// The seed and what each surface shows for it, the same at the base, which read the whole Inbox
// for each of them:
// - CORE, alice's project, holds the issue the row opens. On it a session asked an unanchored
//   question, which waits on alice, and a question anchored to the issue's other document,
//   `notes.md`, which alice answered in its thread, so it waits on the session. The margin lists
//   both, the one whose turn is alice's first (the Inbox's order). An issue of bob's holds a
//   question that waits on bob: no count of alice's holds it.
// - SIDE, alice's project, holds a question that waits on alice, and a comment thread alice
//   started that a session answered, unread.
// - The fake broker holds a credential request that waits on alice.
// So two questions wait on alice, and the sidebar draws 2 + 1 + 1 = 4. A new question on the
// opened issue raises it to 5 on its event, and CORE's pill counts that one and the unanchored
// one: 2.
//
// At the base the issue page and the project page read `GET /api/v1/inbox` (the sidebar, the
// margin and the pill each read it), so step 2 and step 4 each find a request there, and no count
// read answers in step 2 (UNKNOWN). Those findings are soft, so the base run still reads every
// number this row states and fails on them alone.

const INBOX = "/api/v1/inbox";
const WAITING_COUNT = "/api/v1/me/asks/waiting-count";
/** The session every question of the seed is written by. */
const asker = writer("poll-cut-count-asker", "Asker");

/** The seed above; answers the keys and ids the steps read. */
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

/** Every frame the page's live socket brings from now on, as text. */
function watchFrames(page: Page): string[] {
  const frames: string[] = [];
  page.on("websocket", (socket) => {
    socket.on("framereceived", ({ payload }) => {
      frames.push(typeof payload === "string" ? payload : payload.toString("utf8"));
    });
  });
  return frames;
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
    const frames = watchFrames(page);
    const reads = await recordWireReads(page);
    await page.goto(`/issues/${seed.issue}/spec`);

    // (2) The sidebar's number, the margin's open asks in order, no Inbox read, and the count read
    // answering the number alone.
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
    await reads.settle([INBOX, WAITING_COUNT]);
    expect
      .soft(describeReads(reads.sent(INBOX)), `step 2: requests to ${INBOX} on the issue page`)
      .toBe("none");
    const [counted] = reads.answers(WAITING_COUNT).filter((read) => read.status === 200);
    expect
      .soft(
        counted,
        `UNKNOWN: step 2: no 200 answer on ${WAITING_COUNT} was recorded; sent:\n${describeReads(reads.sent(WAITING_COUNT))}`
      )
      .toBeDefined();
    if (counted !== undefined) {
      console.log(`c-count step 2: the count read\n${describeReads([counted])}`);
      expect.soft(await reads.body(counted), "step 2: the count read's body").toEqual({ count: 2 });
      expect.soft(counted.bytes, "step 2: the count read's wire bytes").toBeLessThan(1024);
    }

    // (3) A new question for alice raises the number on its event, with no reload. The count reads
    // poll nothing, so only the event can move it.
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

    // (4) The project page: no Inbox read, and its pill counts CORE's two questions waiting on
    // alice.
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
