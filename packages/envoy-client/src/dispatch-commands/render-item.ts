import type {
  Actor,
  AskOption,
  AskRead,
  AskWithTrees,
  BlockPath,
  Comment,
  CommentNodeAnchor,
  CommentRead,
  CommentWithNodeAnchor,
  GraphEdge,
  GraphReferences,
  MessageRead,
  OpenAsk,
  OpenAsksResponse,
  PostHistoryRead,
} from "@legion/contracts";
import { actorActText, encodeBlockId, POST_HISTORY_PAGE_LIMIT } from "@legion/contracts";
import { actorText, deletedMark, withEditedMark } from "../actor-text";
import { askAnswerText, dispatchWordsText, textHead } from "../ask-answer";
import type { AsOfRead, DispatchClient } from "../dispatch-http";
import { ownerTitle } from "../dispatch-owner";
import { leftOutAt, leftOutWords, orLeftOut } from "./as-of";
import type { ResolvedArtifact } from "./context";
import { dispatchAnswered } from "./failures";
import { linkFor } from "./links";
import { edgeLine, graphSectionLines } from "./render-graph";
import { priorityText } from "./render-issue";

/**
 * An ask's read. Each option and the answer is a part of the ask in the reference graph, so each
 * is named by its own reference (`dispatch://KEY/ask/<id>#b-<part>`) with, under it, the edges
 * pointing at that part; `askRef` is the ask's own address those are built from. Every other
 * edge stays under the ask, the ones at its question among them: no read carries the question's
 * part id. An ask whose parts carry no id — an older server, or an ask the index has not reached,
 * whose revision is 0 — reads as it did before the parts: its options bare, every edge under the
 * ask. At a cut (`asOf`) a reply's body or an ask's wording the records at the cut cannot give is
 * left out.
 */
export function askSummary(
  { ask, replies, answers }: AskRead,
  askRef: string,
  pictures: readonly string[],
  incoming: GraphReferences | string,
  outgoing: GraphReferences | string,
  asOf?: string
): string {
  const answer = ask.answer;
  const earlierAnswers = (answers ?? []).slice(0, -1);
  const parts = askPartEdges(ask, incoming);
  const partRef = (id: string) => `${askRef}#b-${encodeBlockId(id)}`;
  const chain = (replies ?? []).flatMap((reply) => [
    `${reply.id} · ${actorText(reply.author)}`,
    ...postBodyLines(reply, asOf),
  ]);
  const resolutionWords = dispatchWordsText(ask.resolution?.dispatch_words);
  // A read at a cut leaves out an ask's wording where a restore changed it with no event.
  const question: string | undefined = ask.question;
  const options: AskWithTrees["options"] | undefined = ask.options;
  const optionLines =
    options === undefined
      ? [`Options: ${leftOutWords(asOf)}`]
      : [
          "Options:",
          ...((options ?? []).length === 0
            ? ["- none"]
            : (options ?? []).flatMap((option) => [
                `- ${optionText(option)}${option.id === undefined ? "" : ` (${partRef(option.id)})`}`,
                ...partReferenceLines(parts.at, option.id),
              ])),
        ];
  return [
    `Question: ${orLeftOut(question, asOf)}`,
    ...anchorLines(ask),
    ...optionLines,
    `State: ${ask.state}`,
    // The wording's revision, which `dispatch answer --edited-at` names: an answer is refused for
    // any other one. An ask nobody edited prints none, and is answered with `null`.
    ...(ask.edited_at == null ? [] : [`Edited: ${ask.edited_at}`]),
    // A read can name the ask by its block's id; the writes to it take this one.
    `Ask id: ${ask.id}`,
    "Answer:",
    ...(answer === null
      ? ["- none"]
      : [
          `- By: ${actorActText(answer.user, answer.act)}`,
          `- Selected: ${(answer.selected ?? []).length === 0 ? "none" : (answer.selected ?? []).join(", ")}`,
          ...(answer.text === null ? [] : [`- Text: ${answer.text}`]),
          ...(answer.id === undefined ? [] : [`- Reference: ${partRef(answer.id)}`]),
          ...partReferenceLines(parts.at, answer.id),
        ]),
    ...(earlierAnswers.length === 0
      ? []
      : [
          "Earlier answers:",
          ...earlierAnswers.map(
            (earlier) =>
              `- ${earlier.at} · ${actorActText(earlier.user, earlier.act)} · ${askAnswerText(earlier)}`
          ),
        ]),
    ...(ask.resolution === undefined
      ? []
      : [
          "Resolution:",
          `- By: ${ask.resolution.actor.id}`,
          `- Kind: ${ask.resolution.kind}`,
          // A decline the person wrote no note with holds no reason, so the line is left out
          // rather than printed empty; the sentences Dispatch wrote for the asking agent stand
          // on a bullet of their own, under the label every reader of them names them with
          // (`dispatchWordsText`), so nobody reads them as the person's words.
          ...(ask.resolution.reason === "" ? [] : [`- Reason: ${ask.resolution.reason}`]),
          ...(resolutionWords === undefined ? [] : [`- ${resolutionWords}`]),
        ]),
    "Replies:",
    ...(chain.length === 0 ? ["- none"] : chain),
    ...pictures,
    ...graphSectionLines(parts.rest, outgoing),
  ].join("\n");
}

