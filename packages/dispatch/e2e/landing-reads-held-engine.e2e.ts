/**
 * An Inbox that opens on an unread thread draws in at most two waves of reads even when the
 * Markdown engine's chunk arrives after the landing has answered. It measures the reads and waves
 * of a cold Inbox landing against the real server, whose answers decide when each read can start,
 * which a recording cannot answer for.
 *
 * Why this row exists. The tester of dispatch://INFRA-6276 measured, on cold loads of the Inbox
 * opened on an unread comment thread whose newest reply cites an issue's spec by its
 * `dispatch://` address, three waves in 3 of 8 loads (an issue message thread: 1 of 8), with
 * nothing held. The pane draws the thread's frame and sends the reader's unread set
 * (`GET /api/v1/me/replies?issue=<KEY>&limit=200`, `useMarkThreadRead`) before the Markdown
 * engine (`@legion/proof-editor/headless`, the `lib-headless` chunk) can draw the reply's body;
 * the read that names the issue the reply cites starts only once the body is drawn, after the
 * unread set has answered. Holding the engine's chunk makes that order certain, so this row shows
 * on every run what the landing row (`e2e/landing-reads.e2e.ts`) shows only when its timing
 * happens to fall that way: a chunk that arrives after the landing's answer is an ordinary cold
 * load on a slow link. A reply that writes the bare key (`It is CORE-1.`, as the landing row's
 * do) drew in two waves in the same pod with the chunk held, so the replies here cite the spec.
 *
 * What a READ and a WAVE are is what `e2e/landing-reads.e2e.ts` says they are: a GET whose path
 * begins `/api/` or `/auth/`; a wave is a group of reads none of which starts after the first
 * response of that group arrives. The window runs from the navigation until the reply's link to
 * the cited spec is drawn with the issue's title, which the names read gives it.
 */
import type { Page, Request } from "@playwright/test";

import { setLiveSessions } from "./agents";
import { createComment, createIssue, createMessage, createProject } from "./api";
import { inboxPane } from "./inbox-pane";
import { asSession, THREAD_SESSION } from "./inbox-threads";
import { expect, test } from "./test";
import { asUser } from "./users";

/** How long the Markdown engine's chunk is held after the page asks for it. */
const ENGINE_HOLD_MS = 400;

/** The bound R9 of dispatch://INFRA-6276 sets on every landing. */
const WAVE_BOUND = 2;

interface Read {
  readonly path: string;
  respondedAt: number;
  readonly startedAt: number;
}

/** Every read the page sends, timed from `from`, as `e2e/landing-reads.e2e.ts` records them. */
function recordReads(page: Page, from: number): Read[] {
  const reads: Read[] = [];
  const pending = new Map<Request, Read>();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() !== "GET") return;
    if (!url.pathname.startsWith("/api/") && !url.pathname.startsWith("/auth/")) return;
    const read = {
      path: url.pathname + url.search,
      respondedAt: Number.POSITIVE_INFINITY,
      startedAt: performance.now() - from,
    };
    reads.push(read);
    pending.set(request, read);
  });
  page.on("response", (response) => {
    const read = pending.get(response.request());
    if (read === undefined) return;
    read.respondedAt = performance.now() - from;
    pending.delete(response.request());
  });
  return reads;
}

/** The waves of `reads`, by the rule of `wavesOf` in `e2e/landing-reads.e2e.ts`. */
function wavesOf(reads: readonly Read[]): Read[][] {
  const ordered = [...reads].sort((left, right) => left.startedAt - right.startedAt);
  const waves: Read[][] = [];
  let wave: Read[] = [];
  let firstAnswer = Number.POSITIVE_INFINITY;
  for (const read of ordered) {
    if (wave.length > 0 && read.startedAt >= firstAnswer) {
      waves.push(wave);
      wave = [];
      firstAnswer = Number.POSITIVE_INFINITY;
    }
    wave.push(read);
    firstAnswer = Math.min(firstAnswer, read.respondedAt);
  }
  if (wave.length > 0) waves.push(wave);
  return waves;
}

function waterfall(waves: readonly Read[][]): string {
  return waves
    .flatMap((wave, index) =>
      wave.map(
        (read) =>
          `  wave ${index + 1}  started ${read.startedAt.toFixed(1)} ms  answered ` +
          `${read.respondedAt.toFixed(1)} ms  GET ${read.path}`
      )
    )
    .join("\n");
}

test("an Inbox opened on an unread thread draws in at most two waves when the Markdown engine's chunk comes after the landing", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "HELD", name: "Held engine" });
  const cited = await createIssue({ project: "HELD", title: "The issue the reply cites" });
  const host = await createIssue({ project: "HELD", title: "Where the threads are" });
  const spec = `/issues/${cited.key}/spec`;

  const comment = { reader: "hattie" };
  const commentRoot = await createComment(
    host.key,
    { body: "Which issue counts it?" },
    { login: comment.reader }
  );
  const commentReply = await createComment(
    host.key,
    { body: `Answered, see dispatch://${cited.key}/spec.`, reply_to: commentRoot.id },
    asSession()
  );
  const message = { reader: "milo" };
  const messageRoot = await createMessage(
    host.key,
    { body: "Where is it measured?" },
    { login: message.reader }
  );
  const messageReply = await createMessage(
    host.key,
    { body: `Answered, see dispatch://${cited.key}/spec.`, in_reply_to: messageRoot.id },
    asSession()
  );

  const faults: string[] = [];
  const printed: string[] = [];
  for (const landing of [
    { kind: "comment thread", reader: comment.reader, reply: commentReply.id },
    { kind: "issue message thread", reader: message.reader, reply: messageReply.id },
  ]) {
    const context = await asUser(browser, landing.reader);
    try {
      await context.route("**/assets/lib-headless-*.js", async (route) => {
        const held = Promise.withResolvers<void>();
        setTimeout(held.resolve, ENGINE_HOLD_MS);
        await held.promise;
        await route.continue();
      });
      const page = await context.newPage();
      const from = performance.now();
      const reads = recordReads(page, from);
      await page.goto("/");
      await expect(
        inboxPane(page)
          .locator(`[data-inbox-thread-turn="${landing.reply}"]`)
          .locator(`a[href="${spec}"]`, { hasText: cited.title }),
        `the Inbox opened on ${landing.reader}'s ${landing.kind} never named ${cited.key}`
      ).toBeVisible();
      const until = performance.now() - from;
      const waves = wavesOf(reads.filter((read) => read.startedAt <= until));
      printed.push(
        `inbox opened on an unread ${landing.kind}, engine chunk held ${ENGINE_HOLD_MS} ms: ` +
          `${waves.flat().length} reads in ${waves.length} wave(s)\n${waterfall(waves)}`
      );
      if (waves.length > WAVE_BOUND) {
        faults.push(
          `the inbox opened on an unread ${landing.kind} took ${waves.length} waves, over the ${WAVE_BOUND}`
        );
      }
    } finally {
      await context.close();
    }
  }
  console.log(`LANDING-READS-HELD-ENGINE\n${printed.join("\n\n")}`);
  expect(faults, printed.join("\n\n")).toEqual([]);
});
