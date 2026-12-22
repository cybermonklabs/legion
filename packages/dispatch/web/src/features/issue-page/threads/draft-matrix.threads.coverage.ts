/** Threads' composer census items and their rows in `draft-matrix.threads.test.tsx`. */
import { answers, type CoverageEntry, cells } from "../../../__tests__/composer-census/coverage";

const HOST = "Threads record";
const TYPED = ["typed"];
const REPLY = "CommentBox | CommentBox <MentionComposer mutationKey={sendKey}>";
const EDIT = "CommentEditBox | CommentEditBox <MentionComposer mutationKey={mutationKey}>";
const RECORD_ENTRIES =
  'drawn by ( record.kind === "ask" ? [] : [{ depth: 0, post: record.root }, ...placedEntries<Post>(record.root.id, record.replies)] ).flatMap(…)';

const REASONS = {
  1: "1. A box writes on the issue of the record it answers, and a record is one issue's: another issue's address draws another issue page with its own records, so no box of Threads moves from one issue to another.",
  2: "2. The standing comment box at the foot belongs to a comment record. A question or a reply at the foot of an ask belongs to the shared AskCard and uses that ask's draft. The record does not switch between the two.",
  3: "3. A record's kind is its thread's, which never changes, so each of its boxes writes a reply to a comment, a reply on an ask or a message for as long as the record is drawn.",
  4: "4. The editor opens over the comment's words as the record holds them when Edit is pressed: a newer body that lands while it is open is the editor's own case, which the edit matrix holds (`conversation/draft-matrix.edit.test.tsx`).",
  5: "5. Whether a page or a lookup holds the record, the record the view drew last while its thread moves between pages, and the choice it opens under change neither the record drawn nor its key (`key={opened.id}`), so a box open in it stays mounted with its draft.",
  6: "6. `addressActs` only stops a delayed record landing from focusing or scrolling after the reader acts (`OpenedRecord`); passing it through the slot and the view changes no composer's address, draft or mount.",
  7: "7. Threads always hands the shared card `cardReplyBody`. Reply and Edit select one comment by id; opening another box ends the first mount. The reply keeps the record and comment ids in its send key, and the editor keeps the comment id in its edit key. `ThreadRecord.test.tsx` exercises Reply and Edit on comments inside the card.",
  8: "8. Threads always supplies `placedReplies`, even when it is empty, so the card never shows or folds these comments through `shown` or `folded`. Removing a placed comment ends its box, and the comment id keys its row if it returns.",
  9: '9. Threads uses the shared card’s default inline thread, not `thread="collapsed"`. The disclosure’s order, key, count and retry branches cannot draw the Threads reply or edit boxes.',
  10: "10. A card with an open question or an answer being changed hands its thread to `AskBody`; a completed card draws it outside the body. The move may remount the boxes, but both placements use the same comment ids and the same Threads draft keys.",
  11: "11. With `placedReplies`, `AskThread` always sets `composerFirst` to false. In `AskBody`, the reader’s order moves the slot keyed `thread` relative to the answer without changing which comment a box belongs to.",
  12: "12. Threads uses the framed card and does not supply a document reading. The unframed body and the document-only return cannot draw its reply or edit boxes.",
} as const;

const oneIssue = { reason: REASONS[1] };
const oneKind = { reason: REASONS[3] };
const oneRecord = { reason: REASONS[5] };
const goesForComment = cells(
  `${HOST} · a reply box goes for another entry's, then opens again · comment`,
  TYPED
);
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

// These shared slots draw both kinds of box supplied by Threads' cardReplyBody.
function cardBoxes(
  host: string,
  kind: "conditional" | "early return" | "key",
  expression: string,
  reason: string
): CoverageEntry[] {
  return ["CommentBox", "CommentEditBox"].flatMap((box) =>
    answers(`${host} | ${box} | ${kind} | ${expression}`, { reason })
  );
}