/** An ask option as every read names it: its label, and its description after a dash where it
 *  has one. */
export function optionText(option: Pick<AskOption, "label" | "description">): string {
  return `${option.label}${option.description ? ` — ${option.description}` : ""}`;
}

/** An ask's inbound edges split by the part each points at: `at` holds the edges at one of its
 *  options or at its answer, keyed by that part's id, and `rest` is what the ask's own section
 *  keeps — the edges at the ask itself and at its question. An edge listed under its part names
 *  no block: the line above it is that part. A graph the server could not serve is passed on as
 *  it is, and so is one read of an ask whose parts carry no id. */
function askPartEdges(
  ask: AskWithTrees,
  incoming: GraphReferences | string
): { at: Map<string, GraphEdge[]>; rest: GraphReferences | string } {
  const ids = new Set(
    [...(ask.options ?? []).map((option) => option.id), ask.answer?.id].filter(
      (id): id is string => id !== undefined
    )
  );
  const at = new Map<string, GraphEdge[]>();
  if (typeof incoming === "string" || ids.size === 0) return { at, rest: incoming };
  const rest: GraphEdge[] = [];
  for (const edge of incoming.edges ?? []) {
    const part = edge.block?.block_id;
    if (part === undefined || !ids.has(part)) {
      rest.push(edge);
      continue;
    }
    const { block: _block, ...atPart } = edge;
    const held = at.get(part);
    if (held === undefined) at.set(part, [atPart]);
    else held.push(atPart);
  }
  return { at, rest: { node: incoming.node, edges: rest } };
}

/** The edges at one part of an ask, indented under the line naming that part and read from the
 *  part's side, as the ask's own `Referenced by:` is. A part nothing points at, and one the ask
 *  carries no id for, print nothing. */
function partReferenceLines(at: Map<string, GraphEdge[]>, id: string | undefined): string[] {
  const edges = id === undefined ? undefined : at.get(id);
  if (edges === undefined || edges.length === 0) return [];
  return ["  Referenced by:", ...edges.map((edge) => `  ${edgeLine(edge, "in")}`)];
}

function openAskAge(ageSeconds: number): string {
  const seconds = Math.max(0, Math.floor(ageSeconds));
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m${seconds % 60 === 0 ? "" : ` ${seconds % 60}s`}`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h${minutes % 60 === 0 ? "" : ` ${minutes % 60}m`}`;
  const days = Math.floor(hours / 24);
  return `${days}d${hours % 24 === 0 ? "" : ` ${hours % 24}h`}`;
}

/** A person a Dispatch answer names, or undefined where it names none: the field absent, or
 *  empty. Every line that prints a person reads it through this, so none prints an empty name. */
export function namedPerson(person: string | undefined): string | undefined {
  return person === undefined || person === "" ? undefined : person;
}

/** The person a question reaches, for every line that names one: an open-asks row, and the
 *  answers of the two writes that carry a question, the ask create's and the approval request's.
 *  It is the server's `waiting_on_person`, the one rule every read of that person shares
 *  (`askedOfPersonExpression` in `packages/envoy/internal/dispatch/api/ask_rows.go`): the person
 *  the question was handed to, else the issue's assignee, else the project's default assignee.
 *  Every project names a default assignee, so the server names a person for every question it
 *  stores. It is undefined only from a Dispatch older than that rule, and the line then names
 *  nobody rather than claiming a person. */
export function waitsOnPerson(ask: { readonly waiting_on_person?: string }): string | undefined {
  return namedPerson(ask.waiting_on_person);
}

