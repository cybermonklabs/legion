import type {
  Actor,
  Artifact,
  Ask,
  AskWithTrees,
  CheckBlock,
  Comment,
  CommentWithTrees,
  DispatchEvent,
  DisplayTree,
  HandoffSummary,
  IssueSteps,
  MessageRead,
} from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { activityDescription, dateKey, dayLabel } from "../activity/activity-model";
import type { SentencePart } from "../activity/SentenceParts";
import { keptForRole } from "../conversation/delivery";
import type { AgentPart } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { sessionOfAddress } from "../refs/party-mention";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { parseNodeReference, referenceHref } from "../refs/routes";
import { documentSourceOf, type TextSource, textSourceOf } from "../refs/text-references";
import type { StepRow } from "../steps/steps-model";
import { historyIds } from "./agents-only";
import { comparePlaces, type HistoryPlace } from "./history-place";
import { addressedEntry, runsOf } from "./history-runs";
import { CONTROL_LABELS, issueStatusWord, NODE_TYPE_NAMES } from "./page-words";

export interface HistoryDay {
  readonly date: string;
  readonly label: string;
  readonly entries: readonly HistoryEntry[];
}

export interface HistoryTurn {
  readonly at: string;
  readonly author: Actor;
  readonly body: string;
  readonly bodyTree?: DisplayTree;
  readonly deleted: PostDeletion | null;
  readonly editedAt: string | null;
  readonly id: string;
  readonly kind: "comment" | "message";
  /** The document a `#id` in the body resolves against for this reader, as the read named it
   *  (`question_document`, `TextSource.document`). */
  readonly questionDocument: string | null | undefined;
}

export type HistoryEntry =
  | {
      readonly kind: "event";
      readonly id: string;
      readonly at: string;
      readonly author: Actor;
      readonly description: SentencePart[];
      readonly block?: NamedBlock;
      readonly event: DispatchEvent;
      readonly seq: number;
    }
  | {
      readonly kind: "uploads";
      readonly id: string;
      readonly at: string;
      readonly author: Actor;
      readonly files: readonly UploadedFile[];
      readonly seq: number;
    }
  | {
      readonly kind: "thread";
      readonly id: string;
      readonly at: string;
      readonly author: Actor;
      readonly root: HistoryTurn;
      readonly replies: readonly HistoryTurn[];
      readonly seq: number;
    }
  | {
      readonly kind: "run";
      readonly id: string;
      readonly at: string;
      readonly handoff: HandoffSummary | undefined;
      readonly recorded: number | undefined;
      readonly row: StepRow;
      readonly seq: number;
      readonly task: string;
    }
  | {
      readonly kind: "handoff";
      readonly id: string;
      readonly at: string;
      readonly handoff: HandoffSummary;
      readonly recorded: number | undefined;
      readonly seq: number;
    }
  | { readonly kind: "unread"; readonly id: "unread" };

export interface UploadedFile {
  readonly id: number;
  readonly name: string;
  readonly slug: string | undefined;
}

export interface HistoryBlock {
  readonly node: {
    readonly id: string;
    readonly source: TextSource | undefined;
    readonly text: string;
    readonly tree: DisplayTree | undefined;
    readonly type: "ask" | "check";
  };
  readonly path: string | undefined;
}

export interface NamedBlock {
  readonly block: HistoryBlock;
  readonly part: number;
}

export interface HistoryInput {
  readonly artifacts: readonly Artifact[];
  readonly asks: readonly Pick<Ask, "id" | "kind">[];
  readonly blocks: ReadonlyMap<string, HistoryBlock> | undefined;
  readonly comments:
    | readonly (Comment & Pick<CommentWithTrees, "body_tree" | "question_document">)[]
    | undefined;
  readonly events: readonly DispatchEvent[];
  readonly lastReadSeq: number;
  readonly loadedFrom?: string;
  readonly unreadFrom?: string;
  readonly messages: readonly MessageRead[] | undefined;
  readonly today: string;
  readonly runs: IssueSteps | undefined;
  readonly handoffs: readonly HandoffSummary[] | undefined;
  readonly issueCreatedAt: string;
  readonly addressed?:
    | { readonly kind: "handoff"; readonly id: string }
    | { readonly kind: "steps" };
}

const UPLOAD_RUN_MS = 60_000;

const UUID_BLOCK_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/iu;

