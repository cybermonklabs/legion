/** @stack real
 *  What each thread of an issue lists under is the server's decision: which threads a person wrote
 *  in or no person wrote in (`person=`), each thread's last activity and its page position
 *  (`order=activity`, `before`, `remaining`), which threads the reader wrote in and has not read
 *  (`me/replies` and its read marks), the reader's last read of the issue and the event log past
 *  it, and the records each write the rows send is stored as, which a recording would freeze. */

import type { Locator, Page } from "@playwright/test";

import { getComment } from "./api";
import { openCardMore, openFootConversation } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import { phase } from "./issue-page";
import {
  allThreads,
  drawEveryPage,
  GONE_NODE,
  loadThreads,
  openedRecord,
  openRow,
  readAs,
  SELECTORS,
  type ServerThread,
  seedThreads,
  threadRow,
} from "./issue-page-threads";
import { expect, test } from "./test";

test.use({ conversation: "rule" });

function shippedList(page: Page): Locator {
  return page.locator("#issue-threads-panel").getByRole("list", { exact: true, name: "Threads" });
}

function shippedRow(page: Page, id: string): Locator {
  return shippedList(page).locator(`[data-inbox-row="${replyRowId(id)}"]`);
}

function shippedPane(page: Page): Locator {
  return page.locator("#issue-threads-panel [data-testid='inbox-pane']");
}

function turnOf(page: Page, id: string): Locator {
  return shippedPane(page).locator(`[data-inbox-thread-turn="${id}"]`);
}

function treeRowOf(page: Page, id: string): Locator {
  return page.getByTestId("tree-tab").locator(`[data-tree-row="comment/${id}"]`);
}

async function drawAllRows(page: Page, key: string): Promise<void> {
  await page.goto(`/issues/${key}/threads`);
  const rows = shippedList(page).locator("[data-inbox-row]");
  await expect(rows.first(), "Threads draws no row under All").toBeVisible();
  for (;;) {
    const more = shippedList(page).locator("[data-issue-threads-more]");
    if ((await more.count()) === 0) return;
    const drawn = await rows.count();
    await more.first().click();
    await expect
      .poll(() => rows.count(), { message: "Show more in Threads drew no further row" })
      .toBeGreaterThan(drawn);
  }
}

async function expectFirstTurn(page: Page, id: string): Promise<void> {
  await expect(
    turnOf(page, id),
    `the thread of ${id} draws no turn of its first entry`
  ).toHaveCount(1);
}

async function openThread(page: Page, key: string, id: string): Promise<void> {
  await shippedRow(page, id).locator("time").first().click();
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/threads/${id}(\\?|$)`));
  await expectFirstTurn(page, id);
}

async function openPageOf(page: Page, key: string, id: string): Promise<void> {
  await page.goto(`/issues/${key}/threads/${id}`);
  await expectFirstTurn(page, id);
  const more = await openCardMore(shippedPane(page));
  await more.getByRole("menuitem", { exact: true, name: "Open page" }).click();
}

// SLOW(>=2s): the whole seed, then every page of All drawn, three threads opened, one reply sent
test("a reply with a quote is a turn of its post's thread in Threads, drawn once with its time, and Open page takes a post's thread to its row in Conversation", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const { comments, messages } = seed;
    const threads = [...(await allThreads(key)).values()];
    const threadOf = (id: string): ServerThread => {
      const found = threads.find((thread) => thread.entries.some((entry) => entry.id === id));
      if (found === undefined) throw new Error(`${id} is no entry of the server's threads`);
      return found;
    };
    const quoted = [
      { foot: false, post: comments.post, quote: comments.postQuote },
      { foot: false, post: messages.quoting, quote: messages.quotingReply },
      { foot: true, post: comments.text, quote: comments.textQuote },
    ] as const;

    await drawAllRows(page, key);
    for (const { post, quote } of quoted) {
      await expect(
        shippedRow(page, post),
        `the thread of ${post} is not one row of Threads under All`
      ).toHaveCount(1);
      await expect(
        shippedRow(page, quote),
        `the reply with a quote ${quote} begins a row of its own`
      ).toHaveCount(0);
    }

    for (const { foot, post, quote } of quoted) {
      const thread = threadOf(post);
      expect(
        thread.entries.map((entry) => entry.id),
        `the server keeps ${quote} out of the thread of ${post}`
      ).toContain(quote);
      await openThread(page, key, post);
      if (foot) await openFootConversation(shippedPane(page).locator("[data-held-foot]"));
      for (const entry of thread.entries.filter((one) => !one.id.includes("#"))) {
        const turn = turnOf(page, entry.id);
        await expect(turn, `${entry.id} is not one turn of the thread of ${post}`).toHaveCount(1);
        await expect
          .poll(
            async () => {
              const at = await turn.locator("time[datetime]").first().getAttribute("datetime");
              return Date.parse(at ?? "");
            },
            { message: `the turn ${entry.id} draws no time of its creation` }
          )
          .toBe(Date.parse(entry.at));
      }
    }

    const onText = threadOf(comments.text).records.find(
      (record) => record.id === comments.text
    )?.quote;
    expect(onText, "the seed's comment on text stores no words it quotes").toBeTruthy();
    await openThread(page, key, comments.text);
    await expect(
      shippedPane(page),
      "the thread on text draws no words it quotes in its document"
    ).toContainText(onText ?? "");

    const words = "Fifty would scroll.";
    await openThread(page, key, comments.post);
    await shippedPane(page).getByRole("textbox", { exact: true, name: "Reply" }).fill(words);
    await shippedPane(page).getByRole("button", { exact: true, name: "Send" }).click();
    const replyId = async () =>
      ((await getComment(comments.post)).replies ?? []).find((one) => one.body === words)?.id;
    await expect
      .poll(replyId, { message: "the reply from the thread's box is not stored in its thread" })
      .toBeDefined();
    const sent = (await replyId()) ?? "";
    await page.reload();
    await expect(
      turnOf(page, sent),
      "the reply sent from the thread's box is not drawn in it after a reload"
    ).toHaveCount(1);

    for (const post of [comments.post, messages.quoting]) {
      await openPageOf(page, key, post);
      const row = treeRowOf(page, post);
      await expect(row, `Open page of the thread of ${post} draws no row of it`).toBeVisible();
      await expect(
        row,
        `Open page of the thread of ${post} does not focus its row in Conversation`
      ).toBeFocused();
    }
    await openPageOf(page, key, comments.text);
    await expect(
      page,
      "Open page of the thread on text, whose comment is no row of Conversation, leaves its thread in Threads"
    ).toHaveURL(new RegExp(`/issues/${key}/threads/${comments.text}(\\?|$)`));
    await expect(turnOf(page, comments.text)).toHaveCount(1);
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