/** One row of `dispatch open-asks`, in both of the listing's groups: the person it is asked of
 *  is on every row, since one row renderer is one rule. That person is the server's
 *  `waiting_on_person`, resolved as the ask is read: the person it was handed to, else the
 *  assignee of its issue, else the default assignee of its project, which every project names,
 *  so the server names a person for every ask, an ask on a project document included. The word
 *  is the ask card's own, `asked of`, rather than `waiting on`, because a row under `Waiting on
 *  agent (N):` waits on the agent - the next move there is the agent's, and naming the person
 *  must not claim otherwise. A Dispatch older than that rule answers no person, and the row
 *  then says nobody rather than printing an empty name (`waitsOnPerson`). At a cut (`asOf`) a
 *  person that rests on a project default the records cannot give is left out. The priority is
 *  the one the ask's issue works at, with the issue it takes it from where that is another
 *  (`priorityText`); an ask on a project document has none. */
function openAskLine(ask: OpenAsk, linkBase: string | undefined, asOf: string | undefined): string {
  const priority = priorityText(ask);
  const person = waitsOnPerson(ask) ?? (asOf === undefined ? "nobody" : `(${leftOutAt(asOf)})`);
  return `- ${openAskAge(ask.age_seconds)} · ${priority === undefined ? "" : `${priority} · `}${ownerTitle(ask.owner)} · asked of ${person} · ${ask.question} · ${linkFor(ask.ref, linkBase)}`;
}

/** `dispatch open-asks` as text, each ask linked against `linkBase`, the base `linkBaseOf`
 *  answers (the command's own, or the Claude Code session hook's), or printed as its
 *  `dispatch://` reference where there is none (`linkFor`). Without `project` the asks are the
 *  ones this session authored. With `project` they are every open ask of that project, whoever
 *  authored them, and the header says so. Each age is the server's, counted from the cut
 *  (`asOf`) for a read at one. */
export function formatOpenAsksSummary(
  response: OpenAsksResponse,
  linkBase: string | undefined,
  { project, asOf }: { project?: string | undefined; asOf?: string | undefined } = {}
): string {
  if (response.count === 0) {
    return (
      project === undefined
        ? [
            "There are no unanswered asks for this session.",
            "Scope: active open asks you authored on open issues and project documents.",
          ]
        : [
            `There are no unanswered asks in the ${project} project.`,
            `Scope: active open asks on the ${project} project's open issues and documents, whoever authored them.`,
          ]
    ).join("\n");
  }
  const asks = `${response.count} unanswered ${response.count === 1 ? "ask" : "asks"}`;
  const waitingOnHuman = (response.asks ?? []).filter((ask) => ask.waiting_on === "human");
  const waitingOnAgent = (response.asks ?? []).filter((ask) => ask.waiting_on === "agent");
  return [
    project === undefined
      ? `${asks} you authored on active issues and project documents.`
      : `${asks} on the ${project} project's active issues and documents, whoever authored them.`,
    "",
    `Waiting on human (${waitingOnHuman.length}):`,
    ...waitingOnHuman.map((ask) => openAskLine(ask, linkBase, asOf)),
    "",
    `Waiting on agent (${waitingOnAgent.length}):`,
    ...waitingOnAgent.map((ask) => openAskLine(ask, linkBase, asOf)),
  ].join("\n");
}
/** A post as a read prints it: the deleted mark alone for a withdrawn post, else the body with
 *  the time of the last edit above it where the author replaced it. A body the answer left out,
 *  which only an answer at a cut does, prints as left out (`leftOutWords`). */
function postBodyLines(
  post: {
    readonly body: string;
    readonly edited_at?: string | null;
    readonly deleted_at?: string | null;
    readonly deleted_by?: Actor | null;
  },
  asOf?: string
): string[] {
  if (post.deleted_at != null) return [deletedMark(post.deleted_at, post.deleted_by)];
  // A read at a cut leaves out the body of a post that was edited since and cut in its event.
  const body: string | undefined = post.body;
  return [
    ...(post.edited_at == null ? [] : [`Edited: ${post.edited_at}`]),
    `Body: ${orLeftOut(body, asOf)}`,
  ];
}