export function historyBlocks(
  issueKey: string,
  asks: readonly (Pick<Ask, "block_id" | "id" | "question"> &
    Partial<Pick<AskWithTrees, "question_document" | "question_tree">>)[],
  checks: readonly Pick<CheckBlock, "artifact_id" | "block_id" | "ref" | "text" | "text_tree">[]
): ReadonlyMap<string, HistoryBlock> {
  const blocks = new Map<string, HistoryBlock>();
  for (const check of checks) {
    const route = parseNodeReference(check.ref);
    blocks.set(check.block_id, {
      node: {
        id: check.block_id,
        source: documentSourceOf(check.artifact_id, issueKey),
        text: check.text,
        tree: check.text_tree,
        type: "check",
      },
      path: route === undefined ? undefined : referenceHref(route),
    });
  }
  for (const ask of asks) {
    if (ask.block_id === null) continue;
    blocks.set(ask.block_id, {
      node: {
        id: ask.id,
        source: textSourceOf("ask", ask.id, issueKey, ask.question_document),
        text: ask.question,
        tree: ask.question_tree,
        type: "ask",
      },
      path: buildIssuePath({ id: ask.id, key: issueKey, kind: "ask" }),
    });
  }
  return blocks;
}

const POST_WRITE_TYPES = [
  "comment.answered",
  "comment.created",
  "comment.deleted",
  "comment.edited",
  "message.accepted",
  "message.answered",
  "message.created",
  "message.deleted",
  "message.edited",
] as const;

const POST_WRITES: ReadonlySet<string> = new Set([...POST_WRITE_TYPES, "message.withdrawn"]);

export const HISTORY_EXCLUDED_TYPES = POST_WRITE_TYPES.join(",");

const OUTLINE_EVENTS: Readonly<Record<string, true>> = {
  "ask.anchor_refreshed": true,
  "ask.answered": true,
  "ask.asked_of": true,
  "ask.edited": true,
  "ask.follower_added": true,
  "ask.follower_removed": true,
  "ask.handed_back": true,
  "ask.opened": true,
  "ask.resolved": true,
  "check.state_changed": true,
  "child.added": true,
  "child.status": true,
  "comment.anchor_refreshed": true,
  "comment.delivery": true,
  "comment.reopened": true,
  "comment.resolved": true,
  "decision.kept": true,
  "message.delivery": true,
  "result.recorded": true,
  "result.retracted": true,
  "suggestion.accepted": true,
  "suggestion.rejected": true,
  "thread.follower_added": true,
  "thread.follower_removed": true,
};

export type Dated = Exclude<HistoryEntry, { kind: "unread" }>;

type HistoryLine = Pick<Extract<Dated, { kind: "event" }>, "block" | "description">;

export function buildHistory(input: HistoryInput): HistoryDay[] {
  const artifacts = new Map(input.artifacts.map((artifact) => [artifact.id, artifact]));
  const history = historyIds(input.comments, input.messages, input.asks);
  const approvals = new Set(input.asks.flatMap((ask) => (ask.kind === "approval" ? [ask.id] : [])));
  const entries: Dated[] = [];
  let previousStatus: string | undefined;
  const uploads: { event: DispatchEvent; file: UploadedFile }[] = [];
  const ordered = [...input.events].sort((left, right) => left.seq - right.seq);
  const recorded = new Map<string, DispatchEvent>();
  for (const event of ordered) {
    if (event.type === "handoff.recorded") {
      recorded.set(event.payload.handoff_id, event);
      continue;
    }
    const status =
      event.type === "issue.created" ||
      event.type === "issue.updated" ||
      event.type === "issue.closed"
        ? event.payload.status
        : undefined;
    const upload = uploadOf(event, artifacts);
    if (
      POST_WRITES.has(event.type) ||
      ofOutlineRow(event, history, approvals) ||
      isDocumentVersion(event, artifacts)
    ) {
      if (status !== undefined) previousStatus = status;
      continue;
    }
    if (upload !== undefined) {
      uploads.push({ event, file: upload });
      continue;
    }
    entries.push({
      at: event.created_at,
      author: event.actor,
      ...historyLine(event, previousStatus, input.blocks),
      event,
      id: `event:${event.id}`,
      kind: "event",
      seq: event.seq,
    });
    if (status !== undefined) previousStatus = status;
  }
  entries.push(
    ...uploadRuns(uploads.reverse()),
    ...threadsOf(input, history),
    ...runsOf(input, recorded)
  );

  entries.sort((one, other) => comparePlaces(other, one));
  const isNew = (entry: Dated): boolean | undefined => {
    if (entry.kind !== "thread" && entry.seq > 0) return entry.seq > input.lastReadSeq;
    if (input.unreadFrom === undefined) return undefined;
    return compareTimestamps(entry.at, input.unreadFrom) >= 0;
  };
  const read = entries.some((entry) => isNew(entry) === false);
  const unread = entries.some((entry) => isNew(entry) === true);
  let marked = !(read && unread) || entries.some((entry) => isNew(entry) === undefined);
  const days: { date: string; entries: HistoryEntry[] }[] = [];
  for (const entry of entries) {
    if (!marked && isNew(entry) === false) {
      days.at(-1)?.entries.push({ id: "unread", kind: "unread" });
      marked = true;
    }
    const date = dateKey(entry.at);
    let day = days.at(-1);
    if (day?.date !== date) {
      day = { date, entries: [] };
      days.push(day);
    }
    day.entries.push(entry);
  }
  const noon = new Date(`${input.today}T12:00:00`);
  noon.setDate(noon.getDate() - 1);
  const yesterday = dateKey(noon.toISOString());
  return days.map((day) => ({
    date: day.date,
    entries: day.entries,
    label:
      day.date === input.today
        ? CONTROL_LABELS.history_today
        : day.date === yesterday
          ? CONTROL_LABELS.history_yesterday
          : dayLabel(day.date, input.today),
  }));
}

