/** Threads' composer census items and their rows in `draft-matrix.threads.test.tsx`. */
import { answers, type CoverageEntry, cells } from "../../../__tests__/composer-census/coverage";

const HOST = "Threads record";
const TYPED = ["typed"];
const REPLY = "CommentBox | CommentBox <MentionComposer mutationKey={sendKey}>";
const EDIT = "CommentEditBox | CommentEditBox <MentionComposer mutationKey={mutationKey}>";

const REASONS = {
  1: "1. A box writes on the issue of the record it answers, and a record is one issue's: another issue's address draws another issue page with its own records, so no box of Threads moves from one issue to another.",
  2: "2. A record's kind is its thread's, which never changes, so each of its boxes writes a reply to a comment or a message for as long as the record is drawn, and a question's record, which is the ask card and draws boxes only in the card's replies (`replyBody`), is never another kind.",
  3: "3. The editor opens over the comment's words as the record holds them when Edit is pressed: a newer body that lands while it is open is the editor's own case, which the edit matrix holds (`conversation/draft-matrix.edit.test.tsx`).",
  4: "4. Whether a page or a lookup holds the record, the record the view drew last while its thread moves between pages, and the choice it opens under change neither the record drawn nor its key (`key={opened.id}`), so a box open in it stays mounted with its draft.",
  6: "6. addressActs stops a delayed OpenedRecord landing from focusing or scrolling after the reader acts. Passing the original grant through the slot and view changes no composer address, draft or mount.",
  7: "7. A question's record draws its ask card with the inline thread in the card's own frame, whose body the card draws framed, and hands every reply of it the record's body (`ThreadRecord.tsx` passes no `thread`, no `frame` and always `replyBody`), so the collapsed thread, a decision block's frame, an unframed body and a reply drawn without the record's parts never hold there: the reply box and the editor of a reply stand in that one inline thread.",
  8: "8. The card draws its thread through its body while the question is open and in its own place once it settles (`AskCard`'s `threadWithBox` and `completed`, `AskBody`'s early return): a question settled under an open box or editor draws the thread, and the box or the editor in it, again in that other place, under the record's same `open` and the same send name (`threads-reply` with the record and the reply, `threads-comment-edit` with the comment), so the draft that name keeps comes back, as it does for a box that goes and opens again.",
  9: "9. A reply's box and editor stand in that reply, which the card's thread draws once, by its id (`key={comment.id}`), among the newest replies or behind the fold (`threadLayout`, `EarlierReplies`), at the end of the thread the reader's order puts it (`composerFirst`): a reply the fold takes in or lets out, or the order moves, draws its box or editor again under the record's same `open` and the same send name, so the draft that name keeps comes back. The thread pins nothing in a question's record, which holds no document (`pinAnswer`), and a reply that stands in the thread keeps its list drawn and shown: the list is dropped or hidden only while it holds no reply.",
  10: "10. A question's record draws its card once the page's read of the issue's asks holds the question (`useIssueRowAsk`), and that read keeps its last answer while it is read again, so the card, and a box or an editor in its replies, stands for as long as the record is drawn.",
} as const;

const oneIssue = { reason: REASONS[1] };
const oneKind = { reason: REASONS[2] };
const oneRecord = { reason: REASONS[4] };
const goesFor = (kind: string) =>
  cells(`${HOST} · a reply box goes for another entry's, then opens again · ${kind}`, TYPED);
const leaves = cells(`${HOST} · the reader leaves a reply box, then opens it again`, TYPED);
const apart = cells(`${HOST} · the box at the foot and a reply box keep their own drafts`, TYPED);
const another = (box: string) =>
  cells(`${HOST} · another record opens, then the record again · ${box}`, TYPED);
const narrows = cells(`${HOST} · the window narrows below 1024 px, then widens`, TYPED);
const newThread = cells(`${HOST} · New thread opens, then the record again`, TYPED);
const sentThread = cells(`${HOST} · the thread New thread sent, then a page holds it`, TYPED);
const editGoes = cells(`${HOST} · an edit goes for a reply box, then opens again`, TYPED);
const reloaded = (box: string) => cells(`${HOST} · the page reloaded, then back · ${box}`, TYPED);
const everyBox = [another("foot"), another("reply"), another("edit")];

/** The items of a box (`CommentBox`) or an editor (`CommentEditBox`) that the record draws in a
 *  reply of a question's card (`ThreadRecord.tsx`'s `cardReplyBody`): where the record draws the
 *  card, and where the card, its body, its thread, the fold and the reply draw the reply's body. */
