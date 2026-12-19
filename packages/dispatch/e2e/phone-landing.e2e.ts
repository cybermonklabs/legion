/** @stack real each row holds a conversation read open and continues it to a server */
import { createAsk, createComment, createIssue, createMessage, createProject } from "./api";
import { issueLandingWithout, LANDING_PATH } from "./landing";
import { boxesApart } from "./layout";
import { type BrowserContext, expect, type Locator, type Page, type Route, test } from "./test";
import { asUser } from "./users";

// The iPhone 13 viewport INFRA-95 measured the landing fault at. At the `phone` layout
// `phone-conversation.e2e.ts` uses (390x844) the composer's top sits near y603, below a newest
// turn left at y≈515 at the top of the page, so a landing row could not fail there.
const iphone = { height: 664, width: 390 };
const session = {
  actor: { kind: "session" as const, id: "e2e-phone-landing" },
  as: "agent" as const,
};

/** Seeds project CORE and an issue titled `title` whose Conversation holds one ask, one root
 *  comment, 8 older messages and then the newest message. The newest is created last, so it is
 *  newer than every ask and comment: a held or failing asks read cannot change which
 *  conversation is newest, only whether the list is on the page yet. */
async function seedConversation(title: string) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title });
  await createAsk(issue.key, { question: "Which landing should the reader get?" }, session);
  await createComment(issue.key, { body: "A root comment under the ask" });
  for (let index = 0; index < 8; index += 1) {
    await createMessage(issue.key, { body: `Older message ${index}` }, session);
  }
  const newest = await createMessage(issue.key, { body: "The newest message lands here" }, session);
  return { issue, newest };
}

/** Matches the Conversation's asks read for `issueKey`: the asks endpoint with `thread=1`. */
function asksThreadRead(issueKey: string): (url: URL) => boolean {
  return (url) =>
    url.pathname === `/api/v1/issues/${issueKey}/asks` && url.searchParams.get("thread") === "1";
}

/** The newest message's turn in the Conversation's list. */
function newestTurn(page: Page, messageId: string): Locator {
  return page.locator(`ol[aria-label="Conversation turns"] [data-turn="message:${messageId}"]`);
}

/** A new page in `context` at the `iphone` viewport. */
async function openPhonePage(context: BrowserContext): Promise<Page> {
  const page = await context.newPage();
  await page.setViewportSize(iphone);
  return page;
}

/** Waits until `card` has finished rendering: visible, then its rect unchanged over 10
 *  consecutive frames, sampled in the page so the whole stillness costs one round trip rather
 *  than one per sample. It only samples: nothing here scrolls, focuses, taps or hovers, so where
 *  the page put the card is where it is measured. */
async function settle(card: Locator, label: string): Promise<void> {
  await expect(card, `${label}: the newest card`).toBeVisible({ timeout: 20_000 });
  // The page function waits in the page until the box holds still or its deadline passes, so
  // the answer is that wait's own verdict.
  const never = await card.evaluate(
    (element) =>
      new Promise<string | null>((resolve) => {
        const deadline = Date.now() + 20_000;
        let last = "";
        let unchanged = 0;
        const sample = () => {
          const rect = JSON.stringify(element.getBoundingClientRect());
          unchanged = rect === last ? unchanged + 1 : 0;
          last = rect;
          if (unchanged >= 10) resolve(null);
          else if (Date.now() > deadline) resolve(last);
          else requestAnimationFrame(sample);
        };
        sample();
      })
  );
  if (never !== null) {
    throw new Error(
      `${label}: the newest card's box never held still for 10 frames within 20 s (last ${never})`
    );
  }
}

/** Where the page has the newest card now, measured once: whether it is wholly on screen, and
 *  whether it shares no point with the docked composer. */
async function landing(
  page: Page,
  card: Locator
): Promise<{ apart: boolean; inView: boolean; where: string }> {
  // Every caller settled the card first, visible and still, so its box is there.
  const box = await card.boundingBox();
  const docked = page.getByRole("form", { name: "Comment composer" });
  await expect(docked).toBeVisible();
  // The wait above drew the docked composer, and a drawn element has a box, so it is there.
  const composer = await docked.boundingBox();
  const view = await page.evaluate(() => ({
    height: window.innerHeight,
    scrollY: window.scrollY,
    width: window.innerWidth,
  }));
  if (box === null) throw new Error("expected the newest card to have a box");
  if (composer === null) throw new Error("expected the docked composer to have a box");
  const inView =
    box.x >= 0 &&
    box.y >= 0 &&
    box.x + box.width <= view.width &&
    box.y + box.height <= view.height;
  const apart = boxesApart(box, composer);
  const where = `the newest card at ${JSON.stringify(box)}, the composer at ${JSON.stringify(composer)}, the ${view.width}x${view.height} viewport at window.scrollY ${view.scrollY}`;
  return { apart, inView, where };
}

