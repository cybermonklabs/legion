/** @stack real the server lists the seeded asks and threads, answers the reader's thread read once
 *  the row's route lets it through, and writes the live event of a session's new reply that makes
 *  the page read the reader's threads again */
import { setLiveSessions } from "./agents";
import { createAsk, createComment, createIssue, createProject } from "./api";
import { inboxList, selectedRow, selectRow } from "./inbox-pane";
import { emptyState } from "./inbox-search";
import {
  agentRowId,
  asSession,
  holdReadMarks,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { READING_PANE_WIDTH } from "./reading-pane";
import { answeredPost, refusePosts, WRITE_REFUSED } from "./sends";
import { expect, type Page, test } from "./test";

const REFUSED_TEXT = "Could not load your replies.";

const VIEWS = ["/", "/?type=reply", "/?type=agent", "/replies"] as const;
type View = (typeof VIEWS)[number];

interface Seeded {
  readonly asks: readonly string[];
  readonly agents: readonly string[];
  readonly replies: readonly string[];
  readonly thread: { readonly issueKey: string; readonly rootId: string };
}

async function seed(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const asks: string[] = [];
  for (const title of ["Lease handover", "Retry budget", "Quota ceiling"]) {
    const issue = await createIssue({ project: "CORE", title });
    const ask = await createAsk(
      issue.key,
      { question: `${title}: what is the rule?` },
      asSession()
    );
    asks.push(ask.id);
  }
  const audit = await createIssue({ project: "CORE", title: "Audit clock" });
  const auditRoot = await seedCommentThread(
    audit.key,
    "Please fix the flaky clock test.",
    "Done: the clock test is green."
  );
  const digest = await createIssue({ project: "CORE", title: "Weekly digest" });
  const digestRoot = await seedCommentThread(
    digest.key,
    "When does the digest go out?",
    "Mondays at nine."
  );
  const agents = [
    await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] }),
    await seedAgentThread({ body: "Is the mirror caught up?", replies: ["Caught up."] }),
  ];
  return {
    agents: agents.map(agentRowId),
    asks,
    replies: [auditRoot, digestRoot].map(replyRowId),
    thread: { issueKey: audit.key, rootId: auditRoot },
  };
}

function listedRows(view: View, seeded: Seeded): { refused: string[]; answered: string[] } {
  switch (view) {
    case "/":
      return {
        answered: [...seeded.asks, ...seeded.replies, ...seeded.agents].sort(),
        refused: [...seeded.asks].sort(),
      };
    case "/?type=agent":
      return { answered: [...seeded.agents].sort(), refused: [] };
    case "/?type=reply":
    case "/replies":
      return { answered: [...seeded.replies].sort(), refused: [] };
  }
}

async function listState(page: Page) {
  const list = inboxList(page);
  const [empty, refused, rows] = await Promise.all([
    emptyState(page).allInnerTexts(),
    list.getByRole("alert").filter({ hasText: REFUSED_TEXT }).isVisible(),
    drawnIds(list),
  ]);
  return { empty, refused, rows: rows.sort() };
}

for (const view of VIEWS) {
  // SLOW(>=2s): seeds three asks and four threads, then waits out the refused read's two retries
  test(`a refused thread read on ${view} says the replies could not load, and a later read draws them`, async ({
    page,
  }) => {
    const seeded = await seed();
    const rows = listedRows(view, seeded);
    let inboxReads = 0;
    try {
      await page.route(
        (url) => url.pathname === "/api/v1/me/replies",
        async (route) => {
          const url = new URL(route.request().url());
          if (url.searchParams.get("state") === "inbox") inboxReads += 1;
          await route.fulfill({
            body: '{"code":"TEST_REFUSED","error":"test refusal"}',
            contentType: "application/json",
            status: 500,
          });
        }
      );
      await page.goto(view);
      await expect
        .poll(() => listState(page), {
          message: `${view}: a refused thread read says so, draws no empty state, keeps the asks`,
        })
        .toEqual({ empty: [], refused: true, rows: rows.refused });
      expect(inboxReads, "the refused thread reads").toBeGreaterThanOrEqual(3);

      await page.unrouteAll({ behavior: "ignoreErrors" });
      await createComment(
        seeded.thread.issueKey,
        { body: "The clock test stayed green overnight.", reply_to: seeded.thread.rootId },
        asSession()
      );
      await expect
        .poll(() => listState(page), {
          message: `${view}: a thread read that answers draws the threads and takes the line away`,
        })
        .toEqual({ empty: [], refused: false, rows: rows.answered });
    } finally {
      await page.unrouteAll({ behavior: "ignoreErrors" });
    }
  });
}

