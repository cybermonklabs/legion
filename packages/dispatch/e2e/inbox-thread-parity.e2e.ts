/** @stack real scoped reads, reader authorization, stored delivery, live changes and visibility dwell need Dispatch and PostgreSQL rather than recorded answers. */
import { execFileSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { readdir, readFile, writeFile } from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import { setTimeout as pause } from "node:timers/promises";
import { isDeepStrictEqual } from "node:util";
import { shortSessionId } from "@legion/contracts";
import type { Locator, Route } from "@playwright/test";
import { BATCH_WINDOW_MS } from "../web/src/api/event-feed";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import type { LiveServerFrame } from "../web/src/api/types";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import {
  anchoredOpenDifferences,
  isThreadRegistryRead,
  type Json,
  threadRegistryHasTitle,
} from "./acceptance/inbox-thread-parity-compare";
import {
  placedRecord,
  pressRecords,
  type StagedParityRecord,
  setupRecords,
} from "./acceptance/inbox-thread-parity-stages";
import { setLiveSessions } from "./agents";
import {
  baseUrl,
  createArtifactComment,
  createComment,
  createIssue,
  createMessage,
  createProject,
  deleteComment,
  deleteMessage,
  editComment,
  editMessage,
  getComment,
  getEventLog,
  listAgentMessages,
  listMyReplies,
  patchIssue,
  putProjectDefaultRepository,
  replyToMessageDelivery,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { nextFrames } from "./frames";
import { goFile, linesOf } from "./github-snippet-sources";
import { PARITY_KINDS } from "./inbox-open-press-record";
import { inboxList, inboxPane, selectedRow, selectRow } from "./inbox-pane";
import {
  anchorToMissingBlock,
  DECISION_STATES,
  focusedThread,
  insertLegacyRow,
  MISSING_BLOCK,
  moveDecisionBlock,
  orphanAnchor,
  type ParityThread,
  type SeedKind,
  seedDecisionPair,
  seedDecisionState,
  seedThreadParity,
  threadDocument,
} from "./inbox-thread-parity-seed";
import {
  anchoredOpenGeometry,
  attachJson,
  type CacheEntry,
  cachedComments,
  enableOpenMarks,
  expandThread,
  expectNoCandidateFailures,
  holdConversationEvents,
  holdDecisionStages,
  installQueryCacheReader,
  isReadinessRead,
  logFetches,
  normalizedJson,
  openFailureStage,
  openPlacedThread,
  openThreadStages,
  ownSendReads,
  PARITY_BUILD,
  parityResultSelector,
  placedThreadSurface,
  raiseDecisionSchema,
  readAskMenu,
  readDecisionMenu,
  replyBlocks,
  type StageHooks,
  showReplyBox,
  threadSelector,
  updateDelay,
  watchBodyShown,
  watchOpenMarks,
  watchReplyView,
  watchUpdate,
  writeParity,
} from "./inbox-thread-parity-snapshot";
import {
  asSession,
  holdReadMarks,
  OTHER_SESSION,
  replyRowId,
  THREAD_SESSION,
} from "./inbox-threads";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { navigateInApp, refusePosts, WRITE_REFUSED_TEXT } from "./sends";
import { settledState, settledValue } from "./settled";
import { expect, type Page, type TestInfo, test } from "./test";
import { asUser, signIn } from "./users";

// A candidate's open that never reaches its mark or never settles its placement waits out each
// bound (`openThreadStages`) and still writes its records, which a row of five opens needs.
test.setTimeout(360_000);

/** How long the reader-switch row holds the candidate's own read of the reopened thread: past any
 *  open that completes on what the cache held, so a stale draw cannot be overtaken by the read. */
const STALE_OPEN_MS = 500;
test.use({ trace: "off" });

async function writeReply(thread: ParityThread, body: string) {
  if (thread.kind === "agent") {
    await replyToMessageDelivery(
      thread.id,
      { attempt: 1, body },
      { id: THREAD_SESSION.session_id, kind: "session" },
      { followUp: true }
    );
    const read = (await listAgentMessages(THREAD_SESSION.session_id)).find(
      (entry) => entry.message.id === thread.id
    );
    const reply = read?.replies?.find((reply) => reply.body === body);
    if (reply === undefined) throw new Error("the agent's delivery callback stored no reply");
    return reply;
  }
  if (thread.storage === "message") {
    if (thread.issue === null) throw new Error("an issue message has no issue owner");
    return createMessage(thread.issue, { body, in_reply_to: thread.id }, { login: "bob" });
  }
  const input =
    thread.storage === "ask" ? { ask_id: thread.id, body } : { body, reply_to: thread.id };
  if (thread.artifact !== null)
    return createArtifactComment(thread.artifact, input, { login: "bob" });
  if (thread.issue === null) throw new Error("a comment thread has no owner");
  return createComment(thread.issue, input, { login: "bob" });
}

async function expectBody(page: Page, body: string): Promise<void> {
  await expect(
    inboxPane(page)
      .locator("[data-inbox-thread-turn], [data-reply]")
      .getByText(body, { exact: true })
  ).toBeVisible();
}

for (const kind of PARITY_KINDS) {
  // SLOW(>=2s): twelve real thread kinds are seeded; each of the eleven whose base completes an open is read, expanded and opened under a closed owner too.
  test(`${kind}: the first completed stage retains the base's content and actions`, async ({
    page,
    context,
  }, info) => {
    const seed = await seedThreadParity(context, baseUrl);
    const thread = seed.threads[kind];
    const records: StagedParityRecord[] = [];
    try {
      await holdReadMarks(page);
      await enableOpenMarks(page);
      await page.goto("/?assignee=everyone");
      const opened = await openThreadStages(page, seed, thread);
      records.push(...setupRecords(`${kind}/open`, opened, `${kind}/first`));
      expectNoCandidateFailures(records);
      await expandThread(page, thread);
      const expanded = await placedThreadSurface(page);
      records.push(placedRecord(`${kind}/open`, expanded));
      if (thread.storage === "ask") {
        records.push({ key: `${kind}/open-menu`, evidence: { items: await readAskMenu(page) } });
      }
      const turns = expanded.surface?.turns ?? [];
      expect(turns.length, "the expanded thread cannot be an empty loading stage").toBeGreaterThan(
        1
      );
      const expected = thread.members.filter((id) => id !== thread.members[5]);
      if (thread.storage !== "ask") {
        const shown = turns.map((turn) => turn.id);
        for (const id of expected) expect(shown).toContain(seed.aliases[id]);
        expect(turns.some((turn) => /deleted/i.test(turn.text))).toBe(true);
        expect(turns.some((turn) => /edited/i.test(turn.text))).toBe(true);
      }
      if (thread.legacyRow !== undefined) {
        await sql(
          `update user_threads set read_through = '2026-01-01T00:00:00Z' where login = 'alice' and thread_id = ${sqlLiteral(thread.id)}::uuid`
        );
        await page.reload();
        const source = await openThreadStages(page, seed, thread);
        records.push(...setupRecords(`${kind}/legacy-source`, source));
        expectNoCandidateFailures(records);
        await expandThread(page, thread);
        records.push(placedRecord(`${kind}/legacy-source`, await placedThreadSurface(page)));
        const legacy = await openThreadStages(page, seed, thread, {
          row: thread.legacyRow,
          id: thread.selected,
        });
        records.push(
          ...setupRecords(`${kind}/legacy`, legacy).map((record) =>
            record.press
              ? {
                  ...record,
                  legacy: {
                    source: `${kind}/legacy-source`,
                    members: thread.subtree.map((id) => seed.aliases[id]),
                  },
                }
              : record
          )
        );
        expectNoCandidateFailures(records);
        await expandThread(page, thread, thread.selected);
        records.push({
          ...placedRecord(`${kind}/legacy`, await placedThreadSurface(page)),
          legacy: {
            source: `${kind}/legacy-source`,
            members: thread.subtree.map((id) => seed.aliases[id]),
          },
        });
        const focused = await getComment(thread.selected);
        expect((focused.replies ?? []).map((reply) => reply.id).sort()).toEqual(
          thread.subtree.slice(1).sort()
        );
      }
      if (thread.issue !== null) {
        await patchIssue(thread.issue, { status: "done" });
        await page.reload();
        const listed = (await listMyReplies({ state: "inbox" })).rows ?? [];
        const stillListed = listed.some((row) => row.thread_id === thread.id);
        if (thread.row.startsWith("reply:") && stillListed) {
          records.push(
            ...pressRecords(`${kind}/closed`, await openThreadStages(page, seed, thread))
          );
        } else {
          await expect(page.locator(`[data-inbox-row="${thread.row}"]`)).toHaveCount(0);
          records.push({
            key: `${kind}/closed`,
            evidence: { listed: stillListed },
            surface: { turns: [], actions: [], folds: [], quotes: [] },
          });
        }
      } else if (kind === "agent") {
        await setLiveSessions([]);
        await page.reload();
        records.push(...pressRecords(`${kind}/closed`, await openThreadStages(page, seed, thread)));
        await expect(page.getByTestId("agent-session-ended")).toBeVisible();
      } else {
        const table = thread.storage === "message" ? "messages" : "comments";
        await sql(
          `update ${table} set deleted_at = now(), deleted_by = author, body = '' where id = ${sqlLiteral(thread.id)}::uuid`
        );
        await page.reload();
        records.push(...pressRecords(`${kind}/closed`, await openThreadStages(page, seed, thread)));
      }
      if (thread.storage !== "ask") {
        const table = thread.storage === "message" ? "messages" : "comments";
        await sql(
          `update ${table} set deleted_at = '2026-01-01T02:00:00Z', deleted_by = author, body = '' where id = ${sqlLiteral(thread.id)}::uuid`
        );
        await page.reload();
        records.push(
          ...pressRecords(`${kind}/deleted-root`, await openThreadStages(page, seed, thread))
        );
        await expect(
          inboxPane(page).getByRole("textbox", { name: /^(Reply|Comment)$/ })
        ).toHaveCount(0);
      }
      expectNoCandidateFailures(records);
    } finally {
      await writeParity(info, records);
    }
  });
}

for (const state of DECISION_STATES) {
  // SLOW(>=2s): an issue with one decision is seeded and set in its state, and a candidate's press holds its readiness and then its document before placing the block.
  test(`decision ${state}: the early form at its mark and the placed block show the base's completed decision, its header, question, footer and menu`, async ({
    page,
    context,
  }, info) => {
    const { seed, thread, document } = await seedDecisionState(context, state);
    const key = `${thread.kind}/state/${state}`;
    const records: StagedParityRecord[] = [];
    try {
      if (state === "schema-read-only") await raiseDecisionSchema(page);
      await holdReadMarks(page);
      await enableOpenMarks(page);
      // Only a candidate reads the readiness its early form waits on; the base completes the press
      // in its placed block, which is the expected result of every stage.
      const stages =
        PARITY_BUILD === "candidate" ? await holdDecisionStages(page, thread, document) : undefined;
      await page.goto("/?assignee=everyone");
      await expect(inboxList(page).locator(`[data-inbox-row="${thread.row}"]`)).toHaveCount(1);
      records.push(
        ...pressRecords(key, await openThreadStages(page, seed, thread, undefined, stages?.hooks))
      );
      expectNoCandidateFailures(records);
      const menu = await readDecisionMenu(
        page,
        inboxPane(page).locator(`[data-dispatch-ask-block="${thread.block}"]`)
      );
      records.push(
        { key: `${key}/menu`, evidence: { items: menu } },
        { key: `${key}/early-menu`, evidence: { items: stages?.earlyMenu() ?? menu } }
      );
    } finally {
      await writeParity(info, records);
    }
  });
}

/**
 * Holds, from the page's first load, each read of the decision `thread`'s readiness sent after
 * `arm`, until its press has drawn its block, in the document the pane already draws, as the
 * selected result: the block is found before the readiness answers and draws its own card, as
 * when the editor still drawn from another decision's open finds it first. `arm` also starts a
 * watch of the pane's early stage, which `earlyDrawn` reads.
 */
async function holdReadinessUntilBlock(
  page: Page,
  thread: ParityThread,
  artifactId: string
): Promise<{ arm: () => Promise<void>; earlyDrawn: () => Promise<boolean>; hooks: StageHooks }> {
  const gate = Promise.withResolvers<void>();
  let armed = false;
  let seen = 0;
  const path = `/api/v2/artifacts/${artifactId}/blocks/${thread.block}/readiness`;
  await page.route(
    (url) => url.pathname === path,
    async (route) => {
      if (!armed || route.request().method() !== "GET") return route.fallback();
      seen += 1;
      await gate.promise;
      return route.fallback();
    }
  );
  return {
    arm: async () => {
      armed = true;
      await page.evaluate(() => {
        const host = window as Window & { __parityEarly?: boolean };
        host.__parityEarly = false;
        const look = () => {
          if (document.querySelector("[data-inbox-pane-early]") !== null) host.__parityEarly = true;
        };
        look();
        new MutationObserver(look).observe(document, {
          attributeFilter: ["data-inbox-pane-early"],
          attributes: true,
          childList: true,
          subtree: true,
        });
      });
    },
    earlyDrawn: () =>
      page.evaluate(() => (window as Window & { __parityEarly?: boolean }).__parityEarly === true),
    hooks: {
      beforeMark: async () => {
        await expect
          .poll(() => seen, { message: "the press reads its decision's readiness" })
          .toBeGreaterThan(0);
        await expect(
          inboxPane(page).locator(
            `[data-document-drawn="true"] [data-dispatch-ask-block="${thread.block}"][data-inbox-decision="${thread.id}"]`
          ),
          "with its readiness held, the drawn document holds the pressed decision's block as the result"
        ).toHaveCount(1);
        await nextFrames(page);
        gate.resolve();
      },
    },
  };
}

// SLOW(>=2s): an issue with two decisions is seeded, the first is opened until placed, and a candidate's press of the second holds its readiness until the drawn document holds its block.
test("decision: a second decision pressed in the document the pane already draws, its block found before its readiness answers, shows the base's completed decision, its header, question and footer at its mark and once placed, and its menu once placed", async ({
  page,
}, info) => {
  const {
    decoy,
    document,
    seed,
    threads: [first, second],
  } = await seedDecisionPair();
  const key = "decision/pair/second";
  const records: StagedParityRecord[] = [];
  try {
    await holdReadMarks(page);
    await enableOpenMarks(page);
    // Only a candidate reads the readiness an early form waits on; the base draws the block the
    // drawn document holds, which is the expected result of both captures.
    const held =
      PARITY_BUILD === "candidate"
        ? await holdReadinessUntilBlock(page, second, document)
        : undefined;
    // The page opens at the decoy, so neither decision is drawn before its press.
    await page.goto(`/?assignee=everyone&item=${encodeURIComponent(decoy.row)}`);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", decoy.row);
    for (const thread of [first, second])
      await expect(inboxList(page).locator(`[data-inbox-row="${thread.row}"]`)).toHaveCount(1);
    records.push(
      ...setupRecords(key, await openThreadStages(page, seed, first), "decision/pair/first")
    );
    expectNoCandidateFailures(records);
    await held?.arm();
    records.push(
      ...pressRecords(key, await openThreadStages(page, seed, second, undefined, held?.hooks))
    );
    expectNoCandidateFailures(records);
    if (held !== undefined)
      expect(
        await held.earlyDrawn(),
        "cannot decide: the pressed decision drew an early stage, so its block did not draw first"
      ).toBe(false);
    const menu = await readDecisionMenu(
      page,
      inboxPane(page).locator(`[data-dispatch-ask-block="${second.block}"]`)
    );
    records.push({ key: `${key}/menu`, evidence: { items: menu } });
  } finally {
    await writeParity(info, records);
  }
});

/** Answers each GET of `path` with `status` from the page's first load, as a server failing that
 *  read would. */
async function failReads(page: Page, path: string, status: 404 | 500): Promise<void> {
  await page.route(
    (url) => url.pathname === path,
    (route) =>
      route.request().method() === "GET"
        ? route.fulfill({
            json:
              status === 404
                ? { code: "NOT_FOUND", error: "no such object" }
                : { code: "INTERNAL", error: "unavailable" },
            status,
          })
        : route.fallback()
  );
}

/** How long a held-sync row holds each document socket's frames from the server: far past the
 *  watch's five settled frames, and under the page's own wait for its first sync
 *  (`FIRST_SYNC_WAIT_MS`, 2.5 s), after which its editor may never be built. */
const HELD_SYNC_MS = 800;

/** Holds every frame the server sends on each document socket `page` opens from now on, as a slow
 *  room would, and hands them over in order at `release`, or `afterMs` after that socket opened.
 *  `released` says whether a release has come. */
async function holdDocumentSync(
  page: Page,
  afterMs?: number
): Promise<{ release: () => void; released: () => boolean }> {
  let released = false;
  const waiting: (() => void)[] = [];
  const release = () => {
    released = true;
    for (const flush of waiting.splice(0)) flush();
  };
  await page.routeWebSocket(/\/ws\/doc\//u, (route) => {
    const server = route.connectToServer();
    const held: (string | Buffer)[] = [];
    let open = released;
    const flush = () => {
      open = true;
      for (const message of held.splice(0)) route.send(message);
    };
    if (!open) {
      waiting.push(flush);
      if (afterMs !== undefined) setTimeout(flush, afterMs);
    }
    server.onMessage((message) => {
      if (open) route.send(message);
      else held.push(message);
    });
  });
  return { release, released: () => released };
}

for (const kind of ["spec-comment", "document-comment"] as const) {
  // SLOW(>=2s): the thread fixtures are seeded, and the pane holds its undrawn document until the held sync lands.
  test(`${kind}: an anchor naming a block its drawn document lacks, with the document's first sync held, settles on the fall-back and never on the undrawn document`, async ({
    page,
    context,
  }, info) => {
    const seed = await seedThreadParity(context, baseUrl);
    const thread = seed.threads[kind];
    const records: StagedParityRecord[] = [];
    try {
      await anchorToMissingBlock(thread);
      await holdDocumentSync(page, HELD_SYNC_MS);
      await holdReadMarks(page);
      await enableOpenMarks(page);
      await page.goto("/?assignee=everyone");
      const placed = await openFailureStage(page, seed, thread);
      records.push(placedRecord(`${kind}/failed/missing-block-anchor/held-sync`, placed));
      expectNoCandidateFailures(records);
      const fallback = placed.surface?.turns.find((turn) => turn.id === "pane:fallback")?.text;
      expect(["none", undefined], "the pane settled before its fall-back drew").not.toContain(
        fallback
      );
    } finally {
      await writeParity(info, records);
    }
  });
}

// SLOW(>=2s): the thread fixtures are seeded, and the open waits out the 30 s placement bound with its document's sync never answered.
test("spec-comment: an anchor naming a block its drawn document lacks, with the document's first sync never answered, never settles its placement", async ({
  page,
  context,
}) => {
  const seed = await seedThreadParity(context, baseUrl);
  const thread = seed.threads["spec-comment"];
  await anchorToMissingBlock(thread);
  await holdDocumentSync(page);
  await holdReadMarks(page);
  await enableOpenMarks(page);
  await page.goto("/?assignee=everyone");
  // Neither build's editor is built without that sync, so no outcome is drawn: a base that never
  // settles fails its recording, and a candidate's answers with its failure.
  if (PARITY_BUILD === "base")
    await expect(openFailureStage(page, seed, thread)).rejects.toThrow(
      "the base's result never settled its placement"
    );
  else expect((await openFailureStage(page, seed, thread)).failure?.kind).toBe("no-placement");
});

// SLOW(>=2s): the thread fixtures are seeded, and the placement waits for the held sync after the candidate's mark.
test("spec-comment: with the document's first sync held, the open's early stage is recorded at its mark and its placement after the sync", async ({
  page,
  context,
}, info) => {
  const seed = await seedThreadParity(context, baseUrl);
  const thread = seed.threads["spec-comment"];
  const records: StagedParityRecord[] = [];
  try {
    // A base has no mark to release the sync at, so its hold ends on the timer.
    const sync = await holdDocumentSync(page, PARITY_BUILD === "base" ? HELD_SYNC_MS : undefined);
    await holdReadMarks(page);
    await enableOpenMarks(page);
    await page.goto("/?assignee=everyone");
    let heldAtMark: boolean | undefined;
    const opened = await openThreadStages(page, seed, thread, undefined, {
      afterMark: async () => {
        heldAtMark = !sync.released();
        sync.release();
      },
    });
    records.push(...pressRecords(`${thread.kind}/held-sync`, opened));
    expectNoCandidateFailures(records);
    if (PARITY_BUILD === "candidate") {
      expect(opened.mark?.surface, "the early stage's view is recorded at the mark").toBeDefined();
      expect(heldAtMark, "the mark came while the document could not be drawn").toBe(true);
    }
  } finally {
    await writeParity(info, records);
  }
});

/** Answers the decision's readiness read, from the page's first load, with `change` made to what
 *  the server answers for `block`, a block its document holds. */
async function rewriteReadiness(
  page: Page,
  block: string,
  change: (answer: { [key: string]: Json }) => Json
): Promise<void> {
  await page.route(isReadinessRead, async (route) => {
    const url = new URL(route.request().url());
    url.pathname = url.pathname.replace(
      /\/blocks\/[^/]+\/readiness$/,
      `/blocks/${encodeURIComponent(block)}/readiness`
    );
    const response = await route.fetch({ url: url.toString() });
    await route.fulfill({ json: change(await response.json()), response });
  });
}

/** The reads that fail and the rows that name what their document lacks, for which each
 *  document-backed kind's open is held to the base's outcome. */
const FAILURES = {
  "document-404": "a document read answered 404",
  "document-500": "a document read answered 500",
  "orphaned-anchor": "an anchor whose words were edited out of its document",
  "missing-block-anchor": "an anchor naming a block its drawn document lacks",
  "readiness-not-the-block": "a readiness answer whose node is not the decision's block",
  "document-lacks-block": "a served readiness whose block the drawn document lacks",
  "owner-500": "an owner read answered 500",
  "ask-500": "an ask read answered 500",
} as const;

const FAILURE_CASES: readonly { kind: SeedKind; failure: keyof typeof FAILURES }[] = [
  ...(["spec-comment", "document-comment", "decision", "decision-reply"] as const).flatMap((kind) =>
    (["document-404", "document-500"] as const).map((failure) => ({ kind, failure }))
  ),
  ...(["spec-comment", "document-comment"] as const).flatMap((kind) =>
    (["orphaned-anchor", "missing-block-anchor"] as const).map((failure) => ({ kind, failure }))
  ),
  { kind: "decision", failure: "readiness-not-the-block" },
  { kind: "decision", failure: "document-lacks-block" },
  ...(["spec-comment", "decision", "decision-reply"] as const).map((kind) => ({
    kind,
    failure: "owner-500" as const,
  })),
  ...(["decision", "decision-reply"] as const).map((kind) => ({
    kind,
    failure: "ask-500" as const,
  })),
];

for (const { kind, failure } of FAILURE_CASES) {
  // SLOW(>=2s): the thread fixtures are seeded, and the open waits out the failed read's retries before its pane settles.
  test(`${kind}: ${FAILURES[failure]} settles on the base's outcome, never on an unresolved stage`, async ({
    page,
    context,
  }, info) => {
    const seed = await seedThreadParity(context, baseUrl);
    const seeded = seed.threads[kind];
    const document = await threadDocument(seeded);
    let thread = seeded;
    const records: StagedParityRecord[] = [];
    try {
      if (failure === "document-404" || failure === "document-500")
        await failReads(
          page,
          `/api/v1/artifacts/${document}`,
          failure === "document-404" ? 404 : 500
        );
      else if (failure === "owner-500")
        await failReads(page, `/api/v1/issues/${seeded.issue}`, 500);
      else if (failure === "ask-500") await failReads(page, `/api/v1/asks/${seeded.id}`, 500);
      else if (failure === "orphaned-anchor") await orphanAnchor(seeded);
      else if (failure === "missing-block-anchor") await anchorToMissingBlock(seeded);
      else {
        const block = seeded.block;
        if (block === undefined) throw new Error(`${kind} has no decision block`);
        if (failure === "readiness-not-the-block") {
          await rewriteReadiness(page, block, (answer) => ({
            ...answer,
            node: { type: "paragraph", content: [{ type: "text", text: "Not the decision." }] },
          }));
        } else {
          // The row names a block the document lacks while the readiness answers as served.
          await moveDecisionBlock(seeded);
          await rewriteReadiness(page, block, (answer) =>
            JSON.parse(
              JSON.stringify(answer).replaceAll(
                JSON.stringify(block),
                JSON.stringify(MISSING_BLOCK)
              )
            )
          );
          thread = { ...seeded, block: MISSING_BLOCK };
        }
      }
      await holdReadMarks(page);
      await enableOpenMarks(page);
      await page.goto("/?assignee=everyone");
      records.push(
        placedRecord(`${kind}/failed/${failure}`, await openFailureStage(page, seed, thread))
      );
      expectNoCandidateFailures(records);
    } finally {
      await writeParity(info, records);
    }
  });
}

/** The Inbox's three layouts: the column beside the list from 1280 px (`READING_PANE_QUERY`), the
 *  reading view in place of the list below that, and a phone's below 768 px
 *  (`PHONE_VIEWPORT_QUERY`). */
const ANCHORED_LAYOUTS = [
  { layout: "desktop", viewport: { width: 1280, height: 720 } },
  { layout: "intermediate", viewport: { width: 1024, height: 768 } },
  { layout: "phone", viewport: { width: 390, height: 844 } },
] as const;

for (const kind of ["spec-comment", "document-comment"] as const) {
  for (const { layout, viewport } of ANCHORED_LAYOUTS) {
    // SLOW(>=2s): the thread fixtures are seeded, and the thread opens in a long document whose placement settles before it is measured.
    test(`${kind}: at ${layout} width the open shows the first unread reply and the comment's mark before the reader acts`, async ({
      page,
      context,
    }, info) => {
      const seed = await seedThreadParity(context, baseUrl);
      const thread = seed.threads[kind];
      const markId = (await getComment(thread.id)).comment.anchor?.mark_id;
      if (markId === undefined || markId === null)
        throw new Error(`the ${kind} fixture's comment draws no mark`);
      const key = `${kind}/anchored-open/${layout}`;
      const records: StagedParityRecord[] = [];
      try {
        await page.setViewportSize(viewport);
        await holdReadMarks(page);
        await page.goto("/?assignee=everyone");
        const placed = await openPlacedThread(page, seed, thread);
        const geometry = await anchoredOpenGeometry(page, seed, thread, markId, layout);
        records.push({
          key,
          anchoredOpen: geometry,
          ...(placed.failure === undefined ? {} : { failure: placed.failure }),
        });
        expectNoCandidateFailures(records);
        // The base has no unread placement, so its rectangles are recorded and not held to it.
        if (PARITY_BUILD === "candidate")
          expect(anchoredOpenDifferences(geometry, key)).toEqual([]);
      } finally {
        await writeParity(info, records);
      }
    });
  }
}

/** The public repository, commit and file whose lines the snippet row's links name. They are
 *  fixed, so that both builds' recordings draw the same headers. */
const SNIPPET_REPO = "acme/inbox-parity";
const SNIPPET_COMMIT = "3826a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7";
const SNIPPET_PATH = "src/first.go";

/** The snippet row's replies, each holding only a GitHub line link: alone in a paragraph, which
 *  the snippet's figure takes the place of, and alone in a tight list item, which stays around the
 *  figure. Each names lines of its own, so their figures tell them apart. */
const SNIPPET_REPLIES = [
  { shape: "paragraph", from: 10, to: 12, body: (link: string) => link },
  { shape: "list-item", from: 20, to: 22, body: (link: string) => `- ${link}` },
] as const;

// SLOW(>=2s): the thread fixtures are seeded, two snippets are read from the fake GitHub, and the thread opens twice.
test("issue-comment: replies holding only a GitHub line link, in a paragraph and in a list item, open again with the snippets' lines drawn, and the open ends at a native paint", async ({
  page,
  context,
}, info) => {
  const seed = await seedThreadParity(context, baseUrl);
  const thread = seed.threads["issue-comment"];
  await seedFakeGithub({
    [SNIPPET_REPO]: {
      branches: ["main"],
      commits: [SNIPPET_COMMIT],
      contents: "read",
      installation_id: 4900,
      source_files: { [SNIPPET_PATH]: goFile(30) },
      visibility: "PUBLIC",
    },
  });
  // The snippet route answers lines only to a reader who sees a project naming the repository.
  await createProject({ key: "SNIP", name: "Snippet source" });
  await putProjectDefaultRepository("SNIP", SNIPPET_REPO);
  const key = "issue-comment/github-snippet";
  const replies: { shape: string; id: string; lines: string[]; figure: Json }[] = [];
  for (const [index, { shape, from, to, body }] of SNIPPET_REPLIES.entries()) {
    const link = `https://github.com/${SNIPPET_REPO}/blob/${SNIPPET_COMMIT}/${SNIPPET_PATH}#L${from}-L${to}`;
    const lines = linesOf(from, to);
    const reply = await writeReply(thread, body(link));
    seed.aliases[reply.id] = `${key}/${shape}`;
    // After every seeded reply, in the order written.
    await sql(
      `update comments set created_at = '2026-01-01T00:1${index + 1}:00Z' where id = ${sqlLiteral(reply.id)}::uuid`
    );
    const query = new URLSearchParams({
      blob: `${SNIPPET_COMMIT}/${SNIPPET_PATH}`,
      from: String(from),
      to: String(to),
    });
    const answer = await context.request.get(
      `/api/v2/repositories/${SNIPPET_REPO}/snippet?${query}`
    );
    expect(await answer.json(), `the snippet route's answer to Alice for ${link}`).toMatchObject({
      snippet: { lines },
    });
    replies.push({
      shape,
      id: reply.id,
      lines,
      figure: {
        href: link,
        file: `${SNIPPET_REPO}/${SNIPPET_PATH}`,
        lines: `Lines ${from} to ${to}`,
        commit: SNIPPET_COMMIT.slice(0, 7),
        language: "go",
        code: lines.join("\n"),
      },
    });
  }
  // The replies are the only ones Alice has not read, so each open places them in view.
  await sql(
    `update user_threads set read_through = '2026-01-01T00:10:30Z', replied_at = '2026-01-01T00:1${replies.length}:00Z', last_reply_id = ${sqlLiteral(replies[replies.length - 1].id)}::uuid where thread_id = ${sqlLiteral(thread.id)}::uuid and login = 'alice'`
  );
  const figures = (id: string) =>
    inboxPane(page).locator(`[data-inbox-thread-turn="${id}"] figure[data-github-snippet]`);
  const records: StagedParityRecord[] = [];
  try {
    await holdReadMarks(page);
    await enableOpenMarks(page);
    await page.goto("/?assignee=everyone");
    await expect(selectedRow(page)).toHaveCount(1);
    // The automatic selection has landed; which row it holds decides only whether to press ours.
    if ((await selectedRow(page).getAttribute("data-inbox-row")) !== thread.row)
      await selectRow(page, thread.row);
    // The first open reads the snippets, and the page keeps the answers: the recorded open draws
    // the figures from them as each reopened body is built, before that body first paints, so the
    // open completes with the lines drawn.
    for (const { id, lines } of replies)
      await expect(figures(id).locator("pre code")).toHaveText(lines.join("\n"));
    const marks = PARITY_BUILD === "candidate" ? await watchOpenMarks(page, thread.row) : undefined;
    const opened = await openThreadStages(page, seed, thread);
    records.push(...pressRecords(key, opened));
    expectNoCandidateFailures(records);
    const drawn: { [shape: string]: Json } = {};
    for (const { shape, id } of replies) {
      drawn[shape] = await figures(id).evaluateAll((elements) =>
        elements.map((element) => {
          const part = (name: string) =>
            element.querySelector(`[data-snippet-part="${name}"]`)?.textContent ?? null;
          return {
            href: element.querySelector("figcaption a")?.getAttribute("href") ?? null,
            file: part("file"),
            lines: part("lines"),
            commit: part("commit"),
            language: element.querySelector("pre")?.getAttribute("data-language") ?? null,
            code: element.querySelector("pre code")?.textContent ?? null,
          };
        })
      );
    }
    records.push({ key: `${key}/figures`, evidence: drawn });
    expect(drawn, "each reopened reply's snippet figures").toEqual(
      Object.fromEntries(replies.map(({ shape, figure }) => [shape, [figure]]))
    );
    if (marks !== undefined) {
      // The open times only a body in view, so each figure must be in view for its mark to say
      // that the figure's body painted.
      for (const { id } of replies) await expect(figures(id)).toBeInViewport();
      const made = await marks();
      await attachJson(info, "github-snippet-open-marks", made);
      expect(
        made.map((context) => context.render_source),
        "the reopen's completed-result marks, by what timed them"
      ).toEqual(["element"]);
      for (const { shape, lines } of replies) {
        expect(
          opened.mark?.surface?.turns.find((each) => each.id === `${key}/${shape}`)?.text,
          `the ${shape} reply's turn at the open's mark`
        ).toContain(lines.join(" "));
      }
    }
  } finally {
    await writeParity(info, records);
  }
});

/** The late-byline row's reply, written by a session no seeded turn names, so that only its
 *  byline reads that session's registry entry. */
const LATE_BYLINE_REPLY =
  "The reviewer's reply, whose byline is named only once its words painted.";

/** Holds each read of the agent registry that names `session` until `release`, as the open
 *  completion rows hold it, so a byline naming that session stands unnamed meanwhile. `seen`
 *  counts the reads held or let through. */
async function holdRegistryReads(
  page: Page,
  session: string
): Promise<{ release: () => void; seen: () => number }> {
  const gate = Promise.withResolvers<void>();
  let seen = 0;
  await page.route(
    (url) => isThreadRegistryRead(url, session),
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      seen += 1;
      await gate.promise;
      return route.fallback();
    }
  );
  return { release: gate.resolve, seen: () => seen };
}

