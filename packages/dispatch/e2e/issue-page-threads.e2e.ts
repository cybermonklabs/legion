/** @stack real
 *  What each thread of an issue lists under is the server's decision: which threads a person wrote
 *  in or no person wrote in (`person=`), each thread's last activity and its page position
 *  (`order=activity`, `before`, `remaining`), which threads the reader wrote in and has not read
 *  (`me/replies` and its read marks), the reader's last read of the issue and the event log past
 *  it, and the records each write the rows send is stored as, which a recording would freeze. */

import type { Locator, Page, Response } from "@playwright/test";

import { PRESET_NAMES } from "../web/src/features/issue-page/page-words";
import { getComment } from "./api";
import { phase } from "./issue-page";
import { expectOpeningLanded, nodeRow } from "./issue-page-g";
import { expectActivePreset, focusedNodeId } from "./issue-page-i";
import {
  allThreads,
  drawEveryPage,
  drawnEntries,
  expectedRow,
  GONE_NODE,
  loadThreads,
  markReads,
  OPEN_IN_CONVERSATION,
  openedRecord,
  openRow,
  REPLY_BOX,
  readAs,
  recordBox,
  recordEntry,
  SELECTORS,
  SEND,
  type ServerThread,
  seedThreads,
  type ThreadRecord,
  threadRow,
} from "./issue-page-threads";
import { expect, test } from "./test";

test.use({ conversation: "rule" });

async function createdId(response: Response): Promise<string> {
  const body: unknown = await response.json();
  if (typeof body !== "object" || body === null || !("id" in body) || typeof body.id !== "string") {
    throw new Error(`the write answered no id: ${JSON.stringify(body)}`);
  }
  return body.id;
}

async function recordsById(
  key: string
): Promise<ReadonlyMap<string, { readonly record: ThreadRecord; readonly thread: ServerThread }>> {
  const records = new Map<string, { record: ThreadRecord; thread: ServerThread }>();
  for (const thread of (await allThreads(key)).values()) {
    for (const record of thread.records) records.set(record.id, { record, thread });
  }
  return records;
}

function answerTo(page: Page, method: string, path: string) {
  return page.waitForResponse(
    (response) =>
      response.request().method() === method && new URL(response.url()).pathname === path
  );
}

async function sendFromBox(
  page: Page,
  box: Locator,
  words: string,
  path: string,
  field: string = REPLY_BOX
): Promise<{ readonly id: string; readonly sent: Record<string, unknown> }> {
  await box.getByRole("textbox", { exact: true, name: field }).fill(words);
  const answered = answerTo(page, "POST", path);
  await box.getByRole("button", { exact: true, name: SEND }).click();
  const response = await answered;
  expect(response.status(), `the send from the box answered ${response.status()}`).toBe(201);
  const sent: Record<string, unknown> = response.request().postDataJSON();
  return { id: await createdId(response), sent };
}

function preorder(record: ThreadRecord): { readonly id: string; readonly depth: number }[] {
  const children = new Map<string, ThreadRecord["entries"][number][]>();
  for (const entry of record.entries.slice(1)) {
    const parent =
      entry.answers !== null && record.ids.has(entry.answers) ? entry.answers : record.root.id;
    children.set(parent, [...(children.get(parent) ?? []), entry]);
  }
  const order: { id: string; depth: number }[] = [];
  const walk = (id: string, depth: number) => {
    order.push({ depth, id });
    for (const child of children.get(id) ?? []) walk(child.id, depth + 1);
  };
  walk(record.root.id, 0);
  return order.filter((entry) => !entry.id.includes("#"));
}

async function expectEntriesDrawn(page: Page, record: ThreadRecord, where: string): Promise<void> {
  const expected = preorder(record);
  const drawn = await drawnEntries(page);
  expect(
    drawn.map(({ depth, id }) => ({ depth, id })),
    `${where}: the record draws its entries out of the order and depth R9 gives`
  ).toEqual(expected);
  const left = new Map(drawn.map((entry) => [entry.id, entry.left]));
  for (const entry of record.entries.slice(1)) {
    if (entry.answers === null || !record.ids.has(entry.answers)) continue;
    expect(
      (left.get(entry.id) ?? 0) > (left.get(entry.answers) ?? 0),
      `${where}: the reply ${entry.id} stands at the indent of the entry it answers`
    ).toBe(true);
  }
  for (const entry of record.entries) {
    const shown = drawn.find((one) => one.id === entry.id);
    if (shown === undefined) continue;
    expect(
      shown.time !== null && Date.parse(shown.time) === Date.parse(entry.at),
      `${where}: the entry ${entry.id} draws no time of its creation`
    ).toBe(true);
  }
}

