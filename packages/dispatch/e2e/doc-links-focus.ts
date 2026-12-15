/** The failed-reference focus check without a document or an open ask that can recover the
 * same query through the shared loader. Used by step (8) of c-doc-links. */
import { createComment, createIssue } from "./api";
import { type Entry, failRequests, readKeys, recordLedger } from "./doc-links-network";
import { type Drawn, marginState, readPostLinks, same, setHidden } from "./doc-links-page";
import type { ConversationPosts } from "./doc-links-seed";
import { needsYouCards } from "./editor";
import { conversationTurn, referenceAgent } from "./reference-surfaces";
import { settledState } from "./settled";
import { type Browser, expect } from "./test";
import { LOAD_QUIET_MS } from "./traffic";
import { asUser } from "./users";

/** Every post-reference family must recover through its own single read. A fresh issue has no
 * document links and no open asks, so no gathered observer can recover the same cache keys.
 * `keep` is handed every request the ledger recorded, whether the check passes or throws. */
export async function isolatedFocusRecovery(
  browser: Browser,
  target: string,
  linked: ConversationPosts,
  expected: readonly unknown[],
  normalize: (value: unknown) => unknown,
  keep: (entries: readonly Entry[]) => void
): Promise<{ failures: string[]; reading: unknown }> {
  const issue = await createIssue({ project: "CORE", title: "Conversation-only focus recovery" });
  const references = [
    `dispatch://${target}/comment/${linked.comment}`,
    `dispatch://${target}/ask/${linked.ask}`,
    `dispatch://${target}/message/${linked.message}`,
  ];
  const post = await createComment(
    issue.key,
    {
      body: `Only this Conversation reads these records:\n\n${references.map((ref) => `- ${ref}`).join("\n")}\n`,
    },
    referenceAgent
  );
  const keys = [
    readKeys.comment(linked.comment),
    readKeys.ask(linked.ask),
    readKeys.message(linked.message),
  ];
  const paths = [
    `/api/v1/comments/${linked.comment}`,
    `/api/v1/asks/${linked.ask}`,
    `/api/v1/issues/${target}/messages/${linked.message}`,
  ];
  const context = await asUser(browser, "alice", { viewport: { width: 1280, height: 800 } });
  const page = await context.newPage();
  const ledger = recordLedger(page, "isolated-focus", "");
  const removeFailures = await failRequests(page, (url) => paths.includes(url.pathname));
  const drawings = async (): Promise<readonly Drawn[]> => readPostLinks(page, "comment", post.id);
  const ofKey = (key: string) =>
    ledger.entries.filter((entry) => entry.reads.some((read) => read.key === key));
  try {
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { exact: true, name: "Conversation" }).click();
    const card = conversationTurn(page, "comment", post.id);
    const collapse = card.getByRole("button", { name: "Collapse thread" });
    const expand = card.getByRole("button", { name: "Expand thread" });
    const state = await settledState("the isolated Conversation comment", [
      ["open", collapse],
      ["shut", expand],
    ]);
    if (state === "shut") await expand.click();
    await card.scrollIntoViewIfNeeded();
    await expect(card).toBeInViewport();
    expect(await marginState(page), "the review margin stays open").toBe("open");
    await expect(needsYouCards(page), "the isolated issue has no open-ask cards").toHaveCount(0);
    await expect
      .poll(
        async () =>
          (await drawings()).length === references.length &&
          keys.every((key) => ofKey(key).some((entry) => entry.outcome === "failed")) &&
          ledger.traffic.quietFor(LOAD_QUIET_MS),
        { timeout: 60_000, message: "all three single-reference reads finish their failed retries" }
      )
      .toBe(true);
    await ledger.finished();
    for (const key of keys) {
      expect(
        ofKey(key).every((entry) => entry.multi === null && entry.outcome === "failed"),
        key
      ).toBe(true);
    }
    const before = normalize(await drawings());
    expect(before, "the failed references have not drawn their resolved titles").not.toEqual(
      expected
    );
    await removeFailures();
    const from = ledger.entries.length;
    const shownAt = Date.now();
    await setHidden(page, true);
    await setHidden(page, false);
    const recovered = () =>
      keys.every((key) =>
        ledger.entries
          .slice(from)
          .some(
            (entry) =>
              entry.multi === null &&
              entry.outcome === "ok" &&
              entry.reads.some((read) => read.key === key)
          )
      );
    const recovery: { at: number | null } = { at: null };
    await expect
      .poll(
        async () => {
          if (Date.now() > shownAt + 15_000) return "expired";
          if (!recovered() || !same(normalize(await drawings()), expected)) return "waiting";
          const readAt = Date.now();
          if (readAt > shownAt + 15_000) return "expired";
          recovery.at = readAt;
          return "recovered";
        },
        { timeout: 16_000, message: "single-reference focus recovery without a gathered observer" }
      )
      .not.toBe("waiting");
    await ledger.finished();
    const failures: string[] = [];
    if (recovery.at === null)
      failures.push(
        "isolated single comment, ask or message reference did not recover on focus within 15000 ms"
      );
    if (
      ledger.entries.some(
        (entry) => entry.multi !== null && entry.reads.some((read) => keys.includes(read.key))
      )
    ) {
      failures.push(
        "the isolated Conversation reference was also observed through the shared loader"
      );
    }
    return {
      failures,
      reading: {
        issue: issue.key,
        before,
        after: normalize(await drawings()),
        recovered_within_ms: recovery.at === null ? null : recovery.at - shownAt,
        attempts: Object.fromEntries(
          keys.map((key) => [
            String(normalize(key)),
            ofKey(key).map((entry) => ({
              outcome: entry.outcome,
              single: entry.multi === null,
              sent_at: entry.sentAt,
            })),
          ])
        ),
        requests_after_show: ledger.entries.slice(from).map((entry) => ({
          path: normalize(entry.path),
          outcome: entry.outcome,
          single: entry.multi === null,
        })),
      },
    };
  } finally {
    await ledger.finished();
    keep(ledger.entries);
    await context.close();
  }
}
