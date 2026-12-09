/** Threads' composer census items and their rows in `draft-matrix.threads.test.tsx`. */
import { answers, type CoverageEntry, cells } from "../../../__tests__/composer-census/coverage";

const HOST = "Threads record";
const NEW_HOST = "Threads New thread";
const TYPED = ["typed"];
const REPLY = "CommentBox | CommentBox <MentionComposer mutationKey={sendKey}>";
const EDIT = "CommentEditBox | CommentEditBox <MentionComposer mutationKey={mutationKey}>";
const POST = "PostBox | PostBox <MentionComposer mutationKey={sendKey}>";

const REASONS = {
  1: "1. A box writes on the issue of the record it answers, and a record is one issue's: another issue's address draws another issue page with its own records, so no box of Threads moves from one issue to another.",
  2: "2. A record's kind is its thread's, which never changes, so each of its boxes writes a reply to a comment or a message for as long as the record is drawn, and a question's record, which is the ask card and draws none of them, is never another kind.",
  3: "3. The editor opens over the comment's words as the record holds them when Edit is pressed: a newer body that lands while it is open is the editor's own case, which the edit matrix holds (`conversation/draft-matrix.edit.test.tsx`).",
  4: "4. New thread writes on the issue the view draws, and another issue's address draws another issue page with its own New thread, so its post box never moves from one issue to another.",
  5: "5. The earlier replies a record folds (`EarlierReplies`) draw their entries in the fold, and unfolding them (`expandedFold`) draws every entry there in place of the list: a box open under an entry, or an edit of it, goes with its entry and keeps its draft under the entry's own send name (`threads-reply` or `threads-comment-edit`, the record and the entry), so the box drawn in the entry's new place shows it.",
  6: "6. A deleted entry takes no edit (`RecordEntry`, `postDeletion`): its Edit is not drawn, so no editor opens over it, and a comment deleted while its editor is open is the edit matrix's case (`conversation/draft-matrix.edit.test.tsx`).",
} as const;

const oneIssue = { reason: REASONS[1] };
const oneKind = { reason: REASONS[2] };
const newThreadIssue = { reason: REASONS[4] };
const folded = { reason: REASONS[5] };
const goesFor = (kind: string) =>
  cells(`${HOST} · a reply box goes for another entry's, then opens again · ${kind}`, TYPED);
const leaves = cells(`${HOST} · the reader leaves a reply box, then opens it again`, TYPED);
const apart = cells(`${HOST} · the box at the foot and a reply box keep their own drafts`, TYPED);
const another = (box: string) =>
  cells(`${HOST} · another record opens, then the record again · ${box}`, TYPED);
const newThread = cells(`${HOST} · New thread opens, then the record again`, TYPED);
const editGoes = cells(`${HOST} · an edit goes for a reply box, then opens again`, TYPED);
const reloaded = (box: string) => cells(`${HOST} · the page reloaded, then back · ${box}`, TYPED);
const ordered = cells(`${HOST} · the thread order turns, then turns back`, TYPED);
const backToList = cells(
  `${HOST} · the reader goes back to the list, then opens the record again`,
  TYPED
);
const focuses = (box: string) =>
  cells(`${HOST} · the address focuses an entry of the record, then none · ${box}`, TYPED);
