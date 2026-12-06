/** Dashboard's composer census items and their rows in `draft-matrix.thread-item.test.tsx`. */
import { answers, type CoverageEntry, cells } from "../../__tests__/composer-census/coverage";

const HOST = "Dashboard thread item";
const TYPED = ["typed"];
const REPLY = "ReplyThread | ReplyThread <MentionComposer mutationKey={replySendKey(root.id)}>";
// An ask row of the list draws the one ask card (`issue-page/AskRowCard`), whose reply composer
// and answer field the census follows up to the card and the body and no further, so they are
// the ask matrix's items (`inbox/draft-matrix.ask.coverage.ts`), not this list's.

const REASONS = {
  1: "1. An item belongs to its issue. Changing issues on today's page remounts IssueDetail, not the owner of a mounted composer. The return to an issue draws its rows again, as the list-removal row does.",
} as const;

const issueAddress = { reason: REASONS[1] };
const reads = (kind: string) =>
  cells(`${HOST} · a thread read waits, then answers · ${kind}`, TYPED);
const pages = (kind: string) => cells(`${HOST} · the next five are shown · ${kind}`, TYPED);
const returns = (kind: string) =>
  cells(`${HOST} · an item leaves the list, then returns · ${kind}`, TYPED);
const allReturns = ["comment", "message", "ask"].flatMap(returns);
const allPages = ["comment", "message", "ask"].flatMap(pages);

export const coverage: readonly CoverageEntry[] = [
  ...answers(
    `${REPLY} | address prop | mutationKey={replySendKey(root.id)}`,
    returns("comment"),
    returns("message")
  ),
  ...answers(`${REPLY} | address prop | owner={{ issueKey, kind: "issue" }}`, issueAddress),
  ...answers(
    `${REPLY} | address prop | replyTo={{ actor: root.author, excerpt: "", id: root.id, parentKind, ...(thread === undefined ? {} : { thread }), }}`,
    returns("comment"),
    returns("message")
  ),
  ...answers(
    `${REPLY} | conditional | !(postDeletion(root) !== null) ? …`,
    cells(`${HOST} · the root is deleted · comment`, TYPED),
    cells(`${HOST} · the root is deleted · message`, TYPED)
  ),
  ...answers(
    `${REPLY} | lifetime | <MentionComposer mutationKey={replySendKey(root.id)}>`,
    cells(`${HOST} · the page reloaded, then back · comment`),
    cells(`${HOST} · the page reloaded, then back · message`)
  ),
  ...answers(
    "CommentThread | ReplyThread | early return | if (read === undefined) return …",
    reads("comment")
  ),
  ...answers("CommentThread | ReplyThread | address prop | issueKey={issueKey}", issueAddress),
  ...answers(
    'CommentThread | ReplyThread | address prop | parentKind="comment"',
    returns("comment")
  ),
  ...answers("CommentThread | ReplyThread | address prop | root={root}", returns("comment")),
  ...answers(
    "MessageThread | ReplyThread | early return | if (read === undefined) return …",
    reads("message")
  ),
  ...answers("MessageThread | ReplyThread | address prop | issueKey={issueKey}", issueAddress),
  ...answers(
    'MessageThread | ReplyThread | address prop | parentKind="message"',
    returns("message")
  ),
  ...answers("MessageThread | ReplyThread | address prop | root={root}", returns("message")),
  ...answers(
    'MessageThread | ReplyThread | address prop | thread={ target === null || target === undefined ? undefined : { delivery: deliveryMode(last?.delivery ?? "") ?? "steer", target } }',
    returns("message")
  ),

  ...answers(
    'ThreadItem | CommentThread | conditional | switch (row.kind) case "comment"',
    returns("comment")
  ),
  ...answers("ThreadItem | CommentThread | address prop | issueKey={issueKey}", issueAddress),
  ...answers("ThreadItem | CommentThread | address prop | row={row}", returns("comment")),
  ...answers(
    'ThreadItem | MessageThread | conditional | switch (row.kind) case "message"',
    returns("message")
  ),
  ...answers("ThreadItem | MessageThread | address prop | issueKey={issueKey}", issueAddress),
  ...answers("ThreadItem | MessageThread | address prop | row={row}", returns("message")),
  ...answers('ItemBody | ThreadItem | conditional | switch (item.kind) case "thread"', allReturns),
  ...answers("ItemBody | ThreadItem | address prop | issueKey={issue.key}", issueAddress),
  ...answers("ItemBody | ThreadItem | address prop | row={item.row}", allReturns),

  ...answers(
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the census key contains the JSX key's source text.
    "WaitingList | ItemBody | key | <li key={`${item.kind}-${item.id}`}>",
    allPages,
    allReturns
  ),
  ...answers("WaitingList | ItemBody | conditional | drawn by shown.map(…)", allPages, allReturns),
  ...answers("WaitingList | ItemBody | conditional | !(items.length === 0) ? …", allReturns),
  ...answers(
    "WaitingList | ItemBody | conditional | !(items === undefined || issue === undefined) ? …",
    allReturns
  ),
  ...answers("WaitingList | ItemBody | address prop | issue={issue}", issueAddress),
  ...answers("WaitingList | ItemBody | address prop | item={item}", allReturns),
  ...answers("DashboardTab | WaitingList | address prop | drawn={drawn}", allPages),
  ...answers("DashboardTab | WaitingList | address prop | issue={issue.data}", issueAddress),
  ...answers(
    "DashboardTab | WaitingList | address prop | items={loaded ? items : undefined}",
    allReturns
  ),
];