export const HISTORY_PAGE = 20;

function datedIn(days: readonly HistoryDay[]): Dated[] {
  return days.flatMap((day) =>
    day.entries.filter((entry): entry is Dated => entry.kind !== "unread")
  );
}

function placeOf(entry: Dated): HistoryPlace {
  return { at: entry.at, id: entry.id, seq: entry.seq };
}

export function placeUnder(
  days: readonly HistoryDay[],
  from: HistoryPlace | undefined,
  count: number
): HistoryPlace | undefined {
  const under = datedIn(days).filter(
    (entry) => from === undefined || comparePlaces(entry, from) < 0
  );
  const last = under.slice(0, count).at(-1);
  return last === undefined ? from : placeOf(last);
}

export function threadOf(
  days: readonly HistoryDay[],
  id: string
): Extract<HistoryEntry, { kind: "thread" }> | undefined {
  return datedIn(days).find(
    (one): one is Extract<HistoryEntry, { kind: "thread" }> =>
      one.kind === "thread" && (one.root.id === id || one.replies.some((reply) => reply.id === id))
  );
}

export function turnPlace(days: readonly HistoryDay[], id: string): HistoryPlace | undefined {
  const entry = threadOf(days, id);
  return entry === undefined ? undefined : placeOf(entry);
}

export function addressedPlace(
  days: readonly HistoryDay[],
  addressed: NonNullable<HistoryInput["addressed"]>
): HistoryPlace | undefined {
  const dated = datedIn(days);
  const id = addressedEntry(dated, addressed);
  const entry = dated.find((one) => one.id === id);
  return entry === undefined ? undefined : placeOf(entry);
}

export function historyDownTo(
  days: readonly HistoryDay[],
  end: HistoryPlace | undefined
): { readonly days: readonly HistoryDay[]; readonly left: number } {
  const dated = datedIn(days);
  const under = end === undefined ? 0 : dated.findIndex((entry) => comparePlaces(entry, end) < 0);
  const count = under === -1 ? dated.length : under;
  let seen = 0;
  const drawn: HistoryDay[] = [];
  for (const day of days) {
    const entries = day.entries.filter((entry) => {
      if (entry.kind === "unread") return seen < count;
      seen += 1;
      return seen <= count;
    });
    if (entries.length > 0) drawn.push({ ...day, entries });
  }
  return { days: drawn, left: dated.length - count };
}

function uploadRuns(
  uploads: readonly { readonly event: DispatchEvent; readonly file: UploadedFile }[]
): Extract<Dated, { kind: "uploads" }>[] {
  const runs: Extract<Dated, { kind: "uploads" }>[] = [];
  let run:
    | { readonly at: number; readonly author: Actor; readonly files: UploadedFile[] }
    | undefined;
  for (const { event, file } of uploads) {
    if (
      run !== undefined &&
      run.author.kind === event.actor.kind &&
      run.author.id === event.actor.id &&
      run.at - Date.parse(event.created_at) <= UPLOAD_RUN_MS
    ) {
      run.files.push(file);
      continue;
    }
    run = { at: Date.parse(event.created_at), author: event.actor, files: [file] };
    runs.push({
      at: event.created_at,
      author: event.actor,
      files: run.files,
      id: `uploads:${event.id}`,
      kind: "uploads",
      seq: event.seq,
    });
  }
  return runs;
}