/** One-shot: the newest card is wholly on screen and clear of the docked composer. */
async function expectNewestInView(page: Page, card: Locator, label: string): Promise<void> {
  const { apart, inView, where } = await landing(page, card);
  expect(inView, `${label}: the newest card is not wholly in the viewport: ${where}`).toBe(true);
  expect(apart, `${label}: the newest card shares a point with the composer: ${where}`).toBe(true);
}

/** The reads the Conversation's list waits on: the issue's asks with each ask's thread, its
 *  comments, its phase handoffs and its messages. `ConversationTab` holds the list back until
 *  every read it waits on has answered (`loading`, `features/conversation/ConversationTab.tsx`),
 *  so each of these can be the one that answers last. A landing at the Conversation carries each
 *  but the comments and seeds it under the key the tab reads it by (`web/src/api/queries.ts`,
 *  `landingReadOf`, `seedIssuePage`), and a tab given one sends no request for it, so each open
 *  here is given a landing without the part it holds last (`LANDING_WITHOUT`), as a Dispatch that
 *  could not read that part answers. The tab's comments are the paged read (`conversationRead`),
 *  which no landing carries, so the tab sends it in every open; the landing's `comments` part is
 *  the issue's flat list of them. */
const READS = ["asks", "comments", "handoffs", "messages"] as const;

/** One of the Conversation's reads (`READS`). */
type ConversationRead = (typeof READS)[number];

/** The part of the landing's issue page that carries each read the landing carries for the tab:
 *  every one but the comments. */
const LANDING_PART = {
  asks: "ask_threads",
  handoffs: "handoffs",
  messages: "messages",
} as const;

/** The parts the landing answers null in the open that holds each read last: the asks and the
 *  handoffs both where either is held (`landWithoutConversationReads`), so the other is a request
 *  of the tab's that answers first, the messages alone, so the other reads ride the landing, and
 *  none where the comments are held, which are a request of the tab's in every open. */
const LANDING_WITHOUT: Readonly<
  Record<ConversationRead, readonly (typeof LANDING_PART)[keyof typeof LANDING_PART][]>
> = {
  asks: ["ask_threads", "handoffs"],
  comments: [],
  handoffs: ["ask_threads", "handoffs"],
  messages: ["messages"],
};

/** Matches the Conversation's read `read` for `issueKey`. Its comments read is the paged one
 *  (`order=activity`), which the margin's flat list of the issue's comments, on the same path,
 *  is not: holding that one too would hold a read the Conversation does not wait on. */
function conversationRead(issueKey: string, read: ConversationRead): (url: URL) => boolean {
  if (read === "asks") return asksThreadRead(issueKey);
  if (read === "comments") {
    return (url) =>
      url.pathname === `/api/v1/issues/${issueKey}/comments` &&
      url.searchParams.get("order") === "activity";
  }
  return (url) => url.pathname === `/api/v1/issues/${issueKey}/${read}`;
}

/** Answers `page`'s landing with neither the asks with their threads nor the handoffs, as a
 *  Dispatch that could not read them answers, so the tab reads each on its own route
 *  (`issueAskThreadsQuery` and `handoffsQuery`, `web/src/api/queries.ts`): the open in which one
 *  of them can answer last, fail, or still be out when the reader leaves. Every other part of the
 *  landing is the server's own, the comments and the messages among them. */
async function landWithoutConversationReads(page: Page): Promise<void> {
  await issueLandingWithout(page, "ask_threads", "handoffs");
}

/** Opens the Conversation on a fresh page whose landing carries none of `LANDING_WITHOUT[last]`,
 *  with `last` held until the other reads that landing leaves to the tab have answered and the
 *  page has had time to place itself on what they brought, then lets `last` answer: the open the
 *  reader gets when that read is the one that answers last. */