const everyBox = [another("foot"), another("reply"), another("edit")];
const turns = cells(`${NEW_HOST} · the reader turns to the message, then to the post again`, TYPED);
const reopens = cells(`${NEW_HOST} · New thread leaves, then opens again`, TYPED);
const repicks = cells(`${NEW_HOST} · another agent is chosen`, TYPED);
const recordBetween = cells(`${NEW_HOST} · a record opens, then New thread again`, TYPED);
const discards = cells(`${NEW_HOST} · the reader discards the post, then New thread again`, TYPED);
const postReloaded = cells(`${NEW_HOST} · the page reloaded, then back`, TYPED);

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
    'OpenedRecord | CommentBox | conditional | (open?.kind === "reply" && open.id === entry.post.id) ? …',
    goesFor("comment"),
    leaves
  ),
  ...answers(
    "OpenedRecord | CommentBox | conditional | drawn by entries.flatMap(…)",
    goesFor("comment")
  ),
  ...answers(
    "OpenedRecord | CommentBox | conditional | (rootReplying) ? …",
    goesFor("comment"),
    leaves
  ),
  ...answers("OpenedRecord | CommentBox | conditional | !(open !== undefined) ? …", apart),
  ...answers("OpenedRecord | CommentBox | conditional | (layout.composerFirst) ? …", ordered),
  ...answers("OpenedRecord | CommentBox | conditional | !(layout.composerFirst) ? …", ordered),
  ...answers("OpenedRecord | CommentBox | conditional | !(expandedFold) ? …", folded),
  ...answers("OpenedRecord | CommentBox | address prop | issueKey={issue.key}", oneIssue),
  ...answers("OpenedRecord | CommentBox | address prop | onLeave={leave}", leaves),
  ...answers("OpenedRecord | CommentBox | address prop | parent={post}", goesFor("comment")),
  ...answers(
    'OpenedRecord | CommentBox | address prop | sendKey={["threads-reply", record.id, post.id]}',
    goesFor("comment"),
    another("reply")
  ),
  ...answers(
    'OpenedRecord | CommentBox | early return | if (record.kind === "ask") return …',
    oneKind
  ),
  ...answers(
    "OpenedRecord | CommentBox | address prop | parent={record.root}",
    apart,
    another("foot")
  ),
  ...answers("OpenedRecord | CommentBox | address prop | sendKey={footKey}", another("foot")),
  ...answers(
    "EarlierReplies | CommentBox | conditional | (open && repliesBeforeControl) ? …",
    folded
  ),
  ...answers(
    "EarlierReplies | CommentBox | conditional | (open && !repliesBeforeControl) ? …",
    folded
  ),
  ...answers(
    "EarlierReplies | CommentBox | early return | if (count + notRead === 0) return …",
    folded
  ),

  ...answers(
    'OpenedRecord | CommentEditBox | early return | if (record.kind === "ask") return …',
    oneKind
  ),
  ...answers("OpenedRecord | CommentEditBox | conditional | !(!editing) ? …", editGoes),
  ...answers("OpenedRecord | CommentEditBox | key | <RecordEntry key={post.id}>", another("edit")),
  ...answers(
    'OpenedRecord | CommentEditBox | conditional | (open?.kind === "reply" && open.id === entry.post.id) ? …',
    editGoes
  ),
  ...answers(
    'OpenedRecord | CommentEditBox | conditional | !(open?.kind === "reply" && open.id === entry.post.id) ? …',
    editGoes
  ),
  ...answers("OpenedRecord | CommentEditBox | conditional | drawn by entries.flatMap(…)", editGoes),
  ...answers("OpenedRecord | CommentEditBox | conditional | (layout.composerFirst) ? …", ordered),
  ...answers("OpenedRecord | CommentEditBox | conditional | !(layout.composerFirst) ? …", ordered),
  ...answers("OpenedRecord | CommentEditBox | conditional | !(expandedFold) ? …", folded),
  ...answers("OpenedRecord | CommentEditBox | address prop | body={post.body}", {
    reason: REASONS[3],
  }),
  ...answers("OpenedRecord | CommentEditBox | address prop | id={post.id}", editGoes),
  ...answers("OpenedRecord | CommentEditBox | address prop | issueKey={issue.key}", oneIssue),
  ...answers("RecordEntry | CommentEditBox | conditional | (edit !== undefined) ? …", editGoes),
  ...answers("RecordEntry | CommentEditBox | conditional | !(deleted !== null) ? …", {
    reason: REASONS[6],
  }),
  ...answers(
    "EarlierReplies | CommentEditBox | conditional | (open && repliesBeforeControl) ? …",
    folded
  ),
  ...answers(
    "EarlierReplies | CommentEditBox | conditional | (open && !repliesBeforeControl) ? …",
    folded
  ),
  ...answers(
    "EarlierReplies | CommentEditBox | early return | if (count + notRead === 0) return …",
    folded
  ),

  ...answers("ThreadsView | OpenedRecord | key | <OpenedRecord key={opened.id}>", ...everyBox),
  ...answers(
    "ThreadsView | OpenedRecord | conditional | (opened !== undefined) ? …",
    reloaded("reply")
  ),
  ...answers("ThreadsView | OpenedRecord | conditional | (record !== undefined) ? …", newThread),
  ...answers("ThreadsView | OpenedRecord | conditional | (open) ? …", backToList),
  ...answers("ThreadsView | OpenedRecord | address prop | issue={issue}", oneIssue),
  ...answers("ThreadsView | OpenedRecord | address prop | record={opened}", ...everyBox),
  ...answers("ThreadsView | OpenedRecord | address prop | marks={lists.marks}", folded),
  ...answers(
    "ThreadsView | OpenedRecord | address prop | focus={focus}",
    focuses("foot"),
    focuses("reply")
  ),
  ...answers("ViewThreadsSlot | ThreadsView | address prop | issue={issue}", oneIssue),
  ...answers("ViewThreadsSlot | ThreadsView | address prop | route={route}", ...everyBox),

  // New thread's post box (content NEW-3), whose words its host keeps under its send name.
  ...answers(`${POST} | address prop | hostDraft={hostDraft}`, turns, reopens, postReloaded),
  ...answers(`${POST} | address prop | mutationKey={sendKey}`, reopens, postReloaded),
  ...answers(`${POST} | address prop | owner={owner}`, newThreadIssue),
  ...answers(`${POST} | key | key={discards}`, discards),
  ...answers(`${POST} | lifetime | <MentionComposer mutationKey={sendKey}>`, postReloaded),
  ...answers("NewThread | PostBox | conditional | (post) ? …", turns),
  ...answers("NewThread | PostBox | address prop | issueKey={issue.key}", newThreadIssue),
  ...answers(
    "NewThread | PostBox | address prop | mention={ chosen === undefined ? undefined : { target: chosen.target, title: chosen.name } }",
    repicks
  ),
  ...answers(
    'NewThread | PostBox | address prop | sendKey={["threads-new-post", issue.key]}',
    reopens
  ),
  ...answers("ThreadsView | NewThread | conditional | (newThread) ? …", reopens),
  ...answers("ThreadsView | NewThread | conditional | (open) ? …", reopens),
  ...answers("ThreadsView | NewThread | conditional | !(record !== undefined) ? …", recordBetween),
  ...answers("ThreadsView | NewThread | address prop | issue={issue}", newThreadIssue),
];