/**
 * What `dispatch read --history` prints: the post's history entries, newest first, each under
 * the time of its write and the actor that made it, and of a standing post with the body an
 * edit replaced. A post nobody edited or deleted lists none. No read of a deleted post gives any
 * part of its body, so its list carries the deleted mark and each entry's time and actor. Dispatch answers one page, so a full page
 * (`POST_HISTORY_PAGE_LIMIT` rows, from `@legion/contracts`, which the server's `postHistory`
 * reads its page at as `contracts.PostHistoryPageLimit`) ends with the route that reads the rows
 * before its oldest time, `?before=` that time: this command has no flag that reads them.
 */
export function postHistorySummary(
  kind: "Comment" | "Message",
  ref: string,
  id: string,
  read: PostHistoryRead
): string {
  const entries = read.entries ?? [];
  const deleted = read.deleted_at != null;
  const oldest = entries.at(-1);
  const route = `/api/v1/${kind === "Comment" ? "comments" : "messages"}/${id}/history`;
  return [
    `${kind} history: ${ref}`,
    ...(read.deleted_at == null ? [] : [deletedMark(read.deleted_at, read.deleted_by)]),
    ...(entries.length === 0
      ? ["- none"]
      : entries.flatMap((entry) => [
          `${entry.edited_at} · ${actorText(entry.edited_by)}`,
          ...(deleted ? [] : [`Body: ${entry.body}`]),
        ])),
    ...(entries.length < POST_HISTORY_PAGE_LIMIT || oldest === undefined
      ? []
      : [
          `This is the newest page, and a page holds ${POST_HISTORY_PAGE_LIMIT} rows: GET ${route}?before=${oldest.edited_at} reads any older rows.`,
        ]),
  ].join("\n");
}

export function commentSummary(
  { comment, replies }: CommentRead,
  graph: readonly string[],
  asOf?: string
): string {
  const root = [
    `${comment.id} · ${actorText(comment.author)}`,
    ...anchorLines(comment),
    ...replyBlockLines(comment, asOf),
    ...postBodyLines(comment, asOf),
  ];
  const chain = (replies ?? []).flatMap((reply) => [
    `${reply.id} · ${actorText(reply.author)}`,
    ...anchorLines(reply),
    ...replyBlockLines(reply, asOf),
    ...(reply.answers != null && reply.answers !== comment.id ? [`Answers: ${reply.answers}`] : []),
    ...postBodyLines(reply, asOf),
  ]);
  return [
    "Comment:",
    ...root,
    "Reply chain:",
    ...(chain.length === 0 ? ["- none"] : chain),
    ...graph,
  ].join("\n");
}

/** An issue's comments, its `dispatch://KEY/comments`, in the order the route lists them: each
 *  comment's id, author and time, its anchor, the block it replies to, the head of its thread
 *  (`Reply to:`), the comment it answers where that is another (`Answers:`), as the reply chain of
 *  `commentSummary` prints it, the ask it replies to (`Ask:`), and its body as every read prints a
 *  post (`postBodyLines`): the deleted mark alone for a deleted comment. At a cut (`asOf`) each
 *  comment prints what the records at the cut give, as `commentSummary` does. */
export function commentsSummary(
  issueKey: string,
  comments: readonly CommentWithNodeAnchor[],
  asOf?: string
): string {
  return [
    `Comments: ${issueKey}`,
    ...(comments.length === 0
      ? ["- none"]
      : comments.flatMap((comment) => [
          `${comment.id} · ${actorText(comment.author)} · ${comment.created_at}`,
          ...anchorLines(comment),
          ...replyBlockLines(comment, asOf),
          ...(comment.reply_to === null ? [] : [`Reply to: ${comment.reply_to}`]),
          ...(comment.answers != null && comment.answers !== comment.reply_to
            ? [`Answers: ${comment.answers}`]
            : []),
          ...(comment.ask_id == null ? [] : [`Ask: ${comment.ask_id}`]),
          ...postBodyLines(comment, asOf),
        ])),
  ].join("\n");
}

/** The block of its parent a reply answers: its id and the head of its text, that no current
 *  revision of the parent holds it, or, where the parent is a post its author deleted, the
 *  deleted line every read prints for one (`deletedMark`) in place of the text the delete
 *  cleared. Where the parent stands and its author edited it (`edited_at`), the line ends with
 *  the mark every line prints for an edited post (`editedMark`): the head is of the parent's
 *  words as they stand, and a read of the reply does not always print the parent's own
 *  `Edited:` line beside it (a comment's or message's read answers the post named and its
 *  replies, never the post it quotes). A comment or message that answers no block prints
 *  nothing. At a cut (`asOf`), whether the block was removed is left out where no event records
 *  it, and so is the block's text: the line then names the block alone. */