/** From the page's first script on, keeps each element Element Timing reports painted, and
 *  answers a wait until each of `scopes` holds such an element still in the page. Chromium hands
 *  an entry to every observer in one task, so the page's own open watch has judged it by the
 *  time the wait sees it. */
async function recordPaintedElements(
  page: Page
): Promise<(scopes: readonly string[]) => Promise<void>> {
  await page.addInitScript(() => {
    const painted = new WeakSet<Element>();
    Reflect.set(window, "__paintedElements", painted);
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) {
        const element: unknown = Reflect.get(entry, "element");
        if (element instanceof Element) painted.add(element);
      }
    }).observe({ buffered: true, type: "element" });
  });
  return async (scopes) => {
    await page.waitForFunction((scopes) => {
      const painted = Reflect.get(window, "__paintedElements") as WeakSet<Element>;
      return scopes.every((scope) => {
        const host = document.querySelector(scope);
        return (
          host !== null &&
          [host, ...host.querySelectorAll("*")].some((element) => painted.has(element))
        );
      });
    }, scopes);
  };
}

// SLOW(>=2s): the thread fixtures are seeded, and the open waits on a registry read held until the reply's body painted.
test("issue-comment: a session's reply whose byline is named only after its body painted opens with that name at the completed-result mark, as the base completes it", async ({
  page,
  context,
}, info) => {
  const seed = await seedThreadParity(context, baseUrl);
  const thread = seed.threads["issue-comment"];
  const key = "issue-comment/late-byline";
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  // The byline settles on the registry's title, which must differ from the name it shows unread.
  await expect
    .poll(
      async () => {
        const answer = await context.request.get(
          `/api/v1/agents/states?id=${OTHER_SESSION.session_id}`
        );
        return threadRegistryHasTitle(
          await answer.json(),
          OTHER_SESSION.session_id,
          OTHER_SESSION.title
        );
      },
      { message: "cannot decide: the agent registry never names the byline's session" }
    )
    .toBe(true);
  const reply = await createComment(
    seed.press.issue,
    { body: LATE_BYLINE_REPLY, reply_to: thread.id },
    asSession(OTHER_SESSION)
  );
  seed.aliases[reply.id] = `${key}/reply`;
  // After every seeded reply, and the only one Alice has not read, so the open places it in view.
  await sql(
    `update comments set created_at = '2026-01-01T00:11:00Z' where id = ${sqlLiteral(reply.id)}::uuid`,
    `update user_threads set read_through = '2026-01-01T00:10:30Z', replied_at = '2026-01-01T00:11:00Z', last_reply_id = ${sqlLiteral(reply.id)}::uuid where thread_id = ${sqlLiteral(thread.id)}::uuid and login = 'alice'`
  );
  const turn = `[data-inbox-thread-turn="${reply.id}"]`;
  const byline = inboxPane(page).locator(`${turn} [data-agent-name="${OTHER_SESSION.session_id}"]`);
  const records: StagedParityRecord[] = [];
  try {
    await holdReadMarks(page);
    await enableOpenMarks(page);
    const painted = PARITY_BUILD === "candidate" ? await recordPaintedElements(page) : undefined;
    const registry = await holdRegistryReads(page, OTHER_SESSION.session_id);
    // The page opens at the decoy, so the reply's byline is first drawn by the recorded open, whose
    // watch then counts its registry read among the reads placement waits for.
    await page.goto(`/?assignee=everyone&item=${encodeURIComponent(seed.press.decoy.row)}`);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.press.decoy.row);
    await expect(page.locator(seed.press.decoy.drawn)).toBeVisible();
    expect(
      registry.seen(),
      "cannot decide: the page read the byline's session before the open"
    ).toBe(0);
    const releaseOncePainted = async () => {
      await expect(byline, "cannot decide: the byline never stood unnamed").toContainText(
        shortSessionId(OTHER_SESSION.session_id)
      );
      await expect(inboxPane(page).locator(turn).getByText(LATE_BYLINE_REPLY)).toBeVisible();
      await expect
        .poll(registry.seen, { message: "cannot decide: the byline was named without its read" })
        .toBeGreaterThan(0);
      if (painted !== undefined) {
        await expect(byline, "cannot decide: the byline stands out of view").toBeInViewport();
        await expect(byline, "cannot decide: the byline never stood unsettled").toHaveAttribute(
          "data-inbox-open-naming"
        );
        await painted([
          `${turn} [data-inbox-open-body]`,
          `${turn} [data-agent-name="${OTHER_SESSION.session_id}"]`,
        ]);
      }
      // The body shown has painted two frames on, on either build; and an open that takes no hold
      // for the name ends in its entries' own task or at the sample of the frame after, so the name
      // settles only once such an open has ended.
      await nextFrames(page);
      registry.release();
    };
    const [opened] = await Promise.all([
      openThreadStages(page, seed, thread),
      releaseOncePainted(),
    ]);
    records.push(...pressRecords(key, opened));
    expectNoCandidateFailures(records);
    expect(
      (PARITY_BUILD === "candidate" ? opened.mark : opened.placed)?.surface?.turns.find(
        (each) => each.id === `${key}/reply`
      )?.text,
      "the reply's turn in the result that ends the press"
    ).toContain(OTHER_SESSION.title);
  } finally {
    await writeParity(info, records);
  }
});

