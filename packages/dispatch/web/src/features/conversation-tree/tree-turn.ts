import type { Comment } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { useCallback } from "react";

import { issueAsksQuery, issueCommentsQuery } from "../../api/queries";
import { historyIds } from "../issue-page/agents-only";
import { EVENT_FRESH } from "../refs/reference-queries";
import type { AssembledTree } from "./assemble";
import { rowIdOf } from "./row-id";

export interface TreeTurn {
  readonly id: string;
  readonly kind: "ask" | "comment" | "message";
}

export interface TurnLanding {
  readonly note: boolean;
  readonly row: string | undefined;
}

export function rowAboveTurn(
  tree: AssembledTree,
  id: string,
  comments: readonly Pick<Comment, "answers" | "ask_id" | "id" | "reply_to">[] | undefined
): string | undefined {
  const under = new Map<string, string | null>();
  for (const comment of comments ?? []) {
    under.set(comment.id, comment.answers ?? comment.reply_to ?? comment.ask_id);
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
  turn: TreeTurn | undefined
): {
  readonly landingIn: (tree: AssembledTree) => TurnLanding | undefined;
  readonly waits: boolean;
} {
  const id = turn?.kind === "ask" ? undefined : turn?.id;
  const enabled = id !== undefined;
  const commentsRead = useQuery({ ...issueCommentsQuery(issueKey), ...EVENT_FRESH, enabled });
  const asksRead = useQuery({ ...issueAsksQuery(issueKey), enabled });
  const waits = enabled && (commentsRead.isPending || asksRead.isPending);
  const comments = commentsRead.data;
  const asks = asksRead.data;
  const landingIn = useCallback(
    (tree: AssembledTree) => {
      if (id === undefined || waits || !historyIds(comments, asks).has(id)) return undefined;
      const own = rowIdOf("comment", id);
      return tree.rows.has(own)
        ? { note: false, row: own }
        : { note: true, row: rowAboveTurn(tree, id, comments) };
    },
    [asks, comments, id, waits]
  );
  return { landingIn, waits };
}