function replyBlockLines(record: Pick<Comment, "reply_block">, asOf: string | undefined): string[] {
  const block = record.reply_block;
  if (block === undefined || block === null) return [];
  if (block.deleted_at != null) {
    return [
      `Re: block ${block.block_id} (parent deleted): ${deletedMark(block.deleted_at, block.deleted_by)}`,
    ];
  }
  const removed: boolean | undefined = block.removed;
  if (removed === true)
    return [withEditedMark(`Re: block ${block.block_id} (removed)`, block.edited_at)];
  const head =
    removed === undefined && asOf !== undefined
      ? `Re: block ${block.block_id} (whether it was removed is ${leftOutAt(asOf)})`
      : `Re: block ${block.block_id}`;
  const text: string | undefined = block.text;
  return [
    withEditedMark(text === undefined ? head : `${head}: ${textHead(text)}`, block.edited_at),
  ];
}

/** An anchored record's quote, then where its block stands: the position, or why the read could
 *  not place it. A record without an anchor prints neither. Where the read answered the node the
 *  anchor names (`node_anchor`), the quote's line names that node and its state too: a comment on
 *  a lens, a finding, a risk, a constraint or a result has no document anchor to print, and a
 *  node whose state is `gone` was deleted since the comment was written. */
function anchorLines(
  record: Pick<
    CommentWithNodeAnchor,
    "anchor" | "anchor_block" | "anchor_block_error" | "node_anchor"
  >
): string[] {
  const node = record.node_anchor;
  return [
    ...(node !== undefined
      ? [`> ${node.quote} · on ${nodeAddress(node.node)} (${node.node.state})`]
      : record.anchor?.quote === undefined
        ? []
        : [`> ${record.anchor.quote}`]),
    ...(record.anchor_block === undefined
      ? []
      : [`Position: ${positionText(record.anchor_block)}`]),
    ...(record.anchor_block_error === undefined
      ? []
      : [`Position: unavailable (${record.anchor_block_error})`]),
  ];
}

/** A node as the anchor input `node` and `/api/v1/issues/{key}/nodes/{id}` take it: a block by
 *  its own node id, which names its owner before its `#` (`lens/<uuid>#<block id>`,
 *  `CORE-1/spec#<block id>`), and every other node as `<kind>/<id>` (`lens/<uuid>`). */
function nodeAddress(node: CommentNodeAnchor["node"]): string {
  return node.kind === "block" ? node.id : `${node.kind}/${node.id}`;
}

/** Where an anchor's block stands. Every node from the top-level block down reads `type[index]`;
 *  in a table the row and cell read instead as `row 5 (Red-teamer loop), column Due`: the row's
 *  index (0 is the header), labelled by its cells before the anchored column — blank cells and
 *  bare numbers dropped, since a `#` column repeats the index — and the column's header, or its
 *  index where no header cell covers it. */
export function positionText(block: BlockPath): string {
  const { table, path } = block;
  const segments = (path ?? []).map((entry) => `${entry.type}[${entry.index}]`);
  if (table === undefined || table.row === null) return segments.join(" › ");
  const tableAt = (path ?? []).findIndex((entry) => entry.type === "table");
  const cells = table.cells ?? [];
  const label = (table.column === null ? cells : cells.slice(0, table.column))
    .map((cell) => cell.trim())
    .filter((cell) => cell !== "" && !/^\d+$/.test(cell))
    .join(" · ");
  const row = label === "" ? `row ${table.row}` : `row ${table.row} (${label})`;
  const header = table.header === null || table.header === "" ? String(table.column) : table.header;
  return [
    ...segments.slice(0, tableAt + 1),
    table.column === null ? row : `${row}, column ${header}`,
  ].join(" › ");
}

export function messageSummary(
  { message, replies }: MessageRead,
  graph: readonly string[],
  asOf?: string
): string {
  const root = [
    `${message.id} · ${actorText(message.author)}`,
    ...replyBlockLines(message, asOf),
    ...postBodyLines(message, asOf),
  ];
  const chain = (replies ?? []).flatMap((reply) => [
    `${reply.id} · ${actorText(reply.author)}`,
    ...replyBlockLines(reply, asOf),
    ...postBodyLines(reply, asOf),
  ]);
  return [
    "Message:",
    ...root,
    "Reply chain:",
    ...(chain.length === 0 ? ["- none"] : chain),
    ...graph,
  ].join("\n");
}