for (const kind of [
  "issue-comment",
  "unanchored-document-comment",
  "answered-ask",
  "issue-message",
  "agent",
] as const) {
  // SLOW(>=2s): API writes exercise live additions, corrections or refusals, and an own send with incoming live frames held.
  test(`${kind}: stored replies, drafts and live updates remain current without a reload`, async ({
    page,
    context,
  }, info) => {
    const seed = await seedThreadParity(context, baseUrl);
    const thread = seed.threads[kind];
    const records: StagedParityRecord[] = [];
    const updates: { key: string; milliseconds: number }[] = [];
    try {
      let hold = false;
      let heldFrames = 0;
      await page.routeWebSocket(isLiveSocketUrl, (route) => {
        const server = route.connectToServer();
        server.onMessage((frame) => {
          if (hold) heldFrames += 1;
          else route.send(frame);
        });
      });
      await holdReadMarks(page);
      await enableOpenMarks(page);
      await page.goto("/?assignee=everyone");
      records.push(...setupRecords(`${kind}/own-send`, await openThreadStages(page, seed, thread)));
      expectNoCandidateFailures(records);
      const draft = `Draft for ${kind}`;
      const field = await showReplyBox(page);
      await field.fill(draft);
      const other =
        kind === "issue-comment" ? seed.threads["issue-message"] : seed.threads["issue-comment"];
      records.push(
        ...setupRecords(
          `${kind}/own-send`,
          await openThreadStages(page, seed, other),
          `${kind}/own-send/other`
        )
      );
      expectNoCandidateFailures(records);
      records.push(
        ...setupRecords(
          `${kind}/own-send`,
          await openThreadStages(page, seed, thread),
          `${kind}/own-send/reopen`
        )
      );
      expectNoCandidateFailures(records);
      await expect(await showReplyBox(page)).toHaveValue(draft);
      await (await showReplyBox(page)).fill("");
      let navigations = 0;
      page.on("framenavigated", (frame) => {
        if (frame === page.mainFrame()) navigations += 1;
      });
      await watchUpdate(page, `Live ${kind} added`);
      const added = await writeReply(thread, `Live ${kind} added`);
      let answered = Date.now();
      seed.aliases[added.id] = `${kind}/live`;
      await expectBody(page, `Live ${kind} added`);
      updates.push({ key: `${kind}/add`, milliseconds: await updateDelay(page, answered) });
      if (kind === "agent") {
        const before = await focusedThread(thread);
        await expect(
          editMessage(added.id, { body: `Live ${kind} edited` }, asSession())
        ).rejects.toThrow(/409.*NOT_AN_ISSUE_MESSAGE/);
        await expect(deleteMessage(added.id, asSession())).rejects.toThrow(
          /409.*NOT_AN_ISSUE_MESSAGE/
        );
        expect(await focusedThread(thread)).toEqual(before);
        await expectBody(page, `Live ${kind} added`);
        records.push({
          key: "agent/correction-refusals",
          evidence: {
            edit: "409 NOT_AN_ISSUE_MESSAGE",
            delete: "409 NOT_AN_ISSUE_MESSAGE",
            unchanged: true,
          },
        });
      } else {
        const writer = { login: "bob" };
        await watchUpdate(page, `Live ${kind} edited`);
        if (thread.storage === "message")
          await editMessage(added.id, { body: `Live ${kind} edited` }, writer);
        else await editComment(added.id, { body: `Live ${kind} edited` }, writer);
        answered = Date.now();
        await expectBody(page, `Live ${kind} edited`);
        updates.push({ key: `${kind}/edit`, milliseconds: await updateDelay(page, answered) });
        await watchUpdate(page, `Live ${kind} edited`, false);
        if (thread.storage === "message") await deleteMessage(added.id, writer);
        else await deleteComment(added.id, writer);
        answered = Date.now();
        await expect(
          inboxPane(page)
            .locator("[data-inbox-thread-turn], [data-reply]")
            .getByText(`Live ${kind} edited`, { exact: true })
        ).toHaveCount(0);
        updates.push({ key: `${kind}/delete`, milliseconds: await updateDelay(page, answered) });
      }
      hold = true;
      const sent = `Own ${kind} with event held`;
      await (await showReplyBox(page)).fill(sent);
      const answer = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          /\/(comments|messages)$/.test(new URL(response.url()).pathname)
      );
      await inboxPane(page)
        .getByRole("button", { name: thread.storage === "ask" ? "Reply" : "Send", exact: true })
        .click();
      const response = await answer;
      expect(response.ok()).toBe(true);
      await expectBody(page, sent);
      const stored = await focusedThread(thread);
      const text = JSON.stringify(stored);
      expect(text).toContain(sent);
      const posts = (stored.replies ?? []) as {
        body: string;
        issue_key: string | null;
        artifact_id?: string | null;
        in_reply_to?: string | null;
        reply_to?: string | null;
        ask_id?: string | null;
        target?: string | null;
        deliveries?: { delivery: string }[];
      }[];
      const post = posts.find((reply) => reply.body === sent);
      if (post === undefined) throw new Error("the focused API read did not return the sent reply");
      const actual = {
        issue: post.issue_key,
        artifact: post.artifact_id ?? null,
        parent: post.ask_id ?? post.reply_to ?? post.in_reply_to ?? null,
        target: post.target ?? null,
        delivery: post.deliveries?.at(-1)?.delivery ?? null,
      };
      expect(actual.issue).toBe(thread.issue);
      expect(actual.artifact).toBe(thread.artifact);
      if (kind !== "agent") expect(actual.parent).toBe(thread.id);
      else {
        expect(actual.target).toBe(`session:${THREAD_SESSION.session_id}`);
        expect(actual.delivery).toBe("aside");
      }
      expect(navigations).toBe(0);
      await expect.poll(() => heldFrames).toBeGreaterThan(0);
      records.push({
        key: `${kind}/own-send`,
        evidence: {
          draft,
          heldFrames: true,
          refreshed: true,
          stored: true,
          owner: normalizedJson(actual, seed.aliases),
          reloads: navigations,
        },
      });
      expectNoCandidateFailures(records);
    } finally {
      await writeParity(info, records, updates);
    }
  });
}

/** The thread shapes an own send from the Inbox reads again by the thread's own scoped read. An
 *  open decision takes no reply in its thread: its send is the question back of its answer box. */
const OWN_SEND_SHAPES = [
  { shape: "issue-comment legacy row", kind: "issue-comment", legacy: true },
  { shape: "document-comment legacy row", kind: "document-comment", legacy: true },
  { shape: "spec-comment", kind: "spec-comment", legacy: false },
  { shape: "document-comment", kind: "document-comment", legacy: false },
  { shape: "decision", kind: "decision", legacy: false },
  { shape: "decision-reply", kind: "decision-reply", legacy: false },
  { shape: "approval", kind: "approval", legacy: false },
  { shape: "issue-message", kind: "issue-message", legacy: false },
  { shape: "agent", kind: "agent", legacy: false },
] as const;

/** Whether `path`, with its query, reads `thread`'s own scoped key, opened from its legacy row
 *  where `legacy`: the selected reply's or the root's comment read, the ask's, the issue
 *  message's, or the agent conversation's, as its list or its `?root=` read. */
function readsScopedKey(thread: ParityThread, legacy: boolean, path: string): boolean {
  const url = new URL(path, "http://page");
  if (thread.kind === "agent")
    return (
      url.pathname === `/api/v1/agents/${THREAD_SESSION.session_id}/messages` &&
      [null, thread.id].includes(url.searchParams.get("root"))
    );
  if (thread.storage === "ask") return url.pathname === `/api/v1/asks/${thread.id}`;
  if (thread.storage === "message")
    return url.pathname === `/api/v1/issues/${thread.issue}/messages/${thread.id}`;
  return url.pathname === `/api/v1/comments/${legacy ? thread.selected : thread.id}`;
}

for (const { shape, kind, legacy } of OWN_SEND_SHAPES) {
  // SLOW(>=2s): the thread fixtures are seeded, and the open thread takes an own send with its incoming live frames held.
  test(`${shape}: an own send from the Inbox reads the thread's scoped key after its POST answers and before the sent body shows, with live frames held`, async ({
    page,
    context,
  }, info) => {
    test.skip(
      PARITY_BUILD === "base",
      "the base keeps no scoped read of a thread; the row holds the candidate to its own refresh"
    );
    const seed = await seedThreadParity(context, baseUrl);
    const thread = seed.threads[kind];
    if (legacy && thread.legacyRow === undefined) throw new Error(`${kind} has no legacy row`);
    const target =
      legacy && thread.legacyRow !== undefined
        ? { row: thread.legacyRow, id: thread.selected }
        : { row: thread.row, id: thread.id };
    let hold = false;
    let heldFrames = 0;
    await page.routeWebSocket(isLiveSocketUrl, (route) => {
      const server = route.connectToServer();
      server.onMessage((frame) => {
        if (hold) heldFrames += 1;
        else route.send(frame);
      });
    });
    await logFetches(page);
    await holdReadMarks(page);
    await enableOpenMarks(page);
    await page.goto("/?assignee=everyone");
    expectNoCandidateFailures(
      pressRecords(`${shape}/own-send`, await openThreadStages(page, seed, thread, target))
    );
    const sent = `Own send to the ${shape}`;
    const pane = inboxPane(page);
    const scope =
      kind === "decision" ? pane.locator(`[data-dispatch-ask-block="${thread.block}"]`) : pane;
    const box = kind === "decision" ? scope.locator("[data-ask-answer]") : await showReplyBox(page);
    await box.fill(sent);
    await watchBodyShown(page, sent);
    hold = true;
    const answer = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        /\/(comments|messages)$/.test(new URL(response.url()).pathname)
    );
    await scope
      .getByRole("button", {
        name: kind === "decision" ? "Ask back" : thread.storage === "ask" ? "Reply" : "Send",
        exact: true,
      })
      .click();
    expect((await answer).ok()).toBe(true);
    await expectBody(page, sent);
    await expect
      .poll(() => heldFrames, { message: "the send's own live frames reached the page" })
      .toBeGreaterThan(0);
    const own = await ownSendReads(page);
    await attachJson(info, "own-send-reads", { ...own, heldFrames });
    const answeredAt = own.send?.answeredAt;
    if (answeredAt === null || answeredAt === undefined)
      throw new Error("the page's own send never answered");
    const scoped = own.reads.find(
      (read) => read.calledAt >= answeredAt && readsScopedKey(thread, legacy, read.path)
    );
    expect(
      scoped,
      `a read of the thread's scoped key after its send answered, among ${own.reads.map((read) => read.path).join(", ")}`
    ).toBeDefined();
    expect(own.shownAt, "when the sent body first showed").not.toBeNull();
    expect(
      scoped?.calledAt ?? Number.POSITIVE_INFINITY,
      "the scoped read starts before the sent body shows"
    ).toBeLessThanOrEqual(own.shownAt ?? Number.NEGATIVE_INFINITY);
    if (legacy) {
      const stored = await focusedThread(thread);
      const posts = (stored.replies ?? []) as {
        body: string;
        reply_to?: string | null;
        answers?: string | null;
      }[];
      const post = posts.find((reply) => reply.body === sent);
      expect(
        { reply_to: post?.reply_to, answers: post?.answers },
        "a legacy row's send, stored against its thread's head and answering the selected reply"
      ).toEqual({ reply_to: thread.id, answers: thread.selected });
    }
  });
}