// SLOW(>=2s): seeds three asks and four threads, waits out the refused read's two retries, and
test("a refused thread read keeps its line through a refused dismiss whose rollback lands while a read is out and a dismiss that cancels that read", async ({
  page,
}) => {
  const seeded = await seed();
  const [audit, digest] = seeded.replies;
  if (audit === undefined || digest === undefined) throw new Error("the seed wrote no Reply rows");
  const both = [audit, digest].sort();
  const held = Promise.withResolvers<void>();
  let holding = false;
  let inboxReads = 0;
  try {
    await page.setViewportSize({ height: 900, width: READING_PANE_WIDTH });
    await holdReadMarks(page);
    await page.goto("/?type=reply");
    await expect.poll(() => listState(page)).toEqual({ empty: [], refused: false, rows: both });
    await page.route(
      (url) => url.pathname === "/api/v1/me/replies",
      async (route) => {
        if (new URL(route.request().url()).searchParams.get("state") !== "inbox") {
          await route.fallback();
          return;
        }
        inboxReads += 1;
        if (holding) await held.promise;
        await route
          .fulfill({
            body: '{"code":"TEST_REFUSED","error":"test refusal"}',
            contentType: "application/json",
            status: 500,
          })
          .catch(() => undefined);
      }
    );
    const refuseDismisses = await refusePosts(page, "**/api/v1/me/inbox/dismiss");

    await createComment(
      seeded.thread.issueKey,
      { body: "The clock test stayed green overnight.", reply_to: seeded.thread.rootId },
      asSession()
    );
    await expect.poll(() => listState(page)).toEqual({ empty: [], refused: true, rows: both });
    expect(inboxReads, "the refused thread reads").toBeGreaterThanOrEqual(3);

    await selectRow(page, digest);
    const firstDismissSent = page.waitForRequest(
      (request) =>
        request.method() === "POST" &&
        new URL(request.url()).pathname === "/api/v1/me/inbox/dismiss"
    );
    await page.locator(`[data-inbox-dismiss="${digest}"]`).first().click();
    await page.mouse.move(0, 0);
    await firstDismissSent;
    await expect.poll(() => listState(page)).toEqual({ empty: [], refused: true, rows: [audit] });
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", audit);

    holding = true;
    const readsBefore = inboxReads;
    await createComment(
      seeded.thread.issueKey,
      { body: "The clock test also passed on the slow runner.", reply_to: seeded.thread.rootId },
      asSession()
    );
    await expect(
      page.getByText("The clock test also passed on the slow runner.").first()
    ).toBeVisible();

    const firstRefused = answeredPost(page, "/api/v1/me/inbox/dismiss", WRITE_REFUSED.status);
    refuseDismisses();
    await firstRefused;
    await expect(page.locator("[data-inbox-dismiss-refused]")).toContainText(WRITE_REFUSED.error);
    await expect.poll(() => inboxReads).toBeGreaterThan(readsBefore);
    await expect.poll(() => listState(page)).toEqual({ empty: [], refused: true, rows: both });

    await selectRow(page, audit);
    const secondRefused = answeredPost(page, "/api/v1/me/inbox/dismiss", WRITE_REFUSED.status);
    await page.locator(`[data-inbox-dismiss="${audit}"]`).first().click();
    await page.mouse.move(0, 0);
    await secondRefused;
    await expect(page.locator("[data-inbox-dismiss-refused]")).toContainText(WRITE_REFUSED.error);
    await expect
      .poll(() => listState(page), {
        message: "a read given up after a write by hand and a refused dismiss keep the line",
      })
      .toEqual({ empty: [], refused: true, rows: both });
  } finally {
    held.resolve();
    await page.unrouteAll({ behavior: "ignoreErrors" });
  }
});