function threadsOf(input: HistoryInput, ids: ReadonlySet<string>): Dated[] {
  const threads: Dated[] = [];
  const comments = (input.comments ?? []).filter((comment) => ids.has(comment.id));
  const byAsk = new Map<string, typeof comments>();
  for (const comment of comments) {
    if (comment.ask_id === null) continue;
    const thread = byAsk.get(comment.ask_id);
    if (thread === undefined) byAsk.set(comment.ask_id, [comment]);
    else thread.push(comment);
  }
  for (const thread of byAsk.values()) {
    const [root, ...replies] = thread.sort((one, other) =>
      compareTimestamps(one.created_at, other.created_at)
    );
    if (root === undefined) continue;
    threads.push(threadEntry(commentTurn(root), replies.map(commentTurn)));
  }
  const unasked = comments.filter((comment) => comment.ask_id === null);
  const repliesTo = new Map<string, typeof comments>();
  for (const comment of unasked) {
    if (comment.reply_to === null) continue;
    const replies = repliesTo.get(comment.reply_to);
    if (replies === undefined) repliesTo.set(comment.reply_to, [comment]);
    else replies.push(comment);
  }
  for (const root of unasked) {
    if (root.reply_to !== null) continue;
    const replies = (repliesTo.get(root.id) ?? []).sort((one, other) =>
      compareTimestamps(one.created_at, other.created_at)
    );
    threads.push(threadEntry(commentTurn(root), replies.map(commentTurn)));
  }
  for (const thread of input.messages ?? []) {
    if (!ids.has(thread.message.id)) continue;
    threads.push(threadEntry(messageTurn(thread.message), (thread.replies ?? []).map(messageTurn)));
  }
  const from = input.loadedFrom;
  return from === undefined
    ? threads
    : threads.filter((thread) => compareTimestamps(thread.at, from) >= 0);
}

function threadEntry(
  root: HistoryTurn,
  replies: readonly HistoryTurn[]
): Extract<Dated, { kind: "thread" }> {
  return {
    at: root.at,
    author: root.author,
    id: `thread:${root.id}`,
    kind: "thread",
    replies,
    root,
    seq: 0,
  };
}

function historyLine(
  event: DispatchEvent,
  previousStatus: string | undefined,
  blocks: ReadonlyMap<string, HistoryBlock> | undefined
): HistoryLine {
  const line = activityDescription(event, previousStatus);
  switch (event.type) {
    case "comment.delivery":
      return {
        description: withPart(
          line,
          event.payload.target,
          deliveredTo(
            event.payload.state,
            event.payload.session_id,
            undefined,
            event.payload.target
          )
        ),
      };
    case "message.delivery":
      return {
        description:
          event.payload.state === "queued"
            ? withPart(
                line,
                event.payload.target ?? `session:${event.payload.session_id}`,
                deliveredTo(
                  event.payload.state,
                  event.payload.session_id,
                  event.payload.title,
                  event.payload.target
                )
              )
            : line,
      };
    case "issue.updated":
      return {
        description:
          previousStatus === "done" && event.payload.status !== "done"
            ? withPart(line, event.payload.status, issueStatusWord(event.payload.status))
            : line,
      };
    case "block.repaired":
      return withBlock(line, "block", event.payload.block_id, blocks);
    case "block.invalid":
      return withBlock(
        line,
        event.payload.block_type === "check" ? "check" : "decision",
        event.payload.block_id,
        blocks
      );
    default:
      return { description: line };
  }
}

function withPart(
  line: SentencePart[],
  token: string | undefined,
  ...parts: AgentPart[]
): SentencePart[] {
  return withPartAt(line, token, parts).line;
}

function withPartAt(
  line: SentencePart[],
  token: string | undefined,
  parts: readonly AgentPart[]
): { readonly at: number; readonly line: SentencePart[] } {
  if (token === undefined || token === "") return { at: -1, line };
  const drawn: SentencePart[] = [];
  let first = -1;
  for (const piece of line) {
    const at = typeof piece === "string" ? piece.lastIndexOf(token) : -1;
    if (typeof piece !== "string" || at < 0) {
      drawn.push(piece);
      continue;
    }
    const before = piece.slice(0, at);
    if (before !== "") drawn.push(before);
    if (first < 0) first = drawn.length;
    for (const part of [...parts, piece.slice(at + token.length)]) {
      if (part !== "") drawn.push(part);
    }
  }
  return { at: first, line: drawn };
}

