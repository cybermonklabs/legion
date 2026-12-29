/** @stack real the server cuts the subjects and person titles, and relays the live turn. */
import { markdownWorkerThreshold } from "../web/src/features/refs/markdown-worker-threshold";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, publishAgentStreamFrame } from "./api";
import { markdownBody } from "./heavy-bodies-page";
import { inboxPane, inboxRow, selectRow } from "./inbox-pane";
import { replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { frontLiveView } from "./live-views";
import { expect, type Locator, type Page, test } from "./test";
import { type ApiRequests, expectNothingLater, watchApiRequests, watchLoad } from "./traffic";

async function seedSubjects(repeatedPiece = false) {
  await createProject({ key: "CORE", name: "Core" });
  const piece = await createIssue({ project: "CORE", title: "Piece target" });
  const whole = await createIssue({ project: "CORE", title: "Whole target" });
  const host = await createIssue({ project: "CORE", title: "Subject extents" });
  const pieceLine = `\ufeff${piece.key}${repeatedPiece ? ` cites ${piece.key}` : " ships Friday"}.`;
  const wholeLine = `\ufeff${whole.key} ships Monday.`;
  const pieceThread = await seedCommentThread(host.key, `\n${pieceLine}`, "Friday confirmed.");
  const wholeThread = await seedCommentThread(host.key, wholeLine, "Monday confirmed.");
  return { piece, pieceThread, whole, wholeThread };
}

function references(line: Locator, key: string): Locator {
  return line.locator(`[data-dispatch-ref="dispatch://${key}"]`);
}

/** The reading column's subject line: the open thread card's root turn. The card draws no
 *  subject heading, so a thread opens with its root turn, which reads the subject the list
 *  row's title reads (e2e/inbox-range-select.e2e.ts `expectThreadShown`). */
function paneSubject(page: Page, root: string): Locator {
  return inboxPane(page).locator(
    `article[data-inbox-thread-card="${root}"] [data-inbox-thread-turn="${root}"]`
  );
}

function summaryReads(traffic: ApiRequests, key: string) {
  const summary = `/api/v1/issues/${key}/summary`;
  return traffic.requests.flatMap(({ method, path }) => {
    if (method !== "GET") return [];
    if (path === summary) return [path];
    const sent = new URL(path, "http://subject-extent.test");
    if (sent.pathname !== "/api/v1/reference-reads") return [];
    return sent.searchParams.getAll("read").flatMap((read) => (read === summary ? [path] : []));
  });
}

// SLOW(>=2s): real comment threads, both Inbox subjects selected, and a settled traffic window.
test("subject extent: Inbox titles and reading-pane subjects read only the whole subject's leading key", async ({
  page,
}) => {
  const seeded = await seedSubjects();
  const traffic = await watchLoad(page);
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/");
  const piece = inboxRow(page, replyRowId(seeded.pieceThread)).locator(".dispatch-markdown");
  const whole = inboxRow(page, replyRowId(seeded.wholeThread)).locator(".dispatch-markdown");
  await expect(piece).toHaveCount(1);
  await expect(piece).toContainText("ships Friday.");
  await expect(references(piece, seeded.piece.key)).toHaveCount(0);
  await expect(whole).toHaveCount(1);
  await expect(references(whole, seeded.whole.key)).toHaveCount(1);

  await selectRow(page, replyRowId(seeded.pieceThread));
  const pieceSubject = paneSubject(page, seeded.pieceThread);
  await expect(pieceSubject).toContainText("ships Friday.");
  await expect(references(pieceSubject, seeded.piece.key)).toHaveCount(0);
  await selectRow(page, replyRowId(seeded.wholeThread));
  const wholeSubject = paneSubject(page, seeded.wholeThread);
  await expect(wholeSubject).toContainText("ships Monday.");
  await page.mouse.move(0, 0);
  await expectNothingLater(page, traffic, () =>
    expect(references(wholeSubject, seeded.whole.key)).toHaveAttribute(
      "href",
      `/issues/${seeded.whole.key}`
    )
  );
  expect(summaryReads(traffic, seeded.whole.key), "the whole subject's summary GET").toHaveLength(
    1
  );
  expect(
    summaryReads(traffic, seeded.piece.key),
    `the piece subject must not read GET /api/v1/issues/${seeded.piece.key}/summary`
  ).toEqual([]);
});

// SLOW(>=2s): real person-node titles, read once both titles draw and the load is done.
test("subject extent: the person page reads only the whole node title's leading key", async ({
  page,
}) => {
  const seeded = await seedSubjects();
  const traffic = await watchLoad(page);
  await page.goto("/people/alice");
  const nodes = page.getByRole("list", { name: "Person nodes" });
  const piece = nodes.getByRole("listitem").filter({ hasText: "ships Friday." });
  const whole = nodes.getByRole("listitem").filter({ hasText: "ships Monday." });
  await expect(piece).toHaveCount(1);
  await expect(references(piece, seeded.piece.key)).toHaveCount(0);
  await expect(whole).toHaveCount(1);
  await expectNothingLater(page, traffic, () =>
    expect(references(whole, seeded.whole.key)).toHaveAttribute(
      "href",
      `/issues/${seeded.whole.key}`
    )
  );
  expect(summaryReads(traffic, seeded.whole.key), "the whole title's summary GET").toHaveLength(1);
  expect(
    summaryReads(traffic, seeded.piece.key),
    `the piece title must not read GET /api/v1/issues/${seeded.piece.key}/summary`
  ).toEqual([]);
});

test("pending extent: a live whole text links a key past its byte order mark before its parse answers", async ({
  page,
  context,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const target = await createIssue({ project: "CORE", title: "Pending target" });
  await setLiveSessions([THREAD_SESSION]);
  const text = `\ufeff${target.key} ${"pending ".repeat(markdownWorkerThreshold)}`;
  await publishAgentStreamFrame(
    THREAD_SESSION.session_id,
    {
      frames: [
        {
          kind: "message",
          message: {
            at: 1_000,
            id: "pending-whole-text",
            parts: [{ text, type: "text" }],
            role: "assistant",
            streaming: false,
          },
          seq: 1,
          v: 1,
        },
      ],
      session_id: THREAD_SESSION.session_id,
      v: 1,
    },
    "replay"
  );
  const release = Promise.withResolvers<void>();
  let held = 0;
  await context.route(/markdown-parse\.worker[^/]*\.js(\?.*)?$/, async (route) => {
    held += 1;
    await release.promise;
    await route.continue().catch(() => undefined);
  });
  const traffic = watchApiRequests(page);
  try {
    await page.goto(`/agents/${THREAD_SESSION.session_id}/live`);
    const turn = frontLiveView(page).getByTestId("agent-message-assistant");
    await expect(turn).toHaveCount(1);
    const body = markdownBody(turn);
    await expect(body).toHaveAttribute("data-markdown-pending", "true");
    await expect.poll(() => held, { message: "the real parse worker's chunk is held" }).toBe(1);
    await expect.poll(() => summaryReads(traffic, target.key).length).toBe(1);
    await expect
      .poll(
        () =>
          body.evaluate((element) => ({
            pending: element.getAttribute("data-markdown-pending"),
            startsWithMark: element.textContent?.startsWith("\ufeff"),
            linked: element.querySelector("a[data-dispatch-ref]")?.getAttribute("href") ?? null,
          })),
        { message: `the pending whole text must link ${target.key} after its byte order mark` }
      )
      .toEqual({ pending: "true", startsWithMark: true, linked: `/issues/${target.key}` });
  } finally {
    release.resolve();
  }
});

// SLOW(>=2s): a refused engine chunk exhausts the page's real reload budget before literal
test("literal fallback extent: an unavailable engine links a whole subject's leading key and only a piece's later key", async ({
  page,
  context,
}) => {
  const seeded = await seedSubjects(true);
  let refused = 0;
  await context.route("**/assets/lib-headless-*.js", async (route) => {
    refused += 1;
    await route.abort();
  });
  const traffic = await watchLoad(page);
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/", { waitUntil: "commit" });
  const piece = inboxRow(page, replyRowId(seeded.pieceThread)).locator(".dispatch-markdown");
  const whole = inboxRow(page, replyRowId(seeded.wholeThread)).locator(".dispatch-markdown");
  await expect(piece).toHaveAttribute("data-markdown-fallback", "true");
  await expectNothingLater(page, traffic, () =>
    expect(whole).toHaveAttribute("data-markdown-fallback", "true")
  );
  await expect
    .poll(() => refused, { message: "the page refused the engine chunk" })
    .toBeGreaterThan(0);
  await expect(references(piece, seeded.piece.key)).toHaveCount(1);
  await expect
    .soft(
      references(whole, seeded.whole.key),
      "the literal whole subject must link its leading key"
    )
    .toHaveCount(1);
  await selectRow(page, replyRowId(seeded.pieceThread));
  const pieceSubject = paneSubject(page, seeded.pieceThread);
  await expect(pieceSubject.locator("[data-markdown-fallback]")).toHaveCount(1);
  await expect(references(pieceSubject, seeded.piece.key)).toHaveCount(1);
  await expect(references(pieceSubject, seeded.piece.key)).toHaveAttribute(
    "href",
    `/issues/${seeded.piece.key}`
  );
  await selectRow(page, replyRowId(seeded.wholeThread));
  const wholeSubject = paneSubject(page, seeded.wholeThread);
  await expect(wholeSubject.locator("[data-markdown-fallback]")).toHaveCount(1);
  await expect
    .soft(
      references(wholeSubject, seeded.whole.key),
      "the literal whole pane subject must link its leading key"
    )
    .toHaveAttribute("href", `/issues/${seeded.whole.key}`);
  await page.mouse.move(0, 0);
  await expectNothingLater(page, traffic, () =>
    expect(wholeSubject.locator("[data-markdown-fallback]")).toHaveCount(1)
  );
  expect(
    summaryReads(traffic, seeded.piece.key).length,
    "the piece's later key starts a summary GET"
  ).toBeGreaterThan(0);
  expect(
    summaryReads(traffic, seeded.whole.key).length,
    "the whole key starts a summary GET"
  ).toBeGreaterThan(0);
});
