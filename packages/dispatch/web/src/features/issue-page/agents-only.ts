import type { Ask, Comment, MessageRead } from "@legion/contracts";

type CommentTurn = Pick<Comment, "anchor" | "ask_id" | "author" | "id" | "reply_to">;

const DAEMON_SESSION = "legion-daemon:";

function daemonBegan({ message }: MessageRead): boolean {
  return message.author.kind === "session" && message.author.id.startsWith(DAEMON_SESSION);
}

export function historyIds(
  comments: readonly CommentTurn[] | undefined,
  messages: readonly MessageRead[] | undefined,
  asks: readonly Pick<Ask, "id" | "kind">[] | undefined
): ReadonlySet<string> {
  const questions =
    asks === undefined
      ? undefined
      : new Set(asks.filter((ask) => ask.kind === "question").map((ask) => ask.id));
  const underQuestion = (comment: CommentTurn): boolean =>
    comment.ask_id !== null && (questions === undefined || questions.has(comment.ask_id));
  const ids = new Set<string>();
  const threads = new Map<string, CommentTurn[]>();
  const askThreads = new Map<string, CommentTurn[]>();
  for (const comment of comments ?? []) {
    const [byHead, head] =
      comment.ask_id === null || underQuestion(comment)
        ? ([threads, comment.reply_to ?? comment.id] as const)
        : ([askThreads, comment.ask_id] as const);
    const thread = byHead.get(head);
    if (thread === undefined) byHead.set(head, [comment]);
    else thread.push(comment);
  }
  const untied = [
    ...[...threads].flatMap(([head, thread]) =>
      thread.find((one) => one.id === head)?.anchor === null ? [thread] : []
    ),
    ...askThreads.values(),
  ];
  for (const thread of untied) {
    if (thread.every((one) => !underQuestion(one) && one.author.kind !== "user")) {
      for (const one of thread) ids.add(one.id);
    }
  }
  for (const thread of messages ?? []) {
    if (!daemonBegan(thread)) continue;
    for (const one of [thread.message, ...(thread.replies ?? [])]) ids.add(one.id);
  }
  return ids;
}

export function isThreadsOnly(thread: MessageRead): boolean {
  if (daemonBegan(thread)) return false;
  return [thread.message, ...(thread.replies ?? [])].every((one) => one.author.kind !== "user");
}

const NEW_TURN = "";

const PERSON = { id: "", kind: "user" } as const;

export function historyHoldsReply(
  under: { readonly id: string; readonly kind: string },
  comments: readonly CommentTurn[] | undefined,
  messages: readonly MessageRead[] | undefined,
  asks: readonly Pick<Ask, "id" | "kind">[] | undefined
): boolean {
  const answered =
    under.kind === "comment" ? comments?.find((one) => one.id === under.id) : undefined;
  const withComment =
    answered === undefined
      ? comments
      : [
          ...(comments ?? []),
          {
            anchor: null,
            ask_id: answered.ask_id,
            author: PERSON,
            id: NEW_TURN,
            reply_to: answered.ask_id === null ? (answered.reply_to ?? answered.id) : null,
          },
        ];
  return historyIds(withComment, messages, asks).has(under.id);
}

export function issueAsks<Open, Read>(
  openAsks: readonly Open[] | null,
  asks: readonly Read[] | undefined
): (Open | Read)[] {
  return [...(openAsks ?? []), ...(asks ?? [])];
}