/** Records, from the page's first script on, each Element Timing entry the page receives, with
 *  the page clock's time at its arrival, each read mark the page sends (a `PUT` to one of
 *  `paths`), with the time on the browser's own clock and on the page's, and each element the
 *  dwell's own observer watches and each report it makes, with the page clock's time and whether
 *  that report has the element in view by the dwell's rule: the page's clock, which the row
 *  spends, times the mark's dwell, and the browser's times every paint. A text block of the
 *  reading pane put in with no `elementtiming`, as the base builds them, is given one before its
 *  first paint, so either build's paints are read alike. */
async function watchDwellPaints(page: Page, paths: readonly string[]): Promise<void> {
  await page.addInitScript((paths) => {
    const clock = Reflect.get(window, "__pwClock") as
      | { builtins?: { performance?: Pick<Performance, "now"> } }
      | undefined;
    const browserNow = () => clock?.builtins?.performance?.now() ?? performance.now();
    const paints: {
      element: Element | null;
      inView: boolean;
      renderTime: number;
      arrived: number;
    }[] = [];
    const marks: { browser: number; page: number }[] = [];
    const reports: { at: number; target: Element; inView: boolean }[] = [];
    const observed: Element[] = [];
    // The dwell's observer is the one `useDwell` builds with its 21 shares, and its rule for "in
    // view" is `readable` in `useDwell.ts`, both the same at either build: three-quarters of the
    // element in view, or, for one taller than the box it is read in, three-quarters of that box.
    const readableHeight = (entry: IntersectionObserverEntry) => {
      const root = entry.rootBounds?.height ?? window.innerHeight;
      for (let node = entry.target.parentElement; node !== null; node = node.parentElement) {
        if (node === document.body || node === document.documentElement) break;
        const overflow = window.getComputedStyle(node).overflowY;
        if (overflow === "visible" || overflow === "clip") continue;
        return node.clientHeight > 0 ? Math.min(root, node.clientHeight) : root;
      }
      return root;
    };
    const Native = window.IntersectionObserver;
    const inView = (entry: IntersectionObserverEntry) =>
      entry.isIntersecting &&
      (entry.intersectionRect.height >= 0.75 * entry.boundingClientRect.height ||
        entry.intersectionRect.height >= 0.75 * readableHeight(entry));
    // The row's own reading of whether `element` is in view, by that rule through an observer of
    // its own, which no product code builds.
    const inViewNow = (element: Element) =>
      new Promise<boolean>((resolve) => {
        const observer = new Native(([entry]) => {
          observer.disconnect();
          resolve(entry !== undefined && inView(entry));
        });
        observer.observe(element);
      });
    Reflect.set(window, "__dwellPaints", { inViewNow, marks, observed, paints, reports });
    // A class field or private field would be compiled to helpers outside this function, which
    // the page never receives, so the dwell's observers are kept in a set instead.
    const dwellObservers = new WeakSet<IntersectionObserver>();
    class Watched extends Native {
      constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
        const shares = options?.threshold;
        const dwell = Array.isArray(shares) && shares.length === 21 && shares.includes(0.75);
        super(
          dwell
            ? (entries, observer) => {
                for (const entry of entries) {
                  reports.push({
                    at: performance.now(),
                    target: entry.target,
                    inView: inView(entry),
                  });
                }
                callback(entries, observer);
              }
            : callback,
          options
        );
        if (dwell) dwellObservers.add(this);
      }
      override observe(target: Element): void {
        if (dwellObservers.has(this)) observed.push(target);
        super.observe(target);
      }
    }
    window.IntersectionObserver = Watched;
    type ElementEntry = PerformanceEntry & {
      element: Element | null;
      intersectionRect: DOMRectReadOnly;
      renderTime: number;
    };
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries() as ElementEntry[]) {
        const { height, width } = entry.intersectionRect;
        paints.push({
          arrived: performance.now(),
          element: entry.element,
          inView: width > 0 && height > 0,
          renderTime: entry.renderTime,
        });
      }
    }).observe({ buffered: true, type: "element" });
    const holders = "p, li, pre, h1, h2, h3, h4, h5, h6, td, th";
    new MutationObserver((records) => {
      for (const { addedNodes } of records) {
        for (const node of addedNodes) {
          if (!(node instanceof Element) || node.closest("#inbox-pane") === null) continue;
          for (const holder of [node, ...node.querySelectorAll(holders)]) {
            if (holder.matches(holders) && !holder.hasAttribute("elementtiming")) {
              holder.setAttribute("elementtiming", "parity-dwell");
            }
          }
        }
      }
    }).observe(document, { childList: true, subtree: true });
    const send = window.fetch;
    const marked = (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : undefined;
      const method = (init?.method ?? request?.method ?? "GET").toUpperCase();
      const url = new URL(request?.url ?? String(input), location.href);
      if (method === "PUT" && paths.includes(url.pathname)) {
        marks.push({ browser: browserNow(), page: performance.now() });
      }
      return send(input, init);
    };
    window.fetch = marked as typeof window.fetch;
  }, paths);
}

/** Waits two frames the browser draws, through its own `requestAnimationFrame`, which the page's
 *  clock keeps in `__pwClock.builtins`. The dwell's observer usually reports in them, but it need
 *  not: a step timed from its report waits for that report (`reportedInView`). */
function browserFrames(page: Page): Promise<void> {
  return page.evaluate(() => {
    const clock = Reflect.get(window, "__pwClock") as
      | { builtins?: { requestAnimationFrame?: typeof requestAnimationFrame } }
      | undefined;
    const frame = clock?.builtins?.requestAnimationFrame ?? requestAnimationFrame;
    const done = Promise.withResolvers<void>();
    frame(() => frame(() => done.resolve()));
    return done.promise;
  });
}

/** How many reports the dwell's observer has made so far (`watchDwellPaints`). */
function dwellReports(page: Page): Promise<number> {
  return page.evaluate(
    () => (Reflect.get(window, "__dwellPaints") as { reports: unknown[] }).reports.length
  );
}

/** Whether the dwell's observer has reported, after the first `since` reports, an element it
 *  watches inside `host` in view. While it has not, the element it watches there latest is brought
 *  into view, as a reader would: the pane's own placement can scroll the column once it is shown. */
function reportedInViewNow(host: Locator, since: number): Promise<boolean> {
  return host.evaluateAll((hosts, since) => {
    const { observed, reports } = Reflect.get(window, "__dwellPaints") as {
      observed: Element[];
      reports: { target: Element; inView: boolean }[];
    };
    const inside = (element: Element) =>
      element.isConnected && hosts.some((host) => host.contains(element));
    if (reports.slice(since).some(({ target, inView }) => inView && inside(target))) return true;
    observed.filter(inside).at(-1)?.scrollIntoView({ block: "nearest" });
    return false;
  }, since);
}

/** Waits, a frame at a time, for that report, and answers whether it came: the dwell's timer
 *  starts at it, and the page's clock runs on its own once installed, so an exposure timed against
 *  the dwell is spent from it. With no report by the deadline, `turn` is brought into view and read
 *  by the row's own observer: in view, the page watches it for no read mark, which the row's
 *  read-mark gate then decides; out of view, the row cannot place the reply at all. */
async function reportedInView(
  page: Page,
  host: Locator,
  turn: Locator,
  since: number
): Promise<boolean> {
  const deadline = Date.now() + 10_000;
  while (Date.now() < deadline) {
    // The page's reports only grow, so a report once read stays, and a miss is read again at
    // the next frame until the deadline.
    if (await reportedInViewNow(host, since)) return true;
    await browserFrames(page);
  }
  // The row's observer answers with its first record, which the browser takes at its next
  // rendering step after the scroll, and a miss throws "cannot decide" rather than give a verdict.
  const inView = await turn.evaluate((element) => {
    element.scrollIntoView({ block: "nearest" });
    const { inViewNow } = Reflect.get(window, "__dwellPaints") as {
      inViewNow: (element: Element) => Promise<boolean>;
    };
    return inViewNow(element);
  });
  if (inView) return false;
  throw new Error("cannot decide: the row could not bring the thread's reply into view");
}

/** How long, on the page's clock, the dwell's observer had held an element it watches inside
 *  `host` in view, with no report of it out of view since, when the page sent its first read
 *  mark; null where no mark went or no such report came before it. The dwell's timer starts at
 *  the first report of such a run and a report out of view cancels it, so a mark sent before one
 *  dwell of it is one sent without the dwell. */
function heldInViewAtMark(host: Locator): Promise<number | null> {
  return host.evaluateAll((hosts) => {
    const { marks, reports } = Reflect.get(window, "__dwellPaints") as {
      marks: { page: number }[];
      reports: { at: number; target: Element; inView: boolean }[];
    };
    const [mark] = marks;
    if (mark === undefined) return null;
    let start: number | undefined;
    for (const { at, target, inView } of reports) {
      if (at > mark.page) break;
      if (!hosts.some((host) => host.contains(target))) continue;
      if (!inView) start = undefined;
      else start ??= at;
    }
    return start === undefined ? null : mark.page - start;
  });
}

/** Spends `ms` of the page's clock, which runs the dwell's timer, then makes one round trip, which
 *  answers only once any read mark the timer sent has left the page. */
async function spendDwell(page: Page, ms: number): Promise<void> {
  await page.clock.runFor(ms);
  await page.evaluate(() => fetch("/api/v1/me/state").then(({ status }) => status));
}

/** How much sooner than one dwell after a paint's arrival its read mark may go on the page's clock:
 *  the dwell's observer can report the frame before the entry of the paint it saw arrives. */
const DWELL_LEAD_MS = (2 * 1000) / 60;

for (const kind of [
  "issue-comment",
  "answered-ask",
  "issue-message",
  "agent",
  "open-ask",
  "spec-comment",
  "document-comment",
  "decision",
  "decision-reply",
] as const) {
  // SLOW(>=2s): short, interrupted and sustained exposure, spent on the page's clock, exercise the base's 1,000 ms visibility dwell.
  test(`${kind}: only visible content completing its dwell is marked read`, async ({
    page,
    context,
  }, info) => {
    const seed = await seedThreadParity(context, baseUrl);
    const thread = seed.threads[kind];
    const agentRow =
      kind === "agent"
        ? ((await listMyReplies({ kind: ["agent"], state: "unread" })).rows ?? []).find(
            (row) => row.thread_id === thread.id
          )
        : undefined;
    const expectedAgent =
      agentRow?.kind === "agent" ? [...(agentRow.unread_reply_ids ?? [])].sort() : [];
    if (kind === "agent") expect(expectedAgent).toEqual(thread.members.slice(6).sort());
    const markPaths = [
      `/api/v1/me/threads/${thread.id}/read`,
      `/api/v1/me/agents/${THREAD_SESSION.session_id}/state`,
    ];
    // The dwell is a page timer (`DWELL_MS`), so the page's own clock spends it, installed before
    // the first load.
    await page.clock.install();
    await watchDwellPaints(page, markPaths);
    await page.addInitScript(() => {
      document.addEventListener("DOMContentLoaded", () => {
        const style = document.createElement("style");
        style.id = "parity-unseen";
        style.textContent = "#inbox-pane { display: none !important; }";
        document.head.append(style);
      });
    });
    const marks: Json[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (request.method() === "PUT" && markPaths.includes(path)) {
        marks.push(normalizedJson(request.postDataJSON(), seed.aliases));
      }
    });
    await page.goto(`/?assignee=everyone&item=${encodeURIComponent(thread.row)}`);
    await expect(inboxPane(page).locator(parityResultSelector(thread)).first()).toBeAttached();
    // A decision's document draws other blocks' threads below its own, so its newest reply is
    // looked for inside its own block.
    const host =
      thread.block === undefined
        ? inboxPane(page)
        : inboxPane(page).locator(parityResultSelector(thread));
    const newest = host.locator("[data-inbox-thread-turn], [data-reply]").last();
    // A mount alone must send no read mark: one dwell and 150 ms more would have sent it.
    await spendDwell(page, DWELL_MS + 150);
    const mount = structuredClone(marks);
    expect(mount).toEqual([]);
    const expose = (visible: boolean) =>
      newest.evaluate((turn, visible) => {
        const style = document.querySelector<HTMLStyleElement>("#parity-unseen");
        if (style === null) throw new Error("the hidden-stage control was not installed");
        style.disabled = visible;
        // In the column's view before the frame that first paints it, so that paint is one in
        // view: a scroll after it would move the reply in with no entry of it.
        if (visible) turn.scrollIntoView({ block: "nearest" });
      }, visible);
    // An open ask or a decision waits on its reader and is never watched (below), so its
    // observer reports nothing to wait for.
    const marksNothing = kind === "open-ask" || kind === "decision";
    const before = await dwellReports(page);
    await expose(true);
    await browserFrames(page);
    // Only this thread's own read mark counts: a document in the pane can draw other threads,
    // whose watched replies the same observer reports.
    const unreported =
      !marksNothing &&
      !(await reportedInView(
        page,
        inboxPane(page).locator(parityResultSelector(thread)),
        newest,
        before
      ));
    // The short exposure is timed from that report, so with none it is not read.
    let short: Json[] | null = null;
    if (!unreported) {
      // A third of the dwell is too short to mark: a mark sent by its end would be early.
      await spendDwell(page, Math.floor(DWELL_MS / 3));
      short = structuredClone(marks);
      expect(short).toEqual([]);
    }
    await expose(false);
    await browserFrames(page);
    // Hidden content must not complete its dwell: one dwell and 150 ms would have marked it.
    await spendDwell(page, DWELL_MS + 150);
    const hidden = structuredClone(marks);
    expect(hidden).toEqual([]);
    await expose(true);
    await browserFrames(page);
    if (!marksNothing) {
      // The dwell's timer is armed only once its observer has reported the reply, so the jump
      // repeats until the mark is sent.
      await expect
        .poll(
          async () => {
            await spendDwell(page, DWELL_MS);
            return marks.length;
          },
          { timeout: 10_000 }
        )
        .toBeGreaterThan(0);
      if (unreported) {
        throw new Error(
          "cannot decide: a read mark went with no report of the thread's reply in view, so its short exposure was never timed"
        );
      }
      const dwell = await newest.evaluate((turn) => {
        const record = Reflect.get(window, "__dwellPaints") as {
          marks: { browser: number; page: number }[];
          paints: {
            element: Element | null;
            inView: boolean;
            renderTime: number;
            arrived: number;
          }[];
        };
        return {
          marks: record.marks,
          paints: record.paints
            .filter(({ element, inView }) => inView && element !== null && turn.contains(element))
            .map(({ arrived, renderTime }) => ({ arrived, renderTime })),
        };
      });
      const [first] = dwell.marks;
      expect(first, "cannot decide: the page's record kept no read mark it sent").toBeDefined();
      const seen = dwell.paints.filter(
        ({ renderTime }) => renderTime < (first?.browser ?? Number.NEGATIVE_INFINITY)
      );
      expect(
        seen.map(({ renderTime }) => renderTime),
        `${kind}: the newest reply's paints in view before its read mark, sent at ${first?.browser}`
      ).not.toEqual([]);
      expect(
        (first?.page ?? Number.NaN) - Math.min(...seen.map(({ arrived }) => arrived)),
        `${kind}: how long on the page's clock after the newest reply's first paint in view its read mark went, against the dwell`
      ).toBeGreaterThanOrEqual(DWELL_MS - DWELL_LEAD_MS);
      // A first paint is reported once, so the paints alone cannot show a mark sent at once on a
      // later return into view; the dwell's own reports can.
      const held = await heldInViewAtMark(inboxPane(page).locator(parityResultSelector(thread)));
      expect(
        held,
        "cannot decide: the dwell's observer made no report of the thread's reply in view before its read mark"
      ).not.toBeNull();
      expect(
        held,
        `${kind}: how long on the page's clock the dwell's observer had held the thread's reply in view when its read mark went, against the dwell`
      ).toBeGreaterThanOrEqual(DWELL_MS - DWELL_LEAD_MS);
    } else {
      // An open ask or decision waits on its reader, so the server lists it in her Waiting on you
      // and never in her unread replies (`myRepliesOwner` in `api/replies.go`), the one set a read
      // mark watches (`useMarkThreadRead`): one dwell and 150 ms shows none is sent.
      await spendDwell(page, DWELL_MS + 150);
    }
    const sustained = structuredClone(marks);
    if (kind === "agent") {
      const requested = sustained
        .flatMap((mark) =>
          typeof mark === "object" &&
          mark !== null &&
          !Array.isArray(mark) &&
          Array.isArray(mark.read_replies)
            ? mark.read_replies
            : []
        )
        .map(String)
        .sort();
      const wanted = expectedAgent.map((id) => seed.aliases[id] ?? id).sort();
      expect(wanted.length).toBeGreaterThan(0);
      expect(requested).toEqual(wanted);
    } else if (marksNothing) {
      expect(sustained).toEqual([]);
    } else {
      expect(sustained).toContainEqual({ read_through: "2026-01-01T00:10:00Z" });
    }
    await writeParity(info, [
      { key: `${kind}/read`, evidence: { mount, short, hidden, sustained } },
    ]);
  });
}