// SLOW(>=2s): the whole seed, then every page of All drawn, four records opened, one reply sent
test("a reply with a quote begins its own record, and a thread on a deleted node keeps its row with a mark", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const { comments, messages } = seed;
    const linked = [
      { id: comments.postQuote, post: comments.post, segment: "comments" },
      { id: messages.quotingReply, post: messages.quoting, segment: "comments" },
    ] as const;
    const [records, reads] = await Promise.all([recordsById(key), markReads(key)]);
    await loadThreads(page, key);
    await drawEveryPage(page, "All");

    for (const { id: quote, post } of linked) {
      await expect(
        threadRow(page, quote),
        `the reply with a quote ${quote} begins no row`
      ).toHaveCount(1);
      await expect(threadRow(page, post), `the post ${post} keeps no row of its own`).toHaveCount(
        1
      );
      for (const id of [post, quote]) {
        const known = records.get(id);
        expect(known, `${id} is no record of the server's pages`).toBeDefined();
        if (known === undefined) continue;
        const expected = expectedRow(known.record, known.thread, reads, key, seed.project);
        await expect(
          threadRow(page, id).locator(SELECTORS.mark),
          `the row of ${id} counts writes of another record`
        ).toHaveCount(expected.mark === null ? 0 : 1);
        if (expected.mark !== null) {
          await expect(threadRow(page, id).locator(SELECTORS.mark)).toHaveText(expected.mark);
        }
      }
    }
    await expect(
      threadRow(page, comments.textQuote),
      "the reply with a quote inside a record on text begins a row of its own"
    ).toHaveCount(0);

    const nodeLinks = new Map(
      linked.map(({ id, post, segment }) => [id, `/issues/${key}/${segment}/${post}`] as const)
    );
    for (const id of [comments.postQuote, comments.post, messages.quotingReply, comments.text]) {
      const known = records.get(id);
      if (known === undefined) continue;
      await openRow(page, key, id);
      await expectEntriesDrawn(page, known.record, `the record ${id}`);
      if (known.record.quote !== null) {
        await expect(
          openedRecord(page).locator(SELECTORS.quote),
          `the record on text ${id} draws no words it quotes above its root`
        ).toHaveText(known.record.quote);
      }
      const link = openedRecord(page).locator(SELECTORS.nodeLink);
      const href = nodeLinks.get(id);
      if (href === undefined) {
        await expect(
          link,
          `the record ${id}, on no text or with its link owed, draws a link to a node`
        ).toHaveCount(0);
      } else {
        await expect(link, `the record on text ${id} draws no link to its node`).toHaveText(
          OPEN_IN_CONVERSATION
        );
        await expect(link, `the link of ${id} goes elsewhere than its node`).toHaveAttribute(
          "href",
          href
        );
      }
      await page.goBack();
      await expect(openedRecord(page)).toHaveCount(0);
    }

    await openRow(page, key, comments.postQuote);
    const reply = await sendFromBox(
      page,
      recordBox(page, "foot"),
      "Fifty would scroll.",
      `/api/v1/issues/${key}/comments`
    );
    await page.reload();
    await expect(
      recordEntry(page, reply.id),
      "the reply sent in the quoting record is not drawn in it after a reload"
    ).toBeVisible();
    const stored = (await getComment(comments.post)).replies?.find((one) => one.id === reply.id);
    expect(stored?.answers, "the reply is stored answering another entry").toBe(comments.postQuote);

    for (const { id, post } of linked) {
      await loadThreads(page, key, id);
      await openedRecord(page).locator(SELECTORS.nodeLink).click();
      await expectActivePreset(page, PRESET_NAMES.conversation);
      await expectOpeningLanded(page);
      await expect(
        nodeRow(page, post).first(),
        `the link of ${id} opens no view that draws its node`
      ).toBeVisible();
      await expect
        .poll(() => focusedNodeId(page), {
          message: `the link of the record ${id} does not focus its node ${post} in Conversation`,
        })
        .toBe(post);
    }
  });
});

test.skip("a reply with a quote begins its own record, and a thread on a deleted node keeps its row with a mark: the deleted node's words and the node anchor @owed", {
  annotation: {
    description:
      "Owed on dispatch://INFRA-1253: the comments read carries node_anchor, and a node can be deleted in Graph, only once that part's node anchor is on the base, so this reading is skipped until then.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedThreads, async (page, seed) => {
    const page1 = await readAs<{
      readonly threads: readonly {
        readonly comment: {
          readonly id: string;
          readonly node_anchor?: { readonly node?: { readonly state?: string } };
        };
      }[];
    }>(`/api/v1/issues/${seed.key}/comments?order=activity&person=in&limit=20&node_anchor=true`);
    const gone = page1.threads.filter((row) => row.comment.node_anchor?.node?.state === "gone");
    expect(gone.length, "the seed holds no thread on a node deleted in Graph").toBeGreaterThan(0);
    await loadThreads(page, seed.key);
    await drawEveryPage(page, "All");
    for (const { comment } of gone) {
      const row = threadRow(page, comment.id);
      await expect(
        row.locator(SELECTORS.gone),
        "a row on a deleted node draws no words for it"
      ).toHaveText(GONE_NODE);
      await expect(
        row.locator(SELECTORS.mark),
        "a row on a deleted node draws no mark"
      ).toHaveCount(1);
      await openRow(page, seed.key, comment.id);
      await expect(openedRecord(page).locator(SELECTORS.gone)).toHaveText(GONE_NODE);
      await expect(openedRecord(page).locator(SELECTORS.nodeLink)).toHaveCount(0);
      await page.goBack();
    }
    await openRow(page, seed.key, seed.comments.text);
    await expect(
      openedRecord(page).locator(SELECTORS.nodeLink),
      "the record on text draws no link to its node"
    ).toHaveCount(1);
  });
});
