import type { Ask, Comment } from "@legion/contracts";

type CommentTurn = Pick<Comment, "anchor" | "ask_id" | "author" | "id" | "reply_to">;

const DAEMON_SESSION = "legion-daemon:";

export function daemonBegan(head: Pick<Comment, "author">): boolean {
  return head.author.kind === "session" && head.author.id.startsWith(DAEMON_SESSION);
}

export function historyIds(
  comments: readonly CommentTurn[] | undefined,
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
  const noPerson = (thread: readonly CommentTurn[]) =>
    thread.every((one) => !underQuestion(one) && one.author.kind !== "user");
  for (const [head, thread] of threads) {
    const first = thread.find((one) => one.id === head);
    if (first === undefined || first.anchor !== null) continue;
    const daemon = daemonBegan(first) && thread.every((one) => !underQuestion(one));
    if (daemon || noPerson(thread)) for (const one of thread) ids.add(one.id);
  }
  for (const thread of askThreads.values()) {
    if (noPerson(thread)) for (const one of thread) ids.add(one.id);
  }
  return ids;
}

export function issueAsks<Open, Read>(
  openAsks: readonly Open[] | null,
  asks: readonly Read[] | undefined
): (Open | Read)[] {
  return [...(openAsks ?? []), ...(asks ?? [])];
}