export const coverage: readonly CoverageEntry[] = [
  ...answers(
    `${REPLY} | address prop | mutationKey={sendKey}`,
    goesForComment,
    leaves,
    another("foot"),
    another("reply")
  ),
  ...answers(`${REPLY} | address prop | owner={owner}`, oneIssue),
  ...answers(`${REPLY} | address prop | replyTo={replyTo}`, goesForComment, apart),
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
    goesForComment
  ),
  ...answers(
    'OpenedRecord | CommentBox | conditional | (open?.kind === "reply" && open.id === post.id) ? …',
    goesForComment,
    leaves
  ),
  ...answers(`OpenedRecord | CommentBox | conditional | ${RECORD_ENTRIES}`, goesForComment),
  ...answers("OpenedRecord | CommentBox | address prop | issueKey={issue.key}", oneIssue),
  ...answers("OpenedRecord | CommentBox | address prop | onLeave={leave}", leaves),
  ...answers("OpenedRecord | CommentBox | address prop | parent={post}", goesForComment),
  ...answers('OpenedRecord | CommentBox | address prop | parentKind="comment"', oneKind),
  ...answers(
    'OpenedRecord | CommentBox | address prop | sendKey={["threads-reply", record.id, post.id]}',
    goesForComment,
    another("reply")
  ),
  ...answers('OpenedRecord | CommentBox | conditional | !(record.kind === "ask") ? …', oneKind),
  ...answers("OpenedRecord | CommentBox | conditional | !(foot === null) ? …", {
    reason: REASONS[2],
  }),
  ...answers(
    "OpenedRecord | CommentBox | address prop | parent={record.root}",
    apart,
    another("foot")
  ),
  ...answers("OpenedRecord | CommentBox | address prop | parentKind={record.kind}", oneKind),
  ...answers("OpenedRecord | CommentBox | address prop | sendKey={footKey}", another("foot")),
  ...answers("OpenedRecord | CommentBox | conditional | (replying) ? …", { reason: REASONS[7] }),

  ...answers("OpenedRecord | CommentEditBox | conditional | (editing) ? …", editGoes, {
    reason: REASONS[7],
  }),
  ...answers(
    'OpenedRecord | CommentEditBox | conditional | (open?.kind === "reply" && open.id === post.id) ? …',
    editGoes
  ),
  ...answers(
    'OpenedRecord | CommentEditBox | conditional | !(open?.kind === "reply" && open.id === post.id) ? …',
    editGoes
  ),
  ...answers(`OpenedRecord | CommentEditBox | conditional | ${RECORD_ENTRIES}`, editGoes),
  ...answers("OpenedRecord | CommentEditBox | address prop | body={post.body}", {
    reason: REASONS[4],
  }),
  ...answers("OpenedRecord | CommentEditBox | address prop | id={post.id}", editGoes),
  ...answers("OpenedRecord | CommentEditBox | address prop | issueKey={issue.key}", oneIssue),

  ...cardBoxes("OpenedRecord", "conditional", '(record.kind === "ask") ? …', REASONS[3]),
  ...cardBoxes("AskReply", "conditional", "!(replyBody === undefined) ? …", REASONS[7]),
  ...cardBoxes("AskThread", "key", "<AskReply key={comment.id}>", REASONS[8]),
  ...cardBoxes("AskThread", "conditional", "drawn by shown.map(…)", REASONS[8]),
  ...cardBoxes("AskThread", "conditional", "drawn by placedReplies.map(…)", REASONS[8]),
  ...cardBoxes("AskThread", "conditional", "drawn by folded.map(…)", REASONS[8]),
  ...cardBoxes(
    "AskThread",
    "conditional",
    "!((placedReplies?.length ?? shown.length) === 0) ? …",
    REASONS[8]
  ),
  ...cardBoxes("AskThread", "conditional", "(placedReplies === undefined) ? …", REASONS[8]),
  ...cardBoxes("AskThread", "conditional", "!(placedReplies === undefined) ? …", REASONS[8]),
  ...cardBoxes("EarlierReplies", "conditional", "(open) ? …", REASONS[8]),
  ...cardBoxes("EarlierReplies", "early return", "if (count === 0) return …", REASONS[8]),
  ...cardBoxes("AskThread", "conditional", "(composerFirst) ? …", REASONS[11]),
  ...cardBoxes("AskThread", "conditional", "!(composerFirst) ? …", REASONS[11]),
  ...cardBoxes("AskThreadDisclosure", "key", '<AskThread key="thread">', REASONS[9]),
  ...cardBoxes("AskThreadDisclosure", "conditional", "!(replyCount === 0) ? …", REASONS[9]),
  ...cardBoxes("AskThreadDisclosure", "conditional", "(composerFirst(order)) ? …", REASONS[9]),
  ...cardBoxes("AskThreadDisclosure", "conditional", "!(composerFirst(order)) ? …", REASONS[9]),
  ...cardBoxes("AskThreadDisclosure", "early return", "if (thread.isError) return …", REASONS[9]),
  ...cardBoxes(
    "AskThreadDisclosure",
    "early return",
    'if (replyCount === 0 && !takesReply(ask) && unsentReply === "") return …',
    REASONS[9]
  ),
  ...cardBoxes("AskCard", "conditional", "(readThread && completed === null) ? …", REASONS[10]),
  ...cardBoxes("AskCard", "conditional", "(readThread && completed !== null) ? …", REASONS[10]),
  ...cardBoxes("AskBody", "conditional", "!(thread === undefined) ? …", REASONS[10]),
  ...cardBoxes("AskBody", "early return", "if (completed !== null) return …", REASONS[10]),
  ...cardBoxes("AskBody", "key", '<div key="thread">', REASONS[11]),
  ...cardBoxes("AskBody", "conditional", "(answerFirst) ? …", REASONS[11]),
  ...cardBoxes("AskBody", "conditional", "!(answerFirst) ? …", REASONS[11]),
  ...cardBoxes("AskBody", "conditional", "(inBlock || framed) ? …", REASONS[12]),
  ...cardBoxes("AskBody", "conditional", "!(inBlock || framed) ? …", REASONS[12]),
  ...cardBoxes(
    "AskBody",
    "early return",
    "if (documentReading !== undefined) return …",
    REASONS[12]
  ),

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
