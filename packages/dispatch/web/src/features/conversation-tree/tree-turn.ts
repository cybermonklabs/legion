import type { Comment, MessageRead } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { issueAsksQuery } from "../../api/queries";
import { historyIds } from "../issue-page/agents-only";
import { issueCommentsQuery, issueMessagesQuery } from "../issue-page/useIssueTree";
import { EVENT_FRESH } from "../refs/reference-queries";
import { type AssembledTree, rowIdOf } from "./assemble";

export interface TreeTurn {
  readonly id: string;
  readonly kind: "ask" | "comment" | "message";
}

export type TurnLanding =
  | { readonly kind: "waits" }
  | { readonly kind: "row"; readonly note: boolean; readonly row: string | undefined };

const WAITS: TurnLanding = { kind: "waits" };

export function rowAboveTurn(
  tree: AssembledTree,
  id: string,
  comments: readonly Pick<Comment, "answers" | "ask_id" | "id" | "reply_to">[] | undefined,
  messages: readonly MessageRead[] | undefined
): string | undefined {
  const under = new Map<string, string | null>();
  for (const comment of comments ?? []) {
    under.set(comment.id, comment.answers ?? comment.reply_to ?? comment.ask_id);
  }
  for (const thread of messages ?? []) {
    for (const message of [thread.message, ...(thread.replies ?? [])]) {
      under.set(message.id, message.in_reply_to);
    }
  }
  const walked = new Set([id]);
  for (let above = under.get(id); typeof above === "string"; above = under.get(above)) {
    if (walked.has(above)) return undefined;
    walked.add(above);
    const row = [rowIdOf("comment", above), rowIdOf("ask", above)].find((one) =>
      tree.rows.has(one)
    );
    if (row !== undefined) return row;
  }
  return undefined;
}

export function useTurnLanding(
  issueKey: string,
  turn: TreeTurn | undefined,
  tree: AssembledTree
): TurnLanding | undefined {
  const id = turn?.kind === "ask" ? undefined : turn?.id;
  const own = turn === undefined ? undefined : rowIdOf(turn.kind, turn.id);
  const reads = id !== undefined;
  const comments = useQuery({ ...issueCommentsQuery(issueKey), ...EVENT_FRESH, enabled: reads });
  const messages = useQuery({ ...issueMessagesQuery(issueKey), ...EVENT_FRESH, enabled: reads });
  const asks = useQuery({ ...issueAsksQuery(issueKey), enabled: reads });
  const waits = comments.isPending || messages.isPending || asks.isPending;
  return useMemo(() => {
    if (id === undefined || own === undefined) return undefined;
    if (waits) return WAITS;
    if (!historyIds(comments.data, messages.data, asks.data).has(id)) return undefined;
    if (tree.rows.has(own)) return { kind: "row", note: false, row: own };
    return {
      kind: "row",
      note: true,
      row: rowAboveTurn(tree, id, comments.data, messages.data),
    };
  }, [asks.data, comments.data, id, messages.data, own, tree, waits]);
}
