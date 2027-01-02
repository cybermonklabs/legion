import type {
  Actor,
  AskRead,
  AskWithTrees,
  CommentRead,
  CommentThreadRow,
  CommentWithTrees,
} from "@legion/contracts";
import type { AskThreadRow } from "../../../api/read-shapes";
import { compareTimestamps } from "../../../lib/timestamps";
import { buildIssuePath } from "../../refs/page-routes";
import { historyIds } from "../agents-only";

export type ThreadSource = AskRead | AskThreadRow | CommentRead | CommentThreadRow;

export interface RecordWrite {
  readonly id: string;
  readonly at: string;
  readonly author: Actor;
}

export interface RecordNode {
  readonly kind: "ask" | "comment";
  readonly id: string;
}

interface RecordFields {
  readonly id: string;
  readonly thread: string;
  readonly lastActivity: string;
  readonly onText: boolean;
  readonly quote: string | undefined;
  readonly node: RecordNode | undefined;
  readonly writes: readonly RecordWrite[];
  readonly threadOnText: boolean;
  readonly threadPosts: readonly CommentWithTrees[];
  readonly threadWriters: readonly Actor[];
  readonly waitsOn: string | undefined;
}

export type ThreadRecord =
  | (RecordFields & {
      readonly kind: "ask";
      readonly root: AskWithTrees;
      readonly replies: readonly CommentWithTrees[];
    })
  | (RecordFields & {
      readonly kind: "comment";
      readonly root: CommentWithTrees;
      readonly replies: readonly CommentWithTrees[];
    });

interface Post {
  readonly id: string;
  readonly author: Actor;
  readonly created_at: string;
  readonly reply_block: { readonly quote?: string; readonly quote_withheld?: boolean } | null;
}

interface Part<P extends Post> {
  readonly id: string;
  readonly posts: P[];
  readonly onText: boolean;
  readonly quote: string | undefined;
  readonly answers: string | undefined;
}

export function quoteOf(post: {
  readonly reply_block: { readonly quote?: string } | null;
}): string | undefined {
  const quote = post.reply_block?.quote ?? "";
  return quote === "" ? undefined : quote;
}

function partsOf<P extends Post>(
  root: Part<P>,
  replies: readonly P[],
  answered: (reply: P) => string
): Part<P>[] {
  const parts = [root];
  const partOf = new Map<string, Part<P>>([[root.id, root]]);
  const oldestFirst = [...replies].sort((one, two) =>
    compareTimestamps(one.created_at, two.created_at)
  );
  for (const reply of oldestFirst) {
    const named = answered(reply);
    const held = partOf.get(named);
    const parent = held ?? root;
    const quote = quoteOf(reply);
    if (quote !== undefined && !parent.onText) {
      const own: Part<P> = {
        answers: held === undefined ? undefined : named,
        id: reply.id,
        onText: true,
        posts: [reply],
        quote,
      };
      parts.push(own);
      partOf.set(reply.id, own);
    } else {
      parent.posts.push(reply);
      partOf.set(reply.id, parent);
    }
  }
  return parts;
}

function onTextIn(parts: readonly Part<Post>[]): boolean {
  return parts.some(
    ({ onText, posts }) => onText || posts.some((post) => post.reply_block?.quote_withheld === true)
  );
}

function postWrite(post: Post): RecordWrite {
  return { at: post.created_at, author: post.author, id: post.id };
}

function people(authors: readonly Actor[]): Actor[] {
  const seen = new Set<string>();
  return authors.filter((actor) => {
    const login = actor.id.trim().toLowerCase();
    if (actor.kind !== "user" || seen.has(login)) return false;
    seen.add(login);
    return true;
  });
}

interface ThreadFields {
  readonly thread: string;
  readonly threadOnText: boolean;
  readonly lastActivity: string | undefined;
  readonly threadPosts: readonly CommentWithTrees[];
  readonly threadWriters: readonly Actor[];
  readonly waitsOn: string | undefined;
  readonly whole: boolean;
  readonly entry: (id: string) => RecordNode | undefined;
}

function nodeOf<P extends Post>(
  part: Part<P>,
  entry: (id: string) => RecordNode | undefined
): RecordNode | undefined {
  return part.answers === undefined ? undefined : entry(part.answers);
}

function drawnEntry(history: ReadonlySet<string>): (id: string) => RecordNode | undefined {
  return (id) => (history.has(id) ? undefined : { id, kind: "comment" });
}

