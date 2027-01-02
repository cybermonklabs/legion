import type {
  Actor,
  AskOption,
  AskRead,
  AskWithTrees,
  BlockPath,
  Comment,
  CommentDelivery,
  CommentRead,
  GraphEdge,
  GraphReferences,
  Message,
  MessageDelivery,
  MessageRead,
  OpenAsk,
  OpenAsksResponse,
  PostHistoryRead,
} from "@legion/contracts";
import {
  actorActText,
  encodeBlockId,
  failedSendText,
  POST_HISTORY_PAGE_LIMIT,
} from "@legion/contracts";
import type { PostCorrectionsV2 } from "@legion/contracts/dispatch-api-v2";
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
    ...(ask.edited_at == null ? [] : [`Edited: ${ask.edited_at}`]),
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
          ...(ask.resolution.reason === "" ? [] : [`- Reason: ${ask.resolution.reason}`]),
          ...(resolutionWords === undefined ? [] : [`- ${resolutionWords}`]),
        ]),
    "Replies:",
    ...(chain.length === 0 ? ["- none"] : chain),
    ...pictures,
    ...graphSectionLines(parts.rest, outgoing),
  ].join("\n");
}

export function optionText(option: Pick<AskOption, "label" | "description">): string {
  return `${option.label}${option.description ? ` — ${option.description}` : ""}`;
}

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

function partReferenceLines(at: Map<string, GraphEdge[]>, id: string | undefined): string[] {
  const edges = id === undefined ? undefined : at.get(id);
  if (edges === undefined || edges.length === 0) return [];
  return ["  Referenced by:", ...edges.map((edge) => `  ${edgeLine(edge, "in")}`)];
}

export function openAskAge(ageSeconds: number): string {
  const seconds = Math.max(0, Math.floor(ageSeconds));
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m${seconds % 60 === 0 ? "" : ` ${seconds % 60}s`}`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h${minutes % 60 === 0 ? "" : ` ${minutes % 60}m`}`;
  const days = Math.floor(hours / 24);
  return `${days}d${hours % 24 === 0 ? "" : ` ${hours % 24}h`}`;
}

export function namedPerson(person: string | undefined): string | undefined {
  return person === undefined || person === "" ? undefined : person;
}

export function waitsOnPerson(ask: { readonly waiting_on_person?: string }): string | undefined {
  return namedPerson(ask.waiting_on_person);
}

function openAskLine(ask: OpenAsk, linkBase: string | undefined, asOf: string | undefined): string {
  const priority = priorityText(ask);
  const person = waitsOnPerson(ask) ?? (asOf === undefined ? "nobody" : `(${leftOutAt(asOf)})`);
  return `- ${openAskAge(ask.age_seconds)} · ${priority === undefined ? "" : `${priority} · `}${ownerTitle(ask.owner)} · asked of ${person} · ${ask.question} · ${linkFor(ask.ref, linkBase)}`;
}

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
  const body: string | undefined = post.body;
  return [
    ...(post.edited_at == null ? [] : [`Edited: ${post.edited_at}`]),
    `Body: ${orLeftOut(body, asOf)}`,
  ];
}

function utcMoment(time: string): string {
  const at = new Date(time);
  const day = at.toLocaleDateString("en-GB", {
    day: "numeric",
    month: "long",
    timeZone: "UTC",
    ...(at.getUTCFullYear() === new Date().getUTCFullYear() ? {} : { year: "numeric" }),
  });
  return `${at.toISOString().slice(11, 16)} UTC on ${day}`;
}

type Attempt = Pick<
  CommentDelivery | MessageDelivery,
  "attempt" | "error" | "first_tried_at" | "state" | "stopped_at"
>;

function attemptLines(target: string, attempts: readonly Attempt[]): string[] {
  const failed = attempts.some((attempt) => attempt.state === "failed");
  const newest = Math.max(...attempts.map((attempt) => attempt.attempt));
  return attempts.flatMap((attempt) => {
    const named = `Attempt ${attempt.attempt} to ${target}`;
    if (attempt.state !== "failed") {
      return failed && attempt.attempt === newest ? [`${named}: ${attempt.state}`] : [];
    }
    const reason = failedSendText(attempt.error ?? "no reason was recorded", attempt, utcMoment);
    return [`${named} failed: ${reason}`];
  });
}