for (const readerKind of ["issue-comment", "unanchored-document-comment"] as const) {
  // SLOW(>=2s): two isolated readers and the sign-in switch reuse the same owner reads before the project turns private.
  test(`${readerKind}: two readers keep focused excerpts in their own view and their own cached reads, and a reader who loses the project is answered as the base answers`, async ({
    browser,
    page,
    context,
  }, info) => {
    const seed = await seedThreadParity(context, baseUrl);
    const thread = seed.threads[readerKind];
    const blockReply = thread.blocks[0];
    const reserved = await sql(
      `with reserved as (update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"alice"}'::jsonb where kind = 'comment' and id = ${sqlLiteral(thread.id)} returning id) select id from reserved`
    );
    expect(reserved, "the reader-boundary fixture must reserve an existing parent node").toBe(
      thread.id
    );
    // Bob's own legacy row of the block reply, whose excerpt differs by reader: a scoped read of
    // it that alice's page never makes.
    await insertLegacyRow("bob", thread, blockReply, {
      repliedAt: "2026-01-01T00:10:00Z",
      lastReply: blockReply,
    });
    const legacyRow = replyRowId(blockReply);
    await expect
      .poll(async () =>
        (
          (await listMyReplies({ state: "inbox", kind: ["reply"] }, { login: "bob" })).rows ?? []
        ).some((listed) => listed.thread_id === blockReply)
      )
      .toBe(true);
    /** The excerpt `entries`, the page's cached comment reads, hold for `reply` in the read of
     *  `key`, aliased; undefined where they hold no such reply. */
    const cachedExcerpt = (entries: CacheEntry[], key: string, reply: string) => {
      const found = replyBlocks(entries.find((entry) => entry.key[1] === key)?.data ?? null).find(
        (each) => each.id === reply
      );
      return found === undefined ? undefined : normalizedJson(found.block, seed.aliases);
    };
    const focusedExcerpts: { [reader: string]: Json } = {};
    const records: StagedParityRecord[] = [];
    try {
      for (const reader of ["alice", "bob"] as const) {
        const isolated = await asUser(browser, reader);
        try {
          const tab = await isolated.newPage();
          const used = watchReplyView(tab, blockReply, seed.aliases);
          await holdReadMarks(tab);
          await enableOpenMarks(tab);
          // A participation row is stored for each reader; it does not grant access to its owner.
          await sql(`insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id)
          select ${sqlLiteral(reader)}, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id from user_threads where login = 'alice' and thread_id = ${sqlLiteral(thread.id)}::uuid on conflict do nothing`);
          const focused = await getComment(blockReply, {
            headers: { "Dispatch-Trees": "1" },
            login: reader,
          });
          const own = focused.comment.reply_block;
          focusedExcerpts[reader] = normalizedJson(own, seed.aliases);
          if (reader === "alice") expect(own?.text).toContain(`PARITY_${readerKind}_root`);
          else expect(own).toBeNull();
          await tab.goto("/?assignee=everyone");
          const key = `reader/${readerKind}/${reader}/isolated`;
          records.push(...setupRecords(key, await openThreadStages(tab, seed, thread)));
          expectNoCandidateFailures(records);
          await expandThread(tab, thread);
          await Promise.all(used.pending);
          expect(
            used.seen,
            "the UI must have read the reply whose authorized excerpt is checked"
          ).toBe(true);
          if (reader === "bob") expect(used.block).toBeNull();
          records.push({
            ...placedRecord(key, await placedThreadSurface(tab)),
            evidence: { focused: focusedExcerpts[reader], used: used.block },
          });
        } finally {
          await isolated.close();
        }
      }
      // The reply's event reaches the page after bob's reopen in the first pass and before it in
      // the second. The base drew these threads from the owner's list, which holds the reply only
      // once that event has landed and the list is read again, so each order has one answer, and
      // the row holds the event at the socket to force it rather than racing its batch window.
      const events = await holdConversationEvents(page);
      await holdReadMarks(page);
      await enableOpenMarks(page);
      // Both readers open bob's own row of the thread: once the event lands the Inbox list is read
      // again as bob, and alice's other rows of the thread leave it. Alice's read of that row is the
      // one the page holds when bob reopens it.
      const own = (
        (await listMyReplies({ state: "inbox", kind: ["reply"] }, { login: "bob" })).rows ?? []
      ).find((listed) => [thread.id, ...thread.members].includes(listed.thread_id));
      if (own === undefined) throw new Error("bob's Inbox lists no row of the thread");
      const target = { row: `reply:${own.thread_id}`, id: thread.id };
      const listedRow = inboxList(page).locator(`[data-inbox-row="${target.row}"]`);
      // Only the candidate keeps a scoped read of a comment; the base has none to check.
      const scoped = PARITY_BUILD === "candidate";
      let legacyHold: Promise<void> | undefined;
      let legacyReads = 0;
      if (scoped) {
        await installQueryCacheReader(page);
        await page.route(
          (url) => url.pathname === `/api/v1/comments/${blockReply}`,
          async (route) => {
            const gate = legacyHold;
            if (route.request().method() !== "GET" || gate === undefined) return route.fallback();
            legacyReads += 1;
            await gate;
            return route.fallback();
          }
        );
      }
      for (const order of ["event-after-open", "event-before-open"] as const) {
        // Each pass starts from alice's own read of the thread, in a page loaded for her.
        await signIn(context, "alice");
        await page.goto("/?assignee=everyone");
        await expect(listedRow).toHaveCount(1);
        const key = `reader/${readerKind}/bob/${order}`;
        records.push(
          ...setupRecords(
            key,
            await openThreadStages(page, seed, thread, target),
            `reader/${readerKind}/alice/before-switch/${order}`
          )
        );
        expectNoCandidateFailures(records);
        if (scoped)
          expect(
            cachedExcerpt(await cachedComments(page), own.thread_id, blockReply),
            "alice's cached read of the thread holds her own excerpt"
          ).toEqual(focusedExcerpts.alice);
        await signIn(context, "bob");
        const reusedView = watchReplyView(page, blockReply, seed.aliases);
        const body = `Reader-switch refresh, ${order}`;
        events.hold();
        const refresh = await writeReply(thread, body);
        seed.aliases[refresh.id] = `reader-switch/${order}`;
        await expect
          .poll(() =>
            events
              .events()
              .some(({ message, type }) => type === "comment.created" && message === refresh.id)
          )
          .toBe(true);
        await navigateInApp(page, `/issues/${seed.press.issue}`);
        if (order === "event-before-open") {
          // The event also marks the Inbox list stale: the list is read again on the way back.
          const listed = page.waitForResponse((response) => {
            const url = new URL(response.url());
            return (
              url.pathname === "/api/v1/me/replies" && url.searchParams.get("state") === "inbox"
            );
          });
          events.release();
          // Released at once, the event lands within the page's batch window and the reads it
          // refreshes are read again within one refresh interval, all before the reader goes back.
          await pause(BATCH_WINDOW_MS + MIN_REFETCH_INTERVAL_MS);
          await navigateInApp(page, "/?assignee=everyone");
          await (await listed).finished();
        } else {
          await navigateInApp(page, "/?assignee=everyone");
        }
        await expect(listedRow).toHaveCount(1);
        // The thread's own read, which only the candidate makes, answers well after an open that
        // draws what the cache held would have completed: the order in which a stale read shows.
        const ownRead = `**/api/v1/comments/${own.thread_id}*`;
        const holdOwnRead = async (route: Route) => {
          // Held past the moment an open drawing the cached view would complete, so that order shows.
          await pause(STALE_OPEN_MS);
          await route.continue();
        };
        if (order === "event-before-open") await page.route(ownRead, holdOwnRead);
        records.push(...setupRecords(key, await openThreadStages(page, seed, thread, target)));
        if (order === "event-before-open") await page.unroute(ownRead, holdOwnRead);
        expectNoCandidateFailures(records);
        events.release();
        await expectBody(page, body);
        await Promise.all(reusedView.pending);
        expect(reusedView.seen).toBe(true);
        expect(reusedView.block).toBeNull();
        records.push({
          ...placedRecord(key, await placedThreadSurface(page)),
          evidence: {
            focused: normalizedJson(
              (await getComment(blockReply, { headers: { "Dispatch-Trees": "1" }, login: "bob" }))
                .comment.reply_block,
              seed.aliases
            ),
            used: reusedView.block,
          },
        });
        if (scoped) {
          await expect(inboxList(page).locator(`[data-inbox-row="${legacyRow}"]`)).toHaveCount(1);
          const legacyEntry = async () =>
            (await cachedComments(page)).find((entry) => entry.key[1] === blockReply);
          const gate = Promise.withResolvers<void>();
          legacyHold = gate.promise;
          legacyReads = 0;
          await selectRow(page, legacyRow);
          await expect
            .poll(async () => legacyReads > 0 || ((await legacyEntry())?.data ?? null) !== null)
            .toBe(true);
          expect(
            (await legacyEntry())?.data ?? null,
            "bob's scoped read of his legacy row holds nothing until his own read of it answers"
          ).toBeNull();
          legacyHold = undefined;
          gate.resolve();
          await expect.poll(async () => ((await legacyEntry())?.data ?? null) !== null).toBe(true);
          const entries = await cachedComments(page);
          expect(
            cachedExcerpt(entries, blockReply, blockReply),
            "bob's scoped read of the block reply holds his own excerpt"
          ).toEqual(focusedExcerpts.bob);
          expect(
            entries
              .filter((entry) =>
                replyBlocks(entry.data).some((reply) =>
                  isDeepStrictEqual(
                    normalizedJson(reply.block, seed.aliases),
                    focusedExcerpts.alice
                  )
                )
              )
              .map((entry) => entry.key),
            "while bob is signed in, no scoped read holds alice's excerpt"
          ).toEqual([]);
        }
      }
      await sql("update projects set visibility = 'private' where key = 'PRESS'");
      const paths = [
        `/api/v1/issues/${seed.press.issue}/comments`,
        `/api/v1/artifacts/${seed.press.documentId}/comments`,
        `/api/v1/comments/${thread.id}`,
        `/api/v1/issues/${seed.press.issue}/messages/${seed.threads["issue-message"].id}`,
        "/api/v1/me/replies?state=inbox",
      ];
      const sanitize = (value: unknown, root = false): Json => {
        if (typeof value === "string") return "[redacted]";
        if (value === null || typeof value !== "object") return value as Json;
        if (Array.isArray(value)) return value.map((item) => sanitize(item));
        return Object.fromEntries(
          Object.entries(value).map(([key, item]) => [
            key,
            root && (key === "code" || key === "error") && typeof item === "string"
              ? item
              : sanitize(item),
          ])
        );
      };
      const access = await Promise.all(
        paths.map(async (path) => {
          const response = await context.request.get(path);
          const body = await response.json();
          return { path, status: response.status(), body };
        })
      );
      const responsesPath = info.outputPath("owner-access-responses.json");
      await writeFile(
        responsesPath,
        JSON.stringify(
          access.map(({ path, status, body }) => ({ path, status, body: sanitize(body, true) })),
          null,
          2
        )
      );
      await info.attach("owner-access-responses", {
        path: responsesPath,
        contentType: "application/json",
      });
      const listed = (access[4].body.rows ?? []).some(
        (row: { thread_id?: string }) => row.thread_id === thread.id
      );
      const inboxRead = page.waitForResponse((response) => {
        const url = new URL(response.url());
        return url.pathname === "/api/v1/me/replies" && url.searchParams.get("state") === "inbox";
      });
      await page.reload();
      await (await inboxRead).finished();
      const ownerListAnswered = access[readerKind === "issue-comment" ? 0 : 1].status === 200;
      const opened = listed && ownerListAnswered;
      const key = `reader/${readerKind}/bob/access`;
      if (opened) {
        records.push(...setupRecords(key, await openThreadStages(page, seed, thread)));
        expectNoCandidateFailures(records);
      }
      const threadDrawn = await settledValue("the thread after the owner-access refresh", () =>
        inboxPane(page).locator(threadSelector(thread)).first().isVisible()
      );
      const inboxPath = info.outputPath("owner-access-inbox.json");
      await writeFile(inboxPath, JSON.stringify({ listed, threadDrawn }));
      await info.attach("owner-access-inbox", { path: inboxPath, contentType: "application/json" });
      // The comparison holds the candidate to what the base answers this reader, whatever that is:
      // which seeded objects each read hands over and what the Inbox draws, not a rule of its own.
      const seeded = (value: unknown): string[] => {
        const text = JSON.stringify(value);
        return Object.entries(seed.aliases)
          .filter(([id]) => text.includes(id))
          .map(([, alias]) => alias)
          .sort();
      };
      const excerpts = (value: unknown): Json[] =>
        replyBlocks(value).map(({ id, block }) =>
          normalizedJson({ id, reply_block: block }, seed.aliases)
        );
      const response = (path: (typeof access)[number]) => ({
        route: normalizedJson(path.path, seed.aliases),
        status: path.status,
        code: typeof path.body?.code === "string" ? path.body.code : null,
        seeded: seeded(path.body),
      });
      // The thread's own read (path 2) is held to the base only while the reader's owner list for
      // the thread answers. Where that list refuses, the candidate answers the read as it answers
      // an unknown comment id, which the base does not, so in both builds the read leaves the
      // compared evidence and the owner list's own refusal stays compared; the read's answer is
      // kept beside the record, uncompared, for the cause record.
      const focusedPath = info.outputPath("owner-access-focused.json");
      await writeFile(
        focusedPath,
        JSON.stringify(
          { ...response(access[2]), focusedExcerpts: excerpts(access[2].body), ownerListAnswered },
          null,
          2
        )
      );
      await info.attach("owner-access-focused", {
        path: focusedPath,
        contentType: "application/json",
      });
      if (PARITY_BUILD === "candidate" && !ownerListAnswered) {
        const missing = randomUUID();
        const answerOf = async (id: string) => {
          const read = await context.request.get(`/api/v1/comments/${id}`);
          // An answer names its target by the id it was asked for, and the server stamps each
          // answer with the time it is sent, so both are read past as the API's own test does.
          const named = (text: string) =>
            text.replaceAll(id, "{comment}").replace(/"as_of":"[^"]*"/g, "");
          const text = await read.text();
          return {
            body: named(text),
            headers: Object.fromEntries(
              Object.entries(read.headers())
                .filter(([name]) => name !== "date")
                .map(([name, value]) => [name, named(value)])
            ),
            seeded: seeded(text),
            status: read.status(),
          };
        };
        const hidden = await answerOf(thread.id);
        const unknown = await answerOf(missing);
        expect(
          { body: hidden.body, headers: hidden.headers, status: hidden.status },
          "the thread's own read for a reader whose owner list refuses, against an unknown comment id's answer"
        ).toEqual({ body: unknown.body, headers: unknown.headers, status: unknown.status });
        expect(hidden.seeded, "seeded objects the thread's own read hands that reader").toEqual([]);
      }
      records.push({
        ...(opened && threadDrawn ? placedRecord(key, await placedThreadSurface(page)) : { key }),
        evidence: ownerListAnswered
          ? {
              responses: access.map(response),
              listed,
              focusedExcerpts: excerpts(access[2].body),
              threadDrawn,
            }
          : {
              responses: access.filter((_, at) => at !== 2).map(response),
              listed,
              threadDrawn,
            },
      });
      expectNoCandidateFailures(records);
    } finally {
      await writeParity(info, records);
    }
  });
}