async function openWithReadLast(
  context: BrowserContext,
  issueKey: string,
  last: ConversationRead,
  label: string
): Promise<Page> {
  const page = await openPhonePage(context);
  const without = LANDING_WITHOUT[last];
  await issueLandingWithout(page, ...without);
  // The reads the tab sends for itself in this open: its comments, and each read whose part the
  // landing leaves out; the landing carries every other.
  const sent = READS.filter((read) => read === "comments" || without.includes(LANDING_PART[read]));
  // A new page has no history entry to restore a scroll position from: it starts at the top.
  expect(
    await page.evaluate(() => ({ history: history.length, scrollY: window.scrollY })),
    `${label}: the new page before it navigates`
  ).toEqual({ history: 1, scrollY: 0 });
  // The messages the landing carries in this open, and the issue's flat list of comments it
  // carries in every open, are reads this page sends no request for: the landing that answered
  // the viewer seeded them under the keys their readers read them by (`web/src/api/queries.ts`,
  // `seedIssuePage`), before `AuthGate` drew the tab at all. This counts their routes - the flat
  // list's apart from the tab's paged read of the comments (`conversationRead`), on the same path
  // - and the landing, so that a release putting either back on a route of its own while the
  // landing carries it fails here.
  const carried = { comments: 0, landing: 0, messages: 0 };
  page.on("request", (request) => {
    if (request.method() !== "GET") return;
    const url = new URL(request.url());
    const path = url.pathname;
    if (
      path === `/api/v1/issues/${issueKey}/comments` &&
      !conversationRead(issueKey, "comments")(url)
    ) {
      carried.comments += 1;
    }
    if (path === `/api/v1/issues/${issueKey}/messages`) carried.messages += 1;
    if (path === LANDING_PATH) carried.landing += 1;
  });
  const held: Route[] = [];
  const heldRead = conversationRead(issueKey, last);
  const hold = (route: Route) => {
    held.push(route);
  };
  await page.route(heldRead, hold);
  const answered = sent
    .filter((read) => read !== last)
    .map((read) =>
      page.waitForEvent("requestfinished", {
        predicate: (request) => conversationRead(issueKey, read)(new URL(request.url())),
      })
    );
  await page.goto(`/issues/${issueKey}/conversation`);
  await Promise.all(answered);
  await expect.poll(() => held.length).toBe(1);
  // No in-page signal says the page has seen the partial data, so this fixed margin - two
  // macrotasks, two frames and 300 ms - is the defended choice; the repeat-each red against
  // the unfixed page is its proof.
  await page.evaluate(async () => {
    for (let i = 0; i < 2; i++) {
      const turn = Promise.withResolvers<void>();
      setTimeout(turn.resolve, 0);
      await turn.promise;
    }
    for (let i = 0; i < 2; i++) {
      const frame = Promise.withResolvers<void>();
      requestAnimationFrame(() => frame.resolve());
      await frame.promise;
    }
    const margin = Promise.withResolvers<void>();
    setTimeout(margin.resolve, 300);
    await margin.promise;
  });
  expect(held, `${label}: the tab made exactly one ${last} read while it was held`).toHaveLength(1);
  expect(carried.landing, `${label}: the page read the landing`).toBeGreaterThan(0);
  expect(
    carried.comments,
    `${label}: the comments rode the landing, so the page asked their flat list's route not at all`
  ).toBe(0);
  if (!sent.includes("messages")) {
    expect(
      carried.messages,
      `${label}: the messages rode the landing, so the tab asked their own route not at all`
    ).toBe(0);
  }
  await held[0]?.continue();
  // A refetch of that read after the hold is the page's own business, not this fixture's.
  await page.unroute(heldRead, hold);
  return page;
}

// INFRA-303: the Conversation's list is built from four reads - the issue's asks, comments,
// messages and phase handoffs - and shows nothing until all four answer. The first placement on
// the newest turn must not be spent while one of them is still pending: a newest message known
// from the messages read before the asks read answers otherwise lands the reader at the top of
// the page, the newest message under the docked composer, and the asks answering later changes
// nothing that brings them back. Each read is held last in turn, which is the title's claim and
// strictly more than a loop of opens hoping to meet each order: the open that holds it is given
// a landing without its part (`LANDING_WITHOUT`), as a Dispatch that could not read that part
// answers, so the tab reads it on its own route while every other read rides the landing or
// answers first. The comments are the tab's own paged read in every open, which no landing
// carries.
// SLOW(>=2s): four opens, each a fresh page because only a page with no history entry is a
// first open (`history.length` 1 above), each holding the 300 ms margin the partial-data state
// has no in-page signal for, plus the top-of-page control the fixture needs to stay honest.
// @pr: The phone Conversation's first paint: it opens on the newest message whichever of its reads answers last.
test("on a phone, the Conversation opens with its newest message in view whichever read answers last @phone @pr", async ({
  browser,
}) => {
  const { issue, newest } = await seedConversation("Landing on the newest message");
  const alice = await asUser(browser, "alice");

  try {
    let page: Page | undefined;
    for (const last of READS) {
      const label = `${last} answering last`;
      await page?.close();
      page = await openWithReadLast(alice, issue.key, last, label);
      await settle(newestTurn(page, newest.id), label);
      await expectNewestInView(page, newestTurn(page, newest.id), label);
    }

    // The fixture still hides the newest message at the top of the page, which is where the
    // fault leaves the reader; otherwise every assertion above would pass whether or not it did.
    if (page === undefined) throw new Error("expected the last open's page");
    await page.evaluate(() => window.scrollTo(0, 0));
    await settle(newestTurn(page, newest.id), "at the top of the page");
    const top = await landing(page, newestTurn(page, newest.id));
    expect(
      top.inView && top.apart,
      `the fixture no longer hides the newest message at the top of the page, so this row cannot catch the landing fault: ${top.where}`
    ).toBe(false);
  } finally {
    await alice.close();
  }
});