function inCard(mount: "CommentBox" | "CommentEditBox"): CoverageEntry[] {
  const card = { reason: REASONS[7] };
  const settles = { reason: REASONS[8] };
  const listed = { reason: REASONS[9] };
  return [
    ...answers(`OpenedRecord | ${mount} | conditional | if (record.kind === "ask")`, oneKind),
    ...answers(`OpenedRecord | ${mount} | conditional | !(cardRead === undefined) ? …`, {
      reason: REASONS[10],
    }),
    ...answers(`AskCard | ${mount} | conditional | !(thread === "collapsed") ? …`, card),
    ...answers(`AskCard | ${mount} | conditional | if (completed !== null && inBlock)`, card),
    ...answers(
      `AskCard | ${mount} | early return | if (completed !== null && inBlock) return …`,
      card
    ),
    ...answers(`AskCard | ${mount} | conditional | if (inBlock)`, card),
    ...answers(`AskCard | ${mount} | early return | if (inBlock) return …`, card),
    ...answers(`AskCard | ${mount} | conditional | (completed !== null) ? …`, settles),
    ...answers(`AskCard | ${mount} | conditional | !(completed !== null) ? …`, settles),
    ...answers(`AskCard | ${mount} | conditional | (completed === null) ? …`, settles),
    ...answers(`AskBody | ${mount} | conditional | !(threadWithBox === undefined) ? …`, settles),
    ...answers(`AskBody | ${mount} | early return | if (completed !== null) return …`, settles),
    ...answers(`AskBody | ${mount} | conditional | (inBlock) ? …`, card),
    ...answers(`AskBody | ${mount} | conditional | !(inBlock) ? …`, card),
    ...answers(`AskBody | ${mount} | conditional | (framed) ? …`, card),
    ...answers(`AskBody | ${mount} | conditional | !(framed) ? …`, card),
    ...answers(`AskThread | ${mount} | key | <AskReply key={comment.id}>`, listed),
    ...answers(`AskThread | ${mount} | conditional | drawn by shown.map(…)`, listed),
    ...answers(
      `AskThread | ${mount} | conditional | !(shown.length === 0 && (answerBox === undefined || composerFirst || pinAnswer)) ? …`,
      listed
    ),
    ...answers(`AskThread | ${mount} | conditional | <ul hidden={shown.length === 0}>`, listed),
    ...answers(`AskThread | ${mount} | conditional | drawn by folded.map(…)`, listed),
    ...answers(`AskThread | ${mount} | conditional | (composerFirst) ? …`, listed),
    ...answers(`AskThread | ${mount} | conditional | !(composerFirst) ? …`, listed),
    ...answers(`AskThread | ${mount} | conditional | !(pinsWhole) ? …`, listed),
    ...answers(`AskThread | ${mount} | conditional | if (pinsWhole)`, listed),
    ...answers(`AskThread | ${mount} | early return | if (pinsWhole) return …`, listed),
    ...answers(`EarlierReplies | ${mount} | conditional | (open) ? …`, listed),
    ...answers(`EarlierReplies | ${mount} | early return | if (count === 0) return …`, listed),
    ...answers(`AskReply | ${mount} | conditional | !(replyBody === undefined) ? …`, card),
  ];
}