/** Each open thread anchored on the document, in full, as dispatch_doc_read prints it: an open ask
 *  with its question and every reply under it (a comment whose `ask_id` names the ask), then each
 *  open comment thread with its root and every reply in order. A reply carries no anchor, so the
 *  threads are read from the owner's comments unfiltered and grouped by their ask or root. A
 *  resolved or answered ask and a resolved thread are not printed, nor are their replies. At
 *  `read`'s cut, the threads as they stood then. */
export async function openAnchoredThreads(
  client: DispatchClient,
  resolved: ResolvedArtifact,
  read: AsOfRead = {}
): Promise<string[]> {
  const asksPromise =
    resolved.owner.kind === "project"
      ? client.getArtifactAsks(resolved.artifact.id, undefined, read)
      : Promise.resolve(resolved.issue?.open_asks ?? []);
  const commentsPromise =
    resolved.owner.kind === "project"
      ? client.getArtifactComments(resolved.artifact.id, read)
      : client.getComments(resolved.issue?.key ?? "", read);
  const commentsResultPromise = commentsPromise.then(
    (value) => ({ status: "fulfilled" as const, value }),
    (reason) => ({ status: "rejected" as const, reason })
  );
  // An ask error takes precedence over a comment error. Capture a concurrent comment failure
  // so it is handled without delaying an ask failure.
  const asks = (await asksPromise).filter(
    (ask) => ask.state === "open" && ask.anchor?.artifact_id === resolved.artifact.id
  );
  const commentsResult = await commentsResultPromise;
  if (commentsResult.status === "rejected" && !dispatchAnswered(commentsResult.reason, 404)) {
    throw commentsResult.reason;
  }
  const comments = commentsResult.status === "fulfilled" ? commentsResult.value : [];
  const askReplies = new Map<string, Comment[]>(asks.map((ask) => [ask.id, []]));
  for (const comment of comments) {
    if (comment.ask_id) askReplies.get(comment.ask_id)?.push(comment);
  }
  const askThreads = asks.map((ask) => {
    const question: string | undefined = ask.question;
    return [
      `ask ${ask.id} · ${actorText(ask.author)} · ${ask.created_at}`,
      ...anchorLines(ask),
      `Question: ${orLeftOut(question, read.asOf)}`,
      ...threadReplyLines(askReplies.get(ask.id) ?? [], read.asOf),
    ].join("\n");
  });
  const byId = new Map(comments.map((comment) => [comment.id, comment]));
  const roots = comments.filter(
    (comment) =>
      comment.reply_to === null &&
      !comment.ask_id &&
      !comment.resolved &&
      comment.anchor?.artifact_id === resolved.artifact.id
  );
  const replies = new Map<string, Comment[]>(roots.map((root) => [root.id, []]));
  for (const comment of comments) {
    const root = comment.reply_to === null ? undefined : threadRootId(comment, byId);
    if (root !== undefined) replies.get(root)?.push(comment);
  }
  const commentThreads = roots.map((root) =>
    [
      `comment ${root.id} · ${actorText(root.author)} · ${root.created_at}`,
      ...anchorLines(root),
      ...postBodyLines(root, read.asOf),
      ...threadReplyLines(replies.get(root.id) ?? [], read.asOf),
    ].join("\n")
  );
  return [...askThreads, ...commentThreads];
}

/** A thread's replies as dispatch_doc_read prints them under their ask or root comment. */
function threadReplyLines(replies: readonly Comment[], asOf: string | undefined): string[] {
  return replies.flatMap((reply) => [
    `reply ${reply.id} · ${actorText(reply.author)} · ${reply.created_at}`,
    ...postBodyLines(reply, asOf),
  ]);
}

/** The root of a reply's thread: Dispatch points `reply_to` at the root, and an older row may point
 *  at another reply, so the walk follows it up. undefined for a chain that leaves the list or loops. */
function threadRootId(comment: Comment, byId: ReadonlyMap<string, Comment>): string | undefined {
  const seen = new Set<string>();
  let current = comment;
  while (current.reply_to !== null) {
    if (seen.has(current.id)) return undefined;
    seen.add(current.id);
    const parent = byId.get(current.reply_to);
    if (parent === undefined) return undefined;
    current = parent;
  }
  return current.id;
}