// SLOW(>=2s): the browser keeps a real agent thread open while normal interrupts commit withdrawals and publish their events.
test("a stopped turn withdraws exactly its reported messages live; no-answer and non-stopped turns withdraw none", async ({
  page,
  context,
}, info) => {
  const seed = await seedThreadParity(context, baseUrl);
  const thread = seed.threads.agent;
  const reply = thread.blocks[0];
  if (reply === undefined) throw new Error("the withdrawal fixture needs a delivered reply");
  const ids = [reply, thread.id];
  const wanted = ids.map((id) => seed.aliases[id]);
  const live = new Map<string, { type: string; payload: Json }>();
  page.on("websocket", (socket) => {
    if (!isLiveSocketUrl(new URL(socket.url()))) return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(payload.toString()) as LiveServerFrame;
      if (frame.type === "event" && frame.event.type === "message.withdrawn") {
        live.set(frame.id, { type: frame.event.type, payload: frame.event.payload as Json });
      }
    });
  });
  const records: StagedParityRecord[] = [];
  try {
    await holdReadMarks(page);
    await enableOpenMarks(page);
    await page.goto("/?assignee=everyone");
    records.push(...setupRecords("agent/withdrawal", await openThreadStages(page, seed, thread)));
    expectNoCandidateFailures(records);
    await expandThread(page, thread);
    let reloads = 0;
    page.on("framenavigated", (frame) => {
      if (frame === page.mainFrame()) reloads += 1;
    });
    const stop = (turn: string) =>
      context.request.post(`/api/v2/agents/${THREAD_SESSION.session_id}/interrupts`, {
        headers: { Origin: new URL(baseUrl).origin, "Idempotency-Key": randomUUID() },
        data: { turn_id: turn },
      });
    const answer = async (body: Json) => {
      const response = await context.request.post(
        `/api/v1/agents/${THREAD_SESSION.session_id}/stream/_test/publish?as=interrupt`,
        {
          headers: { Origin: new URL(baseUrl).origin, "Idempotency-Key": randomUUID() },
          data: body,
        }
      );
      expect(response.ok()).toBe(true);
    };
    const states = async () => {
      const read = await focusedThread(thread);
      if (!("message" in read)) throw new Error("the withdrawal fixture needs a message thread");
      return [read.message, ...(read.replies ?? [])]
        .map((message) => ({
          id: seed.aliases[message.id] ?? message.id,
          withdrawn: (message.deliveries ?? []).some(
            (attempt) => attempt.session_id === THREAD_SESSION.session_id && attempt.withdrawn_at
          ),
        }))
        .sort((left, right) => left.id.localeCompare(right.id));
    };
    const withdrawals = async () =>
      (await getEventLog())
        .filter((event) => event.type === "message.withdrawn")
        .map((event) => ({ type: event.type, payload: event.payload }));
    const before = await states();
    expect(before.every((message) => !message.withdrawn)).toBe(true);
    const absent = await stop("parity/no-answer");
    expect(absent.status()).toBe(409);
    const noAnswer = await absent.json();
    expect(noAnswer).toMatchObject({ code: "AGENT_NO_ANSWER", cause: "no_responder" });
    expect(await states()).toEqual(before);
    expect(await withdrawals()).toEqual([]);
    await answer({ v: 1, outcome: "nothing_to_stop" });
    const nothing = await stop("parity/nothing-to-stop");
    expect(nothing.status()).toBe(200);
    expect(await nothing.json()).toMatchObject({
      turn_id: "parity/nothing-to-stop",
      outcome: "nothing_to_stop",
    });
    expect(await states()).toEqual(before);
    expect(await withdrawals()).toEqual([]);
    await expect(inboxPane(page).getByTestId("agent-reply-withdrawn")).toHaveCount(0);
    await answer({ v: 1, outcome: "stopped", withdrawn: ids });
    const stopped = await stop("parity/withdraw");
    expect(stopped.status()).toBe(200);
    expect(await stopped.json()).toMatchObject({
      turn_id: "parity/withdraw",
      outcome: "stopped",
      withdrawn: ids,
    });
    const after = before.map((message) => ({
      ...message,
      withdrawn: wanted.includes(message.id),
    }));
    expect(await states()).toEqual(after);
    const events = ids.map((message_id) => ({
      type: "message.withdrawn",
      payload: {
        message_id,
        attempt: 1,
        session_id: THREAD_SESSION.session_id,
        target: `session:${THREAD_SESSION.session_id}`,
        turn_id: "parity/withdraw",
      },
    }));
    expect(await withdrawals()).toEqual(events);
    await expect.poll(() => [...live.values()]).toEqual(events);
    for (const id of ids) {
      await expect(
        inboxPane(page)
          .locator(`[data-inbox-thread-turn="${id}"]`)
          .getByTestId("agent-reply-withdrawn")
      ).toHaveText("A stop withdrew this message before it ran.");
    }
    await expect(inboxPane(page).getByTestId("agent-reply-withdrawn")).toHaveCount(ids.length);
    expect(reloads).toBe(0);
    records.push({
      ...placedRecord("agent/withdrawal", await placedThreadSurface(page)),
      evidence: {
        noAnswer: { code: noAnswer.code, cause: noAnswer.cause },
        nonStoppedUnchanged: true,
        states: after,
        events: normalizedJson(events, seed.aliases),
        live: normalizedJson([...live.values()], seed.aliases),
        reloads,
      },
    });
    expectNoCandidateFailures(records);
  } finally {
    await writeParity(info, records);
  }
});

/** The R4 row's two anchors, each in a section of its own of the spec, so thread A and thread B
 *  stand in one document. */
const REOPEN_QUOTES = [
  "the first reopen anchor stands here",
  "the second reopen anchor stands here",
] as const;

const REOPEN_SPEC = [
  "# Reopen runbook",
  "",
  ...REOPEN_QUOTES.flatMap((quote, section) => [
    ...Array.from({ length: 10 }, (_, note) => [
      `Section ${section + 1}, note ${note + 1}: the runbook keeps its words in order.`,
      "",
    ]).flat(),
    `The runbook says ${quote} in this section.`,
    "",
  ]),
].join("\n");

const REOPEN_ROOT = "The root of thread A holds the words the reader selects before placement.";
const REOPEN_DRAFT = "Half a reply for the reopen";
const REOPEN_SENT = "A send held across the reopen.";

/** From the page's first script on, records each write of an `elementtiming` value to an element
 *  in the page, and each timed element's words as they stood when it went into the page, before
 *  the paint that follows. An owner tags what it builds before it goes on the page and attaches a
 *  holder's words whole, so while every timed element is its owner's no write is recorded, and
 *  each timed element holds the words it went in with. Answers the read of both for the timed
 *  elements inside `scope`. */
async function recordTimedElements(
  page: Page
): Promise<(scope: string) => Promise<{ writes: string[]; changed: string[] }>> {
  await page.addInitScript(() => {
    const writes: string[] = [];
    const words = new WeakMap<Element, string>();
    const wordsOf = (element: Element) => (element.textContent ?? "").replace(/\s+/g, " ");
    Reflect.set(window, "__timed", { words, wordsOf, writes });
    new MutationObserver((records) => {
      for (const record of records) {
        if (record.type === "childList") {
          for (const node of record.addedNodes) {
            if (!(node instanceof Element)) continue;
            const tagged = node.hasAttribute("elementtiming") ? [node] : [];
            for (const element of [...tagged, ...node.querySelectorAll("[elementtiming]")]) {
              words.set(element, wordsOf(element));
            }
          }
          continue;
        }
        if (!(record.target instanceof Element)) continue;
        const now = record.target.getAttributeNode("elementtiming")?.value ?? null;
        writes.push(`${record.target.localName}: ${record.oldValue} -> ${now}`);
      }
    }).observe(document, {
      attributeFilter: ["elementtiming"],
      attributeOldValue: true,
      attributes: true,
      childList: true,
      subtree: true,
    });
  });
  return (scope) =>
    page.evaluate((scope) => {
      const timed = Reflect.get(window, "__timed") as {
        words: WeakMap<Element, string>;
        wordsOf: (element: Element) => string;
        writes: string[];
      };
      return {
        changed: [...document.querySelectorAll(`${scope} [elementtiming]`)]
          .filter((element) => timed.words.get(element) !== timed.wordsOf(element))
          .map((element) => `${element.localName}: ${timed.wordsOf(element).slice(0, 60)}`),
        writes: timed.writes,
      };
    }, scope);
}

/** A scroll call the page made while a reopen's reading place was watched, that moved the turn at
 *  the column's top in that reopen's first placed frame: where that turn stood below the column's
 *  top before the call and after it. */
interface ScrollCall {
  readonly at: number;
  readonly call: string;
  readonly from: number;
  readonly to: number;
}

/** From the page's first script on, wraps every call that scrolls an element (`scrollIntoView`,
 *  `scrollTo`, `scrollBy`, `scroll`, the `scrollTop` and `scrollLeft` setters, and `focus`, which
 *  scrolls what it focuses into view) and records each one that moves the turn a reopen's reading
 *  place is measured from (`sampleReadingPlace`) while that place is watched. */
async function recordScrollCalls(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const calls: ScrollCall[] = [];
    Reflect.set(window, "__scrollCalls", calls);
    const place = (): number | null => {
      const reference = Reflect.get(window, "__readingReference") as
        | { host: string; turn: string }
        | undefined;
      if (reference === undefined) return null;
      const column = document.querySelector("[data-inbox-pane-scroller]");
      const turn = document.querySelector(
        `${reference.host} [data-inbox-thread-turn="${reference.turn}"]`
      );
      if (column === null || turn === null) return null;
      return turn.getBoundingClientRect().top - column.getBoundingClientRect().top;
    };
    const watched = <T>(call: string, run: () => T): T => {
      const from = place();
      const result = run();
      const to = place();
      if (from !== null && to !== null && Math.abs(to - from) > 0.5) {
        calls.push({ at: performance.now(), call, from, to });
      }
      return result;
    };
    for (const name of ["scrollIntoView", "scrollTo", "scrollBy", "scroll"] as const) {
      const original = Element.prototype[name] as (this: Element, ...args: unknown[]) => void;
      Object.defineProperty(Element.prototype, name, {
        configurable: true,
        value(this: Element, ...args: unknown[]) {
          return watched(`${this.localName}.${name}`, () => original.apply(this, args));
        },
        writable: true,
      });
    }
    for (const name of ["scrollTop", "scrollLeft"] as const) {
      const descriptor = Object.getOwnPropertyDescriptor(Element.prototype, name);
      const set = descriptor?.set;
      if (descriptor === undefined || set === undefined) continue;
      Object.defineProperty(Element.prototype, name, {
        ...descriptor,
        set(this: Element, value: number) {
          watched(`${this.localName}.${name}`, () => set.call(this, value));
        },
      });
    }
    const focus = HTMLElement.prototype.focus;
    HTMLElement.prototype.focus = function (this: HTMLElement, options?: FocusOptions) {
      watched(`${this.localName}.focus`, () => focus.call(this, options));
    };
  });
}

/** Where a reopen's first placed frame shows its thread, and how its reading place moves after.
 *  The turn at the column's top is the first of the thread's drawn turns whose bottom is below
 *  the column's top, and where it stands is how far its top is below the column's top. */
interface ReadingPlace {
  /** In the first frame that shows the thread placed in its document with its row selected, after
   *  a frame that did not, whether or not any of it is in the column: the turn at the column's
   *  top, by its place in the thread (0 the root, n its nth reply), and where it stands, which is
   *  below the column's foot where the column shows the thread below it; where the thread stands
   *  wholly above the column, turn -1 and the place of the turn `chosen` names. */
  readonly first: { readonly turn: number; readonly top: number } | null;
  /** In that same frame, the column's height, and the boxes of the turn `chosen` names and of the
   *  comment's mark `mark` names (the union of its drawn spans), each by its top and bottom below
   *  the column's top; null where it is not drawn. */
  readonly placed: {
    readonly column: number;
    readonly chosen: Edges | null;
    readonly mark: Edges | null;
  } | null;
  /** At each frame after that one, how far the turn at the column's top in the frame before has
   *  moved; a frame that shows the thread unplaced, or that turn gone, moves it infinitely far. */
  readonly moves: readonly number[];
  /** The scroll calls that moved the first placed frame's turn (`recordScrollCalls`). */
  readonly calls: readonly ScrollCall[];
}

/** A box by its top and bottom below the column's top. */
interface Edges {
  readonly top: number;
  readonly bottom: number;
}

/** Samples a reopen's reading place (`ReadingPlace`) from now until the read it answers, at every
 *  frame: `host` is the thread placed in its document, `row` its row, `turns` its turns' ids, the
 *  root first, `chosen` the turn the first placed frame is judged by and `mark` the comment's
 *  mark. Its first placed frame's turn is the reference `recordScrollCalls` measures calls by. */
async function sampleReadingPlace(
  page: Page,
  watched: {
    host: string;
    row: string;
    turns: readonly string[];
    chosen: string;
    mark: string;
  }
): Promise<() => Promise<ReadingPlace>> {
  await page.evaluate(({ chosen, host, mark, row, turns }) => {
    const sampled: {
      first: ReadingPlace["first"];
      moves: number[];
      placed: ReadingPlace["placed"];
    } = { first: null, moves: [], placed: null };
    let away = false;
    let stopped = false;
    let anchor: { turn: string; top: number } | null = null;
    Reflect.set(window, "__readingPlace", sampled);
    Reflect.set(window, "__stopReading", () => {
      stopped = true;
      Reflect.deleteProperty(window, "__readingReference");
    });
    const read = () => {
      const column = document.querySelector("[data-inbox-pane-scroller]")?.getBoundingClientRect();
      const placed = document.querySelector(host);
      const rect = placed?.getBoundingClientRect();
      if (
        column === undefined ||
        placed === null ||
        rect === undefined ||
        rect.height <= 0 ||
        document.querySelector(`${row}[data-inbox-selected="true"]`) === null
      ) {
        if (sampled.first === null) away = true;
        else if (anchor !== null) {
          sampled.moves.push(Number.POSITIVE_INFINITY);
          anchor = null;
        }
      } else if (away) {
        const below = (turn: Element) => turn.getBoundingClientRect().top - column.top;
        if (anchor !== null) {
          const same = placed.querySelector(`[data-inbox-thread-turn="${anchor.turn}"]`);
          sampled.moves.push(
            same === null ? Number.POSITIVE_INFINITY : Math.abs(below(same) - anchor.top)
          );
        }
        const shown = [...placed.querySelectorAll("[data-inbox-thread-turn]")].find((turn) => {
          const box = turn.getBoundingClientRect();
          return box.height > 0 && box.bottom > column.top;
        });
        const id = shown?.getAttributeNode("data-inbox-thread-turn")?.value;
        anchor = shown === undefined || id === undefined ? null : { top: below(shown), turn: id };
        if (sampled.first === null) {
          const edges = (rects: DOMRect[]) =>
            rects.length === 0
              ? null
              : {
                  bottom: Math.max(...rects.map((box) => box.bottom)) - column.top,
                  top: Math.min(...rects.map((box) => box.top)) - column.top,
                };
          const drawn = (element: Element | null) => {
            const box = element?.getBoundingClientRect();
            return box === undefined || box.width <= 0 || box.height <= 0 ? [] : [box];
          };
          const chosenBox = edges(
            drawn(placed.querySelector(`[data-inbox-thread-turn="${chosen}"]`))
          );
          sampled.placed = {
            chosen: chosenBox,
            column: column.height,
            mark: edges(
              [...document.querySelectorAll(`[data-id="${CSS.escape(mark)}"]`)].flatMap(drawn)
            ),
          };
          // A frame that shows the thread wholly above the column is a first placed frame too:
          // the turn there is none, and the chosen turn is the place every later move is from.
          sampled.first =
            anchor === null
              ? { top: Math.round((chosenBox?.top ?? Number.NaN) * 10) / 10, turn: -1 }
              : { top: Math.round(anchor.top * 10) / 10, turn: turns.indexOf(anchor.turn) };
          Reflect.set(window, "__readingReference", { host, turn: anchor?.turn ?? chosen });
        }
      }
      if (!stopped) requestAnimationFrame(read);
    };
    requestAnimationFrame(read);
  }, watched);
  return () =>
    page.evaluate(() => {
      (Reflect.get(window, "__stopReading") as () => void)();
      const sampled = Reflect.get(window, "__readingPlace") as Omit<ReadingPlace, "calls">;
      return { ...sampled, calls: Reflect.get(window, "__scrollCalls") as ScrollCall[] };
    });
}

/** The run a sampled reopen was recorded in: the checkout's commit, the sha256 of this spec file,
 *  the Chromium version and the viewport at the sampled reopen. */
interface ReopenScenario {
  readonly commit: string;
  readonly spec: string;
  readonly chromium: string;
  readonly viewport: { readonly width: number; readonly height: number } | null;
}

async function reopenScenario(page: Page, info: TestInfo): Promise<ReopenScenario> {
  return {
    chromium: page.context().browser()?.version() ?? "",
    commit: execFileSync("git", ["rev-parse", "HEAD"], {
      cwd: dirname(info.file),
      encoding: "utf8",
    }).trim(),
    spec: createHash("sha256")
      .update(await readFile(info.file))
      .digest("hex"),
    viewport: page.viewportSize(),
  };
}