export const coverage: readonly CoverageEntry[] = [
  ...answers(
    `${REPLY} | address prop | mutationKey={sendKey}`,
    goesFor("comment"),
    leaves,
    another("foot"),
    another("reply")
  ),
  ...answers(`${REPLY} | address prop | owner={owner}`, oneIssue),
  ...answers(`${REPLY} | address prop | replyTo={replyTo}`, goesFor("comment"), apart),
  ...answers(`${REPLY} | address prop | standing={onLeave === undefined}`, apart),
  ...answers(`${REPLY} | lifetime | <MentionComposer mutationKey={sendKey}>`, reloaded("reply")),
  ...answers(`${EDIT} | address prop | edit={edit}`, editGoes),
  ...answers(`${EDIT} | address prop | mutationKey={mutationKey}`, editGoes, another("edit")),
  ...answers(`${EDIT} | address prop | owner={owner}`, oneIssue),
  ...answers(`${EDIT} | lifetime | <MentionComposer mutationKey={mutationKey}>`, reloaded("edit")),

  ...answers('OpenedRecord | CommentBox | conditional | !(record.kind === "message") ? …', oneKind),
  ...answers(
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the census key contains the JSX key's source text.
    "OpenedRecord | CommentBox | key | <li key={`box-${post.id}`}>",
    goesFor("comment")
  ),
  ...answers(
    'OpenedRecord | CommentBox | conditional | (open?.kind === "reply" && open.id === post.id) ? …',
    goesFor("comment"),
    leaves
  ),
  ...answers(
    "OpenedRecord | CommentBox | conditional | drawn by placedEntries(record).flatMap(…)",
    goesFor("comment")
  ),
  ...answers("OpenedRecord | CommentBox | address prop | issueKey={issue.key}", oneIssue),
  ...answers("OpenedRecord | CommentBox | address prop | onLeave={leave}", leaves),
  ...answers("OpenedRecord | CommentBox | address prop | parent={post}", goesFor("comment")),
  ...answers('OpenedRecord | CommentBox | address prop | parentKind="comment"', oneKind),
  ...answers(
    'OpenedRecord | CommentBox | address prop | sendKey={["threads-reply", record.id, post.id]}',
    goesFor("comment"),
    another("reply")
  ),
  ...answers(
    'OpenedRecord | CommentBox | early return | if (record.kind === "ask") return …',
    oneKind
  ),
  ...answers('OpenedRecord | CommentBox | conditional | !(record.kind === "ask") ? …', oneKind),
  ...answers("OpenedRecord | CommentBox | conditional | !(foot === null) ? …", oneKind),
  ...answers(
    "OpenedRecord | CommentBox | address prop | parent={record.root}",
    apart,
    another("foot")
  ),
  ...answers("OpenedRecord | CommentBox | address prop | parentKind={record.kind}", oneKind),
  ...answers("OpenedRecord | CommentBox | address prop | sendKey={footKey}", another("foot")),
  ...answers("OpenedRecord | CommentBox | conditional | (replying) ? …", goesFor("question")),
  ...inCard("CommentBox"),

  ...answers(
    'OpenedRecord | CommentEditBox | early return | if (record.kind === "ask") return …',
    oneKind
  ),
  ...answers("OpenedRecord | CommentEditBox | conditional | (editing) ? …", editGoes),
  ...answers(
    'OpenedRecord | CommentEditBox | conditional | (open?.kind === "reply" && open.id === post.id) ? …',
    editGoes
  ),
  ...answers(
    'OpenedRecord | CommentEditBox | conditional | !(open?.kind === "reply" && open.id === post.id) ? …',
    editGoes
  ),
  ...answers(
    "OpenedRecord | CommentEditBox | conditional | drawn by placedEntries(record).flatMap(…)",
    editGoes
  ),
  ...answers("OpenedRecord | CommentEditBox | address prop | body={post.body}", {
    reason: REASONS[3],
  }),
  ...answers("OpenedRecord | CommentEditBox | address prop | id={post.id}", editGoes),
  ...answers("OpenedRecord | CommentEditBox | address prop | issueKey={issue.key}", oneIssue),
  ...inCard("CommentEditBox"),

  ...answers("ThreadsView | OpenedRecord | key | <OpenedRecord key={opened.id}>", ...everyBox),
  ...answers(
    "ThreadsView | OpenedRecord | conditional | (opened !== undefined) ? …",
    reloaded("reply")
  ),
  ...answers("ThreadsView | OpenedRecord | conditional | (record !== undefined) ? …", newThread),
  ...answers("ThreadsView | OpenedRecord | conditional | (wide || open) ? …", narrows),
  ...answers(
    "ThreadsView | OpenedRecord | address prop | <OpenedRecord {...(addressActs === undefined ? {} : { addressActs })}>",
    { reason: REASONS[6] }
  ),
  ...answers("ThreadsView | OpenedRecord | address prop | issue={issue}", oneIssue),
  ...answers("ThreadsView | OpenedRecord | address prop | record={opened}", ...everyBox),
  ...answers("ThreadsView | OpenedRecord | address prop | thread={thread}", another("foot")),
  ...answers("ThreadsView | OpenedRecord | form | (wide || open) ? …", narrows),
  ...answers("ThreadsView | - | form | (wide) ? …", narrows),
  ...answers("ThreadsView | - | form | (newThread) ? …", newThread),
  ...answers("ThreadsView | - | form | (wide || !open) ? …", narrows),
  ...answers("ThreadsView | OpenedRecord | form | (opened !== undefined) ? …", sentThread),
  ...answers("ThreadsView | OpenedRecord | form | key={opened.id}", sentThread),
  ...answers("ThreadsView | - | form | (sent?.id === record) ? …", sentThread),
  ...answers("ThreadsView | - | form | if (opened !== undefined && !marking)", sentThread),
  ...answers("ThreadsView | - | form | (held !== undefined) ? …", oneRecord),
  ...answers(
    'ThreadsView | - | form | (found === undefined && lookup.kind === "reading" && lastDrawn.current?.record.id === record) ? …',
    oneRecord
  ),
  ...answers("ThreadsView | - | form | (opened === undefined) ? …", oneRecord),
  ...answers(
    'ThreadsView | - | form | (held === undefined && lookup.kind === "found") ? …',
    oneRecord
  ),
  ...answers(
    "ThreadsView | - | form | if (placing !== undefined && opened !== undefined)",
    oneRecord
  ),
  ...answers("ThreadsView | - | form | if (!drawn && under !== lists.choice)", oneRecord),
  ...answers(
    "ViewThreadsSlot | ThreadsView | address prop | <ThreadsView {...(acts === undefined ? {} : { addressActs: acts })}>",
    { reason: REASONS[6] }
  ),
  ...answers("ViewThreadsSlot | ThreadsView | address prop | issue={issue}", oneIssue),
  ...answers("ViewThreadsSlot | ThreadsView | address prop | route={route}", ...everyBox),
];