function commentAttemptLines({ deliveries }: Pick<Comment, "deliveries">): string[] {
  const attempts = deliveries ?? [];
  return [...new Set(attempts.map(({ target }) => target))].flatMap((target) =>
    attemptLines(
      target,
      attempts.filter((attempt) => attempt.target === target)
    )
  );
}

function messageAttemptLines({
  deliveries,
  target,
}: Pick<Message, "deliveries" | "target">): string[] {
  return target === null ? [] : attemptLines(target, deliveries ?? []);
}

function olderRows(
  posts: "comments" | "messages",
  id: string,
  read: PostCorrectionsV2 | PostHistoryRead
): string {
  if ("entries" in read) {
    return `/api/v1/${posts}/${id}/history?before=${read.entries?.at(-1)?.edited_at}`;
  }
  const oldest = read.items.at(-1);
  return `/api/v2/${posts}/${id}/corrections?before=${oldest?.edited_at},${oldest?.id}`;
}

export function postHistorySummary(
  kind: "Comment" | "Message",
  ref: string,
  id: string,
  read: PostCorrectionsV2 | PostHistoryRead
): string {
  const entries = ("entries" in read ? read.entries : read.items) ?? [];
  const deleted = read.deleted_at != null;
  const posts = kind === "Comment" ? "comments" : "messages";
  return [
    `${kind} history: ${ref}`,
    ...(read.deleted_at == null ? [] : [deletedMark(read.deleted_at, read.deleted_by)]),
    ...(entries.length === 0
      ? ["- none"]
      : entries.flatMap((entry) => [
          `${entry.edited_at} · ${actorText(entry.edited_by)}`,
          ...(deleted ? [] : [`Body: ${entry.body}`]),
        ])),
    ...(entries.length < POST_HISTORY_PAGE_LIMIT
      ? []
      : [
          `This is the newest page, and a page holds ${POST_HISTORY_PAGE_LIMIT} rows: GET ${olderRows(posts, id, read)} reads any older rows.`,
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
    ...commentAttemptLines(comment),
  ];
  const chain = (replies ?? []).flatMap((reply) => [
    `${reply.id} · ${actorText(reply.author)}`,
    ...anchorLines(reply),
    ...replyBlockLines(reply, asOf),
    ...(reply.answers != null && reply.answers !== comment.id ? [`Answers: ${reply.answers}`] : []),
    ...postBodyLines(reply, asOf),
    ...commentAttemptLines(reply),
  ]);
  return [
    "Comment:",
    ...root,
    "Reply chain:",
    ...(chain.length === 0 ? ["- none"] : chain),
    ...graph,
  ].join("\n");
}

export function commentsSummary(
  issueKey: string,
  comments: readonly Comment[],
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

function anchorLines(
  record: Pick<Comment, "anchor" | "anchor_block" | "anchor_block_error">
): string[] {
  return [
    ...(record.anchor?.quote === undefined ? [] : [`> ${record.anchor.quote}`]),
    ...(record.anchor_block === undefined
      ? []
      : [`Position: ${positionText(record.anchor_block)}`]),
    ...(record.anchor_block_error === undefined
      ? []
      : [`Position: unavailable (${record.anchor_block_error})`]),
  ];
}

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
    ...messageAttemptLines(message),
  ];
  const chain = (replies ?? []).flatMap((reply) => [
    `${reply.id} · ${actorText(reply.author)}`,
    ...replyBlockLines(reply, asOf),
    ...postBodyLines(reply, asOf),
    ...messageAttemptLines(reply),
  ]);
  return [
    "Message:",
    ...root,
    "Reply chain:",
    ...(chain.length === 0 ? ["- none"] : chain),
    ...graph,
  ].join("\n");
}

export async function openAnchoredThreads(
  client: DispatchClient,
  resolved: ResolvedArtifact<"open_asks">,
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

function threadReplyLines(replies: readonly Comment[], asOf: string | undefined): string[] {
  return replies.flatMap((reply) => [
    `reply ${reply.id} · ${actorText(reply.author)} · ${reply.created_at}`,
    ...postBodyLines(reply, asOf),
  ]);
}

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
