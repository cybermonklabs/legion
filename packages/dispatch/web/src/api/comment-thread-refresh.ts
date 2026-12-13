import type { RefreshTarget } from "./query-refresh";
import type { CommentRead, DispatchEvent } from "./types";

/** A legacy reply row can select any subtree, so neither its head nor answers alone identifies
 *  every focused read a comment event changes. */
export function commentThreadRefresh(event: DispatchEvent): RefreshTarget {
  const payload = event.payload;
  const ids = new Set(
    ["id", "comment_id", "reply_to", "answers"]
      .map((key) => Reflect.get(payload, key))
      .filter((id): id is string => typeof id === "string")
  );
  return {
    queryKey: ["comment"],
    when: (data) => {
      const read = data as CommentRead | undefined;
      return (
        read?.comment !== undefined &&
        (ids.has(read.comment.id) || (read.replies ?? []).some((reply) => ids.has(reply.id)))
      );
    },
  };
}