function withBlock(
  line: SentencePart[],
  noun: string,
  id: string,
  blocks: ReadonlyMap<string, HistoryBlock> | undefined
): HistoryLine {
  if (!UUID_BLOCK_ID.test(id)) return { description: line };
  const mention = `${noun} ${id}`;
  if (blocks === undefined) return { description: withPart(line, mention, `a ${noun}`) };
  const block = blocks.get(id);
  if (block === undefined) {
    return { description: withPart(line, mention, CONTROL_LABELS.history_gone_block) };
  }
  const named = withPartAt(line, mention, [`${noun} “`, NODE_TYPE_NAMES[block.node.type], "”"]);
  return named.at < 0
    ? { description: named.line }
    : { block: { block, part: named.at + 1 }, description: named.line };
}

function deliveredTo(
  state: string,
  sessionId: string | null,
  title: string | undefined,
  target: string | undefined
): AgentPart {
  return state === "queued" && target !== undefined && keptForRole(target, sessionId)
    ? target
    : recipient(sessionId, title, target);
}

export function recipient(
  sessionId: string | null,
  title: string | undefined,
  target: string | undefined
): AgentPart {
  const reached = sessionId === null || sessionId === "" ? undefined : sessionId;
  const session = reached ?? (target === undefined ? undefined : sessionOfAddress(target));
  if (session === undefined || session === "") return CONTROL_LABELS.unnamed_recipient;
  return {
    sessionId: session,
    storedTitle: reached === undefined || title === undefined || title === "" ? undefined : title,
  };
}

function commentTurn(
  comment: Comment & Pick<CommentWithTrees, "body_tree" | "question_document">
): HistoryTurn {
  return {
    at: comment.created_at,
    author: comment.author,
    body: comment.body,
    ...(comment.body_tree === undefined ? {} : { bodyTree: comment.body_tree }),
    deleted: postDeletion(comment),
    editedAt: comment.edited_at,
    id: comment.id,
    kind: "comment",
    questionDocument: comment.question_document,
  };
}

function messageTurn(message: MessageRead["message"]): HistoryTurn {
  return {
    at: message.created_at,
    author: message.author,
    body: message.body,
    ...(message.body_tree === undefined ? {} : { bodyTree: message.body_tree }),
    deleted: postDeletion(message),
    editedAt: message.edited_at,
    id: message.id,
    kind: "message",
    questionDocument: message.question_document,
  };
}

function turnOf(event: DispatchEvent): string | undefined {
  switch (event.type) {
    case "comment.delivery":
    case "thread.follower_added":
    case "thread.follower_removed":
      return event.payload.comment_id;
    case "message.delivery":
      return event.payload.message_id;
    case "comment.anchor_refreshed":
    case "comment.reopened":
    case "comment.resolved":
      return event.payload.id;
    default:
      return undefined;
  }
}

function ofOutlineRow(
  event: DispatchEvent,
  history: ReadonlySet<string>,
  approvals: ReadonlySet<string>
): boolean {
  if (OUTLINE_EVENTS[event.type] !== true) return false;
  const turn = turnOf(event);
  if (turn !== undefined && history.has(turn)) return false;
  if (event.type === "ask.follower_added" || event.type === "ask.follower_removed") {
    return !approvals.has(event.payload.ask_id);
  }
  const payload: unknown = event.payload;
  return !(
    event.type.startsWith("ask.") &&
    typeof payload === "object" &&
    payload !== null &&
    "kind" in payload &&
    payload.kind === "approval"
  );
}

function isDocumentVersion(
  event: DispatchEvent,
  artifacts: ReadonlyMap<string, Artifact>
): boolean {
  if (event.type === "artifact.human_edited") return true;
  return (
    event.type === "artifact.version" && artifacts.get(event.payload.artifact_id)?.kind === "doc"
  );
}

function uploadOf(
  event: DispatchEvent,
  artifacts: ReadonlyMap<string, Artifact>
): UploadedFile | undefined {
  if (event.type === "artifact.created") {
    const artifact = event.payload.artifact;
    return artifact.kind === "doc"
      ? undefined
      : { id: event.id, name: artifact.name, slug: artifact.slug };
  }
  if (event.type === "artifact.version") {
    const artifact = artifacts.get(event.payload.artifact_id);
    return artifact === undefined || artifact.kind === "doc"
      ? undefined
      : { id: event.id, name: event.payload.name, slug: artifact.slug };
  }
  return undefined;
}
