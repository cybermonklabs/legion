import type { Comment } from "@legion/contracts";

type Mention = NonNullable<Comment["mentions"]>[number];
type Attempt = NonNullable<Comment["deliveries"]>[number];

interface ReachedAgent {
  readonly agent: string | null;
}

export type CommentItem<T extends Comment = Comment> = Omit<
  T,
  "resolved" | "mentions" | "deliveries"
> & {
  readonly state: "open" | "resolved" | null;
  readonly mentions: readonly (Omit<Mention, "session_id"> & ReachedAgent)[];
  readonly deliveries?: readonly {
    readonly id: string;
    readonly target: string;
    readonly attempts: readonly (Omit<Attempt, "comment_id" | "target" | "session_id"> &
      ReachedAgent)[];
  }[];
};

const isItem = <T extends Comment>(answer: T | CommentItem<T>): answer is CommentItem<T> =>
  "state" in answer;

export function commentOf<T extends Comment>(answer: T | CommentItem<T>): T {
  if (!isItem(answer)) return answer;
  const { state, mentions, deliveries, ...comment } = answer;
  const members = {
    resolved: state === "resolved",
    mentions: mentions.map(({ agent, ...mention }) => ({ ...mention, session_id: agent })),
    ...(deliveries === undefined
      ? {}
      : {
          deliveries: deliveries.flatMap(({ target, attempts }) =>
            attempts.map(({ agent, ...attempt }) => ({
              ...attempt,
              comment_id: answer.id,
              target,
              session_id: agent,
            }))
          ),
        }),
  } satisfies Partial<Pick<Comment, "resolved" | "mentions" | "deliveries">>;
  return { ...comment, ...members } as unknown as T;
}