// A read that fails does not take the list down - the Conversation draws
// what the other reads returned and says which read failed ("Could not load the questions." for
// the asks read here) - and the first placement is spent on the newest card of what it drew,
// never on that line. When a later refetch brings the failed read without changing which
// conversation is newest, nothing else would bring the reader to it. The refetch here is TanStack
// Query's own refetch on focus: the `visibilitychange` this row dispatches on `document` bubbles
// to `window`, where its focusManager listens, and a read in error holds no data, so it is stale
// and is fetched again (`main.tsx` sets `refetchOnWindowFocus`). The live socket's gap no longer
// brings it: a drop of the tab's socket resumes the event feed, which Dispatch replays in full
// (`replay_complete` on `events_start`), so the page refreshes nothing for that gap
// (`api/event-feed.ts`). The row depends on the focus path: if a focus stops refetching a read in
// error, this row stops seeing a refetch.
test("on a phone, a Conversation whose read failed opens on its newest message once a refetch brings the list @phone", async ({
  browser,
}) => {
  const { issue, newest } = await seedConversation("Landing after a failed read");
  const alice = await asUser(browser, "alice");

  try {
    const page = await openPhonePage(alice);
    // The asks read this row fails is a request of the tab's only where its landing carries no
    // asks with their threads.
    await landWithoutConversationReads(page);
    const asksRead = asksThreadRead(issue.key);
    let failing = true;
    let failed = 0;
    await page.route(asksRead, async (route) => {
      if (!failing) {
        await route.continue();
        return;
      }
      failed += 1;
      await route.fulfill({
        body: JSON.stringify({ code: "SERVER_ERROR", error: "boom" }),
        contentType: "application/json",
        status: 500,
      });
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    // Shown once the app's own retries of the asks read have failed too.
    await expect(page.getByText("Could not load the questions.")).toBeVisible({
      timeout: 15_000,
    });
    expect(failed, "the asks read and each of its retries failed").toBeGreaterThan(0);

    failing = false;
    const answered = page.waitForResponse(
      (response) => asksRead(new URL(response.url())) && response.status() === 200
    );
    await page.evaluate(() =>
      document.dispatchEvent(new Event("visibilitychange", { bubbles: true }))
    );
    await answered;
    const newestCard = newestTurn(page, newest.id);
    await settle(newestCard, "after the refetch");
    await expectNewestInView(page, newestCard, "after the refetch");
  } finally {
    await alice.close();
  }
});

// INFRA-303: a reader who leaves the Conversation while it shows only "Loading conversation…"
// was never in the list, so coming back is a first open, not a return to a place: they land on
// the newest conversation. Returning to a tab they had scrolled still restores that scroll;
// `doc.e2e.ts` 'tab round-trips keep one document connection, the typed text, and the
// Conversation scroll position' holds that.
test("on a phone, a reader who leaves the Conversation while it loads lands on its newest message when they come back @phone", async ({
  browser,
}) => {
  const { issue, newest } = await seedConversation("Leaving while it loads");
  const alice = await asUser(browser, "alice");

  try {
    const page = await openPhonePage(alice);
    // The asks read this row holds is a request of the tab's only where its landing carries no
    // asks with their threads.
    await landWithoutConversationReads(page);
    const asksRead = asksThreadRead(issue.key);
    const held: Route[] = [];
    await page.route(asksRead, (route) => {
      held.push(route);
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByText("Loading conversation…")).toBeVisible();
    await expect.poll(() => held.length).toBe(1);

    await page.getByRole("tab", { name: "Activity" }).click();
    await expect(page.getByRole("tab", { name: "Activity" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    const answered = page.waitForResponse(
      (response) => asksRead(new URL(response.url())) && response.status() === 200
    );
    await held[0]?.continue();
    await answered;
    const newestCard = newestTurn(page, newest.id);
    // The list renders in the hidden panel before the reader comes back.
    await expect(newestCard).toBeAttached();

    await page.getByRole("tab", { name: "Conversation" }).click();
    await settle(newestCard, "back on the Conversation");
    await expectNewestInView(page, newestCard, "back on the Conversation");
  } finally {
    await alice.close();
  }
});