/** The reply box drawn for thread A after the sampled reopen: whether one is drawn, its words,
 *  whether it holds the focus, its caret and selection (start, end, direction), and whether the
 *  box the reader typed the draft into before the reopen is still on the page. */
interface ComposerState {
  readonly caret: readonly (number | string | null)[];
  readonly drawn: boolean;
  readonly focused: boolean;
  readonly savedConnected: boolean;
  readonly value: string;
}

/** What the base build shows in the R4 row's sampled reopen, with the run it was recorded in: as
 *  evidence of the base's own placement, the turn at the column's top in thread A's first placed
 *  frame and where it stands (`ReadingPlace`), the read marks the page sent after A's first
 *  open, each by the reply it reads through, and the longest unbroken time A's newest message
 *  stood three quarters in the column until then; and, which the candidate's must equal, each of
 *  A's tables by its sideways offset once the reopen settled and the reply box drawn for A after
 *  it (its focus, its caret and whether the box typed into is still on the page). */
interface BaseReopen extends ReopenScenario {
  readonly first: { readonly turn: number; readonly top: number };
  readonly marks: readonly number[];
  readonly firstOpenExposure: number;
  readonly composer: ComposerState;
  readonly tables: readonly number[];
}

/** The base run writes its `BaseReopen` here, in the row's output directory. */
const BASE_REOPEN_FILE = "r4-base-reopen.json";

/** Every `BaseReopen` under the base run's output directory, which
 *  `DISPATCH_E2E_THREAD_PARITY_BASE_RESULTS` names; none where it names none. */
async function readBaseReopens(): Promise<BaseReopen[]> {
  const directory = process.env.DISPATCH_E2E_THREAD_PARITY_BASE_RESULTS;
  if (directory === undefined || directory === "") return [];
  const found = (await readdir(directory, { recursive: true })).filter(
    (path) => basename(path) === BASE_REOPEN_FILE
  );
  return Promise.all(
    found.map(
      async (path) => JSON.parse(await readFile(join(directory, path), "utf8")) as BaseReopen
    )
  );
}