function fieldsOf<P extends Post>(
  part: Part<P>,
  writes: readonly RecordWrite[],
  shared: ThreadFields
): RecordFields {
  const newest = writes.reduce(
    (latest, write) => (compareTimestamps(write.at, latest) > 0 ? write.at : latest),
    writes[0]?.at ?? ""
  );
  return {
    id: part.id,
    lastActivity: shared.whole && shared.lastActivity !== undefined ? shared.lastActivity : newest,
    node: nodeOf(part, shared.entry),
    onText: part.onText,
    quote: part.quote,
    thread: shared.thread,
    threadOnText: shared.threadOnText,
    threadPosts: shared.threadPosts,
    threadWriters: shared.threadWriters,
    waitsOn: shared.waitsOn,
    writes,
  };
}

function commentRecord(
  part: Part<CommentWithTrees>,
  shared: ThreadFields
): ThreadRecord & { readonly kind: "comment" } {
  const [root, ...replies] = part.posts;
  if (root === undefined) throw new Error(`The record ${part.id} holds no comment.`);
  return {
    ...fieldsOf(part, part.posts.map(postWrite), shared),
    kind: "comment",
    replies,
    root,
  };
}

function askRecords(
  ask: AskWithTrees,
  comments: readonly CommentWithTrees[],
  lastActivity: string | undefined
): ThreadRecord[] {
  const answerer: Actor | undefined =
    ask.answer === null ? undefined : { id: ask.answer.user, kind: "user" };
  const head: Part<CommentWithTrees> = {
    answers: undefined,
    id: ask.id,
    onText: ask.anchor !== null,
    posts: [],
    quote: ask.anchor?.quote,
  };
  const parts = partsOf(head, comments, (comment) => comment.answers ?? ask.id);
  const askNode: RecordNode | undefined =
    ask.kind === "question" ? { id: ask.id, kind: "ask" } : undefined;
  const history = historyIds(comments, [ask]);
  const commentNode = drawnEntry(history);
  const shared: ThreadFields = {
    entry: (id) => (id === ask.id ? askNode : commentNode(id)),
    lastActivity,
    thread: ask.id,
    threadOnText: onTextIn(parts),
    threadPosts: comments,
    threadWriters: people([
      ask.author,
      ...comments.map((comment) => comment.author),
      ...(answerer === undefined ? [] : [answerer]),
    ]),
    waitsOn: ask.state === "open" ? ask.waiting_on_person : undefined,
    whole: parts.length === 1,
  };
  const [, ...quoted] = parts;
  const writes: RecordWrite[] = [
    { at: ask.created_at, author: ask.author, id: ask.id },
    ...head.posts.map(postWrite),
    ...(answerer === undefined || ask.answer === null
      ? []
      : [{ at: ask.answer.at, author: answerer, id: ask.id }]),
    ...(ask.resolution === undefined
      ? []
      : [{ at: ask.resolution.at, author: ask.resolution.actor, id: ask.id }]),
  ].sort((one, two) => compareTimestamps(one.at, two.at));
  const record: ThreadRecord = {
    ...fieldsOf(head, writes, shared),
    kind: "ask",
    replies: head.posts,
    root: ask,
  };
  return [record, ...quoted.map((part) => commentRecord(part, shared))];
}

function commentRecords(
  head: CommentWithTrees,
  replies: readonly CommentWithTrees[],
  lastActivity: string | undefined
): ThreadRecord[] {
  const headQuote = quoteOf(head);
  const root: Part<CommentWithTrees> = {
    answers: undefined,
    id: head.id,
    onText: head.anchor !== null || headQuote !== undefined,
    posts: [head],
    quote: head.anchor?.quote ?? headQuote,
  };
  const parts = partsOf(root, replies, (reply) => reply.answers ?? head.id);
  const history = historyIds([head, ...replies], undefined);
  const shared: ThreadFields = {
    entry: drawnEntry(history),
    lastActivity,
    thread: head.id,
    threadOnText: onTextIn(parts),
    threadPosts: replies,
    threadWriters: people([head, ...replies].map((comment) => comment.author)),
    waitsOn: undefined,
    whole: parts.length === 1,
  };
  return parts.map((part) => commentRecord(part, shared));
}

export function threadRecords(source: ThreadSource): readonly ThreadRecord[] {
  const records =
    "comment" in source
      ? commentRecords(
          source.comment,
          source.replies ?? [],
          "last_activity_at" in source ? source.last_activity_at : undefined
        )
      : "ask" in source
        ? askRecords(source.ask, source.replies ?? [], undefined)
        : askRecords(source, source.thread?.replies ?? [], source.last_activity_at);
  return records.sort(
    (one, two) =>
      compareTimestamps(two.lastActivity, one.lastActivity) || (two.id > one.id ? 1 : -1)
  );
}

export function nodeLink(record: ThreadRecord, key: string): string | undefined {
  const { node } = record;
  return node === undefined ? undefined : buildIssuePath({ id: node.id, key, kind: node.kind });
}