// SLOW(>=2s): two anchored threads of one spec; A is opened with its document held, drawn, read, edited live, sent to and reopened three times.
test("R4: a reopen in one document keeps the composer's draft, with its focus, caret and selection as the base keeps them, the selected row, the reading position, the fold, the pending and the refused send, the read marks and the delivery target, and every timed element is its owner's", async ({
  page,
}, info) => {
  // The base run takes the same steps up to the sampled reopen, records what that reopen shows
  // (`BaseReopen`) for the candidate run to match, and holds itself to none of R4's states.
  const candidate = PARITY_BUILD === "candidate";
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "REOPEN", name: "Reopen in one document" });
  const issue = await createIssue({ project: "REOPEN", spec: REOPEN_SPEC, title: "Reopen" });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: REOPEN_QUOTES[0] },
    body: REOPEN_ROOT,
  });
  const codeLine = `const route = "${"wide/".repeat(40)}"; // the line runs past the column`;
  const bodies = [
    "Read reply 1.",
    "Read reply 2.",
    "Read reply 3.",
    "Read reply 4.",
    [
      "Reply five holds a ten-column table, wider than the column at 1280 px.",
      "",
      `| ${Array.from({ length: 10 }, (_, column) => `column ${column + 1}`).join(" | ")} |`,
      `| ${Array.from({ length: 10 }, () => "---").join(" | ")} |`,
      `| ${Array.from({ length: 10 }, (_, column) => `cell ${column + 1}`).join(" | ")} |`,
    ].join("\n"),
    [
      "Reply six draws a diagram and code.",
      "",
      "```mermaid",
      "graph TD",
      "  Start[Start] --> Finish[Finish]",
      "```",
      "",
      "```ts",
      codeLine,
      "```",
    ].join("\n"),
    "Reply seven, which a live edit changes.",
  ];
  const replies: { id: string; created_at: string }[] = [];
  for (const body of bodies) {
    replies.push(await createComment(issue.key, { body, reply_to: root.id }, asSession()));
  }
  const other = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: REOPEN_QUOTES[1] },
    body: "The root of thread B.",
  });
  await createComment(issue.key, { body: "Thread B's reply.", reply_to: other.id }, asSession());
  await sql(
    `update user_threads set read_through = ${sqlLiteral(replies[3].created_at)} where login = 'alice' and thread_id = ${sqlLiteral(root.id)}::uuid`
  );
  await expect
    .poll(async () => {
      const listed = (await listMyReplies({ kind: ["reply"], state: "inbox" })).rows ?? [];
      return [root.id, other.id].every((id) => listed.some((row) => row.thread_id === id));
    })
    .toBe(true);
  // What the page marks the thread read through: the newest reply A's Inbox row carries.
  const newestShownAt = (
    (await listMyReplies({ kind: ["reply"], state: "inbox" })).rows ?? []
  ).find((row) => row.thread_id === root.id)?.reply.created_at;
  if (newestShownAt === undefined) throw new Error("thread A's Inbox row carries no reply");
  const artifact = root.anchor?.artifact_id;
  const markId = root.anchor?.mark_id;
  if (markId === undefined || markId === null) throw new Error("thread A's comment draws no mark");
  expect(artifact, "thread A anchors to a block of the spec").toBeTruthy();
  const rowA = replyRowId(root.id);
  const rowB = replyRowId(other.id);
  const readMarks: string[] = [];
  const readMarkTimes: number[] = [];
  page.on("request", (request) => {
    if (
      request.method() === "PUT" &&
      new URL(request.url()).pathname === `/api/v1/me/threads/${root.id}/read`
    ) {
      const mark: unknown = request.postDataJSON();
      readMarkTimes.push(Date.now());
      readMarks.push(
        mark !== null && typeof mark === "object" && "read_through" in mark
          ? String(mark.read_through)
          : JSON.stringify(mark)
      );
    }
  });
  await enableOpenMarks(page);
  await recordScrollCalls(page);
  const timedElements = await recordTimedElements(page);
  const documentRead = Promise.withResolvers<void>();
  await page.route(`**/api/v1/artifacts/${artifact}`, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    await documentRead.promise;
    return route.fallback();
  });
  // From the page's first script on, the longest unbroken time A's newest message stands three
  // quarters in the column, by frames, early stage included: the read mark's dwell counts from
  // the first frame of such a time.
  await page.addInitScript(
    ({ newest, thread }) => {
      const exposure: { longest: number; since: number | null } = { longest: 0, since: null };
      Reflect.set(window, "__newestExposure", exposure);
      const read = () => {
        const column = document
          .querySelector("[data-inbox-pane-scroller]")
          ?.getBoundingClientRect();
        const turn = document
          .querySelector(`${thread} [data-inbox-thread-turn="${newest}"]`)
          ?.getBoundingClientRect();
        const now = performance.now();
        const shown =
          column === undefined || turn === undefined || turn.height <= 0
            ? 0
            : (Math.min(turn.bottom, column.bottom) - Math.max(turn.top, column.top)) / turn.height;
        if (shown >= 0.75) {
          exposure.since ??= now;
          exposure.longest = Math.max(exposure.longest, now - exposure.since);
        } else {
          exposure.since = null;
        }
        requestAnimationFrame(read);
      };
      requestAnimationFrame(read);
    },
    { newest: replies[replies.length - 1].id, thread: `[data-inbox-thread="${root.id}"]` }
  );
  await page.goto("/?assignee=everyone");
  const pane = inboxPane(page);
  const threadA = `[data-inbox-thread="${root.id}"]`;
  // Both builds place the thread under its block, in the slot the drawn document holds for it.
  const placedHost = `[data-testid="inbox-pane"] [data-document-drawn="true"] [data-dispatch-thread-slot] ${threadA}`;
  const placedA = page.locator(placedHost);
  const rowOf = (row: string) => inboxList(page).locator(`[data-inbox-row="${row}"]`);
  const where = await settledState("the selection the column makes by itself", [
    ["on A", rowOf(rowA).and(page.locator('[data-inbox-selected="true"]'))],
    ["elsewhere", selectedRow(page).and(page.locator(`:not([data-inbox-row="${rowA}"])`))],
  ]);
  if (where === "elsewhere") await selectRow(page, rowA);

  // A first open whose reader selects words of the root's body: in the candidate's early stage,
  // before placement, and in the base, which draws no early stage, once placed.
  const selectWords = (scope: string, from: number, to: number) =>
    page.evaluate(
      ({ from, scope, to }) => {
        const body = document.querySelector(`${scope} .dispatch-markdown p`);
        const words =
          body === null ? null : document.createTreeWalker(body, NodeFilter.SHOW_TEXT).nextNode();
        if (words === null || (words.nodeValue ?? "").length < to) {
          throw new Error(`${scope} shows no words to select`);
        }
        getSelection()?.setBaseAndExtent(words, from, words, to);
        Reflect.set(window, "__heldWords", words);
        return getSelection()?.toString() ?? "";
      },
      { from, scope, to }
    );
  const heldSelection = () =>
    page.evaluate(() => {
      const selection = getSelection();
      const words = Reflect.get(window, "__heldWords");
      return {
        kept:
          words instanceof Node &&
          words.isConnected &&
          selection?.anchorNode === words &&
          selection.focusNode === words,
        text: selection?.toString() ?? "",
      };
    });
  if (candidate) {
    await expect(pane.locator(`[data-inbox-pane-early] ${threadA}`)).toContainText(REOPEN_ROOT);
    const earlyWords = await selectWords(
      `[data-inbox-pane-early] ${threadA} [data-inbox-thread-turn="${root.id}"]`,
      4,
      26
    );
    documentRead.resolve();
    await expect(placedA).toBeVisible();
    expect(await heldSelection(), "the early stage's selection after placement").toEqual({
      kept: true,
      text: earlyWords,
    });
  } else {
    documentRead.resolve();
    await expect(placedA).toBeVisible();
    await selectWords(`${threadA} [data-inbox-thread-turn="${root.id}"]`, 4, 26);
  }

  // A real Mermaid and code draw. The read mark watches only the thread's newest message, by the
  // base's rule (`useMarkThreadRead`): once that message stands three quarters on screen for the
  // dwell, the page marks the thread read through the row's newest reply, and through nothing
  // else. Both builds are read the same way, once the marks, the column and that message's place
  // stand still across two dwells.
  await expect(placedA.locator(".dispatch-mermaid svg")).toHaveCount(1);
  await expect(
    placedA.locator('pre[data-language="ts"] > code .proof-code-token').first()
  ).toBeAttached();
  // An Inbox body wraps a code block's long line: its box fits the column, it has nothing to
  // scroll sideways, and it holds the whole line. Reply six also keeps its diagram's source in a
  // `pre` of its own, so the code block is read by its language.
  const codeBlock = () =>
    placedA
      .locator(`[data-inbox-thread-turn="${replies[5].id}"] pre[data-language="ts"]`)
      .evaluate((pre) => {
        const column = document.querySelector("[data-inbox-pane-scroller]");
        return {
          fits: column !== null && pre.getBoundingClientRect().width <= column.clientWidth,
          overflow: pre.scrollWidth - pre.clientWidth,
          words: (pre.textContent ?? "").trim(),
        };
      });
  if (candidate) {
    expect(await codeBlock(), "reply six's code block: wrapped and whole").toEqual({
      fits: true,
      overflow: 0,
      words: codeLine,
    });
  }
  const newestTurn = replies[replies.length - 1].id;
  const newestShown = () =>
    page.evaluate(
      ({ id, thread }) => {
        const column = document
          .querySelector("[data-inbox-pane-scroller]")
          ?.getBoundingClientRect();
        const turn = document
          .querySelector(`${thread} [data-inbox-thread-turn="${id}"]`)
          ?.getBoundingClientRect();
        if (column === undefined || turn === undefined || turn.height <= 0) return false;
        const shown = Math.min(turn.bottom, column.bottom) - Math.max(turn.top, column.top);
        return shown >= 0.75 * turn.height;
      },
      { id: newestTurn, thread: threadA }
    );
  const firstRead = await settledValue(
    "the read marks, the column and the newest message's place after A's first open",
    async () => ({
      marks: [...readMarks],
      newest: await newestShown(),
      top: await page.evaluate(
        () => document.querySelector("[data-inbox-pane-scroller]")?.scrollTop ?? null
      ),
    }),
    { intervals: [2 * DWELL_MS], timeout: 15_000 }
  );
  // The longest exposure is a running maximum the page has kept since its first script, so one
  // read after the settled frame already holds the answer of every frame before it.
  const firstOpenExposure = await page.evaluate(
    () => (Reflect.get(window, "__newestExposure") as { longest: number }).longest
  );
  // The page's dwell watch clips by the viewport and its clipping boxes, arms in an effect after
  // paint once the owner's unread set is read, and starts its timer in its observer's callback,
  // so an exposure from two frames short of the dwell to a quarter second past it is one this
  // frame count cannot judge. Outside it, both builds are held to the rule, the base as its oracle.
  const frame = 1000 / 60;
  if (firstOpenExposure >= DWELL_MS - 2 * frame && firstOpenExposure <= DWELL_MS + 250) {
    const undecidedPath = info.outputPath("r4-marks.json");
    await writeFile(
      undecidedPath,
      JSON.stringify(
        { build: PARITY_BUILD, decided: false, firstOpenExposure, marks: [...readMarks] },
        null,
        2
      )
    );
    await info.attach("r4-marks.json", { contentType: "application/json", path: undecidedPath });
    throw new Error(
      `cannot decide: the newest message stood three quarters in view for ${Math.round(firstOpenExposure)} ms unbroken at the longest, within the band from ${Math.round(DWELL_MS - 2 * frame)} ms to ${DWELL_MS + 250} ms around the dwell`
    );
  }
  expect(
    firstRead.marks,
    `the read marks after A's first open, by the base's rule on what the page showed: the newest message stood three quarters in view for ${Math.round(firstOpenExposure)} ms unbroken at the longest, against a dwell of ${DWELL_MS} ms`
  ).toEqual(firstOpenExposure > DWELL_MS ? [newestShownAt] : []);
  const markedReply = (mark: string) => {
    const at = replies.findIndex((reply) => reply.created_at === mark);
    return at < 0 ? -1 : at + 1;
  };
  const marksAfterFirstOpen = readMarks.map(markedReply);

  /** The column's scroll and the share of each of turns `ids` of thread A inside the column. */
  const shownShares = (ids: readonly string[]) =>
    page.evaluate(
      ({ ids, thread }) => {
        const scroller = document.querySelector("[data-inbox-pane-scroller]");
        const column = scroller?.getBoundingClientRect();
        if (scroller == null || column === undefined) throw new Error("the column is not drawn");
        return {
          scrollTop: scroller.scrollTop,
          shares: ids.map((id) => {
            const turn = document
              .querySelector(`${thread} [data-inbox-thread-turn="${id}"]`)
              ?.getBoundingClientRect();
            if (turn === undefined || turn.height <= 0) return 0;
            const shown = Math.min(turn.bottom, column.bottom) - Math.max(turn.top, column.top);
            return Math.round((Math.max(0, shown) / turn.height) * 1000) / 1000;
          }),
        };
      },
      { ids, thread: threadA }
    );

  // The read mark still works once the thread stands in its block. First the reader's wheel
  // brings A's first unread reply wholly into view while the newest message stands less than three
  // quarters in view, and the page marks nothing: on the same content the base marks no more than
  // the candidate (`r4-marks.json`). Then the wheel brings the newest message three quarters into
  // view, and after the dwell, not before, the page sends one mark, through the row's newest reply.
  const expectNewestMarked = async () => {
    expect(
      readMarks,
      "cannot decide: the page marked the thread read through its newest reply before the reader scrolled to it"
    ).not.toContain(newestShownAt);
    const readThroughNow = Math.max(4, ...readMarks.map(markedReply));
    expect(
      readThroughNow,
      "cannot decide: the reader's read state leaves no unread reply before the newest message"
    ).toBeLessThan(replies.length - 1);
    const firstUnreadTurn = replies[readThroughNow].id;
    const placing = await page.evaluate(
      ({ first, newest, thread }) => {
        const scroller = document.querySelector("[data-inbox-pane-scroller]");
        const column = scroller?.getBoundingClientRect();
        const box = (id: string) =>
          document
            .querySelector(`${thread} [data-inbox-thread-turn="${id}"]`)
            ?.getBoundingClientRect();
        const unread = box(first);
        const latest = box(newest);
        if (
          scroller == null ||
          column === undefined ||
          unread === undefined ||
          latest === undefined
        ) {
          throw new Error("the column, A's first unread reply or its newest message is not drawn");
        }
        const at = (rect: DOMRect) => ({
          bottom: rect.bottom - column.top + scroller.scrollTop,
          top: rect.top - column.top + scroller.scrollTop,
        });
        const reply = at(unread);
        const message = at(latest);
        const height = column.height;
        // The lowest scroll that holds the reply wholly inside the column shows the least of the
        // newest message, which stands below it.
        const target = Math.min(
          scroller.scrollHeight - scroller.clientHeight,
          Math.max(0, Math.ceil(reply.bottom - height + 2))
        );
        const shown = Math.min(message.bottom, target + height) - Math.max(message.top, target);
        return {
          column: height,
          fits: target <= reply.top && target + height >= reply.bottom,
          from: scroller.scrollTop,
          newest: message.bottom - message.top,
          newestShare: Math.max(0, shown) / (message.bottom - message.top),
          reply: reply.bottom - reply.top,
          target,
        };
      },
      { first: firstUnreadTurn, newest: newestTurn, thread: threadA }
    );
    expect(
      placing.fits && placing.newestShare < 0.75,
      `cannot decide: no one scroll holds reply ${readThroughNow + 1} (${placing.reply} px) wholly in the column (${placing.column} px) with the newest message (${placing.newest} px) under three quarters in view (${placing.newestShare} at that scroll)`
    ).toBe(true);
    const marksBefore = [...readMarks];
    await pane.locator("[data-inbox-pane-scroller]").first().hover();
    await page.mouse.wheel(0, placing.target - placing.from);
    await expect
      .poll(async () => Math.abs((await shownShares([])).scrollTop - placing.target) <= 1, {
        message: `the reader's wheel brings the column to scroll ${placing.target}, which holds the reply`,
      })
      .toBe(true);
    const frame = await settledValue(
      "the read marks, the column and the two turns' shares after the wheel to the unread reply",
      async () => ({
        ...(await shownShares([firstUnreadTurn, newestTurn])),
        marks: [...readMarks],
      }),
      { intervals: [2 * DWELL_MS], timeout: 15_000 }
    );
    const evidence = {
      build: PARITY_BUILD,
      firstUnread: readThroughNow + 1,
      marksAfter: frame.marks,
      marksBefore,
      scrollTop: frame.scrollTop,
      shares: { firstUnread: frame.shares[0], newest: frame.shares[1] },
    };
    const marksPath = info.outputPath("r4-marks.json");
    await writeFile(marksPath, JSON.stringify(evidence, null, 2));
    await info.attach("r4-marks.json", { contentType: "application/json", path: marksPath });
    expect(
      evidence.shares,
      "cannot decide: the column did not hold the unread reply wholly with the newest message under three quarters"
    ).toEqual({ firstUnread: 1, newest: expect.any(Number) });
    expect(frame.shares[1], "cannot decide: the newest message's share in that frame").toBeLessThan(
      0.75
    );
    expect(
      frame.marks.slice(marksBefore.length),
      `the read marks the page sent while reply ${readThroughNow + 1} stood wholly in view and the newest message did not stand three quarters in view`
    ).toEqual([]);
    const before = readMarks.length;
    const below = await page.evaluate(
      ({ id, thread }) => {
        const column = document
          .querySelector("[data-inbox-pane-scroller]")
          ?.getBoundingClientRect();
        const turn = document
          .querySelector(`${thread} [data-inbox-thread-turn="${id}"]`)
          ?.getBoundingClientRect();
        if (column === undefined || turn === undefined) {
          throw new Error("the column or thread A's newest message is not drawn");
        }
        return Math.ceil(turn.bottom - column.bottom + 8);
      },
      { id: newestTurn, thread: threadA }
    );
    expect(below, "cannot decide: the newest message already stands in view").toBeGreaterThan(0);
    await pane.locator("[data-inbox-pane-scroller]").first().hover();
    const wheeled = Date.now();
    await page.mouse.wheel(0, below);
    await expect
      .poll(newestShown, {
        message: "the reader's wheel brings the newest message three quarters into view",
      })
      .toBe(true);
    await expect
      .poll(() => readMarks.slice(before), {
        message: "the read mark once the newest message dwelled in view",
        timeout: 15_000,
      })
      .toEqual([newestShownAt]);
    expect(
      readMarkTimes[before] - wheeled,
      "how long after the reader's wheel the read mark went, against the dwell"
    ).toBeGreaterThanOrEqual(DWELL_MS);
    expect(
      await settledValue(
        "the read marks after the newest message dwelled",
        async () => readMarks.slice(before),
        { intervals: [2 * DWELL_MS], timeout: 15_000 }
      ),
      "the read marks the reader's wheel led to"
    ).toEqual([newestShownAt]);
  };
  const fold = placedA.getByRole("button", { name: /^Show \d+ earlier repl/ });
  if (candidate) {
    await expect(fold, "cannot decide: thread A draws no folded reply group").toBeVisible();
  }

  // A scroller give-back: the ten-column table stops overflowing once the column widens. After the
  // reopen the table keeps its sideways offset wherever the base keeps it.
  const wide = placedA.locator(`[data-inbox-thread-turn="${replies[4].id}"] table`);
  if (candidate) {
    await expect(
      wide,
      "cannot decide: the ten-column table is not named as a scroller"
    ).toHaveAttribute("aria-label", /.+/);
  }
  await page.setViewportSize({ height: 720, width: 2400 });
  if (candidate) {
    await expect(
      wide,
      "cannot decide: the ten-column table was never given back"
    ).not.toHaveAttribute("aria-label");
  } else await nextFrames(page);
  await page.setViewportSize({ height: 720, width: 1280 });
  if (candidate) await expect(wide).toHaveAttribute("aria-label", /.+/);
  else await nextFrames(page);
  const offset = await wide.evaluate((element) => {
    element.scrollLeft = 64;
    return element.scrollLeft;
  });
  if (candidate) {
    expect(offset, "cannot decide: the table does not scroll sideways").toBeGreaterThan(0);
  }

  // A live edit to one body while the reader holds a selection in another.
  const rootWords = await selectWords(`${threadA} [data-inbox-thread-turn="${root.id}"]`, 0, 12);
  await editComment(replies[6].id, { body: "Reply seven, changed by a live edit." }, asSession());
  await expect(placedA.getByText("Reply seven, changed by a live edit.")).toBeVisible();
  if (candidate) {
    expect(
      await heldSelection(),
      "the selection in the root after a live edit of reply seven"
    ).toEqual({
      kept: true,
      text: rootWords,
    });
  }

  // Each reopen goes to B and back to A in the page's own history, as a reader's back and
  // forward do, so no press moves the focus out of the composer.
  const reopen = async () => {
    await navigateInApp(page, `/?assignee=everyone&item=${encodeURIComponent(rowB)}`);
    await expect(rowOf(rowB)).toHaveAttribute("data-inbox-selected", "true");
    await expect(pane.locator(`[data-inbox-thread="${other.id}"]`)).toBeVisible();
    await navigateInApp(page, `/?assignee=everyone&item=${encodeURIComponent(rowA)}`);
    await expect(rowOf(rowA), "the selected row after the reopen").toHaveAttribute(
      "data-inbox-selected",
      "true"
    );
    await expect(placedA).toBeVisible();
  };

  // A pending send survives a reopen, and so does its refusal.
  const comments = `**/api/v1/issues/${issue.key}/comments`;
  const refuse = await refusePosts(page, comments);
  const field = await showReplyBox(page);
  await field.fill(REOPEN_SENT);
  await pane.getByRole("button", { exact: true, name: "Send" }).click();
  if (candidate) await expect(field, "the send is out").toBeDisabled();
  await reopen();
  if (candidate) {
    await expect(field, "the pending send after the reopen").toBeDisabled();
    await expect(field).toHaveValue(REOPEN_SENT);
  }
  refuse();
  if (candidate) {
    await expect(pane.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(field).toBeEnabled();
  } else await nextFrames(page);
  await reopen();
  if (candidate) {
    await expect(pane.getByText(WRITE_REFUSED_TEXT), "the refusal after the reopen").toBeVisible();
    await expect(field).toHaveValue(REOPEN_SENT);
  }
  await page.unroute(comments);

  // The sampled reopen: the reader writes a draft and leaves a caret and a selection in it. A
  // reopen is a new open, so its first placed frame shows the turn the base's unread-selection and
  // reading-order rules pick for the read state the reader left (the first reply written after
  // the reader's read mark, else the thread's first turn) with its start inside the column, and
  // the comment's mark in view wherever the mark and that start fit in one column; where they do
  // not, the turn keeps its place at the column's top. From that frame until the open settles
  // the content-relative reading position moves by no more than a pixel in any frame, and no
  // scroll call moves it away.
  await showReplyBox(page);
  await field.fill(REOPEN_DRAFT);
  await field.evaluate((box) => {
    if (!(box instanceof HTMLTextAreaElement)) throw new Error("the reply box is no textarea");
    box.focus();
    box.setSelectionRange(2, 6, "backward");
    Reflect.set(window, "__composer", box);
  });
  // Thread A stands read through reply four, as seeded, and through each reply a mark the page
  // has sent since names.
  const markedSoFar = readMarks.map(markedReply);
  const readThrough = Math.max(4, ...markedSoFar);
  const firstUnread = readThrough < replies.length ? readThrough + 1 : 0;
  const readingPlace = await sampleReadingPlace(page, {
    chosen: firstUnread === 0 ? root.id : replies[firstUnread - 1].id,
    host: placedHost,
    mark: markId,
    row: `[data-inbox-row="${rowA}"]`,
    turns: [root.id, ...replies.map((reply) => reply.id)],
  });
  await reopen();
  await expect(placedA.locator("[data-markdown-pending]")).toHaveCount(0);
  await expect(placedA.locator(".dispatch-mermaid svg")).toHaveCount(1);
  await nextFrames(page);
  await nextFrames(page);
  const place = await readingPlace();
  const first = place.first;
  if (first === null)
    throw new Error("cannot decide: no frame showed thread A placed again after B");
  const scenario = await reopenScenario(page, info);
  const tables = await placedA
    .locator("table")
    .evaluateAll((all) => all.map((table) => table.scrollLeft));
  // The reply box drawn for A after the reopen, and whether the box the draft was typed into
  // before it is still that element on the page. This row opens the reply box only after
  // placement, so it judges the box across a reopen; across placement within one open, the
  // draft, focus, caret and selection are held by inbox-document-place.e2e.ts's rows "placement
  // keeps the reply's draft, focus, caret and selection, the open fold, and the turn the reader
  // reads where it stands", "precomputed placement: a successful early reply survives older
  // document bytes", "a decision's answer box keeps its pick, draft, focus, caret and selection
  // through placement", "early actions: Change answer saves and Cancel restores before older
  // placement arrives" and "early actions: settled-thread replies and header copies retain their
  // targets through placement", and by PaneDocument.test.tsx's "placement keeps the reply the
  // reader started, its focus and its caret".
  const composer: ComposerState = await field.evaluateAll((boxes) => {
    const area = boxes[0] as HTMLTextAreaElement | undefined;
    const savedConnected = (Reflect.get(window, "__composer") as HTMLTextAreaElement).isConnected;
    return area === undefined
      ? { caret: [], drawn: false, focused: false, savedConnected, value: "" }
      : {
          caret: [area.selectionStart, area.selectionEnd, area.selectionDirection],
          drawn: true,
          focused: document.activeElement === area,
          savedConnected,
          value: area.value,
        };
  });
  if (!candidate) {
    const recorded: BaseReopen = {
      ...scenario,
      composer,
      first,
      firstOpenExposure,
      marks: marksAfterFirstOpen,
      tables,
    };
    const path = info.outputPath(BASE_REOPEN_FILE);
    await writeFile(path, JSON.stringify(recorded, null, 2));
    await info.attach(BASE_REOPEN_FILE, { contentType: "application/json", path });
    await expectNewestMarked();
    return;
  }
  const frozen = process.env.DISPATCH_E2E_THREAD_PARITY_FROZEN_BASE ?? "";
  expect(
    frozen,
    "cannot decide: DISPATCH_E2E_THREAD_PARITY_FROZEN_BASE names no frozen base commit for the base record to be held to"
  ).not.toBe("");
  const records = await readBaseReopens();
  expect(
    records.length,
    `cannot decide: ${records.length} base records of the sampled reopen under DISPATCH_E2E_THREAD_PARITY_BASE_RESULTS, where one is needed`
  ).toBe(1);
  const [base] = records;
  expect(
    {
      chromium: base.chromium,
      commit: base.commit,
      spec: base.spec,
      viewport: base.viewport,
    },
    "cannot decide: the base record is not of this scenario: its commit against the frozen base, and its spec file, Chromium and viewport against this run's"
  ).toEqual({ ...scenario, commit: frozen });
  expect(
    tables,
    "each of A's tables by its sideways offset once the reopen settled, against the base's: kept wherever the base keeps one, and otherwise as the base"
  ).toEqual(base.tables);
  expect(
    markedSoFar.filter((reply) => reply < 0),
    "cannot decide: a read mark the page sent names no reply of thread A"
  ).toEqual([]);
  const chosen = place.placed?.chosen ?? null;
  const mark = place.placed?.mark ?? null;
  const height = place.placed?.column ?? Number.NaN;
  if (chosen === null || mark === null) {
    throw new Error(
      `cannot decide: A's first placed frame draws ${chosen === null ? `no turn ${firstUnread}` : "no comment mark"}`
    );
  }
  const bothFit = Math.max(mark.bottom, chosen.top) - Math.min(mark.top, chosen.top) <= height;
  const markInView = mark.top >= -1 && mark.bottom <= height + 1;
  expect(
    {
      placement: bothFit ? markInView : Math.abs(chosen.top) <= 1,
      start: chosen.top >= -1 && chosen.top < height,
    },
    `A's first placed frame after the reopen: turn ${firstUnread} (the base's unread-selection rule for a thread read through reply ${readThrough}: its first unread reply, else its first turn) with its start inside the column, and the comment's mark in view where the two fit in one column (${bothFit ? "they do" : "they do not"}), else that turn keeping its place at the column's top; the turn at ${JSON.stringify(chosen)}, the mark at ${JSON.stringify(mark)}, the column ${height} px tall`
  ).toEqual({ placement: true, start: true });
  expect(
    place.moves.filter((move) => move > 1),
    "frames in which the content-relative reading position moved by more than a pixel"
  ).toEqual([]);
  expect(
    place.calls.filter((call) => Math.abs(call.to - first.top) > 1),
    "scroll calls after A's first placed frame that moved its turn away from where that frame showed it"
  ).toEqual([]);
  // Across a reopen the reply box is judged by the base's: it holds the draft again, and its focus,
  // its caret and whether the box typed into is still the element on the page are the base's.
  const baseComposer = (base as Partial<BaseReopen>).composer;
  if (baseComposer === undefined) {
    throw new Error("cannot decide: the base record holds no composer after the reopen");
  }
  expect(
    {
      caret: composer.caret,
      focused: composer.focused,
      savedConnected: composer.savedConnected,
      value: composer.value,
    },
    "the reply box drawn for A after the reopen: its draft, and its focus, caret and whether the box typed into is still on the page, against the base's"
  ).toEqual({
    caret: baseComposer.caret,
    focused: baseComposer.focused,
    savedConnected: baseComposer.savedConnected,
    value: REOPEN_DRAFT,
  });
  await expect(fold, "the folded reply group after the reopen").toBeVisible();
  expect(await codeBlock(), "reply six's code block after the reopen: wrapped and whole").toEqual({
    fits: true,
    overflow: 0,
    words: codeLine,
  });
  expect(readMarks, "the read marks the page sent, after three reopens").toEqual(firstRead.marks);
  await expectNewestMarked();

  // A reply sent after the reopen lands under thread A's root, on the issue.
  await pane.getByRole("button", { exact: true, name: "Send" }).click();
  // The draft's words stand in the reply box until the send lands, so the stored reply is read
  // from Dispatch until it holds it, and the words are then looked for in a turn.
  const sent = async () =>
    ((await getComment(root.id)).replies ?? []).filter((reply) => reply.body === REOPEN_DRAFT);
  await expect
    .poll(sent, {
      message: "the reply sent after the reopen, as Dispatch stored it",
      timeout: 15_000,
    })
    .toMatchObject([{ ask_id: null, issue_key: issue.key, reply_to: root.id }]);
  await expect(
    placedA.locator("[data-inbox-thread-turn]").filter({ hasText: REOPEN_DRAFT }),
    "the reply sent after the reopen, drawn as a turn of thread A"
  ).toBeVisible();
  expect(
    await sent(),
    "the replies Dispatch stored for the one Send after the reopen"
  ).toHaveLength(1);
  expect(
    await timedElements(threadA),
    "writes of elementtiming to elements in the page, and thread A's timed elements whose words changed after they went in"
  ).toEqual({ changed: [], writes: [] });
});
